package session

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/seven7628/hai-harness/events"
)

// fileWatchDebounce 同一文件的连续 fsnotify 事件合并窗口。
// 编辑器保存通常是「写临时文件 + rename」的一串事件；不合并会把一次保存变成
// add/change/unlink 三条 hook 调用（用户看到「保存一次跑了三次」）。
const fileWatchDebounce = 120 * time.Millisecond

// fileWatcher 监听 workspace 内**显式列出的字面文件名**（FileChanged 的 matcher）。
//
// 设计取舍：
//   - 只 watch 目标文件所在目录，不递归 workspace：FileChanged 的 matcher 是文件名，
//     不是「全盘变更」；递归监听在大仓库上 fd/事件成本不可控，也会把依赖目录的
//     噪声（node_modules）灌进 hook。
//   - 目录级 watch + basename 过滤：文件被 rename/原子替换后仍然能收到新文件的
//     Create（watch 单个 inode 会漏掉这种最常见的保存方式）。
//   - 同一路径 120ms 去抖：一次保存只派发一条；remove+create（原子写）合并为 change。
//   - 只看 workspace 内：matcher 里的 `..`/绝对路径越界一律丢弃并告警 ——
//     项目级 hook 不能借 FileChanged 监听 ~/.ssh 之类的路径。
type fileWatcher struct {
	cwd      string
	emit     func(events.FileChangedContext)
	warn     func(string)
	debounce time.Duration

	w    *fsnotify.Watcher
	done chan struct{}

	mu       sync.Mutex
	watched  map[string]map[string]struct{} // 目录 → 需要匹配的 basename 集合
	exists   map[string]bool                // 目标文件刷新时是否存在（区分 add / change）
	pending  map[string]*time.Timer         // 文件绝对路径 → 去抖计时器
	opByPath map[string]string              // 文件绝对路径 → 合并后的事件类型
	closed   bool
}

func newFileWatcher(cwd string, emit func(events.FileChangedContext), warn func(string)) (*fileWatcher, error) {
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return nil, err
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	return &fileWatcher{
		cwd:      filepath.Clean(abs),
		emit:     emit,
		warn:     warn,
		debounce: fileWatchDebounce,
		w:        w,
		done:     make(chan struct{}),
		watched:  map[string]map[string]struct{}{},
		exists:   map[string]bool{},
		pending:  map[string]*time.Timer{},
		opByPath: map[string]string{},
	}, nil
}

func (f *fileWatcher) start() {
	go f.loop()
}

func (f *fileWatcher) loop() {
	for {
		select {
		case <-f.done:
			return
		case ev, ok := <-f.w.Events:
			if !ok {
				return
			}
			f.onEvent(ev)
		case err, ok := <-f.w.Errors:
			if !ok {
				return
			}
			if err != nil && f.warn != nil {
				f.warn("file watcher: " + err.Error())
			}
		}
	}
}

// Refresh 用新的 matcher 列表重建 watch 目录。names 是 FileWatchNames 的结果
// （已按 `|` 拆分）；空 = 停止监听（保留 watcher，下一份配置还能复用）。
func (f *fileWatcher) Refresh(names []string) {
	if f == nil {
		return
	}
	next := map[string]map[string]struct{}{}
	var warnings []string
	for _, name := range names {
		dir, base, ok := f.resolve(name)
		if !ok {
			warnings = append(warnings, "FileChanged matcher outside workspace ignored: "+name)
			continue
		}
		if next[dir] == nil {
			next[dir] = map[string]struct{}{}
		}
		next[dir][base] = struct{}{}
	}

	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	// 先移除不再需要的目录；Add 失败的新目录不写入 watched（下次 Refresh 会重试）。
	for dir := range f.watched {
		if _, keep := next[dir]; keep {
			continue
		}
		if err := f.w.Remove(dir); err != nil {
			warnings = append(warnings, "file watcher remove "+dir+": "+err.Error())
		}
		// 目录移除时同步清掉 exists，避免旧文件的「存在」状态影响下一次监听。
		prefix := dir + string(filepath.Separator)
		for path := range f.exists {
			if strings.HasPrefix(path, prefix) {
				delete(f.exists, path)
			}
		}
		delete(f.watched, dir)
	}
	for dir, bases := range next {
		if _, ok := f.watched[dir]; ok {
			f.watched[dir] = bases
			for base := range bases {
				path := filepath.Join(dir, base)
				_, err := os.Stat(path)
				f.exists[path] = err == nil
			}
			continue
		}
		if err := f.w.Add(dir); err != nil {
			warnings = append(warnings, "file watcher add "+dir+": "+err.Error())
			continue
		}
		f.watched[dir] = bases
		for base := range bases {
			path := filepath.Join(dir, base)
			_, err := os.Stat(path)
			f.exists[path] = err == nil
		}
	}
	f.mu.Unlock()
	if f.warn != nil {
		for _, w := range warnings {
			f.warn(w)
		}
	}
}

// resolve 把 matcher 解析为 workspace 内的 (目录, basename)。
// 越界（`..` / 绝对路径在 workspace 外）返回 ok=false。
func (f *fileWatcher) resolve(name string) (dir, base string, ok bool) {
	name = strings.TrimSpace(filepath.FromSlash(name))
	if name == "" || name == "*" || name == ".*" {
		return "", "", false
	}
	if !filepath.IsAbs(name) {
		name = filepath.Join(f.cwd, name)
	}
	name = filepath.Clean(name)
	rel, err := filepath.Rel(f.cwd, name)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", false
	}
	dir = filepath.Dir(name)
	if dir == name {
		return "", "", false
	}
	return dir, filepath.Base(name), true
}

func (f *fileWatcher) onEvent(ev fsnotify.Event) {
	op := ""
	switch {
	case ev.Op&fsnotify.Remove != 0, ev.Op&fsnotify.Rename != 0:
		op = "unlink"
	case ev.Op&fsnotify.Create != 0:
		op = "add"
	case ev.Op&fsnotify.Write != 0:
		op = "change"
	default:
		return // Chmod 等元数据事件不派发：内容没变，hook 不该被叫醒
	}
	dir, base := filepath.Dir(ev.Name), filepath.Base(ev.Name)

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return
	}
	bases, ok := f.watched[dir]
	if !ok {
		return
	}
	if _, ok := bases[base]; !ok {
		return
	}
	existed := f.exists[ev.Name]
	if op == "add" && existed {
		// 原子保存（写临时文件再 rename 覆盖）在 Linux 上可能只给目标文件一条
		// Create；目标原本就存在，语义是 change，不是 add。
		op = "change"
	}
	if op == "unlink" {
		f.exists[ev.Name] = false
	} else {
		f.exists[ev.Name] = true
	}
	merged := mergeFileOp(f.opByPath[ev.Name], op)
	f.opByPath[ev.Name] = merged
	if t := f.pending[ev.Name]; t != nil {
		t.Stop()
	}
	path := ev.Name
	f.pending[path] = time.AfterFunc(f.debounce, func() { f.flush(path) })
}

// mergeFileOp 合并同一去抖窗口内的事件：
//   - 任何 unlink 之后出现 add = 原子替换（写临时文件再 rename）→ change；
//   - change 优先于 add（先 Create 后 Write 的普通新建 → change）；
//   - 纯 unlink 保持 unlink。
func mergeFileOp(prev, next string) string {
	if prev == "" {
		return next
	}
	if next == "unlink" {
		return "unlink"
	}
	if prev == "unlink" && next == "add" {
		return "change"
	}
	if prev == "change" || next == "change" {
		return "change"
	}
	return "add"
}

func (f *fileWatcher) flush(path string) {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	op, ok := f.opByPath[path]
	delete(f.opByPath, path)
	delete(f.pending, path)
	f.mu.Unlock()
	if !ok || f.emit == nil {
		return
	}
	f.emit(events.FileChangedContext{Path: path, Event: op})
}

// Close 停止监听并取消所有未到期的去抖计时器。幂等。
func (f *fileWatcher) Close() {
	if f == nil {
		return
	}
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	f.closed = true
	for _, t := range f.pending {
		t.Stop()
	}
	f.pending = map[string]*time.Timer{}
	f.opByPath = map[string]string{}
	close(f.done)
	f.mu.Unlock()
	_ = f.w.Close()
}

package platform

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/seven7628/hai-harness/internal/atomicfile"
)

// RegistryVersion 是 artifact_sessions.json 的格式版本。读到别的版本一律按
// 「来自未来/来自旧版」处理：备份 + 从空开始，宁可重建一次会话也不猜字段。
const RegistryVersion = 1

// ArtifactOwner 是平台 record 里的 owner：一个产物有且只有一个 owner 会话。
type ArtifactOwner struct {
	Session  string `json:"session,omitempty"`
	Harness  string `json:"harness,omitempty"`
	Live     bool   `json:"live,omitempty"`
	Assigned string `json:"assigned,omitempty"`
}

// ArtifactRecord 是平台侧的产物记录（`<home>/artifacts/<id>.json`）。
// 只取 Harness 需要的字段；其余字段原样忽略（平台拥有格式）。
type ArtifactRecord struct {
	ID      string         `json:"id"`
	Key     string         `json:"key,omitempty"`
	Title   string         `json:"title,omitempty"`
	Type    string         `json:"type,omitempty"`
	Root    string         `json:"root,omitempty"`
	Project string         `json:"project,omitempty"`
	Owner   *ArtifactOwner `json:"owner,omitempty"`
	Version string         `json:"version,omitempty"`
}

// Item 是 registry 的一项：产物 → 会话绑定（P0_IMPL §6.1）。
type Item struct {
	ArtifactID      string    `json:"artifactId"`
	Key             string    `json:"key"`
	SessionID       string    `json:"sessionId"`
	Title           string    `json:"title"`
	Type            string    `json:"type"`
	Root            string    `json:"root"`
	Project         string    `json:"project,omitempty"`
	OriginSessionID string    `json:"originSessionId,omitempty"`
	Place           string    `json:"place,omitempty"`
	CreatedAt       time.Time `json:"createdAt"`
	LastOpenedAt    time.Time `json:"lastOpenedAt"`
	ArtifactMissing bool      `json:"artifactMissing,omitempty"`
}

// RegistryFile 是 artifact_sessions.json 的落盘结构。
type RegistryFile struct {
	Version int             `json:"version"`
	Items   map[string]Item `json:"items"`
}

// Registry 是 `artifact_sessions.json` 的读写层：单写者（Harness）、原子写、
// 双向索引（key → item、sessionID → key）。
type Registry struct {
	mu        sync.RWMutex
	saveMu    sync.Mutex // 串行化落盘：atomicfile 的 flock 在同一进程内也会互相冲突
	path      string
	items     map[string]Item
	bySession map[string]string
	now       func() time.Time

	issueMu    sync.Mutex
	lastIssue  string
	lastBackup string
}

// NewRegistry 创建 registry；path 为空 = 纯内存（测试）。
func NewRegistry(path string) *Registry {
	return &Registry{
		path:      path,
		items:     map[string]Item{},
		bySession: map[string]string{},
		now:       func() time.Time { return time.Now().UTC() },
	}
}

// Path 返回落盘路径。
func (r *Registry) Path() string { return r.path }

// Issue 返回最近一次 Load 发现的问题（损坏/版本不符/备份路径），空 = 正常。
// 这是给桥接层记日志/doctor 用的：损坏不能静默吞掉。
func (r *Registry) Issue() string {
	r.issueMu.Lock()
	defer r.issueMu.Unlock()
	return r.lastIssue
}

// LastBackup 返回最近一次损坏备份的路径。
func (r *Registry) LastBackup() string {
	r.issueMu.Lock()
	defer r.issueMu.Unlock()
	return r.lastBackup
}

func (r *Registry) setIssue(issue, backup string) {
	r.issueMu.Lock()
	defer r.issueMu.Unlock()
	r.lastIssue = issue
	r.lastBackup = backup
}

// Load 读取注册表。文件不存在 = 空；损坏/版本不符 = 备份成 `.bad.<ts>` 后从空
// 开始（不返回错误：注册表是派生数据，能重建；但 Issue() 会留下证据）。
func (r *Registry) Load() error {
	r.mu.Lock()
	r.items = map[string]Item{}
	r.bySession = map[string]string{}
	r.mu.Unlock()
	r.setIssue("", "")

	if r.path == "" {
		return nil
	}
	data, err := os.ReadFile(r.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return WrapError(CodeDown, "read artifact_sessions.json", err)
	}

	var f RegistryFile
	parseErr := json.Unmarshal(data, &f)
	switch {
	case parseErr != nil:
		backup, berr := backupBadFile(r.path)
		r.setIssue("artifact_sessions.json is corrupt: "+parseErr.Error()+backupNote(berr), backup)
		return nil
	case f.Version != RegistryVersion:
		backup, berr := backupBadFile(r.path)
		r.setIssue("artifact_sessions.json version "+itoa(f.Version)+" != "+itoa(RegistryVersion)+backupNote(berr), backup)
		return nil
	}

	items := map[string]Item{}
	bySession := map[string]string{}
	for key, it := range f.Items {
		if strings.TrimSpace(key) == "" && it.ArtifactID == "" {
			continue
		}
		if it.Key == "" {
			it.Key = key
		}
		if it.Key == "" {
			it.Key = ArtifactKeyOf(it.ArtifactID)
		}
		if it.ArtifactID == "" {
			it.ArtifactID = ArtifactIDOf(it.Key)
		}
		if it.Key == "" {
			continue
		}
		items[it.Key] = it
		if it.SessionID != "" {
			bySession[it.SessionID] = it.Key
		}
	}

	r.mu.Lock()
	r.items = items
	r.bySession = bySession
	r.mu.Unlock()
	return nil
}

// Save 原子写（temp + fsync + rename，0600）。
//
// 调用方只在写操作后调，不要每帧调 —— Put/Bind/ClearSession 已经包含一次 Save。
func (r *Registry) Save() error {
	if r.path == "" {
		return nil
	}
	r.saveMu.Lock()
	defer r.saveMu.Unlock()
	r.mu.RLock()
	f := RegistryFile{Version: RegistryVersion, Items: make(map[string]Item, len(r.items))}
	for k, v := range r.items {
		f.Items[k] = v
	}
	r.mu.RUnlock()

	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return WrapError(CodeUnknown, "marshal artifact_sessions.json", err)
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(r.path), 0o700); err != nil {
		return WrapError(CodeDown, "create platform dir", err)
	}
	if err := atomicfile.ReplaceReader(r.path, bytes.NewReader(data), 0o600); err != nil {
		return WrapError(CodeDown, "write artifact_sessions.json", err)
	}
	return nil
}

// ByKey 按产物 key 查（key 是唯一身份）。
func (r *Registry) ByKey(key string) (Item, bool) {
	if key == "" {
		return Item{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	it, ok := r.items[key]
	return it, ok
}

// ByArtifact 按产物 id 查。
func (r *Registry) ByArtifact(id string) (Item, bool) {
	if id == "" {
		return Item{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, it := range r.items {
		if it.ArtifactID == id {
			return it, true
		}
	}
	return Item{}, false
}

// BySession 按会话 id 查（一个产物会话只绑一个产物）。
func (r *Registry) BySession(sessionID string) (Item, bool) {
	if sessionID == "" {
		return Item{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	key, ok := r.bySession[sessionID]
	if !ok {
		return Item{}, false
	}
	it, ok := r.items[key]
	return it, ok
}

// All 返回全部条目（最近打开在前），供左栏「产物」组使用。
func (r *Registry) All() []Item {
	r.mu.RLock()
	out := make([]Item, 0, len(r.items))
	for _, it := range r.items {
		out = append(out, it)
	}
	r.mu.RUnlock()
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].LastOpenedAt.Equal(out[j].LastOpenedAt) {
			return out[i].LastOpenedAt.After(out[j].LastOpenedAt)
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// NewItem 用平台 record 造一条 registry 项（未落盘）。
func (r *Registry) NewItem(key, sessionID string, rec ArtifactRecord) Item {
	if key == "" {
		key = ArtifactKeyOf(rec.ID)
	}
	id := rec.ID
	if id == "" {
		id = ArtifactIDOf(key)
	}
	now := r.now()
	return Item{
		ArtifactID:   id,
		Key:          key,
		SessionID:    sessionID,
		Title:        rec.Title,
		Type:         rec.Type,
		Root:         rec.Root,
		Project:      rec.Project,
		Place:        "",
		CreatedAt:    now,
		LastOpenedAt: now,
	}
}

// Bind 把平台 record 的字段并进已有/新建的条目（owner 是我们已知的会话时用）。
func (r *Registry) Bind(key, sessionID string, rec ArtifactRecord) (Item, error) {
	if key == "" {
		return Item{}, &Error{Code: CodeInvalidArg, Msg: "registry.Bind: empty key"}
	}
	r.mu.RLock()
	it, ok := r.items[key]
	r.mu.RUnlock()
	if !ok {
		it = r.NewItem(key, sessionID, rec)
	} else {
		if it.CreatedAt.IsZero() {
			it.CreatedAt = r.now()
		}
		if it.Root == "" {
			it.Root = rec.Root
		}
		if it.Project == "" {
			it.Project = rec.Project
		}
		if it.Title == "" {
			it.Title = rec.Title
		}
		if it.Type == "" {
			it.Type = rec.Type
		}
	}
	it.SessionID = sessionID
	if err := r.Put(it); err != nil {
		return Item{}, err
	}
	return it, nil
}

// Put 更新索引并落盘。会话换了 = 旧会话的 session 索引必须删掉，
// 否则「已删除会话仍收到 wake」。
func (r *Registry) Put(it Item) error {
	if it.Key == "" {
		it.Key = ArtifactKeyOf(it.ArtifactID)
	}
	if it.Key == "" {
		return &Error{Code: CodeInvalidArg, Msg: "registry.Put: item has neither key nor artifactId"}
	}
	if it.ArtifactID == "" {
		it.ArtifactID = ArtifactIDOf(it.Key)
	}

	r.mu.Lock()
	old, had := r.items[it.Key]
	if had {
		if it.CreatedAt.IsZero() {
			it.CreatedAt = old.CreatedAt
		}
		if it.LastOpenedAt.IsZero() {
			it.LastOpenedAt = old.LastOpenedAt
		}
		if old.SessionID != "" && old.SessionID != it.SessionID {
			delete(r.bySession, old.SessionID)
		}
	}
	if it.CreatedAt.IsZero() {
		it.CreatedAt = r.now()
	}
	if it.LastOpenedAt.IsZero() {
		it.LastOpenedAt = it.CreatedAt
	}
	r.items[it.Key] = it
	if it.SessionID != "" {
		r.bySession[it.SessionID] = it.Key
	} else {
		// sessionId 被清空（会话删除）→ 反向索引不能留着。
		for sid, key := range r.bySession {
			if key == it.Key {
				delete(r.bySession, sid)
			}
		}
	}
	r.mu.Unlock()
	return r.Save()
}

// SetKey 是 session.attach 回包校准：平台给的 key 才是权威（可能与我们算的不同）。
// 若 key 不存在但该会话已绑定过别的 key，则把条目改键。
func (r *Registry) SetKey(sessionID, key string) error {
	if sessionID == "" || key == "" {
		return nil
	}
	changed := false
	r.mu.Lock()
	if it, ok := r.items[key]; ok {
		it.SessionID = sessionID
		r.items[key] = it
		r.bySession[sessionID] = key
		changed = true
	} else if oldKey, ok := r.bySession[sessionID]; ok && oldKey != key {
		if it, ok := r.items[oldKey]; ok {
			delete(r.items, oldKey)
			it.Key = key
			if it.ArtifactID == "" {
				it.ArtifactID = ArtifactIDOf(key)
			}
			r.items[key] = it
			r.bySession[sessionID] = key
			changed = true
		}
	}
	r.mu.Unlock()
	if !changed {
		return nil
	}
	return r.Save()
}

// Touch 更新 lastOpenedAt（每次 view.open 一次）。
func (r *Registry) Touch(key string) error {
	r.mu.Lock()
	it, ok := r.items[key]
	if !ok {
		r.mu.Unlock()
		return nil
	}
	it.LastOpenedAt = r.now()
	r.items[key] = it
	r.mu.Unlock()
	return r.Save()
}

// SetPlace 记录浏览位置（P0 不做 1 次/秒节流；调用方按需调）。
func (r *Registry) SetPlace(key, place string) error {
	r.mu.Lock()
	it, ok := r.items[key]
	if !ok {
		r.mu.Unlock()
		return nil
	}
	if it.Place == place {
		r.mu.Unlock()
		return nil
	}
	it.Place = place
	r.items[key] = it
	r.mu.Unlock()
	return r.Save()
}

// MarkMissing 标记产物已被删除（会话保留、聊天记录不删）。
func (r *Registry) MarkMissing(key string) error {
	r.mu.Lock()
	it, ok := r.items[key]
	if !ok {
		r.mu.Unlock()
		return nil
	}
	it.ArtifactMissing = true
	r.items[key] = it
	r.mu.Unlock()
	return r.Save()
}

// ClearSession 处理会话删除：只清 sessionId，**不删 item**、不置 artifactMissing。
// 产物仍可按 key 打开；下次 Ensure 建新会话 + adopt。
func (r *Registry) ClearSession(sessionID string) error {
	if sessionID == "" {
		return nil
	}
	r.mu.Lock()
	key, ok := r.bySession[sessionID]
	delete(r.bySession, sessionID)
	if ok {
		if it, exists := r.items[key]; exists {
			it.SessionID = ""
			r.items[key] = it
		}
	}
	r.mu.Unlock()
	if !ok {
		return nil
	}
	return r.Save()
}

// Delete 彻底移除一条（产物从库删除且用户选择清除时用；默认不要调）。
func (r *Registry) Delete(key string) error {
	r.mu.Lock()
	it, ok := r.items[key]
	delete(r.items, key)
	if ok && it.SessionID != "" {
		if cur, exists := r.bySession[it.SessionID]; exists && cur == key {
			delete(r.bySession, it.SessionID)
		}
	}
	r.mu.Unlock()
	if !ok {
		return nil
	}
	return r.Save()
}

// ---------------- 平台 record 读取 ----------------

// ReadArtifactRecord 读 `<home>/artifacts/<id>.json`。
//
// TODO(P1): 记录缺失时回退到平台 Library API（`GET artifact?id=`），P0 只读文件。
func ReadArtifactRecord(home, id string) (ArtifactRecord, error) {
	if id == "" {
		return ArtifactRecord{}, &Error{Code: CodeInvalidArg, Msg: "empty artifact id"}
	}
	path := filepath.Join(home, "artifacts", id+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ArtifactRecord{}, &Error{
				Code:  CodeNotFound,
				Msg:   "artifact record not found: " + id,
				Fix:   "产物可能已删除，或 OPEN_ARTIFACT_HOME 不是同一个",
				Cause: err,
			}
		}
		return ArtifactRecord{}, WrapError(CodeDown, "read artifact record "+id, err)
	}
	var rec ArtifactRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return ArtifactRecord{}, WrapError(CodeUnknown, "parse artifact record "+id, err)
	}
	if rec.ID == "" {
		rec.ID = id
	}
	if rec.Key == "" {
		rec.Key = ArtifactKeyOf(rec.ID)
	}
	return rec, nil
}

func readRecord(home, id string) (ArtifactRecord, error) { return ReadArtifactRecord(home, id) }

// ---------------- 内部 ----------------

// backupBadFile 把坏文件复制成 `<path>.bad.<ts>`，原文件保留（不删：用户可能要救）。
func backupBadFile(path string) (string, error) {
	ts := time.Now().UTC().Format("20060102T150405Z")
	backup := path + ".bad." + ts
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(backup, data, 0o600); err != nil {
		return "", err
	}
	return backup, nil
}

func backupNote(err error) string {
	if err == nil {
		return ""
	}
	return " (backup failed: " + err.Error() + ")"
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var b []byte
	for v > 0 {
		b = append([]byte{byte('0' + v%10)}, b...)
		v /= 10
	}
	return string(b)
}

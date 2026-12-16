package main

// 桥接层的媒体库装配（2026-12-10，图像输出）。
//
// 三件事都在这里：
//  1. 进程级媒体库单例（~/.go-code/media）+ 启动时的一次 stop-the-world 回收；
//  2. image_gen 工具的后端解析（settings.image_gen → 自动发现可生图模型 → 不注册）；
//  3. 媒体引用 → 磁盘绝对路径（渲染层要 hai-media:// URL 时的唯一入口）。
//
// 为什么后端「没配就不注册工具」：注册一个注定返回 media_unsupported 的工具只会让
// 模型白耗一轮 tool call（与 registerOfficeTools 的「kit 不可用则不注册」同一条纪律）。

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/media"
	"github.com/seven7628/hai-harness/provider"
	"github.com/seven7628/hai-harness/tools"
	"github.com/seven7628/hai-harness/tools/builtin"
)

var (
	sharedMediaMu   sync.Mutex
	sharedMediaVal  *media.Store
	sharedMediaRoot string
)

// sharedMediaStore 进程级媒体库（~/.go-code/media）。
// 首次取用时打开，并跑一次启动回收（stop-the-world：此时还没有任何会话在接受命令）。
// 打不开（权限/磁盘）→ 返回 nil 并在 stderr 如实报错：媒体输出会以 media_unsupported
// 失败（不静默丢图），但文本对话不受影响。
//
// 缓存按「当前根」判定而不是 sync.Once：APP 数据目录可变（测试隔离 appDataDirOverride
// 按用例切换），缓存住第一个根会让后续用例拿到已删除目录里的 store。
func sharedMediaStore() *media.Store {
	dir := mediaDir()
	sharedMediaMu.Lock()
	defer sharedMediaMu.Unlock()
	if sharedMediaVal != nil && sharedMediaRoot == dir {
		return sharedMediaVal
	}
	st, err := media.Open(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "⚠ 媒体库不可用（%s）: %v\n", dir, err)
		sharedMediaVal, sharedMediaRoot = nil, dir
		return nil
	}
	sharedMediaVal, sharedMediaRoot = st, dir
	runStartupMediaGC(st)
	return st
}

// runStartupMediaGC 启动回收。
//
// 为什么只在启动时跑（设计文档 §6.4 第 3 条，照抄 Docker registry 的警告）：
// GC 期间若有新写入，可能误删刚落盘、引用还没写进会话历史的资产。
// 根集合 = 会话历史 + 事件日志 + exported.jsonl 里出现过的所有 sha。
// HAI_MEDIA_GC=dry-run 只报告不删。
func runStartupMediaGC(st *media.Store) {
	roots := collectMediaRoots()
	dry := strings.EqualFold(strings.TrimSpace(os.Getenv("HAI_MEDIA_GC")), "dry-run")
	res, err := media.Sweep(st, media.SweepOptions{Roots: roots, Now: time.Now(), DryRun: dry})
	if err != nil {
		fmt.Fprintf(os.Stderr, "⚠ 媒体回收失败（已跳过，不影响使用）: %v\n", err)
		return
	}
	if dry {
		fmt.Fprintf(os.Stderr, "[media] gc dry-run: scanned=%d kept=%d too_young=%d would_delete=%d (%d bytes) tmp=%d skipped=%d\n",
			res.Scanned, res.Kept, res.TooYoung, res.Deleted, res.DeletedBytes, res.TmpRemoved, res.Skipped)
		return
	}
	if res.Deleted > 0 || res.TmpRemoved > 0 {
		fmt.Fprintf(os.Stderr, "[media] gc: scanned=%d kept=%d too_young=%d deleted=%d (%d bytes) tmp=%d skipped=%d\n",
			res.Scanned, res.Kept, res.TooYoung, res.Deleted, res.DeletedBytes, res.TmpRemoved, res.Skipped)
	}
}

// mediaSHARegex 媒体引用在 jsonl 里的落盘形状（core.MediaRef.SHA256 → "sha256":"<64 hex>"）。
// 用正则而不是解 JSON：事件日志一行可以到几 MB（tool_run_end），逐行 Unmarshal 既慢又
// 不能跳过坏行；sha 的形状是固定的，扫字节足够且能容忍半截/损坏行。
var mediaSHARegex = regexp.MustCompile(`"sha256"\s*:\s*"([0-9a-f]{64})"`)

// collectMediaRoots 扫 sessions/ 与 events/ 下所有 jsonl，收集被引用的 sha 集合。
// 读不了的目录/文件跳过（证明不了是死的就不删 —— 宁可多留，不可误删）。
func collectMediaRoots() map[string]struct{} {
	roots := map[string]struct{}{}
	base := appDataDir()
	for _, sub := range []string{"sessions", "events"} {
		dir := filepath.Join(base, sub)
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".jsonl") {
				return nil
			}
			scanMediaSHAs(p, roots)
			return nil
		})
	}
	// 用户显式保存/导出的资产永远不进候选（那里只记 sha）。
	if raw, err := os.ReadFile(filepath.Join(mediaDir(), "exported.jsonl")); err == nil {
		for _, m := range mediaSHARegex.FindAllSubmatch(raw, -1) {
			roots[string(m[1])] = struct{}{}
		}
	}
	return roots
}

// scanMediaSHAs 分块扫一个 jsonl 文件（4MB 块 + 256B 重叠，内存有界）。
func scanMediaSHAs(path string, roots map[string]struct{}) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	const chunk = 4 << 20
	const overlap = 256
	buf := make([]byte, chunk+overlap)
	carry := 0
	for {
		n, rerr := f.Read(buf[carry:])
		if n == 0 {
			break // EOF（或异常短读）：不空转
		}
		total := carry + n
		for _, m := range mediaSHARegex.FindAllSubmatch(buf[:total], -1) {
			roots[string(m[1])] = struct{}{}
		}
		// 保留尾部 overlap 字节：跨块的 sha 不会被切成两半。
		if total > overlap {
			copy(buf[:overlap], buf[total-overlap:total])
			carry = overlap
		} else {
			carry = total
		}
		if rerr != nil {
			break
		}
	}
}

// imageGenSettings settings.json 的顶层 image_gen 段（可选）：
//
//	"image_gen": {"backend":"openai","provider":"openai","model":"gpt-image-1"}
//	"image_gen": {"backend":"comfyui","base_url":"http://127.0.0.1:8188","checkpoint":"sd.safetensors"}
type imageGenSettings struct {
	Backend    string `json:"backend"`    // openai | comfyui
	Provider   string `json:"provider"`   // backend=openai 时用的 provider 名（缺省 openai）
	Model      string `json:"model"`      // backend=openai 时的模型名（缺省 gpt-image-1）
	BaseURL    string `json:"base_url"`   // comfyui 的地址 / 覆盖 openai 端点
	APIKey     string `json:"api_key"`    // 仅测试/自建端点：一般走 provider 的 key
	Checkpoint string `json:"checkpoint"` // comfyui 的 checkpoint（空 = 自动取第一个）
	Steps      int    `json:"steps"`      // comfyui 采样步数（0 = 20）
}

func loadImageGenSettings() imageGenSettings {
	raw, err := os.ReadFile(homeCfgPath("settings.json"))
	if err != nil {
		return imageGenSettings{}
	}
	var outer struct {
		ImageGen imageGenSettings `json:"image_gen"`
	}
	if json.Unmarshal(raw, &outer) != nil {
		return imageGenSettings{}
	}
	return outer.ImageGen
}

// imageBackendFor 解析会话装配用的图像生成后端。返回 nil = 不注册 image_gen 工具。
//
// 顺序：settings.image_gen 显式配置 → 自动发现（第一个声明/推测可生图的已配置模型，
// openai 优先）。自动发现要求该 provider 有 base_url（预设自带或用户填的），
// 且有 key（或显式本地端点）。
func (pc *providerConfig) imageBackendFor() media.ImageBackend {
	cfg := loadImageGenSettings()
	switch strings.ToLower(strings.TrimSpace(cfg.Backend)) {
	case "comfyui":
		base := strings.TrimSpace(cfg.BaseURL)
		if base == "" {
			base = media.DefaultComfyUIBaseURL
		}
		return &media.ComfyUIBackend{BaseURL: base, Checkpoint: cfg.Checkpoint, Steps: cfg.Steps}
	case "openai":
		prov := strings.TrimSpace(cfg.Provider)
		if prov == "" {
			prov = "openai"
		}
		return &media.OpenAIImagesBackend{
			BaseURL:   pc.openAIImageBaseURL(prov, cfg.BaseURL),
			APIKey:    firstNonEmpty(cfg.APIKey, pc.keyLocked(prov)),
			ModelName: strings.TrimSpace(cfg.Model),
		}
	}
	// 自动发现。
	for _, prov := range pc.imageCandidateProviders() {
		base := pc.openAIImageBaseURL(prov, "")
		if base == "" {
			continue
		}
		key := pc.keyLocked(prov)
		models := pc.configuredModels(prov)
		for _, m := range models {
			if !pc.modelOutputsImage(prov, m) {
				continue
			}
			// 没有 key 且不是自定义端点（host 不是官方）就不猜（会 401 白跑一轮）。
			if key == "" && !isLocalHTTPURL(base) && pc.baseURLOf(prov) == "" {
				continue
			}
			return &media.OpenAIImagesBackend{BaseURL: base, APIKey: key, ModelName: m}
		}
	}
	return nil
}

// imageCandidateProviders 自动发现顺序：openai 优先，其余按名字排序（确定性）。
func (pc *providerConfig) imageCandidateProviders() []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, p := range pc.configuredProviders() {
		if p == "openai" {
			add(p)
		}
	}
	var rest []string
	for _, p := range pc.configuredProviders() {
		if p != "openai" {
			rest = append(rest, p)
		}
	}
	sort.Strings(rest)
	for _, p := range rest {
		add(p)
	}
	return out
}

// modelOutputsImage 该 provider 下的这个模型是否声明/推测可生图
// （端点自描述 > 注册表声明 > 按 id 推测）。
func (pc *providerConfig) modelOutputsImage(prov, model string) bool {
	pc.mu.Lock()
	ep, hasEP := pc.endpointMeta[prov][model]
	pc.mu.Unlock()
	if hasEP && hasStringIn(ep.Outputs, "image") {
		return true
	}
	if pc.registry != nil {
		if info, ok := pc.registry.Resolve(prov, model); ok {
			if hasStringIn(info.EffectiveOutputs(), "image") {
				return true
			}
		}
	}
	return false
}

// openAIImageBaseURL 端点 base_url：用户覆盖 > 预设默认。
func (pc *providerConfig) openAIImageBaseURL(prov, override string) string {
	if s := strings.TrimSpace(override); s != "" {
		return s
	}
	if s := strings.TrimSpace(pc.baseURLOf(prov)); s != "" {
		return s
	}
	if preset := provider.FindProviderPreset(prov); preset != nil {
		return preset.BaseURL
	}
	return ""
}

func isLocalHTTPURL(u string) bool {
	low := strings.ToLower(u)
	return strings.HasPrefix(low, "http://127.0.0.1") || strings.HasPrefix(low, "http://localhost") || strings.HasPrefix(low, "http://[::1]")
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func hasStringIn(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// registerImageGenTool 把 image_gen 注册进会话引擎（后端没配则不注册）。
// workspace = 参考图路径解析锚点（image_gen 的 reference 可以传工作区内图片路径）。
func (m *manager) registerImageGenTool(eng *tools.Engine, workspace string) {
	if eng == nil {
		return
	}
	st := sharedMediaStore()
	if st == nil {
		return
	}
	backend := m.provCfg.imageBackendFor()
	if backend == nil {
		return
	}
	eng.RegisterTool(context.Background(), builtin.NewImageGenTool(st, backend).WithWorkspaceRoot(workspace))
}

// importUserImageBlocks 把用户输入里的内联图片（data URL）登记进媒体库，并在块上
// 挂 Ref/Placeholder/Wire（P2 图生图，2026-12-16）。
//
// 为什么必须登记：模型要编辑用户刚贴的图，就得在 image_gen 的 reference 里指向它
// —— 唯一稳定标识是媒体库的 `med_<sha16>`。登记后线上展开（agents/media_wire.go）
// 会在用户图片前加一行带 med_id 的占位符，模型据此传 reference。
//
// 不改写 Content：UI/事件重放仍按 data URL 渲染（旧形状），线上字节也保持不变
// （materialize 对 Content != "" 的 inline 块原样放行）。登记失败（磁盘满/权限）
// 不阻断用户消息：原样发送（旧行为）并在 stderr 留痕。
func importUserImageBlocks(blocks []core.Content) {
	st := sharedMediaStore()
	if st == nil || len(blocks) == 0 {
		return
	}
	for i := range blocks {
		c := &blocks[i]
		if c.Type != core.ContentTypeImage || c.Ref != nil {
			continue
		}
		if !strings.HasPrefix(strings.TrimSpace(c.Content), "data:") {
			continue
		}
		data, ok := decodeImageDataURL(c.Content)
		if !ok {
			continue
		}
		// 以像素字节为准判定 mime（不信任声明）：非 png/jpeg/webp/gif 一律跳过，
		// 保持旧行为（交给上游决定）—— 绝不把一段非图片字节当 png 存进媒体库。
		mime := media.SniffImageMime(data)
		if mime == "" || core.MediaExt(mime) == "" {
			continue
		}
		origin := &core.MediaOrigin{Source: "uploaded", At: time.Now().UnixMilli()}
		ref, err := ensureUserMediaRef(st, data, mime, "uploaded image", origin)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[media] import user image failed: %v\n", err)
			continue
		}
		c.Ref = &ref
		if c.Placeholder == "" {
			c.Placeholder = media.RenderPlaceholder(ref)
		}
		if c.Wire == "" {
			c.Wire = core.WireInline
		}
	}
}

// ensureUserMediaRef 内容已在库里就复用（避免每轮重发同一附件给 index.jsonl 追加
// 一堆重复记录），不在才 Put。
func ensureUserMediaRef(st *media.Store, data []byte, mime, alt string, origin *core.MediaOrigin) (core.MediaRef, error) {
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	if rec, ok := st.LookupID(core.MediaIDOf(sha)); ok && rec.SHA == sha && st.Exists(sha) {
		recMime := rec.Mime
		if recMime == "" {
			recMime = mime
		}
		if ref, err := core.NewMediaRef(sha, recMime, int64(len(data)), alt); err == nil {
			ref.Width, ref.Height = rec.Width, rec.Height
			// Origin 随引用回传（与 Put 同一口径）：占位符的来源标签/重新生成依赖它；
			// 旧记录没有 Origin 时补上本次的 uploaded 来源，绝不让它退化成 generated。
			ref.Origin = rec.Origin
			if ref.Origin == nil {
				ref.Origin = origin
			}
			return ref, nil
		}
	}
	return st.Put(context.Background(), data, mime, alt, origin)
}

// decodeImageDataURL 解析 `data:<mime>;base64,<data>`（mime 由调用方按字节嗅探）。
func decodeImageDataURL(s string) ([]byte, bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "data:") {
		return nil, false
	}
	comma := strings.IndexByte(s, ',')
	if comma < 0 {
		return nil, false
	}
	meta := s[len("data:"):comma]
	parts := strings.Split(meta, ";")
	if len(parts) < 2 {
		return nil, false
	}
	isB64 := false
	for _, p := range parts[1:] {
		if strings.EqualFold(strings.TrimSpace(p), "base64") {
			isB64 = true
			break
		}
	}
	if !isB64 {
		return nil, false
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s[comma+1:]))
	if err != nil || len(data) == 0 {
		return nil, false
	}
	return data, true
}

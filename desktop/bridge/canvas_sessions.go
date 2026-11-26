// canvas_sessions.go —— 产物会话（Canvas Session）：`artifactId → session` 的持久绑定。
//
// 为什么需要它：产物/画布是**全局库**里的文档（`~/.go-code/artifacts`，跨工作区共享），
// 而画布上的 Ask Agent 原先复用了「用户当前选中的项目会话」——两件不同归属的东西叠在
// 一起，结果是：一句画布请求写进了某个项目的会话历史，而那块画布到底由谁在改、改过
// 几轮，谁也说不清。本文件把归属钉在**文档**上：一块画布/一个产物 = 一个会话。
//
// 三条纪律：
//  1. **绑定跟着文档走**：键是 artifactId，不是「当前选中的会话」也不是「当前打开的板」
//     —— 一块板上可能同时存在画布切换器、多个产物标签，只有 artifactId 是唯一身份；
//  2. **会话是普通会话**：走 `m.create` 的完整装配（全局 settings.json 里的模型/工具/
//     技能/MCP 一条不少），不设任何限制档位 —— 「画布会话吃全局设置」是需求，不是巧合；
//  3. **可重建**：会话被用户删了、工作区没了，绑定必须能自愈（下一次 Ask 重新建一个），
//     而不是把一个死 id 永远钉在文档上。
//
// 与 session_titles.go / session_manual_titles.go 同一套模式（独立文件 + 内存缓存）：
// 会话本身的数据在 sessions/ 下，这里只存「谁是谁」这张极小的映射表。
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const canvasSessionsFileName = "canvas_sessions.json"

// canvasSessionsFile 绑定表路径（全局：产物库是全局的，绑定也必须是全局的）。
func canvasSessionsFile() string {
	return filepath.Join(appDataDir(), canvasSessionsFileName)
}

// CanvasBinding 一条「产物 → 会话」绑定。
//
// 为什么连 workspace 一起记：会话是**按工作区**存放的（`sessions/<wsKey>/<sid>.jsonl`），
// 而产物是全局的。只记 sid 的话，用户切到另一个项目后回来，我们既找不到那个会话，
// 也说不清它属于哪个项目 —— 绑定时钉下的 workspace 就是"这个会话住在哪"的唯一答案。
type CanvasBinding struct {
	SessionID string `json:"session_id"`
	Workspace string `json:"workspace"`
	Title     string `json:"title,omitempty"`
	UpdatedAt int64  `json:"updated_at,omitempty"`
}

type canvasSessionsStore struct {
	mu     sync.Mutex
	cache  map[string]CanvasBinding
	loaded bool
}

var canvasSessions = &canvasSessionsStore{}

type canvasSessionsFileData struct {
	// artifactId → binding（不要数组：查表是唯一用法，且能天然去重）
	Bindings map[string]CanvasBinding `json:"bindings"`
}

func (s *canvasSessionsStore) loadLocked() {
	if s.loaded {
		return
	}
	s.loaded = true
	s.cache = map[string]CanvasBinding{}
	data, err := os.ReadFile(canvasSessionsFile())
	if err != nil {
		return
	}
	var f canvasSessionsFileData
	if json.Unmarshal(data, &f) != nil || f.Bindings == nil {
		return
	}
	for id, b := range f.Bindings {
		if id == "" || b.SessionID == "" {
			continue
		}
		s.cache[id] = b
	}
}

func (s *canvasSessionsStore) writeLocked() {
	dir := filepath.Dir(canvasSessionsFile())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	data, err := json.Marshal(canvasSessionsFileData{Bindings: s.cache})
	if err != nil {
		return
	}
	_ = os.WriteFile(canvasSessionsFile(), data, 0o600)
}

// get 取某产物的绑定（没有 = false）。
func (s *canvasSessionsStore) get(artifactID string) (CanvasBinding, bool) {
	if artifactID == "" {
		return CanvasBinding{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	b, ok := s.cache[artifactID]
	return b, ok
}

// artifactOf 反查：会话属于哪个产物（listSessions 给左栏打标用）。
//
// 遍历是 O(n) 且 n = 画布数量（个位数～几十），比维护第二张反向表更不容易漂移：
// 反向表一旦漏写一次 unbind，就会留下一个"已经是普通会话了却还挂着画布标"的幽灵。
func (s *canvasSessionsStore) artifactOf(sessionID string) string {
	if sessionID == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	for artifactID, b := range s.cache {
		if b.SessionID == sessionID {
			return artifactID
		}
	}
	return ""
}

// bind 写/覆盖绑定（同一产物重复 bind = 覆盖，不留旧会话）。
func (s *canvasSessionsStore) bind(artifactID, sessionID, workspace, title string) CanvasBinding {
	if artifactID == "" || sessionID == "" {
		return CanvasBinding{}
	}
	b := CanvasBinding{SessionID: sessionID, Workspace: workspace, Title: title, UpdatedAt: time.Now().UnixMilli()}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	s.cache[artifactID] = b
	s.writeLocked()
	return b
}

// unbindSession 会话被删 → 解绑（返回被解绑的 artifactId，空 = 本来就不是画布会话）。
func (s *canvasSessionsStore) unbindSession(sessionID string) string {
	if sessionID == "" {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	for artifactID, b := range s.cache {
		if b.SessionID != sessionID {
			continue
		}
		delete(s.cache, artifactID)
		s.writeLocked()
		return artifactID
	}
	return ""
}

// canvasBindingUsableWS 判断一条绑定是否还能用：能用就回它所属的工作区，不能用回空串。
//
// 三种"不能用"都要覆盖，缺一个就会把一个死 id 永远钉在文档上：
//   - workspace 没记（早期/手改坏的文件）；
//   - 工作区目录已被删/移走（项目没了，会话目录也跟着没了）；
//   - 会话既不在进程内、磁盘上也没有 .jsonl（用户删了会话 / 目录被清）。
func (m *manager) canvasBindingUsableWS(b CanvasBinding) string {
	if b.Workspace == "" || b.SessionID == "" {
		return ""
	}
	if fi, err := os.Stat(b.Workspace); err != nil || !fi.IsDir() {
		return ""
	}
	if m.get(b.Workspace, b.SessionID) != nil {
		return b.Workspace
	}
	ws := m.runtime(b.Workspace)
	if ws == nil {
		return ""
	}
	if _, err := os.Stat(filepath.Join(ws.storeDir, b.SessionID+".jsonl")); err != nil {
		return ""
	}
	return b.Workspace
}

// canvasSessionCommand `canvas_session`：取某产物的会话；没有（或已失效）就新建并绑定。
//
// 顺序是**先校验再建会话**：建会话要装配引擎（读 settings、挂工具、开 record），
// 参数不对时白建一个空会话会直接出现在左栏，用户删都来不及。
//
// 复用判定刻意放宽到「磁盘上有这个会话」：进程重启后画布会话没有 live 实例，
// 但只要 sessions/<wsKey>/<sid>.jsonl 还在，它就是同一个会话 —— Ask 应该接着往里写，
// 而不是每次重启都新开一个（那会让"画布的对话历史"变成一串碎片）。
func (m *manager) canvasSessionCommand(c command) {
	artifactID := strings.TrimSpace(str(c.Payload, "artifact_id"))
	if artifactID == "" {
		m.respCode(c, false, "artifact_id 为空（画布会话必须绑定产物）", codeArtifactBadRequest, nil)
		return
	}
	ws := strings.TrimSpace(str(c.Payload, "workspace"))
	if ws == "" {
		m.respCode(c, false, "workspace 为空（画布会话必须落在某个工作区）", codeArtifactBadRequest, nil)
		return
	}
	title := strings.TrimSpace(str(c.Payload, "title"))
	if title == "" {
		title = "画布会话"
	}
	if len([]rune(title)) > 80 {
		title = string([]rune(title)[:80])
	}

	replaced := false
	if b, ok := canvasSessions.get(artifactID); ok {
		if bindWS := m.canvasBindingUsableWS(b); bindWS != "" {
			// 绑定还在：标题跟着画布重命名走（用户把板改名了，会话名也该跟着），
			// 但会话身份、历史、工作区一个字都不变。
			if title != b.Title {
				sessionManualTitles.set(workspaceKey(bindWS), b.SessionID, title)
				b = canvasSessions.bind(artifactID, b.SessionID, bindWS, title)
			}
			m.resp(c, true, "", map[string]any{
				"session_id": b.SessionID,
				"workspace":  bindWS,
				"title":      b.Title,
				"created":    false,
				"replaced":   false,
				"sessions":   m.listSessions(bindWS),
			})
			return
		}
		// 死绑定（会话被删 / 工作区没了）：解掉再重建，并如实告诉前端"换了一个"。
		canvasSessions.unbindSession(b.SessionID)
		replaced = true
	}

	id := m.genID()
	if _, err := m.create(ws, id, ""); err != nil {
		m.resp(c, false, "创建画布会话失败: "+err.Error(), nil)
		return
	}
	// 手动标题（不是 AI 标题）：画布会话的名字由画布决定，不该被"首条输入生成标题"
	// 改写 —— 用户看到的是「画布 · 首页改版」，而不是一段 prompt 的开头。
	sessionManualTitles.set(workspaceKey(ws), id, title)
	b := canvasSessions.bind(artifactID, id, ws, title)
	m.resp(c, true, "", map[string]any{
		"session_id": b.SessionID,
		"workspace":  b.Workspace,
		"title":      b.Title,
		"created":    true,
		"replaced":   replaced,
		"sessions":   m.listSessions(ws),
	})
}

// resetCanvasSessionsForTest 清空内存缓存（测试隔离用；生产没有调用点）。
//
// 只清内存、不碰磁盘：测试用各自的 appDataDir 临时目录隔离（见 canvas_sessions_test 的
// canvasReset），在这里删文件会让「没设置 override」的用例去删真实用户配置目录。
func resetCanvasSessionsForTest() {
	canvasSessions.mu.Lock()
	defer canvasSessions.mu.Unlock()
	canvasSessions.cache = nil
	canvasSessions.loaded = false
}

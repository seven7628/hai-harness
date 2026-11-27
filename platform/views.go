package platform

import (
	"sort"
	"sync"
	"time"
)

// Saved 状态（Shell 的 saved 消息）。reconnecting 由宿主在断线时置位。
const (
	SavedSaved        = "saved"
	SavedSaving       = "saving"
	SavedUnsaved      = "unsaved"
	SavedReconnecting = "reconnecting"
	SavedReadonly     = "readonly"
)

// ViewEntry 是一个已打开的产物视图：viewId → artifactId/title/session/place/saved/leave。
//
// 这是**运行时**登记表，不持久化：ticket（embed_url）是一次性的，进程重启后
// 必须重新 view.open（见 §4.5）。
type ViewEntry struct {
	ViewID         string    `json:"viewId"`
	ArtifactID     string    `json:"artifactId"`
	Title          string    `json:"title,omitempty"`
	Session        string    `json:"session,omitempty"`
	Place          string    `json:"place,omitempty"`
	Saved          string    `json:"saved,omitempty"`
	LeaveLosesWork bool      `json:"leaveLosesWork,omitempty"`
	Ready          bool      `json:"ready,omitempty"`
	EmbedURL       string    `json:"embedUrl,omitempty"`
	Remote         *Remote   `json:"remote,omitempty"`
	OpenedAt       time.Time `json:"openedAt"`
}

// ViewRegistry 是 view 注册表。读多写少，读写锁；All() 返回快照（调用方随便改）。
type ViewRegistry struct {
	mu     sync.RWMutex
	byView map[string]*ViewEntry
	order  []string
}

// NewViewRegistry 建一个空注册表。
func NewViewRegistry() *ViewRegistry {
	return &ViewRegistry{byView: map[string]*ViewEntry{}}
}

func (r *ViewRegistry) ensure() {
	if r.byView == nil {
		r.byView = map[string]*ViewEntry{}
	}
}

// Add 登记一个 view。同一 viewId 重复 Add 视为更新（不重复占位）。
func (r *ViewRegistry) Add(v ViewEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ensure()
	if v.OpenedAt.IsZero() {
		v.OpenedAt = time.Now().UTC()
	}
	if old, ok := r.byView[v.ViewID]; ok {
		// 保留老条目的 place/saved（Shell 还没发新状态时不能清空）。
		if v.Place == "" {
			v.Place = old.Place
		}
		if v.Saved == "" {
			v.Saved = old.Saved
		}
		if v.Session == "" {
			v.Session = old.Session
		}
		v.OpenedAt = old.OpenedAt
		*r.byView[v.ViewID] = v
		return
	}
	cp := v
	r.byView[v.ViewID] = &cp
	r.order = append(r.order, v.ViewID)
}

// Replace 用新 ticket 替换旧 view（重连后 ticket 全部失效）。
// 返回新条目与是否命中旧条目；旧 viewId 不再有效。
func (r *ViewRegistry) Replace(oldViewID, newViewID, embedURL string) (ViewEntry, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ensure()
	old, ok := r.byView[oldViewID]
	if !ok {
		return ViewEntry{}, false
	}
	next := *old
	next.ViewID = newViewID
	next.EmbedURL = embedURL
	next.Ready = false
	next.Saved = SavedReconnecting
	delete(r.byView, oldViewID)
	r.byView[newViewID] = &next
	for i, id := range r.order {
		if id == oldViewID {
			r.order[i] = newViewID
			break
		}
	}
	return next, true
}

// Get 取一个 view 的快照。
func (r *ViewRegistry) Get(viewID string) (ViewEntry, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	v, ok := r.byView[viewID]
	if !ok {
		return ViewEntry{}, false
	}
	return *v, true
}

// Has 判断某产物是否已经开着（按 artifactId，不是 viewId）。
func (r *ViewRegistry) Has(artifactID string) bool {
	_, ok := r.ByArtifact(artifactID)
	return ok
}

// ByArtifact 按产物 id 找 view（一个产物在一个进程里最多一个 view）。
func (r *ViewRegistry) ByArtifact(artifactID string) (ViewEntry, bool) {
	if artifactID == "" {
		return ViewEntry{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, id := range r.order {
		if v, ok := r.byView[id]; ok && v.ArtifactID == artifactID {
			return *v, true
		}
	}
	return ViewEntry{}, false
}

// Ready 标记 Shell 已就绪（shell_ready）。
func (r *ViewRegistry) Ready(viewID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if v, ok := r.byView[viewID]; ok {
		v.Ready = true
		return true
	}
	return false
}

// IsReady 返回 Shell 是否已就绪。
func (r *ViewRegistry) IsReady(viewID string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if v, ok := r.byView[viewID]; ok {
		return v.Ready
	}
	return false
}

// SetSaved 记录 Shell 的保存状态。
func (r *ViewRegistry) SetSaved(viewID, state string, leaveLosesWork bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if v, ok := r.byView[viewID]; ok {
		if state != "" {
			v.Saved = state
		}
		v.LeaveLosesWork = leaveLosesWork
		return true
	}
	return false
}

// Saved 取保存状态（关标签前的确认依据）。
func (r *ViewRegistry) Saved(viewID string) (string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if v, ok := r.byView[viewID]; ok {
		return v.Saved, v.LeaveLosesWork
	}
	return "", false
}

// SetPlace 记录浏览位置（slide-3、cell:Sheet1!A1…），重开时 goto 回去。
func (r *ViewRegistry) SetPlace(viewID, place string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if v, ok := r.byView[viewID]; ok {
		v.Place = place
		return true
	}
	return false
}

// Place 取浏览位置（空 = 没有）。
func (r *ViewRegistry) Place(viewID string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if v, ok := r.byView[viewID]; ok {
		return v.Place
	}
	return ""
}

// SetSession 记录 view 关联的产物会话（host.open.session / 人打开时的 session）。
func (r *ViewRegistry) SetSession(viewID, session string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if v, ok := r.byView[viewID]; ok {
		v.Session = session
		return true
	}
	return false
}

// Remove 移除一个 view（Shell 自己 close、或 Desktop 关标签）。
func (r *ViewRegistry) Remove(viewID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.byView[viewID]; !ok {
		return false
	}
	delete(r.byView, viewID)
	for i, id := range r.order {
		if id == viewID {
			r.order = append(r.order[:i], r.order[i+1:]...)
			break
		}
	}
	return true
}

// MarkAllReconnecting 在连接断开时给所有 view 打上 reconnecting（§6.10）。
func (r *ViewRegistry) MarkAllReconnecting() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, v := range r.byView {
		v.Saved = SavedReconnecting
		v.Ready = false
	}
}

// All 返回全部 view 的快照（按打开顺序）。重连 reopenAll 依赖这个顺序。
func (r *ViewRegistry) All() []ViewEntry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]ViewEntry, 0, len(r.order))
	for _, id := range r.order {
		if v, ok := r.byView[id]; ok {
			out = append(out, *v)
		}
	}
	return out
}

// BySession 返回某个会话关联的 view（关会话时不一定关视图，但对账时要用）。
func (r *ViewRegistry) BySession(sessionID string) []ViewEntry {
	if sessionID == "" {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []ViewEntry
	for _, id := range r.order {
		if v, ok := r.byView[id]; ok && v.Session == sessionID {
			out = append(out, *v)
		}
	}
	return out
}

// Len 返回 view 数量。
func (r *ViewRegistry) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.byView)
}

// SortByTitle 是给 UI 用的稳定排序（不改变内部顺序）。
func SortByTitle(items []ViewEntry) {
	sort.SliceStable(items, func(i, j int) bool { return items[i].Title < items[j].Title })
}

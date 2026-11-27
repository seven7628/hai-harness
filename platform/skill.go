package platform

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/seven7628/hai-harness/internal/atomicfile"
)

// Skill 是平台注入的 skill（告诉 Agent 三个工具怎么用、产物 key 的语义）。
type Skill struct {
	Name      string    `json:"name,omitempty"`
	Version   string    `json:"version,omitempty"`
	Content   string    `json:"content"`
	FetchedAt time.Time `json:"fetchedAt"`
}

// SkillCache 是 skill.get 的缓存：内存 → 磁盘（`<appdata>/platform/skill.md`）→
// 平台。types/changed 后 Refresh。
//
// P0 的取舍：只有一份「默认 skill」，不做按类型的 skill 选择（那是 P1 的
// skill.get(name) 语义）。Refresh 失败时保留旧缓存 —— 陈旧说明比没有说明好，
// 但错误必须返回给调用方。
type SkillCache struct {
	mu     sync.Mutex
	client *Client
	path   string
	cached *Skill
}

// NewSkillCache 建缓存；path 空 = 不落盘。
func NewSkillCache(cl *Client, path string) *SkillCache {
	return &SkillCache{client: cl, path: path}
}

// Path 返回落盘路径。
func (s *SkillCache) Path() string { return s.path }

// Get 返回缓存（内存/磁盘），没有就拉一次。
func (s *SkillCache) Get(ctx context.Context) (*Skill, error) {
	s.mu.Lock()
	cached := s.cached
	path := s.path
	s.mu.Unlock()
	if cached != nil {
		return cached, nil
	}
	if path != "" {
		if data, err := os.ReadFile(path); err == nil && len(bytes.TrimSpace(data)) > 0 {
			sk := &Skill{Content: string(data), FetchedAt: time.Now().UTC()}
			s.mu.Lock()
			s.cached = sk
			s.mu.Unlock()
			return sk, nil
		}
	}
	return s.Refresh(ctx)
}

// Refresh 强制从平台拉一次。
func (s *SkillCache) Refresh(ctx context.Context) (*Skill, error) {
	if s.client == nil {
		return nil, &Error{Code: CodeDown, Msg: "skill.get: client is nil"}
	}
	var out SkillResult
	if err := s.client.Call(ctx, "skill.get", SkillGetParams{}, &out); err != nil {
		return nil, err
	}
	body := strings.TrimSpace(out.Body())
	if body == "" {
		return nil, &Error{
			Code: CodeNotFound,
			Msg:  "skill.get returned no content",
			Fix:  "确认 daemon 的 skill 已安装（平台 doctor）",
		}
	}
	sk := &Skill{Name: out.Name, Version: out.Version, Content: out.Body(), FetchedAt: time.Now().UTC()}
	s.mu.Lock()
	s.cached = sk
	path := s.path
	s.mu.Unlock()
	if path != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return sk, WrapError(CodeDown, "create skill cache dir", err)
		}
		if err := atomicfile.ReplaceReader(path, strings.NewReader(sk.Content), 0o600); err != nil {
			return sk, WrapError(CodeDown, "write skill.md", err)
		}
	}
	return sk, nil
}

// Invalidate 丢弃内存缓存（磁盘保留，下次 Get 会先读盘）。
func (s *SkillCache) Invalidate() {
	s.mu.Lock()
	s.cached = nil
	s.mu.Unlock()
}

// Content 返回缓存正文（未拉取时为空串）。
func (s *SkillCache) Content() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cached == nil {
		return ""
	}
	return s.cached.Content
}

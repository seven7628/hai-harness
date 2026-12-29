package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// newSessionData 是 bridge `new_session` 响应 data 中 adapter 用到的字段。
type newSessionData struct {
	SessionID      string          `json:"session_id"`
	Workspace      string          `json:"workspace"`
	Live           bool            `json:"live"`
	ViewCheckpoint json.RawMessage `json:"view_checkpoint"`
	BlocksCursor   uint64          `json:"blocks_cursor"`
	BlocksTotal    int             `json:"blocks_total"`
	BlocksHasMore  bool            `json:"blocks_has_more"`
}

// historyBlock 镜像 desktop/bridge/view_reducer.go 的 Block（只取 P0 回放用到的字段）。
type historyBlock struct {
	Kind     string           `json:"kind"`
	ID       uint64           `json:"id"`
	Text     string           `json:"text"`
	Thinking string           `json:"thinking"`
	Contents []historyContent `json:"contents"`
	ToolID   string           `json:"tool_id"`
	Name     string           `json:"name"`
	Args     string           `json:"args"`
	Result   string           `json:"result"`
	IsError  bool             `json:"is_error"`
	Status   string           `json:"status"`
	Diff     *historyDiff     `json:"diff"`
}

type historyContent struct {
	Type     string `json:"type"`
	Content  string `json:"content"`
	MimeType string `json:"mime_type"`
}

type historyDiff struct {
	Path      string `json:"path"`
	Added     int    `json:"added"`
	Removed   int    `json:"removed"`
	Unified   string `json:"unified"`
	Truncated bool   `json:"truncated"`
}

// replayHistory 把 new_session 的 view_checkpoint 按 block id 升序回放为
// session/update（在 session/load 响应之前）。P0 只回放尾部最多 historyLimit 块；
// blocks_has_more 且窗口未满时用 blocks_page 向前补齐（bridge 单页上限 500）。
func (s *Server) replayHistory(sessionID, workspace string, data json.RawMessage) {
	var nsd newSessionData
	if err := json.Unmarshal(data, &nsd); err != nil {
		s.logf("session %s: new_session response data is invalid JSON: %v", sessionID, err)
		return
	}
	var cp struct {
		Blocks []historyBlock `json:"blocks"`
	}
	if trimmed := bytes.TrimSpace(nsd.ViewCheckpoint); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &cp); err != nil {
			s.logf("session %s: view_checkpoint is not a valid checkpoint: %v", sessionID, err)
		}
	}
	limit := s.historyLimit
	if limit <= 0 {
		limit = defaultHistoryLimit
	}
	blocks := cp.Blocks
	hasMore := nsd.BlocksHasMore
	cursor := nsd.BlocksCursor
	if cursor == 0 && len(blocks) > 0 {
		cursor = minBlockID(blocks)
	}
	filled := len(blocks)
	for hasMore && filled < limit && cursor != 0 {
		pageSize := limit - filled
		if pageSize > 200 {
			pageSize = 200
		}
		raw, code, err := s.callBridge(context.Background(), "blocks_page", map[string]any{
			"workspace":  workspace,
			"session_id": sessionID,
			"before_id":  cursor,
			"limit":      pageSize,
		})
		if err != nil {
			s.logf("session %s: blocks_page(before_id=%d) failed: %v (code %q)", sessionID, cursor, err, code)
			break
		}
		var page struct {
			Blocks  []historyBlock `json:"blocks"`
			Cursor  uint64         `json:"cursor"`
			HasMore bool           `json:"has_more"`
			Total   int            `json:"total"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			s.logf("session %s: blocks_page response is invalid JSON: %v", sessionID, err)
			break
		}
		if len(page.Blocks) == 0 {
			break
		}
		oldest := minBlockID(page.Blocks)
		blocks = append(page.Blocks, blocks...)
		filled += len(page.Blocks)
		next := page.Cursor
		if next == 0 || next >= cursor {
			next = oldest
		}
		hasMore = page.HasMore
		if next == 0 || next >= cursor {
			break
		}
		cursor = next
	}

	sort.SliceStable(blocks, func(i, j int) bool { return blocks[i].ID < blocks[j].ID })
	// 去重（blocks_page 的游标是幂等的；同 id 只回放一次）。id==0 的夹具块不去重。
	seen := map[uint64]bool{}
	uniq := make([]historyBlock, 0, len(blocks))
	for _, b := range blocks {
		if b.ID != 0 {
			if seen[b.ID] {
				continue
			}
			seen[b.ID] = true
		}
		uniq = append(uniq, b)
	}
	blocks = uniq
	if len(blocks) > limit {
		s.logf("session %s: history has %d blocks; replaying only the last %d", sessionID, len(blocks), limit)
		blocks = blocks[len(blocks)-limit:]
	}
	for _, b := range blocks {
		s.replayBlock(sessionID, b)
	}
}

func minBlockID(blocks []historyBlock) uint64 {
	var min uint64
	for _, b := range blocks {
		if b.ID == 0 {
			continue
		}
		if min == 0 || b.ID < min {
			min = b.ID
		}
	}
	return min
}

// replayBlock 按 docs §5.2.11 的映射把单个 block 回放为 session/update。
func (s *Server) replayBlock(sessionID string, b historyBlock) {
	switch b.Kind {
	case "user":
		// Block.Text 是 reducer 对 Contents 里文本块的拼接（纯图附件时是占位「(附件)」），
		// 而 Contents 同时保留了原始文本/图片块：优先按 Contents 顺序回放，避免
		// 同一段用户文本被 Text + Contents 各发一遍（load 后聊天记录重复）。
		hasTextContent := false
		for _, c := range b.Contents {
			if c.Type == "text" && c.Content != "" {
				hasTextContent = true
				break
			}
		}
		if !hasTextContent && b.Text != "" && b.Text != "(附件)" {
			_ = s.sendUpdate(sessionID, contentChunkUpdate{
				SessionUpdate: "user_message_chunk",
				Content:       textContentBlock{Type: "text", Text: b.Text},
			})
		}
		for _, c := range b.Contents {
			switch c.Type {
			case "image":
				data, mime := splitDataURL(c.Content, c.MimeType)
				if data == "" {
					continue
				}
				_ = s.sendUpdate(sessionID, contentChunkUpdate{
					SessionUpdate: "user_message_chunk",
					Content:       imageContentBlock{Type: "image", Data: data, MimeType: mime},
				})
			case "text":
				if c.Content != "" {
					_ = s.sendUpdate(sessionID, contentChunkUpdate{
						SessionUpdate: "user_message_chunk",
						Content:       textContentBlock{Type: "text", Text: c.Content},
					})
				}
			}
		}
	case "assistant":
		if b.Thinking != "" {
			_ = s.sendUpdate(sessionID, contentChunkUpdate{
				SessionUpdate: "agent_thought_chunk",
				Content:       textContentBlock{Type: "text", Text: b.Thinking},
			})
		}
		if b.Text != "" {
			_ = s.sendUpdate(sessionID, contentChunkUpdate{
				SessionUpdate: "agent_message_chunk",
				Content:       textContentBlock{Type: "text", Text: b.Text},
			})
		}
	case "tool":
		id := b.ToolID
		if id == "" {
			id = fmt.Sprintf("history-tool-%d", b.ID)
		}
		status := "completed"
		switch {
		case b.Status == "running":
			status = "in_progress"
		case b.IsError || b.Status == "error" || b.Status == "failed" ||
			b.Status == "interrupted" || b.Status == "abandoned":
			status = "failed"
		}
		_ = s.sendUpdate(sessionID, toolCallUpdate{
			SessionUpdate: "tool_call",
			ToolCallID:    id,
			Title:         toolTitle(b.Name, b.Args),
			Kind:          kindOf(b.Name),
			Status:        status,
			RawInput:      parseToolArguments(b.Args),
		})
		var diff *toolDiff
		if b.Diff != nil {
			diff = &toolDiff{
				Path:      b.Diff.Path,
				Added:     b.Diff.Added,
				Removed:   b.Diff.Removed,
				Unified:   b.Diff.Unified,
				Truncated: b.Diff.Truncated,
			}
		}
		text := composeToolResultText(b.Result, diff, nil, b.IsError, "")
		_ = s.sendUpdate(sessionID, toolCallUpdate{
			SessionUpdate: "tool_call_update",
			ToolCallID:    id,
			Status:        status,
			Content: []toolContent{{
				Type:    "content",
				Content: textContentBlock{Type: "text", Text: text},
			}},
		})
	default:
		// 其它 kind（agent/async_task/task_result/task_delivery/compression/system/
		// error/divider/media…）P0 不回放（不阻塞 load）。
	}
}

// splitDataURL 把 data URL（"data:image/png;base64,..."）拆成 (base64 数据, mime)。
// 非 data URL 视为裸 base64，mime 用调用方给的兜底（缺省 image/png）。
func splitDataURL(content, mimeFallback string) (data, mime string) {
	s := strings.TrimSpace(content)
	if s == "" {
		return "", ""
	}
	if strings.HasPrefix(s, "data:") {
		rest := strings.TrimPrefix(s, "data:")
		if i := strings.Index(rest, ","); i >= 0 {
			meta := rest[:i]
			data = rest[i+1:]
			if j := strings.Index(meta, ";"); j >= 0 {
				meta = meta[:j]
			}
			mime = meta
			if mime == "" {
				mime = mimeFallback
			}
			if mime == "" {
				mime = "image/png"
			}
			return data, mime
		}
	}
	if mimeFallback != "" {
		return s, mimeFallback
	}
	return s, "image/png"
}

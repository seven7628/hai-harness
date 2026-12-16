package agents

// 请求组装的**媒体 wire 形态展开**（2026-12-10，图像输出）。
//
// ## 两个形态，出生即冻结
//
//   - 存储形态：消息里只有 `Ref`（sha）+ `Placeholder`，磁盘上零字节（设计文档 §5.4）；
//   - 线上形态：`Wire` 字段在**消息出生那一刻**写死 —— `inline`（请求时从媒体库读字节
//     发出去）或 `ref`（只发占位符文本）。
//
// 为什么不能在每次请求里「按需算」（例如「最近 N 张带字节」）：那会让第 k 条消息的
// 线上字节随对话增长反复改变 —— 从 k 往后前缀缓存全断，而且每回合都在变。把形态
// 写进消息之后，`f(M_i)` 才只依赖 (存储的 M_i 字节, 协议, 端点固定配置) 这个纯函数。
//
// ## 旧消息兼容
//
// 没有 `Ref` 的块（今天所有内联 data URL 的图片）**原样返回**：无 Ref 的输入走快路径
// 零拷贝，线上字节与改造前逐字节相同。
//
// ## 取不到字节 = 硬失败
//
// `Wire=inline` 而媒体库里读不到对应 sha → `core.ErrMediaMissing` + `provider.MarkPermanent`
// （本轮不发请求、不重试）。静默降级会同时打断缓存（线上字节变了）和骗用户（图没了）。
// 这是设计文档 §5.9 第 1 条：内容寻址系统的通例是当损坏处理，不当降级。

import (
	"encoding/base64"
	"fmt"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/media"
	"github.com/seven7628/hai-harness/provider"
)

// messageHasMediaRef 这条消息里有没有带 Ref 的块（快路径判据）。
func messageHasMediaRef(m core.Message) bool {
	for i := range m.Content {
		if m.Content[i].Ref != nil {
			return true
		}
	}
	return false
}

// appendUserRefLabel 用户消息里的带 Ref 图片：在线上一行占位符文本（带 med_id /
// 尺寸 / 类型），再跟图片本身。为什么只对 User 角色：工具结果的文本里已经带
// med_<id>（image_gen 摘要），助手历史图走 Wire=ref 只发占位符；只有用户贴的图
// 没有任何文本载体告诉模型它的 med_id —— 没有 id，模型就没法在 image_gen 的
// reference 里指向它。
//
// 旧消息（无 Ref）不进这里 → 字节与改动前逐字节相同。
func appendUserRefLabel(blocks []core.Content, role *core.MessageRole, c core.Content) []core.Content {
	if role == nil || *role != core.User {
		return blocks
	}
	ph := c.Placeholder
	if ph == "" && c.Ref != nil {
		ph = media.RenderPlaceholder(*c.Ref)
	}
	if ph == "" {
		return blocks
	}
	return append(blocks, core.Content{Type: core.ContentTypeText, Content: ph})
}

// materializeMediaForRequest 把请求消息里带 Ref 的媒体块展开成线上形态。
//
//   - `Wire=inline`：从 MediaStore 读出字节，填进副本的 `Content`（data URL）。
//     已经带 `Content` 的块原样保留（例如上传图走内联路径）。
//   - `Wire=ref`（及未声明 Wire 的非 image 块）：换成纯文本块，文本 = Placeholder。
//     模型知道「自己产出过什么」（占位符带 med_id / 尺寸 / prompt），但不为像素付钱。
//
// 无 Ref 的消息不复制（零开销、字节不变）。不会修改入参消息（改造只发生在副本上）。
func (a *AgentLoop) materializeMediaForRequest(msgs []core.Message) ([]core.Message, error) {
	hasRef := false
	for i := range msgs {
		if messageHasMediaRef(msgs[i]) {
			hasRef = true
			break
		}
	}
	if !hasRef {
		return msgs, nil
	}
	out := make([]core.Message, len(msgs))
	copy(out, msgs)
	for i := range out {
		if !messageHasMediaRef(out[i]) {
			continue
		}
		m := out[i]
		blocks := make([]core.Content, 0, len(m.Content))
		for _, c := range m.Content {
			if c.Ref == nil {
				blocks = append(blocks, c)
				continue
			}
			switch core.WireOf(c) {
			case core.WireInline:
				if c.Content != "" {
					// 已带字节（用户上传图登记后的 online 形态）：原样保留 data URL。
					// 用户消息先补一行带 med_id 的占位符标签 —— 模型据此知道把它作为
					// image_gen 的 reference 传回来（工具消息不加：结果文本已带 med_id）。
					blocks = appendUserRefLabel(blocks, &m.Role, c)
					blocks = append(blocks, c)
					continue
				}
				if a.cfg.MediaStore == nil {
					return nil, provider.MarkPermanent(fmt.Errorf("%w: %s (media store not configured)", core.ErrMediaMissing, c.Ref.ID))
				}
				data, err := a.cfg.MediaStore.Read(c.Ref.SHA256)
				if err != nil || len(data) == 0 {
					return nil, provider.MarkPermanent(fmt.Errorf("%w: %s", core.ErrMediaMissing, c.Ref.ID))
				}
				mime := c.Ref.Mime
				if mime == "" {
					mime = c.MimeType
				}
				nb := c
				nb.Content = "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
				blocks = appendUserRefLabel(blocks, &m.Role, c)
				blocks = append(blocks, nb)
			default:
				ph := c.Placeholder
				if ph == "" {
					ph = media.RenderPlaceholder(*c.Ref)
				}
				blocks = append(blocks, core.Content{Type: core.ContentTypeText, Content: ph})
			}
		}
		m.Content = blocks
		out[i] = m
	}
	return out, nil
}

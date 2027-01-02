package main

import "strings"

// 桌面端「引用 + 评论」的消息正文格式（与 desktop/app/src/lib/userQuote.ts 逐字节同口径）：
//
//	<quote source="对话选中">
//	引用内容……
//	</quote>
//	<comment>
//	我的评论
//	</comment>
//
//	<用户自己打的字>
//
// Go 侧只需要**只读识别**它来做会话标题（firstTextOf / firstUserText / 磁盘回退）：
// 标题不该长成 `<quote source="…">`。渲染与持久化仍在消息正文里原样保留（事件日志 /
// checkpoint 不改），由前端 UserBlock 解析回引用卡。

const quoteOpenPrefix = `<quote source="`

type userQuoteBlock struct {
	Text    string
	Comment string
}

var quoteBodyUnescaper = strings.NewReplacer(
	`\</quote`, `</quote`,
	`\</comment`, `</comment`,
	`\<quote`, `<quote`,
	`\<comment`, `<comment`,
)

// splitLeadingUserQuotes 解析正文开头连续的完整引用块（与 TS parseMessageQuotes 同规则：
// 不完整 / 属性含裸引号 / 不在开头都不吃，整段当正文）。没有引用时原样返回 nil。
func splitLeadingUserQuotes(raw string) (string, []userQuoteBlock) {
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	var quotes []userQuoteBlock
	i := 0
	for strings.HasPrefix(text[i:], quoteOpenPrefix) {
		lineRel := strings.IndexByte(text[i:], '\n')
		if lineRel < 0 {
			break
		}
		lineEnd := i + lineRel
		head := text[i:lineEnd]
		if !strings.HasSuffix(head, `">`) {
			break
		}
		attr := head[len(quoteOpenPrefix) : len(head)-2]
		if strings.Contains(attr, `"`) {
			break
		}
		bodyStart := lineEnd + 1
		closeRel := strings.Index(text[bodyStart:], "\n</quote>")
		if closeRel < 0 {
			break
		}
		closeAt := bodyStart + closeRel
		q := userQuoteBlock{Text: quoteBodyUnescaper.Replace(text[bodyStart:closeAt])}
		j := closeAt + len("\n</quote>")
		const commentOpen = "\n<comment>\n"
		if strings.HasPrefix(text[j:], commentOpen) {
			cStart := j + len(commentOpen)
			cCloseRel := strings.Index(text[cStart:], "\n</comment>")
			if cCloseRel >= 0 {
				c := quoteBodyUnescaper.Replace(text[cStart : cStart+cCloseRel])
				if strings.TrimSpace(c) != "" {
					q.Comment = c
				}
				j = cStart + cCloseRel + len("\n</comment>")
			}
		}
		quotes = append(quotes, q)
		i = j
		if strings.HasPrefix(text[i:], "\n"+quoteOpenPrefix) {
			i++
			continue
		}
		break
	}
	if len(quotes) == 0 {
		return raw, nil
	}
	return strings.TrimLeft(text[i:], "\n"), quotes
}

// titleTextFromUserInput 把一条用户输入规整成适合做会话标题（生成输入 / 截断回退）的纯文本：
// 引用块标签不进标题。优先级：用户正文 > 第一条评论（用户的意图）> 第一条引用内容 > 原文。
func titleTextFromUserInput(raw string) string {
	rest, quotes := splitLeadingUserQuotes(raw)
	if s := strings.TrimSpace(rest); s != "" {
		return s
	}
	for _, q := range quotes {
		if s := strings.TrimSpace(q.Comment); s != "" {
			return s
		}
	}
	for _, q := range quotes {
		if s := strings.TrimSpace(q.Text); s != "" {
			return s
		}
	}
	return strings.TrimSpace(raw)
}

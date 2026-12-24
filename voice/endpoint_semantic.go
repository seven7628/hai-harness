package voice

import "strings"

// 语义端点（P2）：静音阈值不再是一个常数，而是看「增量转写文本说到哪儿了」。
//
//	说完了   （句末标点 / 句末语气词）→ 提前收（默认 280ms，比基础 400ms 快 120ms）
//	话没说完 （逗号 / 顿号 / 连接词结尾）→ 多等一点（默认 600ms），少切半句
//	看不出来 → 基础 silence_ms
//
// 判据只来自 ASR 自报的文本（本地 Qwen3-ASR 会带标点：「你好，请用一句话介绍你自己。」），
// 不猜语义、不做关键词硬匹配长句。ASR 不吐标点时自然退化成中性 = 原行为。

type semanticHint int

const (
	semanticNeutral semanticHint = iota
	semanticComplete
	semanticContinuing
)

var sentenceFinalRunes = []rune{'。', '？', '！', '?', '!', '.', '…'}

var sentenceFinalSuffixes = []string{
	"吗", "呢", "吧", "啊", "嘛", "呀", "哦", "啦",
	"好吗", "对吗", "行吗", "可以吗", "是不是", "对不对", "好不好",
}

var continuingRunes = []rune{'，', ',', '、', '：', ':', '；', ';'}

var continuingSuffixes = []string{
	"然后", "因为", "所以", "但是", "而且", "还有", "就是", "如果", "虽然", "不过",
	"比如", "或者", "并且", "接着", "另外", "以及", "和", "跟",
}

// semanticHintOf 只做「文本形态」判定，返回该文本是否像是说完了。
func semanticHintOf(text string) semanticHint {
	t := strings.TrimSpace(text)
	if t == "" {
		return semanticNeutral
	}
	rs := []rune(t)
	last := rs[len(rs)-1]
	for _, r := range sentenceFinalRunes {
		if r == last {
			return semanticComplete
		}
	}
	for _, r := range continuingRunes {
		if r == last {
			return semanticContinuing
		}
	}
	for _, s := range continuingSuffixes {
		if strings.HasSuffix(t, s) {
			return semanticContinuing
		}
	}
	for _, s := range sentenceFinalSuffixes {
		if strings.HasSuffix(t, s) {
			return semanticComplete
		}
	}
	return semanticNeutral
}

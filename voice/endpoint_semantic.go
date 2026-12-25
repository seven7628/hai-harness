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
//
// 2026-12 分档：强句末只等 180ms（SemanticStrongMs），语气词 280ms（SemanticCompleteMs）。
// 「。」后用户在说话中几乎不会停顿（那是句号的意义），语气词则可能只是换气。

type semanticHint int

const (
	semanticNeutral semanticHint = iota
	// semanticStrong 强句末（。？！!?…）：话基本说完了，静音阈值可以压到 180ms。
	semanticStrong
	// semanticComplete 弱完成（吗/呢/吧/啊… 语气词）：说完了但可能只是停顿，保留 280ms。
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
// 强句末（标点）与弱完成（语气词）分档：前者 180ms 早收，后者仍 280ms。
func semanticHintOf(text string) semanticHint {
	t := strings.TrimSpace(text)
	if t == "" {
		return semanticNeutral
	}
	rs := []rune(t)
	last := rs[len(rs)-1]
	for _, r := range sentenceFinalRunes {
		if r == last {
			return semanticStrong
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

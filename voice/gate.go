package voice

import (
	"strings"
	"time"
)

// 语音归属门（C）：端点 ASR 出来之后、提交给 Agent 之前，用便宜的规则判断
// 「这句话是不是在对助手说」。命中的回合不提交 LLM，发 voice.turn.ignored 并记原因：
//
//	echo          助手正在/刚刚说过的话的整段回声（外放残余、半双工尾巴）
//	low_confidence ASR 置信度过低（provider 没给 confidence 时自然不触发）
//	backchannel   附和词（嗯/好的/对/OK…）：播报期不打断；空闲时可配置忽略
//	ambient       常开麦模式下不在「注意力窗」内（需显式开启，默认关闭）
//
// 规则全部确定性、纯函数、可单测；默认保守（Echo/BackchannelIdle/Ambient 都关，
// 由宿主按设置打开），避免把用户的真实回答误判成附和词。

type GateDecision string

const (
	GateAddress       GateDecision = "addressed"
	GateEcho          GateDecision = "echo"
	GateLowConfidence GateDecision = "low_confidence"
	GateBackchannel   GateDecision = "backchannel"
	GateAmbient       GateDecision = "ambient"
)

// GateConfig 是归属门的配置（零值 = 只做 addressed，即不过滤）。
type GateConfig struct {
	// Echo 过滤助手正在/刚说过内容的回声（归一化后整段被 GeneratedText 包含）。
	Echo bool `json:"echo,omitempty"`
	// LowConfidence 低于该值判 low_confidence；0 = 不启用。
	LowConfidence float64 `json:"low_confidence,omitempty"`
	// BackchannelIdle 空闲时也忽略纯附和词（嗯/好的/对…）。
	// 默认 false：用户可能就是在回答「要不要继续？」——只有播报期（OutputActive）
	// 的附和词才无条件忽略。
	BackchannelIdle bool `json:"backchannel_idle,omitempty"`
	// Ambient 常开麦归属过滤：没有注意力（非手动开麦、不在注意力窗内）就忽略。
	Ambient bool `json:"ambient,omitempty"`
	// AmbientWindowMs 注意力窗时长（默认 30s；只用于宿主计算 AttentionActive）。
	AmbientWindowMs int `json:"ambient_window_ms,omitempty"`
}

func (c GateConfig) Normalize() GateConfig {
	if c.LowConfidence < 0 {
		c.LowConfidence = 0
	}
	if c.AmbientWindowMs <= 0 {
		c.AmbientWindowMs = 30000
	}
	return c
}

// Enabled 报告是否有任一过滤规则开启。
func (c GateConfig) Enabled() bool {
	c = c.Normalize()
	return c.Echo || c.LowConfidence > 0 || c.BackchannelIdle || c.Ambient
}

type GateInput struct {
	Text                 string
	Confidence           *float64
	OutputActive         bool
	OutputEndedAt        time.Time
	Now                  time.Time
	RecentAssistantTexts []string
	// AttentionActive 表示这一句落在「对助手说」的注意力范围内（手动开麦/正在交互/
	// 注意力窗内）。Ambient 规则只在它为 false 时忽略。
	AttentionActive bool
}

const gateEchoGraceMs = 2000

// Decide 按固定顺序判定归属：echo → low_confidence → backchannel → ambient → addressed。
// 顺序有讲究：回声优先于一切（助手自己的话不能触发任何响应）；置信度低的乱码
// 优先于附和词（都不该提交）。
func (c GateConfig) Decide(in GateInput) GateDecision {
	c = c.Normalize()
	if c.Echo && len(in.RecentAssistantTexts) > 0 {
		echoWindow := in.OutputActive
		if !echoWindow && !in.OutputEndedAt.IsZero() && !in.Now.IsZero() {
			echoWindow = in.Now.Sub(in.OutputEndedAt) <= 2*time.Second
		}
		if echoWindow && textContainedInAny(in.Text, in.RecentAssistantTexts) {
			return GateEcho
		}
	}
	if c.LowConfidence > 0 && in.Confidence != nil && *in.Confidence < c.LowConfidence {
		return GateLowConfidence
	}
	if isBackchannelText(in.Text) {
		if in.OutputActive || c.BackchannelIdle {
			return GateBackchannel
		}
	}
	if c.Ambient && !in.AttentionActive {
		return GateAmbient
	}
	return GateAddress
}

// normalizeUtteranceText 归一化用于回声/附和词比较：小写、去空白与标点。
func normalizeUtteranceText(s string) string {
	var b strings.Builder
	for _, ru := range strings.ToLower(s) {
		switch ru {
		case ' ', '\t', '\n', '\r':
			continue
		}
		if strings.ContainsRune("，,。.！!？?、：:；;…\"'“”‘’（）()【】[]~～-—", ru) {
			continue
		}
		b.WriteRune(ru)
	}
	return b.String()
}

// minEchoRunes 回声判定要求的最短归一化长度。短回答（「继续」「打开设置」「开心」）常整段
// 落在助手刚说的问句里（「要我现在继续吗？」）——阈值太低会把用户正常回答当回声吞掉
// （2026-12 报障）；所以 ≥5 字才做包含判定（单字/短词回声宁可不拦，不能吞真回答）。
const minEchoRunes = 5

// textContainedInAny 判定 text 归一化后是否整段被任一段助手文本包含（≥minEchoRunes 字才生效）。
func textContainedInAny(text string, assistantTexts []string) bool {
	heard := normalizeUtteranceText(text)
	if len([]rune(heard)) < minEchoRunes {
		return false
	}
	for _, at := range assistantTexts {
		spoken := normalizeUtteranceText(at)
		if spoken == "" {
			continue
		}
		if strings.Contains(spoken, heard) {
			return true
		}
	}
	return false
}

// backchannelTexts 用户侧的附和词/确认声（播报期听到这些不该打断，也不该起新回合）。
var backchannelTexts = map[string]struct{}{
	"嗯": {}, "嗯嗯": {}, "恩": {}, "恩恩": {}, "哦": {}, "哦哦": {}, "噢": {},
	"好": {}, "好的": {}, "好嘞": {}, "行": {}, "行吧": {}, "可以": {},
	"对": {}, "对的": {}, "是": {}, "是的": {}, "是啊": {},
	"ok": {}, "okay": {}, "k": {}, "right": {}, "uhhuh": {}, "mmhmm": {},
	"明白了": {}, "知道了": {},
}

// isBackchannelText 纯附和词判定（归一化后精确匹配，不做包含——「好的，帮我打开
// 设置」不是附和词）。
func isBackchannelText(text string) bool {
	norm := normalizeUtteranceText(text)
	if norm == "" {
		return false
	}
	_, ok := backchannelTexts[norm]
	return ok
}

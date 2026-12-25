package speech

import (
	"context"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events/integration"
)

// ResponseEventType Agent → Speech 稳定输入子集（04 §5.1）。
type ResponseEventType string

const (
	ResponseStarted          ResponseEventType = "agent.response.started"
	ResponseContentDelta     ResponseEventType = "agent.response.content.delta"
	ResponseContentCompleted ResponseEventType = "agent.response.content.completed"
	ResponseCompleted        ResponseEventType = "agent.response.completed"
	ResponseCancelled        ResponseEventType = "agent.response.cancelled"
	ResponseFailed           ResponseEventType = "agent.response.failed"
	RunCancelled             ResponseEventType = "agent.run.cancelled"
)

// ResponseEvent 宿主适配后的稳定事件（Speech 不 import agents/events）。
type ResponseEvent struct {
	Type       ResponseEventType
	SessionID  string
	RunID      string
	ResponseID string
	Generation uint64
	Sequence   uint64
	Content    string
	Partial    bool
	Reason     string
	ErrorKind  string
	Message    string
	Timestamp  time.Time
}

// ResponseSource 宿主 → Speech 的非阻塞供数端口（04 §5.1）。
// 实现必须 O(1) 入队/合并且绝不阻塞 Agent 流；失败只转化为 Speech 事件/诊断。
type ResponseSource interface {
	PublishResponse(ev ResponseEvent)
}

// TTSCapabilities TTS provider 能力声明。
type TTSCapabilities struct {
	Streaming    bool
	Alignment    bool
	MaxTextRunes int
	Formats      []string
	SampleRates  []int
	Instructions bool
}

// TTSSynthesizeRequest 一次 TTS 合成请求（Text = NormalizedText）。
type TTSSynthesizeRequest struct {
	RequestID  string
	Text       string
	Voice      VoiceSpec
	Format     string
	SampleRate int
	Channels   int
}

// TTSStreamEvent 流式合成事件；Err 仅终态填充（禁止静默关 channel 截断音频）。
type TTSStreamEvent struct {
	AudioDelta []byte
	Alignment  []TextAudioAlignment
	IsFinal    bool
	Err        error
	// Standalone 表示 AudioDelta 是「自包含的完整音频片段」：自带容器头
	// （如本机 mlx_audio 按 streaming_interval 切出的独立 WAV），可以立刻投递/播放，
	// 不需要等整段合成完。为 false 时 AudioDelta 只是整段音频的连续字节切片
	// （旧行为：必须全部收完才能落盘，否则容器不完整）。
	Standalone bool
}

// TTSStream 流式合成句柄（Recv/Close 显式错误，05 §3.1）。
type TTSStream interface {
	Recv() (TTSStreamEvent, error) // io.EOF = 正常结束；其他 error = 失败
	Close() error                  // 幂等
}

// TTSProvider TTS 端口。密钥/端点由宿主注入的适配器持有，不进入请求。
type TTSProvider interface {
	Name() string
	Capabilities() TTSCapabilities
	Synthesize(ctx context.Context, req TTSSynthesizeRequest) (*TTSSynthesizeResult, error)
	Stream(ctx context.Context, req TTSSynthesizeRequest) (TTSStream, error)
}

// TTSPrewarmer 可选接口：本机模型（mlx_audio lazy load）首个请求要载入模型
// （冷启 ~2–4s）。桥在语音模式启用 / 实时语音会话建立时后台调用一次预热；
// 云端 provider 不实现它（预热不能产生额外计费请求）。失败无副作用。
type TTSPrewarmer interface {
	Prewarm(ctx context.Context) error
}

// TTSSynthesizeResult 一次性合成结果。
type TTSSynthesizeResult struct {
	Audio     []byte
	Format    string
	Duration  time.Duration
	Alignment []TextAudioAlignment
}

// AudioStore 内容寻址音频资产存储（语音本地目录；不进 media.Store）。
type AudioStore interface {
	Put(ctx context.Context, data []byte, format AudioFormat, durationMs int64) (core.MediaRef, error)
	Read(ref core.MediaRef) ([]byte, error)
	Path(ref core.MediaRef) (string, error)
	Delete(ctx context.Context, ref core.MediaRef) error
}

// EventSink Speech 集成事件出口（宿主映射到 voice_event / Voice；不得阻塞）。
type EventSink func(integration.Event)

// Clock 可注入时钟（测试确定性）。
type Clock func() time.Time

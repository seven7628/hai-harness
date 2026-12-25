package voice

import (
	"sort"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/core"
)

// Ledger record types mirror 02 §4.7. They are the interaction facts:
// Generated (Agent), Delivered (server write / client ack), Confirmed
// (client playback, monotonic). Audio bytes never live here (V10).
type InputRecord struct {
	InputID      string    `json:"input_id"`
	TurnID       string    `json:"turn_id,omitempty"`
	TranscriptID string    `json:"transcript_id,omitempty"`
	Text         string    `json:"text,omitempty"`
	Language     string    `json:"language,omitempty"`
	Final        bool      `json:"final,omitempty"`
	Committed    bool      `json:"committed,omitempty"`
	StartedAt    time.Time `json:"started_at,omitempty"`
	EndedAt      time.Time `json:"ended_at,omitempty"`
}

type ChunkRecord struct {
	ChunkID             string               `json:"chunk_id"`
	SegmentID           string               `json:"segment_id,omitempty"`
	Sequence            uint64               `json:"sequence"`
	TextRange           TextRange            `json:"text_range,omitempty"`
	Text                string               `json:"text,omitempty"`
	Generated           bool                 `json:"generated,omitempty"`
	Delivered           bool                 `json:"delivered,omitempty"`
	Acked               bool                 `json:"acked,omitempty"`
	DeliveredAt         *time.Time           `json:"delivered_at,omitempty"`
	PlayedMs            int64                `json:"played_ms"`
	TotalMs             int64                `json:"total_ms"`
	PlaybackEpoch       uint64               `json:"playback_epoch,omitempty"`
	Status              ChunkStatus          `json:"status"`
	AudioRef            *core.MediaRef       `json:"audio_ref,omitempty"`
	AudioFormat         AudioFormat          `json:"audio_format,omitempty"`
	Alignment           []TextAudioAlignment `json:"alignment,omitempty"`
	DeliveryUnconfirmed bool                 `json:"delivery_unconfirmed,omitempty"`
	// Parts 段内流式到位的分片（按 Index 升序）；空 = 一次性交付的普通 chunk。
	Parts          []ChunkPart `json:"parts,omitempty"`
	PartsDelivered int         `json:"parts_delivered,omitempty"`
	// StreamFinal 已向客户端发过「本段没有后续音频」的收口元数据。
	StreamFinal bool       `json:"stream_final,omitempty"`
	ErrorCode   string     `json:"error_code,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

type ResponseRecord struct {
	ResponseID          string           `json:"response_id"`
	RunID               string           `json:"run_id,omitempty"`
	TurnID              string           `json:"turn_id,omitempty"`
	Generation          uint64           `json:"generation"`
	SpeechTaskID        string           `json:"speech_task_id,omitempty"`
	GeneratedText       string           `json:"generated_text,omitempty"`
	GeneratedComplete   bool             `json:"generated_complete,omitempty"`
	DeliveredText       string           `json:"delivered_text,omitempty"`
	ConfirmedText       string           `json:"confirmed_text,omitempty"`
	ConfirmedPositionMs int64            `json:"confirmed_position_ms"`
	ConfirmedChunkSeq   int64            `json:"confirmed_chunk_seq"`
	PlaybackEpoch       uint64           `json:"playback_epoch,omitempty"`
	Chunks              []ChunkRecord    `json:"chunks,omitempty"`
	Delivery            DeliveryStatus   `json:"delivery"`
	Playback            PlaybackStatus   `json:"playback"`
	Interrupted         *InterruptRecord `json:"interrupted,omitempty"`
	Sealed              bool             `json:"sealed,omitempty"`
	SettlementUncertain bool             `json:"settlement_uncertain,omitempty"`
	DeliveryOnly        bool             `json:"delivery_only,omitempty"`
	UpdatedAt           time.Time        `json:"updated_at"`
}

// InteractionLedger is the per-VoiceSession fact store (02 §4.7). All methods
// are intended to be called from the actor goroutine; tests may call directly.
type InteractionLedger struct {
	SessionID string                     `json:"session_id"`
	Inputs    []InputRecord              `json:"inputs,omitempty"`
	Responses map[string]*ResponseRecord `json:"responses,omitempty"`
	Order     []string                   `json:"order,omitempty"`
}

func NewLedger(sessionID string) *InteractionLedger {
	return &InteractionLedger{SessionID: sessionID, Responses: map[string]*ResponseRecord{}}
}

func (l *InteractionLedger) RecordInput(rec InputRecord) {
	for i := range l.Inputs {
		if l.Inputs[i].InputID == rec.InputID {
			l.Inputs[i] = rec
			return
		}
	}
	l.Inputs = append(l.Inputs, rec)
}

func (l *InteractionLedger) EnsureResponse(rec ResponseRecord) *ResponseRecord {
	if l.Responses == nil {
		l.Responses = map[string]*ResponseRecord{}
	}
	if cur, ok := l.Responses[rec.ResponseID]; ok {
		if rec.RunID != "" {
			cur.RunID = rec.RunID
		}
		if rec.TurnID != "" {
			cur.TurnID = rec.TurnID
		}
		if rec.Generation > cur.Generation {
			cur.Generation = rec.Generation
		}
		if rec.SpeechTaskID != "" {
			cur.SpeechTaskID = rec.SpeechTaskID
		}
		return cur
	}
	if rec.Delivery == "" {
		rec.Delivery = DeliveryCreated
	}
	if rec.Playback == "" {
		rec.Playback = PlaybackIdle
	}
	cp := rec
	l.Responses[rec.ResponseID] = &cp
	l.Order = append(l.Order, rec.ResponseID)
	return &cp
}

func (l *InteractionLedger) Response(responseID string) *ResponseRecord {
	if l == nil || l.Responses == nil {
		return nil
	}
	return l.Responses[responseID]
}

func (l *InteractionLedger) AppendGenerated(responseID, delta string, now time.Time) {
	r := l.Response(responseID)
	if r == nil {
		return
	}
	r.GeneratedText += delta
	r.UpdatedAt = now
}

func (l *InteractionLedger) SetGenerated(responseID, full string, complete bool, now time.Time) {
	r := l.Response(responseID)
	if r == nil {
		return
	}
	if full != "" {
		r.GeneratedText = full
	}
	if complete {
		r.GeneratedComplete = true
	}
	r.UpdatedAt = now
}

func (l *InteractionLedger) SetSpeechTask(responseID, taskID string, now time.Time) {
	r := l.Response(responseID)
	if r == nil {
		return
	}
	r.SpeechTaskID = taskID
	r.UpdatedAt = now
}

// MarkDeliveryOnly marks a response as having no speech to play (e.g. an LLM
// response with no text, such as a pure tool-call round). Delivery-only responses
// finish as soon as delivery completes without waiting for playback receipts.
func (l *InteractionLedger) MarkDeliveryOnly(responseID string, now time.Time) {
	r := l.Response(responseID)
	if r == nil {
		return
	}
	r.DeliveryOnly = true
	r.UpdatedAt = now
}

func (l *InteractionLedger) SetDelivery(responseID string, d DeliveryStatus, now time.Time) error {
	r := l.Response(responseID)
	if r == nil {
		return nil
	}
	if !CanTransitionDelivery(r.Delivery, d) {
		return &TransitionError{Entity: "ledger.delivery", From: string(r.Delivery), To: string(d)}
	}
	r.Delivery = d
	r.UpdatedAt = now
	return nil
}

func (l *InteractionLedger) AddChunk(responseID string, c ChunkRecord, now time.Time) *ChunkRecord {
	r := l.Response(responseID)
	if r == nil {
		return nil
	}
	for i := range r.Chunks {
		if r.Chunks[i].ChunkID == c.ChunkID {
			return &r.Chunks[i]
		}
	}
	if c.Status == "" {
		c.Status = ChunkPending
	}
	c.Generated = true
	r.Chunks = append(r.Chunks, c)
	sort.SliceStable(r.Chunks, func(i, j int) bool { return r.Chunks[i].Sequence < r.Chunks[j].Sequence })
	r.UpdatedAt = now
	for i := range r.Chunks {
		if r.Chunks[i].ChunkID == c.ChunkID {
			return &r.Chunks[i]
		}
	}
	return nil
}

func (l *InteractionLedger) chunk(responseID, chunkID string) *ChunkRecord {
	r := l.Response(responseID)
	if r == nil {
		return nil
	}
	for i := range r.Chunks {
		if r.Chunks[i].ChunkID == chunkID {
			return &r.Chunks[i]
		}
	}
	return nil
}

// Chunk 暴露单条 chunk 记录（只读用途；单写者仍在 actor 线程内）。
func (l *InteractionLedger) Chunk(responseID, chunkID string) *ChunkRecord {
	return l.chunk(responseID, chunkID)
}

// AddChunkPart 记下段内流式到位的一片音频。首片把 chunk 由 Pending 推成 Ready
// （可投递）；TotalMs 取「已到位分片的末尾」，避免段没合成完时总时长为 0。
func (l *InteractionLedger) AddChunkPart(responseID, chunkID string, part ChunkPart, format AudioFormat, now time.Time) {
	c := l.chunk(responseID, chunkID)
	if c == nil {
		return
	}
	for i := range c.Parts {
		if c.Parts[i].Index == part.Index {
			c.Parts[i] = part
			return
		}
	}
	c.Parts = append(c.Parts, part)
	sort.SliceStable(c.Parts, func(i, j int) bool { return c.Parts[i].Index < c.Parts[j].Index })
	if c.AudioFormat.Codec == "" || c.AudioFormat.SampleRate == 0 {
		c.AudioFormat = format
	}
	if end := part.OffsetMs + part.DurationMs; end > c.TotalMs {
		c.TotalMs = end
	}
	if CanTransitionChunk(c.Status, ChunkReady) && c.Status == ChunkPending {
		c.Status = ChunkReady
	}
	if r := l.Response(responseID); r != nil {
		r.UpdatedAt = now
	}
}

// MarkChunkPartDelivered 记某一片已经发给客户端（PartsDelivered 是已发前缀长度）。
func (l *InteractionLedger) MarkChunkPartDelivered(responseID, chunkID string, index int, now time.Time) {
	c := l.chunk(responseID, chunkID)
	if c == nil {
		return
	}
	if index+1 > c.PartsDelivered {
		c.PartsDelivered = index + 1
	}
	if r := l.Response(responseID); r != nil {
		r.UpdatedAt = now
	}
}

// MarkChunkStreamFinal 记「已发出本段没有后续音频的收口元数据」。
func (l *InteractionLedger) MarkChunkStreamFinal(responseID, chunkID string) {
	if c := l.chunk(responseID, chunkID); c != nil {
		c.StreamFinal = true
	}
}

func (l *InteractionLedger) MarkChunkReady(responseID, chunkID string, ref core.MediaRef, format AudioFormat, durationMs int64, alignment []TextAudioAlignment, now time.Time) {
	c := l.chunk(responseID, chunkID)
	if c == nil {
		return
	}
	// 段内流式的 chunk 可能在整段合成完之前就已经投递（Status 已 Delivered/Playing）：
	// 状态不再回退，但 AudioRef/总时长仍要补上（重投递/恢复时整段重放用）。
	if CanTransitionChunk(c.Status, ChunkReady) {
		c.Status = ChunkReady
	}
	c.AudioRef = &ref
	c.AudioFormat = format
	if durationMs > 0 {
		c.TotalMs = durationMs
	}
	c.Alignment = append([]TextAudioAlignment(nil), alignment...)
	if r := l.Response(responseID); r != nil {
		r.UpdatedAt = now
	}
}

func (l *InteractionLedger) MarkChunkDelivered(responseID, chunkID string, at time.Time, acked bool) {
	c := l.chunk(responseID, chunkID)
	if c == nil {
		return
	}
	if c.Delivered {
		if acked {
			c.Acked = true
			c.DeliveryUnconfirmed = false
		}
		return
	}
	if !CanTransitionChunk(c.Status, ChunkDelivered) {
		return
	}
	c.Status = ChunkDelivered
	c.Delivered = true
	c.Acked = acked
	c.DeliveryUnconfirmed = !acked
	c.DeliveredAt = &at
	l.recomputeDeliveredText(responseID)
	if r := l.Response(responseID); r != nil {
		r.UpdatedAt = at
	}
}

func (l *InteractionLedger) MarkChunkAcked(responseID, chunkID string, now time.Time) {
	c := l.chunk(responseID, chunkID)
	if c == nil {
		return
	}
	c.Acked = true
	c.DeliveryUnconfirmed = false
	if r := l.Response(responseID); r != nil {
		r.UpdatedAt = now
	}
}

func (l *InteractionLedger) MarkChunkFailed(responseID, chunkID, code string, now time.Time) {
	c := l.chunk(responseID, chunkID)
	if c == nil {
		return
	}
	if !CanTransitionChunk(c.Status, ChunkFailed) {
		return
	}
	c.Status = ChunkFailed
	c.ErrorCode = code
	if r := l.Response(responseID); r != nil {
		r.UpdatedAt = now
	}
}

func (l *InteractionLedger) MarkChunkCancelled(responseID, chunkID string, now time.Time) {
	c := l.chunk(responseID, chunkID)
	if c == nil {
		return
	}
	if !CanTransitionChunk(c.Status, ChunkCancelled) {
		return
	}
	c.Status = ChunkCancelled
	if r := l.Response(responseID); r != nil {
		r.UpdatedAt = now
	}
}

// ApplyPlayback applies a client playback fact with F3/F4/F5 rules.
// Returns applied=false for stale generation/epoch or sealed responses.
func (l *InteractionLedger) ApplyPlayback(p PlaybackProgress, now time.Time) (bool, error) {
	r := l.Response(p.ResponseID)
	if r == nil {
		return false, nil
	}
	if p.Generation != 0 && p.Generation != r.Generation {
		return false, nil
	}
	if r.Sealed {
		return false, nil
	}
	if r.Generation == 0 && p.Generation != 0 {
		r.Generation = p.Generation
	}
	// PlaybackEpoch: lower epoch is stale; higher epoch resets baseline but
	// global position remains monotonic (F4).
	if p.PlaybackEpoch > 0 {
		if p.PlaybackEpoch < r.PlaybackEpoch {
			return false, nil
		}
		if p.PlaybackEpoch > r.PlaybackEpoch {
			r.PlaybackEpoch = p.PlaybackEpoch
		}
	}
	// Resolve chunk by id or seq.
	var c *ChunkRecord
	if p.ChunkID != "" {
		c = l.chunk(p.ResponseID, p.ChunkID)
	}
	if c == nil && p.ChunkSeq > 0 {
		for i := range r.Chunks {
			if r.Chunks[i].Sequence == p.ChunkSeq {
				c = &r.Chunks[i]
				break
			}
		}
	}
	if c != nil {
		played := p.PlayedMs
		if played < 0 {
			played = 0
		}
		if c.TotalMs > 0 && played > c.TotalMs {
			played = c.TotalMs
		}
		if p.PlaybackEpoch == 0 || p.PlaybackEpoch >= c.PlaybackEpoch {
			if played > c.PlayedMs {
				c.PlayedMs = played
			}
			if p.PlaybackEpoch > c.PlaybackEpoch {
				c.PlaybackEpoch = p.PlaybackEpoch
			}
		}
		switch p.Status {
		case "started":
			if c.Status == ChunkPending && CanTransitionChunk(c.Status, ChunkReady) {
				c.Status = ChunkReady
			}
			if !c.Delivered {
				if c.Status == ChunkReady && CanTransitionChunk(c.Status, ChunkDelivered) {
					c.Status = ChunkDelivered
				}
				c.Delivered = true
				c.DeliveredAt = &now
			}
			if CanTransitionChunk(c.Status, ChunkPlaying) {
				c.Status = ChunkPlaying
				c.CompletedAt = nil
			}
			reachPlaybackPlaying(r)
		case "progress":
			// Playback progress alone never advances the chunk state machine.
			if r.Playback == PlaybackIdle && CanTransitionPlayback(r.Playback, PlaybackBuffering) {
				r.Playback = PlaybackBuffering
			}
		case "completed":
			if c.TotalMs > 0 {
				c.PlayedMs = c.TotalMs
			}
			if c.Status == ChunkReady || c.Status == ChunkDelivered {
				if CanTransitionChunk(c.Status, ChunkPlaying) {
					c.Status = ChunkPlaying
				}
			}
			if CanTransitionChunk(c.Status, ChunkPlayed) {
				c.Status = ChunkPlayed
				c.CompletedAt = &now
			}
			reachPlaybackPlaying(r)
			l.maybeCompletePlayback(r, now)
		case "interrupted":
			if CanTransitionChunk(c.Status, ChunkInterrupted) {
				c.Status = ChunkInterrupted
			}
			l.interruptPlayback(r, p, now)
		case "failed":
			if CanTransitionChunk(c.Status, ChunkFailed) {
				c.Status = ChunkFailed
				c.ErrorCode = p.Reason
			}
			if CanTransitionPlayback(r.Playback, PlaybackFailed) {
				r.Playback = PlaybackFailed
			}
		}
	} else {
		switch p.Status {
		case "completed":
			l.maybeCompletePlayback(r, now)
		case "interrupted":
			l.interruptPlayback(r, p, now)
		case "failed":
			if CanTransitionPlayback(r.Playback, PlaybackFailed) {
				r.Playback = PlaybackFailed
			}
		}
	}
	// Confirmed position is monotonic across epochs and clamped to delivered prefix.
	prefix := l.deliveredPrefixMs(r)
	pos := p.AudioPositionMs
	if pos < 0 {
		pos = 0
	}
	if prefix > 0 && pos > prefix {
		pos = prefix
	}
	if pos > r.ConfirmedPositionMs {
		r.ConfirmedPositionMs = pos
	}
	if p.ChunkSeq > 0 && (p.Status == "completed" || p.Status == "interrupted") {
		if int64(p.ChunkSeq) > r.ConfirmedChunkSeq {
			r.ConfirmedChunkSeq = int64(p.ChunkSeq)
		}
	}
	l.recomputeConfirmedText(r)
	r.UpdatedAt = now
	return true, nil
}

func (l *InteractionLedger) interruptPlayback(r *ResponseRecord, p PlaybackProgress, now time.Time) {
	if CanTransitionPlayback(r.Playback, PlaybackInterrupted) {
		r.Playback = PlaybackInterrupted
	}
	l.SettleInterrupt(r.ResponseID, now)
}

// SettleInterrupt marks a pending interrupt receipt as settled (F3). Used by
// both playback.interrupted and an old-generation completed receipt.
func (l *InteractionLedger) SettleInterrupt(responseID string, now time.Time) {
	r := l.Response(responseID)
	if r == nil || r.Interrupted == nil || r.Interrupted.Settled {
		return
	}
	r.Interrupted.Settled = true
	t := now
	r.Interrupted.SettledAt = &t
	r.Interrupted.SettlementUncertain = false
}

// NoteClientConfirmed applies a resume snapshot's confirmed prefix monotonically,
// clamped to the delivered prefix (07 §5.3).
func (l *InteractionLedger) NoteClientConfirmed(responseID string, posMs, chunkSeq int64, now time.Time) {
	r := l.Response(responseID)
	if r == nil {
		return
	}
	if posMs < 0 {
		posMs = 0
	}
	prefix := l.deliveredPrefixMs(r)
	if prefix > 0 && posMs > prefix {
		posMs = prefix
	}
	if posMs > r.ConfirmedPositionMs {
		r.ConfirmedPositionMs = posMs
	}
	if chunkSeq > r.ConfirmedChunkSeq {
		r.ConfirmedChunkSeq = chunkSeq
	}
	l.recomputeConfirmedText(r)
	r.UpdatedAt = now
}

// RequeueUnackedChunks returns delivered-but-unacked chunks to Ready on WS
// disconnect. The client acks a chunk immediately after decoding the binary
// frame, so an unacked delivered chunk was likely lost; re-sending avoids a
// permanently stuck response after resume. Confirmed/playing chunks are kept.
func (l *InteractionLedger) RequeueUnackedChunks(responseID string, now time.Time) {
	r := l.Response(responseID)
	if r == nil {
		return
	}
	changed := false
	for i := range r.Chunks {
		c := &r.Chunks[i]
		if c.Delivered && !c.Acked && c.Status == ChunkDelivered {
			c.Delivered = false
			c.Acked = false
			c.DeliveryUnconfirmed = false
			c.DeliveredAt = nil
			c.Status = ChunkReady
			changed = true
		}
	}
	if changed {
		r.UpdatedAt = now
		l.recomputeDeliveredText(responseID)
	}
}

func reachPlaybackPlaying(r *ResponseRecord) {
	if r.Playback == PlaybackIdle && CanTransitionPlayback(r.Playback, PlaybackBuffering) {
		r.Playback = PlaybackBuffering
	}
	if CanTransitionPlayback(r.Playback, PlaybackPlaying) {
		r.Playback = PlaybackPlaying
	}
}

func (l *InteractionLedger) maybeCompletePlayback(r *ResponseRecord, now time.Time) {
	if r.DeliveryOnly || r.Delivery != DeliveryDelivered {
		return
	}
	if len(r.Chunks) == 0 {
		return
	}
	for i := range r.Chunks {
		c := &r.Chunks[i]
		if !c.Delivered {
			return
		}
		if c.Status != ChunkPlayed && c.Status != ChunkFailed && c.Status != ChunkCancelled && c.Status != ChunkInterrupted {
			return
		}
	}
	reachPlaybackPlaying(r)
	if CanTransitionPlayback(r.Playback, PlaybackCompleted) {
		r.Playback = PlaybackCompleted
	}
}

func (l *InteractionLedger) deliveredPrefixMs(r *ResponseRecord) int64 {
	var total int64
	for i := range r.Chunks {
		c := &r.Chunks[i]
		if !c.Delivered {
			break
		}
		total += c.TotalMs
	}
	return total
}

func (l *InteractionLedger) recomputeDeliveredText(responseID string) {
	r := l.Response(responseID)
	if r == nil {
		return
	}
	var b strings.Builder
	for i := range r.Chunks {
		c := &r.Chunks[i]
		if !c.Delivered {
			break
		}
		b.WriteString(c.Text)
	}
	text := b.String()
	// F4: DeliveredText is a prefix and only expands.
	if len(text) > len(r.DeliveredText) {
		r.DeliveredText = text
	}
}

// recomputeConfirmedText applies F5: never interpolate characters without
// alignment; without alignment only whole played chunks count, in sequence
// prefix order. Stops at the first not-fully-played chunk (later played chunks
// after a gap are not included).
func (l *InteractionLedger) recomputeConfirmedText(r *ResponseRecord) {
	var b strings.Builder
	var offsetMs int64
	for i := range r.Chunks {
		c := &r.Chunks[i]
		if c.Status == ChunkPlayed {
			b.WriteString(c.Text)
			offsetMs += c.TotalMs
			continue
		}
		if c.Status == ChunkPlaying || c.Status == ChunkInterrupted {
			if len(c.Alignment) > 0 {
				limit := r.ConfirmedPositionMs - offsetMs
				if c.PlayedMs > 0 && (limit <= 0 || c.PlayedMs < limit) {
					limit = c.PlayedMs
				}
				if limit > 0 {
					b.WriteString(alignedText(c, limit))
				}
			}
		}
		// First partial/not-played chunk stops the confirmed prefix.
		break
	}
	text := b.String()
	// F4: ConfirmedText only expands.
	if len(text) > len(r.ConfirmedText) {
		r.ConfirmedText = text
	}
}

// alignedText returns the aligned characters whose audio ends within the
// chunk-local limit (milliseconds).
func alignedText(c *ChunkRecord, limitMs int64) string {
	if limitMs <= 0 || len(c.Alignment) == 0 {
		return ""
	}
	runes := []rune(c.Text)
	var b strings.Builder
	for _, a := range c.Alignment {
		if a.AudioEndMs > limitMs {
			break
		}
		if a.TextStartRune < 0 || a.TextEndRune > len(runes) || a.TextStartRune > a.TextEndRune {
			continue
		}
		b.WriteString(string(runes[a.TextStartRune:a.TextEndRune]))
	}
	return b.String()
}

// Seal closes the old generation's ledger (F3). If an interrupt is pending
// settlement it is marked uncertain.
func (l *InteractionLedger) Seal(responseID string, now time.Time) {
	r := l.Response(responseID)
	if r == nil || r.Sealed {
		return
	}
	if r.Interrupted != nil && !r.Interrupted.Settled {
		r.SettlementUncertain = true
		r.Interrupted.SettlementUncertain = true
	}
	r.Sealed = true
	r.UpdatedAt = now
}

// AttachInterrupt records an interrupt snapshot on the response record.
func (l *InteractionLedger) AttachInterrupt(responseID string, rec InterruptRecord, now time.Time) {
	r := l.Response(responseID)
	if r == nil {
		return
	}
	cp := rec
	r.Interrupted = &cp
	if r.Playback == PlaybackIdle || r.Playback == PlaybackBuffering || r.Playback == PlaybackPlaying || r.Playback == PlaybackPaused {
		if CanTransitionPlayback(r.Playback, PlaybackInterrupted) {
			r.Playback = PlaybackInterrupted
		}
	}
	r.UpdatedAt = now
}

// Prune bounds the long-lived ledger: keep the newest maxInputs inputs and
// maxResponses responses (voice.global is reused for the process lifetime).
func (l *InteractionLedger) Prune(maxInputs, maxResponses int) {
	if l == nil {
		return
	}
	if maxInputs > 0 && len(l.Inputs) > maxInputs {
		l.Inputs = append([]InputRecord(nil), l.Inputs[len(l.Inputs)-maxInputs:]...)
	}
	if maxResponses > 0 && len(l.Order) > maxResponses {
		keep := make(map[string]bool, maxResponses)
		start := len(l.Order) - maxResponses
		for _, id := range l.Order[start:] {
			keep[id] = true
		}
		for id := range l.Responses {
			if !keep[id] {
				delete(l.Responses, id)
			}
		}
		l.Order = append([]string(nil), l.Order[start:]...)
	}
}

func (l *InteractionLedger) Snapshot() *InteractionLedger {
	if l == nil {
		return nil
	}
	cp := &InteractionLedger{
		SessionID: l.SessionID,
		Inputs:    append([]InputRecord(nil), l.Inputs...),
		Responses: make(map[string]*ResponseRecord, len(l.Responses)),
		Order:     append([]string(nil), l.Order...),
	}
	for id, r := range l.Responses {
		rc := *r
		rc.Chunks = append([]ChunkRecord(nil), r.Chunks...)
		if r.Interrupted != nil {
			ir := *r.Interrupted
			rc.Interrupted = &ir
		}
		cp.Responses[id] = &rc
	}
	return cp
}

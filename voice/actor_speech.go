package voice

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/events/integration"
)

func payloadAs[T any](p integration.Payload) (T, bool) {
	var zero T
	if p == nil {
		return zero, false
	}
	if v, ok := p.(T); ok {
		return v, true
	}
	return zero, false
}

func (r *Runtime) responseForTask(taskID, responseID string) *VoiceResponse {
	if id := r.taskToResponse[taskID]; id != "" {
		if resp := r.session.Responses[id]; resp != nil {
			return resp
		}
	}
	if responseID != "" {
		if resp := r.session.Responses[responseID]; resp != nil {
			r.taskToResponse[taskID] = responseID
			return resp
		}
	}
	return nil
}

func (r *Runtime) onSpeechEvent(ev integration.Event) {
	env := ev.Envelope
	responseID := env.ResponseID
	taskID := env.SpeechTaskID
	segmentID := env.SegmentID
	if taskID != "" {
		if id := r.taskToResponse[taskID]; id != "" && responseID == "" {
			responseID = id
		}
	}
	resp := r.responseForTask(taskID, responseID)
	if resp == nil {
		// Late speech event after response/session close: drop safely.
		return
	}
	if taskID != "" {
		r.taskToResponse[taskID] = resp.ID
	}
	now := r.now()
	switch ev.Type {
	case integration.TypeSpeechTaskCreated:
		p, ok := payloadAs[integration.SpeechTaskCreated](ev.Payload)
		if !ok {
			return
		}
		if taskID != "" {
			resp.SpeechTaskID = taskID
			r.taskToResponse[taskID] = resp.ID
			// Only map a speech task to a response that actually exists; a mismatched
			// payload ResponseID would make every later event for this task vanish.
			if p.ResponseID != "" && r.session.Responses[p.ResponseID] != nil {
				r.taskToResponse[taskID] = p.ResponseID
			}
		}
		r.ledger.SetSpeechTask(resp.ID, taskID, now)
		r.syncResponseFromLedger(resp)
		if tr := r.ensureLatencyTrack(r.session.Turns[resp.TurnID]); tr != nil {
			if p.Voice.Provider != "" {
				tr.ttsProvider = p.Voice.Provider
			}
			if p.Voice.Model != "" {
				tr.ttsModel = p.Voice.Model
			}
			if p.Voice.VoiceID != "" {
				tr.ttsVoiceID = p.Voice.VoiceID
			}
			tr.setPolicy(p.Policy)
		}

	case integration.TypeSpeechTaskStarted:
		// no chunk state change

	case integration.TypeSpeechSegmentCreated:
		p, ok := payloadAs[integration.SpeechSegmentCreated](ev.Payload)
		if !ok {
			return
		}
		chunkID := segmentID
		if chunkID == "" {
			chunkID = p.SegmentID
		}
		if chunkID == "" {
			chunkID = fmt.Sprintf("%s:%d", taskID, p.Sequence)
		}
		if r.ledger.Response(resp.ID) == nil {
			return
		}
		text := p.NormalizedText
		if strings.TrimSpace(text) == "" {
			text = p.Text
		}
		r.ledger.AddChunk(resp.ID, ChunkRecord{
			ChunkID: chunkID, SegmentID: p.SegmentID, Sequence: p.Sequence,
			TextRange: TextRange{Start: p.SourceRange.Start, End: p.SourceRange.End},
			Text:      text, Status: ChunkPending, AudioFormat: AudioFormat{Codec: "wav"},
		}, now)
		if p.SegmentID != "" {
			r.segToChunk[p.SegmentID] = chunkID
		}
		r.syncResponseFromLedger(resp)
		if tr := r.ensureLatencyTrack(r.session.Turns[resp.TurnID]); tr != nil && tr.firstSegmentCreated.IsZero() {
			tr.firstSegmentCreated = timeOrNow(ev.Timestamp, now)
			tr.responseID = resp.ID
			tr.generation = resp.Generation
			if turn := r.session.Turns[resp.TurnID]; turn != nil {
				r.emitTurnLatency(turn, "measuring")
			}
		}

	case integration.TypeSpeechSegmentSynthesizing:
		// metadata only; no state transition until ready/failed

	case integration.TypeSpeechSegmentAudio:
		// 段内流式：段还没合成完就到位的分片。记进 chunk 的 Parts，立刻可投递。
		p, ok := payloadAs[integration.SpeechSegmentAudio](ev.Payload)
		if !ok {
			return
		}
		if r.ledger.Response(resp.ID) == nil {
			return
		}
		chunkID := r.segToChunk[p.SegmentID]
		if chunkID == "" {
			chunkID = p.SegmentID
			if chunkID == "" {
				chunkID = fmt.Sprintf("%s:%d", taskID, p.Sequence)
			}
			r.segToChunk[p.SegmentID] = chunkID
		}
		format := AudioFormat{
			Codec: p.AudioFormat.Codec, SampleRate: p.AudioFormat.SampleRate,
			Channels: p.AudioFormat.Channels, FrameMs: p.AudioFormat.FrameMs,
		}
		if format.Codec == "" {
			format.Codec = "wav"
		}
		if r.ledger.Chunk(resp.ID, chunkID) == nil {
			// 分片先于 segment.created（不该发生）时补建 chunk，不丢音频。
			r.ledger.AddChunk(resp.ID, ChunkRecord{
				ChunkID: chunkID, SegmentID: p.SegmentID, Sequence: p.Sequence,
				Status: ChunkPending, AudioFormat: format,
			}, now)
		}
		r.ledger.AddChunkPart(resp.ID, chunkID, ChunkPart{
			Index: p.PartIndex, AudioRef: p.AudioRef, OffsetMs: p.OffsetMs, DurationMs: p.DurationMs,
		}, format, now)
		r.syncResponseFromLedger(resp)
		// 首片音频就绪即可出声（段内流式），不等整段合成完 —— 首声耗时按它算。
		if tr := r.ensureLatencyTrack(r.session.Turns[resp.TurnID]); tr != nil && tr.firstAudioReady.IsZero() {
			tr.firstAudioReady = timeOrNow(ev.Timestamp, now)
			tr.responseID = resp.ID
			tr.generation = resp.Generation
		}
		r.deliverReadyChunks()

	case integration.TypeSpeechSegmentReady:
		p, ok := payloadAs[integration.SpeechSegmentReady](ev.Payload)
		if !ok {
			return
		}
		chunkID := r.segToChunk[p.SegmentID]
		if chunkID == "" {
			chunkID = p.SegmentID
			if chunkID == "" {
				chunkID = fmt.Sprintf("%s:%d", taskID, p.Sequence)
			}
			r.segToChunk[p.SegmentID] = chunkID
		}
		text := p.NormalizedText
		if strings.TrimSpace(text) == "" {
			text = p.Text
		}
		lr := r.ledger.Response(resp.ID)
		if lr == nil {
			return
		}
		found := false
		for _, c := range lr.Chunks {
			if c.ChunkID == chunkID {
				found = true
				break
			}
		}
		if !found {
			r.ledger.AddChunk(resp.ID, ChunkRecord{
				ChunkID: chunkID, SegmentID: p.SegmentID, Sequence: p.Sequence,
				TextRange: TextRange{Start: p.SourceRange.Start, End: p.SourceRange.End},
				Text:      text, Status: ChunkPending,
			}, now)
		}
		ref := p.AudioRef
		format := AudioFormat{Codec: p.AudioFormat.Codec, SampleRate: p.AudioFormat.SampleRate, Channels: p.AudioFormat.Channels, FrameMs: p.AudioFormat.FrameMs}
		if format.Codec == "" {
			format.Codec = "wav"
		}
		r.ledger.MarkChunkReady(resp.ID, chunkID, ref, format, p.DurationMs, alignmentsFromIntegration(p.Alignment), now)
		r.syncResponseFromLedger(resp)
		if tr := r.ensureLatencyTrack(r.session.Turns[resp.TurnID]); tr != nil {
			readyAt := timeOrNow(ev.Timestamp, now)
			if tr.firstSegmentReady.IsZero() {
				tr.firstSegmentReady = readyAt
				tr.responseID = resp.ID
				tr.generation = resp.Generation
				if turn := r.session.Turns[resp.TurnID]; turn != nil {
					r.emitTurnLatency(turn, "measuring")
				}
			}
			if tr.firstAudioReady.IsZero() {
				tr.firstAudioReady = readyAt
			}
		}
		r.deliverReadyChunks()
		r.maybeEmitStreamFinal(resp, r.findChunk(resp, chunkID, 0))
		// 段内流式的分片可能早于 segment.ready 全部发完：收口元数据刚补上时，
		// 要再判一次「投递完成」，否则响应会一直留在 receiving。
		r.finishResponseDeliveryIfReady(resp)

	case integration.TypeSpeechSegmentFailed:
		p, ok := payloadAs[integration.SpeechSegmentFailed](ev.Payload)
		if !ok {
			return
		}
		chunkID := r.segToChunk[p.SegmentID]
		if chunkID == "" {
			chunkID = p.SegmentID
		}
		if chunkID == "" || r.findChunk(resp, chunkID, 0) == nil {
			r.emit("voice.error", map[string]any{
				"code": "segment_failed_without_chunk", "message": "segment failed before chunk creation",
				"response_id": resp.ID, "segment_id": p.SegmentID, "error_code": p.ErrorCode,
			})
		}
		r.ledger.MarkChunkFailed(resp.ID, chunkID, p.ErrorCode, now)
		r.syncResponseFromLedger(resp)
		r.emitChunkUpdated(resp, chunkID)
		r.finishResponseDeliveryIfReady(resp)
		r.deliverReadyChunks()

	case integration.TypeSpeechSegmentCancelled:
		p, ok := payloadAs[integration.SpeechSegmentCancelled](ev.Payload)
		if !ok {
			return
		}
		chunkID := r.segToChunk[p.SegmentID]
		if chunkID == "" {
			chunkID = p.SegmentID
		}
		r.ledger.MarkChunkCancelled(resp.ID, chunkID, now)
		r.syncResponseFromLedger(resp)
		r.emitChunkUpdated(resp, chunkID)
		r.finishResponseDeliveryIfReady(resp)

	case integration.TypeSpeechTaskCompleted, integration.TypeSpeechTaskPartialCompleted:
		if taskID == "" {
			taskID = resp.SpeechTaskID
		}
		if taskID != "" {
			r.taskCompleted[taskID] = true
		}
		r.syncResponseFromLedger(resp)
		r.finishResponseDeliveryIfReady(resp)
		r.deliverReadyChunks()
		if t := r.session.Turns[resp.TurnID]; t != nil {
			r.checkTurnCompletion(t)
		}

	case integration.TypeSpeechTaskFailed:
		p, ok := payloadAs[integration.SpeechTaskFailed](ev.Payload)
		if !ok {
			p = integration.SpeechTaskFailed{ErrorCode: "speech_task_failed", Message: "malformed speech task payload"}
		}
		lr := r.ledger.Response(resp.ID)
		if lr != nil {
			if CanTransitionDelivery(lr.Delivery, DeliveryFailed) {
				_ = r.ledger.SetDelivery(resp.ID, DeliveryFailed, now)
			}
		}
		resp.ErrorCode = p.ErrorCode
		r.syncResponseFromLedger(resp)
		r.emitGen("voice.response.failed", resp.Generation, map[string]any{
			"response_id": resp.ID, "generation": resp.Generation, "code": p.ErrorCode, "error": p.Message,
		})
		r.ledger.Seal(resp.ID, now)
		resp.Sealed = true
		r.persist("response", resp)
		if turn := r.session.Turns[resp.TurnID]; turn != nil {
			if tr := r.latency[turn.ID]; tr != nil && tr.firstAudioSent.IsZero() {
				r.emitTurnLatency(turn, "failed")
			}
		}
		r.maybeEndResponse(resp)
		if t := r.session.Turns[resp.TurnID]; t != nil {
			r.checkTurnCompletion(t)
		}

	case integration.TypeSpeechTaskCancelled:
		p, ok := payloadAs[integration.SpeechTaskCancelled](ev.Payload)
		if !ok {
			p = integration.SpeechTaskCancelled{Reason: "cancelled"}
		}
		lr := r.ledger.Response(resp.ID)
		if lr != nil {
			if CanTransitionDelivery(lr.Delivery, DeliveryCancelled) {
				_ = r.ledger.SetDelivery(resp.ID, DeliveryCancelled, now)
			}
			if CanTransitionPlayback(lr.Playback, PlaybackCancelled) {
				lr.Playback = PlaybackCancelled
			}
		}
		r.syncResponseFromLedger(resp)
		resp.Reason = p.Reason
		// F3: do not seal an interrupted response before the seal window/receipt.
		if lr == nil || lr.Interrupted == nil {
			r.ledger.Seal(resp.ID, now)
			resp.Sealed = true
		}
		r.persist("response", resp)
		if turn := r.session.Turns[resp.TurnID]; turn != nil {
			if tr := r.latency[turn.ID]; tr != nil && tr.firstAudioSent.IsZero() {
				r.emitTurnLatency(turn, "cancelled")
			}
		}
		r.maybeEndResponse(resp)
		if t := r.session.Turns[resp.TurnID]; t != nil {
			r.checkTurnCompletion(t)
		}
	}
}

func alignmentsFromIntegration(in []integration.TextAudioAlignment) []TextAudioAlignment {
	if len(in) == 0 {
		return nil
	}
	out := make([]TextAudioAlignment, len(in))
	for i, a := range in {
		out[i] = TextAudioAlignment{
			TextStartRune: a.TextStartRune, TextEndRune: a.TextEndRune,
			AudioStartMs: a.AudioStartMs, AudioEndMs: a.AudioEndMs, Word: a.Word,
		}
	}
	return out
}

func (r *Runtime) syncResponseFromLedger(resp *VoiceResponse) {
	if resp == nil {
		return
	}
	lr := r.ledger.Response(resp.ID)
	if lr == nil {
		return
	}
	resp.Delivery = lr.Delivery
	resp.Playback = lr.Playback
	resp.GeneratedText = lr.GeneratedText
	resp.GeneratedComplete = lr.GeneratedComplete
	resp.DeliveryOnly = lr.DeliveryOnly
	resp.Snapshot = PlaybackSnapshot{
		Status: lr.Playback, ConfirmedPositionMs: lr.ConfirmedPositionMs,
		ConfirmedChunkSeq: lr.ConfirmedChunkSeq, ConfirmedText: lr.ConfirmedText,
		PlaybackEpoch: lr.PlaybackEpoch, UpdatedAt: lr.UpdatedAt,
	}
	if lr.Interrupted != nil {
		ir := *lr.Interrupted
		resp.Interrupt = &ir
	}
	// Rebuild chunk projection from ledger (single source of truth).
	existing := make(map[string]*SpeechChunk, len(resp.Chunks))
	for _, c := range resp.Chunks {
		if c != nil {
			existing[c.ID] = c
		}
	}
	chunks := make([]*SpeechChunk, 0, len(lr.Chunks))
	for _, lc := range lr.Chunks {
		c := existing[lc.ChunkID]
		if c == nil {
			c = &SpeechChunk{ID: lc.ChunkID, ResponseID: resp.ID, CreatedAt: r.now()}
		}
		c.ResponseID = resp.ID
		c.SegmentID = lc.SegmentID
		c.Sequence = lc.Sequence
		c.TextRange = lc.TextRange
		c.SpeakText = lc.Text
		c.Status = lc.Status
		c.AudioRef = lc.AudioRef
		c.AudioFormat = lc.AudioFormat
		c.DurationMs = lc.TotalMs
		c.PlayedMs = lc.PlayedMs
		c.PlaybackEpoch = lc.PlaybackEpoch
		c.ErrorCode = lc.ErrorCode
		c.Delivered = lc.Delivered
		c.Acked = lc.Acked
		c.DeliveryUnconfirmed = lc.DeliveryUnconfirmed
		c.Parts = append([]ChunkPart(nil), lc.Parts...)
		c.PartsDelivered = lc.PartsDelivered
		c.StreamFinal = lc.StreamFinal
		c.Alignment = append([]TextAudioAlignment(nil), lc.Alignment...)
		c.DeliveredAt = lc.DeliveredAt
		c.CompletedAt = lc.CompletedAt
		chunks = append(chunks, c)
	}
	sort.SliceStable(chunks, func(i, j int) bool { return chunks[i].Sequence < chunks[j].Sequence })
	resp.Chunks = chunks
	resp.UpdatedAt = lr.UpdatedAt
}

func (r *Runtime) findChunk(resp *VoiceResponse, chunkID string, seq uint64) *SpeechChunk {
	if resp == nil {
		return nil
	}
	if chunkID != "" {
		for _, c := range resp.Chunks {
			if c != nil && c.ID == chunkID {
				return c
			}
		}
	}
	if seq > 0 {
		for _, c := range resp.Chunks {
			if c != nil && c.Sequence == seq {
				return c
			}
		}
	}
	return nil
}

func (r *Runtime) emitChunkUpdated(resp *VoiceResponse, chunkID string) {
	c := r.findChunk(resp, chunkID, 0)
	if c == nil {
		return
	}
	r.emitGen("voice.response.chunk.updated", resp.Generation, map[string]any{
		"response_id": resp.ID, "chunk_id": c.ID, "chunk_seq": c.Sequence,
		"status": string(c.Status), "played_ms": c.PlayedMs, "duration_ms": c.DurationMs,
		"error_code": c.ErrorCode,
	})
}

func (r *Runtime) advanceActiveResponse() {
	next := ""
	for _, id := range r.session.ResponseOrder {
		resp := r.session.Responses[id]
		if resp == nil {
			continue
		}
		if responseActiveDone(resp) {
			continue
		}
		next = id
		break
	}
	changed := next != r.session.ActiveResponseID
	r.session.ActiveResponseID = next
	if changed && next != "" {
		r.deliverReadyChunks()
	}
}

func responseActiveDone(resp *VoiceResponse) bool {
	if resp == nil {
		return true
	}
	switch resp.Delivery {
	case DeliveryInterrupted, DeliveryCancelled, DeliveryFailed:
		return true
	case DeliveryDelivered:
		if resp.DeliveryOnly {
			return true
		}
		return resp.TerminalPlayback()
	default:
		return false
	}
}

func (r *Runtime) deliverReadyChunks() {
	if r.session.Terminal() || r.session.Status == SessionSuspended {
		return
	}
	if r.inFlightCount >= r.cfg.MaxInFlightChunks {
		return
	}
	resp := r.session.Responses[r.session.ActiveResponseID]
	if resp == nil || resp.Delivery != DeliveryReceiving {
		return
	}
	if len(r.loadingChunks) > 0 {
		return
	}
	// Strict sequence order: a pending/loading earlier chunk blocks later ones.
	for _, c := range resp.Chunks {
		if c == nil {
			continue
		}
		if len(c.Parts) > 0 {
			// 读盘失败的段不能再重试（否则每条错误消息又触发一次加载，形成忙等风暴）：
			// 跳过它让后续 chunk/响应收口。
			if c.Status == ChunkFailed || c.Status == ChunkCancelled {
				continue
			}
			// 段内流式：一片一片发，不等整段合成完（首片就能出声）。
			if c.PartsDelivered < len(c.Parts) {
				if r.loadingChunks[c.ID] {
					return
				}
				idx := c.PartsDelivered
				part := c.Parts[idx]
				r.loadingChunks[c.ID] = true
				ref := part.AudioRef
				chunkID := c.ID
				respID := resp.ID
				r.spawn(func() {
					ctx, cancel := contextWithTimeout(r.ctx, 10*time.Second)
					defer cancel()
					data, err := r.speech.ReadAudio(ctx, ref)
					r.deliver(MsgPartAudioLoaded{ResponseID: respID, ChunkID: chunkID, PartIndex: idx, Data: data, Err: err})
				})
				return
			}
			if c.Delivered {
				continue
			}
			// 分片都发完了但整段还没收口（segment.ready 未到）：等它把总时长/引用补上。
			return
		}
		switch c.Status {
		case ChunkPending:
			return
		case ChunkReady:
			if c.Delivered || c.AudioRef == nil {
				continue
			}
			if r.loadingChunks[c.ID] {
				return
			}
			r.loadingChunks[c.ID] = true
			ref := *c.AudioRef
			chunkID := c.ID
			respID := resp.ID
			r.spawn(func() {
				ctx, cancel := contextWithTimeout(r.ctx, 10*time.Second)
				defer cancel()
				data, err := r.speech.ReadAudio(ctx, ref)
				r.deliver(MsgAudioLoaded{ResponseID: respID, ChunkID: chunkID, Data: data, Err: err})
			})
			return
		default:
			// delivered/playing/played/gap: move on to next chunk.
		}
	}
}

func (r *Runtime) onAudioLoaded(m MsgAudioLoaded) {
	delete(r.loadingChunks, m.ChunkID)
	resp := r.session.Responses[m.ResponseID]
	if resp == nil {
		r.deliverReadyChunks()
		return
	}
	now := r.now()
	if m.Err != nil {
		r.ledger.MarkChunkFailed(resp.ID, m.ChunkID, "audio_read_failed", now)
		r.syncResponseFromLedger(resp)
		r.emitChunkUpdated(resp, m.ChunkID)
		r.finishResponseDeliveryIfReady(resp)
		r.deliverReadyChunks()
		return
	}
	if resp.ID != r.session.ActiveResponseID || resp.Delivery != DeliveryReceiving {
		// Queued response or interrupted: keep chunk ready; it will be
		// delivered later if the response is still active, or cancelled.
		if resp.Delivery != DeliveryReceiving {
			r.ledger.MarkChunkCancelled(resp.ID, m.ChunkID, now)
			r.syncResponseFromLedger(resp)
		}
		r.deliverReadyChunks()
		return
	}
	chunk := r.findChunk(resp, m.ChunkID, 0)
	if chunk == nil || chunk.Status != ChunkReady || chunk.Delivered {
		r.deliverReadyChunks()
		return
	}
	// Control metadata precedes the binary frame (06 §2.2). Delivery is only
	// recorded after the transport actually accepts the audio frame.
	r.emitGen("voice.response.chunk", resp.Generation, map[string]any{
		"response_id": resp.ID, "chunk_id": chunk.ID, "chunk_seq": chunk.Sequence,
		"segment_id": chunk.SegmentID, "generation": resp.Generation,
		"text": chunk.SpeakText, "audio_format": audioFormatMap(chunk.AudioFormat),
		"duration_ms": chunk.DurationMs, "delivery": "binary",
		"audio_ref": chunk.AudioRef,
	})
	err := r.out.EmitAudio(AudioFrame{
		ResponseID: resp.ID, ChunkID: chunk.ID, Generation: resp.Generation,
		ChunkSeq: uint32(chunk.Sequence), OffsetMs: 0, Codec: codecByte(chunk.AudioFormat.Codec),
		Data: m.Data,
	})
	if err != nil {
		r.handleEmitAudioFailure(resp, err, now)
		return
	}
	if tr := r.latency[resp.TurnID]; tr != nil && tr.firstAudioSent.IsZero() {
		tr.firstAudioSent = r.now()
		tr.responseID = resp.ID
		tr.generation = resp.Generation
		if turn := r.session.Turns[resp.TurnID]; turn != nil {
			r.emitTurnLatency(turn, "first_audio")
		}
	}
	r.ledger.MarkChunkDelivered(resp.ID, m.ChunkID, now, false)
	r.syncResponseFromLedger(resp)
	chunk = r.findChunk(resp, m.ChunkID, 0)
	if chunk == nil {
		return
	}
	r.inFlight[chunk.ID] = true
	r.inFlightCount++
	r.armCreditTimer(chunk.ID)
	r.finishResponseDeliveryIfReady(resp)
	r.deliverReadyChunks()
}

// （保留 chunk，恢复时重投递）；背压/断连 = 带可观测 code 封口，绝不静默丢音频。
func (r *Runtime) handleEmitAudioFailure(resp *VoiceResponse, err error, now time.Time) {
	if errors.Is(err, ErrNoTransport) {
		// Client disconnected/suspended between scheduling and send: keep the
		// chunk Ready; onResume re-arms delivery. Do not spin retries here.
		return
	}
	code := "client_backpressure"
	if !errors.Is(err, ErrTransportBackpressure) {
		code = "client_disconnected"
	}
	if lr := r.ledger.Response(resp.ID); lr != nil {
		if CanTransitionDelivery(lr.Delivery, DeliveryFailed) {
			_ = r.ledger.SetDelivery(resp.ID, DeliveryFailed, now)
		}
	}
	resp.ErrorCode = code
	r.syncResponseFromLedger(resp)
	r.emitGen("voice.response.failed", resp.Generation, map[string]any{
		"response_id": resp.ID, "generation": resp.Generation, "code": code, "error": err.Error(),
	})
	r.ledger.Seal(resp.ID, now)
	resp.Sealed = true
	r.persist("response", resp)
	if turn := r.session.Turns[resp.TurnID]; turn != nil {
		if tr := r.latency[turn.ID]; tr != nil && tr.firstAudioSent.IsZero() {
			r.emitTurnLatency(turn, "failed")
		}
	}
	r.maybeEndResponse(resp)
	if t := r.session.Turns[resp.TurnID]; t != nil {
		r.checkTurnCompletion(t)
	}
	r.deliverReadyChunks()
}

// onPartAudioLoaded 段内流式的一片音频读盘完成：首片发 chunk 元数据（stream=true，
// 时长待定），每片一个带 OffsetMs 的二进制帧；首片记 delivered（客户端逐帧 ack）。
func (r *Runtime) onPartAudioLoaded(m MsgPartAudioLoaded) {
	delete(r.loadingChunks, m.ChunkID)
	resp := r.session.Responses[m.ResponseID]
	if resp == nil {
		r.deliverReadyChunks()
		return
	}
	now := r.now()
	if m.Err != nil {
		r.ledger.MarkChunkFailed(resp.ID, m.ChunkID, "audio_read_failed", now)
		r.syncResponseFromLedger(resp)
		r.emitChunkUpdated(resp, m.ChunkID)
		r.finishResponseDeliveryIfReady(resp)
		r.deliverReadyChunks()
		return
	}
	if resp.ID != r.session.ActiveResponseID || resp.Delivery != DeliveryReceiving {
		// 响应还没轮到/已中断：分片留着，等它成为 active 后再发；被取消则不再发。
		if resp.Delivery != DeliveryReceiving {
			r.ledger.MarkChunkCancelled(resp.ID, m.ChunkID, now)
			r.syncResponseFromLedger(resp)
		}
		r.deliverReadyChunks()
		return
	}
	chunk := r.findChunk(resp, m.ChunkID, 0)
	if chunk == nil || m.PartIndex >= len(chunk.Parts) {
		r.deliverReadyChunks()
		return
	}
	part := chunk.Parts[m.PartIndex]
	if m.PartIndex == 0 {
		r.emitGen("voice.response.chunk", resp.Generation, map[string]any{
			"response_id": resp.ID, "chunk_id": chunk.ID, "chunk_seq": chunk.Sequence,
			"segment_id": chunk.SegmentID, "generation": resp.Generation,
			"text": chunk.SpeakText, "audio_format": audioFormatMap(chunk.AudioFormat),
			"duration_ms": chunk.DurationMs, "delivery": "binary", "stream": true,
			"audio_ref": chunk.AudioRef,
		})
	}
	err := r.out.EmitAudio(AudioFrame{
		ResponseID: resp.ID, ChunkID: chunk.ID, Generation: resp.Generation,
		ChunkSeq: uint32(chunk.Sequence), OffsetMs: uint32(part.OffsetMs),
		Codec: codecByte(chunk.AudioFormat.Codec), Data: m.Data,
	})
	if err != nil {
		r.handleEmitAudioFailure(resp, err, now)
		return
	}
	if m.PartIndex == 0 {
		if tr := r.latency[resp.TurnID]; tr != nil && tr.firstAudioSent.IsZero() {
			tr.firstAudioSent = r.now()
			tr.responseID = resp.ID
			tr.generation = resp.Generation
			if turn := r.session.Turns[resp.TurnID]; turn != nil {
				r.emitTurnLatency(turn, "first_audio")
			}
		}
		r.ledger.MarkChunkDelivered(resp.ID, m.ChunkID, now, false)
	}
	r.ledger.MarkChunkPartDelivered(resp.ID, m.ChunkID, m.PartIndex, now)
	r.syncResponseFromLedger(resp)
	chunk = r.findChunk(resp, m.ChunkID, 0)
	r.maybeEmitStreamFinal(resp, chunk)
	r.finishResponseDeliveryIfReady(resp)
	r.deliverReadyChunks()
}

// maybeEmitStreamFinal 分片全部发完、整段也合成完时补一条收口元数据（带总时长）：
// 客户端据此知道这一段没有后续音频，可以收口 playback.completed。
func (r *Runtime) maybeEmitStreamFinal(resp *VoiceResponse, chunk *SpeechChunk) {
	if resp == nil || chunk == nil || len(chunk.Parts) == 0 || chunk.StreamFinal {
		return
	}
	if chunk.Status == ChunkPending || chunk.PartsDelivered < len(chunk.Parts) {
		return
	}
	// 段还没合成完（segment.ready 未到，AudioRef 为空）时不能收口：chunk.Parts 是
	// 「已到位的分片」，不是「本段全部分片」—— 首片投递完就发 final 会让客户端按首片
	// 时长提前 playback.completed；后续分片到达时账本 TotalMs 已变大、而 playback 状态
	// 回不到 completed，响应永远停在 playing（2026-12 实测，真实流式 TTS 必现）。
	if chunk.AudioRef == nil {
		return
	}
	if resp.ID != r.session.ActiveResponseID || resp.Delivery != DeliveryReceiving {
		return
	}
	r.ledger.MarkChunkStreamFinal(resp.ID, chunk.ID)
	r.emitGen("voice.response.chunk", resp.Generation, map[string]any{
		"response_id": resp.ID, "chunk_id": chunk.ID, "chunk_seq": chunk.Sequence,
		"segment_id": chunk.SegmentID, "generation": resp.Generation,
		"text": chunk.SpeakText, "audio_format": audioFormatMap(chunk.AudioFormat),
		"duration_ms": chunk.DurationMs, "delivery": "binary", "stream": true, "final": true,
		"audio_ref": chunk.AudioRef,
	})
	r.syncResponseFromLedger(resp)
}

func contextWithTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return context.WithCancel(parent)
	}
	return context.WithTimeout(parent, d)
}

func audioFormatMap(f AudioFormat) map[string]any {
	return map[string]any{
		"codec": f.Codec, "sample_rate": f.SampleRate, "channels": f.Channels, "frame_ms": f.FrameMs,
	}
}

func codecByte(codec string) uint8 {
	switch strings.ToLower(codec) {
	case "pcm16", "pcm":
		return 1
	case "wav":
		return 2
	case "opus", "ogg":
		return 3
	case "mp3":
		return 4
	default:
		return 2
	}
}

func (r *Runtime) finishResponseDeliveryIfReady(resp *VoiceResponse) {
	if resp == nil || resp.Delivery != DeliveryReceiving {
		return
	}
	lr := r.ledger.Response(resp.ID)
	if lr == nil || lr.SpeechTaskID == "" || !r.taskCompleted[lr.SpeechTaskID] {
		return
	}
	delivered := 0
	for i := range lr.Chunks {
		c := &lr.Chunks[i]
		switch c.Status {
		case ChunkPending, ChunkReady:
			return // still waiting for synthesis/load
		case ChunkDelivered, ChunkPlaying, ChunkPlayed:
			// 段内流式：ChunkDelivered 在首片发出时就置上（状态不回退），分片没发完或
			// segment.ready 的收口元数据还没发出时不能算投递完成 —— 否则响应提前变
			// delivered，deliverReadyChunks 的 Receiving 闸把后续分片永远挡住
			// （2026-12 实证：gen8 3 片只发了 1 片、gen9 末块 10 片只发了 1 片）。
			if len(c.Parts) > 0 && (c.PartsDelivered < len(c.Parts) || !c.StreamFinal) {
				return
			}
			delivered++
		case ChunkInterrupted:
			if c.Delivered {
				delivered++
			}
		}
	}
	now := r.now()
	if delivered == 0 && len(lr.Chunks) > 0 {
		if CanTransitionDelivery(lr.Delivery, DeliveryFailed) {
			_ = r.ledger.SetDelivery(resp.ID, DeliveryFailed, now)
		}
		r.syncResponseFromLedger(resp)
		r.emitGen("voice.response.failed", resp.Generation, map[string]any{
			"response_id": resp.ID, "generation": resp.Generation, "code": "speech_no_audio", "error": "no deliverable audio",
		})
		r.ledger.Seal(resp.ID, now)
		resp.Sealed = true
		if turn := r.session.Turns[resp.TurnID]; turn != nil {
			if tr := r.latency[turn.ID]; tr != nil && tr.firstAudioSent.IsZero() {
				r.emitTurnLatency(turn, "failed")
			}
		}
		r.maybeEndResponse(resp)
		return
	}
	if CanTransitionDelivery(lr.Delivery, DeliveryDelivered) {
		_ = r.ledger.SetDelivery(resp.ID, DeliveryDelivered, now)
	}
	// 所有块在「投递完成」之前就已被客户端播完时（短音频 / 收口晚于播放结束），
	// maybeCompletePlayback 当时因 delivery != delivered 提前返回了；这里补判一次，
	// 否则 ledger.Playback 永远停在 playing、响应不收尾（2026-12 实测）。
	if lr := r.ledger.Response(resp.ID); lr != nil {
		r.ledger.maybeCompletePlayback(lr, now)
	}
	r.syncResponseFromLedger(resp)
	r.persist("ledger_snapshot", r.ledger.Snapshot())
	r.armPlaybackWatchdog(resp)
	r.maybeEndResponse(resp)
}

// armPlaybackWatchdog 在「音频已全部投递」时起一只看门狗：客户端本应很快回报
// playback.started，若 DeliveryCreditTimeout 内没有任何播放进展，这条响应就会
// 永远占着 ActiveResponseID，排队的后续响应全被饿死（2026-12 卡死实证：响应
// delivery=delivered/playback=idle/confirmed=0 挂了几十秒，直到用户按停止）。
// 超时后由 onPlaybackTimeout 判失败并推进。
func (r *Runtime) armPlaybackWatchdog(resp *VoiceResponse) {
	if resp == nil || resp.DeliveryOnly {
		return
	}
	if resp.Snapshot.ConfirmedPositionMs > 0 || resp.Snapshot.ConfirmedChunkSeq > 0 {
		return
	}
	if resp.Playback != PlaybackIdle {
		return
	}
	if r.playbackTimers == nil {
		r.playbackTimers = map[string]*time.Timer{}
	}
	if r.playbackTimers[resp.ID] != nil {
		return
	}
	id := resp.ID
	r.playbackTimers[id] = time.AfterFunc(r.cfg.DeliveryCreditTimeout, func() {
		r.deliver(MsgPlaybackTimeout{ResponseID: id})
	})
}

func (r *Runtime) stopPlaybackTimer(responseID string) {
	if responseID == "" {
		return
	}
	if t := r.playbackTimers[responseID]; t != nil {
		t.Stop()
		delete(r.playbackTimers, responseID)
	}
}

func (r *Runtime) clearPlaybackTimers() {
	for id, t := range r.playbackTimers {
		t.Stop()
		delete(r.playbackTimers, id)
	}
}

// onPlaybackTimeout 看门狗到期：响应仍是当前活跃响应、已投递完、却没有任何播放进展，
// 判投递失败并推进到下一条（否则整个语音会话卡死）。
func (r *Runtime) onPlaybackTimeout(responseID string) {
	delete(r.playbackTimers, responseID)
	resp := r.session.Responses[responseID]
	if resp == nil || r.responseEnded[resp.ID] {
		return
	}
	if resp.ID != r.session.ActiveResponseID || resp.Delivery != DeliveryDelivered {
		return
	}
	if resp.Snapshot.ConfirmedPositionMs > 0 || resp.Snapshot.ConfirmedChunkSeq > 0 {
		return
	}
	if resp.Playback != PlaybackIdle {
		return
	}
	r.failResponseDelivery(resp, "playback_timeout", "音频已投递但客户端未回报播放，已跳过该响应", r.now())
}

// failResponseDelivery 把响应判为投递失败并收口（与 handleEmitAudioFailure 同一出口）：
// 发出 voice.response.failed + voice.response.ended(reason=failed)，推进 ActiveResponseID。
func (r *Runtime) failResponseDelivery(resp *VoiceResponse, code, message string, now time.Time) {
	if resp == nil {
		return
	}
	r.stopPlaybackTimer(resp.ID)
	for _, c := range resp.Chunks {
		if c != nil {
			r.releaseCredit(c.ID)
		}
	}
	if lr := r.ledger.Response(resp.ID); lr != nil {
		if CanTransitionDelivery(lr.Delivery, DeliveryFailed) {
			_ = r.ledger.SetDelivery(resp.ID, DeliveryFailed, now)
		}
	}
	resp.ErrorCode = code
	r.syncResponseFromLedger(resp)
	r.emitGen("voice.response.failed", resp.Generation, map[string]any{
		"response_id": resp.ID, "generation": resp.Generation, "code": code, "error": message,
	})
	r.ledger.Seal(resp.ID, now)
	resp.Sealed = true
	r.persist("response", resp)
	if turn := r.session.Turns[resp.TurnID]; turn != nil {
		if tr := r.latency[turn.ID]; tr != nil && tr.firstAudioSent.IsZero() {
			r.emitTurnLatency(turn, "failed")
		}
	}
	r.maybeEndResponse(resp)
	if t := r.session.Turns[resp.TurnID]; t != nil {
		r.checkTurnCompletion(t)
	}
	r.deliverReadyChunks()
}

// deliveryConfirmStalled 判断当前活跃响应是否「已经全部投递、却从未回报过任何播放」：
// 投递额度回收后客户端仍然一个播放事件都没有，响应永远结束不了（后续响应被饿死）。
func (r *Runtime) deliveryConfirmStalled(resp *VoiceResponse) bool {
	if resp == nil || resp.ID != r.session.ActiveResponseID {
		return false
	}
	if resp.Delivery != DeliveryReceiving && resp.Delivery != DeliveryDelivered {
		return false
	}
	if r.inFlightCount > 0 || len(r.loadingChunks) > 0 {
		return false
	}
	if resp.Snapshot.ConfirmedPositionMs > 0 || resp.Snapshot.ConfirmedChunkSeq > 0 {
		return false
	}
	if resp.Playback != PlaybackIdle {
		return false
	}
	lr := r.ledger.Response(resp.ID)
	if lr == nil || len(lr.Chunks) == 0 {
		return false
	}
	for i := range lr.Chunks {
		c := &lr.Chunks[i]
		switch c.Status {
		case ChunkPending, ChunkReady, ChunkPlaying, ChunkPlayed:
			return false
		case ChunkDelivered:
			// 段内流式：分片还没发完（收口元数据未发）说明合成/投递仍在进行。
			if len(c.Parts) > 0 && (!c.StreamFinal || c.PartsDelivered < len(c.Parts)) {
				return false
			}
		}
	}
	return true
}

func (r *Runtime) maybeEndResponse(resp *VoiceResponse) {
	if resp == nil || r.responseEnded[resp.ID] {
		return
	}
	reason := ""
	uncertain := false
	switch resp.Delivery {
	case DeliveryDelivered:
		if resp.DeliveryOnly {
			reason = "delivered"
		} else if resp.TerminalPlayback() {
			reason = string(resp.Playback)
		}
	case DeliveryInterrupted:
		// F3: wait for the seal window to close (client receipt or timeout).
		if resp.Sealed {
			reason = "interrupted"
			if lr := r.ledger.Response(resp.ID); lr != nil {
				uncertain = lr.SettlementUncertain
			}
		}
	case DeliveryCancelled:
		reason = "cancelled"
	case DeliveryFailed:
		reason = "failed"
	}
	if reason == "" {
		return
	}
	// 正常播报结束记下时刻：之后 250ms 的回声尾巴（onAudioFrame）与 2s 内归属门
	// echo 判定（gateTranscript OutputEndedAt）都以它为准。不能只在「播报期收到
	// 麦克风帧」时记（半双工本来就没帧），也不能在 250ms 后清掉（2s 窗就废了）。
	if reason == string(PlaybackCompleted) && resp.Interrupt == nil {
		r.outputEndedAt = r.now()
	}
	r.stopPlaybackTimer(resp.ID)
	r.responseEnded[resp.ID] = true
	// 响应收尾后打断状态必须清掉：bargeBuf/bargeTranscript/prober/引擎是「本次播报」
	// 的状态，连续听（输入常开、跨响应不换 input）时若不重置，下一次播报会带着上一轮
	// 的旧音频/旧转写/旧 VAD 概率进打断检测（旧转写里的关键字会立刻误打断）。
	r.resetBargeIn()
	payload := map[string]any{
		"response_id": resp.ID, "turn_id": resp.TurnID, "generation": resp.Generation, "reason": reason,
	}
	if uncertain {
		payload["settlement_uncertain"] = true
	}
	if resp.ErrorCode != "" {
		payload["code"] = resp.ErrorCode
	}
	r.emitGen("voice.response.ended", resp.Generation, payload)
	r.persist("response", resp)
	r.advanceActiveResponse()
	if t := r.session.Turns[resp.TurnID]; t != nil {
		r.checkTurnCompletion(t)
	}
	r.pruneHistory()
}

func (r *Runtime) onChunkAck(m MsgChunkAck) {
	resp := r.session.Responses[m.ResponseID]
	if resp == nil {
		return
	}
	if m.Generation != 0 && m.Generation != resp.Generation {
		return
	}
	chunk := r.findChunk(resp, m.ChunkID, m.ChunkSeq)
	if chunk == nil {
		return
	}
	r.ledger.MarkChunkAcked(resp.ID, chunk.ID, r.now())
	r.syncResponseFromLedger(resp)
	r.releaseCredit(chunk.ID)
	r.deliverReadyChunks()
}

func (r *Runtime) armCreditTimer(chunkID string) {
	if chunkID == "" {
		return
	}
	if r.creditTimers == nil {
		r.creditTimers = map[string]*time.Timer{}
	}
	if t := r.creditTimers[chunkID]; t != nil {
		t.Stop()
	}
	r.creditTimers[chunkID] = time.AfterFunc(r.cfg.DeliveryCreditTimeout, func() {
		r.deliver(MsgCreditTimeout{ChunkID: chunkID})
	})
}

func (r *Runtime) releaseCredit(chunkID string) {
	if chunkID == "" {
		return
	}
	if t := r.creditTimers[chunkID]; t != nil {
		t.Stop()
		delete(r.creditTimers, chunkID)
	}
	if r.inFlight[chunkID] {
		delete(r.inFlight, chunkID)
		if r.inFlightCount > 0 {
			r.inFlightCount--
		}
	}
}

func (r *Runtime) clearCredits() {
	for id, t := range r.creditTimers {
		t.Stop()
		delete(r.creditTimers, id)
	}
	r.inFlight = map[string]bool{}
	r.inFlightCount = 0
}

func (r *Runtime) onCreditTimeout(m MsgCreditTimeout) {
	if m.ChunkID == "" || !r.inFlight[m.ChunkID] {
		return
	}
	r.releaseCredit(m.ChunkID)
	r.emit("voice.error", map[string]any{
		"code": "delivery_timeout", "message": "音频块投递确认超时，已回收投递额度", "chunk_id": m.ChunkID,
	})
	r.deliverReadyChunks()
	if resp := r.session.Responses[r.session.ActiveResponseID]; r.deliveryConfirmStalled(resp) {
		r.failResponseDelivery(resp, "delivery_timeout", "音频块投递确认超时，客户端未回报播放，已跳过该响应", r.now())
	}
}

func (r *Runtime) onPlayback(p PlaybackProgress) {
	resp := r.session.Responses[p.ResponseID]
	if resp == nil {
		return
	}
	if p.Generation != 0 && p.Generation != resp.Generation {
		return
	}
	if p.PlaybackEpoch > 0 && p.PlaybackEpoch < resp.Snapshot.PlaybackEpoch {
		return
	}
	chunk := r.findChunk(resp, p.ChunkID, p.ChunkSeq)
	if chunk != nil {
		// Client ack/progress returns one credit (06 §5.1).
		switch p.Status {
		case "started", "progress", "completed", "interrupted", "failed":
			r.releaseCredit(chunk.ID)
		}
	}
	now := r.now()
	applied, err := r.ledger.ApplyPlayback(p, now)
	if err != nil {
		r.emit("voice.error", map[string]any{"code": "invalid_playback_progress", "message": err.Error()})
		return
	}
	if !applied {
		return
	}
	r.stopPlaybackTimer(resp.ID)
	r.syncResponseFromLedger(resp)
	if chunk != nil {
		r.emitGen("voice.response.chunk.updated", resp.Generation, map[string]any{
			"response_id": resp.ID, "chunk_id": chunk.ID, "chunk_seq": chunk.Sequence,
			"status": string(chunk.Status), "played_ms": chunk.PlayedMs, "duration_ms": chunk.DurationMs,
			"audio_position_ms": resp.Snapshot.ConfirmedPositionMs, "playback_epoch": resp.Snapshot.PlaybackEpoch,
		})
	}
	switch p.Status {
	case "interrupted":
		if resp.Interrupt != nil {
			if t, ok := r.sealTimers[resp.ID]; ok {
				t.Stop()
				delete(r.sealTimers, resp.ID)
			}
			r.ledger.Seal(resp.ID, now)
			resp.Sealed = true
			r.syncResponseFromLedger(resp)
		}
		r.maybeEndResponse(resp)
	case "failed":
		if lr := r.ledger.Response(resp.ID); lr != nil {
			if CanTransitionDelivery(lr.Delivery, DeliveryFailed) {
				_ = r.ledger.SetDelivery(resp.ID, DeliveryFailed, now)
			}
		}
		resp.ErrorCode = p.Reason
		if resp.ErrorCode == "" {
			resp.ErrorCode = "playback_failed"
		}
		r.syncResponseFromLedger(resp)
		r.emitGen("voice.response.failed", resp.Generation, map[string]any{
			"response_id": resp.ID, "generation": resp.Generation, "code": resp.ErrorCode, "error": "client playback failed",
		})
		r.ledger.Seal(resp.ID, now)
		resp.Sealed = true
		r.maybeEndResponse(resp)
	case "completed":
		// A completed receipt inside an interrupt seal window is the final
		// settlement for the old generation (06 §4.2 step 11).
		if resp.Interrupt != nil && !resp.Sealed {
			if t, ok := r.sealTimers[resp.ID]; ok {
				t.Stop()
				delete(r.sealTimers, resp.ID)
			}
			r.ledger.SettleInterrupt(resp.ID, now)
			r.ledger.Seal(resp.ID, now)
			resp.Sealed = true
			r.syncResponseFromLedger(resp)
		}
		r.maybeEndResponse(resp)
		r.advanceActiveResponse()
		r.deliverReadyChunks()
	}
	if t := r.session.Turns[resp.TurnID]; t != nil {
		r.checkTurnCompletion(t)
	}
}

func (r *Runtime) onSealTimer(m MsgSealTimer) {
	delete(r.sealTimers, m.ResponseID)
	resp := r.session.Responses[m.ResponseID]
	if resp == nil {
		return
	}
	now := r.now()
	r.ledger.Seal(resp.ID, now)
	resp.Sealed = true
	r.syncResponseFromLedger(resp)
	r.persist("ledger_snapshot", r.ledger.Snapshot())
	r.maybeEndResponse(resp)
}

func (r *Runtime) interruptActive(reason InterruptReason) {
	if reason == "" {
		reason = InterruptUserStop
	}
	resp := r.session.Responses[r.session.ActiveResponseID]
	if resp == nil {
		// Stop before any response started (agent is still thinking): cancel the
		// latest processing turn so the stop button is not a no-op. 排队未提交的轮
		//（pendingSubmits / pendingReports）不在此列 —— 它没有 agent run，打断它
		// 既停不了当前生成，还会让 submitBlocked 永远等一个不会结束的 run。
		for i := len(r.session.TurnOrder) - 1; i >= 0; i-- {
			turn := r.session.Turns[r.session.TurnOrder[i]]
			if turn == nil || turn.Terminal() || r.isQueuedTurn(turn.ID) {
				continue
			}
			if turn.Status == TurnProcessing || turn.Status == TurnCommitted {
				if CanTransitionTurn(turn.Status, TurnInterrupted) {
					r.setTurnStatus(turn, TurnInterrupted)
				}
				ir := InterruptRecord{
					ID: r.newID("int"), TurnID: turn.ID, Generation: r.session.Generation,
					Reason: reason, CreatedAt: r.now(),
				}
				turn.Interrupt = &ir
				turn.Reason = string(reason)
				turn.UpdatedAt = r.now()
				r.session.Interrupts[ir.ID] = &ir
				r.session.InterruptOrder = append(r.session.InterruptOrder, ir.ID)
				r.cancelAgentRun(turn, reason)
				r.sendTurnCompleted(turn)
				r.persist("turn", turn)
				return
			}
			// 还在转写（端点已到、ASR 在途）：停止键必须掐掉这一轮，不能在用户按停之后
			// 还转录完成并提交给 agent（2026-12 corner case：说完立刻点停止仍被回复）。
			if turn.Status == TurnTranscribing || turn.Status == TurnRecognized {
				if r.activeTurnID == turn.ID {
					r.activeTurnID = ""
				}
				r.cancelTurn(turn, string(reason))
				r.clearSpec()
				return
			}
		}
		// 没有在跑的轮次、只剩排队未提交的用户轮：取消最新一条排队轮（从未提交 →
		// 记 runEnded，submitBlocked 不会等一个不会来的 run）。
		for i := len(r.pendingSubmits) - 1; i >= 0; i-- {
			id := r.pendingSubmits[i].turnID
			turn := r.session.Turns[id]
			if turn == nil || turn.Terminal() {
				r.pendingSubmits = append(r.pendingSubmits[:i], r.pendingSubmits[i+1:]...)
				continue
			}
			r.pendingSubmits = append(r.pendingSubmits[:i], r.pendingSubmits[i+1:]...)
			r.turnRunEnded[id] = true
			r.cancelTurn(turn, string(reason))
			r.flushPendingSubmits()
			break
		}
		return
	}
	if resp.TerminalDelivery() && resp.TerminalPlayback() {
		return
	}
	if resp.Delivery == DeliveryInterrupted || resp.Delivery == DeliveryCancelled || resp.Delivery == DeliveryFailed {
		return
	}
	now := r.now()
	lr := r.ledger.Response(resp.ID)
	if lr == nil {
		return
	}
	ir := InterruptRecord{
		ID: r.newID("int"), TurnID: resp.TurnID, ResponseID: resp.ID,
		Generation: resp.Generation, Reason: reason,
		AtMs: lr.ConfirmedPositionMs, ConfirmedPositionMs: lr.ConfirmedPositionMs,
		ConfirmedText: lr.ConfirmedText, PlaybackEpoch: lr.PlaybackEpoch,
		CreatedAt: now,
	}
	r.session.Interrupts[ir.ID] = &ir
	r.session.InterruptOrder = append(r.session.InterruptOrder, ir.ID)
	resp.Interrupt = &ir
	r.ledger.AttachInterrupt(resp.ID, ir, now)
	if lr.Delivery == DeliveryReceiving || lr.Delivery == DeliveryDelivered {
		if CanTransitionDelivery(lr.Delivery, DeliveryInterrupted) {
			_ = r.ledger.SetDelivery(resp.ID, DeliveryInterrupted, now)
		}
	}
	// Cancel undelivered chunks; delivered/playing chunks keep partial progress
	// and wait for the client's old-generation settlement receipt.
	for i := range lr.Chunks {
		c := &lr.Chunks[i]
		r.releaseCredit(c.ChunkID)
		switch c.Status {
		case ChunkPending, ChunkReady:
			if CanTransitionChunk(c.Status, ChunkCancelled) {
				c.Status = ChunkCancelled
			}
		case ChunkDelivered, ChunkPlaying:
			if CanTransitionChunk(c.Status, ChunkInterrupted) {
				c.Status = ChunkInterrupted
			}
		}
	}
	confirmedChunkID := ""
	confirmedComplete := false
	for i := range lr.Chunks {
		if lr.Chunks[i].Sequence == uint64(lr.ConfirmedChunkSeq) && lr.ConfirmedChunkSeq > 0 {
			confirmedChunkID = lr.Chunks[i].ChunkID
			confirmedComplete = lr.Chunks[i].Status == ChunkPlayed
			break
		}
	}
	r.session.Generation++ // fence: next response generation strictly greater
	r.syncResponseFromLedger(resp)
	r.emitGen("voice.response.interrupted", resp.Generation, map[string]any{
		"response_id": resp.ID, "turn_id": resp.TurnID, "run_id": resp.RunID,
		"generation": resp.Generation, "interrupt_id": ir.ID, "reason": string(reason),
		"confirmed_position_ms": ir.ConfirmedPositionMs, "confirmed_text": ir.ConfirmedText,
		"confirmed_chunk_seq": lr.ConfirmedChunkSeq, "confirmed_chunk_id": confirmedChunkID,
		"confirmed_complete": confirmedComplete, "playback_epoch": ir.PlaybackEpoch,
		"settlement_pending": true, "stop_playback": true,
	})
	r.sealTimers[resp.ID] = time.AfterFunc(r.cfg.SealWindow, func() {
		r.deliver(MsgSealTimer{ResponseID: resp.ID, InterruptID: ir.ID})
	})
	r.persist("ledger_snapshot", r.ledger.Snapshot())
	r.persist("response", resp)

	turn := r.session.Turns[resp.TurnID]
	if turn != nil {
		if turn.Interrupt == nil {
			cp := ir
			turn.Interrupt = &cp
		}
		if CanTransitionTurn(turn.Status, TurnInterrupted) {
			r.setTurnStatus(turn, TurnInterrupted)
		}
		turn.Reason = string(reason)
		turn.UpdatedAt = now
		r.cancelAgentRun(turn, reason)
	}
	r.injectPlaybackContext(resp, ir)
	r.speech.CancelResponse(resp.ID, string(reason))
	if turn := r.session.Turns[resp.TurnID]; turn != nil {
		if tr := r.latency[turn.ID]; tr != nil && tr.firstAudioSent.IsZero() && !tr.terminalEmitted {
			tr.terminalEmitted = true
			r.emitTurnLatency(turn, "cancelled")
		}
	}
}

func (r *Runtime) injectPlaybackContext(resp *VoiceResponse, ir InterruptRecord) {
	if r == nil || r.agent == nil || resp == nil {
		return
	}
	note := ContextNote{
		ResponseID: resp.ID, Generation: resp.Generation,
		ConfirmedText: ir.ConfirmedText, Coverage: "append_partial_and_note",
		Note: fmt.Sprintf("Playback interrupted (%s); only the confirmed prefix was heard.", ir.Reason),
	}
	r.spawn(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = r.agent.InjectContext(ctx, note)
	})
}

func (r *Runtime) onSuspend(reason string, connEpoch uint64) {
	if connEpoch != 0 && connEpoch < r.connEpoch {
		// A newer connection already resumed; ignore this stale disconnect.
		return
	}
	if r.session.Status != SessionReady && r.session.Status != SessionActive {
		return
	}
	if err := transitionSession(r.session, SessionSuspended); err != nil {
		return
	}
	r.session.UpdatedAt = r.now()
	r.currentInput = nil
	r.inputEndpointDone = false
	// Release delivery credits and requeue delivered-but-unacked chunks so a
	// reconnect can resume without leaking the 4-chunk window or losing audio.
	r.clearCredits()
	r.clearPlaybackTimers()
	if id := r.session.ActiveResponseID; id != "" {
		now := r.now()
		r.ledger.RequeueUnackedChunks(id, now)
		if resp := r.session.Responses[id]; resp != nil {
			r.syncResponseFromLedger(resp)
		}
		r.persist("ledger_snapshot", r.ledger.Snapshot())
	}
	r.emit("voice.session.suspended", map[string]any{"reason": reason})
	r.persist("voice_session", r.session)
	if r.graceTimer != nil {
		r.graceTimer.Stop()
	}
	r.graceTimer = time.AfterFunc(r.cfg.ResumeGrace, func() {
		r.deliver(MsgResumeTimeout{})
	})
}

func (r *Runtime) onResume(m MsgResume) {
	if m.ConnEpoch > r.connEpoch {
		r.connEpoch = m.ConnEpoch
	}
	if r.session.Terminal() {
		reason := "session_closed"
		if r.session.Status == SessionFailed {
			reason = "session_failed"
		}
		r.emit("voice.session.resync_required", map[string]any{
			"reason": reason, "snapshot": r.snapshotLocked(),
		})
		return
	}
	reason := ""
	if m.InstanceEpoch != 0 && m.InstanceEpoch != r.session.InstanceEpoch {
		reason = "server_restart"
	} else if m.SequenceGap {
		reason = "sequence_gap"
	} else if m.CurrentGeneration != r.session.Generation {
		reason = "generation_mismatch"
	} else if m.ActiveResponseID != r.session.ActiveResponseID {
		reason = "active_response_mismatch"
	} else if m.PlaybackEpoch > 0 && m.PlaybackEpoch < r.maxPlaybackEpoch() {
		reason = "stale_epoch"
	}
	if r.graceTimer != nil {
		r.graceTimer.Stop()
		r.graceTimer = nil
	}
	if reason != "" {
		if r.session.Status == SessionSuspended {
			r.setSessionStatus(SessionActive)
		}
		r.currentInput = nil
		r.emit("voice.session.resync_required", map[string]any{
			"reason": reason, "snapshot": r.snapshotLocked(),
		})
		return
	}
	if r.session.Status == SessionSuspended || r.session.Status == SessionReady {
		r.setSessionStatus(SessionActive)
	}
	now := r.now()
	// Apply the client's declared confirmed prefix monotonically (clamped to the
	// delivered prefix); a client that is behind never rolls the ledger back.
	if id := r.session.ActiveResponseID; id != "" && (m.ConfirmedPositionMs > 0 || m.ConfirmedChunkSeq > 0) {
		r.ledger.NoteClientConfirmed(id, m.ConfirmedPositionMs, m.ConfirmedChunkSeq, now)
		if resp := r.session.Responses[id]; resp != nil {
			r.syncResponseFromLedger(resp)
		}
	}
	r.clearCredits()
	r.session.UpdatedAt = now
	// 挂起时看门狗被清掉了：恢复后如果活跃响应当初就已经投递完但还没人播，
	// 重新起一只，免得这次卡住再也没有超时兜底。
	if resp := r.session.Responses[r.session.ActiveResponseID]; resp != nil && resp.Delivery == DeliveryDelivered && resp.Playback == PlaybackIdle {
		r.armPlaybackWatchdog(resp)
	}
	replayCount := len(m.Replay)
	if m.ReplayCount > replayCount {
		replayCount = m.ReplayCount
	}
	r.emit("voice.session.resumed", map[string]any{
		"last_server_sequence": m.LastServerSequence,
		"replay_count":         replayCount,
		"snapshot":             r.snapshotLocked(),
	})
	r.persist("voice_session", r.session)
	r.deliverReadyChunks()
}

func (r *Runtime) maxPlaybackEpoch() uint64 {
	var max uint64
	for _, lr := range r.ledger.Responses {
		if lr.PlaybackEpoch > max {
			max = lr.PlaybackEpoch
		}
		for _, c := range lr.Chunks {
			if c.PlaybackEpoch > max {
				max = c.PlaybackEpoch
			}
		}
	}
	return max
}

func (r *Runtime) onResumeTimeout() {
	if r.session.Status != SessionSuspended {
		return
	}
	r.shutdown("resume_grace_timeout")
}

func (r *Runtime) onClose(reason string) {
	if reason == "" {
		reason = "host_close"
	}
	if r.session.Status == SessionClosed || r.session.Status == SessionFailed {
		r.closedReason = reason
		return
	}
	r.shutdown(reason)
}

func (r *Runtime) shutdown(reason string) {
	r.closedReason = reason
	r.currentInput = nil
	r.inputEndpointDone = false
	r.cancelPartialASR()
	r.resetRealtimeInputState()
	for id, t := range r.sealTimers {
		t.Stop()
		delete(r.sealTimers, id)
	}
	r.clearCredits()
	r.clearPlaybackTimers()
	if r.graceTimer != nil {
		r.graceTimer.Stop()
		r.graceTimer = nil
	}
	// Interrupt active output before closing (best-effort; no wait for Agent).
	if resp := r.session.Responses[r.session.ActiveResponseID]; resp != nil && !resp.TerminalDelivery() {
		r.interruptActive(InterruptSessionClose)
	}
	r.speech.CancelAll(reason)
	if r.session.Status != SessionClosing && r.session.Status != SessionClosed && r.session.Status != SessionFailed {
		r.setSessionStatus(SessionClosing)
	}
	if r.session.Status == SessionClosing {
		r.setSessionStatus(SessionClosed)
	}
	now := r.now()
	r.session.ClosedAt = &now
	r.session.CloseReason = reason
	r.session.UpdatedAt = now
	r.emit("voice.session.closed", map[string]any{"reason": reason})
	r.persist("voice_session", r.session)
	r.persist("ledger_snapshot", r.ledger.Snapshot())
}

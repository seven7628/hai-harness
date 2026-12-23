package voice

import "testing"

func TestSessionStateMachine(t *testing.T) {
	legal := [][2]SessionStatus{
		{SessionCreated, SessionInitializing},
		{SessionInitializing, SessionReady},
		{SessionReady, SessionActive},
		{SessionActive, SessionSuspended},
		{SessionSuspended, SessionActive},
		{SessionSuspended, SessionClosing},
		{SessionClosing, SessionClosed},
		{SessionReady, SessionFailed},
	}
	for _, p := range legal {
		if !CanTransitionSession(p[0], p[1]) {
			t.Errorf("expected legal %s -> %s", p[0], p[1])
		}
	}
	illegal := [][2]SessionStatus{
		{SessionClosed, SessionActive},
		{SessionFailed, SessionClosed},
		{SessionSuspended, SessionReady},
		{SessionReady, SessionSuspended},
		{SessionCreated, SessionActive},
	}
	for _, p := range illegal {
		if CanTransitionSession(p[0], p[1]) {
			t.Errorf("expected illegal %s -> %s", p[0], p[1])
		}
	}
	s := &VoiceSession{Status: SessionReady}
	if err := transitionSession(s, SessionActive); err != nil {
		t.Fatalf("transition failed: %v", err)
	}
	if err := transitionSession(s, SessionReady); err == nil {
		t.Fatalf("expected TransitionError")
	} else if _, ok := err.(*TransitionError); !ok {
		t.Fatalf("expected *TransitionError, got %T", err)
	}
}

func TestTurnStateMachine(t *testing.T) {
	path := []TurnStatus{TurnCreated, TurnListening, TurnTranscribing, TurnRecognized, TurnCommitted, TurnProcessing, TurnCompleted}
	for i := 0; i < len(path)-1; i++ {
		if !CanTransitionTurn(path[i], path[i+1]) {
			t.Errorf("expected legal %s -> %s", path[i], path[i+1])
		}
	}
	illegal := [][2]TurnStatus{
		{TurnCompleted, TurnProcessing},
		{TurnCancelled, TurnCommitted},
		{TurnFailed, TurnListening},
		{TurnCreated, TurnCommitted},
	}
	for _, p := range illegal {
		if CanTransitionTurn(p[0], p[1]) {
			t.Errorf("expected illegal %s -> %s", p[0], p[1])
		}
	}
	turn := &VoiceTurn{Status: TurnCreated}
	for _, st := range path[1:] {
		if err := transitionTurn(turn, st); err != nil {
			t.Fatalf("transition %s failed: %v", st, err)
		}
	}
	if !turn.Terminal() {
		t.Fatalf("completed turn must be terminal")
	}
}

func TestResponseStateMachines(t *testing.T) {
	r := &VoiceResponse{Delivery: DeliveryCreated, Playback: PlaybackIdle}
	if err := transitionDelivery(r, DeliveryReceiving); err != nil {
		t.Fatal(err)
	}
	if err := transitionDelivery(r, DeliveryDelivered); err != nil {
		t.Fatal(err)
	}
	if err := transitionDelivery(r, DeliveryFailed); err != nil {
		t.Fatal(err)
	}
	if err := transitionDelivery(r, DeliveryDelivered); err == nil {
		t.Fatalf("terminal delivery must not transition back")
	}

	p := &VoiceResponse{Playback: PlaybackIdle}
	for _, st := range []PlaybackStatus{PlaybackBuffering, PlaybackPlaying, PlaybackPaused, PlaybackPlaying, PlaybackCompleted} {
		if err := transitionPlayback(p, st); err != nil {
			t.Fatalf("playback -> %s: %v", st, err)
		}
	}
	if err := transitionPlayback(p, PlaybackPlaying); err == nil {
		t.Fatalf("completed playback must not reopen")
	}
}

func TestChunkStateMachine(t *testing.T) {
	c := &SpeechChunk{Status: ChunkPending}
	for _, st := range []ChunkStatus{ChunkReady, ChunkDelivered, ChunkPlaying, ChunkPlayed} {
		if err := transitionChunk(c, st); err != nil {
			t.Fatalf("chunk -> %s: %v", st, err)
		}
	}
	if err := transitionChunk(c, ChunkInterrupted); err != nil {
		t.Fatalf("played -> interrupted must be allowed (partial derivation): %v", err)
	}
	if err := transitionChunk(c, ChunkPlaying); err == nil {
		t.Fatalf("interrupted chunk must be terminal")
	}
}

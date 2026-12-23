package integration

import (
	"testing"
	"time"
)

func TestEnvelopeValidate(t *testing.T) {
	ts := time.Unix(1700000000, 0).UTC()
	base := Event{
		Envelope: Envelope{
			EventID:       "evt_1",
			Type:          TypeAgentResponseStarted,
			Version:       Version,
			Source:        SourceAgent,
			CorrelationID: "turn-1",
			Timestamp:     ts,
		},
		Payload: AgentResponseStarted{RunID: "r1", ResponseID: "resp_1", StartedAt: ts},
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("valid event rejected: %v", err)
	}

	cases := []struct {
		name string
		ev   Event
	}{
		{"missing event_id", func() Event { e := base; e.EventID = ""; return e }()},
		{"missing type", func() Event { e := base; e.Type = ""; return e }()},
		{"bad version", func() Event { e := base; e.Version = 99; return e }()},
		{"unknown source", func() Event { e := base; e.Source = "bogus"; return e }()},
		{"zero timestamp", func() Event { e := base; e.Timestamp = time.Time{}; return e }()},
		{"nil payload", func() Event { e := base; e.Payload = nil; return e }()},
		{"payload/type mismatch", func() Event {
			e := base
			e.Type = TypeAgentResponseCompleted
			return e
		}()},
	}
	for _, tc := range cases {
		if err := tc.ev.Validate(); err == nil {
			t.Errorf("%s: Validate() = nil, want error", tc.name)
		}
	}
}

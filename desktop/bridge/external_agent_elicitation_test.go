package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/events"
)

func TestElicitationSchemaConversionAndAnswerMapping(t *testing.T) {
	schema := json.RawMessage(`{
		"type": "object",
		"required": ["level", "ratio"],
		"properties": {
			"level": {"type": "string", "title": "Level", "enum": ["low", "high"]},
			"ratio": {"type": "number", "title": "Ratio"},
			"items": {"type": "array", "title": "Items", "items": {"type": "string", "anyOf": [{"const": "a", "title": "A"}, {"const": "b", "title": "B"}]}},
			"agree": {"type": "boolean", "title": "Agree"}
		}
	}`)
	form, err := parseElicitationSchema(schema)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(form.Fields) != 4 {
		t.Fatalf("fields = %d, want 4 (order preserved)", len(form.Fields))
	}
	if form.Fields[0].Name != "level" || form.Fields[1].Name != "ratio" || form.Fields[2].Name != "items" || form.Fields[3].Name != "agree" {
		t.Fatalf("property order = %+v", form.Fields)
	}
	items := form.questionItems()
	if items[0].Kind != "" || len(items[0].Options) != 2 {
		t.Fatalf("enum question = %+v", items[0])
	}
	if !items[2].Multi || len(items[2].Options) != 2 || items[2].Options[1].Label != "B" {
		t.Fatalf("array question = %+v", items[2])
	}
	if items[3].Kind != events.QuestionKindConfirm {
		t.Fatalf("boolean kind = %q, want confirm", items[3].Kind)
	}
	if items[0].Question != "Level" || items[1].Question != "Ratio" {
		t.Fatalf("question labels = %q / %q", items[0].Question, items[1].Question)
	}

	content, err := form.answersToContent([]events.QuestionAnswer{
		{QuestionId: "level", Answer: "high"},
		{QuestionId: "ratio", Answer: "1.5", Value: json.RawMessage(`{"text":"1.5"}`)},
		{QuestionId: "items", Answer: "A；b"},
		{QuestionId: "agree", Answer: "否", Value: json.RawMessage(`{"ok":false}`)},
	})
	if err != nil {
		t.Fatalf("answersToContent: %v", err)
	}
	if content["level"] != "high" {
		t.Fatalf("level = %v", content["level"])
	}
	if content["ratio"] != 1.5 {
		t.Fatalf("ratio = %v", content["ratio"])
	}
	gotItems, _ := content["items"].([]string)
	if strings.Join(gotItems, ",") != "a,b" {
		t.Fatalf("items = %v", content["items"])
	}
	if content["agree"] != false {
		t.Fatalf("agree = %v", content["agree"])
	}

	// Missing required answer → error (caller declines).
	if _, err := form.answersToContent([]events.QuestionAnswer{{QuestionId: "level", Answer: "low"}}); err == nil {
		t.Fatal("expected missing required answer error")
	}
	// Bad number → error (caller declines).
	if _, err := form.answersToContent([]events.QuestionAnswer{
		{QuestionId: "level", Answer: "low"},
		{QuestionId: "ratio", Answer: "not-a-number"},
	}); err == nil {
		t.Fatal("expected bad number error")
	}
	// Optional field omitted → accepted.
	content, err = form.answersToContent([]events.QuestionAnswer{
		{QuestionId: "level", Answer: "low"},
		{QuestionId: "ratio", Answer: "2"},
	})
	if err != nil {
		t.Fatalf("optional omission: %v", err)
	}
	if _, has := content["agree"]; has {
		t.Fatalf("unanswered optional field should be omitted: %v", content)
	}
}

func TestElicitationSchemaRejectsUnknownTypeAndEmptySchema(t *testing.T) {
	if _, err := parseElicitationSchema(json.RawMessage(`{"type":"object","properties":{"x":{"type":"object"}}}`)); err == nil {
		t.Fatal("expected unsupported property type error")
	}
	if _, err := parseElicitationSchema(json.RawMessage(`not json`)); err == nil {
		t.Fatal("expected bad schema error")
	}
	form, err := parseElicitationSchema(json.RawMessage(`{"type":"object","properties":{}}`))
	if err != nil {
		t.Fatalf("empty properties: %v", err)
	}
	if len(form.Fields) != 0 {
		t.Fatalf("fields = %d", len(form.Fields))
	}
}

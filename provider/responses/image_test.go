package responses

// 图像输出的协议适配（2026-12-10）。
//
// 钉住三件事：
//  1. 请求里**只有** Output.Image 非空时才出现 image_generation 工具（否则请求字节
//     必须与今天完全一致 —— 那是缓存与回归的底线）；
//  2. output_item.added 立刻发 Start（首字预算靠它，否则 90s 被杀并重试、每次重试计费）；
//  3. partial_image 每帧是**完整 PNG**，终图在 output_item.done 的 result（base64）。
//
// 用真实 SSE 形状（与 SDK 的 fixture 同源），不 mock SDK 类型 —— 适配器最容易错的地方
// 就是"字段名对不上"，mock 掉解析层等于不测。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/provider"
)

const testPNGBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

func TestResponsesImageGenerationStream(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		write := func(ev string, data string) { fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, data) }
		write("response.created", `{"type":"response.created","sequence_number":0,"response":{"id":"resp_1","object":"response","status":"in_progress","model":"m","output":[]}}`)
		// 1) item 一出现就发 Start
		write("response.output_item.added", `{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"ig_1","type":"image_generation_call","status":"in_progress"}}`)
		// 2) 两帧预览（完整 PNG）
		write("response.image_generation_call.partial_image", `{"type":"response.image_generation_call.partial_image","sequence_number":2,"output_index":0,"partial_image_index":0,"partial_image_b64":"`+testPNGBase64+`"}`)
		write("response.image_generation_call.partial_image", `{"type":"response.image_generation_call.partial_image","sequence_number":3,"output_index":0,"partial_image_index":1,"partial_image_b64":"`+testPNGBase64+`"}`)
		// 3) 终图
		write("response.output_item.done", `{"type":"response.output_item.done","sequence_number":4,"output_index":0,"item":{"id":"ig_1","type":"image_generation_call","status":"completed","result":"`+testPNGBase64+`","revised_prompt":"a gray tabby cat"}}`)
		write("response.completed", `{"type":"response.completed","sequence_number":5,"response":{"id":"resp_1","object":"response","status":"completed","model":"m","output":[],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`)
	}))
	defer srv.Close()

	p := NewResponsesProvider(provider.Dependencies{HTTPClient: srv.Client()}, srv.URL, "k")

	var starts, previews, ends int
	var end provider.LLMMediaEndEvent
	var start provider.LLMMediaStartEvent
	err := p.Stream(context.Background(), &provider.StreamRequest{
		Provider: "openai", Model: "gpt-image-test",
		Messages: []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "draw a cat"})},
		Output: &provider.MediaOutputRequest{
			Modalities: []string{"text", "image"},
			Image:      &provider.ImageOutRequest{Size: "1024x1024", PartialImages: 2},
		},
	}, func(e provider.StreamEvent) error {
		switch ev := e.(type) {
		case provider.LLMMediaStartEvent:
			starts++
			start = ev
		case provider.LLMMediaPreviewEvent:
			previews++
			if len(ev.Data) == 0 {
				t.Fatalf("预览帧没有原始字节")
			}
			if ev.Total != 2 {
				t.Fatalf("预览帧 Total = %d, want 2（来自请求里的 partial_images）", ev.Total)
			}
		case provider.LLMMediaEndEvent:
			ends++
			end = ev
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if starts != 1 || previews != 2 || ends != 1 {
		t.Fatalf("事件计数 start=%d preview=%d end=%d", starts, previews, ends)
	}
	if start.Kind != core.MediaKindImage || start.Mime != "image/png" {
		t.Fatalf("start = %+v", start)
	}
	if end.Status != "completed" || len(end.Data) == 0 {
		t.Fatalf("end = %+v", end)
	}
	want, _ := base64.StdEncoding.DecodeString(testPNGBase64)
	if string(end.Data) != string(want) {
		t.Fatal("终图字节被改写了 —— sha 是内容身份，必须原样")
	}
	if end.Origin.RevisedPrompt != "a gray tabby cat" {
		t.Fatalf("revised_prompt 没带出来: %+v", end.Origin)
	}

	// 请求侧：tools 里必须有 image_generation，且参数来自 ImageOutRequest。
	tools, _ := gotBody["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %#v", gotBody["tools"])
	}
	tool, _ := tools[0].(map[string]any)
	if tool["type"] != "image_generation" {
		t.Fatalf("tool = %#v", tool)
	}
	if tool["partial_images"] != float64(2) || tool["size"] != "1024x1024" {
		t.Fatalf("tool params = %#v", tool)
	}
}

// 不请求媒体时，请求里**不能**出现 image_generation 工具（否则纯文本请求也会变字节，
// 而且会改变 tools 段 → 已有会话的前缀缓存全失效）。
func TestResponsesNoImageToolWithoutOutput(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":1,\"response\":{\"id\":\"r\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"m\",\"output\":[]}}\n\n")
	}))
	defer srv.Close()

	p := NewResponsesProvider(provider.Dependencies{HTTPClient: srv.Client()}, srv.URL, "k")
	err := p.Stream(context.Background(), &provider.StreamRequest{
		Provider: "openai", Model: "m",
		Messages: []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})},
	}, func(provider.StreamEvent) error { return nil })
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if _, has := gotBody["tools"]; has {
		raw, _ := json.Marshal(gotBody["tools"])
		if strings.Contains(string(raw), "image_generation") {
			t.Fatalf("没有 Output 却带上了 image_generation: %s", raw)
		}
	}
}

func TestParseImageGenItem(t *testing.T) {
	item, ok := parseImageGenItem(json.RawMessage(`{"id":"ig_1","type":"image_generation_call","status":"completed","result":"AAA","revised_prompt":"x"}`))
	if !ok || item.Result != "AAA" || item.RevisedPrompt != "x" {
		t.Fatalf("parse = %+v ok=%v", item, ok)
	}
	if _, ok := parseImageGenItem(json.RawMessage(`{"type":"function_call"}`)); ok {
		t.Fatal("function_call 不该被当成图像生成 item")
	}
	if _, ok := parseImageGenItem(nil); ok {
		t.Fatal("空 raw 不该命中")
	}
}

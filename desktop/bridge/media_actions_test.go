package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/media"
	"github.com/seven7628/hai-harness/platform"
)

// putTestMedia 往当前测试 appData 的媒体库里放一张 1x1 png。
func putTestMedia(t *testing.T) (core.MediaRef, []byte) {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(uploadTinyPNGBase64)
	if err != nil {
		t.Fatal(err)
	}
	st := sharedMediaStore()
	if st == nil {
		t.Fatal("sharedMediaStore nil")
	}
	ref, err := st.Put(context.Background(), data, "image/png", "a gray tabby cat", &core.MediaOrigin{
		Source: "generated", Tool: "image_gen", Model: "gpt-image-1", Prompt: "a gray tabby cat",
	})
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	return ref, data
}

// TestMediaSaveToWorkspace 「保存到工作区」：复制到 <ws>/assets/image-<sha16>.png；再存重名加 -1。
func TestMediaSaveToWorkspace(t *testing.T) {
	m, buf := testManager(t)
	ref, data := putTestMedia(t)
	ws := t.TempDir()
	m.workspaces[ws] = &workspaceRuntime{path: ws}

	m.dispatch(cmd(7, "media_save", map[string]any{"workspace": ws, "sha": ref.SHA256}))
	lines := readLines(buf)
	last := lines[len(lines)-1]
	if last["ok"] != true {
		t.Fatalf("media_save failed: %+v", last)
	}
	d, _ := last["data"].(map[string]any)
	out, _ := d["path"].(string)
	wantRel := "assets/image-" + strings.TrimPrefix(core.MediaIDOf(ref.SHA256), "med_") + ".png"
	if rel, _ := d["rel"].(string); rel != wantRel {
		t.Fatalf("rel = %q, want %q", rel, wantRel)
	}
	got, err := os.ReadFile(out)
	if err != nil || string(got) != string(data) {
		t.Fatalf("saved file mismatch: err=%v", err)
	}
	if !strings.HasPrefix(out, filepath.Join(ws, "assets")) {
		t.Fatalf("saved outside workspace assets: %s", out)
	}

	// 再存一次：重名加 -1 后缀，不覆盖原文件。
	m.dispatch(cmd(8, "media_save", map[string]any{"workspace": ws, "sha": ref.SHA256}))
	lines = readLines(buf)
	last = lines[len(lines)-1]
	if last["ok"] != true {
		t.Fatalf("second media_save failed: %+v", last)
	}
	d, _ = last["data"].(map[string]any)
	out2, _ := d["path"].(string)
	if out2 == out || !strings.HasSuffix(out2, "-1.png") {
		t.Fatalf("second save should get a -1 suffix: %q", out2)
	}
	if _, err := os.Stat(out2); err != nil {
		t.Fatalf("second saved file missing: %v", err)
	}
}

// TestMediaSaveToWorkspaceRejectsUnknownWorkspace 未登记工作区 / 缺 sha / 缺文件 → 明确分类码。
func TestMediaSaveToWorkspaceRejectsUnknownWorkspace(t *testing.T) {
	m, buf := testManager(t)
	ref, _ := putTestMedia(t)
	ws := t.TempDir() // 没登记进 m.workspaces / wsReg

	m.dispatch(cmd(9, "media_save", map[string]any{"workspace": ws, "sha": ref.SHA256}))
	lines := readLines(buf)
	last := lines[len(lines)-1]
	if last["ok"] != false || last["code"] != "invalid_workspace" {
		t.Fatalf("unknown workspace: %+v", last)
	}

	m.workspaces[ws] = &workspaceRuntime{path: ws}
	m.dispatch(cmd(10, "media_save", map[string]any{"workspace": ws, "sha": "deadbeef"}))
	lines = readLines(buf)
	last = lines[len(lines)-1]
	if last["ok"] != false || last["code"] != "media_missing" {
		t.Fatalf("missing sha: %+v", last)
	}
}

// fakeArtifactCaller 记录 tools.call 参数并返回脚本化结果。
type fakeArtifactCaller struct {
	calls   []platform.ToolCallParams
	results []string // 每步的 JSON 回包
	errs    []error
}

func (f *fakeArtifactCaller) CallWithTimeout(_ context.Context, _ time.Duration, method string, params any, out any) error {
	if method != "tools.call" {
		return errors.New("unexpected method " + method)
	}
	p, ok := params.(platform.ToolCallParams)
	if !ok {
		return errors.New("unexpected params type")
	}
	idx := len(f.calls)
	f.calls = append(f.calls, p)
	if idx < len(f.errs) && f.errs[idx] != nil {
		return f.errs[idx]
	}
	if idx < len(f.results) && f.results[idx] != "" {
		return json.Unmarshal([]byte(f.results[idx]), out)
	}
	return nil
}

// TestPublishMediaArtifact 两步 publish：建 page 产物 → 写 index.html + image.png（base64）。
func TestPublishMediaArtifact(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\nfakebytes")
	fc := &fakeArtifactCaller{results: []string{
		`{"url":"open-artifact://artifact/art_1","view_url":"http://127.0.0.1:1/v/1","root":"/tmp/root"}`,
		`{"url":"open-artifact://artifact/art_1","view_url":"http://127.0.0.1:1/v/1"}`,
	}}
	info := platform.Caller{Session: "s1", Workspace: "/ws"}
	res, err := publishMediaArtifact(context.Background(), fc, info, `cat "hero" <1>`, png, "image/png", `a "cat" & dog`)
	if err != nil {
		t.Fatalf("publishMediaArtifact: %v", err)
	}
	if res.URL != "open-artifact://artifact/art_1" || res.ViewURL != "http://127.0.0.1:1/v/1" {
		t.Fatalf("result = %+v", res)
	}
	if len(fc.calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(fc.calls))
	}
	c1 := fc.calls[0]
	if c1.Name != "Artifact" || c1.Caller != info {
		t.Fatalf("call1 name/caller = %q / %+v", c1.Name, c1.Caller)
	}
	if c1.Arguments["action"] != "publish" || c1.Arguments["type_url"] != "open-artifact://type/page" ||
		c1.Arguments["title"] != `cat "hero" <1>` || c1.Arguments["location"] != "home" || c1.Arguments["open"] != "after_first_write" {
		t.Fatalf("call1 args = %+v", c1.Arguments)
	}
	c2 := fc.calls[1]
	if c2.Arguments["action"] != "publish" || c2.Arguments["url"] != "open-artifact://artifact/art_1" {
		t.Fatalf("call2 args = %+v", c2.Arguments)
	}
	files, _ := c2.Arguments["files"].(map[string]any)
	htmlDoc, _ := files["index.html"].(string)
	if !strings.Contains(htmlDoc, `<img src="image.png"`) || !strings.Contains(htmlDoc, `cat &#34;hero&#34; &lt;1&gt;`) {
		t.Fatalf("index.html = %q", htmlDoc)
	}
	if !strings.Contains(htmlDoc, `alt="a &#34;cat&#34; &amp; dog"`) {
		t.Fatalf("alt not escaped: %q", htmlDoc)
	}
	imgEntry, _ := files["image.png"].(map[string]any)
	if imgEntry["encoding"] != "base64" {
		t.Fatalf("image entry = %+v", imgEntry)
	}
	dec, err := base64.StdEncoding.DecodeString(imgEntry["content"].(string))
	if err != nil || string(dec) != string(png) {
		t.Fatalf("image content mismatch: err=%v", err)
	}
}

// TestPublishMediaArtifactErrors 第一步失败直接返回（不跑第二步）；无 url 也报错。
func TestPublishMediaArtifactErrors(t *testing.T) {
	boom := errors.New("daemon down")
	fc := &fakeArtifactCaller{errs: []error{boom}}
	if _, err := publishMediaArtifact(context.Background(), fc, platform.Caller{}, "t", []byte("x"), "image/png", "alt"); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want daemon down", err)
	}
	if len(fc.calls) != 1 {
		t.Fatalf("step 2 must not run after step 1 error: calls=%d", len(fc.calls))
	}
	fc2 := &fakeArtifactCaller{results: []string{`{}`}}
	if _, err := publishMediaArtifact(context.Background(), fc2, platform.Caller{}, "t", []byte("x"), "image/png", "alt"); err == nil || !strings.Contains(err.Error(), "no artifact url") {
		t.Fatalf("empty url err = %v", err)
	}
}

// TestMediaSaveArtifactUnavailable 平台未连接 → 明确 platform_unavailable（不静默）。
func TestMediaSaveArtifactUnavailable(t *testing.T) {
	m, buf := testManager(t)
	ref, _ := putTestMedia(t)
	prev := platformClientProvider
	platformClientProvider = nil
	t.Cleanup(func() { platformClientProvider = prev })

	m.dispatch(cmd(11, "media_save_artifact", map[string]any{"sha": ref.SHA256}))
	lines := readLines(buf)
	last := lines[len(lines)-1]
	if last["ok"] != false || last["code"] != "platform_unavailable" {
		t.Fatalf("platform unavailable: %+v", last)
	}

	m.dispatch(cmd(12, "media_save_artifact", map[string]any{}))
	lines = readLines(buf)
	last = lines[len(lines)-1]
	if last["ok"] != false || last["code"] != "invalid_arguments" {
		t.Fatalf("missing sha: %+v", last)
	}
}

// TestMediaArtifactTitle 标题取 Origin.Prompt 首行（截 60 rune），否则按 id。
func TestMediaArtifactTitle(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	rec := media.Record{SHA: sha, Origin: &core.MediaOrigin{Prompt: "first line\nsecond line"}}
	if got := mediaArtifactTitle(rec, sha); got != "first line" {
		t.Fatalf("title = %q", got)
	}
	long := strings.Repeat("画", 80)
	rec.Origin.Prompt = long
	got := mediaArtifactTitle(rec, sha)
	if r := []rune(got); len(r) != 61 || r[len(r)-1] != '…' {
		t.Fatalf("long title not truncated to 60 runes + ellipsis: len=%d", len([]rune(got)))
	}
	if got := mediaArtifactTitle(media.Record{SHA: sha}, sha); !strings.HasPrefix(got, "Generated image med_") {
		t.Fatalf("fallback title = %q", got)
	}
}

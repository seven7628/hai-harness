package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/internal/officekit"
	"github.com/seven7628/hai-harness/tools"
)

// fakeOfficeKit 造一套「能通过校验」的 kit（假 soffice + KIT.json），返回探测选项。
//
// 与 internal/officekit 的测试同一手法：**离线**、假二进制、真校验。bridge 侧要证明的
// 是「装配与降级正确」，不是「soffice 能转文档」（后者本机无 soffice，见报告）。
func fakeOfficeKit(t *testing.T, script string) officekit.ProbeOptions {
	t.Helper()
	root := t.TempDir()
	platform := officekit.CurrentPlatform()
	dir := filepath.Join(root, officekit.PinnedVersion, platform)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "soffice")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	manifest := map[string]any{
		"version": officekit.PinnedVersion, "platform": platform,
		"sha256": hex.EncodeToString(sum[:]), "buildAt": "test",
		"license": "MPL-2.0 / LGPL-3.0", "licenseUrl": "https://example.invalid/license",
		"sourceUrl": "https://example.invalid/source",
	}
	b, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(dir, "KIT.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return officekit.ProbeOptions{
		KitRoot:     root,
		LookPath:    func(string) (string, error) { return "", os.ErrNotExist },
		SystemPaths: []string{filepath.Join(root, "no-system-soffice")},
	}
}

// noKitOptions 让「kit 不可用」成为确定事实（不受本机是否装了 LibreOffice 影响）。
func noKitOptions(t *testing.T) officekit.ProbeOptions {
	t.Helper()
	return officekit.ProbeOptions{
		KitRoot:     filepath.Join(t.TempDir(), "absent"),
		LookPath:    func(string) (string, error) { return "", os.ErrNotExist },
		SystemPaths: []string{filepath.Join(t.TempDir(), "none")},
	}
}

// installOfficeState 把 manager 的办公组件状态换成可注入的版本（测试用）。
func installOfficeState(m *manager, opts officekit.ProbeOptions, render func(ctx context.Context, py officekit.PythonRuntime, pdf, outDir string, opt officekit.RenderOptions) (officekit.RenderResult, error)) {
	m.officeMu.Lock()
	defer m.officeMu.Unlock()
	m.office = &officeKitState{
		prober: officekit.NewProber(opts),
		sem:    make(chan struct{}, officeConvertConcurrency),
		render: render,
	}
}

// pdfScript 假 soffice：把输入「转成」一个 20 字节的假 PDF。
const pdfScript = `OUT=''
SRC=''
while [ $# -gt 0 ]; do
  case "$1" in
    --outdir) shift; OUT="$1" ;;
    *) SRC="$1" ;;
  esac
  shift
done
b=$(basename "$SRC")
b=${b%.*}
printf '%%PDF-1.4\n%% fake\n' > "$OUT/$b.pdf"
`

// waitResponse 轮询 stdout 直到出现指定 id 的 command_response。
// （原定义在已删除的 preview_convert_test.go；office_kit_status 测试仍需要它。）
func waitResponse(t *testing.T, buf *syncBuf, id int) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, l := range readLines(buf) {
			if l["event_type"] != "command_response" {
				continue
			}
			if n, ok := l["id"].(float64); ok && int(n) == id {
				return l
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting command_response id=%d", id)
	return nil
}

// 状态命令：kit 缺失是 **ok:true + available:false**，并带上平台矩阵（设置页要展示
// 「怎么装、多大、什么许可」）。不可用绝不能变成命令错误 —— 前端据此走降级。
func TestOfficeKitStatusCommand(t *testing.T) {
	m, buf := testManager(t)
	installOfficeState(m, noKitOptions(t), officekit.RenderImages)
	m.dispatch(cmd(3, "office_kit_status", nil))
	resp := waitResponse(t, buf, 3)
	if resp["ok"] != true {
		t.Fatalf("不可用不应是命令错误: %+v", resp)
	}
	data, _ := resp["data"].(map[string]any)
	kit, _ := data["kit"].(map[string]any)
	if kit["available"] != false || kit["state"] != string(officekit.StateMissing) {
		t.Fatalf("期望 available=false/state=missing，得到 %+v", kit)
	}
	if kit["reason"] == "" {
		t.Fatal("缺 reason：横幅/设置页要给人话原因")
	}
	plats, _ := kit["platforms"].([]any)
	if len(plats) != len(officekit.Platforms) {
		t.Fatalf("平台矩阵没带上：%d", len(plats))
	}
}

// kit 卸载（bin 被删）后状态必须**自己**失效（R08d 复评 P1）：转换报错，
// **并且** bridge 推一条 office_kit_status(state=missing) —— 前端横幅据此消失。
//
// 为什么这条必须有：Prober 的 Kit() 是进程级缓存，文件被删不会让它变 nil。修之前
// 这里只打一行 stderr，横幅会一直写着「可用」，直到用户自己去点「重新探测」。
func TestOfficeKitUninstallInvalidatesStatus(t *testing.T) {
	ws := t.TempDir()
	src := filepath.Join(ws, "gone.docx")
	if err := os.WriteFile(src, []byte("fake docx"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, buf := testManager(t)
	m.runtime(ws)
	opts := fakeOfficeKit(t, pdfScript)
	installOfficeState(m, opts, officekit.RenderImages)
	// 生产里 App 启动就会查一次状态（App.tsx 的 fetchOfficeKit）→ 缓存「可用」。
	if st := m.officeKitStatus(false); !st.Available {
		t.Fatalf("前置条件不成立：kit 应可用，得到 %+v", st)
	}

	// 卸载：kit 目录整块删掉（bin 跟着消失，KIT.json 也没了 → 重探结论是 missing 而不是 invalid）。
	if err := os.RemoveAll(opts.KitRoot); err != nil {
		t.Fatal(err)
	}

	// office_convert / office_render 共用的 PDF 转换：kit 没了必须报错，不再有近似 HTML 回落。
	if _, err := m.convertOfficePDF(context.Background(), src, "docx"); err == nil {
		t.Fatal("kit 已卸载，convertOfficePDF 应报错")
	}

	// 状态推送：事件本身，而不是「下次被问到时才重新算」。
	ev := waitEvent(t, buf, "office_kit_status", 5*time.Second)
	kit, _ := ev["data"].(map[string]any)["kit"].(map[string]any)
	if kit["available"] != false || kit["state"] != string(officekit.StateMissing) {
		t.Fatalf("推送的状态应是 missing/不可用，得到 %+v", kit)
	}
	// 缓存也真的作废了（事件之外，后续命令读到的必须是新结论）。
	if st := m.officeKitStatus(false); st.Available || st.State != officekit.StateMissing {
		t.Fatalf("探测缓存没失效：%+v", st)
	}
}

// 渲染缓存：第二次同一份 PDF/同参数必须命中（不再调 render），产物路径相同。
func TestOfficeRenderCacheHit(t *testing.T) {
	m, _ := testManager(t)
	var calls atomic.Int32
	render := func(_ context.Context, _ officekit.PythonRuntime, _, outDir string, opt officekit.RenderOptions) (officekit.RenderResult, error) {
		calls.Add(1)
		var pages []officekit.RenderedPage
		for _, n := range opt.Pages {
			p := filepath.Join(outDir, "page-000"+string(rune('0'+n))+".png")
			if err := os.WriteFile(p, []byte("PNG"+string(rune('0'+n))), 0o600); err != nil {
				return officekit.RenderResult{}, err
			}
			pages = append(pages, officekit.RenderedPage{Number: n, Path: p, Width: 400, Height: 200})
		}
		return officekit.RenderResult{Pages: pages, TotalPages: 2}, nil
	}
	installOfficeState(m, fakeOfficeKit(t, pdfScript), render)
	pdf := filepath.Join(t.TempDir(), "two.pdf")
	if err := os.WriteFile(pdf, []byte("%PDF-1.4 fake body"), 0o644); err != nil {
		t.Fatal(err)
	}

	first, err := m.renderOfficePages(context.Background(), pdf, []int{1, 2}, 0, 144)
	if err != nil {
		t.Fatalf("首次渲染: %v", err)
	}
	if first.Cached || len(first.Pages) != 2 || first.Total != 2 {
		t.Fatalf("首次结果异常: %+v", first)
	}
	for _, p := range first.Pages {
		if !strings.Contains(p.Path, string(os.PathSeparator)+"previews"+string(os.PathSeparator)) {
			t.Fatalf("产物不在预览缓存里: %s", p.Path)
		}
	}
	afterFirst := calls.Load()
	second, err := m.renderOfficePages(context.Background(), pdf, []int{1, 2}, 0, 144)
	if err != nil {
		t.Fatalf("二次渲染: %v", err)
	}
	if !second.Cached {
		t.Fatal("第二次没有命中缓存")
	}
	if calls.Load() != 1 {
		t.Fatalf("render 被调 %d 次，期望 1（第二次应命中缓存）", calls.Load())
	}
	if second.Pages[0].Path != first.Pages[0].Path {
		t.Fatalf("缓存路径漂移: %s vs %s", second.Pages[0].Path, first.Pages[0].Path)
	}
	t.Logf("首次 cached=%v（render 调用 %d 次）；二次 cached=%v（render 调用仍是 %d 次 = 没重跑）；产物 %s",
		first.Cached, afterFirst, second.Cached, calls.Load(), filepath.Base(first.Pages[0].Path))
	// 换 dpi = 换参数 = 另一个条目（缓存键必须带参数）。
	if _, err := m.renderOfficePages(context.Background(), pdf, []int{1, 2}, 0, 72); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("换 dpi 后应重新渲染，render 调用数 = %d", calls.Load())
	}
}

// 工具注册：kit 不可用不注册（不给模型一个必然失败的工具）；可用则两个都在。
func TestRegisterOfficeToolsOnlyWhenKitAvailable(t *testing.T) {
	m, _ := testManager(t)
	ws := t.TempDir()

	installOfficeState(m, noKitOptions(t), officekit.RenderImages)
	eng := tools.NewToolEngine()
	m.registerOfficeTools(eng, ws)
	if _, err := eng.GetTool(context.Background(), "office_convert"); err == nil {
		t.Fatal("kit 不可用时不该注册 office_convert")
	}

	installOfficeState(m, fakeOfficeKit(t, pdfScript), officekit.RenderImages)
	m.registerOfficeTools(eng, ws)
	for _, name := range []string{"office_convert", "office_render"} {
		if _, err := eng.GetTool(context.Background(), name); err != nil {
			t.Fatalf("kit 可用时应注册 %s: %v", name, err)
		}
	}
}

// CodeMode 契约（00-conventions §2）：输出 schema 非空、脚本路径写结构化结果、
// 失败必须 reject（Go error，不是 {"error":...}）。
func TestOfficeToolsCodeModeContract(t *testing.T) {
	host := &stubOfficeHost{pdf: "/cache/abc/preview.pdf", pages: []officekit.RenderedPage{{Number: 1, Path: "/cache/abc/page-0001.png", Width: 400, Height: 200}}, total: 2, dpi: 144}
	ws := t.TempDir()
	src := filepath.Join(ws, "deck.pptx")
	if err := os.WriteFile(src, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		tool  tools.Tool
		name  string
		args  string
		check func(t *testing.T, raw []byte)
	}{
		{
			tool: newOfficeConvertTool(host, ws), name: "office_convert",
			args: `{"path":"deck.pptx"}`,
			check: func(t *testing.T, raw []byte) {
				var out officeConvertOutput
				if err := json.Unmarshal(raw, &out); err != nil {
					t.Fatalf("结构化结果不是 JSON: %v", err)
				}
				if out.PDFPath != host.pdf || out.Kind != "pptx" {
					t.Fatalf("结构化字段不对: %+v", out)
				}
			},
		},
		{
			tool: newOfficeRenderTool(host, ws), name: "office_render",
			args: `{"path":"deck.pptx","pages":[1],"dpi":72}`,
			check: func(t *testing.T, raw []byte) {
				var out officeRenderToolOutput
				if err := json.Unmarshal(raw, &out); err != nil {
					t.Fatalf("结构化结果不是 JSON: %v", err)
				}
				if len(out.Pages) != 1 || out.DPI != 72 || out.Total != 2 {
					t.Fatalf("结构化字段不对: %+v", out)
				}
			},
		},
	} {
		schema, ok := tc.tool.(interface{ OutputSchema() any })
		if !ok || schema.OutputSchema() == nil {
			t.Fatalf("%s 没实现 OutputSchemaProvider（C1）", tc.name)
		}
		// 脚本路径：结构化结果必须写进 ctx 槽。
		sink := &tools.StructuredSink{}
		ctx := tools.WithStructuredSink(tools.WithScriptCall(context.Background()), sink)
		if _, err := tc.tool.Call(ctx, "", tc.args); err != nil {
			t.Fatalf("%s 正常路径失败: %v", tc.name, err)
		}
		if len(sink.Content()) == 0 {
			t.Fatalf("%s 在脚本路径没有写结构化结果（C2/C3）", tc.name)
		}
		tc.check(t, sink.Content())

		// 模型路径（非脚本调用）：不写结构化结果（避免同一份数据占两份 token）。
		sink2 := &tools.StructuredSink{}
		if _, err := tc.tool.Call(tools.WithStructuredSink(context.Background(), sink2), "", tc.args); err != nil {
			t.Fatal(err)
		}
		if len(sink2.Content()) != 0 {
			t.Fatalf("%s 在模型路径也写了结构化结果（C3）", tc.name)
		}

		// 默认页：不传 pages 时由**工具**给「前 3 页」的意图（Limit=3），而不是写死页号
		//（写死 [1,2,3] 会让 1 页的文档在 renderImages 里报越界）。
		if tc.name == "office_render" {
			host.gotPages, host.gotLimit = nil, -1
			if _, err := tc.tool.Call(context.Background(), "", `{"path":"deck.pptx"}`); err != nil {
				t.Fatal(err)
			}
			if host.gotLimit != 3 || len(host.gotPages) != 0 {
				t.Fatalf("默认页应是 Limit=3 + 空 Pages，得到 limit=%d pages=%v", host.gotLimit, host.gotPages)
			}
			host.gotPages, host.gotLimit = nil, -1
			if _, err := tc.tool.Call(context.Background(), "", `{"path":"deck.pptx","pages":[2]}`); err != nil {
				t.Fatal(err)
			}
			if host.gotLimit != 3 || len(host.gotPages) != 1 || host.gotPages[0] != 2 {
				t.Fatalf("显式页应透传，得到 limit=%d pages=%v", host.gotLimit, host.gotPages)
			}
		}

		// 失败必须 reject（C4）。
		if _, err := tc.tool.Call(context.Background(), "", `{"path":"missing.pptx"}`); err == nil {
			t.Fatalf("%s 对不存在的文件应返回 error", tc.name)
		}
	}
}

// stubOfficeHost 假宿主（工具契约测试用；不碰 kit/Python）。
type stubOfficeHost struct {
	pdf   string
	pages []officekit.RenderedPage
	total int
	dpi   int
	err   error
	// 最近一次 officeRender 的入参（验「默认前 3 页」与「显式页透传」）
	gotPages []int
	gotLimit int
}

func (h *stubOfficeHost) officeKitReady() bool { return true }

func (h *stubOfficeHost) officePDF(context.Context, string, string) (string, error) {
	if h.err != nil {
		return "", h.err
	}
	return h.pdf, nil
}

func (h *stubOfficeHost) officeRender(_ context.Context, _ string, pages []int, limit, dpi int) (officeRenderOutput, error) {
	if h.err != nil {
		return officeRenderOutput{}, h.err
	}
	h.gotPages, h.gotLimit = pages, limit
	return officeRenderOutput{Pages: h.pages, Total: h.total, DPI: dpi, PDF: h.pdf}, nil
}

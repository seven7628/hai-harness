# 办公预览 e2e 夹具

`sample.docx.fixture` / `sample.pptx.fixture` / `sample.xlsx.fixture` 是
`e2e/verify_office_renderers.mjs` 的真实输入（Word 标题 + 表格 + 分页；PPT 3 页含图表/表格；
Excel 2 个工作表含合并单元格/数字格式/日期）。

## 为什么后缀是 `.fixture` 而不是 `.docx`

仓库根 `.gitignore` 有一条产品口径：**办公文档是生成物，一律不入库**（`*.docx` / `*.pptx`）。
夹具是测试输入，不是产品产物，所以用 `.fixture` 后缀绕过那条规则；e2e 会把它们复制到临时
目录并改回真实扩展名再喂给渲染器。不要为了省这一步去 `git add -f` —— 那会把「生成物」
和「测试夹具」混在同一个 ignore 例外里，下一次清理生成物时很容易误删。

## 重新生成

依赖：`python-docx` / `python-pptx` / `openpyxl`。生成后用 `.fixture` 后缀覆盖本目录文件。

```python
import datetime, os
from docx import Document
from docx.shared import Pt, RGBColor
from pptx import Presentation
from pptx.util import Inches, Pt as PPt
from pptx.chart.data import CategoryChartData
from pptx.enum.chart import XL_CHART_TYPE
from openpyxl import Workbook
from openpyxl.styles import Font, PatternFill

out = "."
doc = Document()
doc.add_heading("HAI Office Preview · Word", level=0)
doc.add_paragraph("This document is rendered in the renderer process by docx-preview.")
p = doc.add_paragraph()
run = p.add_run("Bold / 斜体 / 中文排版")
run.bold = True; run.italic = True; run.font.size = Pt(14)
run.font.color.rgb = RGBColor(0xB2, 0x3A, 0x2C)
t = doc.add_table(rows=3, cols=3); t.style = "Table Grid"
for r in range(3):
    for c in range(3): t.cell(r, c).text = f"R{r+1}C{c+1}"
doc.add_page_break(); doc.add_heading("Page 2", level=1)
doc.add_paragraph("Page break, bullet list:")
for i in range(3): doc.add_paragraph(f"item {i+1}", style="List Bullet")
doc.save(os.path.join(out, "sample.docx"))

prs = Presentation()
prs.slide_width = Inches(13.333); prs.slide_height = Inches(7.5)
for i in range(3):
    slide = prs.slides.add_slide(prs.slide_layouts[5])
    slide.shapes.title.text = f"HAI Deck · Slide {i+1}"
    box = slide.shapes.add_textbox(Inches(0.8), Inches(1.6), Inches(6), Inches(1.2))
    tf = box.text_frame
    tf.text = "纯前端 pptxviewjs" if i == 0 else f"Body text for slide {i+1}"
    tf.paragraphs[0].font.size = PPt(24)
    if i == 1:
        cd = CategoryChartData(); cd.categories = ["A", "B", "C"]
        cd.add_series("Series 1", (3, 7, 5))
        slide.shapes.add_chart(XL_CHART_TYPE.COLUMN_CLUSTERED, Inches(7), Inches(1.6), Inches(5.5), Inches(4), cd)
    if i == 2:
        tbl = slide.shapes.add_table(3, 3, Inches(7), Inches(1.6), Inches(5.5), Inches(2.4)).table
        for r in range(3):
            for c in range(3): tbl.cell(r, c).text = f"{r+1}-{c+1}"
prs.save(os.path.join(out, "sample.pptx"))

wb = Workbook(); ws = wb.active; ws.title = "Summary"
ws["A1"] = "HAI Office Preview"; ws["A1"].font = Font(bold=True, size=16, color="B23A2C")
ws.merge_cells("A1:D1")
ws.append(["Quarter", "Revenue", "Growth", "Date"])
for c in range(1, 5):
    ws.cell(row=2, column=c).font = Font(bold=True)
    ws.cell(row=2, column=c).fill = PatternFill("solid", fgColor="F5F2F0")
for i, (q, rev, g, dt) in enumerate([("Q1", 120000, 0.12, datetime.date(2026,1,31)),
                                      ("Q2", 145000, 0.21, datetime.date(2026,4,30)),
                                      ("Q3", 138000, -0.05, datetime.date(2026,7,31))], start=3):
    ws.cell(row=i, column=1, value=q)
    ws.cell(row=i, column=2, value=rev).number_format = "#,##0"
    ws.cell(row=i, column=3, value=g).number_format = "0.0%"
    ws.cell(row=i, column=4, value=dt).number_format = "yyyy-mm-dd"
ws2 = wb.create_sheet("Notes"); ws2["A1"] = "Second sheet"
ws2["A2"] = "SheetJS keeps values and basic styles; charts/conditional formats are not reproduced."
ws2.merge_cells("A2:D2")
wb.save(os.path.join(out, "sample.xlsx"))
```

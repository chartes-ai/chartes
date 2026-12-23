package office

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
)

// Workbook represents a multi-sheet spreadsheet artifact.
// Cells starting with "=" are emitted as real Excel OOXML formulas (<f>...</f>).
type Workbook struct {
	Sheets []Sheet `json:"sheets"`
}

type Sheet struct {
	Name    string   `json:"name"`
	Columns []string `json:"columns,omitempty"`
	Rows    [][]any  `json:"rows"`
}

// ParseWorkbook parses either JSON Workbook/Sheet format or plain CSV text.
func ParseWorkbook(raw string) (Workbook, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return Workbook{Sheets: []Sheet{{Name: "Sheet1", Rows: [][]any{}}}}, nil
	}
	if strings.HasPrefix(trimmed, "{") {
		var wb Workbook
		if err := json.Unmarshal([]byte(trimmed), &wb); err == nil && len(wb.Sheets) > 0 {
			for i := range wb.Sheets {
				if strings.TrimSpace(wb.Sheets[i].Name) == "" {
					wb.Sheets[i].Name = fmt.Sprintf("Sheet%d", i+1)
				}
			}
			return wb, nil
		}
		var single Sheet
		if err := json.Unmarshal([]byte(trimmed), &single); err == nil && (len(single.Rows) > 0 || len(single.Columns) > 0) {
			if strings.TrimSpace(single.Name) == "" {
				single.Name = "Sheet1"
			}
			return Workbook{Sheets: []Sheet{single}}, nil
		}
	}
	// Fallback: CSV
	r := csv.NewReader(strings.NewReader(trimmed))
	r.FieldsPerRecord = -1
	recs, err := r.ReadAll()
	if err != nil {
		return Workbook{}, fmt.Errorf("parse csv workbook: %w", err)
	}
	rows := make([][]any, 0, len(recs))
	for _, rec := range recs {
		row := make([]any, len(rec))
		for j, cell := range rec {
			if !strings.HasPrefix(cell, "=") {
				if f, err := strconv.ParseFloat(strings.TrimSpace(cell), 64); err == nil && strings.TrimSpace(cell) != "" {
					row[j] = f
					continue
				}
			}
			row[j] = cell
		}
		rows = append(rows, row)
	}
	return Workbook{Sheets: []Sheet{{Name: "Sheet1", Rows: rows}}}, nil
}

func xmlEsc(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func colLetter(idx int) string {
	res := ""
	n := idx + 1
	for n > 0 {
		rem := (n - 1) % 26
		res = string(rune('A'+rem)) + res
		n = (n - 1) / 26
	}
	return res
}

func sanitizeSheetName(name string, fallbackIdx int) string {
	bad := []string{":", "\\", "/", "?", "*", "[", "]"}
	for _, ch := range bad {
		name = strings.ReplaceAll(name, ch, " ")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = fmt.Sprintf("Sheet%d", fallbackIdx)
	}
	if len(name) > 31 {
		name = name[:31]
	}
	return name
}

func writeZipFile(zw *zip.Writer, name, content string) error {
	w, err := zw.Create(name)
	if err != nil {
		return err
	}
	_, err = w.Write([]byte(content))
	return err
}

// BrandTheme carries company brand colors, fonts, and footer into exported .xlsx, .docx, and .pptx files.
type BrandTheme struct {
	CompanyName string
	Primary     string // 6-char hex without '#', e.g. "1E6F5C"
	Secondary   string // 6-char hex without '#', e.g. "132A24"
	Accent      string // 6-char hex without '#', e.g. "34B395"
	HeadingFont string
	BodyFont    string
	Footer      string
}

func cleanHex6(v, fallback string) string {
	v = strings.ToUpper(strings.TrimPrefix(strings.TrimSpace(v), "#"))
	if len(v) != 6 {
		return fallback
	}
	for _, r := range v {
		if !((r >= '0' && r <= '9') || (r >= 'A' && r <= 'F')) {
			return fallback
		}
	}
	return v
}

// BuildXLSX compiles a Workbook JSON or CSV string into a native OOXML .xlsx file
// with bold shaded headers, real Excel <f> formula nodes, and clean column widths.
func BuildXLSX(raw string) ([]byte, error) {
	return BuildXLSXWithBrand(raw, BrandTheme{})
}

// BuildXLSXWithBrand compiles a Workbook JSON or CSV string into a native OOXML .xlsx file
// styled with the company BrandTheme header color and font.
func BuildXLSXWithBrand(raw string, brand BrandTheme) ([]byte, error) {
	hdrFill := cleanHex6(brand.Primary, "18181B")
	fontName := strings.TrimSpace(brand.BodyFont)
	if fontName == "" {
		fontName = "Calibri"
	}
	wb, err := ParseWorkbook(raw)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	var ctOverrides strings.Builder
	var wbSheets strings.Builder
	var wbRels strings.Builder

	for i, sh := range wb.Sheets {
		idx := i + 1
		name := sanitizeSheetName(sh.Name, idx)
		fmt.Fprintf(&ctOverrides, `<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, idx)
		fmt.Fprintf(&wbSheets, `<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, xmlEsc(name), idx, idx)
		fmt.Fprintf(&wbRels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, idx, idx)

		// Combine optional Columns header + Rows
		allRows := make([][]any, 0, len(sh.Rows)+1)
		if len(sh.Columns) > 0 {
			hdr := make([]any, len(sh.Columns))
			for j, c := range sh.Columns {
				hdr[j] = c
			}
			allRows = append(allRows, hdr)
		}
		allRows = append(allRows, sh.Rows...)

		// Estimate column widths
		maxCol := 0
		colWidths := map[int]int{}
		for _, r := range allRows {
			if len(r) > maxCol {
				maxCol = len(r)
			}
			for j, v := range r {
				l := len(fmt.Sprint(v))
				if l > colWidths[j] {
					colWidths[j] = l
				}
			}
		}

		// Detect column number format hints from header names (currency / percent / integer / year)
		colKind := make([]string, maxCol)
		if len(allRows) > 0 {
			for j, h := range allRows[0] {
				hl := strings.ToLower(fmt.Sprint(h))
				switch {
				case strings.Contains(hl, "%") || strings.Contains(hl, "pct") || strings.Contains(hl, "rate") || strings.Contains(hl, "margin") || strings.Contains(hl, "share") || strings.Contains(hl, "growth"):
					colKind[j] = "pct"
				case strings.Contains(hl, "$") || strings.Contains(hl, "cost") || strings.Contains(hl, "price") || strings.Contains(hl, "budget") || strings.Contains(hl, "spend") || strings.Contains(hl, "rev") || strings.Contains(hl, "savings") || strings.Contains(hl, "salary") || strings.Contains(hl, "total") || strings.Contains(hl, "impact") || strings.Contains(hl, "net") || strings.Contains(hl, "arr") || strings.Contains(hl, "mrr"):
					colKind[j] = "cur"
				case strings.Contains(hl, "year") || strings.Contains(hl, "fy"):
					colKind[j] = "year"
				default:
					colKind[j] = "num"
				}
			}
		}

		var sheetXML strings.Builder
		sheetXML.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
		sheetXML.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
		if len(allRows) > 1 {
			sheetXML.WriteString(`<sheetViews><sheetView tabSelected="1" workbookViewId="0"><pane ySplit="1" topLeftCell="A2" activePane="bottomLeft" state="frozen"/></sheetView></sheetViews>`)
		}
		if maxCol > 0 {
			sheetXML.WriteString(`<cols>`)
			for j := 0; j < maxCol; j++ {
				w := colWidths[j] + 5
				if w < 13 {
					w = 13
				}
				if w > 48 {
					w = 48
				}
				fmt.Fprintf(&sheetXML, `<col min="%d" max="%d" width="%d" customWidth="1"/>`, j+1, j+1, w)
			}
			sheetXML.WriteString(`</cols>`)
		}
		sheetXML.WriteString(`<sheetData>`)
		for rIdx, row := range allRows {
			rNum := rIdx + 1
			isHeader := rIdx == 0 && (len(sh.Columns) > 0 || len(allRows) > 1)
			isTotal := false
			if !isHeader && len(row) > 0 {
				first := strings.ToLower(strings.TrimSpace(fmt.Sprint(row[0])))
				isTotal = strings.HasPrefix(first, "total") || strings.HasPrefix(first, "subtotal") || strings.HasPrefix(first, "grand total") || strings.HasPrefix(first, "net ")
			}
			if isHeader {
				fmt.Fprintf(&sheetXML, `<row r="%d" ht="24" customHeight="1">`, rNum)
			} else if isTotal {
				fmt.Fprintf(&sheetXML, `<row r="%d" ht="22" customHeight="1">`, rNum)
			} else {
				fmt.Fprintf(&sheetXML, `<row r="%d" ht="20" customHeight="1">`, rNum)
			}
			for cIdx, val := range row {
				ref := fmt.Sprintf("%s%d", colLetter(cIdx), rNum)
				kind := "num"
				if cIdx < len(colKind) {
					kind = colKind[cIdx]
				}
				pickStyle := func(isFormula, isCrossSheet, isNumeric bool) int {
					if isHeader {
						return 1
					}
					if isTotal {
						if !isNumeric && !isFormula {
							return 9
						}
						if kind == "cur" {
							return 10
						}
						if kind == "pct" {
							return 11
						}
						return 12
					}
					if isFormula {
						if isCrossSheet {
							return 8
						}
						if kind == "cur" {
							return 6
						}
						if kind == "pct" {
							return 7
						}
						return 5
					}
					if isNumeric {
						if kind == "year" {
							return 0
						}
						if kind == "cur" {
							return 3
						}
						if kind == "pct" {
							return 4
						}
						return 2
					}
					return 0
				}
				switch x := val.(type) {
				case nil:
					continue
				case float64:
					fmt.Fprintf(&sheetXML, `<c r="%s" s="%d"><v>%s</v></c>`, ref, pickStyle(false, false, true), strconv.FormatFloat(x, 'f', -1, 64))
				case int:
					fmt.Fprintf(&sheetXML, `<c r="%s" s="%d"><v>%d</v></c>`, ref, pickStyle(false, false, true), x)
				case bool:
					bv := "0"
					if x {
						bv = "1"
					}
					fmt.Fprintf(&sheetXML, `<c r="%s" t="b" s="%d"><v>%s</v></c>`, ref, pickStyle(false, false, false), bv)
				default:
					s := fmt.Sprint(x)
					if strings.HasPrefix(s, "=") && len(s) > 1 {
						formula := strings.TrimPrefix(s, "=")
						fmt.Fprintf(&sheetXML, `<c r="%s" s="%d"><f>%s</f></c>`, ref, pickStyle(true, strings.Contains(formula, "!"), true), xmlEsc(formula))
					} else {
						fmt.Fprintf(&sheetXML, `<c r="%s" t="inlineStr" s="%d"><is><t>%s</t></is></c>`, ref, pickStyle(false, false, false), xmlEsc(s))
					}
				}
			}
			sheetXML.WriteString(`</row>`)
		}
		sheetXML.WriteString(`</sheetData></worksheet>`)
		if err := writeZipFile(zw, fmt.Sprintf("xl/worksheets/sheet%d.xml", idx), sheetXML.String()); err != nil {
			return nil, err
		}
	}

	styleRelID := len(wb.Sheets) + 1
	fmt.Fprintf(&wbRels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>`, styleRelID)

	files := map[string]string{
		"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
			`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
			`<Default Extension="xml" ContentType="application/xml"/>` +
			`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>` +
			`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>` +
			ctOverrides.String() + `</Types>`,
		"_rels/.rels": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>` +
			`</Relationships>`,
		"xl/workbook.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
			`<sheets>` + wbSheets.String() + `</sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			wbRels.String() + `</Relationships>`,
		"xl/styles.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">` +
			`<numFmts count="3">` +
			`<numFmt numFmtId="164" formatCode="$#,##0;($#,##0);&quot;-&quot;"/>` +
			`<numFmt numFmtId="165" formatCode="0.0%"/>` +
			`<numFmt numFmtId="166" formatCode="#,##0;(#,##0);&quot;-&quot;"/>` +
			`</numFmts>` +
			`<fonts count="5">` +
			`<font><sz val="11"/><color rgb="FF18181B"/><name val="` + xmlEsc(fontName) + `"/></font>` +
			`<font><b/><sz val="11"/><color rgb="FFFFFFFF"/><name val="` + xmlEsc(fontName) + `"/></font>` +
			`<font><sz val="11"/><color rgb="FF0000FF"/><name val="` + xmlEsc(fontName) + `"/></font>` +
			`<font><sz val="11"/><color rgb="FF008000"/><name val="` + xmlEsc(fontName) + `"/></font>` +
			`<font><b/><sz val="11"/><color rgb="FF18181B"/><name val="` + xmlEsc(fontName) + `"/></font>` +
			`</fonts>` +
			`<fills count="4">` +
			`<fill><patternFill patternType="none"/></fill>` +
			`<fill><patternFill patternType="gray125"/></fill>` +
			`<fill><patternFill patternType="solid"><fgColor rgb="FF` + hdrFill + `"/></patternFill></fill>` +
			`<fill><patternFill patternType="solid"><fgColor rgb="FFF1F5F9"/></patternFill></fill>` +
			`</fills>` +
			`<borders count="3">` +
			`<border><left/><right/><top/><bottom/><diagonal/></border>` +
			`<border><left style="thin"><color rgb="FFE2E8F0"/></left><right style="thin"><color rgb="FFE2E8F0"/></right><top style="thin"><color rgb="FFE2E8F0"/></top><bottom style="thin"><color rgb="FFE2E8F0"/></bottom><diagonal/></border>` +
			`<border><left/><right/><top style="thin"><color rgb="FF18181B"/></top><bottom style="double"><color rgb="FF18181B"/></bottom><diagonal/></border>` +
			`</borders>` +
			`<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>` +
			`<cellXfs count="13">` +
			`<xf numFmtId="0" fontId="0" fillId="0" borderId="1" xfId="0" applyFont="1" applyBorder="1"/>` +
			`<xf numFmtId="0" fontId="1" fillId="2" borderId="0" xfId="0" applyFont="1" applyFill="1"/>` +
			`<xf numFmtId="166" fontId="2" fillId="0" borderId="1" xfId="0" applyNumberFormat="1" applyFont="1" applyBorder="1"/>` +
			`<xf numFmtId="164" fontId="2" fillId="0" borderId="1" xfId="0" applyNumberFormat="1" applyFont="1" applyBorder="1"/>` +
			`<xf numFmtId="165" fontId="2" fillId="0" borderId="1" xfId="0" applyNumberFormat="1" applyFont="1" applyBorder="1"/>` +
			`<xf numFmtId="166" fontId="0" fillId="0" borderId="1" xfId="0" applyNumberFormat="1" applyFont="1" applyBorder="1"/>` +
			`<xf numFmtId="164" fontId="0" fillId="0" borderId="1" xfId="0" applyNumberFormat="1" applyFont="1" applyBorder="1"/>` +
			`<xf numFmtId="165" fontId="0" fillId="0" borderId="1" xfId="0" applyNumberFormat="1" applyFont="1" applyBorder="1"/>` +
			`<xf numFmtId="164" fontId="3" fillId="0" borderId="1" xfId="0" applyNumberFormat="1" applyFont="1" applyBorder="1"/>` +
			`<xf numFmtId="0" fontId="4" fillId="3" borderId="2" xfId="0" applyFont="1" applyFill="1" applyBorder="1"/>` +
			`<xf numFmtId="164" fontId="4" fillId="3" borderId="2" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyBorder="1"/>` +
			`<xf numFmtId="165" fontId="4" fillId="3" borderId="2" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyBorder="1"/>` +
			`<xf numFmtId="166" fontId="4" fillId="3" borderId="2" xfId="0" applyNumberFormat="1" applyFont="1" applyFill="1" applyBorder="1"/>` +
			`</cellXfs>` +
			`</styleSheet>`,
	}
	for name, body := range files {
		if err := writeZipFile(zw, name, body); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// BuildDOCX compiles Markdown text into a valid OOXML .docx Word document
// supporting headings (H1-H3), bullet lists, code blocks, and paragraphs.
func BuildDOCX(title, markdown string) ([]byte, error) {
	return BuildDOCXWithBrand(title, markdown, BrandTheme{})
}

// BuildDOCXWithBrand compiles Markdown text into a company-branded OOXML .docx Word document.
func BuildDOCXWithBrand(title, markdown string, brand BrandTheme) ([]byte, error) {
	primaryHex := cleanHex6(brand.Primary, "1F4E79")
	accentHex := cleanHex6(brand.Accent, "2F5496")
	bodyFont := strings.TrimSpace(brand.BodyFont)
	if bodyFont == "" {
		bodyFont = "Calibri"
	}
	var body strings.Builder
	lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")

	addPara := func(text string, sizeHalfPt int, bold bool, color string, bullet bool, mono bool) {
		body.WriteString(`<w:p>`)
		if bullet {
			body.WriteString(`<w:pPr><w:ind w:left="360"/></w:pPr>`)
			text = "•  " + text
		}
		body.WriteString(`<w:r><w:rPr>`)
		if bold {
			body.WriteString(`<w:b/>`)
		}
		if sizeHalfPt > 0 {
			fmt.Fprintf(&body, `<w:sz w:val="%d"/><w:szCs w:val="%d"/>`, sizeHalfPt, sizeHalfPt)
		}
		if color != "" {
			fmt.Fprintf(&body, `<w:color w:val="%s"/>`, color)
		}
		if mono {
			body.WriteString(`<w:rFonts w:ascii="Consolas" w:hAnsi="Consolas"/>`)
		} else {
			fmt.Fprintf(&body, `<w:rFonts w:ascii="%s" w:hAnsi="%s"/>`, xmlEsc(bodyFont), xmlEsc(bodyFont))
		}
		body.WriteString(`</w:rPr><w:t xml:space="preserve">`)
		body.WriteString(xmlEsc(text))
		body.WriteString(`</w:t></w:r></w:p>`)
	}

	if brand.CompanyName != "" && brand.CompanyName != "Workspace" {
		addPara(strings.ToUpper(brand.CompanyName), 18, true, accentHex, false, false)
	}
	inCode := false
	hasH1 := false
	for _, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "# ") {
			hasH1 = true
			break
		}
	}
	if !hasH1 && strings.TrimSpace(title) != "" {
		addPara(title, 36, true, primaryHex, false, false)
	}

	for _, rawLine := range lines {
		trim := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trim, "```") {
			inCode = !inCode
			continue
		}
		if inCode {
			addPara(rawLine, 19, false, "333333", false, true)
			continue
		}
		if trim == "" {
			body.WriteString(`<w:p/>`)
			continue
		}
		switch {
		case strings.HasPrefix(trim, "### "):
			addPara(strings.TrimPrefix(trim, "### "), 26, true, accentHex, false, false)
		case strings.HasPrefix(trim, "## "):
			addPara(strings.TrimPrefix(trim, "## "), 30, true, primaryHex, false, false)
		case strings.HasPrefix(trim, "# "):
			addPara(strings.TrimPrefix(trim, "# "), 36, true, primaryHex, false, false)
		case strings.HasPrefix(trim, "- ") || strings.HasPrefix(trim, "* "):
			addPara(stripInlineMD(trim[2:]), 22, false, "222222", true, false)
		default:
			addPara(stripInlineMD(trim), 22, false, "222222", false, false)
		}
	}
	if strings.TrimSpace(brand.Footer) != "" {
		body.WriteString(`<w:p/>`)
		addPara(brand.Footer, 16, false, "71717A", false, false)
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	files := map[string]string{
		"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
			`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
			`<Default Extension="xml" ContentType="application/xml"/>` +
			`<Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/>` +
			`</Types>`,
		"_rels/.rels": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>` +
			`</Relationships>`,
		"word/document.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>` +
			body.String() +
			`<w:sectPr><w:pgSz w:w="12240" w:h="15840"/><w:pgMar w:top="1440" w:right="1440" w:bottom="1440" w:left="1440"/></w:sectPr>` +
			`</w:body></w:document>`,
	}
	for name, content := range files {
		if err := writeZipFile(zw, name, content); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func stripInlineMD(s string) string {
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	s = strings.ReplaceAll(s, "`", "")
	return s
}

type SlideDeck struct {
	Slides []Slide `json:"slides"`
}

type Slide struct {
	Title   string   `json:"title"`
	Bullets []string `json:"bullets,omitempty"`
	Body    string   `json:"body,omitempty"`
	Notes   string   `json:"notes,omitempty"`
}

// ParseSlides parses either a JSON SlideDeck or Markdown separated by "---".
func ParseSlides(raw string) SlideDeck {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "{") {
		var deck SlideDeck
		if json.Unmarshal([]byte(trimmed), &deck) == nil && len(deck.Slides) > 0 {
			return deck
		}
	}
	parts := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n---\n")
	deck := SlideDeck{}
	for _, p := range parts {
		sl := Slide{}
		var bodyLines []string
		for _, ln := range strings.Split(strings.TrimSpace(p), "\n") {
			t := strings.TrimSpace(ln)
			if t == "" {
				continue
			}
			if sl.Title == "" && (strings.HasPrefix(t, "# ") || strings.HasPrefix(t, "## ")) {
				sl.Title = strings.TrimLeft(t, "# ")
			} else if strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") {
				sl.Bullets = append(sl.Bullets, stripInlineMD(t[2:]))
			} else {
				bodyLines = append(bodyLines, stripInlineMD(t))
			}
		}
		if sl.Title == "" && len(bodyLines) > 0 {
			sl.Title = bodyLines[0]
			bodyLines = bodyLines[1:]
		}
		sl.Body = strings.Join(bodyLines, "\n")
		if sl.Title != "" || len(sl.Bullets) > 0 || sl.Body != "" {
			deck.Slides = append(deck.Slides, sl)
		}
	}
	if len(deck.Slides) == 0 {
		deck.Slides = append(deck.Slides, Slide{Title: "Untitled Deck"})
	}
	return deck
}

// BuildPPTX compiles a SlideDeck JSON or Markdown slide deck into a valid 16:9 OOXML .pptx file.
func BuildPPTX(raw string) ([]byte, error) {
	return BuildPPTXWithBrand(raw, BrandTheme{})
}

// BuildPPTXWithBrand compiles a SlideDeck into a company-branded 16:9 OOXML .pptx file.
func BuildPPTXWithBrand(raw string, brand BrandTheme) ([]byte, error) {
	bgHex := cleanHex6(brand.Secondary, "111318")
	accentHex := cleanHex6(brand.Accent, "34B395")
	footerText := strings.TrimSpace(brand.Footer)
	if footerText == "" && brand.CompanyName != "" && brand.CompanyName != "Workspace" {
		footerText = brand.CompanyName
	}
	deck := ParseSlides(raw)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	var ctOverrides strings.Builder
	var sldIDList strings.Builder
	var presRels strings.Builder

	for i, sl := range deck.Slides {
		idx := i + 1
		rID := idx + 1 // rId1 reserved for slideMaster
		fmt.Fprintf(&ctOverrides, `<Override PartName="/ppt/slides/slide%d.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/>`, idx)
		fmt.Fprintf(&sldIDList, `<p:sldId id="%d" r:id="rId%d"/>`, 255+idx, rID)
		fmt.Fprintf(&presRels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide%d.xml"/>`, rID, idx)

		var bodyParas strings.Builder
		if sl.Body != "" {
			for _, ln := range strings.Split(sl.Body, "\n") {
				fmt.Fprintf(&bodyParas, `<a:p><a:r><a:rPr lang="en-US" sz="2000"><a:solidFill><a:srgbClr val="D4D4D8"/></a:solidFill></a:rPr><a:t>%s</a:t></a:r></a:p>`, xmlEsc(ln))
			}
		}
		for _, b := range sl.Bullets {
			fmt.Fprintf(&bodyParas, `<a:p><a:r><a:rPr lang="en-US" sz="2200"><a:solidFill><a:srgbClr val="E4E4E7"/></a:solidFill></a:rPr><a:t>•  %s</a:t></a:r></a:p>`, xmlEsc(b))
		}
		if bodyParas.Len() == 0 {
			bodyParas.WriteString(`<a:p/>`)
		}

		footerShape := ""
		if footerText != "" {
			footerShape = `<p:sp><p:nvSpPr><p:cNvPr id="4" name="Footer"/><p:cNvSpPr/><p:nvPr/></p:nvSpPr>` +
				`<p:spPr><a:xfrm><a:off x="685800" y="6380000"/><a:ext cx="10820400" cy="320000"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr>` +
				`<p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:r><a:rPr lang="en-US" sz="1100"><a:solidFill><a:srgbClr val="94A3B8"/></a:solidFill></a:rPr><a:t>` + xmlEsc(footerText) + `</a:t></a:r></a:p></p:txBody></p:sp>`
		}
		slideXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main">` +
			`<p:cSld><p:bg><p:bgPr><a:solidFill><a:srgbClr val="` + bgHex + `"/></a:solidFill><a:effectLst/></p:bgPr></p:bg>` +
			`<p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/>` +
			`<p:sp><p:nvSpPr><p:cNvPr id="5" name="AccentBar"/><p:cNvSpPr/><p:nvPr/></p:nvSpPr>` +
			`<p:spPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="140000" cy="6858000"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom><a:solidFill><a:srgbClr val="` + accentHex + `"/></a:solidFill></p:spPr></p:sp>` +
			`<p:sp><p:nvSpPr><p:cNvPr id="2" name="Title"/><p:cNvSpPr/><p:nvPr/></p:nvSpPr>` +
			`<p:spPr><a:xfrm><a:off x="685800" y="548640"/><a:ext cx="10820400" cy="1097280"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr>` +
			`<p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:r><a:rPr lang="en-US" sz="3600" b="1"><a:solidFill><a:srgbClr val="FFFFFF"/></a:solidFill></a:rPr><a:t>` + xmlEsc(sl.Title) + `</a:t></a:r></a:p></p:txBody></p:sp>` +
			`<p:sp><p:nvSpPr><p:cNvPr id="3" name="Body"/><p:cNvSpPr/><p:nvPr/></p:nvSpPr>` +
			`<p:spPr><a:xfrm><a:off x="685800" y="1828800"/><a:ext cx="10820400" cy="4420000"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr>` +
			`<p:txBody><a:bodyPr wrap="square"/><a:lstStyle/>` + bodyParas.String() + `</p:txBody></p:sp>` +
			footerShape +
			`</p:spTree></p:cSld></p:sld>`

		if err := writeZipFile(zw, fmt.Sprintf("ppt/slides/slide%d.xml", idx), slideXML); err != nil {
			return nil, err
		}
		slideRel := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout1.xml"/>` +
			`</Relationships>`
		if err := writeZipFile(zw, fmt.Sprintf("ppt/slides/_rels/slide%d.xml.rels", idx), slideRel); err != nil {
			return nil, err
		}
	}

	files := map[string]string{
		"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
			`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
			`<Default Extension="xml" ContentType="application/xml"/>` +
			`<Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/>` +
			`<Override PartName="/ppt/slideMasters/slideMaster1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideMaster+xml"/>` +
			`<Override PartName="/ppt/slideLayouts/slideLayout1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideLayout+xml"/>` +
			ctOverrides.String() + `</Types>`,
		"_rels/.rels": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="ppt/presentation.xml"/>` +
			`</Relationships>`,
		"ppt/presentation.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<p:presentation xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main">` +
			`<p:sldMasterIdLst><p:sldMasterId id="2147483648" r:id="rId1"/></p:sldMasterIdLst>` +
			`<p:sldIdLst>` + sldIDList.String() + `</p:sldIdLst>` +
			`<p:sldSz cx="12192000" cy="6858000"/><p:notesSz cx="6858000" cy="9144000"/></p:presentation>`,
		"ppt/_rels/presentation.xml.rels": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideMaster" Target="slideMasters/slideMaster1.xml"/>` +
			presRels.String() + `</Relationships>`,
		"ppt/slideMasters/slideMaster1.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<p:sldMaster xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main">` +
			`<p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/></p:spTree></p:cSld>` +
			`<p:sldLayoutIdLst><p:sldLayoutId id="2147483649" r:id="rId1"/></p:sldLayoutIdLst></p:sldMaster>`,
		"ppt/slideMasters/_rels/slideMaster1.xml.rels": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
			`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout1.xml"/>` +
			`</Relationships>`,
		"ppt/slideLayouts/slideLayout1.xml": `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
			`<p:sldLayout xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" type="blank">` +
			`<p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/></p:spTree></p:cSld></p:sldLayout>`,
	}
	for name, content := range files {
		if err := writeZipFile(zw, name, content); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

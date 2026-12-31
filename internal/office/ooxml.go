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
						formula := excelFormula(strings.TrimPrefix(s, "="))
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

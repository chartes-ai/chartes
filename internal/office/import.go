package office

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
)

// ParseXLSX reads an Excel .xlsx workbook (values + live formulas) into our
// native Workbook JSON string so users can drop any .xlsx straight into the canvas.
func ParseXLSX(data []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("not a valid xlsx archive: %w", err)
	}
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[strings.TrimPrefix(f.Name, "/")] = f
	}
	readEntry := func(name string) ([]byte, error) {
		f, ok := files[name]
		if !ok {
			return nil, fmt.Errorf("missing %s", name)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		return io.ReadAll(io.LimitReader(rc, 32<<20))
	}

	// Optional sharedStrings.xml
	var sharedStrings []string
	if b, err := readEntry("xl/sharedStrings.xml"); err == nil {
		var sst struct {
			Items []struct {
				T string `xml:"t"`
				R []struct {
					T string `xml:"t"`
				} `xml:"r"`
			} `xml:"si"`
		}
		if xml.Unmarshal(b, &sst) == nil {
			for _, si := range sst.Items {
				if si.T != "" {
					sharedStrings = append(sharedStrings, si.T)
				} else {
					var sb strings.Builder
					for _, r := range si.R {
						sb.WriteString(r.T)
					}
					sharedStrings = append(sharedStrings, sb.String())
				}
			}
		}
	}

	// Map sheet names + targets from workbook.xml & rels
	type sheetMeta struct {
		Name   string
		Target string
	}
	var metas []sheetMeta
	rels := map[string]string{}
	if b, err := readEntry("xl/_rels/workbook.xml.rels"); err == nil {
		var rl struct {
			Rel []struct {
				ID     string `xml:"Id,attr"`
				Target string `xml:"Target,attr"`
			} `xml:"Relationship"`
		}
		if xml.Unmarshal(b, &rl) == nil {
			for _, r := range rl.Rel {
				t := strings.TrimPrefix(r.Target, "/")
				if !strings.HasPrefix(t, "xl/") {
					t = filepath.ToSlash(filepath.Join("xl", t))
				}
				rels[r.ID] = t
			}
		}
	}
	if b, err := readEntry("xl/workbook.xml"); err == nil {
		var wb struct {
			Sheets []struct {
				Name string `xml:"name,attr"`
				RID  string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
				RID2 string `xml:"id,attr"`
			} `xml:"sheets>sheet"`
		}
		if xml.Unmarshal(b, &wb) == nil {
			for i, s := range wb.Sheets {
				rid := s.RID
				if rid == "" {
					rid = s.RID2
				}
				tgt := rels[rid]
				if tgt == "" {
					tgt = fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1)
				}
				metas = append(metas, sheetMeta{Name: s.Name, Target: tgt})
			}
		}
	}
	if len(metas) == 0 {
		for name := range files {
			if strings.HasPrefix(name, "xl/worksheets/sheet") && strings.HasSuffix(name, ".xml") {
				metas = append(metas, sheetMeta{Name: strings.TrimSuffix(filepath.Base(name), ".xml"), Target: name})
			}
		}
	}
	if len(metas) == 0 {
		return "", fmt.Errorf("no worksheets found in xlsx")
	}

	var outWB Workbook
	for _, sm := range metas {
		b, err := readEntry(sm.Target)
		if err != nil {
			continue
		}
		var ws struct {
			Rows []struct {
				R     int `xml:"r,attr"`
				Cells []struct {
					Ref string `xml:"r,attr"`
					T   string `xml:"t,attr"`
					F   string `xml:"f"`
					V   string `xml:"v"`
					IS  struct {
						T string `xml:"t"`
					} `xml:"is"`
				} `xml:"c"`
			} `xml:"sheetData>row"`
		}
		if err := xml.Unmarshal(b, &ws); err != nil {
			continue
		}
		maxR, maxC := 0, 0
		gridMap := map[[2]int]any{}
		for ri, row := range ws.Rows {
			rIdx := row.R - 1
			if rIdx < 0 {
				rIdx = ri
			}
			for ci, c := range row.Cells {
				rr, cc := parseCellRef(c.Ref, rIdx, ci)
				if rr > maxR {
					maxR = rr
				}
				if cc > maxC {
					maxC = cc
				}
				if strings.TrimSpace(c.F) != "" {
					f := typedFormula(strings.TrimSpace(c.F))
					if !strings.HasPrefix(f, "=") {
						f = "=" + f
					}
					gridMap[[2]int{rr, cc}] = f
					continue
				}
				switch c.T {
				case "s":
					if idx, err := strconv.Atoi(strings.TrimSpace(c.V)); err == nil && idx >= 0 && idx < len(sharedStrings) {
						gridMap[[2]int{rr, cc}] = sharedStrings[idx]
					}
				case "inlineStr":
					gridMap[[2]int{rr, cc}] = c.IS.T
				case "str":
					gridMap[[2]int{rr, cc}] = c.V
				case "b":
					gridMap[[2]int{rr, cc}] = c.V == "1"
				default:
					v := strings.TrimSpace(c.V)
					if v == "" {
						continue
					}
					if num, err := strconv.ParseFloat(v, 64); err == nil {
						gridMap[[2]int{rr, cc}] = num
					} else {
						gridMap[[2]int{rr, cc}] = v
					}
				}
			}
		}
		if len(gridMap) == 0 {
			continue
		}
		rows := make([][]any, maxR+1)
		for r := 0; r <= maxR; r++ {
			rows[r] = make([]any, maxC+1)
			for c := 0; c <= maxC; c++ {
				if val, ok := gridMap[[2]int{r, c}]; ok {
					rows[r][c] = val
				} else {
					rows[r][c] = ""
				}
			}
		}
		sh := Sheet{Name: sm.Name}
		if len(rows) > 0 {
			cols := make([]string, len(rows[0]))
			for i, v := range rows[0] {
				cols[i] = fmt.Sprint(v)
			}
			sh.Columns = cols
			if len(rows) > 1 {
				sh.Rows = rows[1:]
			}
		}
		outWB.Sheets = append(outWB.Sheets, sh)
	}
	if len(outWB.Sheets) == 0 {
		return "", fmt.Errorf("workbook contained no readable cells")
	}
	enc, err := json.MarshalIndent(outWB, "", "  ")
	if err != nil {
		return "", err
	}
	return string(enc), nil
}

// ParseCSV converts CSV text into our native Workbook JSON string.
func ParseCSV(name, text string) (string, error) {
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord = -1
	recs, err := r.ReadAll()
	if err != nil {
		return "", err
	}
	if len(recs) == 0 {
		return "", fmt.Errorf("empty csv")
	}
	if strings.TrimSpace(name) == "" {
		name = "Sheet1"
	}
	sh := Sheet{Name: name, Columns: recs[0]}
	for _, rec := range recs[1:] {
		row := make([]any, len(rec))
		for i, cell := range rec {
			s := strings.TrimSpace(cell)
			if s != "" && !strings.HasPrefix(s, "=") {
				if n, err := strconv.ParseFloat(s, 64); err == nil {
					row[i] = n
					continue
				}
			}
			row[i] = s
		}
		sh.Rows = append(sh.Rows, row)
	}
	enc, err := json.MarshalIndent(Workbook{Sheets: []Sheet{sh}}, "", "  ")
	if err != nil {
		return "", err
	}
	return string(enc), nil
}

func parseCellRef(ref string, fallbackR, fallbackC int) (int, int) {
	ref = strings.ToUpper(strings.TrimSpace(ref))
	if ref == "" {
		return fallbackR, fallbackC
	}
	i := 0
	col := 0
	for i < len(ref) && ref[i] >= 'A' && ref[i] <= 'Z' {
		col = col*26 + int(ref[i]-'A'+1)
		i++
	}
	row, err := strconv.Atoi(ref[i:])
	if err != nil || col <= 0 || row <= 0 {
		return fallbackR, fallbackC
	}
	return row - 1, col - 1
}

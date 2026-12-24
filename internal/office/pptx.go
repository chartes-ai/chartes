package office

import (
	"archive/zip"
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Static presentation parts (theme, master, layout, notes master, view and
// table-style properties). The theme carries {{placeholders}} for the palette.
//
//go:embed tpl/*.xml
var tplFS embed.FS

func tplText(name string) string {
	b, err := tplFS.ReadFile("tpl/" + name)
	if err != nil {
		return ""
	}
	return string(b)
}

// ---------------------------------------------------------------------------
// Lenient JSON access. Deck JSON is written by language models, so a value
// that should be a string may arrive as a number, and a list of strings may
// arrive as a list of objects.
// ---------------------------------------------------------------------------

type jmap = map[string]any

func jStr(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		if t {
			return "true"
		}
		return "false"
	case json.Number:
		return t.String()
	case map[string]any:
		for _, k := range []string{"text", "title", "label", "value", "name"} {
			if s := jStr(t[k]); s != "" {
				return s
			}
		}
		return ""
	default:
		return fmt.Sprint(t)
	}
}

func jList(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}
	return nil
}

func jMap(v any) jmap {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func jNum(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case string:
		s := strings.TrimSpace(strings.NewReplacer(",", "", "$", "", "%", "").Replace(t))
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0
		}
		return f
	case bool:
		if t {
			return 1
		}
	}
	return 0
}

func jBool(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(t, "true") || t == "1"
	case float64:
		return t != 0
	}
	return false
}

func jStrList(v any) []string {
	var out []string
	for _, it := range jList(v) {
		if s := strings.TrimSpace(jStr(it)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// first returns the first non-empty string among the candidates.
func first(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

var (
	mdBoldRe   = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	mdItalicRe = regexp.MustCompile(`\*([^*]+)\*`)
	mdCodeRe   = regexp.MustCompile("`([^`]+)`")
)

// stripMD removes inline Markdown markers and trims the text.
func stripMD(s string) string {
	s = mdBoldRe.ReplaceAllString(s, "$1")
	s = mdItalicRe.ReplaceAllString(s, "$1")
	s = mdCodeRe.ReplaceAllString(s, "$1")
	return strings.TrimSpace(s)
}

// ---------------------------------------------------------------------------
// Palettes
// ---------------------------------------------------------------------------

type palette struct {
	Name                                                 string
	Dk1, Lt1, Dk2, Lt2                                   string
	Accent1, Accent2, Accent3, Accent4, Accent5, Accent6 string
	Muted, Border                                        string
}

var palettes = map[string]palette{
	"spruce":     {"Spruce Editorial", "141615", "FFFFFF", "132A24", "F4F6F5", "1E6F5C", "52796F", "D97706", "2563EB", "64748B", "84A98C", "52605C", "DCE3E0"},
	"midnight":   {"Midnight Executive", "111827", "FFFFFF", "1E2761", "F3F6FA", "1E2761", "3B82F6", "0EA5E9", "6366F1", "64748B", "CADCFC", "475569", "DCE3EE"},
	"forest":     {"Forest & Moss", "1A241A", "FFFFFF", "2C5F2D", "F5F7F2", "2C5F2D", "6B9B4E", "C28F2C", "3F6212", "64748B", "97BC62", "4B5A4B", "DCE3D8"},
	"terracotta": {"Warm Terracotta", "231B18", "FFFFFF", "4A251D", "FAF7F2", "B85042", "6D8B74", "D4A373", "8D5B4C", "78716C", "E7E8D1", "6B5B54", "E7DDD4"},
	"ocean":      {"Ocean Deep", "0F172A", "FFFFFF", "064663", "F2F7FA", "065A82", "1C7293", "0EA5E9", "21295C", "64748B", "7DD3FC", "475569", "D6E4EC"},
	"charcoal":   {"Charcoal Minimal", "18181B", "FFFFFF", "1F2428", "F4F4F5", "27272A", "1E6F5C", "2563EB", "D97706", "71717A", "A1A1AA", "52525B", "E4E4E7"},
	"teal":       {"Teal Trust", "0F172A", "FFFFFF", "0B3C49", "F1F9F8", "028090", "00A896", "02C39A", "1C7293", "64748B", "99F6E4", "475569", "D1E7E5"},
	"berry":      {"Berry & Cream", "24161C", "FFFFFF", "4D1F32", "FAF6F3", "6D2E46", "A26769", "C49A6C", "7F4F62", "78716C", "ECE2D0", "6B555D", "E8DDD9"},
}

const (
	pptHeadFont = "Georgia"
	pptBodyFont = "Calibri"
)

// brandIsCustom reports whether the brand differs from the built-in default,
// in which case its colors take precedence over the deck's named theme.
func brandIsCustom(b BrandTheme) bool {
	p := cleanHex6(b.Primary, "")
	s := cleanHex6(b.Secondary, "")
	if p == "" && s == "" {
		return false
	}
	return !(p == "1E6F5C" && s == "132A24")
}

// ---------------------------------------------------------------------------
// Deck parsing
// ---------------------------------------------------------------------------

var (
	kpiBulletRe  = regexp.MustCompile(`^\*{0,2}([\+\-$€£]?\d[\d.,]*[%xXKkMmBb+]?(?:\s*(?:mo|months?|yr|years?|days?|hrs?))?)\*{0,2}\s*[:—–-]\s*(.+)$`)
	stepBulletRe = regexp.MustCompile(`(?i)^(?:Step\s*)?(\d+|Q[1-4]|Phase\s*\d+)\s*[:—–.-]\s*(.+)$`)
	stepSplitRe  = regexp.MustCompile(`\s*[:—–-]\s*`)
	cardBulletRe = regexp.MustCompile(`^\*\*([^*]+)\*\*\s*[:—–-]?\s*(.*)$`)
	tableSepRe   = regexp.MustCompile(`^:?-+:?$`)
	notesLineRe  = regexp.MustCompile(`(?i)^notes?:\s*`)
	slideBreakRe = regexp.MustCompile(`\r?\n---\r?\n`)
	h12Re        = regexp.MustCompile(`^#{1,2}\s+`)
	h3Re         = regexp.MustCompile(`^###\s+`)
	bulletRe     = regexp.MustCompile(`^[-*]\s+`)
)

func toAnyList(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

// parseMarkdownSlides converts a Markdown deck (slides separated by "---")
// into structured slides, inferring a visual layout for each one.
func parseMarkdownSlides(text, fallbackTitle string) []jmap {
	chunks := slideBreakRe.Split(text, -1)
	var slides []jmap
	for i, chunk := range chunks {
		var title, eyebrow, notes string
		var bullets, body []string
		var tableRows [][]string
		for _, ln := range strings.Split(strings.TrimSpace(chunk), "\n") {
			s := strings.TrimSpace(ln)
			if s == "" {
				continue
			}
			switch {
			case notesLineRe.MatchString(s):
				notes = notesLineRe.ReplaceAllString(s, "")
			case title == "" && h12Re.MatchString(s):
				title = h12Re.ReplaceAllString(s, "")
			case eyebrow == "" && h3Re.MatchString(s):
				eyebrow = h3Re.ReplaceAllString(s, "")
			case strings.HasPrefix(s, "|") && strings.HasSuffix(s, "|") && len(s) > 1:
				cells := strings.Split(s[1:len(s)-1], "|")
				sep := true
				for ci := range cells {
					cells[ci] = strings.TrimSpace(cells[ci])
					if !tableSepRe.MatchString(cells[ci]) {
						sep = false
					}
				}
				if !sep {
					tableRows = append(tableRows, cells)
				}
			case bulletRe.MatchString(s):
				bullets = append(bullets, bulletRe.ReplaceAllString(s, ""))
			default:
				body = append(body, s)
			}
		}
		if title == "" && len(body) > 0 {
			title, body = body[0], body[1:]
		}
		if title == "" && len(bullets) == 0 && len(tableRows) == 0 && len(body) == 0 {
			continue
		}
		if title == "" {
			title = fmt.Sprintf("%s %d", fallbackTitle, i+1)
		}
		sl := jmap{"title": title, "subtitle": strings.Join(body, " "), "eyebrow": eyebrow, "notes": notes, "bullets": toAnyList(bullets)}
		slides = append(slides, sl)
		if len(slides) == 1 {
			sl["layout"] = "cover"
			continue
		}
		if len(tableRows) >= 2 {
			rows := make([]any, 0, len(tableRows)-1)
			for _, r := range tableRows[1:] {
				rows = append(rows, toAnyList(r))
			}
			sl["layout"] = "table"
			sl["table"] = jmap{"headers": toAnyList(tableRows[0]), "rows": rows}
			continue
		}
		if len(bullets) >= 2 {
			var stats []any
			for _, b := range bullets {
				m := kpiBulletRe.FindStringSubmatch(b)
				if m == nil {
					stats = nil
					break
				}
				stats = append(stats, jmap{"value": m[1], "label": strings.ReplaceAll(m[2], "**", "")})
			}
			if stats != nil {
				sl["layout"], sl["stats"], sl["bullets"] = "kpi", stats, []any{}
				continue
			}
		}
		if len(bullets) >= 3 && len(bullets) <= 5 {
			var steps []any
			for _, b := range bullets {
				m := stepBulletRe.FindStringSubmatch(b)
				if m == nil {
					steps = nil
					break
				}
				parts := stepSplitRe.Split(m[2], -1)
				st := jmap{"step": m[1], "title": strings.ReplaceAll(first(parts[0], m[2]), "**", "")}
				if len(parts) > 1 {
					st["detail"] = strings.ReplaceAll(strings.Join(parts[1:], " - "), "**", "")
				}
				steps = append(steps, st)
			}
			if steps != nil {
				sl["layout"], sl["steps"], sl["bullets"] = "timeline", steps, []any{}
				continue
			}
		}
		if i == len(chunks)-1 && len(chunks) >= 3 {
			sl["layout"] = "closing"
			continue
		}
		if len(bullets) >= 3 && len(bullets) <= 6 {
			var cards []any
			for _, b := range bullets {
				if m := cardBulletRe.FindStringSubmatch(b); m != nil {
					cards = append(cards, jmap{"title": m[1], "body": m[2]})
					continue
				}
				c := jmap{"title": b}
				if r := []rune(b); len(r) > 42 {
					c["title"], c["body"] = string(r[:42]), b
				}
				cards = append(cards, c)
			}
			sl["layout"], sl["cards"] = "grid", cards
			continue
		}
		sl["layout"] = "content"
	}
	return slides
}

type deckSpec struct {
	Title, Subtitle, Theme string
	Slides                 []jmap
}

func parseDeck(raw, fallbackTitle string) deckSpec {
	raw = strings.TrimSpace(raw)
	if strings.TrimSpace(fallbackTitle) == "" {
		fallbackTitle = "Presentation"
	}
	d := deckSpec{Title: fallbackTitle}
	if strings.HasPrefix(raw, "{") {
		var top jmap
		if json.Unmarshal([]byte(raw), &top) == nil {
			for _, it := range jList(top["slides"]) {
				if m := jMap(it); m != nil {
					d.Slides = append(d.Slides, m)
				}
			}
			if len(d.Slides) > 0 {
				d.Title = first(jStr(top["title"]), fallbackTitle)
				d.Subtitle = jStr(top["subtitle"])
				d.Theme = strings.ToLower(strings.TrimSpace(jStr(top["theme"])))
			}
		}
	}
	if len(d.Slides) == 0 {
		d.Slides = parseMarkdownSlides(raw, fallbackTitle)
	}
	if len(d.Slides) == 0 {
		d.Slides = []jmap{{"title": fallbackTitle, "layout": "cover"}}
	}
	return d
}

// compareColumns returns the columns of a comparison slide. Decks may give
// them as "columns" or as a "left"/"right" pair.
func compareColumns(s jmap) []any {
	if cols := jList(s["columns"]); len(cols) > 0 {
		return cols
	}
	var cols []any
	for _, k := range []string{"left", "right"} {
		if m := jMap(s[k]); m != nil {
			cols = append(cols, m)
		}
	}
	return cols
}

func resolveLayout(s jmap, idx, total int) string {
	if l := strings.ToLower(strings.TrimSpace(jStr(s["layout"]))); l != "" {
		return l
	}
	if idx == 0 {
		return "cover"
	}
	if ch := jMap(s["chart"]); ch != nil && len(jList(ch["series"])) > 0 {
		return "chart"
	}
	if t := jMap(s["table"]); t != nil && len(jList(t["rows"])) > 0 {
		return "table"
	}
	if len(compareColumns(s)) >= 2 {
		return "compare"
	}
	if len(jList(s["steps"])) >= 2 {
		return "timeline"
	}
	if len(jList(s["stats"])) >= 2 {
		return "kpi"
	}
	if len(jList(s["cards"])) >= 2 {
		return "grid"
	}
	if idx == total-1 && total >= 3 {
		return "closing"
	}
	return "content"
}

// ---------------------------------------------------------------------------
// Slide drawing primitives. Coordinates are inches on a 13.333 x 7.5 canvas.
// ---------------------------------------------------------------------------

const (
	slideW = 13.333
	slideH = 7.5
)

func emu(in float64) int64 { return int64(math.Round(in * 914400)) }

type chartRef struct {
	rID  string
	spec chartSpec
}

type pSlide struct {
	bg     string
	sb     strings.Builder
	nextID int
	charts []chartRef
	notes  string
}

func (s *pSlide) id() int {
	s.nextID++
	return s.nextID + 1 // id 1 is the group shape
}

type shapeOpt struct {
	fill   string  // hex, "" = no fill
	fillT  int     // transparency percent
	line   string  // hex, "" = no line
	lineW  float64 // points
	lineT  int     // transparency percent
	radius float64 // corner radius in inches (roundRect)
	dash   bool
}

func colorXML(hex string, transparency int) string {
	if transparency > 0 {
		return fmt.Sprintf(`<a:srgbClr val="%s"><a:alpha val="%d"/></a:srgbClr>`, hex, (100-transparency)*1000)
	}
	return `<a:srgbClr val="` + hex + `"/>`
}

func (s *pSlide) shape(prst string, x, y, w, h float64, o shapeOpt) {
	id := s.id()
	geom := `<a:avLst/>`
	if prst == "roundRect" {
		adj := 16667.0
		if m := math.Min(w, h); m > 0 && o.radius > 0 {
			adj = math.Min(50000, o.radius/m*100000)
		}
		geom = fmt.Sprintf(`<a:avLst><a:gd name="adj" fmla="val %d"/></a:avLst>`, int(adj))
	}
	fill := `<a:noFill/>`
	if o.fill != "" {
		fill = `<a:solidFill>` + colorXML(o.fill, o.fillT) + `</a:solidFill>`
	}
	line := `<a:ln><a:noFill/></a:ln>`
	if o.line != "" {
		lw := o.lineW
		if lw <= 0 {
			lw = 0.75
		}
		dash := ""
		if o.dash {
			dash = `<a:prstDash val="dash"/>`
		}
		line = fmt.Sprintf(`<a:ln w="%d"><a:solidFill>%s</a:solidFill>%s</a:ln>`, int(lw*12700), colorXML(o.line, o.lineT), dash)
	}
	if prst == "line" {
		fill = ""
	}
	fmt.Fprintf(&s.sb, `<p:sp><p:nvSpPr><p:cNvPr id="%d" name="Shape %d"/><p:cNvSpPr/><p:nvPr/></p:nvSpPr>`+
		`<p:spPr><a:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></a:xfrm><a:prstGeom prst="%s">%s</a:prstGeom>%s%s</p:spPr></p:sp>`,
		id, id, emu(x), emu(y), emu(w), emu(h), prst, geom, fill, line)
}

type textOpt struct {
	font   string
	size   float64
	bold   bool
	italic bool
	color  string
	align  string  // "", "ctr", "r"
	anchor string  // "", "t", "ctr", "b" (default ctr)
	spc    float64 // character spacing in points
	bullet bool
	after  float64 // paragraph space after, points
}

func runProps(o textOpt) string {
	var b strings.Builder
	fmt.Fprintf(&b, `<a:rPr lang="en-US" sz="%d"`, int(math.Round(o.size*100)))
	if o.bold {
		b.WriteString(` b="1"`)
	}
	if o.italic {
		b.WriteString(` i="1"`)
	}
	if o.spc != 0 {
		fmt.Fprintf(&b, ` spc="%d"`, int(math.Round(o.spc*100)))
	}
	font := xmlEsc(o.font)
	fmt.Fprintf(&b, ` dirty="0"><a:solidFill><a:srgbClr val="%s"/></a:solidFill><a:latin typeface="%s"/><a:ea typeface="%s"/><a:cs typeface="%s"/></a:rPr>`, o.color, font, font, font)
	return b.String()
}

func paraXML(text string, o textOpt) string {
	var b strings.Builder
	b.WriteString(`<a:p><a:pPr`)
	if o.bullet {
		b.WriteString(` marL="285750" indent="-285750"`)
	} else {
		b.WriteString(` marL="0" indent="0"`)
	}
	switch o.align {
	case "ctr", "r":
		b.WriteString(` algn="` + o.align + `"`)
	}
	b.WriteString(`>`)
	if o.after > 0 {
		fmt.Fprintf(&b, `<a:spcAft><a:spcPts val="%d"/></a:spcAft>`, int(o.after*100))
	}
	if o.bullet {
		b.WriteString(`<a:buSzPct val="100000"/><a:buChar char="&#x2022;"/>`)
	} else {
		b.WriteString(`<a:buNone/>`)
	}
	b.WriteString(`</a:pPr>`)
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for li, ln := range lines {
		if li > 0 {
			b.WriteString(`<a:br>` + runProps(o) + `</a:br>`)
		}
		b.WriteString(`<a:r>` + runProps(o) + `<a:t>` + xmlEsc(ln) + `</a:t></a:r>`)
	}
	b.WriteString(`</a:p>`)
	return b.String()
}

func (s *pSlide) textBox(paras []string, x, y, w, h float64, o textOpt) {
	if len(paras) == 0 {
		return
	}
	id := s.id()
	anchor := o.anchor
	if anchor == "" {
		anchor = "ctr"
	}
	fmt.Fprintf(&s.sb, `<p:sp><p:nvSpPr><p:cNvPr id="%d" name="Text %d"/><p:cNvSpPr txBox="1"/><p:nvPr/></p:nvSpPr>`+
		`<p:spPr><a:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom><a:noFill/></p:spPr>`+
		`<p:txBody><a:bodyPr wrap="square" lIns="0" tIns="0" rIns="0" bIns="0" rtlCol="0" anchor="%s"/><a:lstStyle/>`,
		id, id, emu(x), emu(y), emu(w), emu(h), anchor)
	for _, p := range paras {
		s.sb.WriteString(paraXML(p, o))
	}
	s.sb.WriteString(`</p:txBody></p:sp>`)
}

func (s *pSlide) text(t string, x, y, w, h float64, o textOpt) {
	if strings.TrimSpace(t) == "" {
		return
	}
	s.textBox([]string{t}, x, y, w, h, o)
}

func (s *pSlide) bullets(items []string, x, y, w, h float64, o textOpt) {
	o.bullet = true
	if o.anchor == "" {
		o.anchor = "t"
	}
	s.textBox(items, x, y, w, h, o)
}

type tableCell struct {
	text  string
	bold  bool
	color string
	fill  string
}

func (s *pSlide) table(rows [][]tableCell, x, y, w, rowH float64, border string, size float64) {
	if len(rows) == 0 {
		return
	}
	cols := 0
	for _, r := range rows {
		if len(r) > cols {
			cols = len(r)
		}
	}
	if cols == 0 {
		return
	}
	id := s.id()
	total := emu(w)
	colW := total / int64(cols)
	fmt.Fprintf(&s.sb, `<p:graphicFrame><p:nvGraphicFramePr><p:cNvPr id="%d" name="Table %d"/><p:cNvGraphicFramePr><a:graphicFrameLocks noGrp="1"/></p:cNvGraphicFramePr><p:nvPr/></p:nvGraphicFramePr>`+
		`<p:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></p:xfrm><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/table"><a:tbl><a:tblPr/><a:tblGrid>`,
		id, id, emu(x), emu(y), colW*int64(cols), emu(rowH)*int64(len(rows)))
	for c := 0; c < cols; c++ {
		fmt.Fprintf(&s.sb, `<a:gridCol w="%d"/>`, colW)
	}
	s.sb.WriteString(`</a:tblGrid>`)
	edge := func(tag string) string {
		return fmt.Sprintf(`<a:%s w="9525" cap="flat" cmpd="sng" algn="ctr"><a:solidFill><a:srgbClr val="%s"/></a:solidFill><a:prstDash val="solid"/></a:%s>`, tag, border, tag)
	}
	for _, r := range rows {
		fmt.Fprintf(&s.sb, `<a:tr h="%d">`, emu(rowH))
		for c := 0; c < cols; c++ {
			cell := tableCell{color: "000000", fill: "FFFFFF"}
			if c < len(r) {
				cell = r[c]
			}
			o := textOpt{font: pptBodyFont, size: size, bold: cell.bold, color: cell.color}
			s.sb.WriteString(`<a:tc><a:txBody><a:bodyPr/><a:lstStyle/>` + paraXML(cell.text, o) + `</a:txBody>` +
				`<a:tcPr marL="127000" marR="127000" marT="76200" marB="76200" anchor="ctr">` +
				edge("lnL") + edge("lnR") + edge("lnT") + edge("lnB") +
				`<a:solidFill><a:srgbClr val="` + cell.fill + `"/></a:solidFill></a:tcPr></a:tc>`)
		}
		s.sb.WriteString(`</a:tr>`)
	}
	s.sb.WriteString(`</a:tbl></a:graphicData></a:graphic></p:graphicFrame>`)
}

type chartSeries struct {
	name   string
	values []float64
}

type chartSpec struct {
	kind       string // bar, line, pie, doughnut
	labels     []string
	series     []chartSeries
	colors     []string
	grid       string
	showLegend bool
	showValue  bool
}

func (s *pSlide) chart(spec chartSpec, x, y, w, h float64) {
	id := s.id()
	rID := fmt.Sprintf("rId%d", len(s.charts)+2) // rId1 is the slide layout
	s.charts = append(s.charts, chartRef{rID: rID, spec: spec})
	fmt.Fprintf(&s.sb, `<p:graphicFrame><p:nvGraphicFramePr><p:cNvPr id="%d" name="Chart %d"/><p:cNvGraphicFramePr/><p:nvPr/></p:nvGraphicFramePr>`+
		`<p:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></p:xfrm><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/chart">`+
		`<c:chart xmlns:c="http://schemas.openxmlformats.org/drawingml/2006/chart" r:id="%s"/></a:graphicData></a:graphic></p:graphicFrame>`,
		id, id, emu(x), emu(y), emu(w), emu(h), rID)
}

func (s *pSlide) xml() string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main">` +
		`<p:cSld><p:bg><p:bgPr><a:solidFill><a:srgbClr val="` + s.bg + `"/></a:solidFill><a:effectLst/></p:bgPr></p:bg>` +
		`<p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr>` +
		`<p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm></p:grpSpPr>` +
		s.sb.String() +
		`</p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sld>`
}

// ---------------------------------------------------------------------------
// Charts
// ---------------------------------------------------------------------------

func chartTxPr(size int, color string) string {
	return fmt.Sprintf(`<c:txPr><a:bodyPr/><a:lstStyle/><a:p><a:pPr><a:defRPr sz="%d" b="0"><a:solidFill><a:srgbClr val="%s"/></a:solidFill><a:latin typeface="%s"/></a:defRPr></a:pPr><a:endParaRPr lang="en-US"/></a:p></c:txPr>`, size, color, pptBodyFont)
}

func fmtNum(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "0"
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func chartXML(spec chartSpec) string {
	n := len(spec.labels)
	color := func(i int) string {
		if len(spec.colors) == 0 {
			return "1E6F5C"
		}
		return spec.colors[i%len(spec.colors)]
	}
	catXML := func() string {
		var b strings.Builder
		fmt.Fprintf(&b, `<c:cat><c:strRef><c:f>Sheet1!$A$2:$A$%d</c:f><c:strCache><c:ptCount val="%d"/>`, n+1, n)
		for i, l := range spec.labels {
			fmt.Fprintf(&b, `<c:pt idx="%d"><c:v>%s</c:v></c:pt>`, i, xmlEsc(l))
		}
		b.WriteString(`</c:strCache></c:strRef></c:cat>`)
		return b.String()
	}
	valXML := func(si int, ser chartSeries) string {
		col := colLetter(si + 1)
		var b strings.Builder
		fmt.Fprintf(&b, `<c:val><c:numRef><c:f>Sheet1!$%s$2:$%s$%d</c:f><c:numCache><c:formatCode>General</c:formatCode><c:ptCount val="%d"/>`, col, col, n+1, n)
		for i := 0; i < n; i++ {
			v := 0.0
			if i < len(ser.values) {
				v = ser.values[i]
			}
			fmt.Fprintf(&b, `<c:pt idx="%d"><c:v>%s</c:v></c:pt>`, i, fmtNum(v))
		}
		b.WriteString(`</c:numCache></c:numRef></c:val>`)
		return b.String()
	}
	txXML := func(si int, ser chartSeries) string {
		col := colLetter(si + 1)
		return fmt.Sprintf(`<c:tx><c:strRef><c:f>Sheet1!$%s$1</c:f><c:strCache><c:ptCount val="1"/><c:pt idx="0"><c:v>%s</c:v></c:pt></c:strCache></c:strRef></c:tx>`, col, xmlEsc(ser.name))
	}
	dLbls := func(show bool, percent bool) string {
		if !show {
			return `<c:dLbls><c:showLegendKey val="0"/><c:showVal val="0"/><c:showCatName val="0"/><c:showSerName val="0"/><c:showPercent val="0"/><c:showBubbleSize val="0"/></c:dLbls>`
		}
		sv, sp, numFmt := "1", "0", "#,##0.##"
		if percent {
			sv, sp, numFmt = "0", "1", "0%"
		}
		lblColor := "333333"
		if percent {
			lblColor = "FFFFFF" // labels sit on the slices
		}
		return `<c:dLbls><c:numFmt formatCode="` + numFmt + `" sourceLinked="0"/><c:spPr><a:noFill/><a:ln><a:noFill/></a:ln></c:spPr>` + chartTxPr(1100, lblColor) +
			`<c:showLegendKey val="0"/><c:showVal val="` + sv + `"/><c:showCatName val="0"/><c:showSerName val="0"/><c:showPercent val="` + sp + `"/><c:showBubbleSize val="0"/></c:dLbls>`
	}
	const catID, valID = "2094734554", "2094734552"
	axes := `<c:catAx><c:axId val="` + catID + `"/><c:scaling><c:orientation val="minMax"/></c:scaling><c:delete val="0"/><c:axPos val="b"/>` +
		`<c:numFmt formatCode="General" sourceLinked="1"/><c:majorTickMark val="none"/><c:minorTickMark val="none"/><c:tickLblPos val="low"/>` +
		`<c:spPr><a:ln w="9525"><a:solidFill><a:srgbClr val="` + spec.grid + `"/></a:solidFill></a:ln></c:spPr>` + chartTxPr(1100, "52525B") +
		`<c:crossAx val="` + valID + `"/><c:crosses val="autoZero"/><c:auto val="1"/><c:lblAlgn val="ctr"/><c:lblOffset val="100"/><c:noMultiLvlLbl val="1"/></c:catAx>` +
		`<c:valAx><c:axId val="` + valID + `"/><c:scaling><c:orientation val="minMax"/></c:scaling><c:delete val="0"/><c:axPos val="l"/>` +
		`<c:majorGridlines><c:spPr><a:ln w="9525"><a:solidFill><a:srgbClr val="` + spec.grid + `"/></a:solidFill><a:prstDash val="dash"/></a:ln></c:spPr></c:majorGridlines>` +
		`<c:numFmt formatCode="General" sourceLinked="0"/><c:majorTickMark val="none"/><c:minorTickMark val="none"/><c:tickLblPos val="nextTo"/>` +
		`<c:spPr><a:ln><a:noFill/></a:ln></c:spPr>` + chartTxPr(1100, "52525B") +
		`<c:crossAx val="` + catID + `"/><c:crosses val="autoZero"/><c:crossBetween val="between"/></c:valAx>`

	var plot strings.Builder
	switch spec.kind {
	case "pie", "doughnut":
		tag := "pieChart"
		if spec.kind == "doughnut" {
			tag = "doughnutChart"
		}
		ser := spec.series[0]
		plot.WriteString(`<c:` + tag + `><c:varyColors val="1"/><c:ser><c:idx val="0"/><c:order val="0"/>` + txXML(0, ser))
		for i := 0; i < n; i++ {
			fmt.Fprintf(&plot, `<c:dPt><c:idx val="%d"/><c:bubble3D val="0"/><c:spPr><a:solidFill><a:srgbClr val="%s"/></a:solidFill><a:ln w="19050"><a:solidFill><a:srgbClr val="FFFFFF"/></a:solidFill></a:ln></c:spPr></c:dPt>`, i, color(i))
		}
		plot.WriteString(dLbls(true, true) + catXML() + valXML(0, ser) + `</c:ser>` + dLbls(true, true) + `<c:firstSliceAng val="0"/>`)
		if spec.kind == "doughnut" {
			plot.WriteString(`<c:holeSize val="58"/>`)
		}
		plot.WriteString(`</c:` + tag + `>`)
	case "line":
		plot.WriteString(`<c:lineChart><c:grouping val="standard"/><c:varyColors val="0"/>`)
		for si, ser := range spec.series {
			c := color(si)
			fmt.Fprintf(&plot, `<c:ser><c:idx val="%d"/><c:order val="%d"/>%s`, si, si, txXML(si, ser))
			plot.WriteString(`<c:spPr><a:ln w="28575" cap="rnd"><a:solidFill><a:srgbClr val="` + c + `"/></a:solidFill><a:round/></a:ln></c:spPr>` +
				`<c:marker><c:symbol val="circle"/><c:size val="6"/><c:spPr><a:solidFill><a:srgbClr val="` + c + `"/></a:solidFill><a:ln w="9525"><a:solidFill><a:srgbClr val="FFFFFF"/></a:solidFill></a:ln></c:spPr></c:marker>` +
				catXML() + valXML(si, ser) + `<c:smooth val="0"/></c:ser>`)
		}
		plot.WriteString(dLbls(false, false) + `<c:marker val="1"/><c:axId val="` + catID + `"/><c:axId val="` + valID + `"/></c:lineChart>` + axes)
	default:
		plot.WriteString(`<c:barChart><c:barDir val="col"/><c:grouping val="clustered"/><c:varyColors val="0"/>`)
		for si, ser := range spec.series {
			fmt.Fprintf(&plot, `<c:ser><c:idx val="%d"/><c:order val="%d"/>%s`, si, si, txXML(si, ser))
			plot.WriteString(`<c:spPr><a:solidFill><a:srgbClr val="` + color(si) + `"/></a:solidFill></c:spPr><c:invertIfNegative val="0"/>` +
				catXML() + valXML(si, ser) + `</c:ser>`)
		}
		plot.WriteString(dLbls(spec.showValue, false) + `<c:gapWidth val="80"/><c:overlap val="-10"/><c:axId val="` + catID + `"/><c:axId val="` + valID + `"/></c:barChart>` + axes)
	}
	legend := ""
	if spec.showLegend {
		legend = `<c:legend><c:legendPos val="b"/><c:overlay val="0"/>` + chartTxPr(1100, "52525B") + `</c:legend>`
	}
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` +
		`<c:chartSpace xmlns:c="http://schemas.openxmlformats.org/drawingml/2006/chart" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">` +
		`<c:date1904 val="0"/><c:roundedCorners val="0"/><c:chart><c:autoTitleDeleted val="1"/><c:plotArea><c:layout/>` + plot.String() +
		`<c:spPr><a:noFill/><a:ln><a:noFill/></a:ln></c:spPr></c:plotArea>` + legend +
		`<c:plotVisOnly val="1"/><c:dispBlanksAs val="gap"/></c:chart><c:spPr><a:noFill/><a:ln><a:noFill/></a:ln></c:spPr>` +
		`<c:externalData r:id="rId1"><c:autoUpdate val="0"/></c:externalData></c:chartSpace>`
}

// chartWorkbook builds the embedded workbook that backs a chart, so the data
// can be edited from PowerPoint.
func chartWorkbook(spec chartSpec) ([]byte, error) {
	cols := []any{"Category"}
	for _, ser := range spec.series {
		cols = append(cols, ser.name)
	}
	var rows []any
	for i, l := range spec.labels {
		row := []any{l}
		for _, ser := range spec.series {
			v := 0.0
			if i < len(ser.values) {
				v = ser.values[i]
			}
			row = append(row, v)
		}
		rows = append(rows, row)
	}
	raw, err := json.Marshal(jmap{"sheets": []any{jmap{"name": "Sheet1", "columns": cols, "rows": rows}}})
	if err != nil {
		return nil, err
	}
	return BuildXLSX(string(raw))
}

// ---------------------------------------------------------------------------
// Layouts
// ---------------------------------------------------------------------------

type deckRenderer struct {
	deck   deckSpec
	pal    palette
	footer string
}

func (r *deckRenderer) header(sl *pSlide, s jmap, idx int, dark bool) float64 {
	pal := r.pal
	eyebrowColor, titleColor, subColor := pal.Accent1, pal.Dk1, pal.Muted
	if dark {
		eyebrowColor, titleColor, subColor = pal.Accent6, "FFFFFF", "CBD5E1"
	}
	sl.text(strings.ToUpper(stripMD(first(jStr(s["eyebrow"]), r.deck.Title))), 0.7, 0.42, 10.0, 0.28,
		textOpt{font: pptBodyFont, size: 10.5, bold: true, spc: 2.2, color: eyebrowColor})
	title := stripMD(first(jStr(s["title"]), fmt.Sprintf("Slide %d", idx+1)))
	titleSize := 32.0
	switch n := len([]rune(title)); {
	case n > 58:
		titleSize = 22
	case n > 42:
		titleSize = 26
	}
	sl.text(title, 0.7, 0.72, 11.9, 0.72, textOpt{font: pptHeadFont, size: titleSize, bold: true, color: titleColor})
	y := 1.52
	if sub := stripMD(first(jStr(s["subtitle"]), jStr(s["body"]))); sub != "" {
		sl.text(sub, 0.7, y, 11.6, 0.52, textOpt{font: pptBodyFont, size: 14.5, color: subColor})
		y += 0.62
	}
	sl.text(fmt.Sprintf("%d / %d", idx+1, len(r.deck.Slides)), 11.6, 6.92, 1.03, 0.26,
		textOpt{font: pptBodyFont, size: 10, align: "r", color: "94A3B8"})
	return y
}

func (r *deckRenderer) takeaway(sl *pSlide, text string) {
	text = stripMD(text)
	if text == "" {
		return
	}
	pal := r.pal
	const y = 6.22
	sl.shape("roundRect", 0.7, y, 11.93, 0.52, shapeOpt{fill: pal.Lt2, line: pal.Border, lineW: 0.75, radius: 0.08})
	sl.shape("rect", 0.7, y, 0.08, 0.52, shapeOpt{fill: pal.Accent1})
	sl.text(text, 0.94, y+0.08, 11.5, 0.36, textOpt{font: pptBodyFont, size: 12.5, bold: true, color: pal.Dk1})
}

func capList(l []any, n int) []any {
	if len(l) > n {
		return l[:n]
	}
	return l
}

func capStrs(l []string, n int) []string {
	if len(l) > n {
		return l[:n]
	}
	return l
}

func stripAll(l []string) []string {
	out := make([]string, 0, len(l))
	for _, s := range l {
		if t := stripMD(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func (r *deckRenderer) render(s jmap, idx int) *pSlide {
	pal := r.pal
	sl := &pSlide{bg: "FFFFFF"}
	layout := resolveLayout(s, idx, len(r.deck.Slides))
	head := textOpt{font: pptHeadFont}
	body := textOpt{font: pptBodyFont}
	bullets := stripAll(jStrList(s["bullets"]))
	takeaway := jStr(s["takeaway"])
	hasTakeaway := stripMD(takeaway) != ""
	footerX := 0.7

	switch layout {
	case "cover":
		sl.bg = pal.Dk2
		footerX = 0.9
		sl.shape("rect", 0, 0, 0.16, slideH, shapeOpt{fill: pal.Accent1})
		if eb := stripMD(first(jStr(s["eyebrow"]), r.deck.Subtitle)); eb != "" {
			o := body
			o.size, o.bold, o.spc, o.color = 12, true, 3, pal.Accent6
			sl.text(strings.ToUpper(eb), 0.9, 1.55, 11.0, 0.35, o)
		}
		o := head
		o.size, o.bold, o.color = 44, true, "FFFFFF"
		sl.text(stripMD(first(jStr(s["title"]), r.deck.Title)), 0.9, 2.02, 11.4, 1.65, o)
		if sub := stripMD(first(jStr(s["subtitle"]), jStr(s["body"]))); sub != "" {
			o := body
			o.size, o.color, o.anchor = 18, "D1D9E6", "t"
			sl.text(sub, 0.9, 3.78, 10.2, 0.95, o)
		}
		if stats := capList(jList(s["stats"]), 4); len(stats) > 0 {
			n := float64(len(stats))
			cw := (11.5 - (n-1)*0.3) / n
			for si, it := range stats {
				st := jMap(it)
				x := 0.9 + float64(si)*(cw+0.3)
				sl.shape("roundRect", x, 5.15, cw, 1.45, shapeOpt{fill: "FFFFFF", fillT: 90, line: "FFFFFF", lineT: 78, lineW: 0.75, radius: 0.1})
				vo := head
				vo.size, vo.bold, vo.color = 28, true, "FFFFFF"
				sl.text(stripMD(first(jStr(st["value"]), jStr(it))), x+0.22, 5.32, cw-0.44, 0.62, vo)
				lo := body
				lo.size, lo.color = 12, "CBD5E1"
				sl.text(stripMD(jStr(st["label"])), x+0.22, 5.98, cw-0.44, 0.45, lo)
			}
		} else if len(bullets) > 0 {
			o := body
			o.size, o.color = 13.5, "CBD5E1"
			sl.text(strings.Join(capStrs(bullets, 3), "   \u2022   "), 0.9, 5.85, 11.4, 0.5, o)
		}

	case "closing":
		sl.bg = pal.Dk2
		sl.shape("rect", 0, 0, 0.16, slideH, shapeOpt{fill: pal.Accent1})
		topY := r.header(sl, s, idx, true)
		items := jList(s["actions"])
		if len(items) == 0 {
			for _, b := range bullets {
				items = append(items, jmap{"title": b})
			}
		}
		items = capList(items, 4)
		if n := float64(len(items)); n > 0 {
			const gap = 0.24
			rh := math.Min(1.02, (4.35-(n-1)*gap)/n)
			for bi, raw := range items {
				it := jMap(raw)
				if it == nil {
					it = jmap{"title": jStr(raw)}
				}
				y := topY + 0.15 + float64(bi)*(rh+gap)
				sl.shape("roundRect", 0.7, y, 11.93, rh, shapeOpt{fill: "FFFFFF", fillT: 91, line: "FFFFFF", lineT: 80, lineW: 0.75, radius: 0.1})
				sl.shape("ellipse", 0.92, y+(rh-0.46)/2, 0.46, 0.46, shapeOpt{fill: pal.Accent1})
				so := body
				so.size, so.bold, so.color, so.align = 12, true, "FFFFFF", "ctr"
				sl.text(first(jStr(it["step"]), fmt.Sprintf("%02d", bi+1)), 0.92, y+(rh-0.46)/2, 0.46, 0.46, so)
				to := body
				to.size, to.bold, to.color = 15.5, true, "FFFFFF"
				sl.text(stripMD(first(jStr(it["title"]), jStr(it["text"]))), 1.56, y+0.14, 7.8, rh-0.28, to)
				var meta []string
				for _, k := range []string{"owner", "timing"} {
					if v := stripMD(jStr(it[k])); v != "" {
						meta = append(meta, v)
					}
				}
				if len(meta) > 0 {
					mo := body
					mo.size, mo.color, mo.align = 12.5, pal.Accent6, "r"
					sl.text(strings.Join(meta, "  \u00b7  "), 9.5, y+0.14, 2.9, rh-0.28, mo)
				}
			}
		}

	case "kpi":
		topY := r.header(sl, s, idx, false)
		stats := capList(jList(s["stats"]), 4)
		n := math.Max(1, float64(len(stats)))
		cw := (11.93 - (n-1)*0.28) / n
		ch := 3.55
		if len(bullets) > 0 {
			ch = 2.55
		}
		for si, raw := range stats {
			st := jMap(raw)
			x := 0.7 + float64(si)*(cw+0.28)
			bar := pal.Accent2
			if si == 0 {
				bar = pal.Accent1
			}
			sl.shape("roundRect", x, topY+0.1, cw, ch, shapeOpt{fill: pal.Lt2, line: pal.Border, lineW: 0.75, radius: 0.12})
			sl.shape("rect", x, topY+0.1, cw, 0.08, shapeOpt{fill: bar})
			vo := head
			vo.size, vo.bold, vo.color = 38, true, pal.Dk1
			if n <= 3 {
				vo.size = 48
			}
			sl.text(stripMD(first(jStr(st["value"]), jStr(raw))), x+0.24, topY+0.42, cw-0.48, 1.05, vo)
			lo := body
			lo.size, lo.bold, lo.color, lo.anchor = 13.5, true, pal.Muted, "t"
			sl.text(stripMD(jStr(st["label"])), x+0.24, topY+1.52, cw-0.48, 0.75, lo)
			if d := stripMD(jStr(st["delta"])); d != "" {
				do := body
				do.size, do.bold, do.color = 12, true, pal.Accent1
				sl.text(d, x+0.24, topY+ch-0.46, cw-0.48, 0.34, do)
			}
		}
		if len(bullets) > 0 {
			o := body
			o.size, o.color, o.after = 14.5, pal.Dk1, 8
			sl.bullets(capStrs(bullets, 3), 0.7, topY+ch+0.35, 11.93, 1.5, o)
		}
		r.takeaway(sl, takeaway)

	case "compare":
		topY := r.header(sl, s, idx, false)
		cols := capList(compareColumns(s), 3)
		n := math.Max(2, float64(len(cols)))
		cw := (11.93 - (n-1)*0.32) / n
		ch := 4.45
		if hasTakeaway {
			ch = 3.8
		}
		for ci, raw := range cols {
			col := jMap(raw)
			x := 0.7 + float64(ci)*(cw+0.32)
			hl := jBool(col["highlight"]) || (ci == len(cols)-1 && len(cols) == 2)
			fill, line, badgeC, titleC, textC := pal.Lt2, pal.Border, pal.Accent1, pal.Dk1, pal.Dk1
			if hl {
				fill, line, badgeC, titleC, textC = pal.Dk2, pal.Dk2, pal.Accent6, "FFFFFF", "E2E8F0"
			}
			sl.shape("roundRect", x, topY+0.1, cw, ch, shapeOpt{fill: fill, line: line, lineW: 0.75, radius: 0.12})
			ty := topY + 0.38
			if badge := stripMD(jStr(col["badge"])); badge != "" {
				bo := body
				bo.size, bo.bold, bo.spc, bo.color = 10, true, 1.8, badgeC
				sl.text(strings.ToUpper(badge), x+0.28, topY+0.32, cw-0.56, 0.26, bo)
				ty = topY + 0.62
			}
			to := head
			to.size, to.bold, to.color = 22, true, titleC
			sl.text(stripMD(first(jStr(col["title"]), fmt.Sprintf("Option %d", ci+1))), x+0.28, ty, cw-0.56, 0.5, to)
			pts := jStrList(col["items"])
			if len(pts) == 0 {
				pts = jStrList(col["bullets"])
			}
			if pts = capStrs(stripAll(pts), 6); len(pts) > 0 {
				po := body
				po.size, po.color, po.after = 14, textC, 10
				sl.bullets(pts, x+0.28, topY+1.25, cw-0.56, ch-1.45, po)
			}
		}
		r.takeaway(sl, takeaway)

	case "timeline":
		topY := r.header(sl, s, idx, false)
		steps := capList(jList(s["steps"]), 5)
		n := math.Max(2, float64(len(steps)))
		cw := (11.93 - (n-1)*0.24) / n
		sl.shape("line", 1.0, topY+0.65, 11.3, 0, shapeOpt{line: pal.Border, lineW: 2})
		for si, raw := range steps {
			st := jMap(raw)
			if st == nil {
				st = jmap{"title": jStr(raw)}
			}
			x := 0.7 + float64(si)*(cw+0.24)
			dot := pal.Dk2
			if si == 0 {
				dot = pal.Accent1
			}
			sl.shape("ellipse", x+0.08, topY+0.37, 0.56, 0.56, shapeOpt{fill: dot})
			so := body
			so.size, so.bold, so.color, so.align = 11.5, true, "FFFFFF", "ctr"
			sl.text(stripMD(first(jStr(st["step"]), fmt.Sprintf("%02d", si+1))), x+0.08, topY+0.37, 0.56, 0.56, so)
			sl.shape("roundRect", x, topY+1.15, cw, 2.95, shapeOpt{fill: pal.Lt2, line: pal.Border, lineW: 0.75, radius: 0.1})
			to := head
			to.size, to.bold, to.color, to.anchor = 16.5, true, pal.Dk1, "t"
			sl.text(stripMD(jStr(st["title"])), x+0.2, topY+1.35, cw-0.4, 0.62, to)
			if d := stripMD(first(jStr(st["detail"]), jStr(st["body"]))); d != "" {
				do := body
				do.size, do.color, do.anchor = 13, pal.Muted, "t"
				sl.text(d, x+0.2, topY+2.04, cw-0.4, 1.85, do)
			}
		}
		r.takeaway(sl, takeaway)

	case "grid":
		topY := r.header(sl, s, idx, false)
		cards := capList(jList(s["cards"]), 6)
		if len(cards) == 0 {
			for _, b := range capStrs(bullets, 6) {
				cards = append(cards, jmap{"title": b})
			}
		}
		cols := 3
		if len(cards) <= 4 {
			cols = 2
		}
		rows := int(math.Ceil(float64(len(cards)) / float64(cols)))
		if rows < 1 {
			rows = 1
		}
		const gapX, gapY = 0.28, 0.24
		cw := (11.93 - float64(cols-1)*gapX) / float64(cols)
		availH := 4.45
		if hasTakeaway {
			availH = 3.85
		}
		ch := (availH - float64(rows-1)*gapY) / float64(rows)
		for ci, raw := range cards {
			card := jMap(raw)
			if card == nil {
				card = jmap{"title": jStr(raw)}
			}
			x := 0.7 + float64(ci%cols)*(cw+gapX)
			y := topY + 0.1 + float64(ci/cols)*(ch+gapY)
			bar := pal.Accent2
			if ci%2 == 0 {
				bar = pal.Accent1
			}
			sl.shape("roundRect", x, y, cw, ch, shapeOpt{fill: pal.Lt2, line: pal.Border, lineW: 0.75, radius: 0.1})
			sl.shape("rect", x, y+0.16, 0.07, ch-0.32, shapeOpt{fill: bar})
			to := head
			to.size, to.bold, to.color = 16.5, true, pal.Dk1
			sl.text(stripMD(jStr(card["title"])), x+0.26, y+0.18, cw-0.42, 0.45, to)
			if b := stripMD(first(jStr(card["body"]), jStr(card["detail"]))); b != "" {
				bo := body
				bo.size, bo.color, bo.anchor = 13.5, pal.Muted, "t"
				sl.text(b, x+0.26, y+0.66, cw-0.42, ch-0.82, bo)
			}
		}
		r.takeaway(sl, takeaway)

	case "chart":
		topY := r.header(sl, s, idx, false)
		ch := jMap(s["chart"])
		kind := strings.ToLower(strings.TrimSpace(jStr(ch["type"])))
		switch kind {
		case "line", "pie", "doughnut":
		case "donut":
			kind = "doughnut"
		default:
			kind = "bar"
		}
		labels := jStrList(ch["labels"])
		var series []chartSeries
		for _, raw := range jList(ch["series"]) {
			ser := jMap(raw)
			if ser == nil {
				continue
			}
			cs := chartSeries{name: first(jStr(ser["name"]), "Series")}
			for _, v := range jList(ser["values"]) {
				cs.values = append(cs.values, jNum(v))
			}
			series = append(series, cs)
		}
		callout := jMap(s["callout"])
		hasSide := len(bullets) > 0 || callout != nil
		chartW := 11.93
		if hasSide {
			chartW = 7.6
		}
		chartH := 4.45
		if hasTakeaway {
			chartH = 3.85
		}
		if len(series) > 0 && len(labels) > 0 {
			round := kind == "pie" || kind == "doughnut"
			sl.chart(chartSpec{
				kind: kind, labels: labels, series: series,
				colors:     []string{pal.Accent1, pal.Accent2, pal.Accent3, pal.Accent4, pal.Accent5, pal.Accent6},
				grid:       pal.Border,
				showLegend: len(series) > 1 || round,
				showValue:  kind == "bar" && len(series) == 1,
			}, 0.7, topY+0.1, chartW, chartH)
		}
		if hasSide {
			const sx = 8.6
			sl.shape("roundRect", sx, topY+0.1, 4.03, chartH, shapeOpt{fill: pal.Lt2, line: pal.Border, lineW: 0.75, radius: 0.1})
			sy := topY + 0.35
			if callout != nil {
				vo := head
				vo.size, vo.bold, vo.color = 34, true, pal.Accent1
				sl.text(stripMD(jStr(callout["value"])), sx+0.26, sy, 3.5, 0.75, vo)
				lo := body
				lo.size, lo.bold, lo.color, lo.anchor = 12.5, true, pal.Muted, "t"
				sl.text(stripMD(jStr(callout["label"])), sx+0.26, sy+0.72, 3.5, 0.4, lo)
				sy += 1.28
			}
			if len(bullets) > 0 {
				bo := body
				bo.size, bo.color, bo.after = 13.5, pal.Dk1, 9
				sl.bullets(capStrs(bullets, 5), sx+0.26, sy, 3.5, chartH-(sy-topY)-0.15, bo)
			}
		}
		r.takeaway(sl, takeaway)

	case "table":
		topY := r.header(sl, s, idx, false)
		tbl := jMap(s["table"])
		var rows [][]tableCell
		if hdr := jList(tbl["headers"]); len(hdr) > 0 {
			var row []tableCell
			for _, h := range hdr {
				row = append(row, tableCell{text: stripMD(jStr(h)), bold: true, color: "FFFFFF", fill: pal.Dk2})
			}
			rows = append(rows, row)
		}
		for ri, raw := range capList(jList(tbl["rows"]), 8) {
			fill := "FFFFFF"
			if ri%2 == 1 {
				fill = pal.Lt2
			}
			var row []tableCell
			for ci, c := range jList(raw) {
				row = append(row, tableCell{text: stripMD(jStr(c)), bold: ci == 0, color: pal.Dk1, fill: fill})
			}
			rows = append(rows, row)
		}
		sl.table(rows, 0.7, topY+0.12, 11.93, 0.44, pal.Border, 12.5)
		r.takeaway(sl, takeaway)

	case "bento":
		topY := r.header(sl, s, idx, false)
		cards := jList(s["cards"])
		if len(cards) == 0 {
			for _, b := range bullets {
				t := b
				if rs := []rune(b); len(rs) > 44 {
					t = string(rs[:44])
				}
				cards = append(cards, jmap{"title": t, "body": b})
			}
		}
		cards = capList(cards, 4)
		availH := 4.5
		if hasTakeaway {
			availH = 3.9
		}
		hero := jmap{"title": jStr(s["title"]), "body": jStr(s["subtitle"])}
		if len(cards) > 0 {
			if m := jMap(cards[0]); m != nil {
				hero = m
			}
		}
		callout := jMap(s["callout"])
		hasCallout := stripMD(jStr(callout["value"])) != ""
		sl.shape("roundRect", 0.7, topY+0.08, 5.5, availH, shapeOpt{fill: pal.Dk2, radius: 0.14})
		ty, by := topY+0.45, topY+1.4
		if hasCallout {
			vo := head
			vo.size, vo.bold, vo.color = 42, true, pal.Accent6
			sl.text(stripMD(jStr(callout["value"])), 1.0, topY+0.35, 4.9, 0.95, vo)
			ty, by = topY+1.4, topY+2.3
		}
		to := head
		to.size, to.bold, to.color, to.anchor = 22, true, "FFFFFF", "t"
		sl.text(stripMD(jStr(hero["title"])), 1.0, ty, 4.9, 0.85, to)
		if b := stripMD(jStr(hero["body"])); b != "" {
			bo := body
			bo.size, bo.color, bo.anchor = 13.5, "CBD5E1", "t"
			sl.text(b, 1.0, by, 4.9, 1.6, bo)
		}
		var rest []any
		if len(cards) > 1 {
			rest = cards[1:]
		}
		nR := math.Max(1, float64(len(rest)))
		const gap = 0.2
		rh := (availH - (nR-1)*gap) / nR
		for ci, raw := range rest {
			c := jMap(raw)
			if c == nil {
				c = jmap{"title": jStr(raw)}
			}
			y := topY + 0.08 + float64(ci)*(rh+gap)
			bar := pal.Accent2
			if ci == 0 {
				bar = pal.Accent1
			}
			sl.shape("roundRect", 6.45, y, 6.18, rh, shapeOpt{fill: pal.Lt2, line: pal.Border, lineW: 0.75, radius: 0.12})
			sl.shape("rect", 6.45, y+0.16, 0.08, rh-0.32, shapeOpt{fill: bar})
			co := head
			co.size, co.bold, co.color = 16, true, pal.Dk1
			sl.text(stripMD(jStr(c["title"])), 6.72, y+0.16, 5.7, 0.42, co)
			if b := stripMD(jStr(c["body"])); b != "" {
				bo := body
				bo.size, bo.color, bo.anchor = 12.5, pal.Muted, "t"
				sl.text(b, 6.72, y+0.58, 5.7, math.Max(0.45, rh-0.7), bo)
			}
		}
		r.takeaway(sl, takeaway)

	case "split":
		topY := r.header(sl, s, idx, false)
		availH := 4.5
		if hasTakeaway {
			availH = 3.9
		}
		pts := bullets
		if len(pts) == 0 {
			for _, raw := range jList(s["cards"]) {
				c := jMap(raw)
				pts = append(pts, stripMD(strings.TrimRight(jStr(c["title"])+": "+jStr(c["body"]), ": ")))
			}
		}
		for pi, pt := range capStrs(pts, 5) {
			y := topY + 0.15 + float64(pi)*0.82
			sl.shape("roundRect", 0.7, y, 0.48, 0.38, shapeOpt{fill: pal.Accent1, radius: 0.06})
			no := body
			no.size, no.bold, no.color, no.align = 11, true, "FFFFFF", "ctr"
			sl.text(fmt.Sprintf("%02d", pi+1), 0.7, y, 0.48, 0.38, no)
			po := body
			po.size, po.color, po.anchor = 14, pal.Dk1, "t"
			sl.text(pt, 1.32, y-0.03, 5.1, 0.7, po)
		}
		sl.shape("roundRect", 6.7, topY+0.08, 5.93, availH, shapeOpt{fill: pal.Lt2, line: pal.Border, lineW: 1, radius: 0.14})
		callout := jMap(s["callout"])
		stats := capList(jList(s["stats"]), 3)
		switch {
		case stripMD(jStr(callout["value"])) != "":
			vo := head
			vo.size, vo.bold, vo.color = 48, true, pal.Accent1
			sl.text(stripMD(jStr(callout["value"])), 7.05, topY+0.5, 5.2, 1.1, vo)
			lo := body
			lo.size, lo.bold, lo.color, lo.anchor = 15, true, pal.Dk1, "t"
			sl.text(stripMD(jStr(callout["label"])), 7.05, topY+1.65, 5.2, 0.55, lo)
		case len(stats) > 0:
			for si, raw := range stats {
				st := jMap(raw)
				sy := topY + 0.35 + float64(si)*1.2
				vo := head
				vo.size, vo.bold, vo.color = 30, true, pal.Accent1
				sl.text(stripMD(first(jStr(st["value"]), jStr(raw))), 7.05, sy, 5.2, 0.6, vo)
				lo := body
				lo.size, lo.color = 13, pal.Muted
				sl.text(stripMD(jStr(st["label"])), 7.05, sy+0.6, 5.2, 0.4, lo)
			}
		}
		r.takeaway(sl, takeaway)

	case "quote":
		sl.bg = pal.Lt2
		qo := head
		qo.size, qo.bold, qo.color = 110, true, pal.Accent1
		sl.text("\u201c", 0.9, 0.8, 1.5, 1.5, qo)
		to := head
		to.size, to.italic, to.color = 30, true, pal.Dk1
		sl.text(stripMD(first(jStr(s["quote"]), jStr(s["subtitle"]), jStr(s["title"]))), 1.2, 2.0, 10.9, 2.6, to)
		sl.shape("rect", 1.2, 4.9, 1.4, 0.06, shapeOpt{fill: pal.Accent1})
		ao := body
		ao.size, ao.bold, ao.color = 15, true, pal.Muted
		sl.text(stripMD(first(jStr(s["attribution"]), jStr(s["author"]), jStr(s["eyebrow"]), r.deck.Title)), 1.2, 5.15, 10.5, 0.5, ao)

	case "funnel":
		topY := r.header(sl, s, idx, false)
		items := jList(s["bars"])
		if len(items) == 0 {
			items = jList(s["stats"])
		}
		if len(items) == 0 {
			for bi, b := range bullets {
				pct := math.Max(20, float64(100-bi*18))
				items = append(items, jmap{"label": b, "value": fmt.Sprintf("%d%%", 100-bi*18), "pct": pct})
			}
		}
		items = capList(items, 5)
		availH := 4.4
		if hasTakeaway {
			availH = 3.8
		}
		rowH := availH / math.Max(1, float64(len(items)))
		for bi, raw := range items {
			it := jMap(raw)
			if it == nil {
				it = jmap{"label": jStr(raw)}
			}
			y := topY + 0.14 + float64(bi)*rowH
			pct := jNum(it["pct"])
			if pct == 0 {
				pct = float64(100 - bi*16)
			}
			pct = math.Max(12, math.Min(100, pct))
			lo := body
			lo.size, lo.bold, lo.color = 14, true, pal.Dk1
			sl.text(stripMD(jStr(it["label"])), 0.7, y, 3.3, rowH-0.16, lo)
			sl.shape("roundRect", 4.15, y+0.1, 7.2, rowH-0.34, shapeOpt{fill: pal.Lt2, line: pal.Border, lineW: 0.5, radius: 0.08})
			bar := pal.Accent2
			if bi == 0 {
				bar = pal.Accent1
			}
			sl.shape("roundRect", 4.15, y+0.1, math.Max(0.6, 7.2*(pct/100)), rowH-0.34, shapeOpt{fill: bar, radius: 0.08})
			vo := head
			vo.size, vo.bold, vo.color, vo.align = 16, true, pal.Accent1, "r"
			sl.text(stripMD(first(jStr(it["value"]), fmt.Sprintf("%d%%", int(pct)))), 11.5, y, 1.15, rowH-0.16, vo)
		}
		r.takeaway(sl, takeaway)

	default:
		topY := r.header(sl, s, idx, false)
		if len(bullets) > 0 {
			o := body
			o.size, o.color, o.after = 16, pal.Dk1, 12
			sl.bullets(capStrs(bullets, 6), 0.7, topY+0.15, 11.6, 4.1, o)
		}
		r.takeaway(sl, takeaway)
	}

	if r.footer != "" {
		sl.text(r.footer, footerX, 6.92, 8.0, 0.26, textOpt{font: pptBodyFont, size: 10, color: "94A3B8"})
	}
	sl.notes = stripMD(jStr(s["notes"]))
	return sl
}

// ---------------------------------------------------------------------------
// Package assembly
// ---------------------------------------------------------------------------

const (
	relNS       = `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`
	xmlDecl     = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`
	relTypeBase = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/"
)

func notesSlideXML(text string, num int) string {
	var paras strings.Builder
	for _, ln := range strings.Split(text, "\n") {
		paras.WriteString(`<a:p><a:r><a:rPr lang="en-US" dirty="0"/><a:t>` + xmlEsc(ln) + `</a:t></a:r></a:p>`)
	}
	return xmlDecl + `<p:notes xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main">` +
		`<p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr>` +
		`<p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm></p:grpSpPr>` +
		`<p:sp><p:nvSpPr><p:cNvPr id="2" name="Slide Image Placeholder 1"/><p:cNvSpPr><a:spLocks noGrp="1" noRot="1" noChangeAspect="1"/></p:cNvSpPr><p:nvPr><p:ph type="sldImg"/></p:nvPr></p:nvSpPr><p:spPr/></p:sp>` +
		`<p:sp><p:nvSpPr><p:cNvPr id="3" name="Notes Placeholder 2"/><p:cNvSpPr><a:spLocks noGrp="1"/></p:cNvSpPr><p:nvPr><p:ph type="body" idx="1"/></p:nvPr></p:nvSpPr><p:spPr/>` +
		`<p:txBody><a:bodyPr/><a:lstStyle/>` + paras.String() + `</p:txBody></p:sp>` +
		`<p:sp><p:nvSpPr><p:cNvPr id="4" name="Slide Number Placeholder 3"/><p:cNvSpPr><a:spLocks noGrp="1"/></p:cNvSpPr><p:nvPr><p:ph type="sldNum" sz="quarter" idx="10"/></p:nvPr></p:nvSpPr><p:spPr/>` +
		`<p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:fld id="{F7021451-1387-4CA6-816F-3879F97B5CBC}" type="slidenum"><a:rPr lang="en-US"/><a:t>` + strconv.Itoa(num) + `</a:t></a:fld><a:endParaRPr lang="en-US"/></a:p></p:txBody></p:sp>` +
		`</p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:notes>`
}

// BuildPPTX compiles a SlideDeck JSON or Markdown slide deck into a 16:9 .pptx file.
func BuildPPTX(raw string) ([]byte, error) {
	return BuildPPTXTitled("", raw, BrandTheme{})
}

// BuildPPTXWithBrand compiles a deck into a company-branded 16:9 .pptx file.
func BuildPPTXWithBrand(raw string, brand BrandTheme) ([]byte, error) {
	return BuildPPTXTitled("", raw, brand)
}

// BuildPPTXTitled compiles structured deck JSON (or Markdown slides separated
// by "---") into a native, editable 16:9 .pptx: themed layouts, KPI cards,
// tables, timelines, and real charts backed by an embedded workbook.
// title is used when the deck does not carry its own.
func BuildPPTXTitled(title, raw string, brand BrandTheme) ([]byte, error) {
	deck := parseDeck(raw, title)
	pal, ok := palettes[deck.Theme]
	if !ok {
		pal = palettes["spruce"]
	}
	if brandIsCustom(brand) {
		pal.Name = first(brand.CompanyName, pal.Name)
		pal.Dk2 = cleanHex6(brand.Secondary, pal.Dk2)
		pal.Accent1 = cleanHex6(brand.Primary, pal.Accent1)
		pal.Accent2 = cleanHex6(brand.Accent, pal.Accent2)
	}
	footer := strings.TrimSpace(brand.Footer)
	if footer == "" && brandIsCustom(brand) && brand.CompanyName != "Workspace" {
		footer = strings.TrimSpace(brand.CompanyName)
	}
	r := &deckRenderer{deck: deck, pal: pal, footer: footer}

	type part struct {
		name string
		data []byte
	}
	var parts []part
	add := func(name, content string) { parts = append(parts, part{name, []byte(content)}) }

	var ctOverrides, sldIDs, presRels strings.Builder
	chartN, notesN := 0, 0
	hasNotes := false
	for _, s := range deck.Slides {
		if stripMD(jStr(s["notes"])) != "" {
			hasNotes = true
			break
		}
	}

	for i, s := range deck.Slides {
		idx := i + 1
		sl := r.render(s, i)
		fmt.Fprintf(&ctOverrides, `<Override PartName="/ppt/slides/slide%d.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/>`, idx)
		fmt.Fprintf(&sldIDs, `<p:sldId id="%d" r:id="rId%d"/>`, 255+idx, idx+1)
		fmt.Fprintf(&presRels, `<Relationship Id="rId%d" Type="%sslide" Target="slides/slide%d.xml"/>`, idx+1, relTypeBase, idx)
		add(fmt.Sprintf("ppt/slides/slide%d.xml", idx), sl.xml())

		var rels strings.Builder
		rels.WriteString(xmlDecl + relNS + `<Relationship Id="rId1" Type="` + relTypeBase + `slideLayout" Target="../slideLayouts/slideLayout1.xml"/>`)
		for _, c := range sl.charts {
			chartN++
			fmt.Fprintf(&rels, `<Relationship Id="%s" Type="%schart" Target="../charts/chart%d.xml"/>`, c.rID, relTypeBase, chartN)
			fmt.Fprintf(&ctOverrides, `<Override PartName="/ppt/charts/chart%d.xml" ContentType="application/vnd.openxmlformats-officedocument.drawingml.chart+xml"/>`, chartN)
			add(fmt.Sprintf("ppt/charts/chart%d.xml", chartN), chartXML(c.spec))
			add(fmt.Sprintf("ppt/charts/_rels/chart%d.xml.rels", chartN), xmlDecl+relNS+
				fmt.Sprintf(`<Relationship Id="rId1" Type="%spackage" Target="../embeddings/Microsoft_Excel_Worksheet%d.xlsx"/>`, relTypeBase, chartN)+`</Relationships>`)
			wb, err := chartWorkbook(c.spec)
			if err != nil {
				return nil, err
			}
			parts = append(parts, part{fmt.Sprintf("ppt/embeddings/Microsoft_Excel_Worksheet%d.xlsx", chartN), wb})
		}
		if sl.notes != "" {
			notesN++
			fmt.Fprintf(&rels, `<Relationship Id="rId%d" Type="%snotesSlide" Target="../notesSlides/notesSlide%d.xml"/>`, len(sl.charts)+2, relTypeBase, notesN)
			fmt.Fprintf(&ctOverrides, `<Override PartName="/ppt/notesSlides/notesSlide%d.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.notesSlide+xml"/>`, notesN)
			add(fmt.Sprintf("ppt/notesSlides/notesSlide%d.xml", notesN), notesSlideXML(sl.notes, idx))
			add(fmt.Sprintf("ppt/notesSlides/_rels/notesSlide%d.xml.rels", notesN), xmlDecl+relNS+
				`<Relationship Id="rId1" Type="`+relTypeBase+`notesMaster" Target="../notesMasters/notesMaster1.xml"/>`+
				fmt.Sprintf(`<Relationship Id="rId2" Type="%sslide" Target="../slides/slide%d.xml"/>`, relTypeBase, idx)+`</Relationships>`)
		}
		rels.WriteString(`</Relationships>`)
		add(fmt.Sprintf("ppt/slides/_rels/slide%d.xml.rels", idx), rels.String())
	}

	n := len(deck.Slides)
	next := n + 2
	notesMasterIDs := ""
	if hasNotes {
		fmt.Fprintf(&presRels, `<Relationship Id="rId%d" Type="%snotesMaster" Target="notesMasters/notesMaster1.xml"/>`, next, relTypeBase)
		notesMasterIDs = fmt.Sprintf(`<p:notesMasterIdLst><p:notesMasterId r:id="rId%d"/></p:notesMasterIdLst>`, next)
		next++
		ctOverrides.WriteString(`<Override PartName="/ppt/notesMasters/notesMaster1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.notesMaster+xml"/>`)
		add("ppt/notesMasters/notesMaster1.xml", tplText("notesMaster1.xml"))
		add("ppt/notesMasters/_rels/notesMaster1.xml.rels", xmlDecl+relNS+`<Relationship Id="rId1" Type="`+relTypeBase+`theme" Target="../theme/theme1.xml"/></Relationships>`)
	}
	fmt.Fprintf(&presRels, `<Relationship Id="rId%d" Type="%spresProps" Target="presProps.xml"/>`, next, relTypeBase)
	fmt.Fprintf(&presRels, `<Relationship Id="rId%d" Type="%sviewProps" Target="viewProps.xml"/>`, next+1, relTypeBase)
	fmt.Fprintf(&presRels, `<Relationship Id="rId%d" Type="%stheme" Target="theme/theme1.xml"/>`, next+2, relTypeBase)
	fmt.Fprintf(&presRels, `<Relationship Id="rId%d" Type="%stableStyles" Target="tableStyles.xml"/>`, next+3, relTypeBase)

	theme := strings.NewReplacer(
		"{{name}}", xmlEsc(pal.Name), "{{headFont}}", pptHeadFont, "{{bodyFont}}", pptBodyFont,
		"{{dk1}}", pal.Dk1, "{{lt1}}", pal.Lt1, "{{dk2}}", pal.Dk2, "{{lt2}}", pal.Lt2,
		"{{accent1}}", pal.Accent1, "{{accent2}}", pal.Accent2, "{{accent3}}", pal.Accent3,
		"{{accent4}}", pal.Accent4, "{{accent5}}", pal.Accent5, "{{accent6}}", pal.Accent6,
		"{{hlink}}", pal.Accent1, "{{folHlink}}", pal.Accent2,
	).Replace(tplText("theme1.xml"))

	head := []part{
		{"[Content_Types].xml", []byte(xmlDecl + `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
			`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
			`<Default Extension="xml" ContentType="application/xml"/>` +
			`<Default Extension="xlsx" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"/>` +
			`<Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/>` +
			`<Override PartName="/ppt/slideMasters/slideMaster1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideMaster+xml"/>` +
			`<Override PartName="/ppt/slideLayouts/slideLayout1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideLayout+xml"/>` +
			`<Override PartName="/ppt/theme/theme1.xml" ContentType="application/vnd.openxmlformats-officedocument.theme+xml"/>` +
			`<Override PartName="/ppt/presProps.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presProps+xml"/>` +
			`<Override PartName="/ppt/viewProps.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.viewProps+xml"/>` +
			`<Override PartName="/ppt/tableStyles.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.tableStyles+xml"/>` +
			`<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>` +
			`<Override PartName="/docProps/app.xml" ContentType="application/vnd.openxmlformats-officedocument.extended-properties+xml"/>` +
			ctOverrides.String() + `</Types>`)},
		{"_rels/.rels", []byte(xmlDecl + relNS +
			`<Relationship Id="rId1" Type="` + relTypeBase + `officeDocument" Target="ppt/presentation.xml"/>` +
			`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>` +
			`<Relationship Id="rId3" Type="` + relTypeBase + `extended-properties" Target="docProps/app.xml"/>` +
			`</Relationships>`)},
		{"docProps/core.xml", []byte(xmlDecl + `<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" xmlns:dcmitype="http://purl.org/dc/dcmitype/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">` +
			`<dc:title>` + xmlEsc(deck.Title) + `</dc:title><dc:creator>Chartes</dc:creator><cp:lastModifiedBy>Chartes</cp:lastModifiedBy></cp:coreProperties>`)},
		{"docProps/app.xml", []byte(xmlDecl + `<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties">` +
			`<Application>Chartes</Application><PresentationFormat>Widescreen</PresentationFormat><Slides>` + strconv.Itoa(n) + `</Slides></Properties>`)},
		{"ppt/presentation.xml", []byte(xmlDecl + `<p:presentation xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" saveSubsetFonts="1">` +
			`<p:sldMasterIdLst><p:sldMasterId id="2147483648" r:id="rId1"/></p:sldMasterIdLst>` + notesMasterIDs +
			`<p:sldIdLst>` + sldIDs.String() + `</p:sldIdLst>` +
			`<p:sldSz cx="12192000" cy="6858000"/><p:notesSz cx="6858000" cy="9144000"/></p:presentation>`)},
		{"ppt/_rels/presentation.xml.rels", []byte(xmlDecl + relNS +
			`<Relationship Id="rId1" Type="` + relTypeBase + `slideMaster" Target="slideMasters/slideMaster1.xml"/>` +
			presRels.String() + `</Relationships>`)},
		{"ppt/presProps.xml", []byte(tplText("presProps.xml"))},
		{"ppt/viewProps.xml", []byte(tplText("viewProps.xml"))},
		{"ppt/tableStyles.xml", []byte(tplText("tableStyles.xml"))},
		{"ppt/theme/theme1.xml", []byte(theme)},
		{"ppt/slideMasters/slideMaster1.xml", []byte(tplText("slideMaster1.xml"))},
		{"ppt/slideMasters/_rels/slideMaster1.xml.rels", []byte(xmlDecl + relNS +
			`<Relationship Id="rId1" Type="` + relTypeBase + `slideLayout" Target="../slideLayouts/slideLayout1.xml"/>` +
			`<Relationship Id="rId2" Type="` + relTypeBase + `theme" Target="../theme/theme1.xml"/></Relationships>`)},
		{"ppt/slideLayouts/slideLayout1.xml", []byte(tplText("slideLayout1.xml"))},
		{"ppt/slideLayouts/_rels/slideLayout1.xml.rels", []byte(xmlDecl + relNS +
			`<Relationship Id="rId1" Type="` + relTypeBase + `slideMaster" Target="../slideMasters/slideMaster1.xml"/></Relationships>`)},
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, p := range append(head, parts...) {
		w, err := zw.Create(p.name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(p.data); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

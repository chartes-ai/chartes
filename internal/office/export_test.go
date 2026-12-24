package office

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"path"
	"regexp"
	"strings"
	"testing"
)

func unzipParts(t *testing.T, data []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("not a zip: %v", err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open %s: %v", f.Name, err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		if _, dup := out[f.Name]; dup {
			t.Fatalf("duplicate part %s", f.Name)
		}
		out[f.Name] = string(b)
	}
	return out
}

var (
	relRe      = regexp.MustCompile(`<Relationship [^>]*>`)
	attrRe     = regexp.MustCompile(`(\w+)="([^"]*)"`)
	overrideRe = regexp.MustCompile(`<Override PartName="([^"]+)"`)
	defaultRe  = regexp.MustCompile(`<Default Extension="([^"]+)"`)
)

// checkPackage verifies the things Office is strict about: every XML part is
// well formed, every relationship points at a part that exists, and every
// part has a content type.
func checkPackage(t *testing.T, parts map[string]string) {
	t.Helper()
	for name, body := range parts {
		if !strings.HasSuffix(name, ".xml") && !strings.HasSuffix(name, ".rels") {
			continue
		}
		dec := xml.NewDecoder(strings.NewReader(body))
		for {
			if _, err := dec.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("%s is not well-formed XML: %v", name, err)
			}
		}
	}
	for name, body := range parts {
		if !strings.HasSuffix(name, ".rels") {
			continue
		}
		base := path.Dir(path.Dir(name))
		ids := map[string]bool{}
		for _, rel := range relRe.FindAllString(body, -1) {
			attrs := map[string]string{}
			for _, m := range attrRe.FindAllStringSubmatch(rel, -1) {
				attrs[m[1]] = m[2]
			}
			if ids[attrs["Id"]] {
				t.Fatalf("%s: duplicate relationship id %s", name, attrs["Id"])
			}
			ids[attrs["Id"]] = true
			if attrs["TargetMode"] == "External" {
				continue
			}
			target := path.Clean(path.Join(base, attrs["Target"]))
			if _, ok := parts[target]; !ok {
				t.Fatalf("%s: relationship %s points at missing part %s", name, attrs["Id"], target)
			}
		}
	}
	ct := parts["[Content_Types].xml"]
	typed := map[string]bool{}
	for _, m := range overrideRe.FindAllStringSubmatch(ct, -1) {
		typed[strings.TrimPrefix(m[1], "/")] = true
		if _, ok := parts[strings.TrimPrefix(m[1], "/")]; !ok {
			t.Fatalf("content type declared for missing part %s", m[1])
		}
	}
	defaults := map[string]bool{}
	for _, m := range defaultRe.FindAllStringSubmatch(ct, -1) {
		defaults[m[1]] = true
	}
	for name := range parts {
		if name == "[Content_Types].xml" || typed[name] {
			continue
		}
		if ext := strings.TrimPrefix(path.Ext(name), "."); !defaults[ext] {
			t.Fatalf("part %s has no content type", name)
		}
	}
}

// usedRelIDs checks every r:id / r:embed used in a part is declared in its rels.
func checkRelRefs(t *testing.T, parts map[string]string) {
	t.Helper()
	refRe := regexp.MustCompile(`r:id="([^"]+)"`)
	for name, body := range parts {
		if !strings.HasSuffix(name, ".xml") {
			continue
		}
		refs := refRe.FindAllStringSubmatch(body, -1)
		if len(refs) == 0 {
			continue
		}
		rels := parts[path.Join(path.Dir(name), "_rels", path.Base(name)+".rels")]
		for _, m := range refs {
			if !strings.Contains(rels, `Id="`+m[1]+`"`) {
				t.Fatalf("%s uses %s but its rels do not declare it", name, m[1])
			}
		}
	}
}

const fullDeck = `{"theme":"ocean","title":"Q3 Review","slides":[
 {"layout":"cover","eyebrow":"Board update","title":"Q3 Review","subtitle":"Growth & margin","stats":[{"value":"$4.2M","label":"ARR"},{"value":118,"label":"NRR %"}]},
 {"layout":"kpi","title":"Headline numbers","stats":[{"value":"42","label":"New logos","delta":"+3 QoQ"},{"value":"71%","label":"Gross margin"}],"bullets":["Pipeline up"],"takeaway":"On plan"},
 {"layout":"chart","title":"Revenue","chart":{"type":"bar","labels":["Q1","Q2","Q3"],"series":[{"name":"2025","values":[1,2,"3.5"]},{"name":"2026","values":[2,3,5]}]},"callout":{"value":"+48%","label":"YoY"},"bullets":["Enterprise led"]},
 {"layout":"chart","title":"Trend","chart":{"type":"line","labels":["Jan","Feb"],"series":[{"name":"MRR","values":[10,12]}]}},
 {"layout":"chart","title":"Mix","chart":{"type":"doughnut","labels":["SMB","Ent"],"series":[{"name":"Share","values":[40,60]}]}},
 {"layout":"chart","title":"Pie","chart":{"type":"pie","labels":["A","B"],"series":[{"name":"Share","values":[1,3]}]}},
 {"layout":"compare","title":"Options","columns":[{"badge":"Now","title":"Build","items":["Slow","Owned"]},{"title":"Buy","highlight":true,"bullets":["Fast"]}],"takeaway":"Buy"},
 {"layout":"timeline","title":"Plan","steps":[{"step":"Q1","title":"Pilot","detail":"Two customers"},{"step":"Q2","title":"GA"}]},
 {"layout":"grid","title":"Pillars","cards":[{"title":"Speed","body":"Ship weekly"},{"title":"Trust","body":"SOC 2"},{"title":"Scale"}]},
 {"layout":"table","title":"Pricing","table":{"headers":["Plan","Price"],"rows":[["Team","$79"],["Org",249]]}},
 {"layout":"bento","title":"Bento","callout":{"value":"3x"},"cards":[{"title":"Hero","body":"Big"},{"title":"Two","body":"b"},{"title":"Three"}]},
 {"layout":"split","title":"Split","bullets":["One","Two"],"stats":[{"value":"9","label":"Nine"}]},
 {"layout":"quote","quote":"Ship it & learn","attribution":"The team"},
 {"layout":"funnel","title":"Funnel","bars":[{"label":"Leads","value":"1,000","pct":100},{"label":"Won","value":"50","pct":5}]},
 {"title":"Plain content","bullets":["A <b> & c","Second"],"notes":"Speaker note"},
 {"layout":"closing","title":"Next steps","actions":[{"step":"01","title":"Approve budget","owner":"CFO","timing":"Oct"},"Hire two engineers"]}
]}`

func TestBuildPPTXStructuredDeck(t *testing.T) {
	data, err := BuildPPTXTitled("Fallback", fullDeck, BrandTheme{})
	if err != nil {
		t.Fatalf("BuildPPTXTitled: %v", err)
	}
	parts := unzipParts(t, data)
	checkPackage(t, parts)
	checkRelRefs(t, parts)

	for i := 1; i <= 16; i++ {
		if _, ok := parts["ppt/slides/slide"+itoa(i)+".xml"]; !ok {
			t.Fatalf("missing slide %d", i)
		}
	}
	// KPI values, deltas and takeaways must reach the slide.
	kpi := parts["ppt/slides/slide2.xml"]
	for _, want := range []string{">42<", ">New logos<", ">+3 QoQ<", ">71%<", ">On plan<", ">Pipeline up<"} {
		if !strings.Contains(kpi, want) {
			t.Fatalf("kpi slide missing %q", want)
		}
	}
	// Four native charts, each with an embedded workbook.
	for i := 1; i <= 4; i++ {
		n := itoa(i)
		if _, ok := parts["ppt/charts/chart"+n+".xml"]; !ok {
			t.Fatalf("missing chart %d", i)
		}
		if len(parts["ppt/embeddings/Microsoft_Excel_Worksheet"+n+".xlsx"]) < 500 {
			t.Fatalf("chart %d has no embedded workbook", i)
		}
	}
	bar := parts["ppt/charts/chart1.xml"]
	if !strings.Contains(bar, "<c:barChart>") || !strings.Contains(bar, "<c:v>3.5</c:v>") || !strings.Contains(bar, "Sheet1!$C$2:$C$4") {
		t.Fatalf("bar chart missing series data: %s", bar)
	}
	if !strings.Contains(parts["ppt/charts/chart2.xml"], "<c:lineChart>") ||
		!strings.Contains(parts["ppt/charts/chart3.xml"], "<c:doughnutChart>") ||
		!strings.Contains(parts["ppt/charts/chart4.xml"], "<c:pieChart>") {
		t.Fatalf("chart types not honoured")
	}
	if !strings.Contains(parts["ppt/slides/slide3.xml"], "<c:chart ") {
		t.Fatalf("chart slide has no chart frame")
	}
	tbl := parts["ppt/slides/slide10.xml"]
	if strings.Count(tbl, "<a:tr ") != 3 || !strings.Contains(tbl, ">$79<") || !strings.Contains(tbl, ">249<") {
		t.Fatalf("table slide incomplete: %s", tbl)
	}
	if cmp := parts["ppt/slides/slide7.xml"]; !strings.Contains(cmp, ">Slow<") || !strings.Contains(cmp, ">Fast<") {
		t.Fatalf("compare slide missing column items")
	}
	if !strings.Contains(parts["ppt/slides/slide15.xml"], "A &lt;b&gt; &amp; c") {
		t.Fatalf("text not escaped")
	}
	if !strings.Contains(parts["ppt/notesSlides/notesSlide1.xml"], "Speaker note") {
		t.Fatalf("speaker notes missing")
	}
	closing := parts["ppt/slides/slide16.xml"]
	if !strings.Contains(closing, "Approve budget") || !strings.Contains(closing, "Hire two engineers") || !strings.Contains(closing, "CFO") {
		t.Fatalf("closing slide incomplete")
	}
	// Named theme palette reaches the theme part.
	if !strings.Contains(parts["ppt/theme/theme1.xml"], `<a:dk2><a:srgbClr val="064663"/></a:dk2>`) || strings.Contains(parts["ppt/theme/theme1.xml"], "{{") {
		t.Fatalf("theme palette not applied")
	}
}

func TestBuildPPTXMarkdownDeck(t *testing.T) {
	md := "# Launch\nA subtitle\n---\n## Numbers\n- **42%**: margin\n- $3M: ARR\n---\n## Table\n| A | B |\n|---|---|\n| 1 | 2 |\n---\n## Steps\n- 1: Plan - scope it\n- 2: Build\n- 3: Ship\n---\n## Close\n- Do the thing"
	data, err := BuildPPTX(md)
	if err != nil {
		t.Fatalf("BuildPPTX: %v", err)
	}
	parts := unzipParts(t, data)
	checkPackage(t, parts)
	checkRelRefs(t, parts)
	if !strings.Contains(parts["ppt/slides/slide2.xml"], ">42%<") || !strings.Contains(parts["ppt/slides/slide2.xml"], ">margin<") {
		t.Fatalf("markdown KPI bullets not turned into stats: %s", parts["ppt/slides/slide2.xml"])
	}
	if !strings.Contains(parts["ppt/slides/slide3.xml"], "<a:tbl>") {
		t.Fatalf("markdown table not turned into a table")
	}
	if strings.Contains(parts["ppt/slides/slide3.xml"], "---") {
		t.Fatalf("table separator leaked into the slide")
	}
	if _, ok := parts["ppt/notesMasters/notesMaster1.xml"]; ok {
		t.Fatalf("notes master written for a deck without notes")
	}
}

func TestBuildPPTXCompareLeftRight(t *testing.T) {
	data, err := BuildPPTX(`{"slides":[{"title":"Cover"},{"layout":"compare","title":"A long comparison title that would otherwise wrap onto two lines","left":{"title":"Before","items":["Manual"]},"right":{"title":"After","items":["Automatic"]}}]}`)
	if err != nil {
		t.Fatalf("BuildPPTX: %v", err)
	}
	s := unzipParts(t, data)["ppt/slides/slide2.xml"]
	for _, want := range []string{">Before<", ">Manual<", ">After<", ">Automatic<", `sz="2200"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("left/right compare slide missing %q", want)
		}
	}
}

func TestBuildPPTXTolerantOfBadInput(t *testing.T) {
	for _, raw := range []string{
		"", "{", `{"slides":[]}`, `{"slides":[{}]}`, `{"slides":["x", 3, null]}`,
		`{"slides":[{"layout":"chart","chart":{"type":"bar","labels":[],"series":[]}},{"layout":"table","table":{}},{"layout":"kpi"},{"layout":"grid"},{"layout":"timeline"},{"layout":"compare"},{"layout":"funnel"},{"layout":"bento"},{"layout":"split"},{"layout":"quote"},{"layout":"closing"},{"layout":"nope"}]}`,
		`{"slides":[{"layout":"chart","chart":{"type":"pie","labels":["a"],"series":[{"values":[]}]}},{"stats":"oops","bullets":{"a":1},"cards":[1,2],"steps":["a","b"],"columns":["x","y"]}]}`,
	} {
		data, err := BuildPPTX(raw)
		if err != nil {
			t.Fatalf("BuildPPTX(%q): %v", raw, err)
		}
		parts := unzipParts(t, data)
		checkPackage(t, parts)
		checkRelRefs(t, parts)
	}
}

func TestBuildDOCXRichMarkdown(t *testing.T) {
	md := "# Launch Brief\n\n> Ship **now**, see [the plan](https://example.com/p?a=1&b=2).\n\n## Scope\n\nBody with `code` and *emphasis* & <tags>.\n\n1. First\n2. Second\n\nBreak.\n\n1. Restart\n\n- Bullet\n  - Nested\n\n| Plan | Price |\n|:-----|------:|\n| Team | **$79** |\n| Org | $249 |\n\n```\nfunc main() {}\n\tindented\n```\n\n---\n\n#### Deep heading\n"
	data, err := BuildDOCXWithBrand("Ignored", md, BrandTheme{Footer: "Confidential"})
	if err != nil {
		t.Fatalf("BuildDOCXWithBrand: %v", err)
	}
	parts := unzipParts(t, data)
	checkPackage(t, parts)
	checkRelRefs(t, parts)
	doc := parts["word/document.xml"]
	for _, bad := range []string{"|---", "| Plan", "&gt; Ship", "**", "```", "](http"} {
		if strings.Contains(doc, bad) {
			t.Fatalf("raw Markdown %q leaked into the document", bad)
		}
	}
	if strings.Count(doc, "<w:tbl>") != 1 || strings.Count(doc, "<w:tr>") != 3 || !strings.Contains(doc, "<w:tblHeader/>") {
		t.Fatalf("table not built: %s", doc)
	}
	for _, want := range []string{`<w:pStyle w:val="Heading1"/>`, `<w:pStyle w:val="Heading2"/>`, `<w:pStyle w:val="Heading3"/>`,
		`<w:numId w:val="1"/>`, `<w:numId w:val="2"/>`, `<w:numId w:val="3"/>`, `<w:ilvl w:val="1"/>`,
		`<w:hyperlink r:id="rId10"`, `<w:br w:type="page"/>`, "&amp; &lt;tags&gt;", "Consolas", "<w:pBdr><w:left "} {
		if !strings.Contains(doc, want) {
			t.Fatalf("document missing %q", want)
		}
	}
	if strings.Count(doc, `<w:pStyle w:val="Heading1"/>`) != 1 {
		t.Fatalf("title duplicated although the Markdown has its own H1")
	}
	if !strings.Contains(parts["word/_rels/document.xml.rels"], `Target="https://example.com/p?a=1&amp;b=2" TargetMode="External"`) {
		t.Fatalf("hyperlink relationship missing: %s", parts["word/_rels/document.xml.rels"])
	}
	if !strings.Contains(parts["word/footer1.xml"], "Confidential") || !strings.Contains(parts["word/footer1.xml"], " PAGE ") {
		t.Fatalf("footer missing brand text or page number")
	}
	if strings.Count(parts["word/numbering.xml"], "<w:num ") != 3 {
		t.Fatalf("expected a bullet list and two restarted numbered lists: %s", parts["word/numbering.xml"])
	}
	if !strings.Contains(parts["word/styles.xml"], `<w:outlineLvl w:val="0"/>`) {
		t.Fatalf("heading styles lack outline levels")
	}
}

func TestBuildDOCXTitleFallbackAndEmpty(t *testing.T) {
	for _, md := range []string{"", "Just a paragraph.", "| a |\n", "```\nunterminated", "> \n- \n1. "} {
		data, err := BuildDOCX("My Title", md)
		if err != nil {
			t.Fatalf("BuildDOCX(%q): %v", md, err)
		}
		parts := unzipParts(t, data)
		checkPackage(t, parts)
		checkRelRefs(t, parts)
		if !strings.Contains(parts["word/document.xml"], "My Title") {
			t.Fatalf("title not used as the heading for %q", md)
		}
	}
}

func itoa(i int) string {
	if i < 10 {
		return string(rune('0' + i))
	}
	return itoa(i/10) + string(rune('0'+i%10))
}

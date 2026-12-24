package office

import (
	"archive/zip"
	"bytes"
	"fmt"
	"regexp"
	"strings"
)

const (
	docHeadFont = "Georgia"
	docBodyFont = "Calibri"
	docBorder   = "CBD5E1"
	docMuted    = "52525B"
	docText     = "27272A"
	docPageW    = 9360 // US Letter text width in twentieths of a point (6.5in)
)

var (
	docInlineRe  = regexp.MustCompile("(\\*\\*[^*]+\\*\\*|\\*[^*\\s][^*]*\\*|`[^`]+`|\\[[^\\]]+\\]\\([^)\\s]+\\))")
	docLinkRe    = regexp.MustCompile(`^\[([^\]]+)\]\(([^)\s]+)\)$`)
	docNumberRe  = regexp.MustCompile(`^\d+[.)]\s+`)
	docBulletRe  = regexp.MustCompile(`^[-*+]\s+`)
	docHeadingRe = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	docTableSep  = regexp.MustCompile(`^:?-{1,}:?$`)
)

type docRun struct {
	font   string
	size   int // half-points, 0 = inherit
	bold   bool
	italic bool
	color  string
	shade  string
	under  bool
}

func (r docRun) props() string {
	var b strings.Builder
	if r.font != "" {
		f := xmlEsc(r.font)
		fmt.Fprintf(&b, `<w:rFonts w:ascii="%s" w:hAnsi="%s" w:cs="%s"/>`, f, f, f)
	}
	if r.bold {
		b.WriteString(`<w:b/><w:bCs/>`)
	}
	if r.italic {
		b.WriteString(`<w:i/><w:iCs/>`)
	}
	if r.color != "" {
		b.WriteString(`<w:color w:val="` + r.color + `"/>`)
	}
	if r.size > 0 {
		fmt.Fprintf(&b, `<w:sz w:val="%d"/><w:szCs w:val="%d"/>`, r.size, r.size)
	}
	if r.under {
		b.WriteString(`<w:u w:val="single"/>`)
	}
	if r.shade != "" {
		b.WriteString(`<w:shd w:val="clear" w:color="auto" w:fill="` + r.shade + `"/>`)
	}
	if b.Len() == 0 {
		return ""
	}
	return `<w:rPr>` + b.String() + `</w:rPr>`
}

func docRunXML(text string, r docRun) string {
	return `<w:r>` + r.props() + `<w:t xml:space="preserve">` + xmlEsc(text) + `</w:t></w:r>`
}

type docBuilder struct {
	body      strings.Builder
	links     []string // external hyperlink targets, rId = index + linkBase
	numLists  int      // numbered lists started so far
	accent    string
	heading   string
	tableHead string
}

const docLinkBase = 10 // rId10 and up are hyperlinks

// inline converts a line of Markdown into runs: bold, italic, code and links.
func (d *docBuilder) inline(text string, base docRun) string {
	var b strings.Builder
	last := 0
	for _, loc := range docInlineRe.FindAllStringIndex(text, -1) {
		if loc[0] > last {
			b.WriteString(docRunXML(text[last:loc[0]], base))
		}
		tok := text[loc[0]:loc[1]]
		r := base
		switch {
		case strings.HasPrefix(tok, "**"):
			r.bold = true
			b.WriteString(docRunXML(tok[2:len(tok)-2], r))
		case strings.HasPrefix(tok, "`"):
			r.font, r.color, r.shade = "Consolas", d.accent, "F1F5F9"
			if r.size > 2 {
				r.size -= 2
			} else {
				r.size = 20
			}
			b.WriteString(docRunXML(tok[1:len(tok)-1], r))
		case strings.HasPrefix(tok, "["):
			m := docLinkRe.FindStringSubmatch(tok)
			url := ""
			if m != nil {
				url = m[2]
			}
			lower := strings.ToLower(url)
			if m == nil || !(strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "mailto:")) {
				label := tok
				if m != nil {
					label = m[1]
				}
				b.WriteString(docRunXML(label, base))
				break
			}
			d.links = append(d.links, url)
			r.color, r.under = d.accent, true
			fmt.Fprintf(&b, `<w:hyperlink r:id="rId%d" w:history="1">%s</w:hyperlink>`, docLinkBase+len(d.links)-1, docRunXML(m[1], r))
		default:
			r.italic = true
			b.WriteString(docRunXML(tok[1:len(tok)-1], r))
		}
		last = loc[1]
	}
	if last < len(text) {
		b.WriteString(docRunXML(text[last:], base))
	}
	return b.String()
}

func (d *docBuilder) para(pPr, runs string) {
	d.body.WriteString(`<w:p>`)
	if pPr != "" {
		d.body.WriteString(`<w:pPr>` + pPr + `</w:pPr>`)
	}
	d.body.WriteString(runs + `</w:p>`)
}

func (d *docBuilder) headingPara(level int, text string) {
	if level > 3 {
		level = 3
	}
	color := d.heading
	if level == 3 {
		color = d.accent
	}
	d.para(fmt.Sprintf(`<w:pStyle w:val="Heading%d"/>`, level), d.inline(stripHeadingMD(text), docRun{color: color}))
}

func stripHeadingMD(s string) string {
	return strings.TrimSpace(strings.TrimRight(strings.TrimSpace(s), "#"))
}

func splitTableRow(s string) []string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "|")
	s = strings.TrimSuffix(s, "|")
	cells := strings.Split(s, "|")
	for i := range cells {
		cells[i] = strings.TrimSpace(cells[i])
	}
	return cells
}

func (d *docBuilder) table(raw [][]string) {
	var rows [][]string
	for _, r := range raw {
		sep := len(r) > 0
		for _, c := range r {
			if !docTableSep.MatchString(c) {
				sep = false
				break
			}
		}
		if !sep {
			rows = append(rows, r)
		}
	}
	if len(rows) == 0 {
		return
	}
	cols := 0
	for _, r := range rows {
		if len(r) > cols {
			cols = len(r)
		}
	}
	base := docPageW / cols
	widths := make([]int, cols)
	for i := range widths {
		widths[i] = base
	}
	widths[cols-1] = docPageW - base*(cols-1)

	edge := func(tag string) string {
		return fmt.Sprintf(`<w:%s w:val="single" w:sz="4" w:space="0" w:color="%s"/>`, tag, docBorder)
	}
	b := &d.body
	fmt.Fprintf(b, `<w:tbl><w:tblPr><w:tblW w:w="%d" w:type="dxa"/><w:tblBorders>%s%s%s%s%s%s</w:tblBorders><w:tblLayout w:type="fixed"/>`+
		`<w:tblCellMar><w:top w:w="90" w:type="dxa"/><w:left w:w="130" w:type="dxa"/><w:bottom w:w="90" w:type="dxa"/><w:right w:w="130" w:type="dxa"/></w:tblCellMar>`+
		`<w:tblLook w:val="04A0" w:firstRow="1" w:lastRow="0" w:firstColumn="1" w:lastColumn="0" w:noHBand="0" w:noVBand="1"/></w:tblPr><w:tblGrid>`,
		docPageW, edge("top"), edge("left"), edge("bottom"), edge("right"), edge("insideH"), edge("insideV"))
	for _, w := range widths {
		fmt.Fprintf(b, `<w:gridCol w:w="%d"/>`, w)
	}
	b.WriteString(`</w:tblGrid>`)
	for ri, r := range rows {
		b.WriteString(`<w:tr>`)
		if ri == 0 {
			b.WriteString(`<w:trPr><w:cantSplit/><w:tblHeader/></w:trPr>`)
		} else {
			b.WriteString(`<w:trPr><w:cantSplit/></w:trPr>`)
		}
		for ci := 0; ci < cols; ci++ {
			cell := ""
			if ci < len(r) {
				cell = r[ci]
			}
			fill := ""
			switch {
			case ri == 0:
				fill = d.tableHead
			case ri%2 == 0:
				fill = "F8FAFC"
			}
			fmt.Fprintf(b, `<w:tc><w:tcPr><w:tcW w:w="%d" w:type="dxa"/>`, widths[ci])
			if fill != "" {
				b.WriteString(`<w:shd w:val="clear" w:color="auto" w:fill="` + fill + `"/>`)
			}
			b.WriteString(`<w:vAlign w:val="center"/></w:tcPr><w:p><w:pPr><w:spacing w:before="0" w:after="0"/></w:pPr>`)
			if ri == 0 {
				b.WriteString(docRunXML(stripMD(cell), docRun{bold: true, color: "FFFFFF", size: 20}))
			} else {
				b.WriteString(d.inline(cell, docRun{size: 20}))
			}
			b.WriteString(`</w:p></w:tc>`)
		}
		b.WriteString(`</w:tr>`)
	}
	b.WriteString(`</w:tbl>`)
	d.para(`<w:spacing w:before="0" w:after="140"/>`, "")
}

func (d *docBuilder) code(lines []string) {
	if len(lines) == 0 {
		return
	}
	edge := func(tag string) string {
		return fmt.Sprintf(`<w:%s w:val="single" w:sz="4" w:space="6" w:color="%s"/>`, tag, docBorder)
	}
	var runs strings.Builder
	r := docRun{font: "Consolas", size: 19, color: "141615"}
	for i, ln := range lines {
		runs.WriteString(`<w:r>` + r.props())
		if i > 0 {
			runs.WriteString(`<w:br/>`)
		}
		runs.WriteString(`<w:t xml:space="preserve">` + xmlEsc(ln) + `</w:t></w:r>`)
	}
	d.para(`<w:keepLines/><w:pBdr>`+edge("top")+edge("left")+edge("bottom")+edge("right")+`</w:pBdr>`+
		`<w:shd w:val="clear" w:color="auto" w:fill="F4F4F5"/><w:spacing w:before="100" w:after="140" w:line="240" w:lineRule="auto"/><w:ind w:left="220" w:right="220"/>`, runs.String())
}

// BuildDOCX compiles Markdown text into a .docx Word document.
func BuildDOCX(title, markdown string) ([]byte, error) {
	return BuildDOCXWithBrand(title, markdown, BrandTheme{})
}

// BuildDOCXWithBrand compiles Markdown into a styled US Letter Word document:
// navigable heading styles, real numbered and bulleted lists, bordered tables
// with a header row, callouts, code blocks, links, a running header and a
// page-numbered footer.
func BuildDOCXWithBrand(title, markdown string, brand BrandTheme) ([]byte, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		title = "Document"
	}
	d := &docBuilder{accent: cleanHex6(brand.Primary, "1E6F5C"), heading: "141615", tableHead: "18181B"}
	if brandIsCustom(brand) {
		d.heading = cleanHex6(brand.Primary, d.heading)
		d.tableHead = cleanHex6(brand.Secondary, d.tableHead)
	}

	lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	hasH1 := false
	for _, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "# ") {
			hasH1 = true
			break
		}
	}
	if !hasH1 {
		d.headingPara(1, title)
	}

	var tableBuf [][]string
	var codeBuf []string
	inCode := false
	prevNumbered := false
	numID := 0
	flushTable := func() {
		if len(tableBuf) > 0 {
			d.table(tableBuf)
			tableBuf = nil
		}
	}

	for _, rawLine := range lines {
		s := strings.TrimSpace(rawLine)
		if strings.HasPrefix(s, "```") || strings.HasPrefix(s, "~~~") {
			flushTable()
			if inCode {
				d.code(codeBuf)
				codeBuf = nil
			}
			inCode = !inCode
			prevNumbered = false
			continue
		}
		if inCode {
			codeBuf = append(codeBuf, strings.ReplaceAll(rawLine, "\t", "    "))
			continue
		}
		if strings.HasPrefix(s, "|") && strings.HasSuffix(s, "|") && len(s) > 1 {
			tableBuf = append(tableBuf, splitTableRow(s))
			prevNumbered = false
			continue
		}
		flushTable()
		if s == "" {
			continue
		}
		numbered := false
		switch {
		case s == "---" || s == "***" || s == "___":
			d.para("", `<w:r><w:br w:type="page"/></w:r>`)
		case docHeadingRe.MatchString(s):
			m := docHeadingRe.FindStringSubmatch(s)
			d.headingPara(len(m[1]), m[2])
		case strings.HasPrefix(s, ">"):
			text := strings.TrimSpace(strings.TrimPrefix(s, ">"))
			if text == "" {
				break
			}
			d.para(`<w:pBdr><w:left w:val="single" w:sz="18" w:space="10" w:color="`+d.accent+`"/></w:pBdr>`+
				`<w:shd w:val="clear" w:color="auto" w:fill="F4F6F5"/><w:spacing w:before="110" w:after="140"/><w:ind w:left="320" w:right="160"/>`,
				d.inline(text, docRun{italic: true, color: docMuted}))
		case docNumberRe.MatchString(s):
			numbered = true
			if !prevNumbered {
				d.numLists++
				numID = d.numLists + 1 // numId 1 is the bullet list
			}
			d.para(fmt.Sprintf(`<w:pStyle w:val="ListParagraph"/><w:numPr><w:ilvl w:val="0"/><w:numId w:val="%d"/></w:numPr>`, numID),
				d.inline(docNumberRe.ReplaceAllString(s, ""), docRun{}))
		case docBulletRe.MatchString(s):
			level := 0
			if indent := len(rawLine) - len(strings.TrimLeft(rawLine, " \t")); indent >= 2 {
				level = 1
			}
			d.para(fmt.Sprintf(`<w:pStyle w:val="ListParagraph"/><w:numPr><w:ilvl w:val="%d"/><w:numId w:val="1"/></w:numPr>`, level),
				d.inline(docBulletRe.ReplaceAllString(s, ""), docRun{}))
			numbered = prevNumbered && level == 1 // a nested bullet does not end the numbered list
		default:
			d.para("", d.inline(s, docRun{}))
		}
		prevNumbered = numbered
	}
	flushTable()
	if inCode {
		d.code(codeBuf)
	}

	const wNS = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`
	small := docRun{size: 18, color: "71717A"}

	document := xmlDecl + `<w:document ` + wNS + `><w:body>` + d.body.String() +
		`<w:sectPr><w:headerReference w:type="default" r:id="rId3"/><w:footerReference w:type="default" r:id="rId4"/>` +
		`<w:pgSz w:w="12240" w:h="15840"/><w:pgMar w:top="1440" w:right="1440" w:bottom="1440" w:left="1440" w:header="708" w:footer="708" w:gutter="0"/></w:sectPr>` +
		`</w:body></w:document>`

	header := xmlDecl + `<w:hdr ` + wNS + `><w:p><w:pPr><w:spacing w:after="0"/><w:jc w:val="right"/></w:pPr>` + docRunXML(title, small) + `</w:p></w:hdr>`

	var foot strings.Builder
	if f := strings.TrimSpace(brand.Footer); f != "" {
		foot.WriteString(docRunXML(f+"  \u00b7  ", small))
	}
	foot.WriteString(docRunXML("Page ", small) +
		`<w:r>` + small.props() + `<w:fldChar w:fldCharType="begin"/></w:r>` +
		`<w:r>` + small.props() + `<w:instrText xml:space="preserve"> PAGE </w:instrText></w:r>` +
		`<w:r>` + small.props() + `<w:fldChar w:fldCharType="separate"/></w:r>` +
		docRunXML("1", small) +
		`<w:r>` + small.props() + `<w:fldChar w:fldCharType="end"/></w:r>`)
	footer := xmlDecl + `<w:ftr ` + wNS + `><w:p><w:pPr><w:spacing w:after="0"/><w:jc w:val="center"/></w:pPr>` + foot.String() + `</w:p></w:ftr>`

	headStyle := func(id, name string, level int, font string, size int, color string, before, after int) string {
		return fmt.Sprintf(`<w:style w:type="paragraph" w:styleId="%s"><w:name w:val="%s"/><w:basedOn w:val="Normal"/><w:next w:val="Normal"/><w:uiPriority w:val="9"/><w:qFormat/>`+
			`<w:pPr><w:keepNext/><w:keepLines/><w:spacing w:before="%d" w:after="%d" w:line="240" w:lineRule="auto"/><w:outlineLvl w:val="%d"/></w:pPr>`+
			`<w:rPr><w:rFonts w:ascii="%s" w:hAnsi="%s" w:cs="%s"/><w:b/><w:bCs/><w:color w:val="%s"/><w:sz w:val="%d"/><w:szCs w:val="%d"/></w:rPr></w:style>`,
			id, name, before, after, level, font, font, font, color, size, size)
	}
	styles := xmlDecl + `<w:styles ` + wNS + `>` +
		`<w:docDefaults><w:rPrDefault><w:rPr><w:rFonts w:ascii="` + docBodyFont + `" w:hAnsi="` + docBodyFont + `" w:eastAsia="` + docBodyFont + `" w:cs="` + docBodyFont + `"/>` +
		`<w:color w:val="` + docText + `"/><w:sz w:val="22"/><w:szCs w:val="22"/><w:lang w:val="en-US"/></w:rPr></w:rPrDefault>` +
		`<w:pPrDefault><w:pPr><w:spacing w:after="130" w:line="276" w:lineRule="auto"/></w:pPr></w:pPrDefault></w:docDefaults>` +
		`<w:style w:type="paragraph" w:default="1" w:styleId="Normal"><w:name w:val="Normal"/><w:qFormat/></w:style>` +
		headStyle("Heading1", "heading 1", 0, docHeadFont, 40, d.heading, 160, 140) +
		headStyle("Heading2", "heading 2", 1, docHeadFont, 28, d.heading, 260, 110) +
		headStyle("Heading3", "heading 3", 2, docBodyFont, 24, d.accent, 180, 80) +
		`<w:style w:type="paragraph" w:styleId="ListParagraph"><w:name w:val="List Paragraph"/><w:basedOn w:val="Normal"/><w:uiPriority w:val="34"/><w:qFormat/>` +
		`<w:pPr><w:spacing w:after="70"/></w:pPr></w:style>` +
		`</w:styles>`

	var numbering strings.Builder
	numbering.WriteString(xmlDecl + `<w:numbering ` + wNS + `>` +
		`<w:abstractNum w:abstractNumId="0"><w:multiLevelType w:val="hybridMultilevel"/>` +
		`<w:lvl w:ilvl="0"><w:start w:val="1"/><w:numFmt w:val="bullet"/><w:lvlText w:val="&#x2022;"/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="600" w:hanging="280"/></w:pPr><w:rPr><w:rFonts w:ascii="Calibri" w:hAnsi="Calibri" w:hint="default"/></w:rPr></w:lvl>` +
		`<w:lvl w:ilvl="1"><w:start w:val="1"/><w:numFmt w:val="bullet"/><w:lvlText w:val="&#x2013;"/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="1080" w:hanging="280"/></w:pPr><w:rPr><w:rFonts w:ascii="Calibri" w:hAnsi="Calibri" w:hint="default"/></w:rPr></w:lvl>` +
		`</w:abstractNum>` +
		`<w:abstractNum w:abstractNumId="1"><w:multiLevelType w:val="hybridMultilevel"/>` +
		`<w:lvl w:ilvl="0"><w:start w:val="1"/><w:numFmt w:val="decimal"/><w:lvlText w:val="%1."/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="600" w:hanging="280"/></w:pPr></w:lvl>` +
		`</w:abstractNum>` +
		`<w:num w:numId="1"><w:abstractNumId w:val="0"/></w:num>`)
	for i := 0; i < d.numLists; i++ {
		fmt.Fprintf(&numbering, `<w:num w:numId="%d"><w:abstractNumId w:val="1"/><w:lvlOverride w:ilvl="0"><w:startOverride w:val="1"/></w:lvlOverride></w:num>`, i+2)
	}
	numbering.WriteString(`</w:numbering>`)

	settings := xmlDecl + `<w:settings ` + wNS + `><w:compat><w:compatSetting w:name="compatibilityMode" w:uri="http://schemas.microsoft.com/office/word" w:val="15"/></w:compat></w:settings>`

	var docRels strings.Builder
	docRels.WriteString(xmlDecl + relNS +
		`<Relationship Id="rId1" Type="` + relTypeBase + `styles" Target="styles.xml"/>` +
		`<Relationship Id="rId2" Type="` + relTypeBase + `numbering" Target="numbering.xml"/>` +
		`<Relationship Id="rId3" Type="` + relTypeBase + `header" Target="header1.xml"/>` +
		`<Relationship Id="rId4" Type="` + relTypeBase + `footer" Target="footer1.xml"/>` +
		`<Relationship Id="rId5" Type="` + relTypeBase + `settings" Target="settings.xml"/>`)
	for i, url := range d.links {
		fmt.Fprintf(&docRels, `<Relationship Id="rId%d" Type="%shyperlink" Target="%s" TargetMode="External"/>`, docLinkBase+i, relTypeBase, xmlEsc(url))
	}
	docRels.WriteString(`</Relationships>`)

	const wml = "application/vnd.openxmlformats-officedocument.wordprocessingml."
	files := [][2]string{
		{"[Content_Types].xml", xmlDecl + `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
			`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
			`<Default Extension="xml" ContentType="application/xml"/>` +
			`<Override PartName="/word/document.xml" ContentType="` + wml + `document.main+xml"/>` +
			`<Override PartName="/word/styles.xml" ContentType="` + wml + `styles+xml"/>` +
			`<Override PartName="/word/numbering.xml" ContentType="` + wml + `numbering+xml"/>` +
			`<Override PartName="/word/settings.xml" ContentType="` + wml + `settings+xml"/>` +
			`<Override PartName="/word/header1.xml" ContentType="` + wml + `header+xml"/>` +
			`<Override PartName="/word/footer1.xml" ContentType="` + wml + `footer+xml"/>` +
			`<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>` +
			`</Types>`},
		{"_rels/.rels", xmlDecl + relNS +
			`<Relationship Id="rId1" Type="` + relTypeBase + `officeDocument" Target="word/document.xml"/>` +
			`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>` +
			`</Relationships>`},
		{"docProps/core.xml", xmlDecl + `<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" xmlns:dcmitype="http://purl.org/dc/dcmitype/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">` +
			`<dc:title>` + xmlEsc(title) + `</dc:title><dc:creator>Chartes</dc:creator><cp:lastModifiedBy>Chartes</cp:lastModifiedBy></cp:coreProperties>`},
		{"word/document.xml", document},
		{"word/_rels/document.xml.rels", docRels.String()},
		{"word/styles.xml", styles},
		{"word/numbering.xml", numbering.String()},
		{"word/settings.xml", settings},
		{"word/header1.xml", header},
		{"word/footer1.xml", footer},
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		if err := writeZipFile(zw, f[0], f[1]); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

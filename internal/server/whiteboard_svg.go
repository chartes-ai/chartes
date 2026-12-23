package server

import (
	"encoding/json"
	"fmt"
	"html"
	"math"
	"strings"
)

type wbZone struct {
	ID    string  `json:"id"`
	Title string  `json:"title"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	W     float64 `json:"w"`
	H     float64 `json:"h"`
	Color string  `json:"color"`
}

type wbNode struct {
	ID    string  `json:"id"`
	Kind  string  `json:"kind"` // sticky | card | kpi | text | shape
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	W     float64 `json:"w"`
	H     float64 `json:"h"`
	Color string  `json:"color"`
	Title string  `json:"title"`
	Text  string  `json:"text"`
	Tag   string  `json:"tag"`
	Owner string  `json:"owner"`
	Due   string  `json:"due"`
	Votes int     `json:"votes"`
}

type wbEdge struct {
	ID    string `json:"id"`
	From  string `json:"from"`
	To    string `json:"to"`
	Label string `json:"label"`
	Style string `json:"style"` // solid | dashed
}

type wbStroke struct {
	ID     string      `json:"id"`
	Color  string      `json:"color"`
	Width  float64     `json:"width"`
	Points [][]float64 `json:"points"`
}

type wbBoard struct {
	Title   string     `json:"title"`
	Zones   []wbZone   `json:"zones"`
	Nodes   []wbNode   `json:"nodes"`
	Edges   []wbEdge   `json:"edges"`
	Strokes []wbStroke `json:"strokes"`
}

func wbColorPalette(name string) (bg, border, ink string) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "amber", "yellow":
		return "#3B2E12", "#D97706", "#FEF3C7"
	case "spruce", "green", "emerald":
		return "#132E27", "#34B395", "#ECFDF5"
	case "ocean", "blue":
		return "#15253E", "#3B82F6", "#EFF6FF"
	case "rose", "red", "pink":
		return "#3A1923", "#F43F5E", "#FFE4E6"
	case "violet", "purple":
		return "#251B3E", "#8B5CF6", "#F5F3FF"
	default:
		return "#1C1C20", "#52525B", "#F4F4F5"
	}
}

func wbColorPaletteThemed(name string, light bool) (bg, border, ink string) {
	if light {
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "amber", "yellow", "orange":
			return "#FEF3C7", "#D97706", "#78350F"
		case "spruce", "green", "teal":
			return "#E6F4F0", "#1E6F5C", "#132A24"
		case "ocean", "blue":
			return "#EFF6FF", "#2563EB", "#1E3A8A"
		case "rose", "red", "pink":
			return "#FFF1F2", "#E11D48", "#881337"
		case "violet", "purple":
			return "#F5F3FF", "#7C3AED", "#4C1D95"
		default:
			return "#FFFFFF", "#D4D4D8", "#18181B"
		}
	}
	return wbColorPalette(name)
}

func renderWhiteboardSVG(fallbackTitle, raw string) []byte {
	return renderWhiteboardSVGThemed(fallbackTitle, raw, false)
}

func renderWhiteboardSVGThemed(fallbackTitle, raw string, light bool) []byte {
	var b wbBoard
	_ = json.Unmarshal([]byte(raw), &b)
	minX, minY := 1e9, 1e9
	maxX, maxY := -1e9, -1e9
	grow := func(x, y, w, h float64) {
		if x < minX {
			minX = x
		}
		if y < minY {
			minY = y
		}
		if x+w > maxX {
			maxX = x + w
		}
		if y+h > maxY {
			maxY = y + h
		}
	}
	for _, z := range b.Zones {
		w, h := z.W, z.H
		if w <= 0 {
			w = 340
		}
		if h <= 0 {
			h = 360
		}
		grow(z.X, z.Y, w, h)
	}
	nodeByID := map[string]wbNode{}
	for i := range b.Nodes {
		if b.Nodes[i].W <= 0 {
			b.Nodes[i].W = 220
		}
		if b.Nodes[i].H <= 0 {
			b.Nodes[i].H = 120
		}
		nodeByID[b.Nodes[i].ID] = b.Nodes[i]
		grow(b.Nodes[i].X, b.Nodes[i].Y, b.Nodes[i].W, b.Nodes[i].H)
	}
	if minX > maxX {
		minX, minY, maxX, maxY = 0, 0, 1200, 720
	}
	pad := 60.0
	vbX, vbY := math.Floor(minX-pad), math.Floor(minY-pad)
	vbW, vbH := math.Ceil((maxX-minX)+pad*2), math.Ceil((maxY-minY)+pad*2)

	canvasFill := "#0E0E10"
	zoneFill := "#161619"
	edgeBg := "#18181B"
	edgeBr := "#3F3F46"
	edgeInk := "#E4E4E7"
	bodyInk := "#D4D4D8"
	metaInk := "#A1A1AA"
	if light {
		canvasFill = "#F7F7F5"
		zoneFill = "#FFFFFF"
		edgeBg = "#FFFFFF"
		edgeBr = "#D4D4D8"
		edgeInk = "#18181B"
		bodyInk = "#3F3F46"
		metaInk = "#71717A"
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="%.0f %.0f %.0f %.0f" width="%.0f" height="%.0f">`, vbX, vbY, vbW, vbH, vbW, vbH)
	sb.WriteString(`<defs><marker id="wbArr" markerWidth="10" markerHeight="10" refX="8" refY="3.5" orient="auto"><polygon points="0 0, 9 3.5, 0 7" fill="#71717A"/></marker></defs>`)
	fmt.Fprintf(&sb, `<rect x="%.0f" y="%.0f" width="%.0f" height="%.0f" fill="%s"/>`, vbX, vbY, vbW, vbH, canvasFill)

	for _, z := range b.Zones {
		_, br, ink := wbColorPaletteThemed(z.Color, light)
		w, h := z.W, z.H
		if w <= 0 {
			w = 340
		}
		if h <= 0 {
			h = 360
		}
		fmt.Fprintf(&sb, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="14" fill="%s" fill-opacity="0.82" stroke="%s" stroke-width="1.5" stroke-dasharray="6 5"/>`, z.X, z.Y, w, h, zoneFill, br)
		fmt.Fprintf(&sb, `<text x="%.1f" y="%.1f" fill="%s" font-family="Inter,sans-serif" font-size="13" font-weight="700" letter-spacing="0.06em">%s</text>`, z.X+16, z.Y+28, ink, html.EscapeString(strings.ToUpper(z.Title)))
	}

	for _, e := range b.Edges {
		n1, ok1 := nodeByID[e.From]
		n2, ok2 := nodeByID[e.To]
		if !ok1 || !ok2 {
			continue
		}
		x1, y1 := n1.X+n1.W/2, n1.Y+n1.H/2
		x2, y2 := n2.X+n2.W/2, n2.Y+n2.H/2
		mx, my := (x1+x2)/2, (y1+y2)/2
		dash := ""
		if e.Style == "dashed" {
			dash = ` stroke-dasharray="6 4"`
		}
		fmt.Fprintf(&sb, `<path d="M%.1f %.1f Q%.1f %.1f %.1f %.1f" fill="none" stroke="#71717A" stroke-width="2"%s marker-end="url(#wbArr)"/>`, x1, y1, mx, y1, x2, y2, dash)
		if e.Label != "" {
			fmt.Fprintf(&sb, `<rect x="%.1f" y="%.1f" width="%.1f" height="22" rx="6" fill="%s" stroke="%s"/>`, mx-42, my-11, float64(len(e.Label)*7+16), edgeBg, edgeBr)
			fmt.Fprintf(&sb, `<text x="%.1f" y="%.1f" fill="%s" font-family="Inter,sans-serif" font-size="11">%s</text>`, mx-34, my+4, edgeInk, html.EscapeString(e.Label))
		}
	}

	for _, n := range b.Nodes {
		bg, br, ink := wbColorPaletteThemed(n.Color, light)
		fmt.Fprintf(&sb, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="12" fill="%s" stroke="%s" stroke-width="1.6"/>`, n.X, n.Y, n.W, n.H, bg, br)
		if n.Title != "" {
			fmt.Fprintf(&sb, `<text x="%.1f" y="%.1f" fill="%s" font-family="Inter,sans-serif" font-size="14" font-weight="600">%s</text>`, n.X+14, n.Y+28, ink, html.EscapeString(n.Title))
		}
		if n.Text != "" {
			txt := n.Text
			if len(txt) > 68 {
				txt = txt[:68] + "…"
			}
			fmt.Fprintf(&sb, `<text x="%.1f" y="%.1f" fill="%s" font-family="Inter,sans-serif" font-size="12">%s</text>`, n.X+14, n.Y+52, bodyInk, html.EscapeString(txt))
		}
		meta := []string{}
		if n.Owner != "" {
			meta = append(meta, "@"+strings.TrimPrefix(n.Owner, "@"))
		}
		if n.Due != "" {
			meta = append(meta, n.Due)
		}
		if n.Tag != "" {
			meta = append(meta, n.Tag)
		}
		if len(meta) > 0 {
			fmt.Fprintf(&sb, `<text x="%.1f" y="%.1f" fill="%s" font-family="Inter,sans-serif" font-size="11">%s</text>`, n.X+14, n.Y+n.H-14, metaInk, html.EscapeString(strings.Join(meta, " · ")))
		}
	}

	for _, st := range b.Strokes {
		if len(st.Points) < 2 {
			continue
		}
		var pts []string
		for _, pt := range st.Points {
			if len(pt) >= 2 {
				pts = append(pts, fmt.Sprintf("%.1f,%.1f", pt[0], pt[1]))
			}
		}
		col := st.Color
		if col == "" {
			col = "#34B395"
		}
		w := st.Width
		if w <= 0 {
			w = 3
		}
		fmt.Fprintf(&sb, `<polyline fill="none" stroke="%s" stroke-width="%.1f" stroke-linecap="round" stroke-linejoin="round" points="%s"/>`, html.EscapeString(col), w, strings.Join(pts, " "))
	}

	sb.WriteString(`</svg>`)
	return []byte(sb.String())
}

// renderWhiteboardCSV exports a whiteboard as a Miro / Lucidspark / Excel compatible CSV table
// mapping each card/sticky to its enclosing zone along with owner, due date, tag, and votes.
func renderWhiteboardCSV(raw string) []byte {
	var b wbBoard
	_ = json.Unmarshal([]byte(raw), &b)
	csvEsc := func(s string) string {
		s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", " "), "\n", " ")
		if strings.ContainsAny(s, `,"`) {
			return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
		}
		return s
	}
	zoneFor := func(n wbNode) string {
		cx, cy := n.X+n.W/2, n.Y+n.H/2
		for _, z := range b.Zones {
			w, h := z.W, z.H
			if w <= 0 {
				w = 340
			}
			if h <= 0 {
				h = 360
			}
			if cx >= z.X && cx <= z.X+w && cy >= z.Y && cy <= z.Y+h {
				return z.Title
			}
		}
		return ""
	}
	var sb strings.Builder
	sb.WriteString("Zone,Type,Title,Body,Owner,Due Date,Tag,Color,Votes\n")
	for _, n := range b.Nodes {
		if n.W <= 0 {
			n.W = 220
		}
		if n.H <= 0 {
			n.H = 120
		}
		kind := n.Kind
		if kind == "" {
			kind = "sticky"
		}
		fmt.Fprintf(&sb, "%s,%s,%s,%s,%s,%s,%s,%s,%d\n",
			csvEsc(zoneFor(n)),
			csvEsc(kind),
			csvEsc(n.Title),
			csvEsc(n.Text),
			csvEsc(n.Owner),
			csvEsc(n.Due),
			csvEsc(n.Tag),
			csvEsc(n.Color),
			n.Votes,
		)
	}
	return []byte(sb.String())
}

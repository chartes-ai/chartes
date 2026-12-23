package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// BrandExtractionResult summarizes auto-detected brand assets so users can review before saving.
type BrandExtractionResult struct {
	BrandKit       BrandKit `json:"brand_kit"`
	Source         string   `json:"source"`
	DetectedColors []string `json:"detected_colors,omitempty"`
	DetectedFonts  []string `json:"detected_fonts,omitempty"`
	Notes          []string `json:"notes,omitempty"`
}

func isDisallowedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	// Block CGNAT 100.64.0.0/10 (Tailscale/shared carrier space) from arbitrary public URL fetches
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
		return true
	}
	return false
}

func newSafeBrandHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: 6 * time.Second, KeepAlive: 15 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil || len(ips) == 0 {
				return nil, fmt.Errorf("could not resolve host %q", host)
			}
			for _, ip := range ips {
				if isDisallowedIP(ip.IP) {
					return nil, fmt.Errorf("blocked private/internal address for %q", host)
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
		TLSHandshakeTimeout: 6 * time.Second,
	}
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return fmt.Errorf("unsupported redirect scheme")
			}
			return nil
		},
	}
}

func (s *Server) brandHTTP() *http.Client {
	if s.brandClient != nil {
		return s.brandClient
	}
	return newSafeBrandHTTPClient()
}

func (s *Server) fetchURLBytes(ctx context.Context, rawURL string, maxBytes int64) ([]byte, string, *url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; ChartesBrandKit/1.0)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/css,application/json,image/*,*/*;q=0.8")
	resp, err := s.brandHTTP().Do(req)
	if err != nil {
		return nil, "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, "", resp.Request.URL, fmt.Errorf("HTTP %d from %s", resp.StatusCode, rawURL)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	if err != nil {
		return nil, "", resp.Request.URL, err
	}
	return b, resp.Header.Get("Content-Type"), resp.Request.URL, nil
}

var (
	reTitleTag    = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reMetaTag     = regexp.MustCompile(`(?is)<meta\s+[^>]+>`)
	reLinkTag     = regexp.MustCompile(`(?is)<link\s+[^>]+>`)
	reStyleBlock  = regexp.MustCompile(`(?is)<style[^>]*>(.*?)</style>`)
	reAttrPair    = regexp.MustCompile(`(?i)([a-z0-9:_-]+)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))`)
	reCSSVarColor = regexp.MustCompile(`(?i)--([a-z0-9_-]*(?:brand|primary|accent|secondary|theme|color)[a-z0-9_-]*)\s*:\s*(#[0-9a-f]{3,6})\b`)
	reAnyHex      = regexp.MustCompile(`#([0-9a-fA-F]{6}|[0-9a-fA-F]{3})\b`)
	reGFontFam    = regexp.MustCompile(`(?i)family=([A-Za-z0-9+_-]+)`)
	reFontFamily  = regexp.MustCompile(`(?i)font-family\s*:\s*([^;}{]+)`)
	reRGBColor    = regexp.MustCompile(`(?i)rgb\(\s*(\d{1,3})\s*,\s*(\d{1,3})\s*,\s*(\d{1,3})\s*\)`)
)

func parseHTMLAttrs(tag string) map[string]string {
	out := map[string]string{}
	for _, m := range reAttrPair.FindAllStringSubmatch(tag, -1) {
		val := m[2]
		if val == "" {
			val = m[3]
		}
		if val == "" {
			val = m[4]
		}
		out[strings.ToLower(m[1])] = html.UnescapeString(strings.TrimSpace(val))
	}
	return out
}

func expandHex(h string) string {
	h = strings.ToUpper(strings.TrimPrefix(strings.TrimSpace(h), "#"))
	if len(h) == 3 {
		h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
	}
	if len(h) != 6 {
		return ""
	}
	for _, r := range h {
		if !((r >= '0' && r <= '9') || (r >= 'A' && r <= 'F')) {
			return ""
		}
	}
	return "#" + h
}

func hexToRGB(h string) (uint8, uint8, uint8, bool) {
	h = strings.TrimPrefix(expandHex(h), "#")
	if len(h) != 6 {
		return 0, 0, 0, false
	}
	var r, g, b uint8
	if _, err := fmt.Sscanf(h, "%02X%02X%02X", &r, &g, &b); err != nil {
		return 0, 0, 0, false
	}
	return r, g, b, true
}

func rgbToHSL(r, g, b uint8) (h, s, l float64) {
	rf, gf, bf := float64(r)/255, float64(g)/255, float64(b)/255
	mx := math.Max(rf, math.Max(gf, bf))
	mn := math.Min(rf, math.Min(gf, bf))
	l = (mx + mn) / 2
	if mx == mn {
		return 0, 0, l
	}
	d := mx - mn
	if l > 0.5 {
		s = d / (2 - mx - mn)
	} else {
		s = d / (mx + mn)
	}
	switch mx {
	case rf:
		h = (gf - bf) / d
		if gf < bf {
			h += 6
		}
	case gf:
		h = (bf-rf)/d + 2
	default:
		h = (rf-gf)/d + 4
	}
	h *= 60
	return h, s, l
}

func colorDist(a, b string) float64 {
	r1, g1, b1, ok1 := hexToRGB(a)
	r2, g2, b2, ok2 := hexToRGB(b)
	if !ok1 || !ok2 {
		return 0
	}
	dr, dg, db := float64(r1)-float64(r2), float64(g1)-float64(g2), float64(b1)-float64(b2)
	return math.Sqrt(dr*dr + dg*dg + db*db)
}

func darkenHex(hex string, factor float64) string {
	r, g, b, ok := hexToRGB(hex)
	if !ok {
		return "#132A24"
	}
	return fmt.Sprintf("#%02X%02X%02X",
		uint8(math.Max(10, float64(r)*factor)),
		uint8(math.Max(12, float64(g)*factor)),
		uint8(math.Max(16, float64(b)*factor)),
	)
}

func lightenHex(hex string, mix float64) string {
	r, g, b, ok := hexToRGB(hex)
	if !ok {
		return "#34B395"
	}
	return fmt.Sprintf("#%02X%02X%02X",
		uint8(float64(r)+(255-float64(r))*mix),
		uint8(float64(g)+(255-float64(g))*mix),
		uint8(float64(b)+(255-float64(b))*mix),
	)
}

// pickBrandPalette selects distinct primary, secondary (dark cover), accent, and 4 chart colors
// from a weighted map of extracted hex colors.
func pickBrandPalette(weights map[string]int, priority []string) (primary, secondary, accent string, charts, detected []string) {
	type cand struct {
		hex string
		w   int
		s   float64
		l   float64
	}
	var cands []cand
	for _, p := range priority {
		if h := expandHex(p); h != "" {
			weights[h] += 500
		}
	}
	for raw, w := range weights {
		h := expandHex(raw)
		if h == "" {
			continue
		}
		r, g, b, ok := hexToRGB(h)
		if !ok {
			continue
		}
		_, sat, lum := rgbToHSL(r, g, b)
		cands = append(cands, cand{hex: h, w: w, s: sat, l: lum})
	}
	sort.Slice(cands, func(i, j int) bool {
		score := func(c cand) float64 {
			// Favor vibrant brand colors over pure grays/whites/blacks
			vib := 1.0
			if c.s < 0.14 || c.l > 0.93 || c.l < 0.06 {
				vib = 0.08
			} else if c.s > 0.35 && c.l >= 0.18 && c.l <= 0.72 {
				vib = 3.0
			}
			return float64(c.w) * vib
		}
		return score(cands[i]) > score(cands[j])
	})

	dedup := func(list []cand, maxN int, minDist float64, pred func(cand) bool) []string {
		var out []string
		for _, c := range list {
			if pred != nil && !pred(c) {
				continue
			}
			near := false
			for _, ex := range out {
				if colorDist(c.hex, ex) < minDist {
					near = true
					break
				}
			}
			if !near {
				out = append(out, c.hex)
				if len(out) >= maxN {
					break
				}
			}
		}
		return out
	}

	vibrant := dedup(cands, 6, 48, func(c cand) bool { return c.s >= 0.16 && c.l >= 0.12 && c.l <= 0.80 })
	darks := dedup(cands, 3, 30, func(c cand) bool { return c.l >= 0.05 && c.l <= 0.28 })
	detected = dedup(cands, 8, 36, func(c cand) bool { return c.l >= 0.04 && c.l <= 0.94 })

	if len(vibrant) > 0 {
		primary = vibrant[0]
	} else if len(detected) > 0 {
		primary = detected[0]
	} else {
		primary = "#1E6F5C"
	}

	if len(darks) > 0 {
		secondary = darks[0]
	} else {
		secondary = darkenHex(primary, 0.35)
	}

	if len(vibrant) > 1 {
		accent = vibrant[1]
	} else {
		accent = lightenHex(primary, 0.25)
	}

	charts = append(charts, primary)
	if len(vibrant) > 1 {
		for _, h := range vibrant[1:] {
			if len(charts) >= 4 {
				break
			}
			charts = append(charts, h)
		}
	}
	fallbacks := []string{accent, "#2563EB", "#D97706", "#059669"}
	for _, fb := range fallbacks {
		if len(charts) >= 4 {
			break
		}
		dup := false
		for _, ex := range charts {
			if colorDist(ex, fb) < 42 {
				dup = true
				break
			}
		}
		if !dup {
			charts = append(charts, fb)
		}
	}
	return primary, secondary, accent, charts, detected
}

func cleanFontToken(raw string) string {
	skip := map[string]bool{
		"sans-serif": true, "serif": true, "monospace": true, "system-ui": true,
		"-apple-system": true, "blinkmacsystemfont": true, "inherit": true, "initial": true,
		"ui-sans-serif": true, "ui-serif": true, "ui-monospace": true, "arial": true,
		"helvetica": true, "helvetica neue": true, "segoe ui": true, "apple color emoji": true,
	}
	for _, part := range strings.Split(raw, ",") {
		f := strings.Trim(strings.TrimSpace(part), `"'`)
		if f == "" || strings.HasPrefix(f, "var(") || len(f) > 36 {
			continue
		}
		if skip[strings.ToLower(f)] {
			continue
		}
		return f
	}
	return ""
}

func scanColorsInto(text string, weights map[string]int, priority *[]string) {
	for _, m := range reCSSVarColor.FindAllStringSubmatch(text, 80) {
		if h := expandHex(m[2]); h != "" {
			weights[h] += 180
			if strings.Contains(strings.ToLower(m[1]), "primary") || strings.Contains(strings.ToLower(m[1]), "brand") {
				*priority = append(*priority, h)
			}
		}
	}
	for _, m := range reAnyHex.FindAllStringSubmatch(text, 600) {
		if h := expandHex(m[0]); h != "" {
			weights[h] += 3
		}
	}
	for _, m := range reRGBColor.FindAllStringSubmatch(text, 120) {
		var r, g, b int
		_, _ = fmt.Sscanf(m[1]+","+m[2]+","+m[3], "%d,%d,%d", &r, &g, &b)
		if r >= 0 && r <= 255 && g >= 0 && g <= 255 && b >= 0 && b <= 255 {
			weights[fmt.Sprintf("#%02X%02X%02X", r, g, b)] += 2
		}
	}
}

func scanFonts(text string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(f string) {
		f = strings.TrimSpace(strings.ReplaceAll(f, "+", " "))
		if f == "" || seen[strings.ToLower(f)] {
			return
		}
		seen[strings.ToLower(f)] = true
		out = append(out, f)
	}
	for _, m := range reGFontFam.FindAllStringSubmatch(text, 20) {
		add(strings.Split(m[1], ":")[0])
	}
	for _, m := range reFontFamily.FindAllStringSubmatch(text, 40) {
		if f := cleanFontToken(m[1]); f != "" {
			add(f)
		}
	}
	// Also scan for common brand guide font mentions in plain text / markdown
	known := []string{"Newsreader", "Inter", "Plus Jakarta Sans", "DM Sans", "Poppins", "Montserrat", "Roboto", "Lato", "Playfair Display", "IBM Plex Sans", "Space Grotesk", "Manrope", "Source Sans 3", "Merriweather", "Georgia", "Calibri"}
	low := strings.ToLower(text)
	for _, kf := range known {
		if strings.Contains(low, strings.ToLower(kf)) {
			add(kf)
		}
	}
	return out
}

func resolveRelative(base *url.URL, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasPrefix(ref, "data:") {
		return ref
	}
	u, err := url.Parse(ref)
	if err != nil {
		return ""
	}
	return base.ResolveReference(u).String()
}

// ExtractBrandFromWebsite fetches a public website (SSRF-safe) and extracts its Brand Kit.
func (s *Server) ExtractBrandFromWebsite(ctx context.Context, rawURL string) (BrandExtractionResult, error) {
	uStr := strings.TrimSpace(rawURL)
	if uStr == "" {
		return BrandExtractionResult{}, fmt.Errorf("website URL is required")
	}
	if !strings.HasPrefix(strings.ToLower(uStr), "http://") && !strings.HasPrefix(strings.ToLower(uStr), "https://") {
		uStr = "https://" + uStr
	}
	parsed, err := url.Parse(uStr)
	if err != nil || parsed.Host == "" {
		return BrandExtractionResult{}, fmt.Errorf("invalid website URL %q", rawURL)
	}
	body, _, finalURL, err := s.fetchURLBytes(ctx, parsed.String(), 2<<20)
	if err != nil {
		return BrandExtractionResult{}, err
	}
	if finalURL == nil {
		finalURL = parsed
	}
	doc := string(body)

	var (
		companyName string
		tagline     string
		manifestURL string
		cssURLs     []string
		iconURLs    []string
		priority    []string
		notes       []string
	)
	weights := map[string]int{}

	if m := reTitleTag.FindStringSubmatch(doc); len(m) == 2 {
		t := strings.TrimSpace(html.UnescapeString(m[1]))
		for _, sep := range []string{" | ", " — ", " – ", " - ", " : "} {
			if idx := strings.Index(t, sep); idx > 1 && idx < 42 {
				t = strings.TrimSpace(t[:idx])
				break
			}
		}
		companyName = t
	}

	for _, tag := range reMetaTag.FindAllString(doc, 120) {
		a := parseHTMLAttrs(tag)
		name := strings.ToLower(a["name"])
		prop := strings.ToLower(a["property"])
		content := strings.TrimSpace(a["content"])
		if content == "" {
			continue
		}
		switch {
		case prop == "og:site_name" || name == "application-name":
			companyName = content
		case (name == "description" || prop == "og:description") && tagline == "":
			if len(content) > 140 {
				content = content[:137] + "..."
			}
			tagline = content
		case name == "theme-color" || name == "msapplication-tilecolor":
			if h := expandHex(content); h != "" {
				priority = append(priority, h)
				notes = append(notes, "theme-color "+h)
			}
		case prop == "og:image":
			iconURLs = append(iconURLs, resolveRelative(finalURL, content))
		}
	}

	for _, tag := range reLinkTag.FindAllString(doc, 120) {
		a := parseHTMLAttrs(tag)
		rel := strings.ToLower(a["rel"])
		href := strings.TrimSpace(a["href"])
		if href == "" {
			continue
		}
		abs := resolveRelative(finalURL, href)
		switch {
		case strings.Contains(rel, "manifest"):
			manifestURL = abs
		case strings.Contains(rel, "apple-touch-icon") || (strings.Contains(rel, "icon") && !strings.Contains(rel, "mask")):
			// Prioritize SVG and apple-touch-icon first
			if strings.Contains(strings.ToLower(href), ".svg") || strings.Contains(rel, "apple-touch-icon") {
				iconURLs = append([]string{abs}, iconURLs...)
			} else {
				iconURLs = append(iconURLs, abs)
			}
		case strings.Contains(rel, "stylesheet"):
			if strings.Contains(abs, "fonts.googleapis.com") {
				// scanned by scanFonts directly from doc
				continue
			}
			if (strings.HasPrefix(abs, "https://") || strings.HasPrefix(abs, "http://")) && len(cssURLs) < 3 {
				cssURLs = append(cssURLs, abs)
			}
		}
	}

	// Scan inline <style> blocks
	var cssCorpus strings.Builder
	cssCorpus.WriteString(doc)
	for _, m := range reStyleBlock.FindAllStringSubmatch(doc, 24) {
		scanColorsInto(m[1], weights, &priority)
		cssCorpus.WriteString("\n")
		cssCorpus.WriteString(m[1])
	}

	// Fetch web manifest if present
	if manifestURL != "" {
		if mb, _, _, err := s.fetchURLBytes(ctx, manifestURL, 256<<10); err == nil {
			var mf struct {
				Name            string `json:"name"`
				ShortName       string `json:"short_name"`
				ThemeColor      string `json:"theme_color"`
				BackgroundColor string `json:"background_color"`
				Icons           []struct {
					Src string `json:"src"`
				} `json:"icons"`
			}
			if json.Unmarshal(mb, &mf) == nil {
				if mf.ShortName != "" {
					companyName = mf.ShortName
				} else if mf.Name != "" && companyName == "" {
					companyName = mf.Name
				}
				if h := expandHex(mf.ThemeColor); h != "" {
					priority = append([]string{h}, priority...)
				}
				if h := expandHex(mf.BackgroundColor); h != "" {
					weights[h] += 120
				}
				for _, ic := range mf.Icons {
					if ic.Src != "" {
						iconURLs = append([]string{resolveRelative(finalURL, ic.Src)}, iconURLs...)
					}
				}
			}
		}
	}

	// Fetch up to 2 same-origin stylesheets for richer brand palette & font detection
	for _, cu := range cssURLs {
		if cb, _, _, err := s.fetchURLBytes(ctx, cu, 512<<10); err == nil {
			cs := string(cb)
			scanColorsInto(cs, weights, &priority)
			cssCorpus.WriteString("\n")
			cssCorpus.WriteString(cs)
		}
	}

	// Fallback company name from domain
	if companyName == "" {
		host := strings.TrimPrefix(strings.ToLower(finalURL.Hostname()), "www.")
		parts := strings.Split(host, ".")
		if len(parts) > 0 && parts[0] != "" {
			companyName = strings.ToUpper(parts[0][:1]) + parts[0][1:]
		}
	}

	// Fetch best logo/icon and embed as data URL (and extract its dominant colors if CSS was sparse!)
	iconURLs = append(iconURLs, resolveRelative(finalURL, "/favicon.ico"))
	var logoDataURL string
	for _, iu := range iconURLs {
		if iu == "" {
			continue
		}
		if strings.HasPrefix(iu, "data:image/") && len(iu) <= 240_000 {
			logoDataURL = iu
			break
		}
		ib, ct, _, err := s.fetchURLBytes(ctx, iu, 220<<10)
		if err != nil || len(ib) < 32 {
			continue
		}
		ctLow := strings.ToLower(ct)
		if strings.Contains(ctLow, "svg") || strings.Contains(strings.ToLower(iu), ".svg") {
			logoDataURL = "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(ib)
			scanColorsInto(string(ib), weights, &priority)
			notes = append(notes, "SVG logo embedded")
			break
		}
		if strings.HasPrefix(ctLow, "image/") && !strings.Contains(ctLow, "icon") {
			mime := strings.Split(ctLow, ";")[0]
			logoDataURL = "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(ib)
			if imgCols := extractImageHexWeights(ib); len(imgCols) > 0 {
				for h, w := range imgCols {
					weights[h] += w * 2
				}
			}
			notes = append(notes, "Logo image embedded")
			break
		}
	}

	primary, secondary, accent, charts, detected := pickBrandPalette(weights, priority)
	fonts := scanFonts(cssCorpus.String())
	hFont, bFont := "Newsreader", "Inter"
	if len(fonts) == 1 {
		hFont, bFont = fonts[0], fonts[0]
	} else if len(fonts) >= 2 {
		hFont, bFont = fonts[0], fonts[1]
	}

	bk := sanitizeBrandKit(BrandKit{
		CompanyName: companyName,
		Tagline:     tagline,
		LogoDataURL: logoDataURL,
		Primary:     primary,
		Secondary:   secondary,
		Accent:      accent,
		ChartColors: charts,
		HeadingFont: hFont,
		BodyFont:    bFont,
		Footer:      fmt.Sprintf("Confidential — %s", companyName),
		Voice:       fmt.Sprintf("On-brand for %s. Clear, executive, source-backed, zero filler.", companyName),
	}, s.org.Brand())

	return BrandExtractionResult{
		BrandKit:       bk,
		Source:         finalURL.String(),
		DetectedColors: detected,
		DetectedFonts:  fonts,
		Notes:          notes,
	}, nil
}

// extractImageHexWeights decodes PNG/JPEG/GIF bytes and quantizes non-transparent pixels into hex color weights.
func extractImageHexWeights(data []byte) map[string]int {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	stepX := int(math.Max(1, float64(w)/96))
	stepY := int(math.Max(1, float64(h)/96))
	type acc struct {
		rSum, gSum, bSum, count int
	}
	buckets := map[int]*acc{}
	for y := b.Min.Y; y < b.Max.Y; y += stepY {
		for x := b.Min.X; x < b.Max.X; x += stepX {
			r16, g16, b16, a16 := img.At(x, y).RGBA()
			if a16 < 0x8000 {
				continue
			}
			r, g, bl := int(r16>>8), int(g16>>8), int(b16>>8)
			key := ((r >> 4) << 8) | ((g >> 4) << 4) | (bl >> 4)
			bk := buckets[key]
			if bk == nil {
				bk = &acc{}
				buckets[key] = bk
			}
			bk.rSum += r
			bk.gSum += g
			bk.bSum += bl
			bk.count++
		}
	}
	out := map[string]int{}
	for _, bk := range buckets {
		if bk.count < 3 {
			continue
		}
		hex := fmt.Sprintf("#%02X%02X%02X", bk.rSum/bk.count, bk.gSum/bk.count, bk.bSum/bk.count)
		out[hex] += bk.count
	}
	return out
}

// ExtractBrandFromUpload parses an uploaded logo image (PNG/JPG/GIF/SVG) OR brand guidelines file
// (.json/.css/.md/.txt/.html/.pdf) into a BrandExtractionResult.
func (s *Server) ExtractBrandFromUpload(filename, contentType string, data []byte) (BrandExtractionResult, error) {
	if len(data) == 0 {
		return BrandExtractionResult{}, fmt.Errorf("uploaded file is empty")
	}
	if len(data) > 4<<20 {
		return BrandExtractionResult{}, fmt.Errorf("file too large (max 4 MB)")
	}
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	ctLow := strings.ToLower(strings.TrimSpace(contentType))
	base := s.org.Brand()
	weights := map[string]int{}
	var priority []string
	var notes []string
	var fonts []string
	logoDataURL := base.LogoDataURL
	companyName := base.CompanyName
	footer := base.Footer
	voice := base.Voice
	tagline := base.Tagline

	// 1. JSON Brand Kit / Design Tokens file
	if ext == ".json" || strings.Contains(ctLow, "json") {
		var direct BrandKit
		if json.Unmarshal(data, &direct) == nil && (direct.CompanyName != "" || direct.Primary != "" || len(direct.ChartColors) > 0) {
			bk := sanitizeBrandKit(direct, base)
			return BrandExtractionResult{
				BrandKit:       bk,
				Source:         filename,
				DetectedColors: bk.ChartColors,
				Notes:          []string{"Loaded JSON Brand Kit"},
			}, nil
		}
		scanColorsInto(string(data), weights, &priority)
		fonts = scanFonts(string(data))
		notes = append(notes, "Extracted tokens from JSON")
	} else if ext == ".svg" || strings.Contains(ctLow, "svg") {
		// 2. SVG Logo
		if len(data) <= 240_000 {
			logoDataURL = "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(data)
		}
		scanColorsInto(string(data), weights, &priority)
		notes = append(notes, "Embedded SVG logo & extracted vector palette")
	} else if ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".gif" || strings.HasPrefix(ctLow, "image/") {
		// 3. Raster Logo (PNG/JPG/GIF)
		mime := "image/png"
		switch ext {
		case ".jpg", ".jpeg":
			mime = "image/jpeg"
		case ".gif":
			mime = "image/gif"
		default:
			if strings.HasPrefix(ctLow, "image/") {
				mime = strings.Split(ctLow, ";")[0]
			}
		}
		if len(data) <= 240_000 {
			logoDataURL = "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
		}
		for h, w := range extractImageHexWeights(data) {
			weights[h] += w
		}
		notes = append(notes, "Embedded uploaded logo & sampled dominant brand colors")
	} else {
		// 4. Brand Guidelines (.css, .md, .txt, .html, .pdf text extraction)
		txt := string(data)
		scanColorsInto(txt, weights, &priority)
		fonts = scanFonts(txt)
		// Parse optional markdown/text fields like "Company: Acme", "Footer: ...", "Voice: ..."
		for _, ln := range strings.Split(strings.ReplaceAll(txt, "\r\n", "\n"), "\n") {
			t := strings.TrimSpace(ln)
			low := strings.ToLower(t)
			switch {
			case strings.HasPrefix(low, "company:") || strings.HasPrefix(low, "brand:"):
				if v := strings.TrimSpace(t[strings.Index(t, ":")+1:]); v != "" {
					companyName = v
				}
			case strings.HasPrefix(low, "footer:"):
				if v := strings.TrimSpace(t[strings.Index(t, ":")+1:]); v != "" {
					footer = v
				}
			case strings.HasPrefix(low, "voice:") || strings.HasPrefix(low, "tone:"):
				if v := strings.TrimSpace(t[strings.Index(t, ":")+1:]); v != "" {
					voice = v
				}
			case strings.HasPrefix(low, "tagline:"):
				if v := strings.TrimSpace(t[strings.Index(t, ":")+1:]); v != "" {
					tagline = v
				}
			}
		}
		notes = append(notes, fmt.Sprintf("Parsed colors & typography from %s", filepath.Base(filename)))
	}

	primary, secondary, accent, charts, detected := pickBrandPalette(weights, priority)
	if len(weights) == 0 {
		primary, secondary, accent, charts = base.Primary, base.Secondary, base.Accent, base.ChartColors
	}
	hFont, bFont := base.HeadingFont, base.BodyFont
	if len(fonts) == 1 {
		hFont, bFont = fonts[0], fonts[0]
	} else if len(fonts) >= 2 {
		hFont, bFont = fonts[0], fonts[1]
	}
	bk := sanitizeBrandKit(BrandKit{
		CompanyName: companyName,
		Tagline:     tagline,
		LogoDataURL: logoDataURL,
		Primary:     primary,
		Secondary:   secondary,
		Accent:      accent,
		ChartColors: charts,
		HeadingFont: hFont,
		BodyFont:    bFont,
		Footer:      footer,
		Voice:       voice,
	}, base)
	return BrandExtractionResult{
		BrandKit:       bk,
		Source:         filepath.Base(filename),
		DetectedColors: detected,
		DetectedFonts:  fonts,
		Notes:          notes,
	}, nil
}

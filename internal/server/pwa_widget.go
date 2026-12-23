package server

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"html"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"chartes/internal/store"
)

type WidgetKPI struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type WidgetPayload struct {
	OK        bool        `json:"ok"`
	ID        string      `json:"id"`
	Title     string      `json:"title"`
	Type      string      `json:"type"`
	Version   int         `json:"version"`
	Certified bool        `json:"certified"`
	UpdatedAt time.Time   `json:"updated_at"`
	KPIs      []WidgetKPI `json:"kpis"`
	AppURL    string      `json:"app_url"`
	WidgetURL string      `json:"widget_url"`
	LiveURL   string      `json:"live_url"`
}

// handlePWAAndWidget routes:
//   - GET /sw.js
//   - GET /app/{id}
//   - GET /app/{id}/manifest.webmanifest
//   - GET /app/{id}/icon.png
//   - GET /w/{id}
//   - GET /w/{id}/scriptable.js
//   - GET /api/artifacts/{id}/widget
func (s *Server) handlePWAAndWidget(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	path := r.URL.Path

	if path == "/sw.js" {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Service-Worker-Allowed", "/")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write([]byte(serviceWorkerJS))
		return true
	}

	if strings.HasPrefix(path, "/api/artifacts/") && strings.HasSuffix(path, "/widget") {
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/api/artifacts/"), "/widget")
		id = strings.Trim(id, "/")
		a, v, err := s.store.GetVersion(id, 0)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": err.Error()})
			return true
		}
		writeJSON(w, http.StatusOK, s.buildWidgetPayload(a, v))
		return true
	}

	if strings.HasPrefix(path, "/app/") {
		rest := strings.TrimPrefix(path, "/app/")
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		if len(parts) == 0 || parts[0] == "" {
			return false
		}
		id := parts[0]
		a, v, err := s.store.GetVersion(id, 0)
		if err != nil {
			http.NotFound(w, r)
			return true
		}
		if a.Type != store.TypeReact && a.Type != store.TypeHTML {
			if len(parts) == 1 {
				http.Redirect(w, r, "/a/"+a.ID, http.StatusFound)
				return true
			}
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "only interactive apps (react/html) can be installed as standalone apps"})
			return true
		}
		if len(parts) == 2 && parts[1] == "manifest.webmanifest" {
			short := a.Title
			if len(short) > 18 {
				short = strings.TrimSpace(short[:18])
			}
			manifest := map[string]any{
				"id":               "/app/" + a.ID,
				"name":             a.Title,
				"short_name":       short,
				"description":      "Standalone interactive app powered by Portable Workspace",
				"start_url":        "/app/" + a.ID,
				"scope":            "/app/" + a.ID,
				"display":          "standalone",
				"background_color": "#0E0E10",
				"theme_color":      "#0E0E10",
				"icons": []map[string]any{
					{"src": "/app/" + a.ID + "/icon.png?size=192", "sizes": "192x192", "type": "image/png", "purpose": "any"},
					{"src": "/app/" + a.ID + "/icon.png?size=512", "sizes": "512x512", "type": "image/png", "purpose": "any"},
					{"src": "/app/" + a.ID + "/icon.png?size=512&maskable=1", "sizes": "512x512", "type": "image/png", "purpose": "maskable"},
				},
			}
			w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(manifest)
			return true
		}
		if len(parts) == 2 && parts[1] == "icon.png" {
			sz := 192
			if s := r.URL.Query().Get("size"); s == "512" {
				sz = 512
			} else if s == "256" {
				sz = 256
			}
			maskable := r.URL.Query().Get("maskable") == "1"
			pngBytes := renderAppIconPNG(a.Title, sz, maskable)
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			w.Header().Set("Content-Length", strconv.Itoa(len(pngBytes)))
			_, _ = w.Write(pngBytes)
			return true
		}
		if len(parts) == 2 && parts[1] == "icon.ico" {
			icoBytes := renderAppIconICO(a.Title)
			w.Header().Set("Content-Type", "image/x-icon")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			w.Header().Set("Content-Length", strconv.Itoa(len(icoBytes)))
			_, _ = w.Write(icoBytes)
			return true
		}
		if len(parts) == 2 && parts[1] == "icon.icns" {
			icnsBytes := renderAppIconICNS(a.Title)
			w.Header().Set("Content-Type", "image/icns")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			w.Header().Set("Content-Length", strconv.Itoa(len(icnsBytes)))
			_, _ = w.Write(icnsBytes)
			return true
		}
		if len(parts) == 2 && (parts[1] == "desktop-windows.zip" || parts[1] == "desktop-macos.zip") {
			htmlBytes, _, _, err := s.compileExport(r.Context(), a, v, "html")
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
				return true
			}
			var zipBytes []byte
			var fname string
			if parts[1] == "desktop-windows.zip" {
				zipBytes = s.buildWindowsDesktopAppZip(a, htmlBytes)
				fname = a.ID + "-windows-app.zip"
			} else {
				zipBytes = s.buildMacOSDesktopAppZip(a, htmlBytes)
				fname = a.ID + "-macos-app.zip"
			}
			w.Header().Set("Content-Type", "application/zip")
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, fname))
			w.Header().Set("Content-Length", strconv.Itoa(len(zipBytes)))
			_, _ = w.Write(zipBytes)
			return true
		}
		if len(parts) == 1 {
			page := s.renderStandaloneAppHTML(a, v)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Length", strconv.Itoa(len(page)))
			_, _ = w.Write([]byte(page))
			return true
		}
	}

	if strings.HasPrefix(path, "/w/") {
		rest := strings.TrimPrefix(path, "/w/")
		parts := strings.Split(strings.Trim(rest, "/"), "/")
		if len(parts) == 0 || parts[0] == "" {
			return false
		}
		id := parts[0]
		a, v, err := s.store.GetVersion(id, 0)
		if err != nil {
			http.NotFound(w, r)
			return true
		}
		if a.Type != store.TypeReact && a.Type != store.TypeSheet {
			if len(parts) == 1 {
				http.Redirect(w, r, "/a/"+a.ID, http.StatusFound)
				return true
			}
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "widgets are available for interactive apps and spreadsheets"})
			return true
		}
		wp := s.buildWidgetPayload(a, v)
		if len(parts) == 2 && parts[1] == "scriptable.js" {
			js := renderScriptableWidgetJS(wp)
			w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
			w.Header().Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s-widget.js"`, a.ID))
			_, _ = w.Write([]byte(js))
			return true
		}
		if len(parts) == 1 {
			page := renderCompactWidgetHTML(wp)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Length", strconv.Itoa(len(page)))
			_, _ = w.Write([]byte(page))
			return true
		}
	}

	return false
}

func (s *Server) buildWidgetPayload(a *store.Artifact, v store.Version) WidgetPayload {
	return WidgetPayload{
		OK:        true,
		ID:        a.ID,
		Title:     a.Title,
		Type:      string(a.Type),
		Version:   v.Number,
		Certified: v.CertifiedAt != nil,
		UpdatedAt: a.UpdatedAt,
		KPIs:      extractWidgetKPIs(a, v),
		AppURL:    fmt.Sprintf("%s/app/%s", s.publicURL, a.ID),
		WidgetURL: fmt.Sprintf("%s/w/%s", s.publicURL, a.ID),
		LiveURL:   fmt.Sprintf("%s/a/%s", s.publicURL, a.ID),
	}
}

var (
	reHTMLTag     = regexp.MustCompile(`(?i)<html(\s[^>]*)?>`)
	reHTMLClass   = regexp.MustCompile(`class=(["'])`)
	reCurrencyVal = regexp.MustCompile(`[\+\-]?[$€£]\d[\d,]*(?:\.\d+)?[KkMmBb]?`)
	reSlideKPI    = regexp.MustCompile(`^\s*[-*]\s*\*{0,2}([\+\-$€£]?\d[\d.,]*[%xXKkMmBb+]?)\*{0,2}\s*[:—–-]\s*(.+)$`)
	reReactLabel  = regexp.MustCompile(`(?i)(?:label|title)\s*:\s*["']([^"']{3,32})["'][^\}]{0,90}?(?:value|amount|total)\s*:\s*["']([^"']{1,24})["']`)
)

func injectDarkHTMLClass(doc string) string {
	return reHTMLTag.ReplaceAllStringFunc(doc, func(m string) string {
		if strings.Contains(strings.ToLower(m), "class=") {
			if strings.Contains(m, "dark") {
				return m
			}
			return reHTMLClass.ReplaceAllString(m, `class=${1}dark `)
		}
		return strings.Replace(m, "<html", `<html class="dark"`, 1)
	})
}

func extractWidgetKPIs(a *store.Artifact, v store.Version) []WidgetKPI {
	var out []WidgetKPI
	add := func(label, val string) {
		label = strings.TrimSpace(label)
		val = strings.TrimRight(strings.TrimSpace(val), ",.;:")
		if label == "" || val == "" || strings.HasPrefix(val, "=") || len(out) >= 4 {
			return
		}
		for _, ex := range out {
			if strings.EqualFold(ex.Label, label) {
				return
			}
		}
		out = append(out, WidgetKPI{Label: label, Value: val})
	}

	// 1. Calculations preview tables (attached lineage on dashboards)
	for _, c := range a.Calculations {
		if len(c.PreviewRows) >= 2 {
			last := c.PreviewRows[len(c.PreviewRows)-1]
			if len(last) >= 2 {
				add(c.Name, last[len(last)-1])
			}
		}
	}

	// 2. Spreadsheet JSON rows
	if a.Type == store.TypeSheet {
		var wb struct {
			Sheets []struct {
				Name    string  `json:"name"`
				Columns []string `json:"columns"`
				Rows    [][]any `json:"rows"`
			} `json:"sheets"`
		}
		if json.Unmarshal([]byte(v.Content), &wb) == nil {
			for _, sh := range wb.Sheets {
				add(sh.Name, fmt.Sprintf("%d rows", len(sh.Rows)))
			}
		}
	}

	// 3. Slide KPI bullets
	if a.Type == store.TypeSlides {
		for _, ln := range strings.Split(v.Content, "\n") {
			if m := reSlideKPI.FindStringSubmatch(ln); len(m) == 3 {
				add(strings.ReplaceAll(m[2], "**", ""), m[1])
			}
		}
	}

	// 4. React dashboard KPI objects or formatted dollar literals
	if a.Type == store.TypeReact {
		for _, m := range reReactLabel.FindAllStringSubmatch(v.Content, 8) {
			add(m[1], m[2])
		}
		if len(out) < 2 {
			// Scan for currency figures near uppercase headings in JSX
			lines := strings.Split(v.Content, "\n")
			for i, ln := range lines {
				if val := reCurrencyVal.FindString(ln); val != "" && len(val) >= 3 && !strings.Contains(ln, "fmt") {
					lbl := "Metric"
					for back := 1; back <= 3 && i-back >= 0; back++ {
						cand := strings.TrimSpace(regexp.MustCompile(`<[^>]+>`).ReplaceAllString(lines[i-back], ""))
						if len(cand) >= 4 && len(cand) <= 32 && !strings.ContainsAny(cand, "{}();=") {
							lbl = cand
							break
						}
					}
					add(lbl, val)
				}
			}
		}
	}

	if len(out) == 0 {
		out = append(out,
			WidgetKPI{Label: "Version", Value: fmt.Sprintf("v%d", v.Number)},
			WidgetKPI{Label: "Status", Value: func() string {
				if v.CertifiedAt != nil {
					return "Certified"
				}
				return "Live"
			}()},
		)
	}
	return out
}

func (s *Server) renderStandaloneAppHTML(a *store.Artifact, v store.Version) string {
	title := html.EscapeString(a.Title)
	id := html.EscapeString(a.ID)
	inner := v.CompiledHTML
	if inner == "" && a.Type == store.TypeHTML {
		inner = v.Content
	}
	// If React/HTML has a compiled single-file bundle, run it full-bleed inside the PWA shell;
	// otherwise embed /embed/{id} so Sheets/Docs/Slides also work as standalone installed apps!
	var bodyStage string
	if inner != "" {
		// Inject dark class by default + WCAG contrast guard so light-only apps never render dark-on-dark
		darkInner := injectDarkHTMLClass(inner)
		if !strings.Contains(darkInner, `id="chartes-cguard"`) {
			if idx := strings.Index(strings.ToLower(darkInner), "</head>"); idx >= 0 {
				darkInner = darkInner[:idx] + contrastGuardSnippet + darkInner[idx:]
			} else {
				darkInner = contrastGuardSnippet + darkInner
			}
		}
		bodyStage = fmt.Sprintf(`<iframe id="appframe" class="frame" sandbox="allow-scripts allow-forms allow-downloads" srcdoc="%s"></iframe>`, html.EscapeString(darkInner))
	} else {
		bodyStage = fmt.Sprintf(`<iframe id="appframe" class="frame" src="/embed/%s"></iframe>`, id)
	}
	propsJSON, _ := json.Marshal(a.Properties)

	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1,viewport-fit=cover" />
<title>%s</title>
<meta name="theme-color" content="#0E0E10" />
<meta name="apple-mobile-web-app-capable" content="yes" />
<meta name="apple-mobile-web-app-status-bar-style" content="black-translucent" />
<meta name="apple-mobile-web-app-title" content="%s" />
<link rel="manifest" href="/app/%s/manifest.webmanifest" />
<link rel="icon" type="image/png" href="/app/%s/icon.png?size=192" />
<link rel="apple-touch-icon" href="/app/%s/icon.png?size=192" />
<style>
  *{box-sizing:border-box;margin:0;padding:0}
  html,body{height:100%%;background:#0E0E10;color:#F4F4F5;font-family:-apple-system,BlinkMacSystemFont,"Inter","Segoe UI",sans-serif;overflow:hidden}
  .wrap{display:flex;flex-direction:column;height:100dvh;width:100%%;position:relative}
  .ibar{display:none;align-items:center;justify-content:space-between;gap:12px;padding:8px 14px;background:#151517;border-bottom:1px solid rgba(255,255,255,.09);font-size:12.5px}
  .ibar.show{display:flex}
  .ibar .meta{display:flex;align-items:center;gap:9px;min-width:0}
  .ibar img{width:22px;height:22px;border-radius:6px;flex:none}
  .ibar .t{font-weight:500;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
  .ibar .sub{color:#8A8A93;font-size:12px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
  .ibar .acts{display:flex;align-items:center;gap:6px;flex:none}
  .btn{height:28px;padding:0 11px;border-radius:8px;border:1px solid rgba(255,255,255,.15);background:#1D1D20;color:#F4F4F5;font-size:12px;font-weight:500;cursor:pointer;text-decoration:none;display:inline-flex;align-items:center;gap:5px}
  .btn:hover{background:#27272A}
  .btn.pri{background:#F4F4F5;color:#111113;border-color:#F4F4F5;font-weight:600}
  .btn.pri:hover{background:#E4E4E7}
  .ipop{display:none;position:absolute;top:52px;right:14px;width:360px;max-width:calc(100vw - 28px);background:#1A1A1D;border:1px solid rgba(255,255,255,.14);border-radius:12px;padding:14px 16px;box-shadow:0 18px 44px rgba(0,0,0,.55);z-index:50;font-size:12.5px;line-height:1.5;color:#D4D4D8}
  .ipop.show{display:block}
  .ipop h4{font-size:13px;font-weight:600;color:#F4F4F5;margin-bottom:6px;display:flex;align-items:center;justify-content:space-between}
  .ipop .pacts{display:flex;gap:8px;margin-top:11px;flex-wrap:wrap}
  .ipop .xbtn{background:none;border:0;color:#8A8A93;cursor:pointer;font-size:14px;padding:0 2px}
  .frame{flex:1;width:100%%;height:100%%;border:0;display:block;background:#0E0E10}
  @media(max-width:640px){
    .ibar{padding:7px 10px;gap:8px}
    .ibar .sub,#deskbtn,.ibar a[href^="/w/"],.ibar a[href^="/a/"]{display:none}
    .btn{padding:0 9px;font-size:11.5px;white-space:nowrap}
  }
</style>
</head>
<body>
<div class="wrap">
  <div class="ibar" id="ibar">
    <div class="meta">
      <img src="/app/%s/icon.png?size=192" alt="" />
      <span class="t">%s</span>
      <span class="sub" id="ihint">Ready to add to your desktop</span>
    </div>
    <div class="acts">
      <button class="btn pri" id="ibtn">Install App</button>
      <a class="btn" id="deskbtn" href="/app/%s/desktop-windows.zip" download="%s-windows-app.zip">Save to Desktop</a>
      <a class="btn" href="/export/%s.html" download="%s.html">Save File</a>
      <a class="btn" href="/w/%s" target="_blank">Widget</a>
      <a class="btn" href="/a/%s">Workspace</a>
      <button class="btn" onclick="document.getElementById('ibar').classList.remove('show');document.getElementById('ipop').classList.remove('show')">✕</button>
    </div>
  </div>
  <div class="ipop" id="ipop" role="dialog" aria-label="Install app instructions">
    <h4><span>Install on this device</span><button class="xbtn" onclick="document.getElementById('ipop').classList.remove('show')">✕</button></h4>
    <div id="ipopBody"></div>
    <div class="pacts" id="ipopActs"></div>
  </div>
  %s
</div>
<script>
(function(){
  if ('serviceWorker' in navigator) { navigator.serviceWorker.register('/sw.js', { scope: '/' }).catch(()=>{}); }
  const isStandalone = window.matchMedia('(display-mode: standalone)').matches || window.navigator.standalone === true;
  const bar = document.getElementById('ibar'), btn = document.getElementById('ibtn'), hint = document.getElementById('ihint');
  const pop = document.getElementById('ipop'), popBody = document.getElementById('ipopBody'), popActs = document.getElementById('ipopActs');
  const publicAppURL = %q;
  const appSlug = %q;
  const dlURL = '/export/' + encodeURIComponent(appSlug) + '.html';
  const winZipURL = '/app/' + encodeURIComponent(appSlug) + '/desktop-windows.zip';
  const macZipURL = '/app/' + encodeURIComponent(appSlug) + '/desktop-macos.zip';
  const deskBtn = document.getElementById('deskbtn');
  const isMac = /Mac|Macintosh/.test(navigator.userAgent) && !/iPhone|iPad|iPod/.test(navigator.userAgent);
  if (deskBtn) {
    if (isMac) { deskBtn.href = macZipURL; deskBtn.download = appSlug + '-macos-app.zip'; deskBtn.textContent = 'Save Mac App'; }
    else { deskBtn.href = winZipURL; deskBtn.download = appSlug + '-windows-app.zip'; deskBtn.textContent = 'Save to Desktop'; }
  }
  let deferred = null;
  const isIOS = /iPad|iPhone|iPod/.test(navigator.userAgent);
  const isSafari = /^((?!chrome|android).)*safari/i.test(navigator.userAgent);
  if (!isStandalone) {
    bar.classList.add('show');
    if (!window.isSecureContext) hint.textContent = 'Save to your desktop to launch like a native app';
    else if (isIOS) hint.textContent = 'Tap Share → Add to Home Screen';
    else if (isSafari) hint.textContent = 'Choose File → Add to Dock, or save as a Mac app';
    else hint.textContent = 'Add to your desktop, taskbar, or dock';
  }
  window.addEventListener('beforeinstallprompt', (e) => {
    e.preventDefault(); deferred = e;
    if (!isStandalone) { bar.classList.add('show'); hint.textContent = 'Ready to install on this device'; }
  });
  window.addEventListener('appinstalled', () => {
    deferred = null; pop.classList.remove('show'); hint.textContent = 'Installed on this device';
  });
  btn.onclick = async () => {
    if (deferred) {
      pop.classList.remove('show');
      deferred.prompt();
      try {
        const res = await deferred.userChoice;
        if (res && res.outcome === 'accepted') bar.classList.remove('show');
      } catch {}
      deferred = null;
      return;
    }
    let msg = '';
    let extraBtn = '';
    if (!window.isSecureContext) {
      msg = 'Direct one-click browser install requires a secure link. Click <strong>Save to Desktop</strong> below to add an app icon to your computer right now.';
      if (publicAppURL && publicAppURL.startsWith('https://') && publicAppURL !== location.href) {
        extraBtn = '<a class="btn pri" href="' + publicAppURL + '">Open Secure Link</a>';
      }
    } else if (isIOS) {
      msg = 'On iPhone or iPad: tap <strong>Share (↗)</strong> in Safari, then choose <strong>Add to Home Screen</strong>.';
    } else if (isSafari) {
      msg = 'On Mac Safari: choose <strong>File → Add to Dock…</strong>, or click <strong>Save Mac App</strong> below.';
    } else {
      msg = 'Click the <strong>Install</strong> icon in your browser address bar to add this app to your desktop and taskbar, or click <strong>Save to Desktop</strong> below.';
    }
    popBody.innerHTML = msg;
    popActs.innerHTML = extraBtn
      + '<a class="btn ' + (extraBtn ? '' : 'pri') + '" href="' + (isMac ? macZipURL : winZipURL) + '" download>' + (isMac ? 'Save Mac App' : 'Save to Desktop') + '</a>'
      + '<a class="btn" href="' + dlURL + '" download="' + appSlug + '.html">Save File</a>';
    pop.classList.toggle('show');
  };
  const aid = %q;
  const props = %s;
  const frame = document.getElementById('appframe');
  const syncStyle = () => {
    try {
      frame.contentWindow.postMessage({ type: 'chartes:theme', theme: 'dark' }, '*');
      frame.contentWindow.postMessage({ type: 'chartes:style', style: props }, '*');
    } catch {}
  };
  frame.addEventListener('load', syncStyle);
  window.addEventListener('message', async (ev) => {
    const d = ev.data; if (!d || typeof d !== 'object') return;
    if (d.type === 'chartes:ready') { syncStyle(); return; }
    if (d.type === 'chartes:storage') {
      const reply = (ok, value, error) => ev.source && ev.source.postMessage({ type: 'chartes:storage:res', reqId: d.reqId, ok, value, error }, '*');
      try {
        const base = '/api/artifacts/' + encodeURIComponent(aid) + '/storage';
        const sh = d.shared ? 'true' : 'false';
        let r;
        if (d.op === 'get') r = await fetch(base + '?key=' + encodeURIComponent(d.key || '') + '&shared=' + sh);
        else if (d.op === 'list') r = await fetch(base + '?prefix=' + encodeURIComponent(d.prefix || '') + '&shared=' + sh);
        else if (d.op === 'set') r = await fetch(base, { method: 'POST', headers: {'Content-Type':'application/json'}, body: JSON.stringify({ key: d.key, value: String(d.value ?? ''), shared: !!d.shared }) });
        else if (d.op === 'delete') r = await fetch(base + '?key=' + encodeURIComponent(d.key || '') + '&shared=' + sh, { method: 'DELETE' });
        const j = r ? await r.json() : {};
        reply(!!(r && r.ok), j, j.error);
      } catch (e) { reply(false, null, String(e)); }
      return;
    }
    if (d.type === 'chartes:ai') {
      const reply = (ok, value, error) => ev.source && ev.source.postMessage({ type: 'chartes:ai:res', reqId: d.reqId, ok, value, error }, '*');
      try {
        const r = await fetch('/api/artifacts/' + encodeURIComponent(aid) + '/ai-complete', {
          method: 'POST', headers: {'Content-Type':'application/json'},
          body: JSON.stringify({ prompt: d.prompt || '', system: d.system || '', max_tokens: d.max_tokens || 1200, provider: d.provider || '', json: !!d.json })
        });
        const j = await r.json();
        reply(!!r.ok, j, j.error);
      } catch (e) { reply(false, null, String(e)); }
      return;
    }
    if (d.type === 'chartes:backend') {
      const reply = (ok, value, error) => ev.source && ev.source.postMessage({ type: 'chartes:backend:res', reqId: d.reqId, ok, value, error }, '*');
      try {
        const p = '/' + String(d.path || '/').replace(/^\/+/, '');
        const opts = { method: d.method || 'GET', headers: { 'Content-Type': 'application/json', ...(d.headers || {}) } };
        if (d.body !== undefined && opts.method !== 'GET' && opts.method !== 'HEAD') {
          opts.body = typeof d.body === 'string' ? d.body : JSON.stringify(d.body);
        }
        const r = await fetch('/api/artifacts/' + encodeURIComponent(aid) + '/backend' + p, opts);
        const j = await r.json();
        reply(!!r.ok, j, j.error);
      } catch (e) { reply(false, null, String(e)); }
      return;
    }
    if (d.type === 'chartes:fix-error') {
      window.open('/a/' + encodeURIComponent(aid) + '?fix_error=' + encodeURIComponent(d.error || ''), '_blank');
    }
  });
})();
</script>
</body>
</html>`, title, title, id, id, id, id, title, id, id, id, id, id, id, bodyStage, fmt.Sprintf("%s/app/%s", s.publicURL, a.ID), a.ID, a.ID, string(propsJSON))
}

func renderCompactWidgetHTML(wp WidgetPayload) string {
	var cards strings.Builder
	for _, k := range wp.KPIs {
		fmt.Fprintf(&cards, `<div class="kpi"><div class="kl">%s</div><div class="kv">%s</div></div>`,
			html.EscapeString(k.Label), html.EscapeString(k.Value))
	}
	cert := ""
	if wp.Certified {
		cert = `<span class="cert" title="Certified">✓</span>`
	}
	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<meta http-equiv="refresh" content="300" />
<title>%s — Widget</title>
<style>
  *{box-sizing:border-box;margin:0;padding:0}
  html,body{height:100%%;background:#0E0E10;color:#F4F4F5;font-family:-apple-system,BlinkMacSystemFont,"Inter","Segoe UI",sans-serif;-webkit-font-smoothing:antialiased}
  a.card{display:flex;flex-direction:column;justify-content:space-between;height:100%%;min-height:170px;padding:16px;background:#141416;border:1px solid rgba(255,255,255,.09);border-radius:16px;text-decoration:none;color:inherit;gap:12px}
  a.card:hover{border-color:rgba(255,255,255,.2)}
  .top{display:flex;align-items:center;justify-content:space-between;gap:8px}
  .title{font-size:13.5px;font-weight:600;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
  .cert{color:#22C55E;font-weight:700;font-size:12px;margin-left:5px}
  .ver{font-size:11px;color:#8A8A93;font-family:ui-monospace,monospace;flex:none}
  .grid{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:8px}
  .kpi{background:#1B1B1E;border:1px solid rgba(255,255,255,.07);border-radius:10px;padding:10px 11px}
  .kl{font-size:10.5px;color:#8A8A93;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;margin-bottom:3px}
  .kv{font-size:17px;font-weight:600;font-variant-numeric:tabular-nums;color:#F4F4F5;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
  .foot{display:flex;align-items:center;justify-content:space-between;font-size:11px;color:#71717A}
</style>
</head>
<body>
<a class="card" href="%s">
  <div class="top">
    <div class="title">%s%s</div>
    <div class="ver">v%d</div>
  </div>
  <div class="grid">%s</div>
  <div class="foot">
    <span>Tap to open app</span>
    <span>Updated %s</span>
  </div>
</a>
</body>
</html>`,
		html.EscapeString(wp.Title),
		html.EscapeString(wp.AppURL),
		html.EscapeString(wp.Title), cert,
		wp.Version,
		cards.String(),
		wp.UpdatedAt.UTC().Format("15:04 UTC"),
	)
}

func renderScriptableWidgetJS(wp WidgetPayload) string {
	return fmt.Sprintf(`// iOS Home Screen Widget (Scriptable) — %s
// 1. Install the free "Scriptable" app from the App Store
// 2. Tap + → paste this script → save
// 3. Long-press iPhone Home Screen → + → Scriptable (Medium) → select this script
const API = %q;
const req = new Request(API);
const data = await req.loadJSON();

const w = new ListWidget();
w.url = data.app_url;
w.backgroundColor = new Color("#111113");
w.setPadding(14, 16, 14, 16);

const hdr = w.addStack();
hdr.centerAlignContent();
const title = hdr.addText(data.title || "Workspace");
title.font = Font.semiboldSystemFont(14);
title.textColor = new Color("#F4F4F5");
title.lineLimit = 1;
hdr.addSpacer();
const badge = hdr.addText((data.certified ? "✓ " : "") + "v" + (data.version || 1));
badge.font = Font.mediumMonospacedSystemFont(11);
badge.textColor = data.certified ? new Color("#22C55E") : new Color("#8A8A93");

w.addSpacer(10);
const row = w.addStack();
row.spacing = 10;
for (const k of (data.kpis || []).slice(0, 3)) {
  const box = row.addStack();
  box.layoutVertically();
  box.backgroundColor = new Color("#1B1B1E");
  box.cornerRadius = 10;
  box.setPadding(8, 10, 8, 10);
  const lbl = box.addText(k.label);
  lbl.font = Font.systemFont(10);
  lbl.textColor = new Color("#8A8A93");
  lbl.lineLimit = 1;
  box.addSpacer(3);
  const val = box.addText(k.value);
  val.font = Font.boldSystemFont(15);
  val.textColor = new Color("#F4F4F5");
  val.lineLimit = 1;
}
w.addSpacer();
const foot = w.addText("Tap to launch standalone app");
foot.font = Font.systemFont(10);
foot.textColor = new Color("#71717A");

if (config.runsInWidget) Script.setWidget(w);
else await w.presentMedium();
Script.complete();
`, wp.Title, wp.LiveURL[:strings.Index(wp.LiveURL, "/a/")]+"/api/artifacts/"+wp.ID+"/widget")
}

// renderAppIconPNG draws an anti-aliased rounded-squircle obsidian program icon with a glowing accent glyph.
// When maskable is false, corners outside the squircle are transparent (native Windows/macOS icon look).
func renderAppIconPNG(title string, size int, maskable bool) []byte {
	if size < 64 {
		size = 192
	}
	img := image.NewNRGBA(image.Rect(0, 0, size, size))

	var h uint32
	for _, r := range title {
		h = h*31 + uint32(r)
	}
	palettes := [][2]color.NRGBA{
		{{52, 211, 153, 255}, {16, 110, 88, 255}},   // emerald
		{{96, 165, 250, 255}, {37, 99, 235, 255}},   // ocean blue
		{{251, 146, 60, 255}, {194, 65, 12, 255}},   // amber
		{{45, 212, 191, 255}, {13, 148, 136, 255}},  // teal
	}
	pal := palettes[int(h)%len(palettes)]
	accent, accentDeep := pal[0], pal[1]

	cx, cy := float64(size)/2, float64(size)/2
	pad := float64(size) * 0.06
	if maskable {
		pad = 0
	}
	half := float64(size)/2 - pad
	rad := float64(size) * 0.22
	if maskable {
		rad = 0
	}

	sdfRoundRect := func(px, py, rx, ry, hw, hh, r float64) float64 {
		dx := math.Abs(px-rx) - (hw - r)
		dy := math.Abs(py-ry) - (hh - r)
		ox := math.Max(dx, 0)
		oy := math.Max(dy, 0)
		return math.Hypot(ox, oy) + math.Min(math.Max(dx, dy), 0) - r
	}

	for y := 0; y < size; y++ {
		fy := float64(y) + 0.5
		t := fy / float64(size)
		for x := 0; x < size; x++ {
			fx := float64(x) + 0.5
			d := sdfRoundRect(fx, fy, cx, cy, half, half, rad)
			if d > 1.0 && !maskable {
				continue
			}
			alpha := 1.0
			if !maskable && d > -0.8 {
				alpha = math.Max(0, math.Min(1, 0.5-d))
			}
			// Deep obsidian vertical gradient + subtle top-right accent glow
			glow := math.Exp(-((fx-float64(size)*0.78)*(fx-float64(size)*0.78)+(fy-float64(size)*0.22)*(fy-float64(size)*0.22)) / (float64(size) * float64(size) * 0.28))
			rC := 16.0*(1-t) + 10.0*t + float64(accentDeep.R)*0.34*glow
			gC := 18.0*(1-t) + 11.0*t + float64(accentDeep.G)*0.34*glow
			bC := 22.0*(1-t) + 14.0*t + float64(accentDeep.B)*0.34*glow

			// Subtle crisp inner glass rim
			if !maskable && d > -float64(size)*0.025 && d <= -0.5 {
				rC += 28
				gC += 30
				bC += 36
			}
			clamp := func(v float64) uint8 {
				if v < 0 {
					return 0
				}
				if v > 255 {
					return 255
				}
				return uint8(v)
			}
			img.SetNRGBA(x, y, color.NRGBA{R: clamp(rC), G: clamp(gC), B: clamp(bC), A: uint8(alpha * 255)})
		}
	}

	// Draw 3 rounded vertical telemetry/app bars + crisp status dot
	bars := [][4]float64{
		{0.25, 0.54, 0.13, 0.23},
		{0.435, 0.40, 0.13, 0.37},
		{0.62, 0.25, 0.13, 0.52},
	}
	br := float64(size) * 0.045
	for i, b := range bars {
		bx := (b[0] + b[2]/2) * float64(size)
		by := (b[1] + b[3]/2) * float64(size)
		bw := (b[2] / 2) * float64(size)
		bh := (b[3] / 2) * float64(size)
		for y := int((b[1] - 0.02) * float64(size)); y <= int((b[1]+b[3]+0.02)*float64(size)); y++ {
			if y < 0 || y >= size {
				continue
			}
			for x := int((b[0] - 0.02) * float64(size)); x <= int((b[0]+b[2]+0.02)*float64(size)); x++ {
				if x < 0 || x >= size {
					continue
				}
				d := sdfRoundRect(float64(x)+0.5, float64(y)+0.5, bx, by, bw, bh, br)
				if d <= 0.7 {
					cov := math.Max(0, math.Min(1, 0.7-d))
					var fg color.NRGBA
					if i == 2 {
						fg = accent
					} else if i == 1 {
						fg = color.NRGBA{238, 240, 244, 255}
					} else {
						fg = color.NRGBA{185, 192, 204, 255}
					}
					cur := img.NRGBAAt(x, y)
					blend := func(a, b uint8) uint8 { return uint8(float64(a)*(1-cov) + float64(b)*cov) }
					img.SetNRGBA(x, y, color.NRGBA{R: blend(cur.R, fg.R), G: blend(cur.G, fg.G), B: blend(cur.B, fg.B), A: cur.A})
				}
			}
		}
	}

	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

// renderAppIconICO wraps our 256x256 PNG inside a valid Windows .ico binary (Vista/10/11 native PNG-in-ICO).
func renderAppIconICO(title string) []byte {
	pngBytes := renderAppIconPNG(title, 256, false)
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0)) // reserved
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // type = ICO
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // count = 1
	buf.WriteByte(0)                                       // width 0 = 256px
	buf.WriteByte(0)                                       // height 0 = 256px
	buf.WriteByte(0)                                       // palette
	buf.WriteByte(0)                                       // reserved
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // color planes
	_ = binary.Write(&buf, binary.LittleEndian, uint16(32))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(pngBytes)))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(22)) // header offset
	buf.Write(pngBytes)
	return buf.Bytes()
}

// renderAppIconICNS wraps our 512x512 PNG inside a valid macOS .icns binary (ic09 PNG chunk).
func renderAppIconICNS(title string) []byte {
	pngBytes := renderAppIconPNG(title, 512, false)
	var buf bytes.Buffer
	buf.WriteString("icns")
	_ = binary.Write(&buf, binary.BigEndian, uint32(16+len(pngBytes)))
	buf.WriteString("ic09")
	_ = binary.Write(&buf, binary.BigEndian, uint32(8+len(pngBytes)))
	buf.Write(pngBytes)
	return buf.Bytes()
}

func safeAppDisplayName(title string) string {
	s := strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"/\|?*`, r) || r < 32 {
			return ' '
		}
		return r
	}, strings.TrimSpace(title))
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return "Workspace App"
	}
	if len(s) > 48 {
		s = strings.TrimSpace(s[:48])
	}
	return s
}

func (s *Server) buildWindowsDesktopAppZip(a *store.Artifact, offlineHTML []byte) []byte {
	appName := safeAppDisplayName(a.Title)
	liveURL := fmt.Sprintf("%s/app/%s", s.publicURL, a.ID)
	ico := renderAppIconICO(a.Title)

	launchVBS := fmt.Sprintf(`Set fso = CreateObject("Scripting.FileSystemObject")
Set sh = CreateObject("WScript.Shell")
dir = fso.GetParentFolderName(WScript.ScriptFullName)
target = %q
If Left(target, 4) <> "http" Then target = "file:///" & Replace(dir & "\app.html", "\", "/")
Dim browsers(3)
browsers(0) = sh.ExpandEnvironmentStrings("%%ProgramFiles(x86)%%\Microsoft\Edge\Application\msedge.exe")
browsers(1) = sh.ExpandEnvironmentStrings("%%ProgramFiles%%\Microsoft\Edge\Application\msedge.exe")
browsers(2) = sh.ExpandEnvironmentStrings("%%ProgramFiles%%\Google\Chrome\Application\chrome.exe")
browsers(3) = sh.ExpandEnvironmentStrings("%%LocalAppData%%\Google\Chrome\Application\chrome.exe")
launched = False
For Each b In browsers
  If fso.FileExists(b) Then
    sh.Run """" & b & """ --app=""" & target & """", 1, False
    launched = True
    Exit For
  End If
Next
If Not launched Then sh.Run """" & dir & "\app.html""", 1, False
`, liveURL)

	installVBS := fmt.Sprintf(`Set fso = CreateObject("Scripting.FileSystemObject")
Set sh = CreateObject("WScript.Shell")
srcDir = fso.GetParentFolderName(WScript.ScriptFullName)
appDir = sh.ExpandEnvironmentStrings("%%LocalAppData%%") & "\WorkspaceApps\%s"
If Not fso.FolderExists(sh.ExpandEnvironmentStrings("%%LocalAppData%%") & "\WorkspaceApps") Then
  fso.CreateFolder(sh.ExpandEnvironmentStrings("%%LocalAppData%%") & "\WorkspaceApps")
End If
If Not fso.FolderExists(appDir) Then fso.CreateFolder(appDir)
fso.CopyFile srcDir & "\app.html", appDir & "\app.html", True
fso.CopyFile srcDir & "\app.ico", appDir & "\app.ico", True
fso.CopyFile srcDir & "\Launch App.vbs", appDir & "\Launch App.vbs", True
desk = sh.SpecialFolders("Desktop")
Set lnk = sh.CreateShortcut(desk & "\%s.lnk")
lnk.TargetPath = "wscript.exe"
lnk.Arguments = """" & appDir & "\Launch App.vbs"""
lnk.WorkingDirectory = appDir
lnk.IconLocation = appDir & "\app.ico,0"
lnk.Description = %q
lnk.Save
MsgBox "Desktop icon created for %s!" & vbCrLf & "Look on your Desktop and double-click to launch in a standalone app window.", 64, "Installed"
`, a.ID, appName, appName, appName)

	readme := fmt.Sprintf("%s — Desktop App Pack\r\n\r\n1. Extract this ZIP folder.\r\n2. Double-click 'Install Desktop Icon.vbs' — it copies the app to %%LocalAppData%%\\WorkspaceApps\\%s and puts a real program icon on your Windows Desktop.\r\n3. Double-click the Desktop icon anytime to open %s in its own frameless window.\r\n\r\nYou can also double-click 'app.html' directly for a 100%% offline copy.\r\n", appName, a.ID, appName)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	addFile := func(name string, data []byte) {
		fw, err := zw.Create(name)
		if err == nil {
			_, _ = fw.Write(data)
		}
	}
	folder := a.ID + "/"
	addFile(folder+"app.html", offlineHTML)
	addFile(folder+"app.ico", ico)
	addFile(folder+"Launch App.vbs", []byte(launchVBS))
	addFile(folder+"Install Desktop Icon.vbs", []byte(installVBS))
	addFile(folder+"README.txt", []byte(readme))
	_ = zw.Close()
	return buf.Bytes()
}

func (s *Server) buildMacOSDesktopAppZip(a *store.Artifact, offlineHTML []byte) []byte {
	appName := safeAppDisplayName(a.Title)
	liveURL := fmt.Sprintf("%s/app/%s", s.publicURL, a.ID)
	icns := renderAppIconICNS(a.Title)

	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleExecutable</key><string>launcher</string>
  <key>CFBundleIdentifier</key><string>local.workspace.app.%s</string>
  <key>CFBundleName</key><string>%s</string>
  <key>CFBundleDisplayName</key><string>%s</string>
  <key>CFBundleVersion</key><string>1.0</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleIconFile</key><string>app.icns</string>
</dict>
</plist>
`, a.ID, html.EscapeString(appName), html.EscapeString(appName))

	launcher := fmt.Sprintf(`#!/bin/bash
DIR="$(cd "$(dirname "$0")/../Resources" && pwd)"
URL=%q
if [ -x "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" ]; then
  exec "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" --app="$URL"
elif [ -x "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge" ]; then
  exec "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge" --app="$URL"
else
  exec open "$DIR/app.html"
fi
`, liveURL)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	addFile := func(name string, data []byte, execMode bool) {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		if execMode {
			hdr.SetMode(0o755)
		} else {
			hdr.SetMode(0o644)
		}
		fw, err := zw.CreateHeader(hdr)
		if err == nil {
			_, _ = fw.Write(data)
		}
	}
	root := appName + ".app/Contents/"
	addFile(root+"Info.plist", []byte(plist), false)
	addFile(root+"MacOS/launcher", []byte(launcher), true)
	addFile(root+"Resources/app.html", offlineHTML, false)
	addFile(root+"Resources/app.icns", icns, false)
	_ = zw.Close()
	return buf.Bytes()
}

const contrastGuardSnippet = `<style id="chartes-cguard-css">:root[data-chartes-light-app="1"]{--background:45 26% 97%!important;--foreground:40 6% 12%!important;--card:0 0% 100%!important;--card-foreground:40 6% 12%!important;--popover:0 0% 100%!important;--popover-foreground:40 6% 12%!important;--secondary:42 18% 93%!important;--secondary-foreground:40 6% 15%!important;--muted:42 16% 93%!important;--muted-foreground:36 6% 42%!important;--border:36 12% 88%!important;--input:36 12% 86%!important}:root[data-chartes-dark-app="1"]{--background:40 7% 10%!important;--foreground:42 18% 94%!important;--card:40 7% 13%!important;--card-foreground:42 18% 94%!important;--popover:40 7% 13%!important;--popover-foreground:42 18% 94%!important;--secondary:40 6% 18%!important;--secondary-foreground:42 18% 94%!important;--muted:40 6% 18%!important;--muted-foreground:38 7% 62%!important;--border:38 7% 22%!important;--input:38 7% 24%!important}</style><script id="chartes-cguard">(function(){if(window.__chartesCGuard)return;window.__chartesCGuard=1;function pCol(s){var m=/rgba?\(\s*(\d+)[,\s]+(\d+)[,\s]+(\d+)(?:[,\/\s]+([\d.]+))?/.exec(s||'');if(!m)return null;return[+m[1],+m[2],+m[3],m[4]===undefined?1:+m[4]];}function lum(c){function f(v){v/=255;return v<=0.03928?v/12.92:Math.pow((v+0.055)/1.055,2.4);}return 0.2126*f(c[0])+0.7152*f(c[1])+0.0722*f(c[2]);}function cr(a,b){var l1=lum(a),l2=lum(b);return(Math.max(l1,l2)+0.05)/(Math.min(l1,l2)+0.05);}function effBg(el){var layers=[],n=el;while(n&&n.nodeType===1){var c=pCol(getComputedStyle(n).backgroundColor);if(c&&c[3]>0.02){layers.push(c);if(c[3]>=0.98)break;}n=n.parentElement;}var dark=document.documentElement.classList.contains('dark');var out=dark?[18,18,20,1]:[250,250,250,1];for(var i=layers.length-1;i>=0;i--){var x=layers[i],a=x[3];out=[x[0]*a+out[0]*(1-a),x[1]*a+out[1]*(1-a),x[2]*a+out[2]*(1-a),1];}return out;}var tmr=0;function run(){try{var html=document.documentElement;var root=document.querySelector('#root > *')||document.body.firstElementChild;html.removeAttribute('data-chartes-light-app');html.removeAttribute('data-chartes-dark-app');if(root&&root.nodeType===1){var rc=pCol(getComputedStyle(root).backgroundColor);if(rc&&rc[3]>0.5){var rl=lum(rc),isD=html.classList.contains('dark');if(isD&&rl>0.72)html.setAttribute('data-chartes-light-app','1');else if(!isD&&rl<0.22)html.setAttribute('data-chartes-dark-app','1');}}var fixed=document.querySelectorAll('[data-chartes-cfix]');for(var k=0;k<fixed.length;k++){fixed[k].style.removeProperty('color');fixed[k].removeAttribute('data-chartes-cfix');}var all=document.body.querySelectorAll('h1,h2,h3,h4,h5,h6,p,span,div,td,th,button,a,label,li,strong,small,b');for(var i=0;i<all.length;i++){var el=all[i];var hasTxt=false;for(var j=0;j<el.childNodes.length;j++){if(el.childNodes[j].nodeType===3&&el.childNodes[j].nodeValue.trim()){hasTxt=true;break;}}if(!hasTxt)continue;var cs=getComputedStyle(el);if(cs.visibility==='hidden'||cs.display==='none')continue;var fg=pCol(cs.color);if(!fg||fg[3]<0.2)continue;var bg=effBg(el);if(cr(fg,bg)<4.0){el.style.setProperty('color',lum(bg)<0.36?'#F4F4F5':'#18181B','important');el.setAttribute('data-chartes-cfix','1');}}}catch(_){}}function sched(){clearTimeout(tmr);tmr=setTimeout(run,60);}window.addEventListener('load',function(){run();setTimeout(run,220);});window.addEventListener('message',function(e){if(e&&e.data&&(e.data.type==='chartes:theme'||e.data.type==='chartes:style'))setTimeout(run,40);});if(document.body){new MutationObserver(sched).observe(document.body,{childList:true,subtree:true,attributes:true,attributeFilter:['class','style']});}else{document.addEventListener('DOMContentLoaded',function(){run();new MutationObserver(sched).observe(document.body,{childList:true,subtree:true,attributes:true,attributeFilter:['class','style']});});}setTimeout(run,80);})();</script>`

const serviceWorkerJS = `const CACHE = 'workspace-pwa-v1';
self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', (e) => e.waitUntil(self.clients.claim()));
self.addEventListener('fetch', (e) => {
  const req = e.request;
  if (req.method !== 'GET') return;
  const u = new URL(req.url);
  if (u.pathname.startsWith('/app/') || u.pathname.startsWith('/w/')) {
    e.respondWith(
      fetch(req).then((res) => {
        const clone = res.clone();
        caches.open(CACHE).then((c) => c.put(req, clone)).catch(() => {});
        return res;
      }).catch(() => caches.match(req))
    );
  }
});
`

import fs from "fs";
import { createRequire } from "module";
const require = createRequire(import.meta.url);
const pptxgen = require("pptxgenjs");
const { applyTheme } = require("./apply_theme.js");

const [, , inFile, outFile] = process.argv;
const input = JSON.parse(fs.readFileSync(inFile, "utf8"));
const raw = String(input.content || "").trim();
const fallbackTitle = input.title || "Presentation";

// Curated content-informed palettes (from PPTX design standards — dominant 60-70% primary, 1-2 supporting, 1 sharp accent)
const PALETTES = {
  spruce:     { name: "Spruce Editorial",   dk1: "141615", lt1: "FFFFFF", dk2: "132A24", lt2: "F4F6F5", accent1: "1E6F5C", accent2: "52796F", accent3: "D97706", accent4: "2563EB", accent5: "64748B", accent6: "84A98C", muted: "52605C", border: "DCE3E0" },
  midnight:   { name: "Midnight Executive", dk1: "111827", lt1: "FFFFFF", dk2: "1E2761", lt2: "F3F6FA", accent1: "1E2761", accent2: "3B82F6", accent3: "0EA5E9", accent4: "6366F1", accent5: "64748B", accent6: "CADCFC", muted: "475569", border: "DCE3EE" },
  forest:     { name: "Forest & Moss",      dk1: "1A241A", lt1: "FFFFFF", dk2: "2C5F2D", lt2: "F5F7F2", accent1: "2C5F2D", accent2: "6B9B4E", accent3: "C28F2C", accent4: "3F6212", accent5: "64748B", accent6: "97BC62", muted: "4B5A4B", border: "DCE3D8" },
  terracotta: { name: "Warm Terracotta",    dk1: "231B18", lt1: "FFFFFF", dk2: "4A251D", lt2: "FAF7F2", accent1: "B85042", accent2: "6D8B74", accent3: "D4A373", accent4: "8D5B4C", accent5: "78716C", accent6: "E7E8D1", muted: "6B5B54", border: "E7DDD4" },
  ocean:      { name: "Ocean Deep",         dk1: "0F172A", lt1: "FFFFFF", dk2: "064663", lt2: "F2F7FA", accent1: "065A82", accent2: "1C7293", accent3: "0EA5E9", accent4: "21295C", accent5: "64748B", accent6: "7DD3FC", muted: "475569", border: "D6E4EC" },
  charcoal:   { name: "Charcoal Minimal",   dk1: "18181B", lt1: "FFFFFF", dk2: "1F2428", lt2: "F4F4F5", accent1: "27272A", accent2: "1E6F5C", accent3: "2563EB", accent4: "D97706", accent5: "71717A", accent6: "A1A1AA", muted: "52525B", border: "E4E4E7" },
  teal:       { name: "Teal Trust",         dk1: "0F172A", lt1: "FFFFFF", dk2: "0B3C49", lt2: "F1F9F8", accent1: "028090", accent2: "00A896", accent3: "02C39A", accent4: "1C7293", accent5: "64748B", accent6: "99F6E4", muted: "475569", border: "D1E7E5" },
  berry:      { name: "Berry & Cream",      dk1: "24161C", lt1: "FFFFFF", dk2: "4D1F32", lt2: "FAF6F3", accent1: "6D2E46", accent2: "A26769", accent3: "C49A6C", accent4: "7F4F62", accent5: "78716C", accent6: "ECE2D0", muted: "6B555D", border: "E8DDD9" },
};

const KPI_BULLET_RE = /^\*{0,2}([\+\-$€£]?\d[\d.,]*[%xXKkMmBb+]?(?:\s*(?:mo|months?|yr|years?|days?|hrs?))?)\*{0,2}\s*[:—–-]\s*(.+)$/;
const STEP_BULLET_RE = /^(?:Step\s*)?(\d+|Q[1-4]|Phase\s*\d+)\s*[:—–.-]\s*(.+)$/i;

function parseMarkdownSlides(text) {
  return text.split(/\r?\n---\r?\n/).map((chunk, i, arr) => {
    const lines = chunk.trim().split(/\r?\n/);
    let title = "", subtitle = "", eyebrow = "", notes = "";
    const bullets = [], tableRows = [], body = [];
    for (const ln of lines) {
      const s = ln.trim();
      if (!s) continue;
      if (/^notes?:\s*/i.test(s)) { notes = s.replace(/^notes?:\s*/i, ""); continue; }
      if (!title && /^#{1,2}\s+/.test(s)) { title = s.replace(/^#{1,2}\s+/, ""); continue; }
      if (!eyebrow && /^###\s+/.test(s)) { eyebrow = s.replace(/^###\s+/, ""); continue; }
      if (s.startsWith("|") && s.endsWith("|")) {
        const cells = s.slice(1, -1).split("|").map((c) => c.trim());
        if (!cells.every((c) => /^[-:]+$/.test(c))) tableRows.push(cells);
        continue;
      }
      if (/^[-*]\s+/.test(s)) { bullets.push(s.replace(/^[-*]\s+/, "")); continue; }
      body.push(s);
    }
    if (!title && body.length) title = body.shift();
    subtitle = body.join(" ");

    // Auto-infer strong visual layouts even from plain Markdown decks
    const slide = { title: title || `${fallbackTitle} ${i + 1}`, subtitle, eyebrow, bullets, notes };
    if (i === 0) {
      slide.layout = "cover";
      return slide;
    }
    if (tableRows.length >= 2) {
      slide.layout = "table";
      slide.table = { headers: tableRows[0], rows: tableRows.slice(1) };
      return slide;
    }
    const kpiParsed = bullets.map((b) => KPI_BULLET_RE.exec(b));
    if (bullets.length >= 2 && kpiParsed.every(Boolean)) {
      slide.layout = "kpi";
      slide.stats = kpiParsed.map((m) => ({ value: m[1], label: m[2].replace(/\*\*/g, "") }));
      slide.bullets = [];
      return slide;
    }
    const stepParsed = bullets.map((b) => STEP_BULLET_RE.exec(b));
    if (bullets.length >= 3 && bullets.length <= 5 && stepParsed.every(Boolean)) {
      slide.layout = "timeline";
      slide.steps = stepParsed.map((m) => {
        const parts = m[2].split(/\s*[:—–-]\s*/);
        return { step: m[1], title: (parts[0] || m[2]).replace(/\*\*/g, ""), detail: (parts.slice(1).join(" — ") || "").replace(/\*\*/g, "") };
      });
      slide.bullets = [];
      return slide;
    }
    if (i === arr.length - 1 && arr.length >= 3) {
      slide.layout = "closing";
      return slide;
    }
    if (bullets.length >= 3 && bullets.length <= 6) {
      slide.layout = "grid";
      slide.cards = bullets.map((b) => {
        const m = /^\*\*([^*]+)\*\*\s*[:—–-]?\s*(.*)$/.exec(b);
        return m ? { title: m[1], body: m[2] } : { title: b.slice(0, 42), body: b.length > 42 ? b : "" };
      });
      return slide;
    }
    slide.layout = "content";
    return slide;
  });
}

let deck = { title: fallbackTitle, theme: "spruce", slides: [] };
if (raw.startsWith("{")) {
  try {
    const parsed = JSON.parse(raw);
    if (Array.isArray(parsed.slides)) deck = { ...deck, ...parsed };
  } catch {}
}
if (!deck.slides.length) {
  deck.slides = parseMarkdownSlides(raw);
}

const pal = PALETTES[String(deck.theme || "spruce").toLowerCase()] || PALETTES.spruce;
const THEME = {
  name: pal.name,
  headFontFace: "Georgia",
  bodyFontFace: "Calibri",
  colors: {
    dk1: pal.dk1, lt1: pal.lt1, dk2: pal.dk2, lt2: pal.lt2,
    accent1: pal.accent1, accent2: pal.accent2, accent3: pal.accent3,
    accent4: pal.accent4, accent5: pal.accent5, accent6: pal.accent6,
    hlink: pal.accent1, folHlink: pal.accent2,
  },
};

const pres = new pptxgen();
pres.layout = "LAYOUT_WIDE"; // 13.333 x 7.5 in
pres.title = deck.title || fallbackTitle;
pres.author = "Workspace";
pres.theme = { headFontFace: THEME.headFontFace, bodyFontFace: THEME.bodyFontFace };

const stripMd = (s) => String(s || "").replace(/\*\*([^*]+)\*\*/g, "$1").replace(/\*([^*]+)\*/g, "$1").trim();

function addHeader(slide, s, idx, dark = false) {
  const eyebrow = stripMd(s.eyebrow || deck.title).toUpperCase();
  slide.addText(eyebrow, {
    x: 0.7, y: 0.42, w: 10.0, h: 0.28,
    fontFace: THEME.bodyFontFace, fontSize: 10.5, bold: true, charSpacing: 2.2,
    color: dark ? pal.accent6 : pal.accent1, isTextBox: true, margin: 0,
  });
  slide.addText(stripMd(s.title || `Slide ${idx + 1}`), {
    x: 0.7, y: 0.72, w: 11.9, h: 0.72,
    fontFace: THEME.headFontFace, fontSize: 32, bold: true,
    color: dark ? "FFFFFF" : pal.dk1, isTextBox: true, margin: 0,
  });
  let y = 1.52;
  if (s.subtitle || s.body) {
    slide.addText(stripMd(s.subtitle || s.body), {
      x: 0.7, y, w: 11.6, h: 0.52,
      fontFace: THEME.bodyFontFace, fontSize: 14.5,
      color: dark ? "CBD5E1" : pal.muted, isTextBox: true, margin: 0,
    });
    y += 0.62;
  }
  // Clean footer + slide number (0.5" bottom margin)
  slide.addText(`${idx + 1} / ${deck.slides.length}`, {
    x: 11.6, y: 6.92, w: 1.03, h: 0.26,
    fontFace: THEME.bodyFontFace, fontSize: 10, align: "right",
    color: dark ? "94A3B8" : "94A3B8", isTextBox: true, margin: 0,
  });
  return y;
}

function addTakeawayBar(slide, text, y = 6.22) {
  if (!text) return;
  slide.addShape(pres.ShapeType.roundRect, {
    x: 0.7, y, w: 11.93, h: 0.52,
    fill: { color: pal.lt2 }, line: { color: pal.border, width: 0.75 }, rectRadius: 0.08,
  });
  slide.addShape(pres.ShapeType.rect, { x: 0.7, y, w: 0.08, h: 0.52, fill: { color: pal.accent1 }, line: { type: "none" } });
  slide.addText(stripMd(text), {
    x: 0.94, y: y + 0.08, w: 11.5, h: 0.36,
    fontFace: THEME.bodyFontFace, fontSize: 12.5, bold: true, color: pal.dk1, isTextBox: true, margin: 0, valign: "middle",
  });
}

// Comparison columns may be given as "columns" or as a "left"/"right" pair.
function compareColumns(s) {
  if (Array.isArray(s.columns) && s.columns.length) return s.columns;
  return [s.left, s.right].filter((c) => c && typeof c === "object");
}

function resolveLayout(s, idx, total) {
  const explicit = String(s.layout || "").toLowerCase();
  if (explicit) return explicit;
  if (idx === 0) return "cover";
  if (s.chart && Array.isArray(s.chart.series) && s.chart.series.length) return "chart";
  if (s.table && Array.isArray(s.table.rows) && s.table.rows.length) return "table";
  if (compareColumns(s).length >= 2) return "compare";
  if (Array.isArray(s.steps) && s.steps.length >= 2) return "timeline";
  if (Array.isArray(s.stats) && s.stats.length >= 2) return "kpi";
  if (Array.isArray(s.cards) && s.cards.length >= 2) return "grid";
  if (idx === total - 1 && total >= 3) return "closing";
  return "content";
}

deck.slides.forEach((s, idx) => {
  const slide = pres.addSlide();
  const layout = resolveLayout(s, idx, deck.slides.length);

  if (layout === "cover") {
    slide.background = { color: pal.dk2 };
    // Subtle left vertical motif bar (consistent motif, zero clutter)
    slide.addShape(pres.ShapeType.rect, { x: 0, y: 0, w: 0.16, h: 7.5, fill: { color: pal.accent1 }, line: { type: "none" } });
    if (s.eyebrow || deck.subtitle) {
      slide.addText(stripMd(s.eyebrow || deck.subtitle || "EXECUTIVE PRESENTATION").toUpperCase(), {
        x: 0.9, y: 1.55, w: 11.0, h: 0.35,
        fontFace: THEME.bodyFontFace, fontSize: 12, bold: true, charSpacing: 3, color: pal.accent6, isTextBox: true, margin: 0,
      });
    }
    slide.addText(stripMd(s.title || deck.title), {
      x: 0.9, y: 2.02, w: 11.4, h: 1.65,
      fontFace: THEME.headFontFace, fontSize: 44, bold: true, color: "FFFFFF", isTextBox: true, margin: 0,
    });
    if (s.subtitle || s.body) {
      slide.addText(stripMd(s.subtitle || s.body), {
        x: 0.9, y: 3.78, w: 10.2, h: 0.95,
        fontFace: THEME.bodyFontFace, fontSize: 18, color: "D1D9E6", isTextBox: true, margin: 0,
      });
    }
    const coverStats = Array.isArray(s.stats) && s.stats.length ? s.stats : [];
    if (coverStats.length) {
      const n = Math.min(coverStats.length, 4);
      const cw = (11.5 - (n - 1) * 0.3) / n;
      coverStats.slice(0, n).forEach((st, si) => {
        const x = 0.9 + si * (cw + 0.3);
        slide.addShape(pres.ShapeType.roundRect, { x, y: 5.15, w: cw, h: 1.45, fill: { color: "FFFFFF", transparency: 90 }, line: { color: "FFFFFF", transparency: 78, width: 0.75 }, rectRadius: 0.1 });
        slide.addText(stripMd(st.value), { x: x + 0.22, y: 5.32, w: cw - 0.44, h: 0.62, fontFace: THEME.headFontFace, fontSize: 28, bold: true, color: "FFFFFF", isTextBox: true, margin: 0 });
        slide.addText(stripMd(st.label), { x: x + 0.22, y: 5.98, w: cw - 0.44, h: 0.45, fontFace: THEME.bodyFontFace, fontSize: 12, color: "CBD5E1", isTextBox: true, margin: 0 });
      });
    } else if (Array.isArray(s.bullets) && s.bullets.length) {
      slide.addText(s.bullets.slice(0, 3).map((b) => stripMd(b)).join("   •   "), {
        x: 0.9, y: 5.85, w: 11.4, h: 0.5, fontFace: THEME.bodyFontFace, fontSize: 13.5, color: "CBD5E1", isTextBox: true, margin: 0,
      });
    }
  } else if (layout === "closing") {
    slide.background = { color: pal.dk2 };
    slide.addShape(pres.ShapeType.rect, { x: 0, y: 0, w: 0.16, h: 7.5, fill: { color: pal.accent1 }, line: { type: "none" } });
    const topY = addHeader(slide, s, idx, true);
    const items = Array.isArray(s.actions) && s.actions.length
      ? s.actions
      : (s.bullets || []).map((b, bi) => ({ step: `0${bi + 1}`, title: stripMd(b), owner: "", timing: "" }));
    const n = Math.min(items.length, 4);
    if (n > 0) {
      const gap = 0.24;
      const rh = Math.min(1.02, (4.35 - (n - 1) * gap) / n);
      items.slice(0, n).forEach((it, bi) => {
        const y = topY + 0.15 + bi * (rh + gap);
        slide.addShape(pres.ShapeType.roundRect, { x: 0.7, y, w: 11.93, h: rh, fill: { color: "FFFFFF", transparency: 91 }, line: { color: "FFFFFF", transparency: 80, width: 0.75 }, rectRadius: 0.1 });
        slide.addShape(pres.ShapeType.ellipse, { x: 0.92, y: y + (rh - 0.46) / 2, w: 0.46, h: 0.46, fill: { color: pal.accent1 }, line: { type: "none" } });
        slide.addText(String(it.step || `0${bi + 1}`), { x: 0.92, y: y + (rh - 0.46) / 2, w: 0.46, h: 0.46, fontFace: THEME.bodyFontFace, fontSize: 12, bold: true, color: "FFFFFF", align: "center", valign: "middle", margin: 0 });
        slide.addText(stripMd(it.title || it), { x: 1.56, y: y + 0.14, w: 7.8, h: rh - 0.28, fontFace: THEME.bodyFontFace, fontSize: 15.5, bold: true, color: "FFFFFF", valign: "middle", isTextBox: true, margin: 0 });
        if (it.owner || it.timing) {
          slide.addText([it.owner, it.timing].filter(Boolean).join("  ·  "), { x: 9.5, y: y + 0.14, w: 2.9, h: rh - 0.28, fontFace: THEME.bodyFontFace, fontSize: 12.5, color: pal.accent6, align: "right", valign: "middle", isTextBox: true, margin: 0 });
        }
      });
    }
  } else if (layout === "kpi") {
    slide.background = { color: "FFFFFF" };
    const topY = addHeader(slide, s, idx, false);
    const stats = (s.stats || []).slice(0, 4);
    const n = Math.max(1, stats.length);
    const cw = (11.93 - (n - 1) * 0.28) / n;
    const ch = (s.bullets && s.bullets.length) ? 2.55 : 3.55;
    stats.forEach((st, si) => {
      const x = 0.7 + si * (cw + 0.28);
      slide.addShape(pres.ShapeType.roundRect, { x, y: topY + 0.1, w: cw, h: ch, fill: { color: pal.lt2 }, line: { color: pal.border, width: 0.75 }, rectRadius: 0.12 });
      slide.addShape(pres.ShapeType.rect, { x, y: topY + 0.1, w: cw, h: 0.08, fill: { color: si === 0 ? pal.accent1 : pal.accent2 }, line: { type: "none" } });
      slide.addText(stripMd(st.value), { x: x + 0.24, y: topY + 0.42, w: cw - 0.48, h: 1.05, fontFace: THEME.headFontFace, fontSize: n <= 3 ? 48 : 38, bold: true, color: pal.dk1, isTextBox: true, margin: 0 });
      slide.addText(stripMd(st.label), { x: x + 0.24, y: topY + 1.52, w: cw - 0.48, h: 0.75, fontFace: THEME.bodyFontFace, fontSize: 13.5, bold: true, color: pal.muted, isTextBox: true, margin: 0 });
      if (st.delta) {
        slide.addText(stripMd(st.delta), { x: x + 0.24, y: topY + ch - 0.46, w: cw - 0.48, h: 0.34, fontFace: THEME.bodyFontFace, fontSize: 12, bold: true, color: pal.accent1, isTextBox: true, margin: 0 });
      }
    });
    if (s.bullets && s.bullets.length) {
      const by = topY + ch + 0.35;
      slide.addText(s.bullets.slice(0, 3).map((b) => ({ text: stripMd(b), options: { bullet: { type: "bullet" }, paraSpaceAfter: 8 } })), {
        x: 0.7, y: by, w: 11.93, h: 1.5, fontFace: THEME.bodyFontFace, fontSize: 14.5, color: pal.dk1, isTextBox: true, margin: 0,
      });
    }
    addTakeawayBar(slide, s.takeaway);
  } else if (layout === "compare") {
    slide.background = { color: "FFFFFF" };
    const topY = addHeader(slide, s, idx, false);
    const cols = compareColumns(s).slice(0, 3);
    const n = Math.max(2, cols.length);
    const cw = (11.93 - (n - 1) * 0.32) / n;
    const ch = s.takeaway ? 3.8 : 4.45;
    cols.forEach((col, ci) => {
      const x = 0.7 + ci * (cw + 0.32);
      const highlight = Boolean(col.highlight) || (ci === cols.length - 1 && cols.length === 2);
      slide.addShape(pres.ShapeType.roundRect, {
        x, y: topY + 0.1, w: cw, h: ch,
        fill: { color: highlight ? pal.dk2 : pal.lt2 },
        line: { color: highlight ? pal.dk2 : pal.border, width: 0.75 }, rectRadius: 0.12,
      });
      if (col.badge) {
        slide.addText(stripMd(col.badge).toUpperCase(), {
          x: x + 0.28, y: topY + 0.32, w: cw - 0.56, h: 0.26,
          fontFace: THEME.bodyFontFace, fontSize: 10, bold: true, charSpacing: 1.8, color: highlight ? pal.accent6 : pal.accent1, isTextBox: true, margin: 0,
        });
      }
      slide.addText(stripMd(col.title || `Option ${ci + 1}`), {
        x: x + 0.28, y: topY + (col.badge ? 0.62 : 0.38), w: cw - 0.56, h: 0.5,
        fontFace: THEME.headFontFace, fontSize: 22, bold: true, color: highlight ? "FFFFFF" : pal.dk1, isTextBox: true, margin: 0,
      });
      const pts = (col.items || col.bullets || []).slice(0, 6);
      if (pts.length) {
        slide.addText(pts.map((p) => ({ text: stripMd(p), options: { bullet: { type: "bullet" }, paraSpaceAfter: 10 } })), {
          x: x + 0.28, y: topY + 1.25, w: cw - 0.56, h: ch - 1.45,
          fontFace: THEME.bodyFontFace, fontSize: 14, color: highlight ? "E2E8F0" : pal.dk1, isTextBox: true, margin: 0,
        });
      }
    });
    addTakeawayBar(slide, s.takeaway);
  } else if (layout === "timeline") {
    slide.background = { color: "FFFFFF" };
    const topY = addHeader(slide, s, idx, false);
    const steps = (s.steps || []).slice(0, 5);
    const n = Math.max(2, steps.length);
    const cw = (11.93 - (n - 1) * 0.24) / n;
    // Horizontal connector line
    slide.addShape(pres.ShapeType.line, { x: 1.0, y: topY + 0.65, w: 11.3, h: 0, line: { color: pal.border, width: 2 } });
    steps.forEach((st, si) => {
      const x = 0.7 + si * (cw + 0.24);
      slide.addShape(pres.ShapeType.ellipse, { x: x + 0.08, y: topY + 0.37, w: 0.56, h: 0.56, fill: { color: si === 0 ? pal.accent1 : pal.dk2 }, line: { type: "none" } });
      slide.addText(stripMd(st.step || `0${si + 1}`), { x: x + 0.08, y: topY + 0.37, w: 0.56, h: 0.56, fontFace: THEME.bodyFontFace, fontSize: 11.5, bold: true, color: "FFFFFF", align: "center", valign: "middle", margin: 0 });
      slide.addShape(pres.ShapeType.roundRect, { x, y: topY + 1.15, w: cw, h: 2.95, fill: { color: pal.lt2 }, line: { color: pal.border, width: 0.75 }, rectRadius: 0.1 });
      slide.addText(stripMd(st.title || ""), { x: x + 0.2, y: topY + 1.35, w: cw - 0.4, h: 0.62, fontFace: THEME.headFontFace, fontSize: 16.5, bold: true, color: pal.dk1, isTextBox: true, margin: 0 });
      if (st.detail || st.body) {
        slide.addText(stripMd(st.detail || st.body), { x: x + 0.2, y: topY + 2.04, w: cw - 0.4, h: 1.85, fontFace: THEME.bodyFontFace, fontSize: 13, color: pal.muted, isTextBox: true, margin: 0 });
      }
    });
    addTakeawayBar(slide, s.takeaway);
  } else if (layout === "grid") {
    slide.background = { color: "FFFFFF" };
    const topY = addHeader(slide, s, idx, false);
    const cards = (s.cards || []).slice(0, 6);
    const cols = cards.length <= 4 ? 2 : 3;
    const rows = Math.ceil(cards.length / cols);
    const gapX = 0.28, gapY = 0.24;
    const cw = (11.93 - (cols - 1) * gapX) / cols;
    const availH = s.takeaway ? 3.85 : 4.45;
    const ch = (availH - (rows - 1) * gapY) / rows;
    cards.forEach((card, ci) => {
      const r = Math.floor(ci / cols), c = ci % cols;
      const x = 0.7 + c * (cw + gapX), y = topY + 0.1 + r * (ch + gapY);
      slide.addShape(pres.ShapeType.roundRect, { x, y, w: cw, h: ch, fill: { color: pal.lt2 }, line: { color: pal.border, width: 0.75 }, rectRadius: 0.1 });
      slide.addShape(pres.ShapeType.rect, { x, y: y + 0.16, w: 0.07, h: ch - 0.32, fill: { color: ci % 2 === 0 ? pal.accent1 : pal.accent2 }, line: { type: "none" } });
      slide.addText(stripMd(card.title || ""), { x: x + 0.26, y: y + 0.18, w: cw - 0.42, h: 0.45, fontFace: THEME.headFontFace, fontSize: 16.5, bold: true, color: pal.dk1, isTextBox: true, margin: 0 });
      if (card.body) {
        slide.addText(stripMd(card.body), { x: x + 0.26, y: y + 0.66, w: cw - 0.42, h: ch - 0.82, fontFace: THEME.bodyFontFace, fontSize: 13.5, color: pal.muted, isTextBox: true, margin: 0 });
      }
    });
    addTakeawayBar(slide, s.takeaway);
  } else if (layout === "chart") {
    slide.background = { color: "FFFFFF" };
    const topY = addHeader(slide, s, idx, false);
    const ch = s.chart || {};
    const cType = { line: pres.ChartType.line, doughnut: pres.ChartType.doughnut, pie: pres.ChartType.pie }[String(ch.type || "bar").toLowerCase()] || pres.ChartType.bar;
    const labels = Array.isArray(ch.labels) ? ch.labels : [];
    const series = (ch.series || []).map((ser) => ({
      name: String(ser.name || "Series"),
      labels,
      values: (ser.values || []).map((v) => Number(v) || 0),
    }));
    const hasSide = (Array.isArray(s.bullets) && s.bullets.length > 0) || Boolean(s.callout);
    const chartW = hasSide ? 7.6 : 11.93;
    const chartH = s.takeaway ? 3.85 : 4.45;
    if (series.length && labels.length) {
      slide.addChart(cType, series, {
        x: 0.7, y: topY + 0.1, w: chartW, h: chartH,
        chartColors: [pal.accent1, pal.accent2, pal.accent3, pal.accent4],
        showLegend: series.length > 1 || cType === pres.ChartType.doughnut || cType === pres.ChartType.pie,
        legendPos: "b",
        showValue: cType === pres.ChartType.bar && series.length === 1,
        catAxisLabelFontSize: 11, valAxisLabelFontSize: 11,
        valGridLine: { color: pal.border, style: "dash" },
      });
    }
    if (hasSide) {
      const sx = 8.6;
      slide.addShape(pres.ShapeType.roundRect, { x: sx, y: topY + 0.1, w: 4.03, h: chartH, fill: { color: pal.lt2 }, line: { color: pal.border, width: 0.75 }, rectRadius: 0.1 });
      let sy = topY + 0.35;
      if (s.callout) {
        slide.addText(stripMd(s.callout.value || ""), { x: sx + 0.26, y: sy, w: 3.5, h: 0.75, fontFace: THEME.headFontFace, fontSize: 34, bold: true, color: pal.accent1, isTextBox: true, margin: 0 });
        slide.addText(stripMd(s.callout.label || ""), { x: sx + 0.26, y: sy + 0.72, w: 3.5, h: 0.4, fontFace: THEME.bodyFontFace, fontSize: 12.5, bold: true, color: pal.muted, isTextBox: true, margin: 0 });
        sy += 1.28;
      }
      if (Array.isArray(s.bullets) && s.bullets.length) {
        slide.addText(s.bullets.slice(0, 5).map((b) => ({ text: stripMd(b), options: { bullet: { type: "bullet" }, paraSpaceAfter: 9 } })), {
          x: sx + 0.26, y: sy, w: 3.5, h: chartH - (sy - topY) - 0.15,
          fontFace: THEME.bodyFontFace, fontSize: 13.5, color: pal.dk1, isTextBox: true, margin: 0,
        });
      }
    }
    addTakeawayBar(slide, s.takeaway);
  } else if (layout === "table") {
    slide.background = { color: "FFFFFF" };
    const topY = addHeader(slide, s, idx, false);
    const tbl = s.table || { headers: [], rows: [] };
    const tRows = [];
    if (Array.isArray(tbl.headers) && tbl.headers.length) {
      tRows.push(tbl.headers.map((h) => ({ text: stripMd(h), options: { bold: true, color: "FFFFFF", fill: { color: pal.dk2 }, fontSize: 12.5, fontFace: THEME.bodyFontFace } })));
    }
    (tbl.rows || []).slice(0, 8).forEach((r, ri) => {
      tRows.push(r.map((c, ci) => ({
        text: stripMd(c),
        options: {
          bold: ci === 0,
          color: pal.dk1,
          fill: { color: ri % 2 === 1 ? pal.lt2 : "FFFFFF" },
          fontSize: 12.5, fontFace: THEME.bodyFontFace,
        },
      })));
    });
    if (tRows.length) {
      slide.addTable(tRows, {
        x: 0.7, y: topY + 0.12, w: 11.93,
        border: { type: "solid", pt: 0.75, color: pal.border },
        margin: [6, 10, 6, 10],
        valign: "middle",
      });
    }
    addTakeawayBar(slide, s.takeaway);
  } else if (layout === "bento") {
    slide.background = { color: "FFFFFF" };
    const topY = addHeader(slide, s, idx, false);
    const cards = (s.cards && s.cards.length ? s.cards : (s.bullets || []).map((b) => ({ title: stripMd(b).slice(0, 44), body: stripMd(b) }))).slice(0, 4);
    const availH = s.takeaway ? 3.9 : 4.5;
    // Left Hero Bento Tile (dark editorial anchor)
    const hero = cards[0] || { title: s.title, body: s.subtitle || "" };
    slide.addShape(pres.ShapeType.roundRect, { x: 0.7, y: topY + 0.08, w: 5.5, h: availH, fill: { color: pal.dk2 }, line: { type: "none" }, rectRadius: 0.14 });
    if (s.callout && s.callout.value) {
      slide.addText(stripMd(s.callout.value), { x: 1.0, y: topY + 0.35, w: 4.9, h: 0.95, fontFace: THEME.headFontFace, fontSize: 42, bold: true, color: pal.accent6, isTextBox: true, margin: 0 });
    }
    slide.addText(stripMd(hero.title || ""), { x: 1.0, y: topY + (s.callout ? 1.4 : 0.45), w: 4.9, h: 0.85, fontFace: THEME.headFontFace, fontSize: 22, bold: true, color: "FFFFFF", isTextBox: true, margin: 0 });
    if (hero.body) {
      slide.addText(stripMd(hero.body), { x: 1.0, y: topY + (s.callout ? 2.3 : 1.4), w: 4.9, h: 1.6, fontFace: THEME.bodyFontFace, fontSize: 13.5, color: "CBD5E1", isTextBox: true, margin: 0 });
    }
    // Right Stacked Bento Tiles
    const rest = cards.slice(1);
    const nR = Math.max(1, rest.length);
    const gap = 0.2;
    const rh = (availH - (nR - 1) * gap) / nR;
    rest.forEach((c, ci) => {
      const y = topY + 0.08 + ci * (rh + gap);
      slide.addShape(pres.ShapeType.roundRect, { x: 6.45, y, w: 6.18, h: rh, fill: { color: pal.lt2 }, line: { color: pal.border, width: 0.75 }, rectRadius: 0.12 });
      slide.addShape(pres.ShapeType.rect, { x: 6.45, y: y + 0.16, w: 0.08, h: rh - 0.32, fill: { color: ci === 0 ? pal.accent1 : pal.accent2 }, line: { type: "none" } });
      slide.addText(stripMd(c.title || ""), { x: 6.72, y: y + 0.16, w: 5.7, h: 0.42, fontFace: THEME.headFontFace, fontSize: 16, bold: true, color: pal.dk1, isTextBox: true, margin: 0 });
      if (c.body) {
        slide.addText(stripMd(c.body), { x: 6.72, y: y + 0.58, w: 5.7, h: Math.max(0.45, rh - 0.7), fontFace: THEME.bodyFontFace, fontSize: 12.5, color: pal.muted, isTextBox: true, margin: 0 });
      }
    });
    addTakeawayBar(slide, s.takeaway);
  } else if (layout === "split") {
    slide.background = { color: "FFFFFF" };
    const topY = addHeader(slide, s, idx, false);
    const availH = s.takeaway ? 3.9 : 4.5;
    const pts = (s.bullets && s.bullets.length ? s.bullets : (s.cards || []).map((c) => `${c.title}: ${c.body || ""}`)).slice(0, 5);
    pts.forEach((pt, pi) => {
      const y = topY + 0.15 + pi * 0.82;
      slide.addShape(pres.ShapeType.roundRect, { x: 0.7, y, w: 0.48, h: 0.38, fill: { color: pal.accent1 }, line: { type: "none" }, rectRadius: 0.06 });
      slide.addText(`0${pi + 1}`, { x: 0.7, y, w: 0.48, h: 0.38, fontFace: THEME.bodyFontFace, fontSize: 11, bold: true, color: "FFFFFF", align: "center", valign: "middle", margin: 0 });
      slide.addText(stripMd(pt), { x: 1.32, y: y - 0.03, w: 5.1, h: 0.7, fontFace: THEME.bodyFontFace, fontSize: 14, color: pal.dk1, isTextBox: true, margin: 0 });
    });
    // Right Spotlight Panel
    slide.addShape(pres.ShapeType.roundRect, { x: 6.7, y: topY + 0.08, w: 5.93, h: availH, fill: { color: pal.lt2 }, line: { color: pal.border, width: 1 }, rectRadius: 0.14 });
    if (s.callout && s.callout.value) {
      slide.addText(stripMd(s.callout.value), { x: 7.05, y: topY + 0.5, w: 5.2, h: 1.1, fontFace: THEME.headFontFace, fontSize: 48, bold: true, color: pal.accent1, isTextBox: true, margin: 0 });
      slide.addText(stripMd(s.callout.label || ""), { x: 7.05, y: topY + 1.65, w: 5.2, h: 0.55, fontFace: THEME.bodyFontFace, fontSize: 15, bold: true, color: pal.dk1, isTextBox: true, margin: 0 });
    } else if (Array.isArray(s.stats) && s.stats.length) {
      s.stats.slice(0, 3).forEach((st, si) => {
        const sy = topY + 0.35 + si * 1.2;
        slide.addText(stripMd(st.value || ""), { x: 7.05, y: sy, w: 5.2, h: 0.6, fontFace: THEME.headFontFace, fontSize: 30, bold: true, color: pal.accent1, isTextBox: true, margin: 0 });
        slide.addText(stripMd(st.label || ""), { x: 7.05, y: sy + 0.6, w: 5.2, h: 0.4, fontFace: THEME.bodyFontFace, fontSize: 13, color: pal.muted, isTextBox: true, margin: 0 });
      });
    } else if (s.subtitle || s.body) {
      slide.addText(stripMd(s.subtitle || s.body), { x: 7.05, y: topY + 0.6, w: 5.2, h: availH - 1.0, fontFace: THEME.headFontFace, fontSize: 20, italic: true, color: pal.dk1, isTextBox: true, margin: 0 });
    }
    addTakeawayBar(slide, s.takeaway);
  } else if (layout === "quote") {
    slide.background = { color: pal.lt2 };
    slide.addText("“", { x: 0.9, y: 0.8, w: 1.5, h: 1.5, fontFace: THEME.headFontFace, fontSize: 110, bold: true, color: pal.accent1, isTextBox: true, margin: 0 });
    const qText = stripMd(s.quote || s.subtitle || s.title || "");
    slide.addText(qText, { x: 1.2, y: 2.0, w: 10.9, h: 2.6, fontFace: THEME.headFontFace, fontSize: 30, italic: true, color: pal.dk1, isTextBox: true, margin: 0 });
    slide.addShape(pres.ShapeType.rect, { x: 1.2, y: 4.9, w: 1.4, h: 0.06, fill: { color: pal.accent1 }, line: { type: "none" } });
    const attr = stripMd(s.attribution || s.author || s.eyebrow || deck.title || "");
    if (attr) {
      slide.addText(attr, { x: 1.2, y: 5.15, w: 10.5, h: 0.5, fontFace: THEME.bodyFontFace, fontSize: 15, bold: true, color: pal.muted, isTextBox: true, margin: 0 });
    }
  } else if (layout === "funnel") {
    slide.background = { color: "FFFFFF" };
    const topY = addHeader(slide, s, idx, false);
    const items = (s.bars && s.bars.length ? s.bars : (s.stats && s.stats.length ? s.stats : (s.bullets || []).map((b, bi) => ({ label: stripMd(b), value: String(100 - bi * 18) + "%", pct: Math.max(20, 100 - bi * 18) })))).slice(0, 5);
    const availH = s.takeaway ? 3.8 : 4.4;
    const rowH = availH / Math.max(1, items.length);
    items.forEach((it, bi) => {
      const y = topY + 0.14 + bi * rowH;
      const pct = Math.max(12, Math.min(100, Number(it.pct) || (100 - bi * 16)));
      slide.addText(stripMd(it.label || ""), { x: 0.7, y, w: 3.3, h: rowH - 0.16, fontFace: THEME.bodyFontFace, fontSize: 14, bold: true, color: pal.dk1, valign: "middle", isTextBox: true, margin: 0 });
      slide.addShape(pres.ShapeType.roundRect, { x: 4.15, y: y + 0.1, w: 7.2, h: rowH - 0.34, fill: { color: pal.lt2 }, line: { color: pal.border, width: 0.5 }, rectRadius: 0.08 });
      slide.addShape(pres.ShapeType.roundRect, { x: 4.15, y: y + 0.1, w: Math.max(0.6, 7.2 * (pct / 100)), h: rowH - 0.34, fill: { color: bi === 0 ? pal.accent1 : pal.accent2 }, line: { type: "none" }, rectRadius: 0.08 });
      slide.addText(stripMd(it.value || `${pct}%`), { x: 11.5, y, w: 1.15, h: rowH - 0.16, fontFace: THEME.headFontFace, fontSize: 16, bold: true, color: pal.accent1, align: "right", valign: "middle", isTextBox: true, margin: 0 });
    });
    addTakeawayBar(slide, s.takeaway);
  } else {
    // Clean split narrative + key callout (never a flat bullet wall!)
    slide.background = { color: "FFFFFF" };
    const topY = addHeader(slide, s, idx, false);
    const bullets = (s.bullets || []).slice(0, 6);
    if (bullets.length) {
      slide.addText(bullets.map((b) => ({ text: stripMd(b), options: { bullet: { type: "bullet" }, paraSpaceAfter: 12 } })), {
        x: 0.7, y: topY + 0.15, w: 11.6, h: 4.1,
        fontFace: THEME.bodyFontFace, fontSize: 16, color: pal.dk1, isTextBox: true, margin: 0,
      });
    }
    addTakeawayBar(slide, s.takeaway);
  }

  if (s.notes) slide.addNotes(stripMd(s.notes));
});

await pres.writeFile({ fileName: outFile });
try {
  await applyTheme(outFile, THEME);
} catch {}

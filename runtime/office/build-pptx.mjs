import fs from "fs";
import { createRequire } from "module";
const require = createRequire(import.meta.url);
const pptxgen = require("pptxgenjs");
const { applyTheme } = require("./apply_theme.js");

const [,, inFile, outFile] = process.argv;
const input = JSON.parse(fs.readFileSync(inFile, "utf8"));
const raw = String(input.content || "").trim();
const fallbackTitle = input.title || "Presentation";

const PALETTES = {
  midnight: { name: "Midnight Executive", dk1: "111827", lt1: "FFFFFF", dk2: "1E2761", lt2: "F3F4F6", accent1: "1E2761", accent2: "C86432", accent3: "3B82F6", accent4: "0F766E", accent5: "6366F1", accent6: "64748B" },
  teal:     { name: "Teal Trust",         dk1: "0F172A", lt1: "FFFFFF", dk2: "065A82", lt2: "F1F5F9", accent1: "028090", accent2: "00A896", accent3: "02C39A", accent4: "1C7293", accent5: "21295C", accent6: "64748B" },
  charcoal: { name: "Charcoal Minimal",   dk1: "18181B", lt1: "FFFFFF", dk2: "36454F", lt2: "F4F4F5", accent1: "C86432", accent2: "36454F", accent3: "0F766E", accent4: "4F46E5", accent5: "B45309", accent6: "71717A" },
};

let deck = { title: fallbackTitle, theme: "midnight", slides: [] };
if (raw.startsWith("{")) {
  try {
    const parsed = JSON.parse(raw);
    if (Array.isArray(parsed.slides)) deck = { ...deck, ...parsed };
  } catch {}
}
if (!deck.slides.length) {
  deck.slides = raw.split(/\r?\n---\r?\n/).map((chunk, i) => {
    const lines = chunk.trim().split(/\r?\n/).filter(Boolean);
    const title = lines[0] ? lines[0].replace(/^#+\s*/, "") : `${fallbackTitle} ${i + 1}`;
    const bullets = lines.slice(1).filter((l) => /^\s*[-*]\s+/.test(l)).map((l) => l.replace(/^\s*[-*]\s+/, ""));
    const body = lines.slice(1).filter((l) => !/^\s*[-*]\s+/.test(l)).join(" ");
    return { title, subtitle: body, bullets };
  });
}

const pal = PALETTES[String(deck.theme || "midnight").toLowerCase()] || PALETTES.midnight;
const THEME = {
  name: pal.name,
  headFontFace: "Cambria",
  bodyFontFace: "Calibri",
  colors: { ...pal, hlink: "1D4ED8", folHlink: "6D28D9" },
};

const pres = new pptxgen();
pres.layout = "LAYOUT_WIDE"; // 13.333 x 7.5 in
pres.title = deck.title || fallbackTitle;
pres.author = "Chartes Deliverables";
pres.theme = { headFontFace: THEME.headFontFace, bodyFontFace: THEME.bodyFontFace };

deck.slides.forEach((s, idx) => {
  const slide = pres.addSlide();
  const isCover = idx === 0 || (idx === deck.slides.length - 1 && deck.slides.length > 2 && (!s.bullets || !s.bullets.length));
  if (isCover) {
    slide.background = { color: pal.dk2 };
    slide.addText(String(s.title || deck.title), {
      x: 0.9, y: 2.1, w: 11.5, h: 1.5, fontFace: THEME.headFontFace, fontSize: 40, bold: true, color: "FFFFFF", isTextBox: true, margin: 0,
    });
    if (s.subtitle || s.body) {
      slide.addText(String(s.subtitle || s.body), {
        x: 0.9, y: 3.7, w: 10.5, h: 1.1, fontFace: THEME.bodyFontFace, fontSize: 18, color: "CBD5E1", isTextBox: true, margin: 0,
      });
    }
    if (Array.isArray(s.stats) && s.stats.length) {
      const n = Math.min(s.stats.length, 4);
      const cw = (11.5 - (n - 1) * 0.35) / n;
      s.stats.slice(0, n).forEach((st, si) => {
        const x = 0.9 + si * (cw + 0.35);
        slide.addShape(pres.ShapeType.roundRect, { x, y: 5.0, w: cw, h: 1.5, fill: { color: "FFFFFF", transparency: 88 }, line: { color: "FFFFFF", transparency: 75 }, rectRadius: 0.12 });
        slide.addText(String(st.value || ""), { x: x + 0.2, y: 5.18, w: cw - 0.4, h: 0.65, fontFace: THEME.headFontFace, fontSize: 28, bold: true, color: "FFFFFF", isTextBox: true, margin: 0 });
        slide.addText(String(st.label || ""), { x: x + 0.2, y: 5.88, w: cw - 0.4, h: 0.45, fontFace: THEME.bodyFontFace, fontSize: 12, color: "CBD5E1", isTextBox: true, margin: 0 });
      });
    }
  } else {
    slide.background = { color: "FFFFFF" };
    slide.addText(String(s.title || `Slide ${idx + 1}`), {
      x: 0.7, y: 0.55, w: 11.9, h: 0.75, fontFace: THEME.headFontFace, fontSize: 30, bold: true, color: pal.dk1, isTextBox: true, margin: 0,
    });
    let topY = 1.45;
    if (s.subtitle || s.body) {
      slide.addText(String(s.subtitle || s.body), {
        x: 0.7, y: topY, w: 11.9, h: 0.55, fontFace: THEME.bodyFontFace, fontSize: 15, color: "475569", isTextBox: true, margin: 0,
      });
      topY += 0.65;
    }
    const hasStats = Array.isArray(s.stats) && s.stats.length > 0;
    const hasBullets = Array.isArray(s.bullets) && s.bullets.length > 0;
    if (hasStats) {
      const n = Math.min(s.stats.length, 4);
      const cw = (11.9 - (n - 1) * 0.3) / n;
      s.stats.slice(0, n).forEach((st, si) => {
        const x = 0.7 + si * (cw + 0.3);
        slide.addShape(pres.ShapeType.roundRect, { x, y: topY, w: cw, h: 1.55, fill: { color: pal.lt2 }, line: { color: "E2E8F0", width: 1 }, rectRadius: 0.1 });
        slide.addText(String(st.value || ""), { x: x + 0.22, y: topY + 0.2, w: cw - 0.44, h: 0.65, fontFace: THEME.headFontFace, fontSize: 30, bold: true, color: pal.accent2, isTextBox: true, margin: 0 });
        slide.addText(String(st.label || ""), { x: x + 0.22, y: topY + 0.92, w: cw - 0.44, h: 0.45, fontFace: THEME.bodyFontFace, fontSize: 13, color: "475569", isTextBox: true, margin: 0 });
      });
      topY += 1.85;
    }
    if (hasBullets) {
      const items = s.bullets.map((b, bi) => ({
        text: String(b),
        options: { bullet: true, paraSpaceAfter: 10, breakLine: bi < s.bullets.length - 1 },
      }));
      slide.addText(items, {
        x: 0.75, y: topY, w: 11.8, h: Math.max(2.0, 6.6 - topY), fontFace: THEME.bodyFontFace, fontSize: 16, color: pal.dk1, valign: "top", isTextBox: true, margin: 0,
      });
    }
    slide.addText(`${idx + 1} / ${deck.slides.length}`, {
      x: 11.4, y: 6.95, w: 1.2, h: 0.3, align: "right", fontFace: THEME.bodyFontFace, fontSize: 10, color: "94A3B8", isTextBox: true, margin: 0,
    });
  }
  if (s.notes) slide.addNotes(String(s.notes));
});

await pres.writeFile({ fileName: outFile });
try { await applyTheme(outFile, THEME); } catch {}

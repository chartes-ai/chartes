import fs from "fs";
import {
  Document, Packer, Paragraph, TextRun, HeadingLevel, Table, TableRow, TableCell,
  WidthType, ShadingType, BorderStyle, AlignmentType, Header, Footer, PageNumber,
  LevelFormat, PageBreak,
} from "docx";

const [, , inFile, outFile] = process.argv;
const input = JSON.parse(fs.readFileSync(inFile, "utf8"));
const title = String(input.title || "Document");
const md = String(input.content || "").replace(/\r\n/g, "\n");

const PRIMARY = "141615";
const ACCENT = "1E6F5C";
const MUTED = "52525B";
const BORDER_HEX = "CBD5E1";

function runsFromInline(txt, baseOpts = {}) {
  const parts = String(txt).split(/(\*\*[^*]+\*\*|\*[^*]+\*|`[^`]+`)/g).filter(Boolean);
  return parts.map((p) => {
    if (p.startsWith("**") && p.endsWith("**")) {
      return new TextRun({ text: p.slice(2, -2), bold: true, font: "Calibri", size: 22, color: PRIMARY, ...baseOpts });
    }
    if (p.startsWith("*") && p.endsWith("*") && p.length > 2) {
      return new TextRun({ text: p.slice(1, -1), italics: true, font: "Calibri", size: 22, color: MUTED, ...baseOpts });
    }
    if (p.startsWith("`") && p.endsWith("`")) {
      return new TextRun({ text: p.slice(1, -1), font: "Consolas", size: 20, color: ACCENT, shading: { type: ShadingType.CLEAR, fill: "F1F5F9" } });
    }
    return new TextRun({ text: p, font: "Calibri", size: 22, color: "27272A", ...baseOpts });
  });
}

const cellBorder = { style: BorderStyle.SINGLE, size: 4, color: BORDER_HEX };
const cellBorders = { top: cellBorder, bottom: cellBorder, left: cellBorder, right: cellBorder };

const children = [];
const lines = md.split("\n");
let tableBuf = [];
let inCode = false;
let codeBuf = [];

const flushTable = () => {
  if (!tableBuf.length) return;
  const rows = tableBuf.filter((r) => !r.every((c) => /^:?-{2,}:?$/.test(c.trim())));
  if (!rows.length) { tableBuf = []; return; }
  const cols = rows[0].length;
  const totalW = 9360; // US Letter 8.5" - 2" margins = 6.5" = 9360 DXA
  const baseW = Math.floor(totalW / Math.max(1, cols));
  const colWidths = Array.from({ length: cols }, (_, i) => (i === cols - 1 ? totalW - baseW * (cols - 1) : baseW));

  const tRows = rows.map((r, ri) => new TableRow({
    tableHeader: ri === 0,
    children: Array.from({ length: cols }, (_, ci) => new TableCell({
      borders: cellBorders,
      width: { size: colWidths[ci], type: WidthType.DXA },
      shading: ri === 0
        ? { type: ShadingType.CLEAR, fill: "18181B" }
        : (ri % 2 === 0 ? { type: ShadingType.CLEAR, fill: "F8FAFC" } : undefined),
      margins: { top: 90, bottom: 90, left: 130, right: 130 },
      children: [new Paragraph({
        spacing: { before: 0, after: 0 },
        children: ri === 0
          ? [new TextRun({ text: String(r[ci] || ""), bold: true, font: "Calibri", size: 20, color: "FFFFFF" })]
          : runsFromInline(String(r[ci] || ""), { size: 20 }),
      })],
    })),
  }));
  children.push(new Table({ width: { size: totalW, type: WidthType.DXA }, columnWidths: colWidths, rows: tRows }));
  children.push(new Paragraph({ spacing: { after: 140 } }));
  tableBuf = [];
};

const flushCode = () => {
  if (!codeBuf.length) return;
  children.push(new Paragraph({
    spacing: { before: 100, after: 140 },
    indent: { left: 220, right: 220 },
    border: { top: cellBorder, bottom: cellBorder, left: cellBorder, right: cellBorder },
    shading: { type: ShadingType.CLEAR, fill: "F4F4F5" },
    children: codeBuf.flatMap((ln, idx) => idx === 0
      ? [new TextRun({ text: ln, font: "Consolas", size: 19, color: PRIMARY })]
      : [new TextRun({ break: 1, text: ln, font: "Consolas", size: 19, color: PRIMARY })]),
  }));
  codeBuf = [];
};

for (const raw of lines) {
  const s = raw.trim();
  if (s.startsWith("```")) {
    flushTable();
    if (!inCode) { inCode = true; codeBuf = []; }
    else { flushCode(); inCode = false; }
    continue;
  }
  if (inCode) { codeBuf.push(raw); continue; }

  if (s.startsWith("|") && s.endsWith("|")) {
    tableBuf.push(s.slice(1, -1).split("|").map((x) => x.trim()));
    continue;
  } else flushTable();

  if (!s) continue;
  if (s === "---" || s === "***") {
    children.push(new Paragraph({ children: [new PageBreak()] }));
  } else if (s.startsWith("# ")) {
    children.push(new Paragraph({
      heading: HeadingLevel.HEADING_1,
      spacing: { before: 160, after: 140 },
      keepNext: true,
      children: [new TextRun({ text: s.slice(2), font: "Georgia", size: 40, bold: true, color: PRIMARY })],
    }));
  } else if (s.startsWith("## ")) {
    children.push(new Paragraph({
      heading: HeadingLevel.HEADING_2,
      spacing: { before: 260, after: 110 },
      keepNext: true,
      children: [new TextRun({ text: s.slice(3), font: "Georgia", size: 28, bold: true, color: PRIMARY })],
    }));
  } else if (s.startsWith("### ")) {
    children.push(new Paragraph({
      heading: HeadingLevel.HEADING_3,
      spacing: { before: 180, after: 80 },
      keepNext: true,
      children: [new TextRun({ text: s.slice(4), font: "Calibri", size: 24, bold: true, color: ACCENT })],
    }));
  } else if (s.startsWith("> ")) {
    children.push(new Paragraph({
      spacing: { before: 110, after: 140 },
      indent: { left: 320, right: 160 },
      border: { left: { style: BorderStyle.SINGLE, size: 18, color: ACCENT, space: 10 } },
      shading: { type: ShadingType.CLEAR, fill: "F4F6F5" },
      children: runsFromInline(s.slice(2), { italics: true, color: MUTED }),
    }));
  } else if (/^\d+\.\s+/.test(s)) {
    children.push(new Paragraph({
      numbering: { reference: "ws-numbers", level: 0 },
      spacing: { after: 70 },
      children: runsFromInline(s.replace(/^\d+\.\s+/, "")),
    }));
  } else if (/^[-*]\s+/.test(s)) {
    children.push(new Paragraph({
      numbering: { reference: "ws-bullets", level: 0 },
      spacing: { after: 70 },
      children: runsFromInline(s.replace(/^[-*]\s+/, "")),
    }));
  } else {
    children.push(new Paragraph({ spacing: { after: 130, line: 276 }, children: runsFromInline(s) }));
  }
}
flushTable();
if (inCode) flushCode();

const doc = new Document({
  creator: "Workspace",
  title,
  styles: {
    default: { document: { run: { font: "Calibri", size: 22, color: "27272A" } } },
    paragraphStyles: [
      { id: "Heading1", name: "Heading 1", basedOn: "Normal", next: "Normal", quickFormat: true, run: { font: "Georgia", size: 40, bold: true, color: PRIMARY }, paragraph: { spacing: { before: 160, after: 140 }, outlineLevel: 0 } },
      { id: "Heading2", name: "Heading 2", basedOn: "Normal", next: "Normal", quickFormat: true, run: { font: "Georgia", size: 28, bold: true, color: PRIMARY }, paragraph: { spacing: { before: 260, after: 110 }, outlineLevel: 1 } },
      { id: "Heading3", name: "Heading 3", basedOn: "Normal", next: "Normal", quickFormat: true, run: { font: "Calibri", size: 24, bold: true, color: ACCENT }, paragraph: { spacing: { before: 180, after: 80 }, outlineLevel: 2 } },
    ],
  },
  numbering: {
    config: [
      {
        reference: "ws-bullets",
        levels: [{ level: 0, format: LevelFormat.BULLET, text: "•", alignment: AlignmentType.LEFT, style: { paragraph: { indent: { left: 600, hanging: 280 } } } }],
      },
      {
        reference: "ws-numbers",
        levels: [{ level: 0, format: LevelFormat.DECIMAL, text: "%1.", alignment: AlignmentType.LEFT, style: { paragraph: { indent: { left: 600, hanging: 280 } } } }],
      },
    ],
  },
  sections: [{
    properties: {
      page: {
        size: { width: 12240, height: 15840 }, // US Letter
        margin: { top: 1440, right: 1440, bottom: 1440, left: 1440 },
      },
    },
    headers: {
      default: new Header({
        children: [new Paragraph({
          alignment: AlignmentType.RIGHT,
          children: [new TextRun({ text: title, font: "Calibri", size: 18, color: "71717A" })],
        })],
      }),
    },
    footers: {
      default: new Footer({
        children: [new Paragraph({
          alignment: AlignmentType.CENTER,
          children: [
            new TextRun({ text: "Page ", font: "Calibri", size: 18, color: "71717A" }),
            new TextRun({ children: [PageNumber.CURRENT], font: "Calibri", size: 18, color: "71717A" }),
          ],
        })],
      }),
    },
    children,
  }],
});

const buf = await Packer.toBuffer(doc);
fs.writeFileSync(outFile, buf);

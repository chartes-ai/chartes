import fs from "fs";
import { Document, Packer, Paragraph, TextRun, HeadingLevel, Table, TableRow, TableCell, WidthType, ShadingType, BorderStyle, AlignmentType, Header, Footer, PageNumber, LevelFormat } from "docx";

const [,, inFile, outFile] = process.argv;
const input = JSON.parse(fs.readFileSync(inFile, "utf8"));
const title = String(input.title || "Document");
const md = String(input.content || "").replace(/\r\n/g, "\n");

function runsFromInline(txt) {
  const parts = String(txt).split(/(\*\*[^*]+\*\*|`[^`]+`)/g).filter(Boolean);
  return parts.map((p) => {
    if (p.startsWith("**") && p.endsWith("**")) return new TextRun({ text: p.slice(2, -2), bold: true, font: "Calibri", size: 22 });
    if (p.startsWith("`") && p.endsWith("`")) return new TextRun({ text: p.slice(1, -1), font: "Courier New", size: 20, color: "C86432" });
    return new TextRun({ text: p, font: "Calibri", size: 22 });
  });
}

const children = [];
const lines = md.split("\n");
let tableBuf = [];
const flushTable = () => {
  if (!tableBuf.length) return;
  const rows = tableBuf.filter((r) => !r.every((c) => /^:?-{2,}:?$/.test(c.trim())));
  if (!rows.length) { tableBuf = []; return; }
  const cols = rows[0].length;
  const totalW = 9360;
  const colW = Math.floor(totalW / Math.max(1, cols));
  const colWidths = Array(cols).fill(colW);
  const tRows = rows.map((r, ri) => new TableRow({
    children: Array.from({ length: cols }, (_, ci) => new TableCell({
      width: { size: colW, type: WidthType.DXA },
      shading: ri === 0 ? { type: ShadingType.CLEAR, fill: "1E2761" } : (ri % 2 === 0 ? { type: ShadingType.CLEAR, fill: "F8FAFC" } : undefined),
      margins: { top: 80, bottom: 80, left: 120, right: 120 },
      children: [new Paragraph({
        children: [new TextRun({ text: String(r[ci] || ""), bold: ri === 0, font: "Calibri", size: 20, color: ri === 0 ? "FFFFFF" : "1E293B" })],
      })],
    })),
  }));
  children.push(new Table({ width: { size: totalW, type: WidthType.DXA }, columnWidths: colWidths, rows: tRows }));
  children.push(new Paragraph({ spacing: { after: 120 } }));
  tableBuf = [];
};

for (const raw of lines) {
  const s = raw.trim();
  if (s.startsWith("|") && s.endsWith("|")) {
    tableBuf.push(s.slice(1, -1).split("|").map((x) => x.trim()));
    continue;
  } else flushTable();

  if (!s) continue;
  if (s.startsWith("# ")) {
    children.push(new Paragraph({ heading: HeadingLevel.HEADING_1, spacing: { before: 240, after: 120 }, keepNext: true, children: [new TextRun({ text: s.slice(2), font: "Cambria", size: 36, bold: true, color: "1E2761" })] }));
  } else if (s.startsWith("## ")) {
    children.push(new Paragraph({ heading: HeadingLevel.HEADING_2, spacing: { before: 220, after: 100 }, keepNext: true, children: [new TextRun({ text: s.slice(3), font: "Cambria", size: 28, bold: true, color: "1E2761" })] }));
  } else if (s.startsWith("### ")) {
    children.push(new Paragraph({ heading: HeadingLevel.HEADING_3, spacing: { before: 180, after: 80 }, keepNext: true, children: [new TextRun({ text: s.slice(4), font: "Cambria", size: 24, bold: true, color: "334155" })] }));
  } else if (s.startsWith("> ")) {
    children.push(new Paragraph({
      spacing: { before: 100, after: 120 },
      indent: { left: 360 },
      border: { left: { style: BorderStyle.SINGLE, size: 18, color: "C86432", space: 8 } },
      shading: { type: ShadingType.CLEAR, fill: "F8FAFC" },
      children: runsFromInline(s.slice(2)),
    }));
  } else if (/^[-*]\s+/.test(s)) {
    children.push(new Paragraph({ numbering: { reference: "chartes-bullets", level: 0 }, spacing: { after: 60 }, children: runsFromInline(s.replace(/^[-*]\s+/, "")) }));
  } else {
    children.push(new Paragraph({ spacing: { after: 120 }, children: runsFromInline(s) }));
  }
}
flushTable();

const doc = new Document({
  creator: "Chartes Deliverables",
  title,
  numbering: {
    config: [{
      reference: "chartes-bullets",
      levels: [{ level: 0, format: LevelFormat.BULLET, text: "•", alignment: AlignmentType.LEFT, style: { paragraph: { indent: { left: 540, hanging: 260 } } } }],
    }],
  },
  sections: [{
    properties: { page: { size: { width: 12240, height: 15840 }, margin: { top: 1440, right: 1440, bottom: 1440, left: 1440 } } },
    headers: { default: new Header({ children: [new Paragraph({ alignment: AlignmentType.RIGHT, children: [new TextRun({ text: title, font: "Calibri", size: 18, color: "64748B" })] })] }) },
    footers: { default: new Footer({ children: [new Paragraph({ alignment: AlignmentType.CENTER, children: [new TextRun({ text: "Page ", font: "Calibri", size: 18, color: "64748B" }), new TextRun({ children: [PageNumber.CURRENT], font: "Calibri", size: 18, color: "64748B" })] })] }) },
    children,
  }],
});

const buf = await Packer.toBuffer(doc);
fs.writeFileSync(outFile, buf);

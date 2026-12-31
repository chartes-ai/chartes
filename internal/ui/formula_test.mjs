// Usage: node formula_test.mjs  (extracts the engine from index.html beside it)
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';
const here = dirname(fileURLToPath(import.meta.url));
const src = process.argv[2] ? readFileSync(process.argv[2], 'utf8') : readFileSync(join(here, 'index.html'), 'utf8');
const m = /\/\* chartes-formula:begin[\s\S]*?\/\* chartes-formula:end \*\//.exec(src);
if (!m) { console.error('formula block not found'); process.exit(1); }
const ChartesFormula = new Function(m[0] + '\nreturn ChartesFormula;')();

// A workbook the way an agent writes one: row 1 is the header.
const book = {
  Fleet: [
    ['Host', 'Kernel', 'Status', 'Pending', 'Last patched', 'Cost ($)'],
    ['pebbles', '6.17', 'Current', 0, '2026-12-28', 120],
    ['bambam', '6.14', 'Behind', 12, '2026-11-02', 80.5],
    ['dino', '6.17', 'Current', 3, '2026-12-30', 40],
    ['wilma', '6.8', 'Behind', 41, '2026-09-15', ''],
    ['betty', '', 'Unknown', '', '', 10],
  ],
  Rates: [['Tier', 'Rate'], [0, 0.1], [10, 0.2], [40, 0.35]],
  'My Notes': [['k', 'v'], ['alpha', 7]],
};
function cellOf(sheetName, cur, col, row, st) {
  const name = sheetName == null ? cur : Object.keys(book).find(k => k.toLowerCase() === String(sheetName).toLowerCase());
  const g = book[name]; if (!g) return '';
  const raw = (g[row - 1] || [])[col]; if (raw == null) return '';
  if (typeof raw !== 'string' || !raw.startsWith('=')) return raw;
  const key = name + ':' + col + ':' + row;
  if (st.busy.has(key)) return '#CYCLE';
  st.busy.add(key); const v = run(raw.slice(1), name, st); st.busy.delete(key); return v;
}
function run(expr, cur = 'Fleet', st = { busy: new Set() }) {
  return ChartesFormula.evaluate(expr, {
    dims: sh => { const name = sh == null ? cur : Object.keys(book).find(k => k.toLowerCase() === String(sh).toLowerCase()); return book[name] ? { rows: book[name].length, cols: book[name][0].length } : null; },
    cell: (sh, c, r) => cellOf(sh, cur, c, r, st),
  });
}
let bad = 0, n = 0;
function eq(expr, want) {
  n++; let got = run(expr);
  if (typeof got === 'number' && typeof want === 'number') { if (Math.abs(got - want) < 1e-9) return; }
  else if (got === want) return;
  bad++; console.error(`FAIL =${expr}\n   got  ${JSON.stringify(got)}\n   want ${JSON.stringify(want)}`);
}

// what the old evaluator already did
eq('SUM(D2:D6)', 56); eq('AVERAGE(D2:D5)', 14); eq('MIN(F2:F6)', 10); eq('MAX(D2:D6)', 41); eq('COUNT(D2:D6)', 4);
eq('D3*F3', 966); eq('(D3+D4)/3', 5); eq('F2/$F$3', 120 / 80.5); eq('SUM(Rates!B2:B4)', 0.65); eq("'My Notes'!B2+1", 8); eq('Rates!B3*100', 20);
eq('-D3+2^3', -4); eq('50%*F2', 60); eq('1e2+1', 101);
// conditionals and counting: the formulas a status sheet is made of
eq('COUNTIF(C2:C6,"Behind")', 2); eq('COUNTIF(C:C,"current")', 2); eq('COUNTIF(D2:D6,">0")', 3); eq('COUNTIF(D2:D6,">="&D4)', 3);
eq('COUNTIF(C2:C6,"<>Current")', 3); eq('COUNTIF(A2:A6,"b*")', 2); eq('COUNTIF(B2:B6,"")', 1); eq('COUNTIF(B2:B6,6.17)', 2);
eq('COUNTIFS(C2:C6,"Behind",D2:D6,">20")', 1); eq('COUNTA(A2:A6)', 5); eq('COUNTA(E2:E6)', 4); eq('COUNTBLANK(D2:D6)', 1);
eq('SUMIF(C2:C6,"Behind",D2:D6)', 53); eq('SUMIF(D2:D6,">10")', 53); eq('SUMIFS(F2:F6,C2:C6,"Current",D2:D6,"<5")', 160);
eq('AVERAGEIF(C2:C6,"Current",F2:F6)', 80); eq('MAXIFS(D2:D6,C2:C6,"Current")', 3); eq('MINIFS(D2:D6,C2:C6,"Behind")', 12);
eq('IF(D3>10,"Patch now","OK")', 'Patch now'); eq('IF(D2=0,"Clean",D2)', 'Clean'); eq('IF(C4="current",1,0)', 1); eq('IF(C4<>"Current",1,0)', 0);
eq('IF(AND(D3>0,C3="Behind"),"Y","N")', 'Y'); eq('IF(OR(D2>0,C2="Behind"),"Y","N")', 'N'); eq('IF(NOT(D2),"zero","some")', 'zero');
eq('IFS(D5>40,"Critical",D5>10,"High",TRUE,"Low")', 'Critical'); eq('IF(D2>0,"x","")', ''); eq('IF(D6="","n/a",D6)', 'n/a');
eq('SWITCH(C2,"Current","ok","Behind","late","?")', 'ok'); eq('SWITCH(C6,"Current","ok","Behind","late","?")', '?');
eq('COUNTIF(C2:C6,"Current")/COUNTA(C2:C6)', 0.4); eq('ROUND(COUNTIF(C2:C6,"Current")/COUNTA(A2:A6)*100,1)', 40);
eq('D2=0', 'TRUE'); eq('D3<D2', 'FALSE'); eq('"a"&"b"&D3', 'ab12'); eq('A2&" ("&C2&")"', 'pebbles (Current)');
// errors are Excel's, and they can be caught
eq('D3/D2', '#DIV/0!'); eq('IFERROR(D3/D2,"n/a")', 'n/a'); eq('IFERROR(D3/D4,0)', 4); eq('NOPE(1)', '#NAME?'); eq('A2*2', '#VALUE!');
eq('Missing!A1', '#REF!'); eq('SUM(D2:D6', '#ERR'); eq('ISERROR(D3/D2)', 'TRUE'); eq('ISBLANK(D6)', 'TRUE'); eq('ISNUMBER(D3)', 'TRUE'); eq('ISTEXT(A2)', 'TRUE');
eq('AVERAGE(B6:B6)', '#DIV/0!'); eq('VLOOKUP("nobody",A2:F6,3,FALSE)', '#N/A'); eq('IFNA(VLOOKUP("nobody",A2:F6,3,FALSE),"none")', 'none');
// lookups
eq('VLOOKUP("dino",A2:F6,4,FALSE)', 3); eq('VLOOKUP("DINO",A:F,3,0)', 'Current'); eq('VLOOKUP(D5,Rates!A2:B4,2)', 0.35); eq('VLOOKUP(D3,Rates!A2:B4,2,TRUE)', 0.2);
eq('INDEX(A2:A6,MATCH("wilma",A2:A6,0))', 'wilma'); eq('INDEX(A2:F6,3,3)', 'Current'); eq('MATCH(41,D2:D6,0)', 4); eq('XLOOKUP("bambam",A2:A6,D2:D6)', 12); eq('XLOOKUP("x",A2:A6,D2:D6,"-")', '-');
// math and text
eq('ROUND(2.5,0)', 3); eq('ROUND(-2.5,0)', -3); eq('ROUND(1.005,2)', 1.01); eq('ROUNDUP(1.21,1)', 1.3); eq('ROUNDDOWN(1.29,1)', 1.2); eq('INT(-1.5)', -2); eq('MOD(-1,3)', 2); eq('ABS(-4)', 4);
eq('SUMPRODUCT(D2:D4,F2:F4)', 12 * 80.5 + 120); eq('MEDIAN(D2:D5)', 7.5); eq('POWER(2,10)', 1024); eq('SQRT(-1)', '#NUM!');
eq('UPPER(A2)', 'PEBBLES'); eq('LEFT(A2,3)', 'peb'); eq('RIGHT(A2,2)', 'es'); eq('MID(A2,2,3)', 'ebb'); eq('LEN(A2)', 7); eq('TRIM("  a   b ")', 'a b');
eq('TEXTJOIN(", ",TRUE,A2:A4)', 'pebbles, bambam, dino'); eq('CONCAT(A2,"-",D3)', 'pebbles-12'); eq('SUBSTITUTE(A3,"bam","x")', 'xx'); eq('SEARCH("BB",A2)', 3);
eq('TEXT(0.256,"0.0%")', '25.6%'); eq('TEXT(1234.5,"$#,##0.00")', '$1,234.50'); eq('TEXT(E2,"mmm d, yyyy")', 'Dec 28, 2026'); eq('"say ""hi"""', 'say "hi"');
// dates held as ISO text
eq('E4-E2', 2); eq('DAYS(E2,E3)', 56); eq('YEAR(E3)', 2026); eq('MONTH(E3)', 11); eq('DAY(E3)', 2); eq('DATE(2026,12,31)-E4', 1); eq('DATE(2027,1,15)', '2027-01-15');
eq('EDATE(E2,2)', '2027-02-28'); eq('EOMONTH(E3,0)', '2026-11-30'); eq('DATEDIF(E5,E2,"M")', 3); eq('IF(E3<DATE(2026,12,1),"Stale","Fresh")', 'Stale');
eq('COUNTIF(E2:E6,">=2026-12-01")', 2); eq('IF(TODAY()-E5>30,"Overdue","OK")', 'Overdue'); eq('MAX(E2:E6)', 0);
// reference shapes
eq('sum(d2:d6)', 56); eq('SUM(D2:D3,D5,1)', 54); eq('SUM($D$2:$D$6)', 56); eq('SUM(D:D)', 56); eq('SUM(D2:D900)', 56); eq('E6', 0); eq('IF(1;2;3)', 2);

// chains longer than the old depth cap, and real cycles
book.Chain = [['n']]; for (let i = 2; i <= 400; i++) book.Chain.push([i === 2 ? 1 : `=A${i - 1}+1`]);
n++; { const got = run('A400', 'Chain'); if (got !== 399) { bad++; console.error('FAIL chain: got', got); } }
book.Loop = [['a', 'b'], ['=B2+1', '=A2+1']];
n++; { const got = run('A2', 'Loop'); if (got !== '#CYCLE') { bad++; console.error('FAIL cycle: got', got); } }

console.log(bad ? `${bad} of ${n} failed` : `ok: ${n} formula checks`);
process.exit(bad ? 1 : 0);

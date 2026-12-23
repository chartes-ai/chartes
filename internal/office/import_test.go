package office

import (
	"encoding/json"
	"testing"
)

func TestXLSXRoundTripPreservesFormulas(t *testing.T) {
	in := `{"sheets":[{"name":"Budget","columns":["Item","Units","Unit Cost","Total"],"rows":[["Licenses",10,25,"=B2*C2"],["Total","","","=SUM(D2:D2)"]]}]}`
	xlsxBytes, err := BuildXLSX(in)
	if err != nil {
		t.Fatalf("BuildXLSX failed: %v", err)
	}
	parsedJSON, err := ParseXLSX(xlsxBytes)
	if err != nil {
		t.Fatalf("ParseXLSX failed: %v", err)
	}
	var wb Workbook
	if err := json.Unmarshal([]byte(parsedJSON), &wb); err != nil {
		t.Fatalf("unmarshal parsed workbook: %v", err)
	}
	if len(wb.Sheets) != 1 || wb.Sheets[0].Name != "Budget" {
		t.Fatalf("unexpected sheets: %+v", wb.Sheets)
	}
	if len(wb.Sheets[0].Rows) != 2 {
		t.Fatalf("expected 2 data rows, got %d", len(wb.Sheets[0].Rows))
	}
	if got := wb.Sheets[0].Rows[0][3]; got != "=B2*C2" {
		t.Fatalf("expected formula =B2*C2, got %#v", got)
	}
	if got := wb.Sheets[0].Rows[1][3]; got != "=SUM(D2:D2)" {
		t.Fatalf("expected formula =SUM(D2:D2), got %#v", got)
	}
}

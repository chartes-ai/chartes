package office

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExcelFormulaPrefixesNewerFunctions(t *testing.T) {
	cases := map[string]string{
		`IFS(A1>1,"a",TRUE,"b")`:                  `_xlfn.IFS(A1>1,"a",TRUE,"b")`,
		`ifs(A1>1,1,TRUE,2)+maxifs(B:B,C:C,"x")`:  `_xlfn.IFS(A1>1,1,TRUE,2)+_xlfn.MAXIFS(B:B,C:C,"x")`,
		`IF(A1>1,"IFS(","no")`:                    `IF(A1>1,"IFS(","no")`,
		`COUNTIFS(A:A,"x")+SUMIFS(B:B,A:A,"x")`:   `COUNTIFS(A:A,"x")+SUMIFS(B:B,A:A,"x")`,
		`IFERROR(XLOOKUP(A1,B:B,C:C),"")`:         `IFERROR(_xlfn.XLOOKUP(A1,B:B,C:C),"")`,
		`_xlfn.IFS(A1,1)`:                         `_xlfn.IFS(A1,1)`,
		`TEXTJOIN(", ",TRUE,A2:A4)&CONCAT(A1,B1)`: `_xlfn.TEXTJOIN(", ",TRUE,A2:A4)&_xlfn.CONCAT(A1,B1)`,
		`CONCATENATE(A1,B1)+NETWORKDAYS(A1,B1)`:   `CONCATENATE(A1,B1)+NETWORKDAYS(A1,B1)`,
		`SUM(D2:D6)/Rates!B2`:                     `SUM(D2:D6)/Rates!B2`,
	}
	for in, want := range cases {
		if got := excelFormula(in); got != want {
			t.Errorf("excelFormula(%q) = %q, want %q", in, got, want)
		}
		if got := typedFormula(excelFormula(in)); !strings.EqualFold(got, typedFormula(in)) {
			t.Errorf("round trip of %q gave %q", in, got)
		}
	}
}

func TestXLSXRoundTripNewerFunctions(t *testing.T) {
	in := `{"sheets":[{"name":"Fleet","columns":["Host","Pending","Flag"],"rows":[["pebbles",12,"=IFS(B2>10,\"High\",TRUE,\"Low\")"]]}]}`
	xlsxBytes, err := BuildXLSX(in)
	if err != nil {
		t.Fatalf("BuildXLSX failed: %v", err)
	}
	parsed, err := ParseXLSX(xlsxBytes)
	if err != nil {
		t.Fatalf("ParseXLSX failed: %v", err)
	}
	var wb Workbook
	if err := json.Unmarshal([]byte(parsed), &wb); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := wb.Sheets[0].Rows[0][2]; got != `=IFS(B2>10,"High",TRUE,"Low")` {
		t.Fatalf("formula after round trip = %#v", got)
	}
}

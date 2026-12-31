package ui

import (
	"bytes"
	"regexp"
	"testing"
)

var formulaBlock = regexp.MustCompile(`(?s)/\* chartes-formula:begin.*?/\* chartes-formula:end \*/`)

// The workspace page and the MCP app page each carry the sheet formula
// engine inline. Both must carry the same one, or a sheet shows different
// numbers depending on where it is opened. formula_test.mjs (run with node)
// checks what the engine computes.
func TestFormulaEngineSameInBothPages(t *testing.T) {
	a, b := formulaBlock.Find(IndexHTML), formulaBlock.Find(MCPAppHTML)
	if a == nil || b == nil {
		t.Fatal("formula engine block missing from index.html or mcp_app.html")
	}
	if !bytes.Equal(a, b) {
		t.Fatal("formula engine differs between index.html and mcp_app.html")
	}
}

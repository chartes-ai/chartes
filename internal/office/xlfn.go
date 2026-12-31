package office

import (
	"regexp"
	"strings"
)

// Functions added after Excel 2007 are stored in the file with an "_xlfn."
// prefix. Excel shows #NAME? for a bare IFS( or XLOOKUP( in a workbook it
// did not write itself, until someone re-enters the cell.
var xlfnCall = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_.])(IFS|SWITCH|IFNA|XOR|XLOOKUP|XMATCH|TEXTJOIN|CONCAT|MAXIFS|MINIFS|DAYS|ISOWEEKNUM|NUMBERVALUE|STDEV\.S|STDEV\.P|VAR\.S|VAR\.P|RANK\.EQ|RANK\.AVG|PERCENTILE\.INC|PERCENTILE\.EXC|QUARTILE\.INC|QUARTILE\.EXC|MODE\.SNGL|CEILING\.MATH|FLOOR\.MATH)\(`)

var xlfnPrefix = regexp.MustCompile(`(?i)_xlfn\.(_xlws\.)?`)

// outsideStrings applies fn to the parts of a formula that are not inside a
// "double-quoted" string literal.
func outsideStrings(formula string, fn func(string) string) string {
	parts := strings.Split(formula, `"`)
	for i := 0; i < len(parts); i += 2 {
		parts[i] = fn(parts[i])
	}
	return strings.Join(parts, `"`)
}

// excelFormula rewrites a formula as typed (no leading "=") into the form
// Excel expects inside <f>.
func excelFormula(formula string) string {
	return outsideStrings(formula, func(s string) string {
		return xlfnCall.ReplaceAllStringFunc(s, func(m string) string {
			sub := xlfnCall.FindStringSubmatch(m)
			return sub[1] + "_xlfn." + strings.ToUpper(sub[2]) + "("
		})
	})
}

// typedFormula is the reverse: the formula as a person would type it.
func typedFormula(formula string) string {
	return outsideStrings(formula, func(s string) string {
		return xlfnPrefix.ReplaceAllString(s, "")
	})
}

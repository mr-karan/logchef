package logchefql

import (
	"strings"
	"testing"
)

// positionCaseInsensitive folds ASCII letters only, so a value with other
// letters needs the UTF-8 form.
func TestContainsFoldsNonASCII(t *testing.T) {
	schema := &Schema{Columns: []ColumnInfo{{Name: "body", Type: "String"}}}
	for query, want := range map[string]string{
		`body~"zahlung"`: "positionCaseInsensitive(`body`, 'zahlung') > 0",
		`body~"MÜLLER"`:  "positionCaseInsensitiveUTF8(`body`, 'MÜLLER') > 0",
		`body!~"ZOË"`:    "positionCaseInsensitiveUTF8(`body`, 'ZOË') = 0",
	} {
		result := TranslateWithOptions(query, schema, TranslateOptions{})
		if !result.Valid || !strings.Contains(result.SQL, want) {
			t.Errorf("%s: got %q, want %q", query, result.SQL, want)
		}
	}
}

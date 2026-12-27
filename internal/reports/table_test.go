package reports

import "testing"

func TestKindOfUnwrapsTypes(t *testing.T) {
	t.Parallel()
	for chType, want := range map[string]columnKind{
		"Date":                           columnDate,
		"Nullable(Date32)":               columnDate,
		"LowCardinality(Date)":           columnDate,
		"LowCardinality(Nullable(Date))": columnDate,
		"DateTime":                       columnInstant,
		"DateTime64(3, 'UTC')":           columnInstant,
		"LowCardinality(Nullable(DateTime('UTC')))": columnInstant,
		"Array(Date)":                 columnOther,
		"LowCardinality(String)":      columnOther,
		"Map(String, Nullable(Date))": columnOther,
	} {
		if got := kindOf(chType); got != want {
			t.Errorf("kindOf(%q) = %d, want %d", chType, got, want)
		}
	}
}

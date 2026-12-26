package util

import (
	"math"
	"strconv"
	"testing"
)

func TestCSVValueNumbers(t *testing.T) {
	for _, tc := range []struct {
		value any
		want  string
	}{
		{float64(1000000), "1000000"},
		{float64(123456789), "123456789"},
		{-1234567.25, "-1234567.25"},
		{0.00001, "0.00001"},
		{21.5, "21.5"},
		{float64(0), "0"},
		{float32(16777216), "16777216"},
		{float32(0.1), "0.1"},
		{uint64(math.MaxUint64), "18446744073709551615"},
		// Past the range where JSON writes plain decimals.
		{1e300, "1e+300"},
		{1e-20, "1e-20"},
		{math.NaN(), "NaN"},
		{math.Inf(1), "+Inf"},
		{math.Inf(-1), "-Inf"},
		{[]any{float64(1000000), float32(0.1)}, "[1000000,0.1]"},
		{map[string]any{"n": float64(123456789)}, `{"n":123456789}`},
	} {
		if got := CSVValue(tc.value); got != tc.want {
			t.Errorf("CSVValue(%T %v) = %q, want %q", tc.value, tc.value, got, tc.want)
		}
	}
}

func TestCSVValueFloatsReadBackExactly(t *testing.T) {
	for _, v := range []float64{1.0 / 3, 9007199254740993, 1234567890.123456, math.MaxFloat64, math.SmallestNonzeroFloat64} {
		if got, err := strconv.ParseFloat(CSVValue(v), 64); err != nil || got != v {
			t.Errorf("CSVValue(%v) reads back as %v, %v", v, got, err)
		}
	}
}

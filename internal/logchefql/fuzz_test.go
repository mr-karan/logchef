package logchefql

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

var logchefQLFuzzSeeds = []string{
	"",
	"   \t\n  ",
	`level="error"`,
	`level!='debug'`,
	`status>=500 and status<600`,
	`latency<=12.5 or active=true`,
	`user=null and retries!=0`,
	`msg~"timeout|refused" and msg!~"healthcheck"`,
	`(service="api" or service="worker") and level="error"`,
	`((a="1" and b="2") or (c="3" and (d="4" or e="5")))`,
	`@timestamp>"2025-01-01T00:00:00Z"`,
	`resource."service.name"="checkout" and attributes."http.status_code">=500`,
	`body.'user.id'="u-1" and payload.nested.deep="val"`,
	`msg="quote \"here\" and \\backslash and | pipe"`,
	`msg='single \'quote\' and "double" and | pipe'`,
	`_msg="GET /api/v1/health"`,
	`level="error" | timestamp level service message`,
	`level="error" | resource."service.name" attributes."http.method"`,
	`| timestamp message`,
	`level="error" | count()`,
	`level="error" | count() by service`,
	`level="error" | count() by service, time(5m)`,
	`level="error" | count() as errors, avg(latency) as p_avg by service, time | sort errors desc | limit 20`,
	`| sum(bytes), min(latency), max(latency) by env | sort env asc | limit 10`,
	`level="error" | count() by time(1m) | limit 100`,
	// Edge and malformed inputs.
	`|`,
	`(((`,
	`a=`,
	`a="unterminated`,
	`a='unterminated`,
	`a=1 b=2`,
	`level="error" | count() by time(0s)`,
	`level="error" | unknown_fn()`,
	`level="error" | count() | sort missing`,
	"field=\"a\x00b\xffc\"",
	nestedParenQuery(maxParenNestingDepth),
	nestedParenQuery(maxParenNestingDepth + 1),
	strings.Repeat(" ", maxQueryLength+1),
	strings.Repeat("a", maxQueryLength+1),
}

func fuzzTestSchema() *Schema {
	return &Schema{
		Columns: []ColumnInfo{
			{Name: "timestamp", Type: "DateTime64(3)"},
			{Name: "level", Type: "LowCardinality(String)"},
			{Name: "service", Type: "String"},
			{Name: "env", Type: "String"},
			{Name: "message", Type: "String"},
			{Name: "msg", Type: "String"},
			{Name: "status", Type: "UInt16"},
			{Name: "latency", Type: "Float64"},
			{Name: "bytes", Type: "Int64"},
			{Name: "retries", Type: "Int32"},
			{Name: "active", Type: "Bool"},
			{Name: "user", Type: "Nullable(String)"},
			{Name: "attributes", Type: "Map(String, String)"},
			{Name: "resource", Type: "Map(String, String)"},
			{Name: "body", Type: "JSON"},
			{Name: "payload", Type: "JSON"},
		},
	}
}

func FuzzParseLogchefQL(f *testing.F) {
	for _, seed := range logchefQLFuzzSeeds {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, input string) {
		limitErr := checkQueryLimits(input)
		pq, parseErr := ParseLogchefQL(input)
		val := Validate(input)

		if len(input) > maxQueryLength {
			if parseErr == nil {
				t.Fatalf("ParseLogchefQL accepted overlong input (%d bytes)", len(input))
			}
			pe, ok := errors.AsType[*ParseError](parseErr)
			if !ok || pe.Code != ErrQueryTooLong {
				t.Fatalf("ParseLogchefQL overlong error = %v, want %s", parseErr, ErrQueryTooLong)
			}
			// Validate short-circuits blank (whitespace-only) queries before parsing,
			// so an overlong blank string is valid while any non-blank overlong string
			// must fail with ErrQueryTooLong.
			if strings.TrimSpace(input) == "" {
				if !val.Valid || val.Error != nil {
					t.Fatalf("Validate on overlong blank input = %+v, want Valid=true", val)
				}
			} else if val.Valid || val.Error == nil || val.Error.Code != ErrQueryTooLong {
				t.Fatalf("Validate overlong result = %+v, want %s", val, ErrQueryTooLong)
			}
			return
		}

		if limitErr != nil {
			if parseErr == nil {
				t.Fatalf("ParseLogchefQL accepted input rejected by checkQueryLimits (%s)", limitErr.Code)
			}
			if val.Valid || val.Error == nil || val.Error.Code != limitErr.Code {
				t.Fatalf("Validate limit error = %+v, want %s", val.Error, limitErr.Code)
			}
			return
		}

		if strings.TrimSpace(input) == "" {
			if !val.Valid || val.Error != nil {
				t.Fatalf("Validate(%q) = %+v, want Valid=true", input, val)
			}
			return
		}

		if parseErr != nil {
			if val.Valid {
				t.Fatalf("Validate(%q) returned Valid=true when ParseLogchefQL failed: %v", input, parseErr)
			}
			if val.Error == nil || val.Error.Code == "" || val.Error.Message == "" {
				t.Fatalf("Validate(%q) returned incomplete error: %+v", input, val.Error)
			}
		}

		if val.Valid {
			if val.Error != nil {
				t.Fatalf("Validate(%q) returned Valid=true with non-nil Error: %+v", input, val.Error)
			}
			if parseErr != nil || pq == nil {
				t.Fatalf("Validate(%q) returned Valid=true but ParseLogchefQL returned (%v, %v)", input, pq, parseErr)
			}
			ast := ConvertToAST(pq)
			_ = extractFieldsFromAST(ast)
			_ = extractConditionsFromAST(ast)
			_ = FilterItems(ast)

			stripped, stripErr := WithoutAggregation(input)
			if stripErr != nil {
				t.Fatalf("WithoutAggregation(%q) failed on valid query: %v", input, stripErr)
			}
			if sv := Validate(stripped); !sv.Valid {
				t.Fatalf("WithoutAggregation(%q) = %q is invalid: %+v", input, stripped, sv.Error)
			}
			_ = PinTimeWindow(input, "5m")
		} else if val.Error == nil || val.Error.Code == "" || val.Error.Message == "" {
			t.Fatalf("Validate(%q) returned Valid=false with incomplete error: %+v", input, val.Error)
		}
	})
}

func FuzzTranslateAllDialects(f *testing.F) {
	for _, seed := range logchefQLFuzzSeeds {
		f.Add(seed)
	}

	schema := fuzzTestSchema()
	logsqlOptsNoAgg := &LogsQLTranslateOptions{AllowAggregation: false}
	logsqlOptsAgg := &LogsQLTranslateOptions{AllowAggregation: true, Interval: "5m"}
	logqlOpts := LogQLTranslateOptions{
		Selector:     []LogQLMatcher{{Name: "app", Op: "=", Value: "api"}},
		Parser:       "json",
		StreamLabels: []string{"app", "env", "service"},
	}

	f.Fuzz(func(t *testing.T, input string) {
		val := Validate(input)

		sqlNoAgg := Translate(input, schema)
		sqlAgg := TranslateWithOptions(input, schema, TranslateOptions{AllowAggregation: true, Interval: "5m"})
		vlNoAgg := TranslateToLogsQL(input, logsqlOptsNoAgg)
		vlAgg := TranslateToLogsQL(input, logsqlOptsAgg)
		lokiLog := TranslateToLogQL(input, logqlOpts)
		lokiMetric := TranslateToLogQLMetric(input, logqlOpts, 300)

		checkResult := func(name string, valid bool, err *ParseError) {
			t.Helper()
			if valid && err != nil {
				t.Fatalf("%s(%q): Valid=true with non-nil Error %+v", name, input, err)
			}
			if !valid && (err == nil || err.Code == "" || err.Message == "") {
				t.Fatalf("%s(%q): Valid=false with incomplete Error %+v", name, input, err)
			}
		}
		checkResult("Translate", sqlNoAgg.Valid, sqlNoAgg.Error)
		checkResult("TranslateWithOptions", sqlAgg.Valid, sqlAgg.Error)
		checkResult("TranslateToLogsQL(noAgg)", vlNoAgg.Valid, vlNoAgg.Error)
		checkResult("TranslateToLogsQL(agg)", vlAgg.Valid, vlAgg.Error)
		checkResult("TranslateToLogQL", lokiLog.Valid, lokiLog.Error)
		checkResult("TranslateToLogQLMetric", lokiMetric.Valid, lokiMetric.Error)

		// If Validate fails (syntax, limit, or aggregation-rule error), every
		// dialect must reject the input with the same ParseError code.
		if !val.Valid {
			wantCode := val.Error.Code
			for _, tc := range []struct {
				name  string
				valid bool
				err   *ParseError
			}{
				{"TranslateWithOptions", sqlAgg.Valid, sqlAgg.Error},
				{"TranslateToLogsQL(agg)", vlAgg.Valid, vlAgg.Error},
				{"TranslateToLogQL", lokiLog.Valid, lokiLog.Error},
				{"TranslateToLogQLMetric", lokiMetric.Valid, lokiMetric.Error},
			} {
				if tc.valid {
					t.Fatalf("%s(%q) succeeded when Validate failed with %s", tc.name, input, wantCode)
				}
				if tc.err.Code != wantCode {
					t.Fatalf("%s(%q) error code = %s, want %s", tc.name, input, tc.err.Code, wantCode)
				}
			}
			return
		}

		// When two dialects both compile a query, they must report the exact
		// same FieldsUsed extracted from the shared AST.
		if sqlAgg.Valid && vlAgg.Valid && !slices.Equal(sqlAgg.FieldsUsed, vlAgg.FieldsUsed) {
			t.Fatalf("FieldsUsed mismatch SQL vs LogsQL for %q: %v vs %v", input, sqlAgg.FieldsUsed, vlAgg.FieldsUsed)
		}
		if sqlNoAgg.Valid && lokiLog.Valid && !slices.Equal(sqlNoAgg.FieldsUsed, lokiLog.FieldsUsed) {
			t.Fatalf("FieldsUsed mismatch SQL vs LogQL for %q: %v vs %v", input, sqlNoAgg.FieldsUsed, lokiLog.FieldsUsed)
		}
	})
}

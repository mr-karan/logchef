package logchefql

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

var updateDialectGolden = flag.Bool("update-dialect-golden", false, "rewrite internal/logchefql/testdata/dialect_golden.json")

type dialectGoldenCase struct {
	Name             string             `json:"name"`
	Query            string             `json:"query"`
	AllowAggregation bool               `json:"allow_aggregation,omitempty"`
	FieldsUsed       []string           `json:"fields_used"`
	ClickHouse       clickHouseSnapshot `json:"clickhouse"`
	LogsQL           logsQLSnapshot     `json:"logsql"`
	LogQL            logQLSnapshot      `json:"logql"`
}

type clickHouseSnapshot struct {
	Valid            bool     `json:"valid"`
	SQL              string   `json:"sql,omitempty"`
	SelectClause     string   `json:"select_clause,omitempty"`
	AggregationQuery string   `json:"aggregation_query,omitempty"`
	Warnings         []string `json:"warnings,omitempty"`
	ErrorCode        string   `json:"error_code,omitempty"`
}

type logsQLSnapshot struct {
	Valid     bool   `json:"valid"`
	Query     string `json:"query,omitempty"`
	Filter    string `json:"filter,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
}

type logQLSnapshot struct {
	Valid     bool   `json:"valid"`
	Query     string `json:"query,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
}

func dialectGoldenSchema() *Schema {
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
			{Name: "bytes", Type: "UInt64"},
			{Name: "retries", Type: "Int32"},
			{Name: "active", Type: "Bool"},
			{Name: "user", Type: "Nullable(String)"},
			{Name: "attributes", Type: "Map(String, String)"},
			{Name: "resource", Type: "Map(String, String)"},
			{Name: "body", Type: "JSON"},
		},
	}
}

func dialectGoldenInputCases() []struct {
	name             string
	query            string
	allowAggregation bool
} {
	return []struct {
		name             string
		query            string
		allowAggregation bool
	}{
		{name: "empty", query: ""},
		{name: "simple_equals", query: `level="error"`},
		{name: "simple_not_equals", query: `level!="debug"`},
		{name: "string_escaping_quotes_and_backslash", query: `msg="it's a 'quote' and \"double\" \\ path"`},
		{name: "single_quoted_string_escaping", query: `msg='can\'t "parse" | pipe'`},
		{name: "regex_match", query: `msg~"err.*(timeout|refused)"`},
		{name: "regex_not_match", query: `msg!~"^health\\s+ok$"`},
		{name: "numeric_range", query: `status>=500 and status<600`},
		{name: "float_and_int_compare", query: `latency<=12.5 and retries>0`},
		{name: "boolean_and_null_not_equals", query: `active=true and user!=null`},
		{name: "null_equals", query: `user=null`},
		{name: "precedence_and_over_or", query: `service="api" or service="worker" and level="error"`},
		{name: "grouped_or_with_and", query: `(service="api" or service="worker") and level="error"`},
		{name: "nested_groups", query: `((env="prod" and status>=500) or level="fatal") and service!="canary"`},
		{name: "stream_label_hoisting_and_msg_line_filter", query: `service="api" and _msg~"panic" and level="error"`},
		{name: "msg_exact_and_stream_negation", query: `_msg="GET /healthz" and env!="staging"`},
		{name: "map_nested_and_quoted_segment", query: `attributes.http_method="POST" and attributes."http.status_code">=500`},
		{name: "json_nested_path", query: `body.user.id="u-42"`},
		{name: "quoted_dotted_path", query: `resource."service.name"="checkout"`},
		{name: "at_prefixed_field", query: `@timestamp>"2025-01-01T00:00:00Z"`},
		{name: "reserved_keyword_field", query: `filter="custom"`},
		{name: "logql_keyword_field", query: `or_safe="ok" and by="ops"`},
		{name: "select_pipe_with_filter", query: `level="error" | timestamp level service message`},
		{name: "select_pipe_only", query: `| service status`},
		{name: "agg_count_only", query: `level="error" | count()`, allowAggregation: true},
		{name: "agg_avg_metric", query: `service="api" | avg(latency)`, allowAggregation: true},
		{name: "agg_grouped_time_sort", query: `level="error" | count() as errors, sum(bytes) as total_bytes by service, time(5m) | sort errors desc`, allowAggregation: true},
		{name: "agg_grouped_field_sort_limit", query: `level="error" | count() as errors, sum(bytes) as total_bytes by service | sort errors desc | limit 20`, allowAggregation: true},
		{name: "agg_grouped_time_sort_limit", query: `level="error" | count() as errors, sum(bytes) as total_bytes by service, time(5m) | sort errors desc | limit 20`, allowAggregation: true},
		{name: "agg_request_interval_time", query: `status>=500 | count() by time`, allowAggregation: true},
		{name: "agg_rejected_when_disallowed", query: `level="error" | count()`, allowAggregation: false},
		{name: "err_unterminated_string", query: `level="error`},
		{name: "err_missing_boolean_operator", query: `level="error" status=500`},
		{name: "err_unexpected_end", query: `level=`},
		{name: "err_invalid_aggregation_window", query: `level="error" | count() by time(0s)`, allowAggregation: true},
		{name: "err_excessive_paren_nesting", query: nestedParenQuery(maxParenNestingDepth + 1)},
	}
}

func TestDialectDifferentialAndGolden(t *testing.T) {
	schema := dialectGoldenSchema()
	chParams := QueryBuildParams{
		TableName:      "default.logs",
		TimestampField: "timestamp",
		StartTime:      "2026-11-15 00:00:00",
		EndTime:        "2026-11-16 00:00:00",
		Timezone:       "UTC",
	}
	logqlOpts := LogQLTranslateOptions{
		Selector:     []LogQLMatcher{{Name: "app", Op: "=", Value: "api"}},
		Parser:       "json",
		StreamLabels: []string{"app", "env", "service"},
	}

	inputs := dialectGoldenInputCases()
	got := make([]dialectGoldenCase, 0, len(inputs))

	for _, tc := range inputs {
		val := Validate(tc.query)

		chRes := TranslateWithOptions(tc.query, schema, TranslateOptions{
			AllowAggregation: tc.allowAggregation,
			Interval:         "5m",
		})
		vlRes := TranslateToLogsQL(tc.query, &LogsQLTranslateOptions{
			AllowAggregation: tc.allowAggregation,
			Interval:         "5m",
		})
		var lokiRes *LogQLTranslateResult
		if tc.allowAggregation {
			lokiRes = TranslateToLogQLMetric(tc.query, logqlOpts, 300)
		} else {
			lokiRes = TranslateToLogQL(tc.query, logqlOpts)
		}

		// Differential invariant 1: syntax/limit/aggregation-validation errors
		// from Validate must produce identical error codes across all 3 dialects.
		if !val.Valid {
			wantCode := val.Error.Code
			if chRes.Valid || chRes.Error == nil || chRes.Error.Code != wantCode {
				t.Errorf("[%s] ClickHouse error = (%v, %+v), want code %s", tc.name, chRes.Valid, chRes.Error, wantCode)
			}
			if vlRes.Valid || vlRes.Error == nil || vlRes.Error.Code != wantCode {
				t.Errorf("[%s] LogsQL error = (%v, %+v), want code %s", tc.name, vlRes.Valid, vlRes.Error, wantCode)
			}
			if lokiRes.Valid || lokiRes.Error == nil || lokiRes.Error.Code != wantCode {
				t.Errorf("[%s] LogQL error = (%v, %+v), want code %s", tc.name, lokiRes.Valid, lokiRes.Error, wantCode)
			}
		}

		// Differential invariant 2: whenever two dialects compile the same query,
		// they must agree on FieldsUsed and Conditions extracted from the AST.
		if chRes.Valid && vlRes.Valid {
			if !slices.Equal(chRes.FieldsUsed, vlRes.FieldsUsed) {
				t.Errorf("[%s] FieldsUsed mismatch SQL vs LogsQL: %v vs %v", tc.name, chRes.FieldsUsed, vlRes.FieldsUsed)
			}
			if !reflect.DeepEqual(chRes.Conditions, vlRes.Conditions) {
				t.Errorf("[%s] Conditions mismatch SQL vs LogsQL: %+v vs %+v", tc.name, chRes.Conditions, vlRes.Conditions)
			}
		}
		if chRes.Valid && lokiRes.Valid {
			if !slices.Equal(chRes.FieldsUsed, lokiRes.FieldsUsed) {
				t.Errorf("[%s] FieldsUsed mismatch SQL vs LogQL: %v vs %v", tc.name, chRes.FieldsUsed, lokiRes.FieldsUsed)
			}
			if !reflect.DeepEqual(chRes.Conditions, lokiRes.Conditions) {
				t.Errorf("[%s] Conditions mismatch SQL vs LogQL: %+v vs %+v", tc.name, chRes.Conditions, lokiRes.Conditions)
			}
		}
		if vlRes.Valid && lokiRes.Valid {
			if !slices.Equal(vlRes.FieldsUsed, lokiRes.FieldsUsed) {
				t.Errorf("[%s] FieldsUsed mismatch LogsQL vs LogQL: %v vs %v", tc.name, vlRes.FieldsUsed, lokiRes.FieldsUsed)
			}
			if !reflect.DeepEqual(vlRes.Conditions, lokiRes.Conditions) {
				t.Errorf("[%s] Conditions mismatch LogsQL vs LogQL: %+v vs %+v", tc.name, vlRes.Conditions, lokiRes.Conditions)
			}
		}

		chSnap := clickHouseSnapshot{
			Valid:        chRes.Valid,
			SQL:          chRes.SQL,
			SelectClause: chRes.SelectClause,
			Warnings:     chRes.Warnings,
		}
		if chRes.Error != nil {
			chSnap.ErrorCode = chRes.Error.Code
		}
		if chRes.Valid && chRes.Aggregation != nil {
			fullSQL, err := BuildFullQueryFromTranslation(chParams, chRes)
			if err != nil {
				t.Fatalf("[%s] BuildFullQueryFromTranslation: %v", tc.name, err)
			}
			chSnap.AggregationQuery = fullSQL
		}

		vlSnap := logsQLSnapshot{
			Valid:  vlRes.Valid,
			Query:  vlRes.Query,
			Filter: vlRes.Filter,
		}
		if vlRes.Error != nil {
			vlSnap.ErrorCode = vlRes.Error.Code
		}

		lokiSnap := logQLSnapshot{
			Valid: lokiRes.Valid,
			Query: lokiRes.Query,
		}
		if lokiRes.Error != nil {
			lokiSnap.ErrorCode = lokiRes.Error.Code
		}

		fields := chRes.FieldsUsed
		if !chRes.Valid && vlRes.Valid {
			fields = vlRes.FieldsUsed
		}
		if fields == nil {
			fields = []string{}
		}

		got = append(got, dialectGoldenCase{
			Name:             tc.name,
			Query:            tc.query,
			AllowAggregation: tc.allowAggregation,
			FieldsUsed:       fields,
			ClickHouse:       chSnap,
			LogsQL:           vlSnap,
			LogQL:            lokiSnap,
		})
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(got); err != nil {
		t.Fatalf("marshal golden cases: %v", err)
	}
	rawGot := buf.Bytes()

	goldenPath := filepath.Join("testdata", "dialect_golden.json")
	if *updateDialectGolden {
		if err := os.WriteFile(goldenPath, rawGot, 0o644); err != nil {
			t.Fatalf("write %s: %v", goldenPath, err)
		}
		return
	}

	rawWant, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read %s (run with -update-dialect-golden to generate): %v", goldenPath, err)
	}

	var want []dialectGoldenCase
	if err := json.Unmarshal(rawWant, &want); err != nil {
		t.Fatalf("unmarshal %s: %v", goldenPath, err)
	}

	if len(got) != len(want) {
		t.Fatalf("%s has %d cases, got %d (run with -update-dialect-golden if intentional)", goldenPath, len(want), len(got))
	}
	for i := range got {
		g, w := got[i], want[i]
		if g.Name != w.Name || g.Query != w.Query || g.AllowAggregation != w.AllowAggregation {
			t.Errorf("case[%d] metadata mismatch: got (%s, %q, agg=%v), want (%s, %q, agg=%v)", i, g.Name, g.Query, g.AllowAggregation, w.Name, w.Query, w.AllowAggregation)
			continue
		}
		if !slices.Equal(g.FieldsUsed, w.FieldsUsed) {
			t.Errorf("[%s] query=%q fields_used:\n got: %v\nwant: %v", g.Name, g.Query, g.FieldsUsed, w.FieldsUsed)
		}
		if !reflect.DeepEqual(g.ClickHouse, w.ClickHouse) {
			t.Errorf("[%s] query=%q ClickHouse mismatch:\n got: %+v\nwant: %+v", g.Name, g.Query, g.ClickHouse, w.ClickHouse)
		}
		if !reflect.DeepEqual(g.LogsQL, w.LogsQL) {
			t.Errorf("[%s] query=%q LogsQL mismatch:\n got: %+v\nwant: %+v", g.Name, g.Query, g.LogsQL, w.LogsQL)
		}
		if !reflect.DeepEqual(g.LogQL, w.LogQL) {
			t.Errorf("[%s] query=%q LogQL mismatch:\n got: %+v\nwant: %+v", g.Name, g.Query, g.LogQL, w.LogQL)
		}
	}

	if !bytes.Equal(rawGot, rawWant) {
		t.Errorf("%s formatting differs from generated output; run `go test ./internal/logchefql -run TestDialectDifferentialAndGolden -update-dialect-golden`", goldenPath)
	}
}

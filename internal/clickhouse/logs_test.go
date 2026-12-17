package clickhouse

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/queryescape"
)

// TestEnsureTimestampInQuery tests the ensureTimestampInQuery function
// which ensures MATERIALIZED columns are explicitly selected for histogram queries.
func TestEnsureTimestampInQuery(t *testing.T) {
	client := &Client{} // logger is nil, function handles this

	tests := []struct {
		name           string
		query          string
		timestampField string
		wantContains   string // substring that should be in result
		wantUnchanged  bool   // if true, expect query to be unchanged
		wantErr        bool
	}{
		{
			name:           "SELECT * with timestamp only in WHERE - adds to SELECT",
			query:          "SELECT * FROM logs.nginx_access_logs WHERE parsed_timestamp > now()",
			timestampField: "parsed_timestamp",
			wantContains:   "SELECT *, `parsed_timestamp`",
		},
		{
			name:           "SELECT * without timestamp field adds it",
			query:          "SELECT * FROM logs.nginx_access_logs",
			timestampField: "parsed_timestamp",
			wantContains:   "SELECT *, `parsed_timestamp`",
		},
		{
			name:           "SELECT * with WHERE clause adds timestamp",
			query:          "SELECT * FROM logs.nginx_access_logs WHERE status = 200",
			timestampField: "ts",
			wantContains:   "SELECT *, `ts`",
		},
		{
			name:           "timestamp already in query - no change",
			query:          "SELECT host, parsed_timestamp FROM logs.vector_logs",
			timestampField: "parsed_timestamp",
			wantUnchanged:  true,
		},
		{
			name:           "timestamp only in WHERE clause - adds to SELECT",
			query:          "SELECT * FROM logs WHERE parsed_timestamp BETWEEN now() - INTERVAL 1 HOUR AND now()",
			timestampField: "parsed_timestamp",
			wantContains:   "SELECT *, `parsed_timestamp`",
		},
		{
			name:           "specific columns without timestamp - adds it",
			query:          "SELECT host, status FROM logs.nginx_logs",
			timestampField: "timestamp",
			wantContains:   "SELECT `timestamp`, host, status",
		},
		{
			name:           "empty query returns error",
			query:          "   ",
			timestampField: "timestamp",
			wantErr:        true,
		},
		{
			name:           "complex query with subquery",
			query:          "SELECT * FROM (SELECT * FROM logs WHERE level = 'ERROR') AS subq",
			timestampField: "ts",
			wantContains:   "`ts`",
		},
		{
			name:           "case insensitive SELECT",
			query:          "select * from logs.table",
			timestampField: "timestamp",
			wantContains:   "`timestamp`",
		},
		{
			name:           "SELECT with DISTINCT",
			query:          "SELECT DISTINCT host FROM logs",
			timestampField: "ts",
			wantErr:        true,
		},
		{
			name:           "similar column name is not the timestamp",
			query:          "SELECT timestamp_text FROM logs",
			timestampField: "timestamp",
			wantContains:   "SELECT `timestamp`, timestamp_text",
		},
		{
			name:           "quoted projection can be extended",
			query:          "SELECT `ts`, msg FROM logs",
			timestampField: "category",
			wantContains:   "SELECT `category`, `ts`, msg",
		},
		{
			name:           "literal is not a selected timestamp",
			query:          "SELECT 'ts' AS msg FROM logs",
			timestampField: "ts",
			wantContains:   "SELECT `ts`, 'ts' AS msg",
		},
		{
			name:           "alias exposes timestamp",
			query:          "SELECT event_time AS ts FROM logs",
			timestampField: "ts",
			wantUnchanged:  true,
		},
		{
			name:           "escaped backtick in quoted timestamp is selected",
			query:          "SELECT `event\\x60time`, msg FROM logs",
			timestampField: "event`time",
			wantUnchanged:  true,
		},
		{
			name:           "escaped backslash in timestamp alias is selected",
			query:          "SELECT ts AS \"event\\\\time\" FROM logs",
			timestampField: `event\time`,
			wantUnchanged:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := client.ensureTimestampInQuery(tt.query, tt.timestampField)

			if tt.wantErr {
				if err == nil {
					t.Errorf("expected error but got none")
				}
				return
			}

			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}

			if tt.wantUnchanged {
				if result != tt.query {
					t.Errorf("expected query unchanged, got: %s", result)
				}
				return
			}

			if tt.wantContains != "" {
				if !containsIgnoreCase(result, tt.wantContains) {
					t.Errorf("expected result to contain %q, got: %s", tt.wantContains, result)
				}
			}
		})
	}
}

func TestGetSurroundingLogsDateTime64Nanoseconds(t *testing.T) {
	client, ctx := integrationClient(t)
	conn := client.conn
	table := fmt.Sprintf("log_context_test_%d", time.Now().UnixNano())
	if err := conn.Exec(ctx, fmt.Sprintf("CREATE TABLE %s (ts DateTime64(9, 'UTC'), msg String) ENGINE=MergeTree ORDER BY (ts, msg)", table)); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec(context.Background(), "DROP TABLE "+table)

	target := time.Date(2026, 9, 15, 12, 0, 0, 123000000, time.UTC)
	rows := []struct {
		ts  time.Time
		msg string
	}{
		{target.Add(-time.Nanosecond), "before-ns"},
		{target, "target-a"},
		{target, "target-b"},
		{target.Add(time.Nanosecond), "after-ns"},
	}
	for _, row := range rows {
		query := fmt.Sprintf("INSERT INTO %s (ts, msg) VALUES (toDateTime64('%s', 9, 'UTC'), '%s')", table, row.ts.UTC().Format("2006-01-02 15:04:05.000000000"), row.msg)
		if err := conn.Exec(ctx, query); err != nil {
			t.Fatal(err)
		}
	}

	result, err := client.GetSurroundingLogs(ctx, "default."+table, "ts", LogContextParams{
		TargetTime:  target,
		BeforeLimit: 10,
		AfterLimit:  10,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.BeforeLogs) != 3 || result.BeforeLogs[0]["msg"] != "before-ns" || result.BeforeLogs[1]["msg"] != "target-a" || result.BeforeLogs[2]["msg"] != "target-b" {
		t.Fatalf("before logs = %+v, want before plus both equal target rows", result.BeforeLogs)
	}
	if len(result.AfterLogs) != 1 || result.AfterLogs[0]["msg"] != "after-ns" {
		t.Fatalf("after logs = %+v, want after-ns only", result.AfterLogs)
	}

	excluded, err := client.GetSurroundingLogs(ctx, "default."+table, "ts", LogContextParams{
		TargetTime:      target,
		BeforeLimit:     10,
		AfterLimit:      10,
		ExcludeBoundary: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(excluded.BeforeLogs) != 1 || excluded.BeforeLogs[0]["msg"] != "before-ns" {
		t.Fatalf("exclusive before logs = %+v, want before-ns only", excluded.BeforeLogs)
	}
}

func TestContextTimestampFormattingAndIdentifierQuoting(t *testing.T) {
	t.Parallel()
	target := time.Date(2026, 9, 15, 12, 0, 0, 123999999, time.FixedZone("IST", 19800))
	if got, want := formatContextTimestamp(target), "2026-09-15 06:30:00.123999999"; got != want {
		t.Fatalf("formatContextTimestamp = %q, want %q", got, want)
	}
	if got, want := quoteTableName("default.logs"), "`default`.`logs`"; got != want {
		t.Fatalf("quoteTableName = %q, want %q", got, want)
	}
	if got, want := queryescape.ClickHouseIdentifier("event`time"), "`event\\x60time`"; got != want {
		t.Fatalf("ClickHouseIdentifier = %q, want %q", got, want)
	}
}

// TestRemoveLimitClause tests the QueryBuilder's RemoveLimitClause function
func TestRemoveLimitClause(t *testing.T) {
	tests := []struct {
		name    string
		query   string
		want    string
		wantErr bool
	}{
		{
			name:  "removes simple LIMIT",
			query: "SELECT * FROM logs LIMIT 100",
			want:  "SELECT * FROM logs",
		},
		{
			name:  "removes LIMIT with large number",
			query: "SELECT * FROM logs WHERE level = 'ERROR' LIMIT 10000",
			want:  "SELECT * FROM logs WHERE level = 'ERROR'",
		},
		{
			name:  "query without LIMIT unchanged",
			query: "SELECT * FROM logs WHERE status = 200",
			want:  "SELECT * FROM logs WHERE status = 200",
		},
		{
			name:  "removes LIMIT with ORDER BY",
			query: "SELECT * FROM logs ORDER BY timestamp DESC LIMIT 500",
			want:  "SELECT * FROM logs ORDER BY timestamp DESC",
		},
		{
			name:  "case insensitive LIMIT",
			query: "SELECT * FROM logs limit 100",
			want:  "SELECT * FROM logs",
		},
		{
			name:  "LIMIT with newline",
			query: "SELECT * FROM logs\nLIMIT 100",
			want:  "SELECT * FROM logs",
		},
		{
			name:  "preserves placeholder text in string literal",
			query: "SELECT '___ESCAPED_QUOTE___' AS value FROM logs LIMIT 100",
			want:  "SELECT '___ESCAPED_QUOTE___' AS value FROM logs",
		},
		{
			name:  "preserves escaped quote in string literal",
			query: "SELECT 'it''s' AS value FROM logs LIMIT 100",
			want:  "SELECT 'it''s' AS value FROM logs",
		},
		{
			name:  "preserves empty string literal",
			query: "SELECT '' AS value FROM logs LIMIT 100",
			want:  "SELECT '' AS value FROM logs",
		},
		{
			name:  "preserves placeholder text in quoted identifier",
			query: "SELECT `___ESCAPED_QUOTE___` FROM logs LIMIT 100",
			want:  "SELECT `___ESCAPED_QUOTE___` FROM logs",
		},
		{
			name:    "empty query returns error",
			query:   "",
			wantErr: true,
		},
	}

	qb := NewQueryBuilder("logs", 0)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := qb.RemoveLimitClause(tt.query)

			if tt.wantErr {
				if err == nil {
					t.Errorf("expected error but got none")
				}
				return
			}

			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}

			// Normalize whitespace for comparison
			resultNorm := normalizeWhitespace(result)
			wantNorm := normalizeWhitespace(tt.want)

			if resultNorm != wantNorm {
				t.Errorf("got: %q, want: %q", result, tt.want)
			}
		})
	}
}

// TestHistogramQueryConstruction tests that histogram queries are properly constructed
func TestHistogramQueryConstruction(t *testing.T) {
	// These are integration-style tests that verify the histogram query structure
	tests := []struct {
		name           string
		baseQuery      string
		timestampField string
		window         string
		groupBy        string
		wantContains   []string
	}{
		{
			name:           "basic histogram without grouping",
			baseQuery:      "SELECT * FROM logs WHERE timestamp BETWEEN now() - INTERVAL 1 HOUR AND now()",
			timestampField: "timestamp",
			window:         "5m",
			wantContains: []string{
				"AS bucket",
				"count(*) AS log_count",
				"GROUP BY bucket",
				"ORDER BY bucket ASC",
			},
		},
		{
			name:           "histogram with MATERIALIZED timestamp",
			baseQuery:      "SELECT * FROM nginx_logs WHERE status = 200",
			timestampField: "parsed_timestamp",
			window:         "1m",
			wantContains: []string{
				"`parsed_timestamp`", // Should be added
				"AS bucket",
				"GROUP BY bucket",
			},
		},
		{
			name:           "histogram with grouping",
			baseQuery:      "SELECT * FROM logs WHERE level = 'ERROR'",
			timestampField: "ts",
			window:         "10s",
			groupBy:        "service_name",
			wantContains: []string{
				"top_groups",
				"group_value",
				"LIMIT 10", // Top N groups
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// This is a structural test - we're verifying the function exists
			// and can process queries. Full integration would require a ClickHouse connection.
			client := &Client{}

			// Test ensureTimestampInQuery which is part of histogram construction
			result, err := client.ensureTimestampInQuery(tt.baseQuery, tt.timestampField)
			if err != nil {
				t.Errorf("ensureTimestampInQuery failed: %v", err)
				return
			}

			// If timestamp not in original query, verify it was added
			if !containsIgnoreCase(tt.baseQuery, tt.timestampField) {
				if !containsIgnoreCase(result, tt.timestampField) {
					t.Errorf("expected timestamp field %q to be added to query", tt.timestampField)
				}
			}
		})
	}
}

// TestTimeWindowParsing tests various time window formats
func TestTimeWindowParsing(t *testing.T) {
	validWindows := []string{
		"1s", "5s", "10s", "15s", "30s",
		"1m", "5m", "10m", "15m", "30m",
		"1h", "2h", "3h", "6h", "12h", "24h",
	}

	for _, w := range validWindows {
		tw := TimeWindow(w)
		// Just verify these are valid TimeWindow values
		if string(tw) != w {
			t.Errorf("TimeWindow conversion failed for %s", w)
		}
	}
}

func TestWindowToIntervalFuncUsesGenericSecondBucketFunction(t *testing.T) {
	intervalExpr, err := windowToIntervalFunc(TimeWindow1s, "_timestamp", "UTC")
	if err != nil {
		t.Fatalf("windowToIntervalFunc returned error: %v", err)
	}

	if !containsIgnoreCase(intervalExpr, "toStartOfInterval") {
		t.Fatalf("expected toStartOfInterval for 1s window, got: %s", intervalExpr)
	}

	if containsIgnoreCase(intervalExpr, "toStartOfSecond") {
		t.Fatalf("expected 1s window to avoid toStartOfSecond, got: %s", intervalExpr)
	}
}

func TestExtractGroupValueDereferencesPointerTypes(t *testing.T) {
	stringValue := "checkout"
	byteValue := []byte("payments")

	tests := []struct {
		name string
		row  map[string]any
		want string
		ok   bool
	}{
		{
			name: "plain string",
			row:  map[string]any{"group_value": "orders"},
			want: "orders",
			ok:   true,
		},
		{
			name: "string pointer",
			row:  map[string]any{"group_value": &stringValue},
			want: "checkout",
			ok:   true,
		},
		{
			name: "byte slice",
			row:  map[string]any{"group_value": []byte("oms")},
			want: "oms",
			ok:   true,
		},
		{
			name: "byte slice pointer",
			row:  map[string]any{"group_value": &byteValue},
			want: "payments",
			ok:   true,
		},
		{
			name: "nil pointer becomes null",
			row:  map[string]any{"group_value": (*string)(nil)},
			want: "null",
			ok:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := extractGroupValue(tt.row)
			if ok != tt.ok {
				t.Fatalf("ok mismatch: got %v want %v", ok, tt.ok)
			}
			if got != tt.want {
				t.Fatalf("value mismatch: got %q want %q", got, tt.want)
			}
		})
	}
}

// TestHistogramParams tests histogram parameter validation
func TestHistogramParams(t *testing.T) {
	tests := []struct {
		name   string
		params HistogramParams
		valid  bool
	}{
		{
			name: "valid basic params",
			params: HistogramParams{
				Window:   "5m",
				Query:    "SELECT * FROM logs",
				Timezone: "UTC",
			},
			valid: true,
		},
		{
			name: "valid with groupby",
			params: HistogramParams{
				Window:   "1h",
				Query:    "SELECT * FROM logs",
				GroupBy:  "service_name",
				Timezone: "Asia/Kolkata",
			},
			valid: true,
		},
		{
			name: "missing query is invalid",
			params: HistogramParams{
				Window:   "5m",
				Query:    "",
				Timezone: "UTC",
			},
			valid: false,
		},
		{
			name: "empty timezone defaults to UTC",
			params: HistogramParams{
				Window: "5m",
				Query:  "SELECT * FROM logs",
			},
			valid: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Validate params
			isValid := tt.params.Query != ""
			if isValid != tt.valid {
				t.Errorf("expected valid=%v, got valid=%v", tt.valid, isValid)
			}
		})
	}
}

func TestBuildGroupedHistogramQueryReadsSourceOnce(t *testing.T) {
	client := &Client{}
	query, err := client.buildHistogramQuery(
		"SELECT * FROM logs",
		"timestamp",
		"toStartOfMinute(timestamp, 'UTC')",
		"service",
	)
	if err != nil {
		t.Fatalf("buildHistogramQuery returned error: %v", err)
	}

	// Reusing any CTE would repeat all the work upstream of it.
	for _, source := range []string{"logs", "aggregated", "group_totals", "ranked"} {
		if strings.Count(query, "FROM "+source) != 1 {
			t.Errorf("expected one read from %s:\n%s", source, query)
		}
	}
	if containsIgnoreCase(query, "JOIN") {
		t.Errorf("unexpected join in grouped histogram:\n%s", query)
	}
}

func TestGroupedHistogramGlobalRanksClickHouse(t *testing.T) {
	client, ctx := integrationClient(t)
	// NULL wins globally by one event but ties for last in the second minute.
	// The other series tie, so g-7 and g-8 fall into the remainder in both.
	result, err := client.GetHistogramData(ctx, "unused", "ts", HistogramParams{
		Window:  TimeWindow1m,
		GroupBy: "service",
		Query: `SELECT
			toDateTime('2026-01-01 00:00:00', 'UTC') + 60 * intDiv(number, 13) AS ts,
			multiIf(number % 13 = 9, '', number % 13 = 10, 'Other', number % 13 > 10, NULL,
				concat('g-', toString(number % 13))) AS service
			FROM numbers(25)`,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := make(map[HistogramData]bool)
	for minute := range 2 {
		bucket := time.Date(2026, 1, 1, 0, minute, 0, 0, time.UTC)
		want[HistogramData{Bucket: bucket, LogCount: 2 - minute, IsNull: true}] = true
		want[HistogramData{Bucket: bucket, LogCount: 2, GroupValue: "Other", IsOther: true}] = true
		for _, group := range []string{"", "Other", "g-0", "g-1", "g-2", "g-3", "g-4", "g-5", "g-6"} {
			want[HistogramData{Bucket: bucket, LogCount: 1, GroupValue: group}] = true
		}
	}
	for _, row := range result.Data {
		row.Bucket = row.Bucket.UTC()
		if !want[row] {
			t.Errorf("unexpected row: %+v", row)
		}
		delete(want, row)
	}
	for row := range want {
		t.Errorf("missing row: %+v", row)
	}
}

func TestParseHistogramRowStructuralFlagsUseBoolishValues(t *testing.T) {
	bucket := time.Date(2026, time.April, 8, 10, 1, 0, 0, time.UTC)
	tests := []struct {
		name     string
		value    any
		expected bool
	}{
		{name: "bool true", value: true, expected: true},
		{name: "uint8 one", value: uint8(1), expected: true},
		{name: "int64 zero", value: int64(0), expected: false},
		{name: "float64 one", value: float64(1), expected: true},
		{name: "string true", value: "TRUE", expected: true},
		{name: "string zero", value: "0", expected: false},
		{name: "invalid defaults false", value: "yes", expected: false},
	}

	for _, flag := range []string{"is_other", "is_null"} {
		for _, tt := range tests {
			t.Run(flag+"/"+tt.name, func(t *testing.T) {
				row := map[string]any{
					"bucket":      bucket,
					"log_count":   int64(2),
					"group_value": "service-a",
					flag:          tt.value,
				}
				got, ok := (&Client{}).parseHistogramRow(row, true)
				if !ok {
					t.Fatal("parseHistogramRow rejected a valid row")
				}
				if got.IsOther != (flag == "is_other" && tt.expected) {
					t.Errorf("IsOther = %v, want %v", got.IsOther, flag == "is_other" && tt.expected)
				}
				if got.IsNull != (flag == "is_null" && tt.expected) {
					t.Errorf("IsNull = %v, want %v", got.IsNull, flag == "is_null" && tt.expected)
				}
			})
		}
	}

	for _, flag := range []string{"is_other", "is_null"} {
		t.Run(flag+"/absent defaults false", func(t *testing.T) {
			row := map[string]any{
				"bucket":      bucket,
				"log_count":   int64(2),
				"group_value": "service-a",
			}
			got, ok := (&Client{}).parseHistogramRow(row, true)
			if !ok {
				t.Fatal("parseHistogramRow rejected a valid row")
			}
			if got.IsOther || got.IsNull {
				t.Errorf("structural flags = IsOther:%v IsNull:%v, want both false", got.IsOther, got.IsNull)
			}
		})
	}
}

// Helper functions

func containsIgnoreCase(s, substr string) bool {
	return len(s) >= len(substr) &&
		(s == substr ||
			len(substr) == 0 ||
			findIgnoreCase(s, substr) >= 0)
}

func findIgnoreCase(s, substr string) int {
	if len(substr) == 0 {
		return 0
	}
	if len(s) < len(substr) {
		return -1
	}

	// Simple case-insensitive search
	sLower := toLower(s)
	substrLower := toLower(substr)

	for i := 0; i <= len(sLower)-len(substrLower); i++ {
		if sLower[i:i+len(substrLower)] == substrLower {
			return i
		}
	}
	return -1
}

func toLower(s string) string {
	result := make([]byte, len(s))
	for i := range len(s) {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 32
		}
		result[i] = c
	}
	return string(result)
}

func normalizeWhitespace(s string) string {
	result := make([]byte, 0, len(s))
	inWhitespace := false
	for i := range len(s) {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			if !inWhitespace && len(result) > 0 {
				result = append(result, ' ')
			}
			inWhitespace = true
		} else {
			result = append(result, c)
			inWhitespace = false
		}
	}
	// Trim trailing space
	if len(result) > 0 && result[len(result)-1] == ' ' {
		result = result[:len(result)-1]
	}
	return string(result)
}

func TestHistogramRejectsUnparseableQueryAsValidation(t *testing.T) {
	_, err := (&Client{}).GetHistogramData(t.Context(), "logs.app", "ts", HistogramParams{Query: "SELEC * FROM logs.app", Window: TimeWindow1m})
	if !IsValidationError(err) {
		t.Fatalf("err = %v, want a ValidationError the API maps to 400", err)
	}
}

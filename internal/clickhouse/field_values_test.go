package clickhouse

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/logchefql"
	"github.com/mr-karan/logchef/pkg/models"
)

func TestEmptyValueFilterOnlyAppliesToStringColumns(t *testing.T) {
	tests := []struct {
		name     string
		typeName string
		want     string
	}{
		{name: "string", typeName: "String", want: "`level` != ''"},
		{name: "nullable string", typeName: "Nullable(String)", want: "`level` != ''"},
		{name: "low cardinality nullable string", typeName: "LowCardinality(Nullable(String))", want: "`level` != ''"},
		{name: "nullable low cardinality string", typeName: "Nullable(LowCardinality(String))", want: "`level` != ''"},
		{name: "enum", typeName: "Enum8('' = 0, 'info' = 1)", want: "1"},
		{name: "nullable enum", typeName: "Nullable(Enum8('' = 0, 'info' = 1))", want: "1"},
		{name: "low cardinality enum", typeName: "LowCardinality(Enum8('' = 0, 'info' = 1))", want: "1"},
		{name: "number", typeName: "Nullable(UInt64)", want: "1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := emptyValueFilter(tt.typeName, "`level`"); got != tt.want {
				t.Fatalf("emptyValueFilter(%q) = %q, want %q", tt.typeName, got, tt.want)
			}
		})
	}
}

func TestExtractFieldValuesPreservesEmptyEnumValue(t *testing.T) {
	result := &models.QueryResult{Logs: []map[string]any{
		{"value": "", "cnt": uint64(2)},
		{"value": "info", "cnt": uint64(3)},
	}}

	if got := extractFieldValues(result, false); len(got) != 2 || got[0].Value != "" || got[0].Count != 2 {
		t.Fatalf("enum values = %+v, want empty and info values", got)
	}
	if got := extractFieldValues(result, true); len(got) != 1 || got[0].Value != "info" {
		t.Fatalf("string values = %+v, want only info", got)
	}
}

func TestEnumFieldValuesClickHouse(t *testing.T) {
	client, ctx := integrationClient(t)
	table := fmt.Sprintf("logchef_enum_values_test_%d", time.Now().UnixNano())
	conn := client.conn
	if err := conn.Exec(ctx, "CREATE TABLE "+table+" (ts DateTime64(9), level Enum8('' = 0, 'INFO' = 1)) ENGINE=MergeTree ORDER BY ts"); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec(ctx, "DROP TABLE "+table)
	if err := conn.Exec(ctx, "INSERT INTO "+table+" VALUES (toDateTime64('2026-09-15 10:00:00', 9), ''), (toDateTime64('2026-09-15 10:00:01', 9), 'INFO')"); err != nil {
		t.Fatal(err)
	}

	result, err := client.GetFieldDistinctValues(ctx, "default", table, FieldValuesParams{
		FieldName: "level", FieldType: "Enum8('' = 0, 'INFO' = 1)", TimestampField: "ts",
		StartTime: time.Date(2026, 9, 15, 9, 59, 0, 0, time.UTC),
		EndTime:   time.Date(2026, 9, 15, 10, 1, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.TotalDistinct != 2 || len(result.Values) != 2 {
		t.Fatalf("enum values = %+v, want two values including empty enum", result)
	}
}

func TestFieldValuesMemoryClickHouseWithJSONFilter(t *testing.T) {
	for _, columnType := range []string{"String", "JSON"} {
		t.Run(columnType, func(t *testing.T) {
			testFieldValuesMemoryJSONFilter(t, columnType)
		})
	}
}

func testFieldValuesMemoryJSONFilter(t *testing.T, columnType string) {
	t.Helper()
	client, ctx := integrationClient(t)
	table := fmt.Sprintf("logchef_memory_field_values_test_%d", time.Now().UnixNano())
	conn := client.conn
	if columnType == "JSON" {
		version, err := conn.ServerVersion()
		if err != nil {
			t.Fatal(err)
		}
		if version.Version.Major < 25 || version.Version.Major == 25 && version.Version.Minor < 3 {
			t.Skip("native JSON requires ClickHouse 25.3 or newer")
		}
	}
	if err := conn.Exec(ctx, "CREATE TABLE "+table+" (ts DateTime64(9), p "+columnType+", level Enum8('' = 0, 'info' = 1)) ENGINE=Memory"); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec(ctx, "DROP TABLE "+table)
	if err := conn.Exec(ctx, "INSERT INTO "+table+" VALUES (toDateTime64('2026-09-15 10:00:00', 9), '{\"trade_id\":\"204036076\"}', 'info'), (toDateTime64('2026-09-15 10:00:01', 9), '{\"trade_id\":\"7\"}', 'info')"); err != nil {
		t.Fatal(err)
	}

	result, err := client.GetFieldDistinctValues(ctx, "default", table, FieldValuesParams{
		FieldName: "level", FieldType: "Enum8('' = 0, 'info' = 1)", TimestampField: "ts",
		StartTime: time.Date(2026, 9, 15, 9, 59, 0, 0, time.UTC),
		EndTime:   time.Date(2026, 9, 15, 10, 1, 0, 0, time.UTC),
		LogchefQL: `p.trade_id="204036076"`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.TotalDistinct != 1 || len(result.Values) != 1 || result.Values[0].Value != "info" || result.Values[0].Count != 1 {
		t.Fatalf("filtered enum values = %+v, want one info value", result)
	}
}

func TestFieldValueFilterRejectsAggregation(t *testing.T) {
	_, err := buildLogchefQLConditionsSQL("x=1 | count()", nil, nil)
	parseErr, ok := errors.AsType[*logchefql.ParseError](err)
	if !ok || parseErr.Code != logchefql.ErrAggregationNotAllowed {
		t.Fatalf("error=%v, want %s", err, logchefql.ErrAggregationNotAllowed)
	}
}

func TestFieldValueTotalsBeforeLimitClickHouse(t *testing.T) {
	client, ctx := integrationClient(t)
	table := fmt.Sprintf("logchef_field_totals_%d", time.Now().UnixNano())
	// Use source columns named like the query's output aliases.
	if err := client.conn.Exec(ctx, "CREATE TABLE "+table+" (ts DateTime64(3), value Nullable(Int16), cnt String, total String) ENGINE=Memory"); err != nil {
		t.Fatal(err)
	}
	defer client.conn.Exec(ctx, "DROP TABLE "+table)
	if err := client.conn.Exec(ctx, "INSERT INTO "+table+` SELECT
		toDateTime64('2026-01-01 00:00:00', 3, 'UTC'),
		[42, 42, 7, NULL, 8][number + 1],
		['a', 'a', 'b', '', 'c'][number + 1],
		if(number < 4, 'keep', 'skip') FROM numbers(5)`); err != nil {
		t.Fatal(err)
	}
	filter, perr := logchefql.ParseFieldFilter("total=keep | count() by cnt")
	if perr != nil {
		t.Fatal(perr)
	}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	params := AllFieldValuesParams{
		TimestampField: "ts", StartTime: start, EndTime: start.Add(time.Minute), Limit: 1,
		LogchefQL: filter.Text(), ParsedFilter: filter,
	}
	results, err := client.GetAllFilterableFieldValues(ctx, "default", table, params)
	if err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]FieldValueInfo{
		"value": {Value: "42", Count: 2},
		"cnt":   {Value: "a", Count: 2},
	} {
		got := results[field]
		if got == nil || got.Error != "" || got.TotalDistinct != 2 || len(got.Values) != 1 || got.Values[0] != want {
			t.Errorf("%s = %+v, want only %+v and two distinct values", field, got, want)
		}
	}
	empty, err := client.GetFieldDistinctValues(ctx, "default", table, FieldValuesParams{
		FieldName: "total", FieldType: "String", TimestampField: "ts",
		StartTime: start.Add(time.Second), EndTime: start.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if empty.TotalDistinct != 0 || empty.Values == nil || len(empty.Values) != 0 {
		t.Errorf("empty range = %+v, want zero total and an empty list", empty)
	}
}

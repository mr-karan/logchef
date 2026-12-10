package logchefql

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestValidateAcceptsMaximumAggregationShape(t *testing.T) {
	result := Validate(`| count() as a, count() as b, count() as c, count() as d, count() as e, count() as f, count() as g, count() as h, count() as i, count() as j by region, cluster, service, host, level`)
	if !result.Valid {
		t.Fatalf("maximum aggregation shape was rejected: %v", result.Error)
	}
}

func TestParseAcceptsMaximumQueryLength(t *testing.T) {
	const prefix = `message="`
	const maxBytes = 64 * 1024
	query := prefix + strings.Repeat("x", maxBytes-len(prefix)-1) + `"`
	if _, err := ParseLogchefQL(query); err != nil {
		t.Fatalf("64 KiB query was rejected: %v", err)
	}
}

func TestParseDoesNotCountClosedGroupsTowardNestingLimit(t *testing.T) {
	query := strings.Repeat(`(service="api") and `, 100) + `(region="east")`
	if _, err := ParseLogchefQL(query); err != nil {
		t.Fatalf("sequential groups with depth one were rejected: %v", err)
	}
}

func TestTranslateRejectsEmptyQuotedField(t *testing.T) {
	for _, query := range []string{`""="value"`, `payload.""="value"`} {
		result := Translate(query, nil)
		if result.Valid || result.Error == nil || result.Error.Code != ErrInvalidIdentifier {
			t.Errorf("Translate(%s) = %+v, want an invalid identifier error", query, result)
		}
	}
}

func TestValidateUnterminatedQuotedFieldAtStart(t *testing.T) {
	result := Validate(`"unfinished`)
	if result.Valid || result.Error == nil || result.Error.Code != ErrUnterminatedString ||
		result.Error.Position == nil || result.Error.Position.Column != 1 {
		t.Fatalf("validation result = %+v, want an unterminated string at column 1", result)
	}
}

func TestFilterItemsDescribeNullsPathsAndORBranches(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		want        []FilterItem
	}{
		{
			name:  "an OR on one nested field",
			query: `payload.name=null or payload.name="null" | level`,
			want: []FilterItem{
				{Base: "payload", Path: []string{"name"}, Operator: OpEquals, Null: true},
				{Base: "payload", Path: []string{"name"}, Operator: OpEquals},
			},
		},
		{
			name:  "an OR across fields",
			query: `service="api" or level="error"`,
			want: []FilterItem{
				{Base: "service", Operator: OpEquals, Disjunct: true},
				{Base: "level", Operator: OpEquals, Disjunct: true},
			},
		},
		{
			name:  "an AND across fields",
			query: `service="api" and level="error"`,
			want: []FilterItem{
				{Base: "service", Operator: OpEquals},
				{Base: "level", Operator: OpEquals},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := ParseLogchefQL(tc.query)
			if err != nil {
				t.Fatal(err)
			}
			if got := FilterItems(ConvertToAST(parsed)); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("filter items = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestBuildFullQueryPreservesTranslationError(t *testing.T) {
	translation := Translate(`service=`, nil)
	_, err := BuildFullQueryFromTranslation(aggregationParams("UTC"), translation)
	if err == nil || !errors.Is(err, translation.Error) {
		t.Fatalf("build error = %v, want the original translation error %v", err, translation.Error)
	}
}

func TestBuildFullQueryOmitsZeroLimit(t *testing.T) {
	translation := Translate(`service="api"`, nil)
	sql, err := BuildFullQueryFromTranslation(aggregationParams("UTC"), translation)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sql, "LIMIT") {
		t.Errorf("zero caller limit added a LIMIT clause: %s", sql)
	}
}

func TestLogQLSelectOnlyIntrinsicFields(t *testing.T) {
	opts := LogQLTranslateOptions{Selector: []LogQLMatcher{{Name: "app", Op: "=", Value: "api"}}}
	got := TranslateToLogQL(`| _time _msg`, opts)
	if !got.Valid || got.Query != `{app="api"}` {
		t.Errorf("translation = %+v, want the selector without a keep stage", got)
	}
}

func TestLogsQLGeneratorCompilesParsedAggregation(t *testing.T) {
	parsed, err := ParseLogchefQL(`| count()`)
	if err != nil {
		t.Fatal(err)
	}
	got, parseErr := NewLogsQLGenerator(nil).Generate(ConvertToAST(parsed))
	if parseErr != nil || !strings.HasPrefix(got, `* | stats count()`) {
		t.Fatalf("generation = %q, %v, want a count over all rows", got, parseErr)
	}
}

func TestBucketAdviceIncludesWindowAtExactCap(t *testing.T) {
	from := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	err := CheckBuckets("1m", from, from.Add(5000*time.Minute))
	if err == nil || !strings.HasSuffix(err.Message, "Use 5m or longer") {
		t.Fatalf("bucket error = %v, want advice to use 5m or longer", err)
	}
}

func TestSQLGeneratorAcceptsSingleCondition(t *testing.T) {
	got, err := NewSQLGenerator(nil).Generate(&LogicalNode{
		Operator: BoolAnd,
		Children: []ASTNode{
			&ExpressionNode{Key: "service", Operator: OpEquals, Value: "api"},
		},
	})
	if err != nil || got != "`service` = 'api'" {
		t.Errorf("generation = %q, %v, want the condition", got, err)
	}
}

func TestTranslateEscapedPunctuation(t *testing.T) {
	got := Translate(`path="reports\?daily"`, nil)
	if !got.Valid || len(got.Conditions) != 1 || got.Conditions[0].Value != "reports?daily" {
		t.Fatalf("translation = %+v, want the escaped question mark as a literal", got)
	}
}

func TestValidateDistinguishesTrailingParentheses(t *testing.T) {
	for _, tc := range []struct {
		query, message string
	}{
		{`msg="a" (msg="b")`, "expected `and` or `or` before `(`"},
		{`msg="a" )`, "unexpected `)` after `msg=\"a\"`"},
	} {
		got := Validate(tc.query)
		if got.Valid || got.Error == nil || got.Error.Message != tc.message {
			t.Errorf("Validate(%q) = %+v, want %q", tc.query, got.Error, tc.message)
		}
	}
}

func TestTranslateFieldsUsedForDottedNames(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  string
	}{
		{`"http.status_code"=200`, "http.status_code"},
		{`'http.status_code'=200`, "http.status_code"},
		{`http.status_code=200`, "http"},
		{`"http.headers".host="example.com"`, "http.headers"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			result := Translate(tc.query, nil)
			if !result.Valid {
				t.Fatalf("translation failed: %v", result.Error)
			}
			if want := []string{tc.want}; !slices.Equal(result.FieldsUsed, want) {
				t.Errorf("fields_used = %q, want %q", result.FieldsUsed, want)
			}
		})
	}
}

func TestTranslateSubstringOnMapOfEnums(t *testing.T) {
	for _, tc := range []struct {
		name, columnType string
	}{
		{"parenthesis", `Map(String, Enum8('a)b' = 1, 'c' = 2))`},
		{"backslash-escaped quote", `Map(String, Enum8('a\'),b' = 1, 'c' = 2))`},
		{"doubled quote", `Map(String, Enum8('a''),b' = 1, 'c' = 2))`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := &Schema{Columns: []ColumnInfo{{Name: "attrs", Type: tc.columnType}}}
			result := Translate(`attrs.status~"b"`, schema)
			if !result.Valid {
				t.Fatalf("translation failed: %v", result.Error)
			}
			want := "positionCaseInsensitive(toString(`attrs`['status']), 'b') > 0"
			if result.SQL != want {
				t.Errorf("SQL = %q, want %q", result.SQL, want)
			}
		})
	}
}

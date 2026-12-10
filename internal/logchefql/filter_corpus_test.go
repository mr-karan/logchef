package logchefql

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

var updateFilterCorpus = flag.Bool("update-filter-corpus", false, "rewrite internal/logchefql/testdata/filter_cases.json")

type filterCorpusFile struct {
	Cases []filterCorpusCase `json:"cases"`
}

type filterCorpusField struct {
	Name     string `json:"name"`
	BaseName string `json:"base_name"`
}

type filterCorpusCase struct {
	Name            string              `json:"name"`
	Query           string              `json:"query"`
	FieldsUsed      []string            `json:"fields_used"`
	AllFields       []filterCorpusField `json:"all_fields"`
	Conditions      []FilterCondition   `json:"conditions"`
	FilteredColumns []string            `json:"filtered_columns"`
	HasPipe         bool                `json:"has_pipe"`
}

func filterCorpusInputs() []struct {
	name  string
	query string
} {
	return []struct {
		name  string
		query string
	}{
		{name: "simple_equals", query: `level="error"`},
		{name: "repeated_field_range", query: `status>=500 and status<600`},
		{name: "case_insensitive_and", query: `level="error" AND service="api"`},
		{name: "top_level_or", query: `service="api" or service="worker"`},
		{name: "top_level_or_with_and_precedence", query: `service="api" OR service="worker" and level="error"`},
		{name: "grouped_or_with_top_level_and", query: `(service="api" or service="worker") and level="error"`},
		{name: "nested_parens_with_top_level_and", query: `((env="prod" and status>=500) or level="fatal") and service!="canary"`},
		{name: "quoted_nested_double", query: `resource."service.name"="checkout" and level="error"`},
		{name: "quoted_nested_single", query: `attributes.'http.status_code'>=500 and env="prod"`},
		{name: "deep_quoted_path", query: `body."user.meta".region="us-east-1"`},
		{name: "quoted_top_level_hyphen", query: `"service-name"="api" and level="warn"`},
		{name: "quoted_dotted_column_and_nested_path", query: `"http.status_code"=200 and http.status_code=200`},
		{name: "at_prefixed_field", query: `@timestamp>"2025-01-01T00:00:00Z" and @metadata.env="prod"`},
		{name: "escaped_double_quotes_and_backslash", query: `msg="a\"b\\c'd" and level="error"`},
		{name: "escaped_single_quotes", query: `msg='it\'s "ok"' and status=200`},
		{name: "pipe_inside_double_quoted_string", query: `msg="a | b | c" and level="error"`},
		{name: "pipe_inside_single_quoted_string_then_select", query: `msg='x | y' | timestamp msg`},
		{name: "or_and_keywords_inside_strings", query: `msg="foo or bar and baz" and service="api"`},
		{name: "parens_inside_strings", query: `msg="(a or b)" and level="info"`},
		{name: "regex_bool_null", query: `msg~"err.*timeout" and active=true and user!=null`},
		{name: "select_pipe_with_quoted_path", query: `level="error" | timestamp level resource."service.name"`},
		{name: "select_pipe_only", query: `| timestamp message`},
		{name: "aggregation_count_by_field_and_time", query: `level="error" | count() by service, time(5m)`},
		{name: "aggregation_multiple_metrics_quoted_group", query: `env="prod" | avg(latency) as p_avg, sum(bytes) by resource."service.name" | sort p_avg desc | limit 10`},
	}
}

func astAllFields(node ASTNode) []filterCorpusField {
	var out []filterCorpusField
	addKey := func(key any) {
		switch k := key.(type) {
		case string:
			if k != "" {
				out = append(out, filterCorpusField{Name: k, BaseName: k})
			}
		case NestedField:
			name := getFieldName(k)
			if name != "" {
				out = append(out, filterCorpusField{Name: name, BaseName: k.Base})
			}
		}
	}

	var walkWhere func(n ASTNode)
	walkWhere = func(n ASTNode) {
		if n == nil {
			return
		}
		switch v := n.(type) {
		case *ExpressionNode:
			addKey(v.Key)
		case *LogicalNode:
			for _, child := range v.Children {
				walkWhere(child)
			}
		case *GroupNode:
			for _, child := range v.Children {
				walkWhere(child)
			}
		case *QueryNode:
			walkWhere(v.Where)
			for _, s := range v.Select {
				addKey(s.Field)
			}
			if v.Aggregate != nil {
				for _, item := range v.Aggregate.Aggregates {
					if item.Field != nil {
						addKey(item.Field)
					}
				}
				for _, key := range v.Aggregate.By {
					if !key.Time && key.Field != nil {
						addKey(key.Field)
					}
				}
			}
		}
	}
	walkWhere(node)
	if out == nil {
		return []filterCorpusField{}
	}
	return out
}

// astTopLevelFilteredColumns mirrors frontend filters.ts filteredColumns(query):
// top-level `and`-connected single-segment comparisons only. A top-level `or`
// yields no constrained columns, and groups or nested paths are skipped.
func astTopLevelFilteredColumns(node ASTNode) []string {
	if q, ok := node.(*QueryNode); ok {
		node = q.Where
	}
	seen := make(map[string]bool)
	out := []string{}

	var collect func(n ASTNode) bool
	collect = func(n ASTNode) bool {
		if n == nil {
			return true
		}
		switch v := n.(type) {
		case *LogicalNode:
			if v.Operator == BoolOr {
				return false
			}
			for _, child := range v.Children {
				if !collect(child) {
					return false
				}
			}
			return true
		case *ExpressionNode:
			if col, ok := v.Key.(string); ok && col != "" && !seen[col] {
				seen[col] = true
				out = append(out, col)
			}
			return true
		case *GroupNode:
			return true
		default:
			return true
		}
	}
	if !collect(node) {
		return []string{}
	}
	return out
}

func TestFilterCorpus(t *testing.T) {
	inputs := filterCorpusInputs()
	got := filterCorpusFile{
		Cases: make([]filterCorpusCase, 0, len(inputs)),
	}

	for _, tc := range inputs {
		ast, perr := parseQuery(tc.query)
		if perr != nil {
			t.Fatalf("[%s] parseQuery(%q): %v", tc.name, tc.query, perr)
		}
		res := TranslateWithOptions(tc.query, nil, TranslateOptions{
			AllowAggregation: true,
			Interval:         "5m",
		})
		if !res.Valid {
			t.Fatalf("[%s] TranslateWithOptions(%q) failed: %+v", tc.name, tc.query, res.Error)
		}

		fieldsUsed := res.FieldsUsed
		if fieldsUsed == nil {
			fieldsUsed = []string{}
		}
		conditions := res.Conditions
		if conditions == nil {
			conditions = []FilterCondition{}
		}
		hasPipe := false
		if qn, ok := ast.(*QueryNode); ok {
			hasPipe = len(qn.Select) > 0 || qn.Aggregate != nil
		}

		got.Cases = append(got.Cases, filterCorpusCase{
			Name:            tc.name,
			Query:           tc.query,
			FieldsUsed:      fieldsUsed,
			AllFields:       astAllFields(ast),
			Conditions:      conditions,
			FilteredColumns: astTopLevelFilteredColumns(ast),
			HasPipe:         hasPipe,
		})
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(got); err != nil {
		t.Fatalf("marshal filter corpus: %v", err)
	}
	rawGot := buf.Bytes()

	corpusPath := filepath.Join("testdata", "filter_cases.json")
	if *updateFilterCorpus {
		if err := os.WriteFile(corpusPath, rawGot, 0o644); err != nil {
			t.Fatalf("write %s: %v", corpusPath, err)
		}
		return
	}

	rawWant, err := os.ReadFile(corpusPath)
	if err != nil {
		t.Fatalf("read %s (run with -update-filter-corpus to generate): %v", corpusPath, err)
	}
	var want filterCorpusFile
	if err := json.Unmarshal(rawWant, &want); err != nil {
		t.Fatalf("unmarshal %s: %v", corpusPath, err)
	}

	if len(got.Cases) != len(want.Cases) {
		t.Fatalf("%s has %d cases, got %d (run with -update-filter-corpus if intentional)", corpusPath, len(want.Cases), len(got.Cases))
	}
	for i := range got.Cases {
		if !reflect.DeepEqual(got.Cases[i], want.Cases[i]) {
			t.Errorf("[%s] query=%q mismatch:\n got: %+v\nwant: %+v", got.Cases[i].Name, got.Cases[i].Query, got.Cases[i], want.Cases[i])
		}
	}
	if !bytes.Equal(rawGot, rawWant) {
		t.Errorf("%s formatting differs from generated output; run `go test ./internal/logchefql -run TestFilterCorpus -update-filter-corpus`", corpusPath)
	}
}

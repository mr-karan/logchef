package template_test

import (
	"testing"

	"github.com/mr-karan/logchef/internal/template"
)

func TestDialectScannerRegressions(t *testing.T) {
	variables := []template.Variable{{Name: "v", Type: template.TypeString, Value: "safe"}}
	tests := []struct {
		name, query, want string
		dialect           template.Dialect
	}{
		{"sql array function", `SELECT [[and(1,1)]]`, `SELECT [[and(1,1)]]`, template.ClickHouseSQL},
		{"sql array or", `SELECT [[or(0,1)]]`, `SELECT [[or(0,1)]]`, template.ClickHouseSQL},
		{"sql array left", `SELECT [[left('abc',2)]]`, `SELECT [[left('abc',2)]]`, template.ClickHouseSQL},
		{"sql nested array", `SELECT [[1,2],[3]]`, `SELECT [[1,2],[3]]`, template.ClickHouseSQL},
		{"sql array with variable", `SELECT [[{{v}}],[3]]`, `SELECT [['safe'],[3]]`, template.ClickHouseSQL},
		{"sql where operand", `WHERE [[ host = {{v}} ]]`, `WHERE  host = 'safe' `, template.ClickHouseSQL},
		{"sql select item", `SELECT 1 [[, {{v}} ]]`, `SELECT 1 , 'safe' `, template.ClickHouseSQL},
		{"sql not in", `x [[ NOT IN ({{v}}) ]]`, `x  NOT IN ('safe') `, template.ClickHouseSQL},
		{"sql block comment", `SELECT 1 [[ WHERE 0 /* {{ignored}} */ AND {{v}} = 'safe' ]]`, `SELECT 1  WHERE 0 /* {{ignored}} */ AND 'safe' = 'safe' `, template.ClickHouseSQL},
		{"sql line comment", "SELECT 1 [[ WHERE 0 AND {{v}} = 'safe' -- {{ignored}}\n]]", "SELECT 1  WHERE 0 AND 'safe' = 'safe' -- {{ignored}}\n", template.ClickHouseSQL},
		{"sql quoted brackets", `SELECT '[[{{v}}]]'`, `SELECT '[[safe]]'`, template.ClickHouseSQL},
		{"sql quoted dependency only", `SELECT [[ '{{v}}' ]]`, `SELECT  'safe' `, template.ClickHouseSQL},
		{"sql comment dependency only", "SELECT [[ 1 -- {{ignored}}\n]]", "SELECT [[ 1 -- {{ignored}}\n]]", template.ClickHouseSQL},
		{"logs path", `path:/api/* level:={{v}}`, `path:/api/* level:="safe"`, template.LogsQL},
		{"logs dash", `service:my--svc level:={{v}}`, `service:my--svc level:="safe"`, template.LogsQL},
		{"logs dollar", `tag:$tag$ level:={{v}}`, `tag:$tag$ level:="safe"`, template.LogsQL},
		{"logs raw backslash", "* | format `raw\\` as a | format {{v}} as b", "* | format `raw\\` as a | format \"safe\" as b", template.LogsQL},
		{"logs raw optional", "* | format `raw\\` as a [[ | format {{v}} as b ]]", "* | format `raw\\` as a  | format \"safe\" as b ", template.LogsQL},
		{"logs filter block", `_time:5m [[ level:={{v}} ]]`, `_time:5m  level:="safe" `, template.LogsQL},
		{"logs comment", "* [[ level:={{v}} # {{ignored}}\n]]", "*  level:=\"safe\" # {{ignored}}\n", template.LogsQL},
		{"logchef dash", `service=my--svc [[ AND level={{v}} ]]`, `service=my--svc  AND level="safe" `, template.LogchefQL},
		{"logchef hash", `service=my#svc [[ AND level={{v}} ]]`, `service=my#svc  AND level="safe" `, template.LogchefQL},
		{"logchef slash", `path=/api/* [[ AND level={{v}} ]]`, `path=/api/*  AND level="safe" `, template.LogchefQL},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.dialect.Substitute(tt.query, variables, template.Builtins{})
			if err != nil || got != tt.want {
				t.Fatalf("got %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestOptionalBlocksWithNoValues(t *testing.T) {
	for _, dialect := range []template.Dialect{template.ClickHouseSQL, template.LogsQL, template.LogchefQL} {
		got, err := dialect.Substitute(`* [[ level={{missing}} ]]`, nil, template.Builtins{})
		if err != nil || got != "* " {
			t.Fatalf("got %q, %v", got, err)
		}
	}
}

func TestQuotedOptionalBlocks(t *testing.T) {
	tests := []struct {
		name, query, empty, supplied string
		dialect                      template.Dialect
	}{
		{"sql", `SELECT 1 WHERE 1=1 [[AND msg LIKE '%{{x}}%']]`, `SELECT 1 WHERE 1=1 `, `SELECT 1 WHERE 1=1 AND msg LIKE '%safe%'`, template.ClickHouseSQL},
		{"logsql", `* [[msg:"{{x}}"]]`, `* `, `* msg:"safe"`, template.LogsQL},
		{"logchefql", `level=info [[and msg~"{{x}}"]]`, `level=info `, `level=info and msg~"safe"`, template.LogchefQL},
	}
	for _, tt := range tests {
		for _, value := range []string{"", "safe"} {
			t.Run(tt.name+"/"+value, func(t *testing.T) {
				want := tt.empty
				if value != "" {
					want = tt.supplied
				}
				got, err := tt.dialect.Substitute(tt.query, []template.Variable{{Name: "x", Type: template.TypeString, Value: value}}, template.Builtins{})
				t.Logf("value=%q query=%q error=%v", value, got, err)
				if err != nil || got != want {
					t.Fatalf("got %q, %v; want %q", got, err, want)
				}
			})
		}
		t.Run(tt.name+"/absent", func(t *testing.T) {
			got, err := tt.dialect.Substitute(tt.query, nil, template.Builtins{})
			t.Logf("absent query=%q error=%v", got, err)
			if err != nil || got != tt.empty {
				t.Fatalf("got %q, %v; want %q", got, err, tt.empty)
			}
		})
	}
}

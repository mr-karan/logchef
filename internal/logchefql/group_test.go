package logchefql

import "testing"

// The generators handle a group with exactly one child. This pins the grammar
// side of that contract: every parenthesised term becomes a one-child group.
func TestGrammarBuildsOneChildPerGroup(t *testing.T) {
	queries := map[string]int{
		`(a="1")`:                                  1,
		`((a="1"))`:                                2,
		`(a="1" and b="2")`:                        1,
		`(a="1" or b="2") and (c="3" or d="4")`:    2,
		`a="1" or (b="2" and (c="3" or d="4"))`:    2,
		`(a="1" or b="2") and c="3" | a b`:         1,
		`(a="1" or b="2") | count() by a`:          1,
		`((a="1" and b="2") or (c="3")) and d="4"`: 3,
	}
	for query, wantGroups := range queries {
		pq, err := ParseLogchefQL(query)
		if err != nil {
			t.Fatalf("ParseLogchefQL(%q): %v", query, err)
		}
		groups := 0
		var walk func(ASTNode)
		walk = func(node ASTNode) {
			switch n := node.(type) {
			case *QueryNode:
				walk(n.Where)
			case *LogicalNode:
				for _, child := range n.Children {
					walk(child)
				}
			case *GroupNode:
				groups++
				if len(n.Children) != 1 {
					t.Errorf("%q: group has %d children, want 1", query, len(n.Children))
				}
				for _, child := range n.Children {
					walk(child)
				}
			}
		}
		walk(ConvertToAST(pq))
		if groups != wantGroups {
			t.Errorf("%q: %d groups, want %d", query, groups, wantGroups)
		}
	}
}

func TestGeneratorsRejectGroupsWithoutOneChild(t *testing.T) {
	a := &ExpressionNode{Key: "a", Operator: OpEquals, Value: "1"}
	b := &ExpressionNode{Key: "b", Operator: OpEquals, Value: "2"}
	groups := map[string]*GroupNode{
		"empty":     {},
		"nil child": {Children: []ASTNode{nil}},
		"two":       {Children: []ASTNode{a, b}},
	}
	generators := map[string]func(ASTNode) *ParseError{
		"clickhouse": func(node ASTNode) *ParseError {
			_, err := NewSQLGenerator(nil).Generate(node)
			return err
		},
		"logsql": func(node ASTNode) *ParseError {
			_, err := NewLogsQLGenerator(nil).Generate(node)
			return err
		},
		"logql": func(node ASTNode) *ParseError {
			_, err := generateLogQL(node, LogQLTranslateOptions{})
			return err
		},
	}
	for genName, generate := range generators {
		for groupName, group := range groups {
			err := generate(group)
			if err == nil || err.Code != ErrUnsupportedFeature {
				t.Errorf("%s, %s group: err = %v, want %s", genName, groupName, err, ErrUnsupportedFeature)
			}
		}
	}
}

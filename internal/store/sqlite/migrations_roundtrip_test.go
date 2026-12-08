package sqlite

import (
	"database/sql"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestMigrationsRoundTrip applies every migration one at a time, reverts them
// one at a time, and applies them all again on an empty database. After each
// down step the schema must match the one recorded after the same version on
// the way up, and the second climb must end at the first one's schema.
func TestMigrationsRoundTrip(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "round-trip.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := newMigrator(t, db)

	ups, err := fs.Glob(migrationsFS, "migrations/*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	// schemas[v] is the schema at version v; schemas[0] is the empty database.
	schemas := []string{sqliteSchema(t, db)}
	for v := 1; v <= len(ups); v++ {
		if err := m.Steps(1); err != nil {
			t.Fatalf("up to v%d: %v", v, err)
		}
		schemas = append(schemas, sqliteSchema(t, db))
	}
	for v := len(ups); v >= 1; v-- {
		if err := m.Steps(-1); err != nil {
			t.Fatalf("down from v%d: %v", v, err)
		}
		if got := sqliteSchema(t, db); got != schemas[v-1] {
			t.Errorf("down from v%d (%s) leaves a schema that differs from v%d:\n%s", v, filepath.Base(ups[v-1]), v-1, schemaDiff(schemas[v-1], got))
		}
	}
	if err := m.Up(); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if got := sqliteSchema(t, db); got != schemas[len(ups)] {
		t.Errorf("second climb ends at a different schema:\n%s", schemaDiff(schemas[len(ups)], got))
	}
}

// sqliteSchema lists the tables, columns, foreign keys, indexes, views and
// triggers, one per line and sorted. Object SQL goes through normalizeSQL,
// and a table's clauses are sorted, so a table rebuilt by a down file need
// not repeat the original statement's layout.
func sqliteSchema(t *testing.T, db *sql.DB) string {
	t.Helper()
	var lines []string
	add := func(query string) {
		t.Helper()
		rows, err := db.Query(query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		defer rows.Close()
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			values := make([]sql.NullString, len(cols))
			ptrs := make([]any, len(cols))
			for i := range values {
				ptrs[i] = &values[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			parts := make([]string, len(values))
			for i, v := range values {
				parts[i] = v.String
			}
			lines = append(lines, strings.Join(parts, " | "))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	add(`SELECT 'object', type, name, tbl_name, sql FROM sqlite_master
		WHERE name NOT LIKE 'sqlite_%' AND name <> 'schema_migrations'`)
	add(`SELECT 'column', m.name, p.name, lower(p.type), p."notnull", p.dflt_value, p.pk
		FROM sqlite_master m JOIN pragma_table_info(m.name) p
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%' AND m.name <> 'schema_migrations'`)
	add(`SELECT 'foreign key', m.name, f."table", f."from", f."to", f.on_update, f.on_delete
		FROM sqlite_master m JOIN pragma_foreign_key_list(m.name) f
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%' AND m.name <> 'schema_migrations'`)
	for i, line := range lines {
		if fields := strings.SplitN(line, " | ", 5); len(fields) == 5 && fields[0] == "object" {
			fields[4] = normalizeSQL(fields[4])
			if fields[1] == "table" {
				fields[4] = tableShape(fields[4])
			}
			lines[i] = strings.Join(fields, " | ")
		}
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// normalizeSQL drops comments and identifier quotes, lower-cases keywords
// and names, and collapses whitespace, all outside string literals. A
// literal keeps its exact text, so a CHECK that changes 'email' to 'EMAIL'
// still differs.
func normalizeSQL(stmt string) string {
	var b strings.Builder
	inLiteral, space := false, false
	for i := 0; i < len(stmt); i++ {
		c := stmt[i]
		switch {
		case inLiteral:
			b.WriteByte(c)
			inLiteral = c != '\''
		case c == '\'':
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteByte(c)
			inLiteral = true
		case c == '-' && i+1 < len(stmt) && stmt[i+1] == '-':
			for i < len(stmt) && stmt[i] != '\n' {
				i++
			}
			space = true
		case c == '"' || c == '`':
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			space = true
		default:
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			b.WriteByte(c)
		}
	}
	return b.String()
}

// tableShape sorts the column and constraint clauses of a normalised CREATE
// TABLE statement, so a column that ALTER TABLE ADD COLUMN appended matches
// the same column declared in place.
func tableShape(stmt string) string {
	open, end := strings.Index(stmt, "("), strings.LastIndex(stmt, ")")
	if open < 0 || end < open {
		return stmt
	}
	var parts []string
	depth, start, inLiteral := 0, open+1, false
	for i := open + 1; i < end; i++ {
		switch c := stmt[i]; {
		case c == '\'':
			inLiteral = !inLiteral
		case inLiteral:
		case c == '(':
			depth++
		case c == ')':
			depth--
		case c == ',' && depth == 0:
			parts = append(parts, strings.TrimSpace(stmt[start:i]))
			start = i + 1
		}
	}
	parts = append(parts, strings.TrimSpace(stmt[start:end]))
	slices.Sort(parts)
	return stmt[:open+1] + strings.Join(parts, ", ") + ")"
}

// schemaDiff lists the lines only in want (-) and only in got (+).
func schemaDiff(want, got string) string {
	inWant := map[string]bool{}
	for line := range strings.SplitSeq(want, "\n") {
		inWant[line] = true
	}
	inGot := map[string]bool{}
	for line := range strings.SplitSeq(got, "\n") {
		inGot[line] = true
	}
	var b strings.Builder
	for line := range strings.SplitSeq(want, "\n") {
		if !inGot[line] {
			fmt.Fprintf(&b, "- %s\n", line)
		}
	}
	for line := range strings.SplitSeq(got, "\n") {
		if !inWant[line] {
			fmt.Fprintf(&b, "+ %s\n", line)
		}
	}
	return b.String()
}

// TestNormalizeSQL pins what the schema comparison ignores and what it keeps.
func TestNormalizeSQL(t *testing.T) {
	same := [][2]string{
		{"CREATE TABLE t (a TEXT NOT NULL, b INT)", "create table \"t\" (\n  b int, -- note\n  a text not null\n)"},
		{"CHECK (role IN ('a', 'b'))", "check   (role in ('a', 'b'))"},
		{"DEFAULT 'x,y'", "default 'x,y'"},
	}
	for _, pair := range same {
		if a, b := tableShape(normalizeSQL(pair[0])), tableShape(normalizeSQL(pair[1])); a != b {
			t.Errorf("%q and %q normalise to %q and %q, want equal", pair[0], pair[1], a, b)
		}
	}
	differ := [][2]string{
		{"CHECK (kind IN ('email'))", "CHECK (kind IN ('EMAIL'))"},
		{"DEFAULT 'a  b'", "DEFAULT 'a b'"},
		{"DEFAULT '-- not a comment'", "DEFAULT ''"},
		{"CREATE TABLE t (a TEXT DEFAULT 'x,y')", "CREATE TABLE t (a TEXT DEFAULT 'y,x')"},
	}
	for _, pair := range differ {
		if a, b := tableShape(normalizeSQL(pair[0])), tableShape(normalizeSQL(pair[1])); a == b {
			t.Errorf("%q and %q both normalise to %q, want them to differ", pair[0], pair[1], a)
		}
	}
}

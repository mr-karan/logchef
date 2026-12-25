package postgres_test

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mr-karan/logchef/internal/store/postgres/postgrestest"
)

// TestMigrationsRoundTrip applies every up file one at a time, runs the down
// files in reverse, and applies the up files again on an empty schema. After
// each down file the schema must match the one recorded after the same
// version on the way up, and the second climb must end at the first one's
// schema. The store has no down runner; this runs the files directly.
func TestMigrationsRoundTrip(t *testing.T) {
	dsn := postgrestest.EmptyDSN(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()

	ups, err := filepath.Glob("migrations/*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(ups)
	exec := func(path string) {
		t.Helper()
		if _, err := conn.Exec(ctx, readMigration(t, filepath.Base(path))); err != nil {
			t.Fatalf("%s: %v", filepath.Base(path), err)
		}
	}
	// schemas[v] is the schema at version v; schemas[0] is the empty schema.
	schemas := []string{postgresSchema(t, conn)}
	for _, up := range ups {
		exec(up)
		schemas = append(schemas, postgresSchema(t, conn))
	}
	for v := len(ups); v >= 1; v-- {
		down := strings.TrimSuffix(ups[v-1], ".up.sql") + ".down.sql"
		exec(down)
		if got := postgresSchema(t, conn); got != schemas[v-1] {
			t.Errorf("%s leaves a schema that differs from v%d:\n%s", filepath.Base(down), v-1, schemaDiff(schemas[v-1], got))
		}
	}
	for _, up := range ups {
		exec(up)
	}
	if got := postgresSchema(t, conn); got != schemas[len(ups)] {
		t.Errorf("second climb ends at a different schema:\n%s", schemaDiff(schemas[len(ups)], got))
	}
}

// postgresSchema lists the relations, columns, constraints, indexes,
// triggers, functions and types of the current schema, one per line and
// sorted. Column order is left out: a down file can only add a dropped column
// back at the end.
func postgresSchema(t *testing.T, conn *pgx.Conn) string {
	t.Helper()
	ctx := context.Background()
	queries := []string{
		`SELECT 'relation', relname, relkind::text FROM pg_class WHERE relnamespace = current_schema()::regnamespace`,
		`SELECT 'column', table_name, column_name, data_type, udt_name, is_nullable, coalesce(column_default, ''), coalesce(character_maximum_length::text, '')
		   FROM information_schema.columns WHERE table_schema = current_schema()`,
		`SELECT 'constraint', conrelid::regclass::text, conname, pg_get_constraintdef(oid) FROM pg_constraint WHERE connamespace = current_schema()::regnamespace`,
		`SELECT 'index', tablename, indexname, indexdef FROM pg_indexes WHERE schemaname = current_schema()`,
		`SELECT 'trigger', tgrelid::regclass::text, tgname, pg_get_triggerdef(oid) FROM pg_trigger
		   WHERE NOT tgisinternal AND tgrelid IN (SELECT oid FROM pg_class WHERE relnamespace = current_schema()::regnamespace)`,
		`SELECT 'function', proname, pg_get_functiondef(oid) FROM pg_proc WHERE pronamespace = current_schema()::regnamespace`,
		`SELECT 'type', t.typname, coalesce(string_agg(e.enumlabel, ',' ORDER BY e.enumsortorder), '') FROM pg_type t
		   LEFT JOIN pg_enum e ON e.enumtypid = t.oid
		   WHERE t.typnamespace = current_schema()::regnamespace AND t.typtype IN ('e', 'd') GROUP BY t.typname`,
	}
	var lines []string
	for _, query := range queries {
		rows, err := conn.Query(ctx, query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		for rows.Next() {
			values, err := rows.Values()
			if err != nil {
				t.Fatal(err)
			}
			parts := make([]string, len(values))
			for i, v := range values {
				parts[i] = fmt.Sprint(v)
			}
			lines = append(lines, strings.Join(parts, " | "))
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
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

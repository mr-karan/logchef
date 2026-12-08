package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// TestSourcesDownRefusesOtherSources: the 000025 down file cannot keep a
// VictoriaLogs source in the legacy layout, and it runs with foreign keys
// off, so deleting the source there would orphan its alert history and
// collection entries. It refuses instead. Once the source is deleted with
// foreign keys on, as the app does, the down file runs and leaves no
// dangling reference.
func TestSourcesDownRefusesOtherSources(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "sources-down.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := newMigrator(t, db)
	if err := m.Migrate(25); err != nil {
		t.Fatalf("migrate to v25: %v", err)
	}
	mustExec(t, db, `INSERT INTO users (id, email, full_name, role) VALUES (1, 'a@test.dev', 'A', 'admin')`)
	mustExec(t, db, `INSERT INTO teams (id, name) VALUES (1, 'team')`)
	mustExec(t, db, `INSERT INTO sources (id, name, _meta_is_auto_created, source_type, connection_config, identity_key) VALUES
		(1, 'ch', 0, 'clickhouse', '{"host":"ch:9000","username":"u","password":"p","database":"logs","table_name":"http"}', 'clickhouse:ch:9000/logs/http'),
		(2, 'vl', 0, 'victorialogs', '{"base_url":"http://vl:9428"}', 'victorialogs:http://vl:9428')`)
	mustExec(t, db, `INSERT INTO team_sources (team_id, source_id) VALUES (1, 1), (1, 2)`)
	mustExec(t, db, `INSERT INTO saved_queries (id, source_id, name, query_type, query_content, created_by) VALUES (1, 1, 'q-ch', 'sql', 'SELECT 1', 1), (2, 2, 'q-vl', 'logchefql', '*', 1)`)
	mustExec(t, db, `INSERT INTO alerts (id, source_id, name, threshold_operator, threshold_value, severity) VALUES (1, 1, 'a-ch', 'gt', 1, 'info'), (2, 2, 'a-vl', 'gt', 1, 'info')`)
	mustExec(t, db, `INSERT INTO alert_history (alert_id, status) VALUES (1, 'triggered'), (2, 'triggered')`)
	mustExec(t, db, `INSERT INTO collections (id, name, created_by) VALUES (1, 'c', 1)`)
	mustExec(t, db, `INSERT INTO collection_items (collection_id, saved_query_id) VALUES (1, 1), (1, 2)`)

	if err := m.Steps(-1); err == nil || !strings.Contains(err.Error(), "down_000025_refuses_non_clickhouse_sources") {
		t.Fatalf("down from v25 with a VictoriaLogs source = %v, want the refusal", err)
	}
	if got := countRows(t, db, "sources"); got != 2 {
		t.Fatalf("sources after the refusal = %d, want 2", got)
	}
	if err := m.Force(25); err != nil {
		t.Fatal(err)
	}

	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{`PRAGMA foreign_keys = ON`, `DELETE FROM sources WHERE source_type <> 'clickhouse'`, `PRAGMA foreign_keys = OFF`} {
		if _, err := conn.ExecContext(context.Background(), stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	_ = conn.Close()

	if err := m.Steps(-1); err != nil {
		t.Fatalf("down from v25 with only ClickHouse sources: %v", err)
	}
	for table, want := range map[string]int{"sources": 1, "team_sources": 1, "saved_queries": 1, "alerts": 1, "alert_history": 1, "collection_items": 1} {
		if got := countRows(t, db, table); got != want {
			t.Errorf("%s = %d after the down, want %d", table, got, want)
		}
	}
	var dangling int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&dangling); err != nil {
		t.Fatal(err)
	}
	if dangling != 0 {
		t.Errorf("foreign_key_check finds %d dangling references", dangling)
	}
}

// TestQueryTypeDownKeepsIDHighWaterMark: the 000027 down file rebuilds
// saved_queries and alerts and keeps their AUTOINCREMENT high-water marks,
// so the ID of a deleted row is not handed out again.
func TestQueryTypeDownKeepsIDHighWaterMark(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "query-type-down.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := newMigrator(t, db)
	if err := m.Migrate(27); err != nil {
		t.Fatalf("migrate to v27: %v", err)
	}
	mustExec(t, db, `INSERT INTO sources (id, name, _meta_is_auto_created, connection_config, identity_key) VALUES (1, 'ch', 0, '{}', 'ch')`)
	mustExec(t, db, `INSERT INTO saved_queries (id, source_id, name, query_content) VALUES (8, 1, 'eight', 'x'), (9, 1, 'nine', 'x')`)
	mustExec(t, db, `INSERT INTO alerts (id, source_id, name, threshold_operator, threshold_value, severity) VALUES (8, 1, 'eight', 'gt', 1, 'info'), (9, 1, 'nine', 'gt', 1, 'info')`)
	mustExec(t, db, `DELETE FROM saved_queries WHERE id = 9`)
	mustExec(t, db, `DELETE FROM alerts WHERE id = 9`)

	if err := m.Steps(-1); err != nil {
		t.Fatalf("down from v27: %v", err)
	}
	for table, insert := range map[string]string{
		"saved_queries": `INSERT INTO saved_queries (source_id, name, query_type, query_content) VALUES (1, 'next', 'sql', 'x') RETURNING id`,
		"alerts":        `INSERT INTO alerts (source_id, name, threshold_operator, threshold_value, severity) VALUES (1, 'next', 'gt', 1, 'info') RETURNING id`,
	} {
		var id int
		if err := db.QueryRow(insert).Scan(&id); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if id != 10 {
			t.Errorf("next %s id after the down = %d, want 10", table, id)
		}
	}
}

package sqlite

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/golang-migrate/migrate/v4"
)

const (
	oauthMigrationVersion      = 33
	dropDeviceMigrationVersion = 36
	beforeDropDeviceVersion    = dropDeviceMigrationVersion - 1
)

var oauthTables = []string{
	"oauth_grants", "oauth_auth_requests",
	"oauth_access_tokens", "oauth_refresh_tokens",
}

// TestOAuthMigrationUpDown applies and reverts 000033 on an empty database.
func TestOAuthMigrationUpDown(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "oauth-migration.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	assertOAuthMigrationRoundTrip(t, db)
}

// TestOAuthMigrationKeepsUsersAndSources applies and reverts 000033 on a
// v32 database that holds users and sources, and checks that both survive.
func TestOAuthMigrationKeepsUsersAndSources(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "oauth-populated.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	if err := newMigrator(t, db).Migrate(oauthMigrationVersion - 1); err != nil {
		t.Fatalf("migrate to v%d: %v", oauthMigrationVersion-1, err)
	}
	mustExec(t, db, `INSERT INTO users (id, email, full_name, role, status) VALUES (1, 'a@test.dev', 'A', 'admin', 'active'), (2, 'b@test.dev', 'B', 'member', 'active')`)
	mustExec(t, db, `INSERT INTO sources (id, name, _meta_is_auto_created, connection_config, identity_key) VALUES (1, 'one', 0, '{}', 'one'), (2, 'two', 0, '{}', 'two')`)

	assertOAuthMigrationRoundTrip(t, db)
	if got := countRows(t, db, "users"); got != 2 {
		t.Errorf("users = %d after round trip, want 2", got)
	}
	if got := countRows(t, db, "sources"); got != 2 {
		t.Errorf("sources = %d after round trip, want 2", got)
	}
}

func assertOAuthMigrationRoundTrip(t *testing.T, db *sql.DB) {
	t.Helper()
	m := newMigrator(t, db)
	if err := m.Migrate(oauthMigrationVersion - 1); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("migrate to v%d: %v", oauthMigrationVersion-1, err)
	}
	assertOAuthTables(t, db, false)

	if err := m.Migrate(oauthMigrationVersion); err != nil {
		t.Fatalf("migrate up to v%d: %v", oauthMigrationVersion, err)
	}
	assertOAuthTables(t, db, true)
	assertTablePresent(t, db, "oauth_device_authorizations", true)
	mustExec(t, db, `INSERT INTO users (id, email, full_name, role, status) VALUES (900001, 'oauth-migration@test.dev', 'm', 'member', 'active')`)
	mustExec(t, db, `INSERT INTO oauth_grants (user_id, client_id, resource, scopes, created_at) VALUES (900001, 'c', 'r', '[]', 0)`)

	if err := m.Steps(-1); err != nil {
		t.Fatalf("migrate down from v%d: %v", oauthMigrationVersion, err)
	}
	assertOAuthTables(t, db, false)
	if v, dirty, err := m.Version(); err != nil || dirty || v != oauthMigrationVersion-1 {
		t.Fatalf("version after down = %d dirty=%v err=%v", v, dirty, err)
	}
	mustExec(t, db, `DELETE FROM users WHERE id = 900001`)

	if err := m.Up(); err != nil {
		t.Fatalf("migrate up again: %v", err)
	}
	assertOAuthTables(t, db, true)
	assertTablePresent(t, db, "oauth_device_authorizations", false)
}

// TestDropDeviceAuthorizationsMigration checks that 000036 removes the device
// table and its index, and that its down file restores both.
func TestDropDeviceAuthorizationsMigration(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "drop-device.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()
	m := newMigrator(t, db)
	if err := m.Migrate(beforeDropDeviceVersion); err != nil {
		t.Fatalf("migrate to v%d: %v", beforeDropDeviceVersion, err)
	}
	assertTablePresent(t, db, "oauth_device_authorizations", true)
	assertIndexPresent(t, db, "idx_oauth_device_authorizations_expires", true)

	if err := m.Migrate(dropDeviceMigrationVersion); err != nil {
		t.Fatalf("migrate up to v%d: %v", dropDeviceMigrationVersion, err)
	}
	assertTablePresent(t, db, "oauth_device_authorizations", false)
	assertIndexPresent(t, db, "idx_oauth_device_authorizations_expires", false)
	assertOAuthTables(t, db, true)

	if err := m.Steps(-1); err != nil {
		t.Fatalf("migrate down from v%d: %v", dropDeviceMigrationVersion, err)
	}
	assertTablePresent(t, db, "oauth_device_authorizations", true)
	assertIndexPresent(t, db, "idx_oauth_device_authorizations_expires", true)
}

func assertOAuthTables(t *testing.T, db *sql.DB, want bool) {
	t.Helper()
	for _, table := range oauthTables {
		assertTablePresent(t, db, table, want)
	}
}

func assertTablePresent(t *testing.T, db *sql.DB, name string, want bool) {
	t.Helper()
	assertSchemaObject(t, db, "table", name, want)
}

func assertIndexPresent(t *testing.T, db *sql.DB, name string, want bool) {
	t.Helper()
	assertSchemaObject(t, db, "index", name, want)
}

func assertSchemaObject(t *testing.T, db *sql.DB, kind, name string, want bool) {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = ? AND name = ?`, kind, name).Scan(&n); err != nil {
		t.Fatalf("look up %s %s: %v", kind, name, err)
	}
	if (n == 1) != want {
		t.Fatalf("%s %s present = %v, want %v", kind, name, n == 1, want)
	}
}

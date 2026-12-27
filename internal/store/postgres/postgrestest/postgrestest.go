// Package postgrestest gives each test its own Postgres database.
package postgrestest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/store/postgres"
)

const (
	envDSN = "LOGCHEF_TEST_POSTGRES_DSN"
	// schema holds each test's tables. It is not public, so a migration that
	// names public fails its test.
	schema         = "logchef_test"
	templatePrefix = "logchef_template_"
	timeout        = 30 * time.Second
)

// template is the migrated database that DSN copies.
var template struct {
	once sync.Once
	name string
	err  error
	// lock holds the advisory lock that marks the template as in use. It stays
	// open until the process exits.
	lock *pgx.Conn
}

// DSN creates a database that holds the migrated schema and returns its
// connection string. Call it once per test and reuse the result for connections
// that must share data. Tests skip when LOGCHEF_TEST_POSTGRES_DSN is unset; its
// role must be allowed to create databases. Callers must close their
// connections before the test's cleanup drops the database.
func DSN(t testing.TB) string {
	t.Helper()
	base := baseDSN(t)
	template.once.Do(func() { template.name, template.err = buildTemplate(base) })
	if template.err != nil {
		t.Fatalf("building migrated postgres template: %v", template.err)
	}
	return createDatabase(t, base, template.name)
}

// EmptyDSN is DSN without the migrations, for tests that run them.
func EmptyDSN(t testing.TB) string {
	t.Helper()
	base := baseDSN(t)
	dsn := createDatabase(t, base, "template1")
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := createSchema(ctx, dsn); err != nil {
		t.Fatal(err)
	}
	return dsn
}

// CloneDSN copies the database behind a connection string from this package.
// Close every connection to that database first.
func CloneDSN(t testing.TB, dsn string) string {
	t.Helper()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("parse DSN to clone failed")
	}
	return createDatabase(t, baseDSN(t), cfg.Database)
}

func baseDSN(t testing.TB) string {
	t.Helper()
	dsn := os.Getenv(envDSN)
	if dsn == "" {
		t.Skip(envDSN + " not set")
	}
	return dsn
}

func createDatabase(t testing.TB, base, source string) string {
	t.Helper()
	name := schema + "_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	dsn, err := scopedDSN(base, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := execOnce(base, "CREATE DATABASE "+identifier(name)+" TEMPLATE "+identifier(source)); err != nil {
		t.Fatalf("create test database: %v", err)
	}
	t.Cleanup(func() {
		if err := execOnce(base, "DROP DATABASE "+identifier(name)); err != nil {
			t.Errorf("drop test database: %v", err)
		}
	})
	return dsn
}

// buildTemplate migrates the database that DSN copies in this process. A test
// binary has no exit hook that could drop it, so each process first drops the
// templates of processes that have exited.
func buildTemplate(base string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	conn, err := pgx.Connect(ctx, base)
	if err != nil {
		return "", fmt.Errorf("connect: %w", err)
	}
	template.lock = conn
	if err := dropDeadTemplates(ctx, conn); err != nil {
		return "", err
	}
	key := rand.Int64() //nolint:gosec // G404: only has to be unique among running tests
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", key); err != nil {
		return "", fmt.Errorf("lock template: %w", err)
	}
	name := templatePrefix + strconv.FormatInt(key, 10)
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+identifier(name)); err != nil {
		return "", fmt.Errorf("create template: %w", err)
	}
	dsn, err := scopedDSN(base, name)
	if err != nil {
		return "", err
	}
	if err := createSchema(ctx, dsn); err != nil {
		return "", err
	}
	db, err := postgres.New(ctx, postgres.Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Config: config.PostgresConfig{DSN: dsn},
	})
	if err != nil {
		return "", err
	}
	return name, db.Close()
}

// dropDeadTemplates drops every template whose advisory lock is free: the
// process that built it has exited.
func dropDeadTemplates(ctx context.Context, conn *pgx.Conn) error {
	rows, err := conn.Query(ctx, "SELECT datname FROM pg_database WHERE starts_with(datname, $1)", templatePrefix)
	if err != nil {
		return fmt.Errorf("list templates: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list templates: %w", err)
	}
	for _, name := range names {
		key, err := strconv.ParseInt(strings.TrimPrefix(name, templatePrefix), 10, 64)
		if err != nil {
			continue
		}
		var dead bool
		if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", key).Scan(&dead); err != nil {
			return fmt.Errorf("check template %s: %w", name, err)
		}
		if !dead {
			continue
		}
		_, dropErr := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+identifier(name))
		_, unlockErr := conn.Exec(ctx, "SELECT pg_advisory_unlock($1)", key)
		if err := errors.Join(dropErr, unlockErr); err != nil {
			return fmt.Errorf("drop template %s: %w", name, err)
		}
	}
	return nil
}

func createSchema(ctx context.Context, dsn string) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect for test schema: %w", err)
	}
	_, err = conn.Exec(ctx, "CREATE SCHEMA "+schema)
	if err := errors.Join(err, conn.Close(ctx)); err != nil {
		return fmt.Errorf("create test schema: %w", err)
	}
	return nil
}

// execOnce runs one statement on its own connection, because CREATE and DROP
// DATABASE cannot run from the database they name.
func execOnce(dsn, query string) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	_, err = conn.Exec(ctx, query)
	return errors.Join(err, conn.Close(ctx))
}

// scopedDSN points base at a database. The application name is unique to the
// database, so a test can find its own backends in pg_stat_activity.
func scopedDSN(base, database string) (string, error) {
	if !strings.HasPrefix(base, "postgres://") && !strings.HasPrefix(base, "postgresql://") {
		return base + " dbname=" + database + " search_path=" + schema + " application_name=" + database, nil
	}
	parsed, err := url.Parse(base)
	if err != nil {
		return "", errors.New("parse " + envDSN + " failed") // The parse error would print the password.
	}
	query := parsed.Query()
	query.Del("dbname")
	query.Set("search_path", schema)
	query.Set("application_name", database)
	parsed.Path, parsed.RawQuery = "/"+database, query.Encode()
	return parsed.String(), nil
}

func identifier(name string) string { return pgx.Identifier{name}.Sanitize() }

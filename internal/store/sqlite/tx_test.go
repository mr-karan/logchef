package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

func newTxTestDB(t *testing.T) *DB {
	t.Helper()
	db, err := New(context.Background(), Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Config: config.SQLiteConfig{Path: filepath.Join(t.TempDir(), "tx.db")},
	})
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func makeUser(email string) *models.User {
	return &models.User{Email: email, FullName: email, Role: models.UserRoleMember, Status: "active"}
}

// A committed transaction's writes are visible afterwards.
func TestWithTx_Commit(t *testing.T) {
	db := newTxTestDB(t)
	ctx := context.Background()

	err := db.WithTx(ctx, func(tx store.StoreOps) error {
		return tx.CreateUser(ctx, makeUser("commit@example.com"))
	})
	if err != nil {
		t.Fatalf("WithTx: %v", err)
	}

	if _, err := db.GetUserByEmail(ctx, "commit@example.com"); err != nil {
		t.Fatalf("user should exist after commit, got: %v", err)
	}
}

// When fn returns an error the whole transaction is rolled back.
func TestWithTx_RollbackOnError(t *testing.T) {
	db := newTxTestDB(t)
	ctx := context.Background()

	boom := errors.New("boom")
	err := db.WithTx(ctx, func(tx store.StoreOps) error {
		if err := tx.CreateUser(ctx, makeUser("rollback@example.com")); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("WithTx should surface fn's error, got: %v", err)
	}

	if _, err := db.GetUserByEmail(ctx, "rollback@example.com"); !models.IsNotFound(err) {
		t.Fatalf("user should not exist after rollback, got err: %v", err)
	}
}

// Reads inside the transaction see that transaction's uncommitted writes — i.e.
// reads route through the tx connection, not SQLite's separate read pool.
func TestWithTx_ReadAfterWriteInTx(t *testing.T) {
	db := newTxTestDB(t)
	ctx := context.Background()

	err := db.WithTx(ctx, func(tx store.StoreOps) error {
		if err := tx.CreateUser(ctx, makeUser("raw@example.com")); err != nil {
			return err
		}
		// Not yet committed; a read on the separate pool would miss this.
		u, err := tx.GetUserByEmail(ctx, "raw@example.com")
		if err != nil {
			return err
		}
		if u.Email != "raw@example.com" {
			t.Errorf("read-after-write mismatch: %q", u.Email)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithTx: %v", err)
	}
}

// A panic inside fn rolls back and re-panics rather than committing.
func TestWithTx_RollbackOnPanic(t *testing.T) {
	db := newTxTestDB(t)
	ctx := context.Background()

	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic to propagate")
			}
		}()
		_ = db.WithTx(ctx, func(tx store.StoreOps) error {
			if err := tx.CreateUser(ctx, makeUser("panic@example.com")); err != nil {
				return err
			}
			panic("kaboom")
		})
	}()

	if _, err := db.GetUserByEmail(ctx, "panic@example.com"); !models.IsNotFound(err) {
		t.Fatalf("user should not exist after panic rollback, got err: %v", err)
	}
}

// A writer that cannot get SQLite's lock within busy_timeout gets
// models.ErrDatabaseBusy, so the request can answer 503 and be retried.
func TestWithTx_BusyMapsToErrDatabaseBusy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "busy.db")
	open := func() *DB {
		db, err := New(context.Background(), Options{
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Config: config.SQLiteConfig{Path: path},
		})
		if err != nil {
			t.Fatalf("sqlite.New: %v", err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	holder, waiter := open(), open()
	ctx := context.Background()
	// The waiter's single write connection gives up after 50ms instead of the
	// 5s every real connection waits.
	if _, err := waiter.writeDB.ExecContext(ctx, "PRAGMA busy_timeout = 50"); err != nil {
		t.Fatalf("set busy_timeout: %v", err)
	}
	err := holder.WithTx(ctx, func(tx store.StoreOps) error {
		if err := tx.CreateUser(ctx, makeUser("holder@example.com")); err != nil {
			return err
		}
		err := waiter.WithTx(ctx, func(tx store.StoreOps) error {
			return tx.CreateUser(ctx, makeUser("waiter@example.com"))
		})
		if !models.IsDatabaseBusy(err) {
			t.Errorf("waiter WithTx = %v, want ErrDatabaseBusy", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("holder WithTx: %v", err)
	}
	if _, err := waiter.GetUserByEmail(ctx, "waiter@example.com"); !models.IsNotFound(err) {
		t.Fatalf("busy transaction wrote a row: %v", err)
	}
}

// waitTxDone cancels the transaction's context and waits until database/sql
// has rolled the transaction back, so the next statement or Commit reports
// sql.ErrTxDone rather than the context error.
func waitTxDone(t *testing.T, cancel context.CancelFunc, tx store.StoreOps) {
	t.Helper()
	cancel()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err := tx.GetUserByEmail(context.Background(), "nobody@example.com")
		if errors.Is(err, sql.ErrTxDone) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("transaction not rolled back after cancel, last error: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
}

// A transaction whose context is cancelled reports the cancellation, not only
// sql.ErrTxDone, whether the failure surfaces from fn or from Commit.
func TestWithTx_CancelledContextReportsCancellation(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func(error) error
	}{
		{"commit", func(error) error { return nil }},
		{"statement", func(err error) error { return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newTxTestDB(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			err := db.WithTx(ctx, func(tx store.StoreOps) error {
				waitTxDone(t, cancel, tx)
				return tc.fn(tx.CreateUser(context.Background(), makeUser("late@example.com")))
			})
			if !errors.Is(err, context.Canceled) || !errors.Is(err, sql.ErrTxDone) {
				t.Fatalf("WithTx error should wrap context.Canceled and sql.ErrTxDone, got: %v", err)
			}
			if _, err := db.GetUserByEmail(context.Background(), "late@example.com"); !models.IsNotFound(err) {
				t.Fatalf("user should not exist after a cancelled transaction, got err: %v", err)
			}
		})
	}
}

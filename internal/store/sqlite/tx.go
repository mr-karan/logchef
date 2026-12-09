package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// busy reports whether err is SQLite's answer to a writer that could not get
// the lock within busy_timeout. Callers map it to models.ErrDatabaseBusy, so
// the request can be retried as a whole. The extended result code keeps the
// primary code in its low byte.
func busy(err error) bool {
	var sqliteErr *sqlite.Error
	if !errors.As(err, &sqliteErr) {
		return false
	}
	switch sqliteErr.Code() & 0xff {
	case sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED:
		return true
	}
	return false
}

// translateBusy wraps a busy driver error in models.ErrDatabaseBusy and
// leaves every other error as it is.
func translateBusy(err error) error {
	if busy(err) {
		return fmt.Errorf("%w: %w", models.ErrDatabaseBusy, err)
	}
	return err
}

// withCtxErr adds ctx's error to sql.ErrTxDone once ctx has ended.
// database/sql rolls a transaction back in the background when its context
// is cancelled, so a later statement or Commit can report only ErrTxDone.
// Callers such as the job runner must still see that the work was cancelled.
func withCtxErr(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, sql.ErrTxDone) && !errors.Is(err, ctxErr) {
		return fmt.Errorf("%w: %w", ctxErr, err)
	}
	return err
}

// WithTx runs fn inside a single write transaction and satisfies
// store.TxRunner. The store.StoreOps handed to fn routes every read and write
// through that transaction, so read-after-write within fn is consistent. It
// commits when fn returns nil and rolls back on any error or panic (re-panicking
// after rollback).
//
// Nested transactions are unsupported: the handle given to fn shares this DB's
// type but is tx-scoped and must not be used to start another transaction.
func (db *DB) WithTx(ctx context.Context, fn func(tx store.StoreOps) error) (err error) {
	// A tx-scoped handle already holds the single write connection; starting
	// another transaction on it would deadlock. Reject nesting explicitly.
	if db.inTx {
		return fmt.Errorf("nested transactions are not supported")
	}

	tx, err := db.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", translateBusy(err))
	}

	// Point both queriers at the transaction connection. SQLite uses a separate
	// read pool that cannot see this tx's uncommitted writes, so a tx-scoped
	// store must never touch it — routing reads through the tx fixes that.
	// WithTx rebinds the write handle's prepared statements onto this tx so the
	// transaction reuses them instead of re-parsing SQL.
	q := db.writeQueries.WithTx(tx)
	txDB := *db
	txDB.readQueries = q
	txDB.writeQueries = q
	txDB.inTx = true

	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
	}()

	if err := fn(&txDB); err != nil {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			db.log.Error("failed to roll back transaction", "error", rbErr, "cause", err)
		}
		return translateBusy(withCtxErr(ctx, err))
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", translateBusy(withCtxErr(ctx, err)))
	}
	return nil
}

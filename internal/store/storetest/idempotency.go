package storetest

import (
	"net/http"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

func testIdempotencyKeys(t *testing.T, db store.Store) {
	ctx := t.Context()
	key := store.IdempotencyKey{Principal: "user:1", Action: "report.run", Key: "daily"}
	now := time.Now().Truncate(time.Millisecond)
	lease := now.Add(time.Minute)
	expires := now.Add(24 * time.Hour)
	if ok, err := db.ReserveIdempotencyKey(ctx, key, "hash", "first", now, lease); err != nil || !ok {
		t.Fatalf("reserve: %v %v", ok, err)
	}
	if ok, err := db.ReserveIdempotencyKey(ctx, key, "other", "second", now, lease); err != nil || ok {
		t.Fatalf("duplicate: %v %v", ok, err)
	}
	row, err := db.GetIdempotencyKey(ctx, key)
	if err != nil || row.RequestHash != "hash" || !row.ReservedAt.Equal(now) || row.Sealed || row.Completed {
		t.Fatalf("reservation = %+v, %v", row, err)
	}
	if ok, err := db.ReserveIdempotencyKey(ctx, key, "hash", "second", lease, lease.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("takeover: %v %v", ok, err)
	}
	if ok, err := db.ReleaseIdempotencyKey(ctx, "first"); err != nil || ok {
		t.Fatalf("stale release: %v %v", ok, err)
	}
	checkSealedKey(t, db, key, expires)
}

func checkSealedKey(t *testing.T, db store.Store, key store.IdempotencyKey, expires time.Time) {
	t.Helper()
	ctx := t.Context()
	if ok, err := db.SealIdempotencyKey(ctx, "second", expires); err != nil || !ok {
		t.Fatalf("seal: %v %v", ok, err)
	}
	if ok, err := db.ReleaseIdempotencyKey(ctx, "second"); err != nil || ok {
		t.Fatalf("released a sealed key: %v %v", ok, err)
	}
	for _, status := range []int{99, 600} {
		if ok, err := db.CompleteIdempotencyKey(ctx, "second", status, "", expires); err == nil || ok {
			t.Fatalf("accepted invalid status %d", status)
		}
	}
	const body = `{"id":1}`
	if ok, err := db.CompleteIdempotencyKey(ctx, "second", http.StatusAccepted, body, expires); err != nil || !ok {
		t.Fatalf("complete: %v %v", ok, err)
	}
	if ok, err := db.CompleteIdempotencyKey(ctx, "first", http.StatusOK, "late", expires); err != nil || ok {
		t.Fatalf("stale completion: %v %v", ok, err)
	}
	row, err := db.GetIdempotencyKey(ctx, key)
	if err != nil || !row.Completed || row.StatusCode != http.StatusAccepted || row.ResponseBody != body {
		t.Fatalf("completed = %+v, %v", row, err)
	}
	if err := db.PruneIdempotencyKeys(ctx, expires); err != nil {
		t.Fatal(err)
	}
	if _, err := db.GetIdempotencyKey(ctx, key); !models.IsNotFound(err) {
		t.Fatalf("expired lookup: %v", err)
	}
}

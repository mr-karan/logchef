package sqlite

import (
	"strings"
	"testing"

	"github.com/mr-karan/logchef/internal/store/storetest"
)

func TestIdempotencyLookupPlan(t *testing.T) {
	db := newTxTestDB(t)
	query := storetest.GeneratedQuery(t, "sqlc/queries.sql.go", "getIdempotencyKey")
	row := db.readDB.QueryRowContext(t.Context(), "EXPLAIN QUERY PLAN "+query, "user", "action", "key")
	var id, parent, unused int
	var detail string
	if err := row.Scan(&id, &parent, &unused, &detail); err != nil {
		t.Fatal(err)
	}
	t.Log(detail)
	if !strings.Contains(detail, "SEARCH idempotency_keys USING INDEX") || !strings.Contains(detail, "principal_key=? AND action_id=? AND idempotency_key=?") {
		t.Fatal("lookup did not use the composite index")
	}
}

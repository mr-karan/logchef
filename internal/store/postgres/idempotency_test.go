package postgres_test

import (
	"strings"
	"testing"

	"github.com/mr-karan/logchef/internal/store/postgres/postgrestest"
	"github.com/mr-karan/logchef/internal/store/storetest"
)

func TestIdempotencyLookupPlan(t *testing.T) {
	ctx := t.Context()
	conn := connect(t, ctx, postgrestest.DSN(t))
	query := storetest.GeneratedQuery(t, "sqlc/queries.sql.go", "getIdempotencyKey")
	var detail string
	if err := conn.QueryRow(ctx, "EXPLAIN "+query, "user", "action", "key").Scan(&detail); err != nil {
		t.Fatal(err)
	}
	t.Log(detail)
	if !strings.Contains(detail, "Index Scan using idempotency_keys_pkey") {
		t.Fatal("lookup did not use the composite index")
	}
}

package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"testing"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// strictAuditInspect fails the test on a success event whose handler staged
// no target, or no fields for a Staged action. As a recorder's Inspect, it
// sees the events a transaction inserts as well as root inserts.
func strictAuditInspect(t testing.TB) func(models.AuditEvent) {
	return func(e models.AuditEvent) {
		var detail map[string]any
		if err := json.Unmarshal(e.Detail, &detail); err != nil {
			t.Errorf("audit event %s has detail %s: %v", e.Action, e.Detail, err)
		}
		if detail["unstaged"] == true {
			t.Errorf("audit event %s on %s %s: the handler staged no target or fields", e.Action, e.HTTPMethod, e.Route)
		}
	}
}

func testAuditRecorder(t testing.TB, st store.AuditStore) *audit.Recorder {
	return audit.New(audit.Options{
		Store:   st,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Inspect: strictAuditInspect(t),
	})
}

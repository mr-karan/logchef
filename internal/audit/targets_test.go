package audit_test

import (
	"testing"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/pkg/models"
)

func TestSessionAuditTargetIdentifiesKnownUser(t *testing.T) {
	const email = "sign-in@example.com"
	for _, tc := range []struct {
		name string
		user *models.UserID
		id   string
	}{
		{"known user", new(models.UserID(42)), "42"},
		{"unknown user", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := audit.Target{Type: "user", ID: tc.id, Label: email}
			if got := audit.SessionUserTarget(tc.user, email); got != want {
				t.Errorf("session target = %+v, want %+v", got, want)
			}
		})
	}
}

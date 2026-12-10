package alerts

import (
	"strings"
	"testing"
	"time"

	"github.com/mr-karan/logchef/pkg/models"
)

// TestEmailNamesTheGroup: a grouped rule's email names its group in the
// subject and the body, and a line break in a group value from log data
// cannot start a new header.
func TestEmailNamesTheGroup(t *testing.T) {
	notification := AlertNotification{
		AlertName: "errors", Severity: models.AlertSeverityCritical, Status: models.AlertStatusTriggered,
		Group: map[string]string{"service": "checkout\r\nBcc: victim@example.com"},
	}
	subject := emailSubject(notification)
	if want := "[Logchef] errors [service=checkout  Bcc: victim@example.com] (CRITICAL) TRIGGERED"; subject != want {
		t.Errorf("subject = %q, want %q", subject, want)
	}
	if body := emailBody(notification); !strings.Contains(body, "Group: service=checkout") {
		t.Errorf("body = %q, want a Group line", body)
	}
}

func TestEmailShowsOnlyAvailableDetails(t *testing.T) {
	at := time.Date(2026, 12, 9, 15, 0, 0, 0, time.UTC)
	n := AlertNotification{
		AlertName: "errors", Severity: models.AlertSeverityCritical, Status: models.AlertStatusNoData,
		TriggeredAt: at, ThresholdOp: models.AlertThresholdGreaterThan, ThresholdValue: 10,
	}
	if subject := emailSubject(n); subject != "[Logchef] errors (CRITICAL) NO DATA" {
		t.Errorf("subject = %q, want the ungrouped no-data subject", subject)
	}
	body := emailBody(n)
	if !strings.Contains(body, "\nValue: no data\n") {
		t.Errorf("body = %q, want the no-data value line", body)
	}
	for _, absent := range []string{"Group:", "Source:", "Source ID:", "Frequency:", "Lookback:", "Message:", "Description:", "Query:", "View:"} {
		if strings.Contains(body, "\n"+absent) {
			t.Errorf("empty notification has a %q line", absent)
		}
	}

	n.Status = models.AlertStatusTriggered
	n.SourceID, n.Value = 42, 12.5
	n.FrequencySecs, n.LookbackSecs = 60, 300
	n.Message, n.Description, n.Query = "threshold crossed", "check errors", "SELECT count()"
	n.GeneratorURL = "https://logs.example.com/alerts/7"
	body = emailBody(n)
	for _, line := range []string{
		"Source ID: 42",
		"Value: 12.5000",
		"Frequency: 60s",
		"Lookback: 300s",
		"Message: threshold crossed",
		"Description: check errors",
		"Query: SELECT count()",
		"View: https://logs.example.com/alerts/7",
	} {
		if !strings.Contains(body, "\n"+line+"\n") {
			t.Errorf("notification is missing %q: %s", line, body)
		}
	}
	n.SourceName = "production"
	body = emailBody(n)
	if !strings.Contains(body, "\nSource: production\n") || strings.Contains(body, "\nSource ID:") {
		t.Errorf("a named source should appear by name: %s", body)
	}
}

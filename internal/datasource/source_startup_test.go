package datasource_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/loki"
	"github.com/mr-karan/logchef/internal/store/sqlite"
	"github.com/mr-karan/logchef/internal/store/sqlite/sqlitetest"
	"github.com/mr-karan/logchef/internal/victorialogs"
	"github.com/mr-karan/logchef/pkg/models"
)

// Sources whose backends hang must not hold up the server start. They still
// evaluate alerts, log their own failure, and connect without a restart once
// their backend answers.
func TestStartupDoesNotWaitForHTTPSources(t *testing.T) {
	const perKind = 3
	answer := make(chan struct{})
	probes := map[string]chan struct{}{
		"/health":             make(chan struct{}, 2*perKind),
		"/loki/api/v1/labels": make(chan struct{}, 2*perKind),
	}
	var up atomic.Bool
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probe, ok := probes[r.URL.Path]
		if !ok {
			_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"7"]}]}}`)
			return
		}
		select {
		case probe <- struct{}{}:
		default:
		}
		select {
		case <-answer:
		case <-r.Context().Done():
			return
		}
		if !up.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_, _ = io.WriteString(w, `{"status":"success","data":[]}`)
	}))
	t.Cleanup(backend.Close)

	var logs bytes.Buffer // Read only after the providers close.
	log := slog.New(slog.NewTextHandler(&logs, nil))
	db, err := sqlite.New(t.Context(), sqlite.Options{Logger: slog.New(slog.DiscardHandler), Config: config.SQLiteConfig{Path: sqlitetest.Path(t)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := datasource.NewService(db, log)
	vp, lp := victorialogs.NewProvider(log), loki.NewProvider(log)
	t.Cleanup(func() { _ = vp.Close(); _ = lp.Close() })
	svc.Register(vp)
	svc.Register(lp)

	alerts := map[models.SourceType]datasource.AlertQueryRequest{
		models.SourceTypeVictoriaLogs: {Language: models.QueryLanguageLogsQL, Query: "* | stats count() value"},
		models.SourceTypeLoki:         {Language: models.QueryLanguageLogQL, Query: `count_over_time({app="0"}[1m])`},
	}
	var sources []*models.Source
	for kind := range alerts {
		for i := range perKind {
			source := &models.Source{Name: fmt.Sprint(kind, i), SourceType: kind, MetaTSField: "_time",
				ConnectionConfig: json.RawMessage(fmt.Sprintf(`{"base_url":%q,"selector":"{app=\"%d\"}","tenant":{"account_id":"%d"}}`, backend.URL, i, i))}
			if err := db.CreateSource(t.Context(), source); err != nil {
				t.Fatal(err)
			}
			sources = append(sources, source)
		}
	}

	if err := svc.InitializeAllSources(t.Context()); err != nil {
		t.Fatal(err)
	}
	for path, probe := range probes {
		if n := len(probe); n != 0 {
			t.Fatalf("startup waited for %d requests to %s, want none", n, path)
		}
	}
	if n := len(vp.CachedSourceIDs()) + len(lp.CachedSourceIDs()); n != len(sources) {
		t.Fatalf("startup registered %d sources for health checks, want %d", n, len(sources))
	}

	vp.StartBackgroundHealthChecks(10 * time.Millisecond)
	lp.StartBackgroundHealthChecks(10 * time.Millisecond)
	for _, probe := range probes {
		for range perKind {
			<-probe
		}
	}
	for _, source := range sources {
		req := alerts[source.SourceType]
		req.At, req.LookbackSeconds = time.Now(), 60
		if result, err := svc.EvaluateAlert(t.Context(), source.ID, req); err != nil || len(result.Logs) != 1 {
			t.Errorf("%s alert before the first health result: %v, %v", source.Name, result, err)
		}
		if svc.CachedSourceConnectionStatus(source) {
			t.Errorf("%s reported connected before its backend answered", source.Name)
		}
	}

	// The second round starts after every source recorded the first.
	close(answer)
	for _, probe := range probes {
		<-probe
	}
	up.Store(true)
	deadline := time.Now().Add(10 * time.Second)
	for _, source := range sources {
		for !svc.CachedSourceConnectionStatus(source) {
			if time.Now().After(deadline) {
				t.Fatalf("%s did not connect after its backend came back", source.Name)
			}
			time.Sleep(time.Millisecond)
		}
	}

	_ = vp.Close()
	_ = lp.Close()
	for _, source := range sources {
		var failed, healthy int
		for line := range strings.SplitSeq(logs.String(), "\n") {
			if !strings.Contains(line+" ", fmt.Sprintf("source_id=%d ", source.ID)) {
				continue
			}
			if strings.Contains(line, "level=WARN") {
				failed++
			}
			if strings.Contains(line, "source healthy") {
				healthy++
			}
		}
		if failed != 1 || healthy != 1 {
			t.Errorf("%s logged %d failures and %d recoveries, want one of each", source.Name, failed, healthy)
		}
	}
}

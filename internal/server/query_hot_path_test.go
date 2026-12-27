package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/cache"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

type sourceReadStore struct {
	store.Store
	reads atomic.Int32
}

func (s *sourceReadStore) GetSource(ctx context.Context, id models.SourceID) (*models.Source, error) {
	s.reads.Add(1)
	return s.Store.GetSource(ctx, id)
}

type sourceReadProvider struct{ auditQueryProvider }

func (*sourceReadProvider) Histogram(context.Context, *models.Source, datasource.HistogramRequest) (*datasource.HistogramResult, error) {
	return &datasource.HistogramResult{}, nil
}

func TestQueryReadsSourceOnce(t *testing.T) {
	const window = `"start_time":"2026-09-01T00:00:00Z","end_time":"2026-09-01T01:00:00Z","timezone":"UTC"`
	const cached = `,"cache":{"scope":"dashboard","ttl_seconds":30}`
	for _, sourceType := range []models.SourceType{models.SourceTypeClickHouse, models.SourceTypeVictoriaLogs} {
		t.Run(string(sourceType), func(t *testing.T) {
			s := newDashboardTestServer(t)
			db := &sourceReadStore{Store: s.store}
			s.store = db
			s.config = &config.Config{
				Query:          config.QueryConfig{DefaultPreviewLimit: 100, MaxPreviewLimit: 1000, DefaultTimeoutSeconds: 10},
				DashboardCache: config.DashboardCacheConfig{MaxTTL: time.Minute, MaxEntryBytes: 4096, MaxConcurrentFills: 1},
			}
			s.dashCache = cache.New(cache.Config{Enabled: true, MaxEntryBytes: 4096, MaxBytes: 1 << 20})
			t.Cleanup(s.dashCache.Close)
			s.queryRecords = make(chan queryRecord, 32)
			s.datasources = datasource.NewService(db, s.log)
			s.datasources.Register(&sourceReadProvider{auditQueryProvider{succeedingQueryProvider: succeedingQueryProvider{sourceType: sourceType}}})
			source := &models.Source{Name: "source-reads", SourceType: sourceType}
			if sourceType == models.SourceTypeVictoriaLogs {
				source.ConnectionConfig = json.RawMessage(`{"url":"http://localhost:9428"}`)
			}
			if err := db.CreateSource(t.Context(), source); err != nil {
				t.Fatal(err)
			}
			app := fiber.New()
			user, src := authorizeTestSource(t, db, source.ID)
			for path, handler := range map[string]fiber.Handler{
				"logs": s.handleQueryLogs, "logchefql": s.handleLogchefQLQuery, "histogram": s.handleGetHistogram, "windowed": s.handleWindowedQuery,
			} {
				withAuthorizedSource(app, s, "/teams/:teamID/sources/:sourceID/"+path, user, handler)
			}

			type request struct {
				name, path, body, cache string
				reads                   int32
			}
			requests := []request{}
			for path, body := range map[string]string{
				"logs": `"query_text":"q",` + window, "logchefql": `"query":"level=\"error\"",` + window, "histogram": `"query_text":"q",` + window,
			} {
				requests = append(requests,
					request{path, path, body, "", 1},
					request{path + " cache miss", path, body + cached, "MISS", 1},
					request{path + " cache hit", path, body + cached, "HIT", 1})
			}
			if sourceType == models.SourceTypeVictoriaLogs {
				requests = append(requests, request{"windowed logsql", "windowed", `"query_language":"logsql","query_text":"q",` + window, "", 1})
			}
			for _, r := range requests {
				db.reads.Store(0)
				req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/teams/%d/sources/%d/%s", src.TeamID(), source.ID, r.path), strings.NewReader("{"+r.body+"}"))
				req.Header.Set("Content-Type", "application/json")
				resp, err := doTest(app, req)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil {
					t.Fatal(err)
				}
				if got := resp.Header.Get("X-Logchef-Cache"); resp.StatusCode != http.StatusOK || got != r.cache {
					t.Fatalf("%s: status %d, cache %q, body %s", r.name, resp.StatusCode, got, body)
				}
				if got := db.reads.Load(); got != r.reads {
					t.Errorf("%s read the source %d times, want %d", r.name, got, r.reads)
				}
			}
		})
	}
}

func TestQuerySkipsSourcePreflight(t *testing.T) {
	var health, schema, queries atomic.Int32
	env := newErrorResponseServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			health.Add(1)
			w.WriteHeader(http.StatusOK)
		case "/select/logsql/field_names":
			schema.Add(1)
			_, _ = io.WriteString(w, `{"values":[]}`)
		case "/select/logsql/query":
			queries.Add(1)
			_, _ = io.WriteString(w, `{"_msg":"query-result"}`+"\n")
		default:
			t.Errorf("unexpected backend request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	path := fmt.Sprintf("/api/v1/teams/%d/sources/%d/logs/query", env.team, env.vlSource)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"query_text":"*"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(env.cookie)
	resp, err := doTest(env.s.app, req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "query-result") {
		t.Fatalf("query returned %d %s", resp.StatusCode, body)
	}
	if queries.Load() != 1 || health.Load() != 0 || schema.Load() != 0 {
		t.Fatalf("backend requests query=%d health=%d schema=%d, want 1/0/0", queries.Load(), health.Load(), schema.Load())
	}
}

func TestQueryDisconnectedSourceError(t *testing.T) {
	env := newErrorResponseServer(t, func(http.ResponseWriter, *http.Request) {
		t.Error("disconnected ClickHouse query contacted VictoriaLogs")
	})
	path := fmt.Sprintf("/api/v1/teams/%d/sources/%d/logs/query", env.team, env.chSource)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"query_text":"SELECT 1"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(env.cookie)
	resp, err := doTest(env.s.app, req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var result Response
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusInternalServerError || result.Status != "error" || result.ErrorType != string(models.DatabaseErrorType) {
		t.Fatalf("disconnected query returned %d %+v", resp.StatusCode, result)
	}
}

func TestQueryDoesNotWaitForSourceStatus(t *testing.T) {
	started, release := make(chan struct{}, 1), make(chan struct{})
	env := newErrorResponseServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		_, _ = io.WriteString(w, `{"_msg":"query-result"}`+"\n")
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		// GetSource checks the connection, as a team source detail request does.
		_, _ = env.s.datasources.GetSource(ctx, env.vlSource)
	}()
	defer func() {
		close(release)
		<-finished
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("health check did not start")
	}
	path := fmt.Sprintf("/api/v1/teams/%d/sources/%d/logs/query", env.team, env.vlSource)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"query_text":"*"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(env.cookie)
	resp, err := doTest(env.s.app, req)
	if err != nil {
		t.Fatalf("query waited for the blocked status check: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "query-result") {
		t.Fatalf("query returned %d %s", resp.StatusCode, body)
	}
}

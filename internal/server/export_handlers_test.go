package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	ch "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/gofiber/fiber/v3"
	"github.com/valyala/fasthttp"

	"github.com/mr-karan/logchef/internal/audit"
	"github.com/mr-karan/logchef/internal/clickhouse"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/pkg/models"
)

// Regression guard for the P0 where /exports and /logs/export required raw_sql
// and rejected the web UI's query_text body ("raw_sql is required"). Both fields
// must be accepted, preferring raw_sql, falling back to query_text.
func TestExportQueryTextFallback(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		rawSQL    string
		queryText string
		want      string
	}{
		{name: "raw_sql only", rawSQL: "SELECT 1", queryText: "", want: "SELECT 1"},
		{name: "query_text only (the regression)", rawSQL: "", queryText: "SELECT 2", want: "SELECT 2"},
		{name: "both prefer raw_sql", rawSQL: "SELECT 1", queryText: "SELECT 2", want: "SELECT 1"},
		{name: "raw_sql blank falls through", rawSQL: "   ", queryText: "SELECT 3", want: "SELECT 3"},
		{name: "neither", rawSQL: "", queryText: "", want: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := exportQueryText(tc.rawSQL, tc.queryText); got != tc.want {
				t.Fatalf("exportQueryText(%q, %q) = %q, want %q", tc.rawSQL, tc.queryText, got, tc.want)
			}
		})
	}
}

// A query_text-only export body (as the web UI sends) must bind and resolve to a
// non-empty query — the exact shape that regressed.
func TestCreateExportJobRequestAcceptsQueryText(t *testing.T) {
	t.Parallel()

	var req models.CreateExportJobRequest
	body := `{"query_text":"SELECT _timestamp FROM smtp.logs LIMIT 1","format":"csv"}`
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatalf("unmarshal query_text-only body: %v", err)
	}
	if got := exportQueryText(req.RawSQL, req.QueryText); strings.TrimSpace(got) == "" {
		t.Fatalf("query_text-only body resolved to empty query (regression); RawSQL=%q QueryText=%q", req.RawSQL, req.QueryText)
	}
}

func TestNormalizeExplicitExportFormat(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		input  string
		want   string
		wantOK bool
	}{
		{name: "csv", input: "csv", want: "csv", wantOK: true},
		{name: "ndjson", input: "ndjson", want: "ndjson", wantOK: true},
		{name: "jsonl alias", input: "jsonl", want: "ndjson", wantOK: true},
		{name: "mixed case", input: "NdJsOn", want: "ndjson", wantOK: true},
		{name: "blank", input: "", want: "", wantOK: false},
		{name: "invalid", input: "xlsx", want: "", wantOK: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, ok := normalizeExplicitExportFormat(tc.input)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("normalizeExplicitExportFormat(%q) = (%q, %v), want (%q, %v)", tc.input, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestInferExportFormatFromAccept(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		accept string
		want   string
	}{
		{name: "csv accept", accept: "text/csv", want: "csv"},
		{name: "ndjson accept", accept: "application/x-ndjson", want: "ndjson"},
		{name: "jsonl accept", accept: "application/jsonl", want: "ndjson"},
		{name: "wildcard defaults ndjson", accept: "*/*", want: "ndjson"},
		{name: "blank defaults ndjson", accept: "", want: "ndjson"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := inferExportFormatFromAccept(tc.accept); got != tc.want {
				t.Fatalf("inferExportFormatFromAccept(%q) = %q, want %q", tc.accept, got, tc.want)
			}
		})
	}
}

func TestExportJobURLsAreRelativePaths(t *testing.T) {
	t.Parallel()

	job := &models.ExportJob{
		ID:        "export-123",
		SourceID:  9,
		Status:    models.ExportJobStatusComplete,
		Format:    "csv",
		ExpiresAt: time.Now().UTC().Add(time.Hour),
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}

	resp := exportJobResponse(models.TeamID(5), job)

	wantStatus := "/api/v1/teams/5/sources/9/exports/export-123"
	if resp.StatusURL != wantStatus {
		t.Fatalf("StatusURL = %q, want %q", resp.StatusURL, wantStatus)
	}
	if strings.Contains(resp.StatusURL, "://") {
		t.Fatalf("StatusURL should be a relative path, got %q", resp.StatusURL)
	}

	wantDownload := "/api/v1/teams/5/sources/9/exports/export-123/download"
	if resp.DownloadURL != wantDownload {
		t.Fatalf("DownloadURL = %q, want %q", resp.DownloadURL, wantDownload)
	}
	if strings.Contains(resp.DownloadURL, "://") {
		t.Fatalf("DownloadURL should be a relative path, got %q", resp.DownloadURL)
	}
}

func TestExportQueriesClickHouse(t *testing.T) {
	addr := os.Getenv("LOGCHEF_TEST_CLICKHOUSE_ADDR")
	if addr == "" {
		t.Skip("set LOGCHEF_TEST_CLICKHOUSE_ADDR to run against ClickHouse")
	}
	for _, tc := range []struct {
		name, body, want string
		settings         *models.ClickHouseQuerySettings
		jobOnly          bool
	}{
		{name: "optional block", body: `{"query_text":"SELECT 1 AS value [[WHERE 1={{x}}]]","format":"ndjson"}`, want: `"row":{"value":1}`},
		{
			name:    "nullable timestamp from outer join",
			body:    `{"query_text":"SELECT l.number AS id, r.ts AS ts FROM numbers(2) AS l LEFT JOIN (SELECT 0 AS id, -3 AS diff, toDateTime64('2026-01-02 03:04:05.123456789', 9, 'UTC') AS ts) AS r ON l.number = r.id ORDER BY abs(r.diff) DESC SETTINGS join_use_nulls = 1","format":"csv"}`,
			want:    "id,ts\n0,2026-01-02T03:04:05.123456789Z\n1,\n",
			jobOnly: true,
		},
		{name: "byte cap the result stays under", body: `{"query_text":"SELECT number FROM numbers(30)","format":"ndjson"}`, want: `"truncation":"none"`, settings: &models.ClickHouseQuerySettings{MaxResultBytes: new(int64(1_000_000))}},
		{name: "silent byte cap", body: `{"query_text":"SELECT number FROM numbers(10000) SETTINGS max_block_size=10, max_threads=1","format":"ndjson"}`, want: `"truncation":"unknown"`, settings: &models.ClickHouseQuerySettings{MaxResultBytes: new(int64(100)), ResultOverflowMode: new("break")}},
	} {
		for _, operation := range []string{"stream", "job"} {
			if tc.jobOnly && operation == "stream" {
				continue
			}
			t.Run(tc.name+"/"+operation, func(t *testing.T) {
				s := newDashboardTestServer(t)
				s.config = &config.Config{Export: config.ExportConfig{
					MaxRows: 100, DefaultTimeoutSeconds: 5, MaxTimeoutSeconds: 10,
					ArtifactTTL: time.Hour, Formats: []string{"ndjson", "csv"},
				}}
				s.clickhouse = clickhouse.NewManager(s.log)
				t.Cleanup(func() { _ = s.clickhouse.Close() })
				s.datasources = datasource.NewService(s.store, s.log)
				s.datasources.Register(datasource.NewClickHouseProvider(s.clickhouse, s.log))
				source := &models.Source{Name: "export", SourceType: models.SourceTypeClickHouse,
					Connection: models.ConnectionInfo{Host: addr, Database: "system", TableName: "one", Settings: tc.settings}}
				if err := s.store.CreateSource(t.Context(), source); err != nil {
					t.Fatal(err)
				}
				if err := s.clickhouse.AddSource(t.Context(), source); err != nil {
					t.Fatal(err)
				}
				user, src := authorizeTestSource(t, s.store, source.ID)
				handler := s.handleExportLogs
				if operation == "job" {
					handler = s.handleCreateExportJob
				}
				s.audit = testAuditRecorder(t, s.store)
				app := fiber.New()
				withAuthorizedSource(app, s, "/teams/:teamID/sources/:sourceID/export", user, handler).Name(string(audit.LogExportCreate))
				req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/teams/%d/sources/%d/export", src.TeamID(), source.ID),
					strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				resp, err := doTest(app, req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				if operation == "stream" {
					if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), tc.want) || strings.Contains(string(body), `"type":"error"`) {
						t.Fatalf("status=%d body=%s", resp.StatusCode, body)
					}
					return
				}
				if resp.StatusCode != http.StatusAccepted {
					t.Fatalf("status=%d body=%s", resp.StatusCode, body)
				}
				var result struct {
					Data models.ExportJobResponse `json:"data"`
				}
				if err := json.Unmarshal(body, &result); err != nil {
					t.Fatal(err)
				}
				deadline := time.Now().Add(10 * time.Second)
				for time.Now().Before(deadline) {
					job, err := s.store.GetExportJob(t.Context(), result.Data.ID)
					if err != nil {
						t.Fatal(err)
					}
					if job.Status == models.ExportJobStatusFailed {
						t.Fatalf("export failed: %s", job.ErrorMessage)
					}
					if job.Status == models.ExportJobStatusComplete {
						t.Cleanup(func() { _ = os.Remove(job.FilePath) })
						data, err := os.ReadFile(job.FilePath)
						if err != nil {
							t.Fatal(err)
						}
						if !strings.Contains(string(data), tc.want) || strings.Contains(string(data), `"type":"error"`) {
							t.Fatalf("artifact=%s", data)
						}
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
				t.Fatal("export did not finish before deadline")
			})
		}
	}
}

func TestExportStreamLogsWriterPanic(t *testing.T) {
	const panicValue = "export writer failed"
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	_, cancel := context.WithCancel(t.Context())
	defer cancel()
	stream := newExportStream(log, cancel, func() {}, func(error) {}, func(io.Writer) {
		panic(panicValue)
	})
	defer stream.Close()

	if _, err := io.ReadAll(stream); err == nil || !strings.Contains(err.Error(), panicValue) {
		t.Fatalf("stream error = %v, want recovered panic", err)
	}
	for _, want := range []string{"level=ERROR", `panic="` + panicValue + `"`, "stack=", "export_handlers_test.go:"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("panic log missing %q: %s", want, &logs)
		}
	}
}

type exportQueryHook func(context.Context) error

func (hook exportQueryHook) BeforeQuery(ctx context.Context, _ string) (context.Context, error) {
	return ctx, hook(ctx)
}

func (exportQueryHook) AfterQuery(context.Context, string, error, time.Duration) {}

type droppedExportClient struct{}

func (droppedExportClient) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func newTestExportResponse(t *testing.T, hook exportQueryHook) (*fasthttp.Response, *clickhouse.Manager, *models.Source, *clickhouse.Client) {
	t.Helper()
	s := newDashboardTestServer(t)
	s.config = &config.Config{Export: config.ExportConfig{
		MaxRows: 100, DefaultTimeoutSeconds: 10, Formats: []string{"ndjson"},
	}}
	s.audit = testAuditRecorder(t, s.store)
	s.clickhouse = clickhouse.NewManager(s.log, hook)
	t.Cleanup(func() { _ = s.clickhouse.Close() })
	s.datasources = datasource.NewService(s.store, s.log)
	s.datasources.Register(datasource.NewClickHouseProvider(s.clickhouse, s.log))
	source := &models.Source{Name: "export", SourceType: models.SourceTypeClickHouse,
		Connection: models.ConnectionInfo{Host: "127.0.0.1:0", Database: "system", TableName: "one"}}
	if err := s.store.CreateSource(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	if err := s.datasources.InitializeSource(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	client, err := s.clickhouse.GetConnection(source.ID)
	if err != nil {
		t.Fatal(err)
	}
	user, src := authorizeTestSource(t, s.store, source.ID)
	app := fiber.New()
	withAuthorizedSource(app, s, "/teams/:teamID/sources/:sourceID/export", user, s.handleExportLogs).Name(string(audit.LogExportCreate))

	var request fasthttp.RequestCtx
	request.Request.Header.SetMethod(http.MethodPost)
	request.Request.Header.SetContentType("application/json")
	request.Request.SetRequestURI(fmt.Sprintf("/teams/%d/sources/%d/export", src.TeamID(), source.ID))
	request.Request.SetBodyString(`{"query_text":"SELECT 1","format":"ndjson"}`)
	app.Handler()(&request)
	if !request.Response.IsBodyStream() {
		t.Fatalf("expected stream, got status %d and body %s", request.Response.StatusCode(), request.Response.Body())
	}
	t.Cleanup(func() { _ = request.Response.CloseBodyStream() })
	return &request.Response, s.clickhouse, source, client
}

func TestExportHeaderWriteFailureReleasesRetiredPool(t *testing.T) {
	response, manager, source, client := newTestExportResponse(t, func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.Context().Done():
			return context.Canceled
		}
	})
	if err := manager.RemoveSource(source.ID); err != nil {
		t.Fatal(err)
	}
	// Wait for the manager's initial health check so only the export can
	// keep the retired pool open.
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	response.ImmediateHeaderFlush = true
	if err := response.Write(bufio.NewWriter(droppedExportClient{})); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("write response: %v, want a failed header write", err)
	}
	if err := client.Ping(t.Context(), "", ""); !errors.Is(err, ch.ErrConnectionClosed) {
		t.Errorf("aborted export kept the retired pool open: %v", err)
	}
}

func TestExportMidStreamCloseReleasesRetiredPoolAfterQueryReturns(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan struct{})
	canceled := make(chan error, 1)
	allowReturn := make(chan struct{})
	response, manager, source, client := newTestExportResponse(t, func(queryCtx context.Context) error {
		close(started)
		<-queryCtx.Done()
		canceled <- queryCtx.Err()
		select {
		case <-allowReturn:
		case <-ctx.Done():
		}
		return queryCtx.Err()
	})
	stream := response.BodyStream()
	go func() { _, _ = stream.Read(make([]byte, 1)) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("export query did not start")
	}

	replacement, err := manager.PrepareSource(ctx, source, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.ReplaceSource(replacement); err != nil {
		_ = replacement.Close()
		t.Fatal(err)
	}
	// Drain health checks so the export holds the only lease on the old pool.
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
	if err := response.CloseBodyStream(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-canceled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("query context error = %v, want cancellation", err)
		}
	case <-ctx.Done():
		t.Fatal("closing the stream did not cancel the query")
	}

	// A canceled ping checks whether the driver pool is closed without dialing.
	probeCtx, cancelProbe := context.WithCancel(t.Context())
	cancelProbe()
	if err := client.Ping(probeCtx, "", ""); !errors.Is(err, context.Canceled) {
		t.Errorf("retired pool closed before the canceled query returned: %v", err)
	}
	close(allowReturn)
	waitFor(t, func() bool {
		return errors.Is(client.Ping(probeCtx, "", ""), ch.ErrConnectionClosed)
	})
}

// exportCapabilityProvider reports the exports capability only when exports is set.
type exportCapabilityProvider struct {
	fakeClickHouseCompiler
	exports bool
}

func (p *exportCapabilityProvider) Describe() datasource.Descriptor {
	descriptor := p.fakeClickHouseCompiler.Describe()
	if p.exports {
		descriptor.Capabilities = []datasource.Capability{datasource.CapabilityExports}
	}
	return descriptor
}

func TestExportRequestValidation(t *testing.T) {
	const (
		unsupportedFormat = "Unsupported export format. Use csv or ndjson."
		streamingCSV      = "Streaming CSV exports are not supported. Create an export job instead."
	)
	cases := []struct {
		name       string
		noExports  bool
		formats    []string
		accept     string
		body       string
		wantStream string
		wantJob    string
	}{
		{name: "source without exports", noExports: true, body: `{"raw_sql":"SELECT 1"}`,
			wantStream: "Exports are not supported for this source type yet", wantJob: "Exports are not supported for this source type yet"},
		{name: "invalid body", body: `{`, wantStream: "Invalid request body", wantJob: "Invalid request body"},
		{name: "missing query", body: `{"format":"ndjson"}`,
			wantStream: "raw_sql (or query_text) is required", wantJob: "raw_sql (or query_text) is required"},
		{name: "unknown format", body: `{"raw_sql":"SELECT 1","format":"xml"}`, wantStream: unsupportedFormat, wantJob: unsupportedFormat},
		{name: "format not allowed", formats: []string{"csv"}, body: `{"query_text":"SELECT 1","format":"jsonl"}`,
			wantStream: unsupportedFormat, wantJob: unsupportedFormat},
		{name: "explicit csv", body: `{"raw_sql":"SELECT 1","format":"CSV","query_timeout":120}`,
			wantStream: streamingCSV, wantJob: "query timeout cannot exceed 60 seconds for Download"},
		{name: "csv from accept", accept: "text/csv", body: `{"raw_sql":"SELECT 1","query_timeout":120}`,
			wantStream: streamingCSV, wantJob: "query timeout cannot exceed 60 seconds for Download"},
		{name: "default format", formats: []string{"ndjson"}, body: `{"raw_sql":"SELECT 1","query_timeout":120}`,
			wantStream: "Query timeout cannot exceed 60 seconds for Download", wantJob: unsupportedFormat},
		{name: "invalid timeout", body: `{"raw_sql":"SELECT 1","format":"ndjson","query_timeout":0}`,
			wantStream: "Query timeout must be a positive number", wantJob: "Query timeout must be a positive number"},
	}
	for _, tc := range cases {
		for _, endpoint := range []string{"stream", "job"} {
			t.Run(tc.name+"/"+endpoint, func(t *testing.T) {
				s := newDashboardTestServer(t)
				s.config = &config.Config{}
				s.config.Export.Formats = []string{"csv", "ndjson"}
				if tc.formats != nil {
					s.config.Export.Formats = tc.formats
				}
				s.config.Export.DefaultTimeoutSeconds = 30
				s.config.Export.MaxTimeoutSeconds = 60
				s.datasources = datasource.NewService(s.store, s.log)
				s.datasources.Register(&exportCapabilityProvider{exports: !tc.noExports})
				source := &models.Source{Name: "export-validation", SourceType: models.SourceTypeClickHouse}
				if err := s.store.CreateSource(t.Context(), source); err != nil {
					t.Fatal(err)
				}
				user, src := authorizeTestSource(t, s.store, source.ID)
				app := fiber.New()
				handler, want := s.handleExportLogs, tc.wantStream
				if endpoint == "job" {
					handler, want = s.handleCreateExportJob, tc.wantJob
				}
				withAuthorizedSource(app, s, "/teams/:teamID/sources/:sourceID/export", user, handler)
				req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/teams/%d/sources/%d/export", src.TeamID(), source.ID), strings.NewReader(tc.body))
				req.Header.Set("Content-Type", "application/json")
				if tc.accept != "" {
					req.Header.Set("Accept", tc.accept)
				}
				resp, err := doTest(app, req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				var body map[string]any
				if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != http.StatusBadRequest || body["message"] != want || body["error_type"] != string(models.ValidationErrorType) {
					t.Fatalf("status=%d body=%v, want 400 %q", resp.StatusCode, body, want)
				}
			})
		}
	}
}

func TestExportSourceLoadFailureLogs(t *testing.T) {
	for _, endpoint := range []struct{ name, want string }{
		{"stream", "failed to get source for export"},
		{"job", "failed to get source for export job"},
	} {
		t.Run(endpoint.name, func(t *testing.T) {
			s := newDashboardTestServer(t)
			s.datasources = datasource.NewService(s.store, s.log)
			s.datasources.Register(&exportCapabilityProvider{exports: true})
			source := &models.Source{Name: "export-source-error", SourceType: models.SourceTypeClickHouse}
			if err := s.store.CreateSource(t.Context(), source); err != nil {
				t.Fatal(err)
			}
			user, src := authorizeTestSource(t, s.store, source.ID)
			var logs bytes.Buffer
			s.log = slog.New(slog.NewJSONHandler(&logs, nil))
			handler := s.handleExportLogs
			if endpoint.name == "job" {
				handler = s.handleCreateExportJob
			}
			app := fiber.New()
			withAuthorizedSource(app, s, "/teams/:teamID/sources/:sourceID/export", user, func(c fiber.Ctx) error {
				if err := s.store.(interface{ Close() error }).Close(); err != nil {
					return err
				}
				return handler(c)
			})
			path := fmt.Sprintf("/teams/%d/sources/%d/export", src.TeamID(), source.ID)
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"raw_sql":"SELECT 1"}`))
			req.Header.Set("Content-Type", "application/json")
			resp, err := doTest(app, req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusInternalServerError {
				t.Fatalf("status=%d, want 500", resp.StatusCode)
			}
			var entry struct {
				Message  string          `json:"msg"`
				SourceID models.SourceID `json:"source_id"`
				Error    string          `json:"error"`
			}
			if err := json.Unmarshal(bytes.TrimSpace(logs.Bytes()), &entry); err != nil {
				t.Fatal(err)
			}
			if entry.Message != endpoint.want || entry.SourceID != source.ID || entry.Error == "" {
				t.Fatalf("log=%+v, want message %q, source %d, and an error", entry, endpoint.want, source.ID)
			}
		})
	}
}

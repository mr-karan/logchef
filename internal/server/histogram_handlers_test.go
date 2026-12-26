package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	ch "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/gofiber/fiber/v3"

	"github.com/mr-karan/logchef/internal/clickhouse"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/core"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/pkg/models"
)

func TestHistogramAdmissionLifecycle(t *testing.T) {
	s := newDashboardTestServer(t)
	s.config = &config.Config{}
	s.datasources = datasource.NewService(s.store, s.log)
	s.datasources.Register(datasource.NewClickHouseProvider(clickhouse.NewManager(s.log), s.log))
	s.config.Query.MaxConcurrentPerUser = 1
	s.config.DashboardCache.MaxConcurrentFills = 1
	source := &models.Source{Name: "histogram-admission", Connection: models.ConnectionInfo{
		Host: "ch:9000", Username: "default", Database: "default", TableName: "histogram_admission",
	}}
	if err := s.store.CreateSource(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	_, src := authorizeTestSource(t, s.store, source.ID)
	// The source disappears after authorization, so execution reaches the
	// datasource lookup and fails there.
	if err := s.store.DeleteSource(t.Context(), source.ID); err != nil {
		t.Fatal(err)
	}
	userID, sourceID, teamID := src.UserID(), src.SourceID(), src.TeamID()
	params := core.HistogramParams{Query: "SELECT * FROM logs", Window: "1m"}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.executeHistogram(ctx, QueryClassHistogram, src, source, params); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled execution: %v", err)
	}

	// An explorer view issues a log query and a histogram together, so a busy
	// preview slot must not reject the histogram that accompanies it.
	previewID, err := queryTracker.StartQuery(QueryClassPreview, userID, sourceID, teamID, params.Query, cancel, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.executeHistogram(context.Background(), QueryClassHistogram, src, source, params); !errors.Is(err, core.ErrSourceNotFound) {
		t.Fatalf("preview query blocked the histogram beside it: %v", err)
	}
	queryTracker.RemoveQuery(previewID)

	for _, tc := range []struct {
		name  string
		class QueryClass
	}{
		{"histogram", QueryClassHistogram},
		{"dashboard", QueryClassDashboard},
	} {
		t.Run(tc.name, func(t *testing.T) {
			queryID, err := queryTracker.StartQuery(tc.class, userID, sourceID, teamID, params.Query, cancel, 1, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { queryTracker.RemoveQuery(queryID) })
			_, err = s.executeHistogram(context.Background(), tc.class, src, source, params)
			if _, ok := errors.AsType[*QueryAdmissionError](err); !ok {
				t.Fatalf("%s class did not bound itself: %v", tc.class, err)
			}
		})
	}

	// A failed datasource lookup must release admission for the next attempt.
	for range 2 {
		_, err := s.executeHistogram(context.Background(), QueryClassHistogram, src, source, params)
		if !errors.Is(err, core.ErrSourceNotFound) {
			t.Fatalf("datasource failure did not release admission: %v", err)
		}
	}
}

func TestHistogramErrorResponses(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		status  int
		message string
	}{
		{"bucket budget", fmt.Errorf("provider: %w", models.ErrHistogramBudgetExceeded), fiber.StatusBadRequest, models.ErrHistogramBudgetExceeded.Error()},
		{"stream filters", fmt.Errorf("provider: %w", &datasource.ValidationError{Field: "extra_stream_filters", Message: "unsupported source"}), fiber.StatusBadRequest, "unsupported source"},
		{"validation cause", fmt.Errorf("%s: %w", internalDetail, &datasource.ValidationError{Field: "window", Message: "invalid histogram window", Err: errors.New(internalDetail)}), fiber.StatusBadRequest, "invalid histogram window"},
		{"admission", &QueryAdmissionError{Message: "Too many active preview queries"}, fiber.StatusTooManyRequests, "Too many active preview queries"},
		{"canceled fill", fmt.Errorf("provider: %w", context.Canceled), fiber.StatusRequestTimeout, "Request cancelled"},
		{"server timeout", fmt.Errorf("query: %w", &ch.Exception{Code: 159, Message: internalDetail}), fiber.StatusRequestTimeout, "Request timed out"},
		{"socket timeout", fmt.Errorf("query: %w", &ch.Exception{Code: 209, Message: internalDetail}), fiber.StatusRequestTimeout, "Request timed out"},
		// Only the code of a ClickHouse error outside the public diagnostics.
		{"memory limit", &ch.Exception{Code: 241, Message: internalDetail}, fiber.StatusInternalServerError, histogramFailure + " (ClickHouse error code 241)"},
		{"fill deadline", context.DeadlineExceeded, fiber.StatusRequestTimeout, "Request timed out"},
		{"untyped invalid error", fmt.Errorf("invalid response: %s", internalDetail), fiber.StatusInternalServerError, histogramFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := fiber.New()
			s := &Server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			app.Get("/", func(c fiber.Ctx) error {
				return s.sendQueryError(c, 1, tc.err, histogramFailure, "Histogram generation")
			})
			response, err := doTest(app, httptest.NewRequest(http.MethodGet, "/", http.NoBody))
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != tc.status {
				t.Fatalf("status=%d, want %d", response.StatusCode, tc.status)
			}
			var body Response
			if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body.Message != tc.message {
				t.Errorf("message = %q, want %q", body.Message, tc.message)
			}
		})
	}
}

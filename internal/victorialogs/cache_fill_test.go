package victorialogs

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/mr-karan/logchef/pkg/models"
)

// fieldBackend answers every request with one field name and counts the
// requests other than health checks.
func fieldBackend(t *testing.T, field string) (string, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			hits.Add(1)
		}
		_, _ = fmt.Fprintf(w, `{"values":[{"value":%q,"hits":1}]}`, field)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &hits
}

// A read that missed the cache while the entry was being replaced does not
// overwrite the connection that a newer write installed meanwhile: later
// reads use the newer backend.
func TestCacheFillKeepsANewerConnection(t *testing.T) {
	t.Parallel()
	urlA, hitsA := fieldBackend(t, "from_a")
	urlB, hitsB := fieldBackend(t, "from_b")
	row := func(url string) *models.Source {
		return &models.Source{ID: 7, SourceType: models.SourceTypeVictoriaLogs, MetaTSField: "_time",
			ConnectionConfig: []byte(fmt.Sprintf(`{"base_url":%q}`, url))}
	}
	p := NewProvider(slog.New(slog.NewTextHandler(io.Discard, nil)))
	paused, release := make(chan struct{}), make(chan struct{})
	p.beforeCacheFill = func(models.SourceID) {
		close(paused)
		<-release
	}

	// The entry for row A was removed for a newer write, so this read of
	// row A misses and stops before it fills the cache.
	done := make(chan error, 1)
	go func() {
		_, err := p.GetSourceSchema(context.Background(), row(urlA))
		done <- err
	}()
	<-paused
	if err := p.InitializeSource(context.Background(), row(urlB)); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	beforeA, beforeB := hitsA.Load(), hitsB.Load()
	columns, err := p.GetSourceSchema(context.Background(), row(urlA))
	if err != nil {
		t.Fatal(err)
	}
	if hitsA.Load() != beforeA || hitsB.Load() == beforeB {
		t.Errorf("a later read hit A %d and B %d times, want only B", hitsA.Load()-beforeA, hitsB.Load()-beforeB)
	}
	for _, c := range columns {
		if c.Name == "from_a" {
			t.Errorf("a later read returned A's columns %v", columns)
		}
	}
}

package datasource_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/loki"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/internal/victorialogs"
	"github.com/mr-karan/logchef/pkg/models"
)

type refreshStore struct {
	store.Store
	reads   atomic.Int64
	stall   *pausePoint
	stallAt int64
}

func (s *refreshStore) GetSource(ctx context.Context, id models.SourceID) (*models.Source, error) {
	call := s.reads.Add(1)
	source, err := s.Store.GetSource(ctx, id)
	if s.stall != nil && call == s.stallAt {
		close(s.stall.reached)
		select {
		case <-s.stall.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return source, err
}

type refreshProvider struct {
	*victorialogs.Provider
	installs atomic.Int64
	stall    *pausePoint
}

func (p *refreshProvider) CacheSourceConnection(ctx context.Context, source *models.Source) error {
	p.installs.Add(1)
	return p.Provider.CacheSourceConnection(ctx, source)
}

func (p *refreshProvider) GetSourceSchema(ctx context.Context, source *models.Source) ([]models.ColumnInfo, error) {
	if p.stall != nil {
		close(p.stall.reached)
		select {
		case <-p.stall.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return p.Provider.GetSourceSchema(ctx, source)
}

func newRefreshService(t *testing.T, db store.Store) (*datasource.Service, *refreshProvider) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := datasource.NewService(db, log)
	provider := &refreshProvider{Provider: victorialogs.NewProvider(log)}
	svc.Register(provider)
	t.Cleanup(func() { _ = provider.Close() })
	return svc, provider
}

func refreshConfig(url string) string {
	return fmt.Sprintf(`{"base_url":%q}`, url)
}

func TestConcurrentSourceRefreshAndWarmRead(t *testing.T) {
	forEachStore(t, func(t *testing.T, db store.Store) {
		writer, _ := newRefreshService(t, db)
		observed := &refreshStore{Store: db}
		reader, provider := newRefreshService(t, observed)
		id := createReplicaSource(t, writer, models.SourceTypeVictoriaLogs, "_time", refreshConfig(fieldBackend(t, "new_field")))

		var queries sync.WaitGroup
		for range 8 {
			queries.Go(func() {
				columns, err := reader.GetSourceSchema(t.Context(), id)
				if err != nil || !slices.ContainsFunc(columns, func(c models.ColumnInfo) bool { return c.Name == "new_field" }) {
					t.Errorf("schema after concurrent refresh = %v, %v", columns, err)
				}
			})
		}
		queries.Wait()
		if installs := provider.installs.Load(); installs != 1 {
			t.Errorf("concurrent requests installed %d connections, want one", installs)
		}

		before := observed.reads.Load()
		for range 3 {
			if _, err := reader.GetSourceSchema(t.Context(), id); err != nil {
				t.Fatal(err)
			}
		}
		if got := observed.reads.Load() - before; got != 3 {
			t.Errorf("three warm requests made %d source reads, want three", got)
		}
	})
}

func TestStaleRefreshDoesNotOverwriteLocalPublication(t *testing.T) {
	forEachStore(t, func(t *testing.T, db store.Store) {
		observed := &refreshStore{Store: db}
		svc, _ := newRefreshService(t, observed)
		id := createReplicaSource(t, svc, models.SourceTypeVictoriaLogs, "_time", refreshConfig(fieldBackend(t, "old_field")))
		source, err := db.GetSource(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		source.ConnectionConfig = json.RawMessage(refreshConfig(fieldBackend(t, "stale_field")))
		if err := db.UpdateSource(t.Context(), source); err != nil {
			t.Fatal(err)
		}

		stall := &pausePoint{reached: make(chan struct{}), release: make(chan struct{})}
		observed.stall, observed.stallAt = stall, observed.reads.Load()+2
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			columns, err := svc.GetSourceSchema(ctx, id)
			if err == nil && !slices.ContainsFunc(columns, func(c models.ColumnInfo) bool { return c.Name == "local_field" }) {
				err = fmt.Errorf("stale refresh returned %v", columns)
			}
			done <- err
		}()
		select {
		case <-stall.reached:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		local := fieldBackend(t, "local_field")
		publishCtx, stop := context.WithTimeout(ctx, 3*time.Second)
		defer stop()
		if _, _, err := svc.UpdateSource(publishCtx, id, &models.UpdateSourceRequest{Connection: json.RawMessage(refreshConfig(local))}, nil); err != nil {
			t.Fatalf("local publication waited on the stale read: %v", err)
		}
		close(stall.release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestDeletedSourceCannotBeRefilledByInFlightRead(t *testing.T) {
	forEachStore(t, func(t *testing.T, db store.Store) {
		writer, _ := newRefreshService(t, db)
		reader, provider := newRefreshService(t, db)
		id := createReplicaSource(t, writer, models.SourceTypeVictoriaLogs, "_time", refreshConfig(fieldBackend(t, "old_field")))
		stall := &pausePoint{reached: make(chan struct{}), release: make(chan struct{})}
		provider.stall = stall
		ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := reader.GetSourceSchema(ctx, id)
			done <- err
		}()
		select {
		case <-stall.reached:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if _, err := writer.DeleteSource(ctx, id, nil); err != nil {
			t.Fatal(err)
		}
		if err := reader.ReconcileDeletedSources(ctx); err != nil {
			t.Fatal(err)
		}
		close(stall.release)
		if err := <-done; err != nil {
			t.Errorf("in-flight read after eviction: %v", err)
		}
		if ids := provider.CachedSourceIDs(); len(ids) != 0 {
			t.Errorf("in-flight read restored cached sources %v", ids)
		}
	})
}

func TestIdleSweepEvictsHTTPConnectionsAfterFailedHealthCheck(t *testing.T) {
	forEachStore(t, func(t *testing.T, db store.Store) {
		log := slog.New(slog.NewTextHandler(io.Discard, nil))
		svc := datasource.NewService(db, log)
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(backend.Close)
		lp, vp := loki.NewProvider(log), victorialogs.NewProvider(log)
		t.Cleanup(func() { _ = lp.Close(); _ = vp.Close() })
		for _, provider := range []interface {
			datasource.Provider
			CachedSourceIDs() []models.SourceID
		}{lp, vp} {
			svc.Register(provider)
			source := &models.Source{
				ID: 7, SourceType: provider.Type(),
				ConnectionConfig: json.RawMessage(fmt.Sprintf(`{"base_url":%q,"selector":%q}`, backend.URL, `{app="test"}`)),
			}
			if err := provider.InitializeSource(t.Context(), source); err == nil || len(provider.CachedSourceIDs()) != 1 {
				t.Fatalf("%s failed health check should leave a provider entry: %v", provider.Type(), err)
			}
			if err := svc.ReconcileDeletedSources(t.Context()); err != nil {
				t.Fatal(err)
			}
			if ids := provider.CachedSourceIDs(); len(ids) != 0 {
				t.Errorf("%s kept idle deleted sources %v", provider.Type(), ids)
			}
		}
	})
}

package datasource

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/mr-karan/logchef/internal/clickhouse"
	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/store/sqlite"
	"github.com/mr-karan/logchef/internal/store/sqlite/sqlitetest"
	"github.com/mr-karan/logchef/pkg/models"
)

type countingClickHousePreparer struct {
	*ClickHouseProvider
	preparations int
}

func (p *countingClickHousePreparer) prepareSourceConnection(ctx context.Context, source *models.Source, verify bool) (install func() error, discard func(), err error) {
	p.preparations++
	return p.ClickHouseProvider.prepareSourceConnection(ctx, source, verify)
}

func TestMetadataOnlyUpdateSkipsClickHousePoolPreparation(t *testing.T) {
	t.Run("warm replica", func(t *testing.T) { testMetadataOnlyUpdate(t, true, 0) })
	t.Run("cold replica", func(t *testing.T) { testMetadataOnlyUpdate(t, false, 1) })
}

func testMetadataOnlyUpdate(t *testing.T, warm bool, wantPreparations int) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	db, err := sqlite.New(t.Context(), sqlite.Options{
		Logger: log, Config: config.SQLiteConfig{Path: sqlitetest.Path(t)},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	manager := clickhouse.NewManager(log)
	t.Cleanup(func() { _ = manager.Close() })
	provider := &countingClickHousePreparer{ClickHouseProvider: NewClickHouseProvider(manager, log)}
	svc := NewService(db, log)
	svc.Register(provider)
	source := &models.Source{Name: "original", SourceType: models.SourceTypeClickHouse, MetaTSField: "timestamp",
		Connection: models.ConnectionInfo{Host: "127.0.0.1:0", Database: "system", TableName: "one"}}
	if err := db.CreateSource(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	if warm {
		if err := svc.InitializeSource(t.Context(), source); err != nil {
			t.Fatal(err)
		}
	}
	before := provider.preparations
	_, updated, err := svc.UpdateSource(t.Context(), source.ID, &models.UpdateSourceRequest{Name: new("renamed")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "renamed" {
		t.Errorf("updated name = %q, want renamed", updated.Name)
	}
	if got := provider.preparations - before; got != wantPreparations {
		t.Errorf("metadata-only update built %d ClickHouse pool candidates, want %d", got, wantPreparations)
	}
}

func TestRestoredSourceConnectionSurvivesSettle(t *testing.T) {
	p := newSourcePublisher()
	source := &models.Source{ID: 7, SourceType: models.SourceTypeClickHouse}
	deletion := p.take(source.ID, false)
	p.publish(source.ID, deletion, evictEntry, nil, func() {})

	// A restored row can install its connection without a local write sequence.
	lock := p.lockFor(source.ID)
	lock.Lock()
	p.rememberConnection(source.ID, storedConnection(source))
	lock.Unlock()
	p.settle(source.ID, func() {
		t.Error("settling details evicted the restored source connection")
	})
}

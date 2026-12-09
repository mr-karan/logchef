package datasource_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mr-karan/logchef/internal/clickhouse"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/loki"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/internal/victorialogs"
	"github.com/mr-karan/logchef/pkg/models"
)

func replica(t *testing.T, db store.Store) (*datasource.Service, *clickhouse.Manager) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := datasource.NewService(db, log)
	manager := clickhouse.NewManager(log)
	lp, vp := loki.NewProvider(log), victorialogs.NewProvider(log)
	svc.Register(datasource.NewClickHouseProvider(manager, log))
	svc.Register(lp)
	svc.Register(vp)
	t.Cleanup(func() {
		_ = manager.Close()
		_ = lp.Close()
		_ = vp.Close()
	})
	return svc, manager
}

func createReplicaSource(t *testing.T, svc *datasource.Service, kind models.SourceType, ts, config string) models.SourceID {
	t.Helper()
	source, err := svc.CreateSource(t.Context(), &models.CreateSourceRequest{
		Name: "replica source", SourceType: kind, MetaTSField: ts, Connection: json.RawMessage(config),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return source.ID
}

func updateReplicaSource(t *testing.T, svc *datasource.Service, id models.SourceID, config string) {
	t.Helper()
	if _, _, err := svc.UpdateSource(t.Context(), id, &models.UpdateSourceRequest{Connection: json.RawMessage(config)}, nil); err != nil {
		t.Fatal(err)
	}
}

func expectReplicaQuery(t *testing.T, svc *datasource.Service, id models.SourceID, req datasource.QueryRequest, column, marker string) {
	t.Helper()
	result, err := svc.QueryLogs(t.Context(), id, req)
	if err != nil {
		t.Fatalf("query on replica B: %v", err)
	}
	if len(result.Logs) != 1 || result.Logs[0][column] != marker {
		t.Fatalf("replica B returned %v, want %s=%q", result.Logs, column, marker)
	}
}

func TestSourceCreationAcrossReplicas(t *testing.T) {
	forEachStore(t, func(t *testing.T, db store.Store) {
		config, databases := replicaClickHouseConfigs(t)
		a, _ := replica(t, db)
		b, _ := replica(t, db)
		if err := b.InitializeAllSources(t.Context()); err != nil {
			t.Fatal(err)
		}
		id := createReplicaSource(t, a, models.SourceTypeClickHouse, "timestamp", config("old"))
		expectReplicaQuery(t, b, id, clickHouseMarkerQuery(), "marker", databases["old"])
	})
}

func TestSourceEditsAcrossReplicas(t *testing.T) {
	forEachStore(t, func(t *testing.T, db store.Store) {
		t.Run("clickhouse", func(t *testing.T) {
			config, databases := replicaClickHouseConfigs(t)
			a, _ := replica(t, db)
			b, _ := replica(t, db)
			id := createReplicaSource(t, a, models.SourceTypeClickHouse, "timestamp", config("old"))
			if err := b.InitializeAllSources(t.Context()); err != nil {
				t.Fatal(err)
			}
			expectReplicaQuery(t, b, id, clickHouseMarkerQuery(), "marker", databases["old"])
			updateReplicaSource(t, a, id, config("new"))
			expectReplicaQuery(t, b, id, clickHouseMarkerQuery(), "marker", databases["new"])
		})
		for _, backend := range []models.SourceType{models.SourceTypeVictoriaLogs, models.SourceTypeLoki} {
			t.Run(string(backend), func(t *testing.T) {
				config, req := replicaHTTPConfig(t, backend)
				a, _ := replica(t, db)
				b, _ := replica(t, db)
				id := createReplicaSource(t, a, backend, "_time", config("old"))
				expectReplicaQuery(t, b, id, req, "_msg", "old")
				updateReplicaSource(t, a, id, config("new"))
				expectReplicaQuery(t, b, id, req, "_msg", "new")
			})
		}
	})
}

func TestSourceDeletionAcrossReplicas(t *testing.T) {
	forEachStore(t, func(t *testing.T, db store.Store) {
		t.Run("clickhouse", func(t *testing.T) {
			config, databases := replicaClickHouseConfigs(t)
			a, _ := replica(t, db)
			b, manager := replica(t, db)
			id := createReplicaSource(t, a, models.SourceTypeClickHouse, "timestamp", config("old"))
			if err := b.InitializeAllSources(t.Context()); err != nil {
				t.Fatal(err)
			}
			expectReplicaQuery(t, b, id, clickHouseMarkerQuery(), "marker", databases["old"])
			expectReplicaDelete(t, a, b, id, clickHouseMarkerQuery())
			if _, err := manager.GetConnection(id); !errors.Is(err, clickhouse.ErrSourceNotConnected) {
				t.Errorf("replica B retained a managed connection after seeing the deletion, got %v", err)
			}
		})
		for _, backend := range []models.SourceType{models.SourceTypeVictoriaLogs, models.SourceTypeLoki} {
			t.Run(string(backend), func(t *testing.T) {
				config, req := replicaHTTPConfig(t, backend)
				a, _ := replica(t, db)
				b, _ := replica(t, db)
				id := createReplicaSource(t, a, backend, "_time", config("old"))
				expectReplicaQuery(t, b, id, req, "_msg", "old")
				source, err := b.GetSource(t.Context(), id)
				if err != nil || !source.IsConnected {
					t.Fatalf("check replica B health before deletion: %v, %v", source != nil && source.IsConnected, err)
				}
				expectReplicaDelete(t, a, b, id, req)
				if b.CachedSourceConnectionStatus(source) {
					t.Error("replica B retained a healthy connection after seeing the deletion")
				}
			})
		}
	})
}

func expectReplicaDelete(t *testing.T, a, b *datasource.Service, id models.SourceID, req datasource.QueryRequest) {
	t.Helper()
	if _, err := a.DeleteSource(t.Context(), id, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := b.QueryLogs(t.Context(), id, req); !errors.Is(err, models.ErrNotFound) {
		t.Errorf("query on replica B after deletion: got %v, want not found", err)
	}
}

func clickHouseMarkerQuery() datasource.QueryRequest {
	return datasource.QueryRequest{RawQuery: "SELECT currentDatabase() AS marker FROM system.one", Limit: 1, DefaultLimit: 10, MaxLimit: 10}
}

func replicaClickHouseConfigs(t *testing.T) (config func(string) string, databases map[string]string) {
	t.Helper()
	addr := os.Getenv("LOGCHEF_TEST_CLICKHOUSE_ADDR")
	if addr == "" {
		t.Skip("set LOGCHEF_TEST_CLICKHOUSE_ADDR to run against ClickHouse")
	}
	client, err := clickhouse.NewClient(clickhouse.ClientOptions{Host: addr}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	prefix := "logchef_replica_" + uuid.New().String()[0:8]
	databases = map[string]string{}
	for _, marker := range []string{"old", "new"} {
		database := prefix + "_" + marker
		databases[marker] = database
		if _, err := client.Query(t.Context(), "CREATE DATABASE "+database); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
			defer cancel()
			if _, err := client.Query(ctx, "DROP DATABASE "+database); err != nil {
				t.Error(err)
			}
		})
		if _, err := client.Query(t.Context(), "CREATE TABLE "+database+".logs (timestamp DateTime) ENGINE = Memory"); err != nil {
			t.Fatal(err)
		}
	}
	return func(marker string) string {
		return fmt.Sprintf(`{"host":%q,"database":%q,"table_name":"logs","username":"default"}`, addr, databases[marker])
	}, databases
}

func replicaHTTPConfig(t *testing.T, backend models.SourceType) (func(string) string, datasource.QueryRequest) {
	t.Helper()
	now := time.Now()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		marker := r.Header.Get("X-Replica-Marker")
		switch r.URL.Path {
		case "/loki/api/v1/status/buildinfo":
			_, _ = io.WriteString(w, `{"version":"3.0.0"}`)
		case "/loki/api/v1/labels", "/loki/api/v1/detected_fields":
			_, _ = io.WriteString(w, `{"status":"success","data":[]}`)
		case "/loki/api/v1/query_range":
			_, _ = fmt.Fprintf(w, `{"status":"success","data":{"resultType":"streams","result":[{"stream":{"app":"test"},"values":[["%d",%q]]}]}}`, now.UnixNano(), marker)
		case "/select/logsql/query":
			_, _ = fmt.Fprintf(w, "{\"_msg\":%q}\n", marker)
		default:
			_, _ = io.WriteString(w, `{"values":[]}`)
		}
	}))
	t.Cleanup(srv.Close)
	start, end := now.Add(-time.Minute), now.Add(time.Minute)
	req := datasource.QueryRequest{RawQuery: "*", StartTime: &start, EndTime: &end, Limit: 10}
	if backend == models.SourceTypeLoki {
		req.RawQuery = `{app="test"}`
	}
	return func(marker string) string {
		return fmt.Sprintf(`{"base_url":%q,"headers":{"X-Replica-Marker":%q},"selector":"{app=\"test\"}"}`, srv.URL, marker)
	}, req
}

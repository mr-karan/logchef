package datasource_test

import (
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/clickhouse"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

func TestClickHouseFailedDialBackoff(t *testing.T) {
	forEachStore(t, func(t *testing.T, db store.Store) {
		host, attempts := silentClickHouse(t)
		svc, _ := replica(t, db)
		source := &models.Source{
			Name: "silent", SourceType: models.SourceTypeClickHouse, MetaTSField: "timestamp",
			Connection: models.ConnectionInfo{Host: host, Database: "default", TableName: "logs"},
		}
		if err := db.CreateSource(t.Context(), source); err != nil {
			t.Fatal(err)
		}

		started := time.Now()
		errs := make(chan error, 2)
		for range 2 {
			go func() {
				_, err := svc.QueryLogs(t.Context(), source.ID, clickHouseMarkerQuery())
				errs <- err
			}()
		}
		for range 2 {
			if err := <-errs; !errors.Is(err, clickhouse.ErrSourceNotConnected) {
				t.Errorf("query to silent source = %v, want source not connected", err)
			}
		}
		if elapsed := time.Since(started); elapsed >= 7*time.Second {
			t.Errorf("concurrent queries took %v, want a short connect timeout", elapsed)
		}

		started = time.Now()
		if _, err := svc.QueryLogs(t.Context(), source.ID, clickHouseMarkerQuery()); !errors.Is(err, clickhouse.ErrSourceNotConnected) {
			t.Errorf("retry during backoff = %v, want source not connected", err)
		}
		if elapsed := time.Since(started); elapsed >= time.Second {
			t.Errorf("retry during backoff took %v, want a cached failure", elapsed)
		}
		if got := attempts.Load(); got != 1 {
			t.Errorf("silent backend accepted %d connections, want one shared attempt", got)
		}
	})
}

func TestClickHouseSettingsChangeBypassesDialBackoff(t *testing.T) {
	forEachStore(t, func(t *testing.T, db store.Store) {
		config, databases := replicaClickHouseConfigs(t)
		host, attempts := silentClickHouse(t)
		writer, _ := replica(t, db)
		reader, manager := replica(t, db)
		id := createReplicaSource(t, writer, models.SourceTypeClickHouse, "timestamp", config("old"))
		good, err := db.GetSource(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		expectReplicaQuery(t, reader, id, clickHouseMarkerQuery(), "marker", databases["old"])
		old, release, err := manager.AcquireConnection(id)
		if err != nil {
			t.Fatal(err)
		}
		defer release()

		bad := *good
		bad.Connection.Host = host
		if err := db.UpdateSource(t.Context(), &bad); err != nil {
			t.Fatal(err)
		}
		if _, err := reader.QueryLogs(t.Context(), id, clickHouseMarkerQuery()); !errors.Is(err, clickhouse.ErrSourceNotConnected) {
			t.Errorf("query to silent source = %v, want source not connected", err)
		}

		if _, err := reader.QueryLogs(t.Context(), id, clickHouseMarkerQuery()); !errors.Is(err, clickhouse.ErrSourceNotConnected) || attempts.Load() != 1 {
			t.Errorf("failed replacement was retried during backoff: %d attempts, %v", attempts.Load(), err)
		}
		if current, err := manager.GetConnection(id); err != nil || current != old {
			t.Fatalf("failed verification displaced the live pool: %v", err)
		}

		started := time.Now()
		good.Connection.Database = databases["new"]
		if err := db.UpdateSource(t.Context(), good); err != nil {
			t.Fatal(err)
		}
		expectReplicaQuery(t, reader, id, clickHouseMarkerQuery(), "marker", databases["new"])
		if elapsed := time.Since(started); elapsed >= 3*time.Second {
			t.Errorf("query after changing settings took %v, want it to bypass backoff", elapsed)
		}
		result, err := old.Query(t.Context(), clickHouseMarkerQuery().RawQuery)
		if err != nil || len(result.Logs) != 1 || result.Logs[0]["marker"] != databases["old"] {
			t.Fatalf("leased old pool after replacement: %v, %v", result, err)
		}
		release()
		if _, err := old.Query(t.Context(), clickHouseMarkerQuery().RawQuery); err == nil {
			t.Fatal("the old pool stayed open past its last lease")
		}
	})
}

func silentClickHouse(t *testing.T) (host string, attempts *atomic.Int64) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	attempts = new(atomic.Int64)
	done := make(chan struct{})
	go func() {
		defer close(done)
		var connections []net.Conn
		defer func() {
			for _, conn := range connections {
				_ = conn.Close()
			}
		}()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			connections = append(connections, conn)
			attempts.Add(1)
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})
	return listener.Addr().String(), attempts
}

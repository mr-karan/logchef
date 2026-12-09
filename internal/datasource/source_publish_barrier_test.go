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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mr-karan/logchef/internal/config"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/internal/store/postgres"
	"github.com/mr-karan/logchef/internal/store/postgres/postgrestest"
	"github.com/mr-karan/logchef/internal/store/sqlite"
	"github.com/mr-karan/logchef/internal/store/sqlite/sqlitetest"
	"github.com/mr-karan/logchef/internal/victorialogs"
	"github.com/mr-karan/logchef/pkg/models"
)

// readCounter wraps a provider and counts the calls that read a source's
// details, which the VictoriaLogs provider may answer by caching a
// connection for the source it is given.
type readCounter struct {
	datasource.Provider
	reads atomic.Int64
	// hold, when set, makes the next connection status check signal
	// reached and wait for release first.
	mu   sync.Mutex
	hold *pausePoint
}

func (r *readCounter) CacheSourceConnection(ctx context.Context, source *models.Source) error {
	return r.Provider.(*victorialogs.Provider).CacheSourceConnection(ctx, source)
}

func (r *readCounter) CheckCandidate(ctx context.Context, s *models.Source) error {
	if checker, ok := r.Provider.(datasource.CandidateChecker); ok {
		return checker.CheckCandidate(ctx, s)
	}
	return nil
}

func (r *readCounter) CheckSourceConnectionStatus(ctx context.Context, s *models.Source) bool {
	r.reads.Add(1)
	r.mu.Lock()
	hold := r.hold
	r.hold = nil
	r.mu.Unlock()
	if hold != nil {
		close(hold.reached)
		<-hold.release
	}
	return r.Provider.CheckSourceConnectionStatus(ctx, s)
}

func (r *readCounter) PopulateSourceDetails(ctx context.Context, s *models.Source) error {
	r.reads.Add(1)
	return r.Provider.PopulateSourceDetails(ctx, s)
}

// backend is a VictoriaLogs stand-in that counts the requests other than
// health checks.
type backend struct {
	url  string
	hits atomic.Int64
}

func newBackend(t *testing.T) *backend {
	t.Helper()
	b := &backend{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			b.hits.Add(1)
		}
		_, _ = io.WriteString(w, `{"values":[]}`)
	}))
	t.Cleanup(srv.Close)
	b.url = srv.URL
	return b
}

// publishFixture is a datasource service on one store with a VictoriaLogs
// source, whose publications a test can pause after the commit.
type publishFixture struct {
	svc    *datasource.Service
	reader *readCounter
	source *models.Source
	mu     sync.Mutex
	paused []pausePoint
}

// pausePoint is one paused commit: it signals reached, then waits for
// release.
type pausePoint struct{ reached, release chan struct{} }

func forEachStore(t *testing.T, fn func(t *testing.T, db store.Store)) {
	for _, backend := range []string{"sqlite", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			var (
				db  store.Store
				err error
			)
			if backend == "postgres" {
				db, err = postgres.New(context.Background(), postgres.Options{Logger: log, Config: config.PostgresConfig{DSN: postgrestest.DSN(t)}})
			} else {
				db, err = sqlite.New(context.Background(), sqlite.Options{Logger: log, Config: config.SQLiteConfig{Path: sqlitetest.Path(t)}})
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			fn(t, db)
		})
	}
}

func newPublishFixture(t *testing.T, db store.Store, url string) *publishFixture {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	f := &publishFixture{svc: datasource.NewService(db, log), reader: &readCounter{Provider: victorialogs.NewProvider(log)}}
	f.svc.Register(f.reader)
	var req models.CreateSourceRequest
	if err := json.Unmarshal([]byte(fmt.Sprintf(`{"name":"vl","source_type":"victorialogs","meta_ts_field":"_time","connection":{"base_url":%q}}`, url)), &req); err != nil {
		t.Fatal(err)
	}
	src, err := f.svc.CreateSource(context.Background(), &req, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.source = src
	datasource.SetCommittedHook(f.svc, func(models.SourceID) {
		f.mu.Lock()
		if len(f.paused) == 0 {
			f.mu.Unlock()
			return
		}
		p := f.paused[0]
		f.paused = f.paused[1:]
		f.mu.Unlock()
		close(p.reached)
		<-p.release
	})
	return f
}

// pause makes the next commit wait before its provider change until the
// returned release is closed. It returns once that commit is paused.
func (f *publishFixture) pause(t *testing.T, write func() error) (release chan struct{}, done chan error) {
	t.Helper()
	p := pausePoint{reached: make(chan struct{}), release: make(chan struct{})}
	done = make(chan error, 1)
	f.mu.Lock()
	f.paused = append(f.paused, p)
	f.mu.Unlock()
	go func() { done <- write() }()
	<-p.reached
	return p.release, done
}

func (f *publishFixture) update(t *testing.T, body string, record func(store.StoreOps, *models.Source, *models.Source) error) error {
	t.Helper()
	var req models.UpdateSourceRequest
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatal(err)
	}
	_, _, err := f.svc.UpdateSource(context.Background(), f.source.ID, &req, record)
	return err
}

// A committed connection change reaches the provider even when its own
// publication arrives late and a reinitializing update that rolled back
// took a newer number in between.
func TestCommittedConnectionReachesTheProvider(t *testing.T) {
	t.Parallel()
	forEachStore(t, func(t *testing.T, db store.Store) {
		a, b, c := newBackend(t), newBackend(t), newBackend(t)
		f := newPublishFixture(t, db, a.url)

		releaseA, doneA := f.pause(t, func() error {
			return f.update(t, fmt.Sprintf(`{"connection":{"base_url":%q}}`, b.url), nil)
		})
		releasePlain, donePlain := f.pause(t, func() error { return f.update(t, `{"description":"plain"}`, nil) })
		errRolledBack := errors.New("audit insert failed")
		if err := f.update(t, fmt.Sprintf(`{"connection":{"base_url":%q}}`, c.url), func(store.StoreOps, *models.Source, *models.Source) error { return errRolledBack }); !errors.Is(err, errRolledBack) {
			t.Fatalf("rolled-back update = %v", err)
		}
		close(releasePlain)
		if err := <-donePlain; err != nil {
			t.Fatal(err)
		}
		close(releaseA)
		if err := <-doneA; err != nil {
			t.Fatal(err)
		}

		// Preparing each update may contact its new backend; only the read
		// after them all shows which backend the provider entry holds.
		ha, hb, hc := a.hits.Load(), b.hits.Load(), c.hits.Load()
		if _, err := f.svc.GetSourceSchema(context.Background(), f.source.ID); err != nil {
			t.Fatal(err)
		}
		if da, db, dc := a.hits.Load()-ha, b.hits.Load()-hb, c.hits.Load()-hc; db == 0 || da != 0 || dc != 0 {
			t.Errorf("schema read hit a=%d b=%d c=%d, want only the committed backend b", da, db, dc)
		}
	})
}

// An update whose publication arrives after a newer delete neither brings
// back the provider entry nor reads the source's details through it.
func TestOlderUpdateDoesNotResurrectADeletedSource(t *testing.T) {
	t.Parallel()
	forEachStore(t, func(t *testing.T, db store.Store) {
		f := newPublishFixture(t, db, newBackend(t).url)
		release, done := f.pause(t, func() error { return f.update(t, `{"description":"late"}`, nil) })
		if _, err := f.svc.DeleteSource(context.Background(), f.source.ID, nil); err != nil {
			t.Fatal(err)
		}
		reads := f.reader.reads.Load()
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if n := f.reader.reads.Load() - reads; n != 0 {
			t.Errorf("the late update read the deleted source's details %d times through the provider", n)
		}
		if f.reader.CachedSourceConnectionStatus(f.source.ID) {
			t.Error("the deleted source has a provider entry again")
		}
	})
}

// stallingBackend is a VictoriaLogs stand-in that, once armed, sends part
// of a field_names answer and holds the rest until released.
type stallingBackend struct {
	url     string
	armed   atomic.Bool
	stalled chan struct{}
	release chan struct{}
	once    sync.Once
}

func newStallingBackend(t *testing.T) *stallingBackend {
	t.Helper()
	b := &stallingBackend{stalled: make(chan struct{}), release: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/select/logsql/field_names" && b.armed.Load() {
			_, _ = io.WriteString(w, `{"values":[`)
			w.(http.Flusher).Flush()
			b.once.Do(func() { close(b.stalled) })
			select {
			case <-b.release:
			case <-r.Context().Done():
			}
			_, _ = io.WriteString(w, `]}`)
			return
		}
		_, _ = io.WriteString(w, `{"values":[]}`)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { b.unstall() })
	b.url = srv.URL
	return b
}

func (b *stallingBackend) unstall() {
	select {
	case <-b.release:
	default:
		close(b.release)
	}
}

// cachedConnection reports whether the provider still holds a connection
// for the source: a read with a row that points elsewhere goes to the
// cached backend instead of probe.
func cachedConnection(t *testing.T, p datasource.Provider, id models.SourceID, probe *backend) bool {
	t.Helper()
	before := probe.hits.Load()
	src := &models.Source{ID: id, SourceType: models.SourceTypeVictoriaLogs, ConnectionConfig: json.RawMessage(fmt.Sprintf(`{"base_url":%q}`, probe.url))}
	_, err := p.GetSourceSchema(context.Background(), src)
	return !errors.Is(err, models.ErrNotFound) && probe.hits.Load() == before
}

// A source update whose detail read stalls on its backend holds no lock a
// delete needs: the delete returns promptly and removes the provider
// entry, and the late read leaves none behind.
func TestStalledDetailReadDoesNotBlockADelete(t *testing.T) {
	t.Parallel()
	forEachStore(t, func(t *testing.T, db store.Store) {
		b := newStallingBackend(t)
		f := newPublishFixture(t, db, b.url)
		b.armed.Store(true)
		done := make(chan error, 1)
		go func() { done <- f.update(t, `{"description":"slow"}`, nil) }()
		<-b.stalled

		deleted := make(chan error, 1)
		go func() {
			_, err := f.svc.DeleteSource(context.Background(), f.source.ID, nil)
			deleted <- err
		}()
		select {
		case err := <-deleted:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("the delete waited for the stalled detail read")
		}
		if f.reader.CachedSourceConnectionStatus(f.source.ID) {
			t.Error("the provider entry outlived the delete")
		}
		b.unstall()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if cachedConnection(t, f.reader.Provider, f.source.ID, newBackend(t)) {
			t.Error("the late detail read left a connection for the deleted source")
		}
	})
}

// An update whose publication arrives after a newer update answers with the
// source as it is now, connected and with its capabilities, not as an
// unread row.
func TestSupersededUpdateDescribesTheCurrentSource(t *testing.T) {
	t.Parallel()
	forEachStore(t, func(t *testing.T, db store.Store) {
		f := newPublishFixture(t, db, newBackend(t).url)
		var got *models.Source
		release, done := f.pause(t, func() error {
			var req models.UpdateSourceRequest
			if err := json.Unmarshal([]byte(`{"description":"first"}`), &req); err != nil {
				return err
			}
			var err error
			_, got, err = f.svc.UpdateSource(context.Background(), f.source.ID, &req, nil)
			return err
		})
		if err := f.update(t, `{"description":"second"}`, nil); err != nil {
			t.Fatal(err)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if !got.IsConnected || len(got.Capabilities) == 0 || len(got.QueryLanguages) == 0 || got.Description != "second" {
			t.Errorf("superseded update answered connected %v, capabilities %v, languages %v, description %q; want the current, connected source", got.IsConnected, got.Capabilities, got.QueryLanguages, got.Description)
		}
	})
}

// A detail read that starts after a delete removed the provider entry
// may cache a connection for the source it reads; it leaves none behind.
func TestLateDetailReadLeavesNoConnection(t *testing.T) {
	t.Parallel()
	forEachStore(t, func(t *testing.T, db store.Store) {
		f := newPublishFixture(t, db, newBackend(t).url)
		hold := &pausePoint{reached: make(chan struct{}), release: make(chan struct{})}
		f.reader.mu.Lock()
		f.reader.hold = hold
		f.reader.mu.Unlock()
		done := make(chan error, 1)
		go func() { done <- f.update(t, `{"description":"late"}`, nil) }()
		<-hold.reached
		if _, err := f.svc.DeleteSource(context.Background(), f.source.ID, nil); err != nil {
			t.Fatal(err)
		}
		close(hold.release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if cachedConnection(t, f.reader.Provider, f.source.ID, newBackend(t)) {
			t.Error("the late detail read left a connection for the deleted source")
		}
	})
}

// fieldBackend is a VictoriaLogs stand-in that answers every request with
// one field name.
func fieldBackend(t *testing.T, field string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"values":[{"value":%q,"hits":1}]}`, field)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// An update whose detail read overlaps a newer connection change answers
// with one backend's state: the connection settings and the columns come
// from the same row.
func TestUpdateResponseDescribesOneBackend(t *testing.T) {
	t.Parallel()
	forEachStore(t, func(t *testing.T, db store.Store) {
		urlA, urlB := fieldBackend(t, "from_a"), fieldBackend(t, "from_b")
		f := newPublishFixture(t, db, urlA)
		hold := &pausePoint{reached: make(chan struct{}), release: make(chan struct{})}
		f.reader.mu.Lock()
		f.reader.hold = hold
		f.reader.mu.Unlock()

		var got *models.Source
		done := make(chan error, 1)
		go func() {
			var req models.UpdateSourceRequest
			if err := json.Unmarshal([]byte(`{"description":"A"}`), &req); err != nil {
				done <- err
				return
			}
			var err error
			_, got, err = f.svc.UpdateSource(context.Background(), f.source.ID, &req, nil)
			done <- err
		}()
		<-hold.reached
		if err := f.update(t, fmt.Sprintf(`{"connection":{"base_url":%q}}`, urlB), nil); err != nil {
			t.Fatal(err)
		}
		close(hold.release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}

		var names []string
		for _, c := range got.Columns {
			names = append(names, c.Name)
		}
		conn := string(got.ConnectionConfig)
		switch {
		case strings.Contains(conn, urlB) && slices.Contains(names, "from_b") && !slices.Contains(names, "from_a"):
		case strings.Contains(conn, urlA) && !slices.Contains(names, "from_b"):
		default:
			t.Errorf("response mixes backends: connection %s with columns %v", conn, names)
		}
	})
}

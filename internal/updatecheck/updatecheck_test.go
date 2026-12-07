package updatecheck

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/x509"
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
)

const feedPath = "/v1/latest.json"

// feed is an in-process release feed. Each request takes the next response
// from respond, or the last one once the list is exhausted.
type feed struct {
	t        *testing.T
	srv      *httptest.Server
	hits     atomic.Int64
	mu       sync.Mutex
	requests []*http.Request
	bodies   [][]byte
	respond  []func(w http.ResponseWriter, r *http.Request)
}

func newFeed(t *testing.T, respond ...func(w http.ResponseWriter, r *http.Request)) *feed {
	t.Helper()
	f := &feed{t: t, respond: respond}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := f.hits.Add(1)
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.requests = append(f.requests, r.Clone(r.Context()))
		f.bodies = append(f.bodies, body)
		f.mu.Unlock()
		if r.URL.Path != feedPath {
			http.NotFound(w, r)
			return
		}
		i := min(int(n)-1, len(f.respond)-1)
		f.respond[i](w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *feed) url() string { return f.srv.URL + feedPath }

func version(v string) func(w http.ResponseWriter, r *http.Request) {
	return body(`{"version":"` + v + `"}`)
}

func body(s string) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, s)
	}
}

func status(code int) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }
}

// syncBuffer collects log output written by the Run goroutine.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// clock is a controlled clock and timer. Run blocks in wait until the test
// reads the requested duration from waits and fires it.
type clock struct {
	mu    sync.Mutex
	now   time.Time
	waits chan time.Duration
	fire  chan struct{}
}

func newClock() *clock {
	return &clock{
		now:   time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC),
		waits: make(chan time.Duration),
		fire:  make(chan struct{}),
	}
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *clock) wait(ctx context.Context, d time.Duration) bool {
	select {
	case c.waits <- d:
	case <-ctx.Done():
		return false
	}
	select {
	case <-c.fire:
		c.advance(d)
		return true
	case <-ctx.Done():
		return false
	}
}

func (c *clock) nextWait(t *testing.T) time.Duration {
	t.Helper()
	select {
	case d := <-c.waits:
		return d
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not schedule a wait")
		return 0
	}
}

type harness struct {
	t     *testing.T
	c     *Checker
	clock *clock
	feed  *feed
	logs  *syncBuffer
	n     []int64 // arguments passed to Int64N
	nMu   sync.Mutex
	pick  func(n int64) int64
}

func newHarness(t *testing.T, f *feed) *harness {
	t.Helper()
	h := &harness{t: t, clock: newClock(), feed: f, logs: &syncBuffer{}, pick: func(int64) int64 { return 0 }}
	c, err := New(Options{
		Version: "v2.9.0",
		Logger:  slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		URL:     f.url(),
		Client:  newHTTPClient(),
		Now:     h.clock.Now,
		Wait:    h.clock.wait,
		Int64N: func(n int64) int64 {
			h.nMu.Lock()
			h.n = append(h.n, n)
			h.nMu.Unlock()
			return h.pick(n)
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h.c = c
	return h
}

// start runs the checker until the test ends and returns a channel closed
// when Run returns.
func (h *harness) start(ctx context.Context) <-chan struct{} {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.c.Run(ctx)
	}()
	h.t.Cleanup(func() {
		cancel()
		<-done
	})
	return done
}

// step fires the pending wait, lets one check run, and returns the next
// scheduled wait.
func (h *harness) step() time.Duration {
	h.t.Helper()
	h.clock.fire <- struct{}{}
	return h.clock.nextWait(h.t)
}

func TestRequestIsExactlyTheDisclosedOne(t *testing.T) {
	f := newFeed(t, version("v2.9.1"))
	h := newHarness(t, f)
	h.start(t.Context())
	h.clock.nextWait(t)
	h.step()

	if got := f.hits.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
	f.mu.Lock()
	r, reqBody := f.requests[0], f.bodies[0]
	f.mu.Unlock()
	if r.Method != http.MethodGet {
		t.Errorf("method = %s, want GET", r.Method)
	}
	if r.URL.Path != feedPath {
		t.Errorf("path = %s, want %s", r.URL.Path, feedPath)
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		t.Errorf("query = %q, want none", r.URL.RawQuery)
	}
	if len(reqBody) != 0 || r.ContentLength > 0 {
		t.Errorf("body = %q (length %d), want empty", reqBody, r.ContentLength)
	}
	if got := r.Header.Get("User-Agent"); got != "Logchef/2.9.0" {
		t.Errorf("User-Agent = %q, want Logchef/2.9.0", got)
	}
	if got := r.Header.Get("Accept"); got != "application/json" {
		t.Errorf("Accept = %q, want application/json", got)
	}
	var names []string
	for name := range r.Header {
		names = append(names, name)
	}
	slices.Sort(names)
	if want := []string{"Accept", "Connection", "User-Agent"}; !slices.Equal(names, want) {
		t.Errorf("headers = %v, want only %v", names, want)
	}
	if got := r.Header.Get("Connection"); got != "close" {
		t.Errorf("Connection = %q, want close", got)
	}
	if r.Proto != "HTTP/1.1" {
		t.Errorf("protocol = %s, want HTTP/1.1", r.Proto)
	}
	if st := h.c.Status(); st.AvailableVersion != "v2.9.1" || st.ReleaseNotesURL != "https://github.com/mr-karan/logchef/releases/tag/v2.9.1" {
		t.Errorf("status = %+v, want v2.9.1 with its release notes", st)
	}
}

func TestNewSkipsBuildsThatAreNotStableReleases(t *testing.T) {
	for _, v := range []string{
		"", "unknown", "dev", "v2.9", "v2", "2.9", "v2.9.0-rc.1", "2.9.0-beta.2",
		"v2.8.3-12-gabc1234", // git describe between tags
		"v2.9.0-SNAPSHOT-abc1234", "v2.9.0+build.5", "v02.9.0",
		"v2.8.3-commit-abc1234-build-20261207T000000Z", // just build-docker
	} {
		if c, err := New(Options{Version: v}); err == nil || c != nil {
			t.Errorf("New(%q) = %v, %v; want ErrNotRelease", v, c, err)
		}
	}
	for v, want := range map[string]string{"v2.9.0": "v2.9.0", "2.9.0": "v2.9.0", "v10.0.3": "v10.0.3"} {
		c, err := New(Options{Version: v})
		if err != nil || c.CurrentVersion() != want {
			t.Errorf("New(%q) = %v, %v; want %s", v, c, err, want)
		}
	}
}

func TestScheduleDelaysAndJitterBounds(t *testing.T) {
	for _, tc := range []struct {
		name          string
		pick          func(n int64) int64
		first, repeat time.Duration
	}{
		{"low", func(int64) int64 { return 0 }, 10 * time.Minute, 23 * time.Hour},
		{"high", func(n int64) int64 { return n - 1 }, 20 * time.Minute, 25 * time.Hour},
		{"middle", func(n int64) int64 { return n / 2 }, 15 * time.Minute, 24 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFeed(t, version("v2.9.0"))
			h := newHarness(t, f)
			h.pick = tc.pick
			h.start(t.Context())
			if got := h.clock.nextWait(t); got != tc.first {
				t.Errorf("startup delay = %v, want %v", got, tc.first)
			}
			for i := range 3 {
				if got := h.step(); got != tc.repeat {
					t.Errorf("interval %d = %v, want %v", i, got, tc.repeat)
				}
			}
			h.nMu.Lock()
			defer h.nMu.Unlock()
			want := []int64{int64(10*time.Minute) + 1, int64(2*time.Hour) + 1, int64(2*time.Hour) + 1, int64(2*time.Hour) + 1}
			if !slices.Equal(h.n, want) {
				t.Errorf("Int64N ranges = %v, want %v (uniform over the closed ranges)", h.n, want)
			}
		})
	}

	c, err := New(Options{Version: "v2.9.0"})
	if err != nil {
		t.Fatal(err)
	}
	for range 10000 {
		if d := c.startupDelay(); d < 10*time.Minute || d > 20*time.Minute {
			t.Fatalf("startup delay %v outside [10m, 20m]", d)
		}
		if d := c.nextInterval(); d < 23*time.Hour || d > 25*time.Hour {
			t.Fatalf("interval %v outside [23h, 25h]", d)
		}
	}
}

func TestOneRequestPerInterval(t *testing.T) {
	f := newFeed(t, version("v2.9.0"))
	h := newHarness(t, f)
	h.start(t.Context())
	h.clock.nextWait(t)
	if got := f.hits.Load(); got != 0 {
		t.Fatalf("requests before the startup delay = %d, want 0", got)
	}
	for i := int64(1); i <= 5; i++ {
		h.step()
		if got := f.hits.Load(); got != i {
			t.Fatalf("requests after %d intervals = %d, want %d", i, got, i)
		}
	}
}

func TestCancelDuringDelaySendsNothing(t *testing.T) {
	f := newFeed(t, version("v2.9.1"))
	h := newHarness(t, f)
	ctx, cancel := context.WithCancel(t.Context())
	done := h.start(ctx)
	h.clock.nextWait(t)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel during the startup delay")
	}
	if got := f.hits.Load(); got != 0 {
		t.Fatalf("requests = %d, want 0", got)
	}
}

func TestCancelInFlightAbortsTheRequest(t *testing.T) {
	started := make(chan struct{})
	aborted := make(chan struct{})
	f := newFeed(t, func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(aborted)
	})
	h := newHarness(t, f)
	ctx, cancel := context.WithCancel(t.Context())
	done := h.start(ctx)
	h.clock.nextWait(t)
	h.clock.fire <- struct{}{}
	<-started
	cancel()
	for name, ch := range map[string]<-chan struct{}{"Run": done, "server request": aborted} {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s did not end after cancel during the request", name)
		}
	}
	if strings.Contains(h.logs.String(), "update check failed") {
		t.Errorf("shutdown logged a failure: %s", h.logs.String())
	}
	if st := h.c.Status(); st != (Status{}) {
		t.Errorf("status = %+v, want empty", st)
	}
}

func TestRedirectIsRejected(t *testing.T) {
	f := newFeed(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, feedPath+"?followed=1", http.StatusFound)
	})
	h := newHarness(t, f)
	h.start(t.Context())
	h.clock.nextWait(t)
	h.step()
	if got := f.hits.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1 (redirect not followed)", got)
	}
	if st := h.c.Status(); st != (Status{}) {
		t.Errorf("status = %+v, want empty", st)
	}
	if !strings.Contains(h.logs.String(), "reason=redirect") {
		t.Errorf("logs = %q, want reason=redirect", h.logs.String())
	}
}

func TestInvalidResponsesAreRejected(t *testing.T) {
	padded := func(n int) string {
		prefix, suffix := `{"version":"v2.9.1"`, `}`
		return prefix + strings.Repeat(" ", n-len(prefix)-len(suffix)) + suffix
	}
	for _, tc := range []struct {
		name, reason string
		respond      func(w http.ResponseWriter, r *http.Request)
	}{
		{"oversized", "response too large", body(padded(maxBodyBytes + 1))},
		{"not json", "invalid json", body("<html>hello</html>")},
		{"trailing data", "invalid json", body(`{"version":"v2.9.1"} {"version":"v9.9.9"}`)},
		{"array", "invalid json", body(`["v2.9.1"]`)},
		{"missing version", "invalid version", body(`{}`)},
		{"null", "invalid version", body(`null`)},
		{"prerelease", "invalid version", version("v2.9.1-rc.1")},
		{"build metadata", "invalid version", version("v2.9.1+abc")},
		{"short", "invalid version", version("v2.9")},
		{"not a version", "invalid version", version("latest")},
		{"number", "invalid json", body(`{"version":291}`)},
		{"server error", "http status 500", status(http.StatusInternalServerError)},
		{"not found", "http status 404", status(http.StatusNotFound)},
		{"no content", "http status 204", status(http.StatusNoContent)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFeed(t, tc.respond)
			h := newHarness(t, f)
			h.start(t.Context())
			h.clock.nextWait(t)
			h.step()
			if st := h.c.Status(); st != (Status{}) {
				t.Errorf("status = %+v, want empty", st)
			}
			logs := h.logs.String()
			if strings.Count(logs, "update check failed") != 1 || !strings.Contains(logs, `reason="`+tc.reason+`"`) && !strings.Contains(logs, "reason="+tc.reason) {
				t.Errorf("logs = %q, want one failure with reason %q", logs, tc.reason)
			}
			if !strings.Contains(logs, "level=DEBUG") || strings.Contains(logs, "level=WARN") || strings.Contains(logs, "level=ERROR") {
				t.Errorf("failure not logged at debug level: %q", logs)
			}
		})
	}

	t.Run("exactly at the cap", func(t *testing.T) {
		f := newFeed(t, body(padded(maxBodyBytes)))
		h := newHarness(t, f)
		h.start(t.Context())
		h.clock.nextWait(t)
		h.step()
		if got := h.c.Status().AvailableVersion; got != "v2.9.1" {
			t.Errorf("available = %q, want v2.9.1", got)
		}
	})
}

func TestUnreachableFeedLogsOneBoundedReason(t *testing.T) {
	f := newFeed(t, version("v2.9.1"))
	h := newHarness(t, f)
	f.srv.Close() // connection refused
	h.start(t.Context())
	h.clock.nextWait(t)
	h.step()
	if logs := h.logs.String(); strings.Count(logs, "update check failed") != 1 || !strings.Contains(logs, `reason="connection failed"`) {
		t.Errorf("logs = %q, want one connection failure", logs)
	}
}

func TestSemVerPrecedence(t *testing.T) {
	f := newFeed(t,
		version("v2.10.0"), // newer, and lexically smaller than v2.9.0
		version("v2.9.0"),  // equal clears
		version("2.9.1"),   // newer without the v
		version("v2.8.3"),  // older clears
		version("v3.0.0"),
	)
	h := newHarness(t, f)
	h.start(t.Context())
	h.clock.nextWait(t)
	for i, want := range []string{"v2.10.0", "", "v2.9.1", "", "v3.0.0"} {
		h.step()
		st := h.c.Status()
		if st.AvailableVersion != want {
			t.Errorf("check %d: available = %q, want %q", i+1, st.AvailableVersion, want)
		}
		if (want == "") != (st.ReleaseNotesURL == "") || want != "" && st.ReleaseNotesURL != releaseNotesBase+want {
			t.Errorf("check %d: release notes = %q", i+1, st.ReleaseNotesURL)
		}
		if st.CheckedAt.IsZero() {
			t.Errorf("check %d: checked_at unset after a successful check", i+1)
		}
	}
	if n := strings.Count(h.logs.String(), "a newer Logchef release is available"); n != 3 {
		t.Errorf("newer-release info lines = %d, want 3", n)
	}
}

func TestFailureKeepsLastResultAndRecovers(t *testing.T) {
	f := newFeed(t,
		version("v2.9.1"),
		status(http.StatusBadGateway),
		body("garbage"),
		version("v2.9.2"),
	)
	h := newHarness(t, f)
	h.start(t.Context())
	h.clock.nextWait(t)
	for i, want := range []string{"v2.9.1", "v2.9.1", "v2.9.1", "v2.9.2"} {
		h.step()
		if got := h.c.Status().AvailableVersion; got != want {
			t.Errorf("check %d: available = %q, want %q", i+1, got, want)
		}
	}
	if got := f.hits.Load(); got != 4 {
		t.Errorf("requests = %d, want 4 (no retries)", got)
	}
}

func TestResultExpiresAfter72Hours(t *testing.T) {
	f := newFeed(t, version("v2.9.1"))
	h := newHarness(t, f)
	h.start(t.Context())
	h.clock.nextWait(t)
	h.step()
	checkedAt := h.c.Status().CheckedAt
	if checkedAt.IsZero() {
		t.Fatal("no result after the first check")
	}
	h.clock.advance(72*time.Hour - h.clock.Now().Sub(checkedAt))
	if got := h.c.Status().AvailableVersion; got != "v2.9.1" {
		t.Errorf("at 72h: available = %q, want v2.9.1", got)
	}
	h.clock.advance(time.Second)
	if st := h.c.Status(); st != (Status{}) {
		t.Errorf("after 72h: status = %+v, want empty", st)
	}
}

func TestStatusDoesNoIO(t *testing.T) {
	f := newFeed(t, version("v2.9.1"))
	h := newHarness(t, f)
	for range 100 {
		_ = h.c.Status()
	}
	if got := f.hits.Load(); got != 0 {
		t.Fatalf("Status made %d requests, want 0", got)
	}
	h.start(t.Context())
	h.clock.nextWait(t)
	h.step()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				_ = h.c.Status()
			}
		})
	}
	wg.Wait()
	if got := f.hits.Load(); got != 1 {
		t.Fatalf("requests after 800 concurrent Status calls = %d, want 1", got)
	}
}

func TestHTTPClientLimits(t *testing.T) {
	c := newHTTPClient()
	if c.Timeout != 5*time.Second {
		t.Errorf("timeout = %v, want 5s", c.Timeout)
	}
	transport, ok := c.Transport.(*http.Transport)
	if !ok || transport.Proxy == nil {
		t.Errorf("transport does not honor proxy settings")
	}
	if ok && transport.TLSClientConfig != nil && transport.TLSClientConfig.InsecureSkipVerify {
		t.Errorf("TLS verification disabled")
	}
	if err := c.CheckRedirect(nil, nil); err != http.ErrUseLastResponse { //nolint:errorlint // sentinel identity
		t.Errorf("CheckRedirect = %v, want ErrUseLastResponse", err)
	}
	if ok && (transport.ForceAttemptHTTP2 || transport.TLSNextProto == nil || len(transport.TLSNextProto) != 0) {
		t.Errorf("transport may use HTTP/2")
	}
	if ok && (!transport.DisableKeepAlives || !transport.DisableCompression) {
		t.Errorf("keep-alives or compression enabled")
	}
}

// TestHTTP1OnlyAgainstAnHTTP2Server runs the checker's own transport and TLS
// config against a TLS server that offers HTTP/2, as the R2 custom domain
// does. ALPN must settle on HTTP/1.1: the HTTP/2 transport resends a refused
// stream, and offering h2 without it would break every check. The test only
// adds the test CA to the config's roots.
func TestHTTP1OnlyAgainstAnHTTP2Server(t *testing.T) {
	var protos []string
	var mu sync.Mutex
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		protos = append(protos, r.Proto)
		mu.Unlock()
		_, _ = io.WriteString(w, `{"version":"v2.9.1"}`)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	client := newHTTPClient()
	transport := client.Transport.(*http.Transport)
	if transport.TLSClientConfig == nil {
		t.Fatal("checker transport has no TLS config")
	}
	if got := transport.TLSClientConfig.NextProtos; !slices.Equal(got, []string{"http/1.1"}) {
		t.Errorf("ALPN protocols = %v, want [http/1.1]", got)
	}
	if transport.TLSClientConfig.InsecureSkipVerify {
		t.Error("TLS verification disabled")
	}
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	transport.TLSClientConfig.RootCAs = pool

	c, err := New(Options{Version: "v2.9.0", URL: srv.URL + feedPath, Client: client})
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.fetch(t.Context())
	mu.Lock()
	defer mu.Unlock()
	if err != nil || got != "v2.9.1" {
		t.Fatalf("fetch = %q, %v (requests seen: %v)", got, err, protos)
	}
	if !slices.Equal(protos, []string{"HTTP/1.1"}) {
		t.Errorf("requests = %v, want one HTTP/1.1 GET", protos)
	}
}

// TestDroppedConnectionIsNotRetried drops the connection of the second
// check without a response. With keep-alives the transport would resend the
// GET on a new connection within the same interval.
func TestDroppedConnectionIsNotRetried(t *testing.T) {
	drop := func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}
	f := newFeed(t, version("v2.9.1"), drop, version("v2.9.2"))
	h := newHarness(t, f)
	h.start(t.Context())
	h.clock.nextWait(t)
	for i, want := range []int64{1, 2, 3} {
		h.step()
		if got := f.hits.Load(); got != want {
			t.Fatalf("after check %d: requests = %d, want %d", i+1, got, want)
		}
	}
	if logs := h.logs.String(); strings.Count(logs, "update check failed") != 1 {
		t.Errorf("logs = %q, want one failure", logs)
	}
	if got := h.c.Status().AvailableVersion; got != "v2.9.2" {
		t.Errorf("available = %q, want v2.9.2", got)
	}
}

// TestCompressedBodyIsNotDecoded checks that the checker asks for no
// encoding and does not decode one, so the 16 KiB cap is the transfer size.
func TestCompressedBodyIsNotDecoded(t *testing.T) {
	var acceptEncoding atomic.Value
	f := newFeed(t, func(w http.ResponseWriter, r *http.Request) {
		acceptEncoding.Store(r.Header.Get("Accept-Encoding"))
		w.Header().Set("Content-Encoding", "gzip")
		zw := gzip.NewWriter(w)
		_, _ = io.WriteString(zw, `{"version":"v2.9.1"`+strings.Repeat(" ", 64<<10)+`}`)
		_ = zw.Close()
	})
	h := newHarness(t, f)
	h.start(t.Context())
	h.clock.nextWait(t)
	h.step()
	if got := acceptEncoding.Load(); got != "" {
		t.Errorf("Accept-Encoding = %q, want none", got)
	}
	if st := h.c.Status(); st != (Status{}) {
		t.Errorf("status = %+v, want empty", st)
	}
	if !strings.Contains(h.logs.String(), `reason="invalid json"`) {
		t.Errorf("logs = %q, want invalid json", h.logs.String())
	}
}

func TestRealRunStopsOnCancel(t *testing.T) {
	c, err := New(Options{Version: "v2.9.0", URL: "http://127.0.0.1:1/never"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.Run(ctx)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run with the real timer did not return after cancel")
	}
}

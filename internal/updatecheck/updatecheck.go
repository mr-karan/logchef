// Package updatecheck asks the public Logchef release feed for the latest
// stable version and keeps the answer in memory for the admin UI.
//
// The request carries no identifier, query string or body. Its only payload is
// the User-Agent, "Logchef/<running version>". The feed returns
// {"version":"vX.Y.Z"}; the comparison and the release-notes URL are built
// locally.
package updatecheck

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/semver"
)

const (
	// FeedURL is the public release feed.
	FeedURL = "https://updates.logchef.app/v1/latest.json"
	// releaseNotesBase is the official repository's release page prefix.
	releaseNotesBase = "https://github.com/mr-karan/logchef/releases/tag/"

	requestTimeout = 5 * time.Second
	maxBodyBytes   = 16 << 10

	minStartupDelay = 10 * time.Minute
	maxStartupDelay = 20 * time.Minute
	checkInterval   = 24 * time.Hour
	intervalJitter  = time.Hour

	// resultTTL is how long the last successful answer stays valid while
	// later checks fail.
	resultTTL = 72 * time.Hour
)

// ErrNotRelease is returned by New for a running version that is not a
// stable release: unknown, invalid, snapshot or prerelease builds.
var ErrNotRelease = errors.New("running version is not a stable release")

// Status is the cached result of the last successful check. It never
// triggers a request.
type Status struct {
	// AvailableVersion is the newer stable release, or "" when the running
	// version is current, no check has succeeded, or the result expired.
	AvailableVersion string
	// ReleaseNotesURL is set together with AvailableVersion.
	ReleaseNotesURL string
	// CheckedAt is the time of the last successful check still in effect.
	CheckedAt time.Time
}

// Options configures a Checker. Only Version is required; the other fields
// exist for tests.
type Options struct {
	// Version is the running build version, for example "v2.9.0".
	Version string
	Logger  *slog.Logger

	URL    string
	Client *http.Client
	Now    func() time.Time
	// Wait blocks for d or until ctx ends, and reports whether d elapsed.
	Wait func(ctx context.Context, d time.Duration) bool
	// Int64N returns a uniform value in [0, n).
	Int64N func(n int64) int64
}

// Checker runs the periodic check and holds its last result.
type Checker struct {
	current   string // canonical vX.Y.Z
	userAgent string
	url       string
	client    *http.Client
	log       *slog.Logger
	now       func() time.Time
	wait      func(ctx context.Context, d time.Duration) bool
	int64N    func(n int64) int64

	mu        sync.RWMutex
	latest    string
	checkedAt time.Time
}

// New returns a checker for a stable running version, or ErrNotRelease.
func New(opts Options) (*Checker, error) {
	current, ok := stableVersion(opts.Version)
	if !ok {
		return nil, ErrNotRelease
	}
	c := &Checker{
		current:   current,
		userAgent: "Logchef/" + strings.TrimPrefix(current, "v"),
		url:       opts.URL,
		client:    opts.Client,
		log:       opts.Logger,
		now:       opts.Now,
		wait:      opts.Wait,
		int64N:    opts.Int64N,
	}
	if c.url == "" {
		c.url = FeedURL
	}
	if c.client == nil {
		c.client = newHTTPClient()
	}
	if c.log == nil {
		c.log = slog.New(slog.DiscardHandler)
	}
	if c.now == nil {
		c.now = time.Now
	}
	if c.wait == nil {
		c.wait = sleep
	}
	if c.int64N == nil {
		c.int64N = rand.Int64N
	}
	return c, nil
}

// CurrentVersion is the canonical running version.
func (c *Checker) CurrentVersion() string { return c.current }

// Run waits 10 to 20 minutes, then checks about every 24 hours (±1 hour)
// until ctx ends. Checks never overlap; a failed check waits for the next
// scheduled one.
func (c *Checker) Run(ctx context.Context) {
	delay := c.startupDelay()
	for c.wait(ctx, delay) {
		c.check(ctx)
		if ctx.Err() != nil {
			return
		}
		delay = c.nextInterval()
	}
}

// Status returns the cached result. It does no I/O.
func (c *Checker) Status() Status {
	c.mu.RLock()
	latest, checkedAt := c.latest, c.checkedAt
	c.mu.RUnlock()
	if checkedAt.IsZero() || c.now().Sub(checkedAt) > resultTTL {
		return Status{}
	}
	st := Status{CheckedAt: checkedAt}
	if semver.Compare(latest, c.current) > 0 {
		st.AvailableVersion = latest
		st.ReleaseNotesURL = releaseNotesBase + latest
	}
	return st
}

func (c *Checker) startupDelay() time.Duration {
	return minStartupDelay + time.Duration(c.int64N(int64(maxStartupDelay-minStartupDelay)+1))
}

func (c *Checker) nextInterval() time.Duration {
	return checkInterval - intervalJitter + time.Duration(c.int64N(int64(2*intervalJitter)+1))
}

func (c *Checker) check(ctx context.Context) {
	latest, err := c.fetch(ctx)
	if err != nil {
		if ctx.Err() == nil {
			c.log.Debug("update check failed", "reason", failureReason(err))
		}
		return
	}
	c.mu.Lock()
	previous := c.latest
	c.latest, c.checkedAt = latest, c.now()
	c.mu.Unlock()
	if latest != previous && semver.Compare(latest, c.current) > 0 {
		c.log.Info("a newer Logchef release is available", "current", c.current, "available", latest)
	}
}

// fetch makes one request and returns the canonical latest stable version.
func (c *Checker) fetch(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, http.NoBody)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return "", errRedirect
	}
	if resp.StatusCode != http.StatusOK {
		return "", statusError(resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return "", err
	}
	if len(body) > maxBodyBytes {
		return "", errTooLarge
	}
	var feed struct {
		Version string `json:"version"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&feed); err != nil {
		return "", errInvalidJSON
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", errInvalidJSON
	}
	latest, ok := stableVersion(feed.Version)
	if !ok {
		return "", errInvalidVersion
	}
	return latest, nil
}

// stableVersion returns v as canonical "vX.Y.Z" when it is a full stable
// SemVer version, with or without the leading v.
func stableVersion(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	if !semver.IsValid(v) || semver.Prerelease(v) != "" || semver.Build(v) != "" || semver.Canonical(v) != v {
		return "", false
	}
	return v, true
}

// newHTTPClient returns a client that sends at most one GET per check:
// HTTP/1.1 only, since the HTTP/2 transport resends a refused stream, and a
// fresh connection per check, since the HTTP/1 transport resends a GET that
// fails on a reused connection. Compression is off, so the server sends the
// body as is and the size cap applies to the bytes on the wire.
func newHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = http.ProxyFromEnvironment
	transport.ForceAttemptHTTP2 = false
	transport.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	// The clone keeps "h2" in ALPN; a server that offers HTTP/2 would pick it
	// and then receive HTTP/1.1. Offer only http/1.1. RootCAs stays nil, so
	// the system roots verify the certificate.
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	transport.TLSClientConfig.NextProtos = []string{"http/1.1"}
	transport.DisableKeepAlives = true
	transport.DisableCompression = true
	return &http.Client{
		Timeout:   requestTimeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

var (
	errRedirect       = errors.New("redirect")
	errTooLarge       = errors.New("response too large")
	errInvalidJSON    = errors.New("invalid json")
	errInvalidVersion = errors.New("invalid version")
)

type statusError int

func (e statusError) Error() string { return fmt.Sprintf("http status %d", int(e)) }

// failureReason maps err to a short reason from a fixed set, so a log line
// never carries a response body or an unbounded error string.
func failureReason(err error) string {
	for _, known := range []error{errRedirect, errTooLarge, errInvalidJSON, errInvalidVersion} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	if status, ok := errors.AsType[statusError](err); ok {
		return status.Error()
	}
	if netErr, ok := errors.AsType[net.Error](err); errors.Is(err, context.DeadlineExceeded) || ok && netErr.Timeout() {
		return "timeout"
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return "dns lookup failed"
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return "tls handshake failed"
	}
	if _, ok := errors.AsType[tls.RecordHeaderError](err); ok {
		return "tls handshake failed"
	}
	if _, ok := errors.AsType[*net.OpError](err); ok {
		return "connection failed"
	}
	return "request failed"
}

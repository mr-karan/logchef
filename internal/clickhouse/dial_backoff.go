package clickhouse

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

const (
	// Leave time for the caller to handle a failed dial before the health
	// check's deadline. This spans TCP, TLS, and the native handshake.
	managedDialTimeout = HealthCheckTimeout - time.Second
	managedDialBackoff = 5 * time.Second
)

// managedDial belongs to one pool, so replacing the source's settings also
// replaces its backoff. It only runs when the driver needs a new socket.
type managedDial struct {
	mu      sync.Mutex
	pending chan struct{}
	retryAt time.Time
	failure error
}

func (d *managedDial) connect(ctx context.Context, connID int, opts *clickhouse.Options, dial clickhouse.Dial) (clickhouse.DialResult, error) {
	dialCtx, cancel := context.WithTimeout(ctx, managedDialTimeout)
	defer cancel()

	for dialCtx.Err() == nil {
		d.mu.Lock()
		if time.Now().Before(d.retryAt) {
			err := d.failure
			d.mu.Unlock()
			return clickhouse.DialResult{}, err
		}
		pending := d.pending
		if pending == nil {
			d.pending = make(chan struct{})
			d.mu.Unlock()
			return d.attempt(ctx, dialCtx, connID, opts, dial)
		}
		d.mu.Unlock()

		select {
		case <-pending:
		case <-dialCtx.Done():
		}
	}
	if err := ctx.Err(); err != nil {
		return clickhouse.DialResult{}, err
	}
	return clickhouse.DialResult{}, ErrSourceNotConnected
}

func (d *managedDial) attempt(ctx, dialCtx context.Context, connID int, opts *clickhouse.Options, dial clickhouse.Dial) (clickhouse.DialResult, error) {
	defer func() {
		d.mu.Lock()
		close(d.pending)
		d.pending = nil
		d.mu.Unlock()
	}()

	result, err := clickhouse.DefaultDialStrategy(dialCtx, connID, opts, func(ctx context.Context, addr string, opts *clickhouse.Options) (clickhouse.DialResult, error) {
		// The driver's native handshake can fail after DialContext returns
		// a socket, before the driver can put it in the pool.
		var socket net.Conn
		keepSocket := false
		defer func() {
			if !keepSocket && socket != nil {
				_ = socket.Close()
			}
		}()
		attempt := *opts
		attempt.DialContext = func(ctx context.Context, addr string) (net.Conn, error) {
			conn, err := opts.DialContext(ctx, addr)
			socket = conn
			return conn, err
		}
		result, err := dial(ctx, addr, &attempt)
		keepSocket = err == nil
		return result, err
	})

	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = ctxErr
		} else {
			// A connection timeout is an unavailable source. Only the
			// caller's deadline should report a timed-out query.
			err = fmt.Errorf("%w: %s", ErrSourceNotConnected, err.Error())
			d.failure = err
			d.retryAt = time.Now().Add(managedDialBackoff)
		}
	} else {
		d.retryAt = time.Time{}
		d.failure = nil
	}
	return result, err
}

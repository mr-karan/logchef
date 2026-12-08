package clickhouse

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
)

// fakeNetTimeoutError implements net.Error with Timeout() == true, standing
// in for a real *net.OpError without needing an actual socket.
type fakeNetTimeoutError struct{}

func (fakeNetTimeoutError) Error() string   { return "fake: i/o timeout" }
func (fakeNetTimeoutError) Timeout() bool   { return true }
func (fakeNetTimeoutError) Temporary() bool { return true }

var _ net.Error = fakeNetTimeoutError{}

func TestIsTimeoutError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil error",
			err:  nil,
			want: false,
		},
		{
			name: "wrapped context.DeadlineExceeded",
			err:  fmt.Errorf("executing query: %w", context.DeadlineExceeded),
			want: true,
		},
		{
			name: "bare context.DeadlineExceeded",
			err:  context.DeadlineExceeded,
			want: true,
		},
		{
			name: "context.Canceled is not a timeout",
			err:  context.Canceled,
			want: false,
		},
		{
			name: "clickhouse exception code 159 TIMEOUT_EXCEEDED",
			err: &clickhouse.Exception{
				Code:    159,
				Name:    "TIMEOUT_EXCEEDED",
				Message: "Timeout exceeded: elapsed 60.1 seconds, maximum: 60",
			},
			want: true,
		},
		{
			name: "wrapped clickhouse exception code 159",
			err: fmt.Errorf("executing query: %w", &clickhouse.Exception{
				Code:    159,
				Name:    "TIMEOUT_EXCEEDED",
				Message: "Timeout exceeded",
			}),
			want: true,
		},
		{
			name: "clickhouse exception code 209 SOCKET_TIMEOUT",
			err: &clickhouse.Exception{
				Code:    209,
				Name:    "SOCKET_TIMEOUT",
				Message: "Timeout: connect timed out",
			},
			want: true,
		},
		{
			name: "clickhouse exception for an unrelated error code",
			err: &clickhouse.Exception{
				Code:    60,
				Name:    "UNKNOWN_TABLE",
				Message: "Table default.foo doesn't exist",
			},
			want: false,
		},
		{
			name: "net.Error with Timeout() true",
			err:  fakeNetTimeoutError{},
			want: true,
		},
		{
			name: "generic error",
			err:  errors.New("boom"),
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsTimeoutError(tc.err); got != tc.want {
				t.Errorf("IsTimeoutError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// TestIsTimeoutError_LiveDeadlineExceeded proves the classifier fires against
// a real driver round-trip, not just a hand-built error value: it connects to
// LOGCHEF_TEST_CLICKHOUSE_ADDR, then runs a query that outlives a short
// deadline and asserts the resulting error classifies as a timeout.
func TestIsTimeoutError_LiveDeadlineExceeded(t *testing.T) {
	opts := &clickhouse.Options{
		Addr: []string{testClickHouseAddr(t)},
		Auth: clickhouse.Auth{
			Database: "default",
		},
	}
	chConn, err := clickhouse.Open(opts)
	if err != nil {
		t.Fatalf("clickhouse.Open: %v", err)
	}
	defer chConn.Close()
	if err := chConn.Ping(t.Context()); err != nil {
		t.Fatalf("ping: %v", err)
	}

	// The deadline expires while the server is still running the query.
	const deadline = 200 * time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), deadline)
	defer cancel()
	started := time.Now()
	queryErr := chConn.Exec(ctx, "SELECT sleep(2)")
	elapsed := time.Since(started)
	if queryErr == nil {
		t.Fatal("a query that outlives its deadline succeeded")
	}
	if elapsed < deadline || elapsed > 1500*time.Millisecond {
		t.Errorf("query returned after %v, want it cut off by the %v deadline", elapsed, deadline)
	}
	if !IsTimeoutError(queryErr) {
		t.Errorf("IsTimeoutError(%v) = false, want true for a query past its deadline", queryErr)
	}
}

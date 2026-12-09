package clickhouse

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	ch "github.com/ClickHouse/clickhouse-go/v2"
)

func TestManagedDialCanRetryAfterPanic(t *testing.T) {
	var dialer managedDial
	socket, peer := net.Pipe()
	t.Cleanup(func() {
		_ = socket.Close()
		_ = peer.Close()
	})
	if err := peer.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	opts := &ch.Options{
		Addr: []string{"localhost:9000"},
		DialContext: func(context.Context, string) (net.Conn, error) {
			return socket, nil
		},
	}
	const sentinel = "dial panic"
	func() {
		defer func() {
			if got := recover(); got != sentinel {
				t.Fatalf("dial panic = %v, want %v", got, sentinel)
			}
		}()
		_, _ = dialer.connect(t.Context(), 0, opts, func(ctx context.Context, addr string, attempt *ch.Options) (ch.DialResult, error) {
			if _, err := attempt.DialContext(ctx, addr); err != nil {
				return ch.DialResult{}, err
			}
			panic(sentinel)
		})
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	called := false
	_, err := dialer.connect(ctx, 1, opts, func(context.Context, string, *ch.Options) (ch.DialResult, error) {
		called = true
		return ch.DialResult{}, nil
	})
	if err != nil || !called {
		t.Fatalf("next dial after panic was stranded: called=%v err=%v", called, err)
	}
	if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("socket was left open after the dial panicked: %v", err)
	}
}

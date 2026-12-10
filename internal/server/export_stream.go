package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"sync"
)

// exportStream starts the query on the first body read. fasthttp closes
// the body even if a header write fails before that read.
type exportStream struct {
	reader  *io.PipeReader
	start   sync.Once
	run     func()
	abandon func()
	cancel  context.CancelFunc
}

func newExportStream(log *slog.Logger, cancel context.CancelFunc, finish func(), recordFailure func(error), write func(io.Writer)) *exportStream {
	reader, writer := io.Pipe()
	return &exportStream{
		reader: reader,
		cancel: cancel,
		run: func() {
			defer func() { _ = writer.Close() }()
			defer func() {
				if recovered := recover(); recovered != nil {
					log.Error("panic while streaming export", "panic", recovered, "stack", string(debug.Stack()))
					err := fmt.Errorf("panic while streaming export: %v", recovered)
					recordFailure(err)
					_ = writer.CloseWithError(err)
				}
			}()
			defer finish()
			write(writer)
		},
		abandon: func() {
			finish()
			recordFailure(context.Canceled)
		},
	}
}

func (s *exportStream) Read(p []byte) (int, error) {
	s.start.Do(func() { go s.run() })
	return s.reader.Read(p)
}

func (s *exportStream) Close() error {
	// A running query holds the lease until it exits after cancellation.
	s.cancel()
	err := s.reader.Close()
	s.start.Do(s.abandon)
	return err
}

package datasource

import (
	"context"

	"golang.org/x/sync/singleflight"

	"github.com/mr-karan/logchef/pkg/models"
)

// SourceHealthCheck lets callers of one cached connection share a probe.
// Waiters can cancel without interrupting the backend check.
type SourceHealthCheck struct {
	probe singleflight.Group
}

func (h *SourceHealthCheck) Check(ctx, lifetime context.Context, check func(context.Context) bool) bool {
	if ctx.Err() != nil {
		return false
	}
	result := h.probe.DoChan("", func() (any, error) {
		probeCtx, cancel := context.WithTimeout(lifetime, models.SourceHealthTimeout)
		defer cancel()
		return check(probeCtx), nil
	})
	select {
	case <-ctx.Done():
		return false
	case r := <-result:
		return r.Val.(bool) && ctx.Err() == nil
	}
}

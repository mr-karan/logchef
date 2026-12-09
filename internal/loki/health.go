package loki

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/mr-karan/logchef/pkg/models"
)

// CachedSourceConnectionStatus returns the last health result without backend I/O.
func (p *Provider) CachedSourceConnectionStatus(sourceID models.SourceID) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.health[sourceID]
}

func (p *Provider) recordHealth(sourceID models.SourceID, conn *cachedConnection, connected bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sources[sourceID] == conn && !p.closed {
		p.health[sourceID] = connected
	}
}

// StartBackgroundHealthChecks starts one owned loop for all registered sources.
func (p *Provider) StartBackgroundHealthChecks(interval time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.healthStarted || p.closed {
		return
	}
	p.healthStarted = true
	if interval <= 0 {
		interval = 30 * time.Second
	}
	p.healthWG.Go(func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			p.checkAllSourcesHealth()
			select {
			case <-ticker.C:
			case <-p.healthCtx.Done():
				return
			}
		}
	})
}

func (p *Provider) checkAllSourcesHealth() {
	ids := p.CachedSourceIDs()
	jobs := make(chan models.SourceID)
	var workers sync.WaitGroup
	for range min(32, len(ids)) {
		workers.Go(func() {
			for id := range jobs {
				p.checkRegisteredSourceHealth(p.healthCtx, id)
			}
		})
	}
	for _, id := range ids {
		select {
		case jobs <- id:
		case <-p.healthCtx.Done():
			close(jobs)
			workers.Wait()
			return
		}
	}
	close(jobs)
	workers.Wait()
}

func (p *Provider) checkRegisteredSourceHealth(ctx context.Context, sourceID models.SourceID) {
	ctx, cancel := context.WithTimeout(ctx, models.SourceHealthTimeout)
	defer cancel()
	p.mu.RLock()
	conn, exists := p.sources[sourceID]
	closed := p.closed
	p.mu.RUnlock()
	if !exists || closed {
		return
	}
	p.checkCachedHealth(ctx, sourceID, conn)
}

func (p *Provider) checkCachedHealth(ctx context.Context, id models.SourceID, conn *cachedConnection) bool {
	return conn.health.Check(ctx, p.healthCtx, func(probeCtx context.Context) bool {
		p.mu.RLock()
		registered := !p.closed && p.sources[id] == conn
		p.mu.RUnlock()
		if !registered {
			return false
		}
		ok := p.checkHealth(probeCtx, id, conn.config) == nil
		p.recordHealth(id, conn, ok)
		return ok
	})
}

// Close cancels health checks and waits for their workers before clearing source state.
func (p *Provider) Close() error {
	p.mu.Lock()
	p.closed = true
	p.cancelHealth()
	p.mu.Unlock()
	p.healthWG.Wait()
	p.client.CloseIdleConnections()
	p.mu.Lock()
	clear(p.sources)
	clear(p.removed)
	clear(p.health)
	p.mu.Unlock()
	return nil
}

// checkHealth reads the label names of the last five minutes. Unlike /ready,
// which a gateway often hides, it proves the credentials and the tenant.
func (p *Provider) checkHealth(ctx context.Context, sourceID models.SourceID, conn models.LokiConnectionInfo) error {
	ctx, cancel := context.WithTimeout(ctx, models.SourceHealthTimeout)
	defer cancel()
	_, err := p.get(ctx, conn, "/loki/api/v1/labels", lokiParams{"since": {validationProbeWindow}}, metadataMaxBytes)
	if err != nil && !errors.Is(err, context.Canceled) {
		p.log.Warn("loki health check failed", "source_id", sourceID, "error", err)
	}
	return err
}

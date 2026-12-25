package loki

import (
	"context"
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

// recordHealth ignores results from removed or replaced connections, and warns
// only when a connection goes down. SourceHealthCheck runs one probe at a time
// per connection, so its log lines stay in order.
func (p *Provider) recordHealth(sourceID models.SourceID, conn *cachedConnection, err error) {
	p.mu.Lock()
	if p.sources[sourceID] != conn || p.closed {
		p.mu.Unlock()
		return
	}
	wasDown := conn.down
	conn.down = err != nil
	p.health[sourceID] = err == nil
	p.mu.Unlock()

	switch {
	case err != nil && !wasDown:
		p.log.Warn("loki health check failed", "source_id", sourceID, "error", err)
	case err != nil:
		p.log.Debug("loki health check still failing", "source_id", sourceID, "error", err)
	case wasDown:
		p.log.Info("loki source healthy", "source_id", sourceID)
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
		err := p.checkHealth(probeCtx, conn.config)
		p.recordHealth(id, conn, err)
		return err == nil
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
func (p *Provider) checkHealth(ctx context.Context, conn models.LokiConnectionInfo) error {
	ctx, cancel := context.WithTimeout(ctx, models.SourceHealthTimeout)
	defer cancel()
	_, err := p.get(ctx, conn, "/loki/api/v1/labels", lokiParams{"since": {validationProbeWindow}}, metadataMaxBytes)
	return err
}

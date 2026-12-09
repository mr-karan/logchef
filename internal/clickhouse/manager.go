package clickhouse

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/mr-karan/logchef/internal/metrics"
	"github.com/mr-karan/logchef/pkg/models"
)

// Default values
const (
	HealthCheckTimeout         = models.SourceHealthTimeout
	DefaultHealthCheckInterval = 30 * time.Second
)

type healthState uint8

const (
	healthPending healthState = iota
	healthHealthy
	healthUnhealthy
)

// Manager handles pooling and management of multiple ClickHouse client connections,
// one per data source. It also manages query hooks and background health checks.
type Manager struct {
	clients       map[models.SourceID]*Client
	clientsMux    sync.RWMutex
	logger        *slog.Logger
	health        map[models.SourceID]healthState
	healthMux     sync.RWMutex    // Protects the health map.
	hooks         []QueryHook     // Hooks applied to all managed clients; fixed at construction.
	healthCtx     context.Context //nolint:containedctx // The manager owns cancellation of checks that outlive requests.
	cancelHealth  context.CancelFunc
	healthWG      sync.WaitGroup
	healthStarted bool
	healthStopped bool
}

// NewManager creates a ClickHouse connection manager whose clients all run hooks.
func NewManager(log *slog.Logger, hooks ...QueryHook) *Manager {
	healthCtx, cancelHealth := context.WithCancel(context.Background())
	return &Manager{
		clients:      make(map[models.SourceID]*Client),
		logger:       log.With("component", "clickhouse_manager"),
		health:       make(map[models.SourceID]healthState),
		hooks:        hooks,
		healthCtx:    healthCtx,
		cancelHealth: cancelHealth,
	}
}

// StartBackgroundHealthChecks launches a goroutine to periodically check
// the health of all managed connections.
func (m *Manager) StartBackgroundHealthChecks(interval time.Duration, beforeSweep ...func(context.Context)) {
	m.clientsMux.Lock()
	defer m.clientsMux.Unlock()
	if m.healthStarted || m.healthStopped {
		return
	}
	m.healthStarted = true
	if interval <= 0 {
		interval = DefaultHealthCheckInterval
	}
	m.healthWG.Go(func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			for _, before := range beforeSweep {
				before(m.healthCtx)
			}
			m.checkAllSourcesHealth()
			select {
			case <-ticker.C:
			case <-m.healthCtx.Done():
				return
			}
		}
	})
}

// StopBackgroundHealthChecks cancels periodic and initial health checks.
func (m *Manager) StopBackgroundHealthChecks() {
	m.clientsMux.Lock()
	defer m.clientsMux.Unlock()
	m.healthStopped = true
	m.cancelHealth()
}

// CachedSourceConnectionStatus reports false until a managed client passes a health check.
func (m *Manager) CachedSourceConnectionStatus(sourceID models.SourceID) bool {
	m.healthMux.RLock()
	defer m.healthMux.RUnlock()
	return m.health[sourceID] == healthHealthy
}

// CachedSourceIDs returns the IDs of the managed pools.
func (m *Manager) CachedSourceIDs() []models.SourceID {
	m.clientsMux.RLock()
	defer m.clientsMux.RUnlock()
	ids := make([]models.SourceID, 0, len(m.clients))
	for id := range m.clients {
		ids = append(ids, id)
	}
	return ids
}

// checkAllSourcesHealth iterates through managed clients and updates their health status.
func (m *Manager) checkAllSourcesHealth() {
	idsToCheck := m.CachedSourceIDs()

	jobs := make(chan models.SourceID)
	var wg sync.WaitGroup
	for range min(32, len(idsToCheck)) {
		wg.Go(func() {
			for id := range jobs {
				m.checkSource(m.healthCtx, id)
			}
		})
	}
	for _, id := range idsToCheck {
		select {
		case jobs <- id:
		case <-m.healthCtx.Done():
			close(jobs)
			wg.Wait()
			return
		}
	}
	close(jobs)
	wg.Wait()
}

// updateHealthStatus ignores results from removed or replaced clients.
func (m *Manager) updateHealthStatus(sourceID models.SourceID, client *Client, err error) {
	m.clientsMux.RLock()
	defer m.clientsMux.RUnlock()
	if m.clients[sourceID] != client || m.healthStopped {
		return
	}

	m.healthMux.Lock()
	defer m.healthMux.Unlock()

	if client.metrics != nil {
		client.metrics.UpdateConnectionStatus(err == nil)
	}
	newState := healthUnhealthy
	if err == nil {
		newState = healthHealthy
	}
	oldState := m.health[sourceID]
	m.health[sourceID] = newState
	if oldState == newState {
		return
	}
	switch {
	case err != nil:
		m.logger.Warn("source unhealthy", "source_id", sourceID, "error", err)
	case oldState == healthUnhealthy:
		m.logger.Info("source healthy", "source_id", sourceID)
	default:
		m.logger.Debug("source healthy", "source_id", sourceID)
	}
}

// checkSource only records health: the driver pool redials dead connections itself.
func (m *Manager) checkSource(ctx context.Context, sourceID models.SourceID) {
	client, release, err := m.AcquireConnection(sourceID)
	if err != nil {
		return
	}
	defer release()

	pingCtx, cancel := context.WithTimeout(ctx, HealthCheckTimeout)
	defer cancel()
	m.updateHealthStatus(sourceID, client, client.Ping(pingCtx, client.source.Connection.Database, client.source.Connection.TableName))
}

// PrepareSource builds an unpublished pool. Verification for a replacement
// happens on the candidate, so a failed handshake leaves the live pool alone.
func (m *Manager) PrepareSource(ctx context.Context, source *models.Source, verify bool) (*Client, error) {
	client, err := NewClient(ClientOptions{
		Host:          source.Connection.Host,
		Database:      source.Connection.Database,
		Username:      source.Connection.Username,
		Password:      source.Connection.Password,
		SourceID:      strconv.FormatInt(int64(source.ID), 10),
		Source:        source,
		TLSEnable:     source.Connection.TLSEnable,
		QuerySettings: source.Connection.Settings.ToSettingsMap(),
		QueryHooks:    m.hooks,
		deferMetrics:  true,
	}, m.logger)
	if err != nil {
		return nil, fmt.Errorf("creating client: %w", err)
	}
	if verify {
		if err := client.Ping(ctx, source.Connection.Database, source.Connection.TableName); err != nil {
			_ = client.Close()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("%w: %s", ErrSourceNotConnected, err.Error())
		}
	}
	return client, nil
}

// AddSource creates a managed client if the ID has no pool.
func (m *Manager) AddSource(ctx context.Context, source *models.Source) error {
	client, err := m.PrepareSource(ctx, source, false)
	if err != nil {
		return err
	}
	if installed, err := m.install(client, false); !installed {
		_ = client.Close()
		return err
	}
	return nil
}

// ReplaceSource installs a prepared client and transfers ownership to the
// manager on success. Existing leases keep the old pool open.
func (m *Manager) ReplaceSource(client *Client) error {
	_, err := m.install(client, true)
	return err
}

func (m *Manager) install(client *Client, replace bool) (bool, error) {
	id := client.source.ID
	m.clientsMux.Lock()
	if m.healthStopped {
		m.clientsMux.Unlock()
		return false, fmt.Errorf("clickhouse manager is closed")
	}
	old := m.clients[id]
	if old != nil && !replace {
		m.clientsMux.Unlock()
		return false, nil
	}
	if old != nil && old.metrics != nil {
		old.metrics.Unregister()
	}
	client.metrics = metrics.NewClickHouseMetrics(client.source)
	m.clients[id] = client
	m.healthMux.Lock()
	m.health[id] = healthPending
	m.healthMux.Unlock()
	m.healthWG.Go(func() { m.checkSource(m.healthCtx, id) })
	m.clientsMux.Unlock()

	if old != nil {
		old.retire()
	}
	return true, nil
}

// RemoveSource detaches the pool for id. Its last lease closes it.
func (m *Manager) RemoveSource(id models.SourceID) error {
	m.clientsMux.Lock()
	client := m.clients[id]
	delete(m.clients, id)
	m.healthMux.Lock()
	delete(m.health, id)
	m.healthMux.Unlock()
	m.clientsMux.Unlock()
	if client != nil {
		if client.metrics != nil {
			client.metrics.Unregister()
		}
		client.retire()
	}
	return nil
}

// AcquireConnection borrows the current pool until the caller releases it.
func (m *Manager) AcquireConnection(id models.SourceID) (*Client, func(), error) {
	m.clientsMux.RLock()
	defer m.clientsMux.RUnlock()
	client := m.clients[id]
	if client == nil {
		return nil, nil, fmt.Errorf("%w: %d", ErrSourceNotConnected, id)
	}
	client.leaseMu.Lock()
	client.leases++
	client.leaseMu.Unlock()
	return client, sync.OnceFunc(client.release), nil
}

func (c *Client) release() {
	c.leaseMu.Lock()
	c.leases--
	closeNow := c.retired && c.leases == 0
	c.leaseMu.Unlock()
	if closeNow {
		_ = c.Close()
	}
}

func (c *Client) retire() {
	c.leaseMu.Lock()
	c.retired = true
	closeNow := c.leases == 0
	c.leaseMu.Unlock()
	if closeNow {
		_ = c.Close()
	}
}

// GetConnection returns the managed client connection for a given source ID.
// Returns ErrSourceNotConnected if the source is not currently managed.
func (m *Manager) GetConnection(sourceID models.SourceID) (*Client, error) {
	m.clientsMux.RLock()
	defer m.clientsMux.RUnlock()

	client, ok := m.clients[sourceID]
	if !ok {
		return nil, fmt.Errorf("%w: %d", ErrSourceNotConnected, sourceID)
	}

	return client, nil
}

// Close stops background health checks and closes all managed clients.
func (m *Manager) Close() error {
	m.logger.Debug("closing clickhouse manager")
	m.StopBackgroundHealthChecks()
	m.healthWG.Wait()

	m.clientsMux.Lock()
	defer m.clientsMux.Unlock()

	var lastErr error
	for id, client := range m.clients {
		if err := client.Close(); err != nil {
			m.logger.Error("error closing client", "source_id", id, "error", err)
			lastErr = err
		}
	}
	clear(m.clients)
	m.healthMux.Lock()
	clear(m.health)
	m.healthMux.Unlock()
	return lastErr
}

// CreateTemporaryClient creates a new, unmanaged ClickHouse client instance,
// typically used for validating connection details before adding a source.
// The caller is responsible for closing the returned client.
func (m *Manager) CreateTemporaryClient(ctx context.Context, source *models.Source) (*Client, error) {
	client, err := NewClient(ClientOptions{
		Host:      source.Connection.Host,
		Database:  source.Connection.Database,
		Username:  source.Connection.Username,
		Password:  source.Connection.Password,
		TLSEnable: source.Connection.TLSEnable,
	}, m.logger.With("validation", true))

	if err != nil {
		m.logger.Error("failed to create temporary client", "error", err)
		return nil, fmt.Errorf("error creating temporary client: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(ctx, HealthCheckTimeout)
	defer cancel()

	if err := client.Ping(pingCtx, "", ""); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("basic connection ping failed: %w", err)
	}

	return client, nil
}

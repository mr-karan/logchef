package datasource

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/mr-karan/logchef/pkg/models"
)

// connectionCacher installs committed settings without probing the backend.
type connectionCacher interface {
	CacheSourceConnection(context.Context, *models.Source) error
}

type connectionPreparer interface {
	prepareSourceConnection(context.Context, *models.Source, bool) (install func() error, discard func(), err error)
}

type sourceCache interface {
	CachedSourceIDs() []models.SourceID
}

type sourceConnection struct {
	kind   models.SourceType
	config string
}

type sourceRevision struct {
	connection *sourceConnection
	applied    uint64
	deleted    bool
}

type refreshFailure struct {
	connection sourceConnection
	until      time.Time
	err        error
}

var errRefreshSuperseded = errors.New("source refresh superseded")

const connectionRefreshBackoff = 5 * time.Second

func (p *sourcePublisher) revision(id models.SourceID) sourceRevision {
	p.mu.Lock()
	defer p.mu.Unlock()
	return sourceRevision{p.connections[id], p.applied[id], p.deleted[id]}
}

func (p *sourcePublisher) connection(id models.SourceID) *sourceConnection {
	return p.revision(id).connection
}

// rememberConnection runs under the per-source publication lock.
func (p *sourcePublisher) rememberConnection(id models.SourceID, value *sourceConnection) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.failedRefreshes, id)
	if value == nil {
		delete(p.connections, id)
	} else {
		p.connections[id] = value
		delete(p.deleted, id)
	}
}

func (p *sourcePublisher) refreshError(source *models.Source) error {
	p.mu.Lock()
	failure := p.failedRefreshes[source.ID]
	p.mu.Unlock()
	if failure.connection.matches(source) && time.Now().Before(failure.until) {
		return failure.err
	}
	return nil
}

func (p *sourcePublisher) rememberRefreshFailure(source *models.Source, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failedRefreshes[source.ID] = refreshFailure{*storedConnection(source), time.Now().Add(connectionRefreshBackoff), err}
}

func (c *sourceConnection) matches(source *models.Source) bool {
	return c != nil && c.kind == models.NormalizeSourceType(source.SourceType) && c.config == string(source.ConnectionConfig)
}

func storedConnection(source *models.Source) *sourceConnection {
	return &sourceConnection{kind: models.NormalizeSourceType(source.SourceType), config: string(source.ConnectionConfig)}
}

// SourceForConnection synchronizes the local provider with an already loaded
// source. A warm connection needs no additional metadata read.
func (s *Service) SourceForConnection(ctx context.Context, source *models.Source) (*models.Source, error) {
	provider, err := s.ProviderForSource(source)
	if err != nil {
		return nil, err
	}
	return s.syncSourceConnection(ctx, source, provider)
}

func (s *Service) syncSourceConnection(ctx context.Context, source *models.Source, provider Provider) (*models.Source, error) {
	if _, ok := provider.(connectionCacher); !ok || s.published.connection(source.ID).matches(source) {
		return source, nil
	}
	if err := s.published.refreshError(source); err != nil {
		return nil, err
	}
	id := source.ID
	for {
		revision := s.published.revision(id)
		current, err := s.loadSource(ctx, id)
		if err != nil {
			return nil, err
		}
		if s.published.connection(id).matches(current) {
			return current, nil
		}
		key := fmt.Sprintf("%d:%s:%x", id, current.SourceType, sha256.Sum256(current.ConnectionConfig))
		result := s.connectionRefresh.DoChan(key, func() (any, error) {
			refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sourceDetailsTimeout)
			defer cancel()
			return current, s.refreshConnection(refreshCtx, current, provider, revision)
		})
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case done := <-result:
			if errors.Is(done.Err, errRefreshSuperseded) {
				continue
			}
			if done.Err != nil {
				return nil, done.Err
			}
			return cloneSource(done.Val.(*models.Source)), nil
		}
	}
}

func (s *Service) refreshConnection(ctx context.Context, source *models.Source, provider Provider, expected sourceRevision) error {
	id := source.ID
	revision := s.published.revision(id)
	if revision.connection.matches(source) {
		return nil
	}
	if revision != expected {
		return errRefreshSuperseded
	}
	if err := s.published.refreshError(source); err != nil {
		return err
	}

	install, discard, prepareErr := prepareSourceConnection(ctx, source, provider, true)
	if discard != nil {
		defer discard()
	}
	// Recheck the row after a potentially slow probe. Publication below
	// compares the local revision to catch a concurrent local publisher.
	if _, verifies := provider.(connectionPreparer); verifies && prepareErr == nil {
		current, err := s.loadSource(ctx, id)
		if err != nil {
			return err
		}
		if !storedConnection(source).matches(current) {
			return errRefreshSuperseded
		}
	}

	lock := s.published.lockFor(id)
	lock.Lock()
	defer lock.Unlock()
	if s.published.revision(id) != expected {
		return errRefreshSuperseded
	}
	if prepareErr != nil {
		s.published.rememberRefreshFailure(source, prepareErr)
		return prepareErr
	}
	if err := install(); err != nil {
		return err
	}
	s.published.rememberConnection(id, storedConnection(source))
	s.invalidateInspectionCache(id)
	return nil
}

func prepareSourceConnection(ctx context.Context, source *models.Source, provider Provider, verify bool) (install func() error, discard func(), err error) {
	if preparer, ok := provider.(connectionPreparer); ok {
		return preparer.prepareSourceConnection(ctx, source, verify)
	}
	if cacher, ok := provider.(connectionCacher); ok {
		return func() error { return cacher.CacheSourceConnection(ctx, source) }, nil, nil
	}
	return func() error { return nil }, nil, nil
}

func (s *Service) cachedSourceIDs() map[models.SourceID]struct{} {
	s.published.mu.Lock()
	ids := make(map[models.SourceID]struct{}, len(s.published.connections))
	for id := range s.published.connections {
		ids[id] = struct{}{}
	}
	s.published.mu.Unlock()
	for _, provider := range s.providers {
		if cache, ok := provider.(sourceCache); ok {
			for _, id := range cache.CachedSourceIDs() {
				ids[id] = struct{}{}
			}
		}
	}
	return ids
}

// ReconcileDeletedSources evicts idle sources whose rows disappeared.
func (s *Service) ReconcileDeletedSources(ctx context.Context) error {
	ids := s.cachedSourceIDs()
	if len(ids) == 0 {
		return nil
	}
	sources, err := s.db.ListSources(ctx)
	if err != nil {
		return err
	}
	for _, source := range sources {
		delete(ids, source.ID)
	}
	for id := range ids {
		if _, err := s.loadSource(ctx, id); err != nil && !errors.Is(err, models.ErrNotFound) {
			return err
		}
	}
	return nil
}

// evictSourceConnection runs under the publication lock after a fresh
// not-found read and a revision check. A lazily filled provider can own an
// entry even when the publisher never installed it.
func (s *Service) evictSourceConnection(id models.SourceID) {
	cached := s.published.connection(id)
	s.published.mu.Lock()
	s.published.deleted[id] = true
	s.published.mu.Unlock()
	for kind, provider := range s.providers {
		cache, hasCache := provider.(sourceCache)
		if cached != nil && cached.kind == kind || hasCache && slices.Contains(cache.CachedSourceIDs(), id) {
			s.forgetSourceConnection(provider, id)
		}
	}
	s.invalidateInspectionCache(id)
}

func (s *Service) forgetSourceConnection(provider Provider, id models.SourceID) {
	if err := provider.RemoveSource(id); err != nil {
		s.log.Debug("failed to remove the previous datasource connection", "source_id", id, "error", err)
	}
	s.published.rememberConnection(id, nil)
}

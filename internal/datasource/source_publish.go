package datasource

import (
	"context"
	"sync"

	"github.com/mr-karan/logchef/pkg/models"
)

// CandidateChecker is a Provider that can check a source the way
// InitializeSource would, without caching it. CreateSource and a
// reinitializing UpdateSource run it before their transaction, so a source
// that InitializeSource would refuse is refused before anything is written.
// A provider that connects lazily, such as ClickHouse, has nothing to check.
type CandidateChecker interface {
	CheckCandidate(ctx context.Context, source *models.Source) error
}

func checkCandidate(ctx context.Context, provider Provider, source *models.Source) error {
	if checker, ok := provider.(CandidateChecker); ok {
		return checker.CheckCandidate(ctx, source)
	}
	return nil
}

// sourcePublisher applies committed source changes to the provider entries
// in commit order. Each write takes a sequence number inside its
// transaction, under the source's row lock, so for one source the numbers
// follow the commits. A change whose number is older than the last one
// applied is skipped: it can only reach the provider after a newer commit,
// whose state already stands.
type sourcePublisher struct {
	mu      sync.Mutex
	seq     uint64
	locks   map[models.SourceID]*sync.Mutex
	applied map[models.SourceID]uint64
	// reinit is the newest committed-or-pending write that changed the
	// connection. A later write that does not reinitialize still has to,
	// when it would skip that one.
	reinit map[models.SourceID]uint64
}

func newSourcePublisher() *sourcePublisher {
	return &sourcePublisher{
		locks:   map[models.SourceID]*sync.Mutex{},
		applied: map[models.SourceID]uint64{},
		reinit:  map[models.SourceID]uint64{},
	}
}

// take returns the next sequence number for a write of id. Call it inside
// the write's transaction, after the row lock. reinitialize says the write
// changes the provider entry.
func (p *sourcePublisher) take(id models.SourceID, reinitialize bool) uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seq++
	if reinitialize && p.seq > p.reinit[id] {
		p.reinit[id] = p.seq
	}
	return p.seq
}

func (p *sourcePublisher) lockFor(id models.SourceID) *sync.Mutex {
	p.mu.Lock()
	defer p.mu.Unlock()
	l, ok := p.locks[id]
	if !ok {
		l = &sync.Mutex{}
		p.locks[id] = l
	}
	return l
}

// publishAction is what a committed write does to the provider entry.
type publishAction int

const (
	// keepEntry changes nothing, unless an older reinitialization that
	// this write supersedes has not been applied.
	keepEntry publishAction = iota
	reinitEntry
	evictEntry
)

// publish applies the committed write seq of id. apply rebuilds the entry
// from the committed row, evict removes it.
func (p *sourcePublisher) publish(id models.SourceID, seq uint64, action publishAction, apply, evict func()) {
	l := p.lockFor(id)
	l.Lock()
	defer l.Unlock()
	p.mu.Lock()
	applied, pendingReinit := p.applied[id], p.reinit[id]
	p.mu.Unlock()
	if seq <= applied {
		return
	}
	switch {
	case action == evictEntry:
		evict()
	case action == reinitEntry, pendingReinit > applied && pendingReinit < seq:
		apply()
	}
	p.mu.Lock()
	p.applied[id] = seq
	p.mu.Unlock()
}

// publicationContext is the context of provider changes after a commit: a
// client that went away must not stop a committed change from reaching the
// provider, or leave the entry removed and not rebuilt.
func publicationContext(ctx context.Context) context.Context {
	return context.WithoutCancel(ctx)
}

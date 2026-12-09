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
	mu              sync.Mutex
	seq             uint64
	locks           map[models.SourceID]*sync.Mutex
	applied         map[models.SourceID]uint64
	connections     map[models.SourceID]*sourceConnection
	failedRefreshes map[models.SourceID]refreshFailure
	// pending holds the sequence numbers of writes that change the
	// connection and are neither applied nor rolled back. A later write
	// that does not reinitialize still has to, when it supersedes one.
	pending map[models.SourceID]map[uint64]struct{}
	// deleted marks a source whose delete was applied.
	deleted map[models.SourceID]bool
}

func newSourcePublisher() *sourcePublisher {
	return &sourcePublisher{
		locks:           map[models.SourceID]*sync.Mutex{},
		applied:         map[models.SourceID]uint64{},
		connections:     map[models.SourceID]*sourceConnection{},
		failedRefreshes: map[models.SourceID]refreshFailure{},
		pending:         map[models.SourceID]map[uint64]struct{}{},
		deleted:         map[models.SourceID]bool{},
	}
}

// take returns the next sequence number for a write of id. Call it inside
// the write's transaction, after the row lock, and call cancel when the
// transaction does not commit. reinitialize says the write changes the
// provider entry.
func (p *sourcePublisher) take(id models.SourceID, reinitialize bool) uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seq++
	if reinitialize {
		if p.pending[id] == nil {
			p.pending[id] = map[uint64]struct{}{}
		}
		p.pending[id][p.seq] = struct{}{}
	}
	return p.seq
}

// cancel forgets the write seq of id, whose transaction rolled back.
func (p *sourcePublisher) cancel(id models.SourceID, seq uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.pending[id], seq)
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
// from the committed row, evict removes it. It reports whether seq is the
// newest write applied, so the caller describes the source as committed by
// it; false means a newer write was applied first.
func (p *sourcePublisher) publish(id models.SourceID, seq uint64, action publishAction, apply, evict func()) (newest bool) {
	l := p.lockFor(id)
	l.Lock()
	defer l.Unlock()
	return p.publishLocked(id, seq, action, apply, evict)
}

func (p *sourcePublisher) publishLocked(id models.SourceID, seq uint64, action publishAction, apply, evict func()) bool {
	p.mu.Lock()
	applied := p.applied[id]
	superseded := p.supersedesReinitLocked(id, applied, seq)
	if seq > applied {
		for s := range p.pending[id] {
			if s <= seq {
				delete(p.pending[id], s)
			}
		}
		p.applied[id] = seq
		if action == evictEntry {
			p.deleted[id] = true
		}
	} else {
		delete(p.pending[id], seq)
	}
	p.mu.Unlock()
	if seq <= applied {
		return false
	}
	switch {
	case action == evictEntry:
		evict()
	case action == reinitEntry, superseded:
		apply()
	}
	return true
}

func (p *sourcePublisher) supersedesReinit(id models.SourceID, seq uint64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.supersedesReinitLocked(id, p.applied[id], seq)
}

func (p *sourcePublisher) supersedesReinitLocked(id models.SourceID, applied, seq uint64) bool {
	for pending := range p.pending[id] {
		if pending > applied && pending < seq {
			return true
		}
	}
	return false
}

// newest reports whether seq is still the newest write of id applied.
func (p *sourcePublisher) newest(id models.SourceID, seq uint64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.applied[id] == seq
}

// settle runs after work that reads a source through its provider entry
// without holding the publication lock, such as reading the source's
// details. A provider may cache a connection for the source it reads, so
// when a delete of id was applied meanwhile, settle runs evict again.
func (p *sourcePublisher) settle(id models.SourceID, evict func()) {
	l := p.lockFor(id)
	l.Lock()
	defer l.Unlock()
	p.mu.Lock()
	deleted := p.deleted[id]
	p.mu.Unlock()
	if deleted {
		evict()
	}
}

// publicationContext is the context of provider changes after a commit: a
// client that went away must not stop a committed change from reaching the
// provider, or leave the entry removed and not rebuilt.
func publicationContext(ctx context.Context) context.Context {
	return context.WithoutCancel(ctx)
}

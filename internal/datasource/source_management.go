package datasource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

// LoadSource returns the stored source without contacting the log backend.
func (s *Service) LoadSource(ctx context.Context, sourceID models.SourceID) (*models.Source, error) {
	return s.loadSource(ctx, sourceID)
}

func (s *Service) GetSource(ctx context.Context, sourceID models.SourceID) (*models.Source, error) {
	source, provider, err := s.sourceAndProvider(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	if err := s.populateSource(ctx, provider, source); err != nil {
		return nil, err
	}
	return source, nil
}

// populateSource adds the provider metadata, the connection status and the
// table details to a stored source.
func (s *Service) populateSource(ctx context.Context, provider Provider, source *models.Source) error {
	if err := s.ApplySourceMetadata(source); err != nil {
		return err
	}
	source.IsConnected = provider.CheckSourceConnectionStatus(ctx, source)
	if err := provider.PopulateSourceDetails(ctx, source); err != nil {
		return fmt.Errorf("populate source details: %w", err)
	}
	return nil
}

// ErrSourceChanged means the source changed between the read the provider
// worked on and the write.
var ErrSourceChanged = errors.New("source changed while it was being saved; reload it and try again")

// UpdateSource applies req to a source. It returns the source before and
// after the write, both read in the transaction that writes, so that a
// concurrent change is never attributed to this update. after carries the
// provider details of GetSource. record, when set, runs last in that
// transaction.
//
// The provider prepares the change on a snapshot outside the transaction,
// since it may contact the backend, and checks a changed connection
// off-cache. The transaction refuses a row that differs from that snapshot
// in any persisted field. The provider entry changes only after the commit,
// in commit order.
func (s *Service) UpdateSource(ctx context.Context, sourceID models.SourceID, req *models.UpdateSourceRequest, record func(tx store.StoreOps, before, after *models.Source) error) (before, after *models.Source, err error) {
	if req == nil {
		return nil, nil, fmt.Errorf("update source request is required")
	}

	source, provider, err := s.sourceAndProvider(ctx, sourceID)
	if err != nil {
		return nil, nil, err
	}

	working := cloneSource(source)
	result, err := provider.UpdateSource(ctx, working, req)
	if err != nil {
		return nil, nil, err
	}
	if result == nil || result.Source == nil {
		return nil, nil, fmt.Errorf("provider returned empty source update result")
	}

	if err := result.Source.SyncConnectionConfig(); err != nil {
		return nil, nil, err
	}
	reinit := result.Changed && result.Reinitialize
	if reinit {
		if err := checkCandidate(ctx, provider, result.Source); err != nil {
			return nil, nil, fmt.Errorf("initialize updated source: %w", err)
		}
	}

	var seq uint64
	err = s.db.WithTx(ctx, func(tx store.StoreOps) error {
		var err error
		if before, err = tx.GetSourceForUpdate(ctx, sourceID); err != nil {
			return err
		}
		if !sameSourceRow(before, source) {
			return ErrSourceChanged
		}
		if !result.Changed {
			// Nothing is written: before and after are one read.
			after = cloneSource(before)
		} else if after, err = writeSourceUpdate(ctx, tx, before, result.Source); err != nil {
			return err
		}
		// Every update takes a number, so its reading of the details below
		// is ordered against a delete too.
		seq = s.published.take(sourceID, reinit)
		if record != nil {
			return record(tx, before, after)
		}
		return nil
	})
	if err != nil {
		s.published.cancel(sourceID, seq)
		return nil, nil, err
	}

	if result.Changed {
		s.invalidateInspectionCache(sourceID)
	}
	action := keepEntry
	if reinit {
		action = reinitEntry
	}
	// Reading the details goes through the provider entry, which a
	// provider may fill from the row it is given, so it runs in order with
	// the publication and is skipped once a newer write, such as a delete,
	// was applied. It cannot undo the commit, so a failure only logs.
	s.publishSource(ctx, provider, cloneSource(after), seq, action, func() {
		if err := s.populateSource(ctx, provider, after); err != nil {
			s.log.Warn("failed to read the details of an updated source", "source_id", sourceID, "error", err)
		}
	})
	return before, after, nil
}

// sameSourceRow reports whether two reads of a source row hold the same
// persisted values. It compares every field, so a change within the same
// second, which updated_at cannot tell apart on SQLite, still differs.
func sameSourceRow(a, b *models.Source) bool {
	return reflect.DeepEqual(a, b)
}

// writeSourceUpdate stores updated over the locked row before and returns
// the row it wrote.
func writeSourceUpdate(ctx context.Context, tx store.StoreOps, before, updated *models.Source) (*models.Source, error) {
	if updated.IdentityKey != before.IdentityKey {
		existing, err := tx.GetSourceByIdentityKey(ctx, updated.IdentityKey)
		if err == nil && existing != nil && existing.ID != updated.ID {
			return nil, fmt.Errorf("source identity %q already exists (ID: %d): %w", updated.IdentityKey, existing.ID, ErrSourceAlreadyExists)
		}
		if err != nil && !errors.Is(err, models.ErrNotFound) {
			return nil, fmt.Errorf("check existing source identity: %w", err)
		}
	}
	if err := tx.UpdateSource(ctx, updated); err != nil {
		return nil, fmt.Errorf("update source configuration: %w", err)
	}
	return tx.GetSource(ctx, updated.ID)
}

// DeleteSource deletes a source and returns it as read in the transaction
// that deletes it. record, when set, runs last in that transaction. The
// provider entry goes only after the commit, in commit order, so a delete
// that rolls back leaves the source usable and an older write cannot bring
// the entry back.
func (s *Service) DeleteSource(ctx context.Context, sourceID models.SourceID, record func(tx store.StoreOps, deleted *models.Source) error) (*models.Source, error) {
	_, provider, err := s.sourceAndProvider(ctx, sourceID)
	if err != nil {
		return nil, err
	}

	var (
		deleted *models.Source
		seq     uint64
	)
	if err := s.db.WithTx(ctx, func(tx store.StoreOps) error {
		if err := tx.LockMembershipWrites(ctx); err != nil {
			return err
		}
		var err error
		if deleted, err = tx.GetSourceForUpdate(ctx, sourceID); err != nil {
			return err
		}
		if err := tx.DeleteSource(ctx, sourceID); err != nil {
			return err
		}
		seq = s.published.take(sourceID, false)
		if record != nil {
			return record(tx, deleted)
		}
		return nil
	}); err != nil {
		s.published.cancel(sourceID, seq)
		return nil, fmt.Errorf("delete source from database: %w", err)
	}

	s.publishSource(ctx, provider, deleted, seq, evictEntry, nil)
	s.invalidateInspectionCache(sourceID)
	return deleted, nil
}

func cloneSource(source *models.Source) *models.Source {
	if source == nil {
		return nil
	}

	cloned := *source
	if source.ConnectionConfig != nil {
		cloned.ConnectionConfig = append(json.RawMessage(nil), source.ConnectionConfig...)
	}
	if source.Columns != nil {
		cloned.Columns = append([]models.ColumnInfo(nil), source.Columns...)
	}
	if source.EngineParams != nil {
		cloned.EngineParams = append([]string(nil), source.EngineParams...)
	}
	if source.SortKeys != nil {
		cloned.SortKeys = append([]string(nil), source.SortKeys...)
	}

	return &cloned
}

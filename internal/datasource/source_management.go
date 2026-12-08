package datasource

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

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
// The provider works on a snapshot outside the transaction, since it may
// contact the backend. The transaction refuses a row that changed since
// that snapshot. A reinitialized provider entry is swapped in inside the
// transaction and swapped back when the transaction does not commit, so the
// entry and the row change together.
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

	swapped := false
	err = s.db.WithTx(ctx, func(tx store.StoreOps) error {
		var err error
		if before, err = tx.GetSourceForUpdate(ctx, sourceID); err != nil {
			return err
		}
		if !before.UpdatedAt.Equal(source.UpdatedAt) {
			return ErrSourceChanged
		}
		if !result.Changed {
			// Nothing is written: before and after are one read.
			after = cloneSource(before)
		} else {
			if after, err = writeSourceUpdate(ctx, tx, before, result.Source); err != nil {
				return err
			}
			if result.Reinitialize {
				swapped = true
				if err := s.swapProviderEntry(ctx, provider, sourceID, result.Source); err != nil {
					return fmt.Errorf("initialize updated source: %w", err)
				}
			}
		}
		if record != nil {
			return record(tx, before, after)
		}
		return nil
	})
	if err != nil {
		if swapped {
			if restoreErr := s.swapProviderEntry(ctx, provider, sourceID, source); restoreErr != nil {
				s.log.Error("failed to restore original datasource connection after rollback",
					"source_id", sourceID, "error", restoreErr)
			}
		}
		return nil, nil, err
	}

	if result.Changed {
		s.invalidateInspectionCache(sourceID)
	}
	if err := s.populateSource(ctx, provider, after); err != nil {
		return nil, nil, err
	}
	return before, after, nil
}

// swapProviderEntry replaces the provider's entry for sourceID with one
// built from source.
func (s *Service) swapProviderEntry(ctx context.Context, provider Provider, sourceID models.SourceID, source *models.Source) error {
	if err := provider.RemoveSource(sourceID); err != nil {
		s.log.Warn("failed to remove existing datasource connection before reinitialize",
			"source_id", sourceID, "error", err)
	}
	return provider.InitializeSource(ctx, source)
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
// provider entry goes only after the commit, so a rolled-back delete leaves
// the source usable.
func (s *Service) DeleteSource(ctx context.Context, sourceID models.SourceID, record func(tx store.StoreOps, deleted *models.Source) error) (*models.Source, error) {
	_, provider, err := s.sourceAndProvider(ctx, sourceID)
	if err != nil {
		return nil, err
	}

	var deleted *models.Source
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
		if record != nil {
			return record(tx, deleted)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("delete source from database: %w", err)
	}

	if err := provider.RemoveSource(sourceID); err != nil {
		s.log.Warn("failed to remove datasource connection after delete",
			"source_id", sourceID,
			"error", err)
	}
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

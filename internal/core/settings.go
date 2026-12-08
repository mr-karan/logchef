package core

import (
	"context"
	"errors"

	"github.com/mr-karan/logchef/internal/store"
	"github.com/mr-karan/logchef/pkg/models"
)

var ErrSettingNotFound = errors.New("setting not found")

// UpdateSetting upserts a setting and returns it before and after the write.
// before is nil for a new key. Call it inside WithTx, so both snapshots come
// from the transaction that writes.
func UpdateSetting(ctx context.Context, tx store.StoreOps, s *models.SystemSetting) (before, after *models.SystemSetting, err error) {
	before, err = tx.GetSettingForUpdate(ctx, s.Key)
	if errors.Is(err, models.ErrNotFound) {
		before, err = nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if err := tx.UpsertSetting(ctx, s.Key, s.Value, s.ValueType, s.Category, s.Description, s.IsSensitive); err != nil {
		return nil, nil, err
	}
	if after, err = tx.GetSettingForUpdate(ctx, s.Key); err != nil {
		return nil, nil, err
	}
	return before, after, nil
}

// DeleteSetting deletes a setting and returns it as read before the delete.
// Call it inside WithTx.
func DeleteSetting(ctx context.Context, tx store.StoreOps, key string) (*models.SystemSetting, error) {
	deleted, err := tx.GetSettingForUpdate(ctx, key)
	if errors.Is(err, models.ErrNotFound) {
		return nil, ErrSettingNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := tx.DeleteSetting(ctx, key); err != nil {
		return nil, err
	}
	return deleted, nil
}

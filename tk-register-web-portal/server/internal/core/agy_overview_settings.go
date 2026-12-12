package core

import (
	"context"
	"errors"

	"gorm.io/gorm/clause"
)

// AGY has one billing dataset. These visibility controls never consult or
// modify Claude's model visibility or raw/modified data-source settings.
func (s *Store) AGYUserModelCostsEnabled(ctx context.Context) (bool, error) {
	return s.agyModelCostsEnabled(ctx, "agy_user_overview_model_costs_enabled")
}

func (s *Store) AGYAPIUserModelCostsEnabled(ctx context.Context) (bool, error) {
	return s.agyModelCostsEnabled(ctx, "agy_api_user_overview_model_costs_enabled")
}

func (s *Store) agyModelCostsEnabled(ctx context.Context, key string) (bool, error) {
	var row Setting
	err := s.DB.WithContext(ctx).Select("value").Where(clause.Eq{Column: "key", Value: key}).First(&row).Error
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return row.Value == "true", err
}

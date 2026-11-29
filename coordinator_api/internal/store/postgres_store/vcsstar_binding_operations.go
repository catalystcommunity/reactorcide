package postgres_store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var _ store.VCSStarBindingStore = PostgresDbStore{}

// GetVCSStarBinding returns the binding of a project.
func (ps PostgresDbStore) GetVCSStarBinding(ctx context.Context, projectID string) (*models.VCSStarBinding, error) {
	if !isValidUUID(projectID) {
		return nil, store.ErrNotFound
	}
	var binding models.VCSStarBinding
	if err := ps.getDB(ctx).Where("project_id = ?", projectID).First(&binding).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, store.ErrNotFound
		}
		return nil, fmt.Errorf("loading VCSStar binding: %w", err)
	}
	return &binding, nil
}

// PutVCSStarBinding creates or replaces the binding of a project. A
// repository bound to another project is a conflict.
func (ps PostgresDbStore) PutVCSStarBinding(ctx context.Context, binding *models.VCSStarBinding) error {
	if binding == nil || !isValidUUID(binding.ProjectID) || binding.Instance == "" || binding.Org == "" || binding.Repo == "" {
		return store.ErrInvalidInput
	}
	binding.Instance = strings.ToLower(binding.Instance)
	if binding.Checkout == "" {
		binding.Checkout = models.VCSStarCheckoutVCSStar
	}
	err := ps.getDB(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "project_id"}},
		DoUpdates: clause.Assignments(map[string]interface{}{
			"instance": binding.Instance, "org": binding.Org, "repo": binding.Repo,
			"active": binding.Active, "checkout": binding.Checkout,
			"reevaluate_on_base_move": binding.ReevaluateOnBaseMove,
			"updated_at":              gorm.Expr("timezone('utc', now())"),
		}),
	}).Create(binding).Error
	if err != nil {
		if isUniqueViolation(err) {
			return store.ErrConflict
		}
		return fmt.Errorf("saving VCSStar binding: %w", err)
	}
	return nil
}

// DeleteVCSStarBinding removes the binding of a project.
func (ps PostgresDbStore) DeleteVCSStarBinding(ctx context.Context, projectID string) error {
	if !isValidUUID(projectID) {
		return store.ErrNotFound
	}
	result := ps.getDB(ctx).Where("project_id = ?", projectID).Delete(&models.VCSStarBinding{})
	if result.Error != nil {
		return fmt.Errorf("deleting VCSStar binding: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return store.ErrNotFound
	}
	return nil
}

package store

import (
	"context"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
)

// VCSStarBindingStore holds the VCSStar repository bindings of projects
// (docs/vcsstar.md).
type VCSStarBindingStore interface {
	GetVCSStarBinding(ctx context.Context, projectID string) (*models.VCSStarBinding, error)
	PutVCSStarBinding(ctx context.Context, binding *models.VCSStarBinding) error
	DeleteVCSStarBinding(ctx context.Context, projectID string) error
}

package models

import (
	"strings"
	"time"
)

// VCSStar binding checkout sources.
const (
	VCSStarCheckoutVCSStar = "vcsstar"
	VCSStarCheckoutProject = "project"
)

// VCSStarBinding connects a project to a repository of the configured
// VCSStar instance (migration 000075, docs/vcsstar.md).
type VCSStarBinding struct {
	ProjectID            string    `gorm:"primaryKey;type:uuid" json:"project_id"`
	Instance             string    `gorm:"type:text;not null" json:"instance"`
	Org                  string    `gorm:"type:text;not null" json:"org"`
	Repo                 string    `gorm:"type:text;not null" json:"repo"`
	Active               bool      `gorm:"not null" json:"active"`
	Checkout             string    `gorm:"type:text;not null" json:"checkout"`
	ReevaluateOnBaseMove bool      `gorm:"not null" json:"reevaluate_on_base_move"`
	CreatedAt            time.Time `gorm:"autoCreateTime:false;default:timezone('utc', now())" json:"created_at"`
	UpdatedAt            time.Time `gorm:"autoUpdateTime:false;default:timezone('utc', now())" json:"updated_at"`
}

// TableName returns the table of the binding.
func (VCSStarBinding) TableName() string { return "vcsstar_repository_bindings" }

// FullName returns org/repo.
func (b VCSStarBinding) FullName() string { return b.Org + "/" + b.Repo }

// Matches reports whether an event repository is the bound repository. An
// empty instance is the sending instance.
func (b VCSStarBinding) Matches(instance, org, repo string) bool {
	if instance != "" && !strings.EqualFold(instance, b.Instance) {
		return false
	}
	return strings.EqualFold(org, b.Org) && strings.EqualFold(repo, b.Repo)
}

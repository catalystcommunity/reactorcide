package test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/postgres_store"
)

func TestVCSStarBindingStore(t *testing.T) {
	RunTransactionalTest(t, func(ctx context.Context, tx *gorm.DB) {
		ps := postgres_store.PostgresStore
		org := newPrincipalOrg(t, ctx, "vcsstar-binding")
		one := &models.Project{Name: "vs-one", RepoURL: "github.com/acme/vs-one", OrgID: org.OrgID}
		two := &models.Project{Name: "vs-two", RepoURL: "github.com/acme/vs-two", OrgID: org.OrgID}
		require.NoError(t, ps.CreateProject(ctx, one))
		require.NoError(t, ps.CreateProject(ctx, two))

		_, err := ps.GetVCSStarBinding(ctx, one.ProjectID)
		require.ErrorIs(t, err, store.ErrNotFound)

		require.NoError(t, ps.PutVCSStarBinding(ctx, &models.VCSStarBinding{ProjectID: one.ProjectID,
			Instance: "VCSStar.Test", Org: "Acme", Repo: "App", Active: true, ReevaluateOnBaseMove: true}))
		got, err := ps.GetVCSStarBinding(ctx, one.ProjectID)
		require.NoError(t, err)
		require.Equal(t, "vcsstar.test", got.Instance)
		require.Equal(t, "Acme/App", got.FullName())
		require.Equal(t, models.VCSStarCheckoutVCSStar, got.Checkout)
		require.True(t, got.Active)
		require.True(t, got.Matches("", "acme", "app"))
		require.False(t, got.Matches("other.test", "acme", "app"))

		// A second put replaces the binding of the project.
		require.NoError(t, ps.PutVCSStarBinding(ctx, &models.VCSStarBinding{ProjectID: one.ProjectID,
			Instance: "vcsstar.test", Org: "acme", Repo: "app", Active: false, Checkout: models.VCSStarCheckoutProject}))
		got, err = ps.GetVCSStarBinding(ctx, one.ProjectID)
		require.NoError(t, err)
		require.False(t, got.Active)
		require.False(t, got.ReevaluateOnBaseMove)
		require.Equal(t, models.VCSStarCheckoutProject, got.Checkout)

		// The base_moved event source is accepted.
		pr := 7
		event := &models.CIEvent{OrgID: org.OrgID, ProjectID: &one.ProjectID, Source: models.CIEventSourceBaseMoved,
			Provider: "vcsstar", EventType: "pull_request_updated", Repo: "acme/app", PRNumber: &pr,
			CommitSHA: "a000000000000000000000000000000000000001", BaseSHA: "b000000000000000000000000000000000000002",
			SemanticKey: "vcsstar:acme/app:pull_request_updated:feature:a0:7:base_moved:7:b0"}
		_, outcome, err := ps.RecordCIEvent(ctx, event)
		require.NoError(t, err)
		require.Equal(t, store.CIEventCreated, outcome)

		// Deleting the project deletes the binding.
		require.NoError(t, ps.DeleteVCSStarBinding(ctx, one.ProjectID))
		require.ErrorIs(t, ps.DeleteVCSStarBinding(ctx, one.ProjectID), store.ErrNotFound)
		require.NoError(t, ps.PutVCSStarBinding(ctx, &models.VCSStarBinding{ProjectID: one.ProjectID,
			Instance: "vcsstar.test", Org: "acme", Repo: "app", Active: true}))

		// One repository has one project. This is the last statement: the
		// unique violation aborts the test transaction.
		err = ps.PutVCSStarBinding(ctx, &models.VCSStarBinding{ProjectID: two.ProjectID,
			Instance: "vcsstar.test", Org: "ACME", Repo: "app", Active: true})
		require.ErrorIs(t, err, store.ErrConflict)
	})
}

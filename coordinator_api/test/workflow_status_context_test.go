package test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/postgres_store"
)

// A root workflow of a CI event with no status.context posts no status of
// its own. The stored row must keep the empty context: the column default
// ("Reactorcide Jobs") must not replace it.
func TestWorkflowOmittedStatusContextIsKept(t *testing.T) {
	RunTransactionalTest(t, func(ctx context.Context, tx *gorm.DB) {
		ps := postgres_store.PostgresStore
		org := newPrincipalOrg(t, ctx, "wf-status-context")
		project := &models.Project{Name: "wsc-app", RepoURL: "github.com/wsc/app", OrgID: org.OrgID}
		require.NoError(t, ps.CreateProject(ctx, project))

		cases := []struct{ name, context string }{
			{"release", ""},
			{"declared", "Release Build"},
		}
		for _, c := range cases {
			wf := &models.WorkflowInstance{OrgID: org.OrgID, ProjectID: &project.ProjectID, Name: c.name,
				WorkflowSecurityID: c.name, Status: "evaluating", StatusContext: c.context}
			require.NoError(t, ps.CreateWorkflowInstance(ctx, wf))
			stored, err := ps.GetWorkflowInstance(ctx, wf.WorkflowID)
			require.NoError(t, err)
			assert.Equal(t, c.context, stored.StatusContext, c.name)

			trig := &models.WorkflowInstance{OrgID: org.OrgID, ProjectID: &project.ProjectID, Name: c.name + "-trigger",
				WorkflowSecurityID: c.name + "-trigger", Status: "evaluating", StatusContext: c.context, TriggerOperationID: "op-" + c.name}
			require.NoError(t, ps.CreateWorkflowInstanceForTrigger(ctx, trig))
			stored, err = ps.GetWorkflowInstance(ctx, trig.WorkflowID)
			require.NoError(t, err)
			assert.Equal(t, c.context, stored.StatusContext, c.name+" for trigger")
		}
	})
}

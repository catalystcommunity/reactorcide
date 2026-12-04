package test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	rpc "github.com/catalystcommunity/csilgen/transports/go"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/config"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/lease"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/postgres_store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/vcs"
	api "github.com/catalystcommunity/vcsstar/clients/go"
	"github.com/stretchr/testify/require"
)

func checksRetryEvent(t *testing.T, provider vcs.Provider) *models.CIEvent {
	t.Helper()
	owner := createTestUser(t)
	project := createTestProject(t, owner.UserID, "https://example.invalid/"+uniqueName("repo"), false)
	cleanupProjectEvents(t, project.ProjectID)
	ev := newTestCIEvent(project, uniqueName("delivery"), uniqueName("semantic"))
	ev.Provider = string(provider)
	saved, _, err := ciEventStore(t).RecordCIEvent(context.Background(), ev)
	require.NoError(t, err)
	return saved
}

func TestChecksRetryAfterVCSStarTimeout(t *testing.T) {
	ctx := context.Background()
	ev := checksRetryEvent(t, vcs.VCSStar)
	var slow, successes, leaders atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		msg, err := rpc.DecodeRpcRequest(body)
		require.NoError(t, err)
		require.Equal(t, "Statuses/set", msg.Service+"/"+msg.Op)
		post, err := api.DecodeSetStatusRequest(msg.Payload)
		require.NoError(t, err)
		if post.State == "success" {
			if slow.CompareAndSwap(1, 0) {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(20 * time.Second):
				}
			}
			successes.Add(1)
		}
		payload, err := api.EncodeCommitStatus(api.CommitStatus{Context: post.Context, Sha: post.Sha, State: post.State, Reporter: api.Identity{UserId: "ci", Domain: "fixture"}})
		require.NoError(t, err)
		reply, err := rpc.NewRpcResponseOk("CommitStatus", payload).Encode()
		require.NoError(t, err)
		_, _ = w.Write(reply)
	}))
	defer server.Close()
	client, err := vcs.NewVCSStarClient(vcs.Config{BaseURL: server.URL, AllowInsecureTransport: true, Token: "fixture"})
	require.NoError(t, err)
	updater := func() *vcs.JobStatusUpdater {
		u := vcs.NewJobStatusUpdater()
		u.SetStore(store.AppStore)
		u.AddVCSClient(vcs.VCSStar, client)
		return u
	}
	u := updater()
	require.NoError(t, ciEventStore(t).SetCIEventStatus(ctx, ev.EventID, models.CIEventStatusEvaluated))
	wf := &models.WorkflowInstance{UserID: ev.OrgID, OrgID: ev.OrgID, ProjectID: ev.ProjectID, EventID: &ev.EventID, Name: "build", Status: "running", QueueName: "reactorcide-jobs"}
	require.NoError(t, postgres_store.PostgresStore.CreateWorkflowInstance(ctx, wf))
	require.NoError(t, u.PublishEventChecks(ctx, ev.EventID))
	slow.Store(1)
	require.NoError(t, testDB.Model(wf).Update("status", "success").Error)
	require.Error(t, u.PublishEventChecks(ctx, ev.EventID))
	pending, err := ciEventStore(t).GetCIEvent(ctx, ev.EventID)
	require.NoError(t, err)
	require.Equal(t, "pending", pending.ChecksState)
	require.NotNil(t, pending.ChecksPendingSince)
	require.NotNil(t, pending.ChecksNextRetryAt)
	require.Equal(t, 0, pending.ChecksRetries)
	// Start two fresh coordinators on the committed failure. Neither receives
	// a webhook or job transition after the provider recovers.
	runCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	name := uniqueName("checks-retry")
	for range 2 {
		replica := updater()
		manager := lease.NewManager(store.AppStore.(store.LeaseStore))
		wg.Go(func() {
			manager.Run(runCtx, name, func(ctx context.Context) {
				leaders.Add(1)
				replica.RunChecksRetries(ctx)
			})
		})
	}
	require.Eventually(t, func() bool {
		event, err := ciEventStore(t).GetCIEvent(ctx, ev.EventID)
		return err == nil && event.ChecksState == "success" && event.ChecksPendingSince == nil && event.ChecksNextRetryAt == nil && event.ChecksPublishError == ""
	}, 35*time.Second, 100*time.Millisecond)
	require.EqualValues(t, 1, leaders.Load())
	require.EqualValues(t, 1, successes.Load())
}

type unavailableChecksClient struct {
	vcs.Client
	posts int
}

func (c *unavailableChecksClient) UpdateCommitStatus(context.Context, string, vcs.StatusUpdate) error {
	c.posts++
	return errors.New("fixture provider error")
}

func TestChecksRetryStops(t *testing.T) {
	oldLimit := config.EventChecksMaxRetries
	config.EventChecksMaxRetries = 2
	t.Cleanup(func() { config.EventChecksMaxRetries = oldLimit })
	ctx := context.Background()
	for _, reason := range []string{"retry limit reached", "event age limit reached", "superseded"} {
		t.Run(reason, func(t *testing.T) {
			ev := checksRetryEvent(t, vcs.GitHub)
			u := vcs.NewJobStatusUpdater()
			client := &unavailableChecksClient{}
			u.SetStore(store.AppStore)
			u.AddVCSClient(vcs.GitHub, client)
			require.Error(t, u.PublishEventChecks(ctx, ev.EventID))
			forceDue := func() {
				require.NoError(t, testDB.Exec("UPDATE ci_events SET checks_next_retry_at=now() WHERE event_id=?", ev.EventID).Error)
			}
			switch reason {
			case "superseded":
				newer := *ev
				newer.EventID = ""
				newer.DeliveryID = uniqueName("delivery")
				newer.IdempotencyKey = &newer.DeliveryID
				newer.SemanticKey = uniqueName("semantic")
				newer.ReceivedAt = time.Now().UTC()
				_, _, err := ciEventStore(t).RecordCIEvent(ctx, &newer)
				require.NoError(t, err)
			case "event age limit reached":
				require.NoError(t, testDB.Exec("UPDATE ci_events SET received_at=now()-interval '8 days' WHERE event_id=?", ev.EventID).Error)
			case "retry limit reached":
				forceDue()
				require.NoError(t, u.RetryEventChecks(ctx))
				firstRetry, err := ciEventStore(t).GetCIEvent(ctx, ev.EventID)
				require.NoError(t, err)
				require.NotNil(t, firstRetry.ChecksNextRetryAt)
				require.WithinDuration(t, time.Now().Add(30*time.Second), *firstRetry.ChecksNextRetryAt, 3*time.Second)
			}
			forceDue()
			require.NoError(t, u.RetryEventChecks(ctx))
			require.NoError(t, u.RetryEventChecks(ctx))
			stopped, err := ciEventStore(t).GetCIEvent(ctx, ev.EventID)
			require.NoError(t, err)
			require.NotNil(t, stopped.ChecksPendingSince)
			require.Nil(t, stopped.ChecksNextRetryAt)
			require.Contains(t, stopped.ChecksPublishError, reason)
			if reason == "retry limit reached" {
				require.Equal(t, 3, client.posts)
			} else {
				require.Equal(t, 1, client.posts)
			}
		})
	}
}

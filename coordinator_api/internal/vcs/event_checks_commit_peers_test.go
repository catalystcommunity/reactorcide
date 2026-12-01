package vcs

import (
	"context"
	"testing"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
)

// peerChecksStore adds the other events of the commit.
type peerChecksStore struct {
	*fakeChecksStore
	peers []models.CIEvent
}

func (p *peerChecksStore) ListCommitPeerCIEvents(context.Context, string) ([]models.CIEvent, error) {
	return p.peers, nil
}

func newPeerChecksFixture(peers ...models.CIEvent) (*JobStatusUpdater, *fakeChecksStore, *recordingClient) {
	updater, fake, client := newChecksFixture()
	updater.SetStore(&peerChecksStore{fakeChecksStore: fake, peers: peers})
	fake.jobs["eval-job"].Status = "completed"
	return updater, fake, client
}

func failedReleasePeer() models.CIEvent {
	pr := 67
	return models.CIEvent{EventID: "merge-event", EventType: "pull_request_merged", PRNumber: &pr, CommitSHA: "abc123",
		ChecksState: string(StatusFailure), ChecksDescription: "1 workflow failed",
		ChecksTargetURL: "https://ci.example/app/workflows/release"}
}

// A push and a merged pull request build the same commit. A successful push
// must not hide the failed release: the commit status shows the failure and
// links to the release. The push event keeps its own success.
func TestPublishEventChecksSuccessDoesNotHideFailedPeer(t *testing.T) {
	updater, fake, client := newPeerChecksFixture(failedReleasePeer())
	fake.workflows = []models.WorkflowInstance{{WorkflowID: "wf-push", Name: "main", Status: "success"}}
	if err := updater.PublishEventChecks(context.Background(), testEventID); err != nil {
		t.Fatal(err)
	}
	got := client.last()
	if got.State != StatusFailure || got.TargetURL != "https://ci.example/app/workflows/release" ||
		got.Description != "merge of pull request #67: 1 workflow failed" || got.Context != models.CIEventChecksContext {
		t.Fatalf("the commit status must show the failed release: %+v", got)
	}
	if fake.event.ChecksState != string(StatusSuccess) || fake.event.ChecksTargetURL != "https://ci.example/app/workflows/wf-push" {
		t.Fatalf("the push event keeps its own result: %+v", fake.event)
	}
}

// The event's own failure is posted when the other event passed.
func TestPublishEventChecksFailureWinsOverPassingPeer(t *testing.T) {
	peer := failedReleasePeer()
	peer.ChecksState, peer.ChecksDescription = string(StatusSuccess), "1 workflow passed"
	updater, fake, client := newPeerChecksFixture(peer)
	fake.workflows = []models.WorkflowInstance{{WorkflowID: "wf-push", Name: "main", Status: "failed"}}
	if err := updater.PublishEventChecks(context.Background(), testEventID); err != nil {
		t.Fatal(err)
	}
	got := client.last()
	if got.State != StatusFailure || got.TargetURL != "https://ci.example/app/workflows/wf-push" {
		t.Fatalf("the event's own failure must be posted: %+v", got)
	}
}

// A peer that has not published yet does not change the status.
func TestPublishEventChecksIgnoresUnpublishedPeer(t *testing.T) {
	peer := failedReleasePeer()
	peer.ChecksState, peer.ChecksDescription, peer.ChecksTargetURL = "", "", ""
	updater, fake, client := newPeerChecksFixture(peer)
	fake.workflows = []models.WorkflowInstance{{WorkflowID: "wf-push", Name: "main", Status: "success"}}
	if err := updater.PublishEventChecks(context.Background(), testEventID); err != nil {
		t.Fatal(err)
	}
	if got := client.last(); got.State != StatusSuccess {
		t.Fatalf("an unpublished peer must not change the status: %+v", got)
	}
}

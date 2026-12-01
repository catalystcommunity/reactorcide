package worker

import (
	"context"
	"testing"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
)

// trustedMergeParent is the eval of a merged pull request whose trusted CI is
// the merged tree, with an actor that no head-CI rule accepts.
func trustedMergeParent(t *testing.T, ciRepository, ciSHA, sourceURL, sourceSHA string) *models.Job {
	t.Helper()
	parent := prEvalParent(t, []byte(mixedTrustPolicy))
	parent.CIRepository, parent.CISHA = ciRepository, ciSHA
	parent.CISourceURL, parent.CISourceRef = &ciRepository, &ciSHA
	parent.SourceURL, parent.SourceRef = &sourceURL, &sourceSHA
	parent.JobEnvVars["REACTORCIDE_EVENT_TYPE"] = "pull_request_merged"
	parent.JobEnvVars["REACTORCIDE_ACTOR_SUBJECTS"] = `[]`
	delete(parent.JobEnvVars, "REACTORCIDE_IS_FORK_PR")
	return parent
}

const mergedSHA = "4549750d56060dae5009f11413b985d2e0d84e42"

// A merge that changes CI definitions: the trusted CI is the merged tree, so
// the head candidates propose no change. No path is refused, and the base
// definition runs with the default profile.
func TestSelectPolicyCandidates_TrustedMergeHasNoPolicyFailure(t *testing.T) {
	parent := trustedMergeParent(t, "https://vcs.test/acme/app.git", mergedSHA, "https://VCS.test/acme/app/", mergedSHA)
	selected, decisions, notes, err := newMixedTrustProcessor().selectPolicyCandidates(context.Background(), parent,
		mixedTrustCandidates(), []string{".reactorcide/workflows/pr.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	if len(decisions) != 0 {
		t.Fatalf("a merged tree proposes no CI change, so nothing is decided: %+v", decisions)
	}
	if len(selected) != 1 || selected[0].CIOrigin != "base" || selected[0].ExecutionProfile != "standard" ||
		selected[0].CISHA != mergedSHA || selected[0].CIRepository != parent.CIRepository {
		t.Fatalf("the trusted merged tree must run as base CI with the default profile: %+v", selected)
	}
	if note := notes["csilgen-pr"]; note.CIOrigin != "base" {
		t.Fatalf("unexpected note %+v", note)
	}
	selected[0].TriggerType = "runnerlib_eval"
	if err := newMixedTrustProcessor().validateWorkflowAuthority(context.Background(), parent, &selected[0], nil); err != nil {
		t.Fatalf("the base workflow must pass authority validation: %v", err)
	}
}

// The same commit ID in another repository is not the trusted CI: the
// change still needs an authority.
func TestSelectPolicyCandidates_SameSHAOtherRepositoryIsAHead(t *testing.T) {
	parent := trustedMergeParent(t, "https://vcs.test/acme/app.git", mergedSHA, "https://vcs.test/fork/app.git", mergedSHA)
	_, refused, _, err := newMixedTrustProcessor().selectPolicyCandidatesRefused(context.Background(), parent,
		mixedTrustCandidates(), []string{".reactorcide/workflows/pr.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	if len(refused) != 1 || refused[0].WorkflowID != "csilgen-pr" {
		t.Fatalf("a head in another repository must still be decided by policy: %+v", refused)
	}
}

// A pull request head with unapproved CI changes is still refused.
func TestSelectPolicyCandidates_UnapprovedPRHeadStillRefused(t *testing.T) {
	parent := trustedMergeParent(t, "https://vcs.test/acme/app.git", "base-sha", "https://vcs.test/acme/app.git", "head-sha")
	parent.JobEnvVars["REACTORCIDE_EVENT_TYPE"] = "pull_request_updated"
	_, refused, _, err := newMixedTrustProcessor().selectPolicyCandidatesRefused(context.Background(), parent,
		mixedTrustCandidates(), []string{".reactorcide/workflows/pr.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	if len(refused) != 1 {
		t.Fatalf("an unapproved head CI change must be refused: %+v", refused)
	}
}

func TestNoCandidatePathDecisionsChecksRepositoryIdentity(t *testing.T) {
	paths := []string{".reactorcide/jobs/release.yaml"}
	same := trustedMergeParent(t, "https://vcs.test/acme/app.git", mergedSHA, "https://vcs.test/acme/app", mergedSHA)
	if decisions := noCandidatePathDecisions(same, paths); len(decisions) != 0 {
		t.Fatalf("the event's own revision has nothing to decide: %+v", decisions)
	}
	other := trustedMergeParent(t, "https://vcs.test/acme/app.git", mergedSHA, "https://vcs.test/fork/app.git", mergedSHA)
	if decisions := noCandidatePathDecisions(other, paths); len(decisions) != 1 {
		t.Fatalf("the same SHA in another repository must be decided: %+v", decisions)
	}
}

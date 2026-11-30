package handlers

import (
	"fmt"
	"strings"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/characteristics"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/config"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/vcs"
)

// BuildEvalJob constructs an eval job from a project and webhook event.
// The eval job runs runnerlib eval to determine which CI jobs should be triggered.
//
// Code source vs CI source: the code under test (SourceURL/SourceRef) may live
// on a fork for cross-repository PRs; the CI definitions (CISourceURL/
// CISourceRef) must always come from a trusted location — the project's
// configured DefaultCISource, or the upstream repository's base ref. Fork
// content is NEVER used as a CI source: a malicious PR could otherwise ship
// .reactorcide/jobs/*.yaml that would be executed by the eval job.
func BuildEvalJob(project *models.Project, event *vcs.WebhookEvent) *models.Job {
	sourceType := models.SourceTypeGit

	// Code source URL: for open fork PRs, points at the fork; otherwise
	// upstream. A merged PR runs from the revision that now belongs to the
	// upstream target branch.
	// Existing job YAMLs that do `git clone $REACTORCIDE_SOURCE_URL` keep
	// working unchanged for fork PRs because SOURCE_URL now resolves to the
	// repo where the branch actually lives.
	upstreamURL := event.Repository.CloneURL
	sourceURL := upstreamURL
	headURL := upstreamURL
	isForkPR := false
	if event.PullRequest != nil && event.PullRequest.HeadRepository != nil {
		headURL = event.PullRequest.HeadRepository.CloneURL
		if headURL == "" {
			// A fork with no known repository (a deleted fork, or a
			// provider that does not name it). The pull request head commit
			// is still in the base repository. The job is still a fork job.
			headURL = upstreamURL
		}
		if event.GenericEvent != vcs.EventPullRequestMerged {
			sourceURL = headURL
		}
		isForkPR = true
	}

	// Determine source ref, branch, and job name based on event type
	var sourceRef, branch, jobName string
	envVars := models.JSONB{
		"REACTORCIDE_CI":         "true",
		"REACTORCIDE_PROVIDER":   string(event.Provider),
		"REACTORCIDE_EVENT_TYPE": string(event.GenericEvent),
		"REACTORCIDE_JOB_KIND":   "eval",
		"REACTORCIDE_REPO":       event.Repository.FullName,
		"REACTORCIDE_SOURCE_URL": sourceURL,
		"REACTORCIDE_HEAD_ACTOR": event.SenderLogin,
	}
	checkoutMode := project.CheckoutMode
	if checkoutMode == "" {
		checkoutMode = config.CheckoutMode
	}
	if !models.IsValidCheckoutMode(checkoutMode, false) {
		checkoutMode = models.CheckoutModeIsolated
	}
	envVars["REACTORCIDE_CHECKOUT_MODE"] = checkoutMode
	if event.Coordinator != nil && event.Coordinator.Source == models.CIEventSourceManual {
		// A manual run on a ref. With a workflow ref the eval runs only
		// that workflow, as for a schedule fire.
		envVars["REACTORCIDE_EVENT_SOURCE"] = models.CIEventSourceManual
		if event.Coordinator.WorkflowRef != "" {
			envVars[envWorkflowRef] = event.Coordinator.WorkflowRef
		}
	}

	if event.PullRequest != nil {
		pr := event.PullRequest
		headRepository := event.Repository.FullName
		if pr.HeadRepository != nil && pr.HeadRepository.FullName != "" {
			headRepository = pr.HeadRepository.FullName
		}
		sourceRef = prBuildSHA(event)
		branch = pr.BaseRef
		jobName = fmt.Sprintf("Eval event pull_request #%d %s on %s", pr.Number, actionLabel(event.GenericEvent), event.Repository.FullName)

		envVars["REACTORCIDE_SHA"] = sourceRef
		envVars["REACTORCIDE_BRANCH"] = pr.BaseRef
		envVars["REACTORCIDE_PR_NUMBER"] = fmt.Sprintf("%d", pr.Number)
		envVars["REACTORCIDE_PR_REF"] = pr.HeadRef
		envVars["REACTORCIDE_PR_BASE_REF"] = pr.BaseRef
		envVars["REACTORCIDE_DIFF_BASE"] = pr.BaseSHA

		// Explicit head/base URL pair lets job authors set up both remotes
		// (e.g. for `git log base..head`) without overloading SOURCE_URL.
		envVars["REACTORCIDE_HEAD_URL"] = headURL
		envVars["REACTORCIDE_HEAD_REF"] = pr.HeadRef
		envVars["REACTORCIDE_HEAD_REPOSITORY"] = headRepository
		envVars["REACTORCIDE_BASE_URL"] = upstreamURL
		envVars["REACTORCIDE_BASE_REF"] = pr.BaseRef
		if isForkPR {
			envVars["REACTORCIDE_IS_FORK_PR"] = "true"
		}
	} else if event.Push != nil {
		push := event.Push
		sourceRef = push.After
		branch = extractBranchOrTag(push.Ref)
		kind := "push"
		if event.GenericEvent == vcs.EventTagCreated {
			kind = "tag"
		}
		jobName = fmt.Sprintf("Eval event %s %s (%.7s) on %s", kind, branch, push.After, event.Repository.FullName)

		envVars["REACTORCIDE_SHA"] = push.After
		envVars["REACTORCIDE_BRANCH"] = branch
		// The push's changed files are the commits between before and after.
		if isRealCommit(push.Before) {
			envVars["REACTORCIDE_DIFF_BASE"] = push.Before
		}
	}

	// CI source: trusted repo with job definitions
	var ciSourceType *models.SourceType
	var ciSourceURL *string
	var ciSourceRef *string
	if project.DefaultCISourceURL != "" {
		st := project.DefaultCISourceType
		if st == "" {
			st = models.SourceTypeGit
		}
		ciSourceType = &st
		ciSourceURL = &project.DefaultCISourceURL
		if project.DefaultCISourceRef != "" {
			ciSourceRef = &project.DefaultCISourceRef
		}
		envVars["REACTORCIDE_CI_SOURCE_URL"] = project.DefaultCISourceURL
		envVars["REACTORCIDE_CI_SOURCE_REF"] = project.DefaultCISourceRef
	} else {
		// Same-repo mode uses the upstream repository for job definitions.
		// Open and updated PRs use the base SHA, so untrusted PR content cannot
		// change the CI definition. Merged PRs use the revision that is now on
		// the target branch.
		//
		// Push events go through CI policy like PRs: the trusted base is the
		// push's `before` commit (a new branch uses the default branch), and
		// the pushed commit is head-CI candidate data that the coordinator
		// policy must allow before it runs. A push to the default branch and
		// a tag are trusted and run their own CI. See pushCIBaseRef.
		st := models.SourceTypeGit
		ciSourceType = &st
		ciSourceURL = &upstreamURL
		var ciRef string
		if event.GenericEvent == vcs.EventPullRequestMerged {
			ciRef = sourceRef
		} else if event.PullRequest != nil {
			ciRef = event.PullRequest.BaseSHA
		} else {
			ciRef = pushCIBaseRef(event, sourceRef)
			if ciRef != sourceRef {
				// Runnerlib prepares the base and head CI checkouts separately,
				// as it does for a PR, and reports head candidates for policy.
				envVars["REACTORCIDE_EVAL_DUAL_CI"] = "true"
				envVars["REACTORCIDE_HEAD_URL"] = upstreamURL
				envVars["REACTORCIDE_HEAD_REPOSITORY"] = event.Repository.FullName
			}
		}
		ciSourceRef = &ciRef
		envVars["REACTORCIDE_CI_SOURCE_URL"] = upstreamURL
		envVars["REACTORCIDE_CI_SOURCE_REF"] = ciRef
	}

	// Determine job command
	jobCommand := project.DefaultJobCommand
	if jobCommand == "" {
		jobCommand = "runnerlib eval --event-type $REACTORCIDE_EVENT_TYPE --branch $REACTORCIDE_BRANCH"
	}

	// The eval priority before lanes. priority.Assign replaces it on every
	// submit path with the eval lanes (eval-pr 10, eval 5; docs/priority.md),
	// and does not read it as a request. It stays for a path with no store.
	priority := 5
	if event.PullRequest != nil {
		priority = 10
	}

	// Eval jobs carry no per-job characteristics block (they're
	// system-generated, not parsed from a job spec), so they resolve to the
	// default {"os":"linux"} queue. ParseJobCharacteristics(nil) never
	// errors -- a nil raw map has nothing to fail validation -- so the error
	// is safe to discard here.
	chars, _ := characteristics.ParseJobCharacteristics(nil)

	job := &models.Job{
		OrgID:            project.OwnershipOrgID(),
		ProjectID:        &project.ProjectID,
		Name:             jobName,
		Description:      fmt.Sprintf("Eval job for %s event on %s", event.GenericEvent, event.Repository.FullName),
		SourceURL:        &sourceURL,
		SourceRef:        &sourceRef,
		SourceType:       &sourceType,
		CISourceType:     ciSourceType,
		CISourceURL:      ciSourceURL,
		CISourceRef:      ciSourceRef,
		JobCommand:       jobCommand,
		RunnerImage:      project.DefaultRunnerImage,
		JobEnvVars:       envVars,
		Priority:         priority,
		QueueName:        project.DefaultQueueName,
		WorkerClass:      "default",
		ExecutionProfile: "standard",
		CIOrigin:         "base",
		Characteristics:  chars,
	}
	if ciSourceURL != nil {
		job.CIRepository = *ciSourceURL
	}
	if ciSourceRef != nil {
		job.CISHA = *ciSourceRef
	}
	if project.UserID != nil {
		job.UserID = *project.UserID
	}

	if project.DefaultTimeoutSeconds > 0 {
		job.TimeoutSeconds = project.DefaultTimeoutSeconds
	}

	return job
}

// useEventCIWithoutPolicy makes an eval of a project with NO stored CI policy
// run CI without any gate: the project's configured CI source when one is
// set (BuildEvalJob already chose it), else the event's own commit, so that
// everyone can develop CI changes on a branch or in a pull request.
//
// A fork pull request still uses the trusted base: fork content is never the
// CI source (AGENTS.md). A merged pull request already uses the merge commit.
func useEventCIWithoutPolicy(job *models.Job, project *models.Project, event *vcs.WebhookEvent) {
	if project.DefaultCISourceURL != "" {
		return
	}
	var ref string
	switch {
	case event.GenericEvent == vcs.EventPullRequestMerged:
		return
	case event.PullRequest != nil:
		if job.JobEnvVars["REACTORCIDE_IS_FORK_PR"] == "true" {
			return
		}
		ref = event.PullRequest.HeadSHA
	case event.Push != nil:
		ref = event.Push.After
		// No base/head comparison: there is no policy to decide between them.
		delete(job.JobEnvVars, "REACTORCIDE_EVAL_DUAL_CI")
		delete(job.JobEnvVars, "REACTORCIDE_HEAD_URL")
		delete(job.JobEnvVars, "REACTORCIDE_HEAD_REPOSITORY")
	default:
		return
	}
	if ref == "" {
		return
	}
	job.CISourceRef = &ref
	job.CISHA = ref
	job.JobEnvVars["REACTORCIDE_CI_SOURCE_REF"] = ref
}

// pushCIBaseRef returns the trusted CI revision for a push: the commit the
// branch pointed at before the push. A new branch has no previous commit, so
// it uses the repository's default branch. With neither, it returns the
// pushed commit (the pre-policy behavior), because there is no other revision
// to trust.
//
// A push to the default branch and a tag are trusted content: they arrive
// through a merged pull request (or a maintainer with push access), and the
// default branch is the trusted base of every later run. They use the pushed
// commit, so the policy has nothing to refuse.
func pushCIBaseRef(event *vcs.WebhookEvent, pushed string) string {
	if event.Push == nil || trustedPushRef(event) {
		return pushed
	}
	if isRealCommit(event.Push.Before) {
		return event.Push.Before
	}
	if branch := strings.TrimSpace(event.Repository.DefaultBranch); branch != "" {
		return branch
	}
	return pushed
}

// trustedPushRef reports whether a push is to the default branch or is a tag.
func trustedPushRef(event *vcs.WebhookEvent) bool {
	if event.Push == nil {
		return false
	}
	if event.GenericEvent == vcs.EventTagCreated || strings.HasPrefix(event.Push.Ref, "refs/tags/") {
		return true
	}
	branch := strings.TrimSpace(event.Repository.DefaultBranch)
	return branch != "" && event.Push.Ref == "refs/heads/"+branch
}

// isRealCommit reports whether a push's before/after value names a commit.
// Providers send all zeros for "no commit" (a created or deleted ref).
func isRealCommit(sha string) bool {
	sha = strings.TrimSpace(sha)
	return sha != "" && strings.Trim(sha, "0") != ""
}

// actionLabel returns a human-readable label for the generic event type.
func actionLabel(eventType vcs.EventType) string {
	switch eventType {
	case vcs.EventPullRequestOpened:
		return "opened"
	case vcs.EventPullRequestUpdated:
		return "updated"
	case vcs.EventPullRequestMerged:
		return "merged"
	case vcs.EventPullRequestClosed:
		return "closed"
	default:
		return string(eventType)
	}
}

// extractBranchOrTag extracts the branch or tag name from a git ref.
func extractBranchOrTag(ref string) string {
	if strings.HasPrefix(ref, "refs/heads/") {
		return strings.TrimPrefix(ref, "refs/heads/")
	}
	if strings.HasPrefix(ref, "refs/tags/") {
		return strings.TrimPrefix(ref, "refs/tags/")
	}
	return ref
}

// prBuildSHA gives the commit that an evaluation of a pull request event
// builds and reports on: the merged commit for a merge, otherwise the head.
func prBuildSHA(event *vcs.WebhookEvent) string {
	pr := event.PullRequest
	if event.GenericEvent == vcs.EventPullRequestMerged && pr.MergeSHA != "" {
		return pr.MergeSHA
	}
	return pr.HeadSHA
}

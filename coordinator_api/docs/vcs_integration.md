# VCS Provider Integration

This document describes the coordinator VCS adapter boundary. Operators must
use [Connect a VCS Repository](../../docs/vcs-setup.md).

## Provider Status

GitHub is operational.

The GitLab client can validate and parse webhooks and can call provider APIs.
It does not set `WebhookEvent.GenericEvent`. The webhook handler treats the
event as unknown and does not create a job. GitLab also does not populate
cross-project head repository data.

The coordinator registers provider clients only when
`REACTORCIDE_VCS_ENABLED=true`.

Registered webhook routes are:

```text
POST /api/v1/webhooks/github
POST /api/v1/webhooks/github-app
POST /api/v1/webhooks/gitlab
POST /api/v1/webhooks/vcsstar/<project_id>
```

`/api/v1/webhooks/github-app` is the one route for all GitHub Apps. The App
ID is in the delivery headers. `/api/v1/webhooks/github` also accepts App
deliveries. See [GitHub Apps](../../docs/github-app.md).

The routes do not use API-token authentication. Provider webhook validation is
mandatory.

## Generic Events

Provider adapters map payloads to:

- `push`
- `pull_request_opened`
- `pull_request_updated`
- `pull_request_merged`
- `pull_request_closed`
- `tag_created`
- `ping`

Unknown events return success and do not create work. All current GitLab push
and merge-request events have this result because normalization is incomplete.

### Draft pull requests

For VcsStar, the coordinator reads the optional `draft` field from
`PullRequests/get`. If the field is absent, the coordinator treats the pull
request as ready. GitHub supplies the draft flag in the webhook. Both providers
use the effective project setting for draft pull requests.

A VcsStar `pr_ready_for_review` event has action `ready_for_review` and event
type `pull_request_updated`. The new evaluation can replace the pending
draft check on the same commit. The `pr_converted_to_draft`, label,
assignment, and review-request events start no CI.
See [Draft Pull Requests](../../docs/events-and-schedules.md#draft-pull-requests).

## Client Interface

A provider `Client` implements:

- `ParseWebhook`
- `ValidateWebhook`
- `UpdateCommitStatus`
- `UpdatePRComment`
- `UpsertPRCommentByMarker`
- `GetPRInfo`
- `GetProvider`

The common structures are in `internal/vcs/interface.go`.

## Webhook Processing

The handler:

1. Selects the provider client.
2. Reads the request body.
3. Returns a ping response when applicable.
4. Extracts and normalizes the repository URL.
5. Finds the project.
6. Resolves webhook-secret candidates.
7. Validates the request.
8. Parses the provider payload.
9. Refuses the event with HTTP 429 when the project is over its webhook rate
   limit. The coordinator records the event as `rate_limited`.
10. Filters the event by project event and target branch.
11. Creates an eval job.

Webhook secret candidates include active rotation entries, project
references, organization references, and deployment fallback values. Project
configuration uses `path:key` references. It does not contain values.

## Fork Pull Requests

An adapter must distinguish the base repository from the head repository.
Set `PullRequestInfo.HeadRepository` when the head branch is in a fork.

The handler then uses:

- Fork URL and head SHA for application source.
- Base repository URL and trusted base SHA for open or updated pull requests.
- Base repository URL and trusted target revision for merged pull requests.

Tests must cover a fork whose branch name does not exist in the base
repository.

## Status and Comments

The status updater uses project credentials when available. It falls back to
organization or deployment credentials.

A root workflow of a CI event posts no commit status of its own. The
`Reactorcide Checks` status of the event includes it. The workflow posts an
extra status only when its definition sets `status.context`. A workflow with
no CI event uses the `Reactorcide Jobs` context when it sets no context. An
advisory or quarantined workflow posts no status (see
[Required Set](../../docs/required-set.md)). Report mode `silent` posts no
status (see [Reporting and Ownership](../../docs/reporting-and-ownership.md)).
See [Events, Checks, and Schedules](../../docs/events-and-schedules.md).

Pull-request workflow and policy entries use one shared report with the
stable `<!-- reactorcide:report:v1 -->` marker.

## Add a Provider

1. Add the provider constant to `internal/vcs/interface.go`.
2. Add a provider file under `internal/vcs/`.
3. Implement the complete `Client` interface.
4. Add event translation tests.
5. Add signature or token validation tests.
6. Add push, tag, pull-request, and fork payload tests.
7. Add status and comment tests with an HTTP test server.
8. Add URL normalization cases.
9. Register the provider in `NewClient`.
10. Register it in `Manager.initializeClients`.
11. Add the webhook route and handler method.
12. Add the provider to secret-reference lookup.
13. Update operator documentation.

Do not log payload credentials, webhook secrets, or API tokens. Do not pass a
VCS system credential to a normal job environment.

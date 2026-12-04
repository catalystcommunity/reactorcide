# VCSStar

[VCSStar](https://github.com/catalystcommunity/vcsstar) is a VCS platform
that can mirror a GitHub repository. Reactorcide connects to one VCSStar
instance. It receives the signed webhooks of VCSStar and reports commit
statuses to VCSStar through CSIL-RPC. VCSStar mirrors the statuses to GitHub.

## How It Works

- **One instance.** The coordinator connects to the instance at
  `REACTORCIDE_VCS_VCSSTAR_URL`.
- **A binding for each project.** A binding connects a project to one
  VCSStar repository (`org/name`). The project keeps its repository URL, its
  CI policy, its grants and its secrets.
- **A webhook URL for each project.** VCSStar sends events to
  `/api/v1/webhooks/vcsstar/<project_id>`. The coordinator accepts only
  events for the bound repository.
- **A service account.** Reactorcide calls VCSStar with the API token of a
  VCSStar service account. That account is the reporter of the statuses. It
  is not a person, so a status does not show your name.
- **One event source.** While the binding is active, VCSStar is the event
  source of the project. The coordinator ignores pull request, push, comment
  and review deliveries of the GitHub repository of the project. VCSStar
  mirrors those changes and sends its own event, so a change starts one
  evaluation.

## Set Up

### 1. Configure the Coordinator

| Variable | Use |
| --- | --- |
| `REACTORCIDE_VCS_VCSSTAR_URL` | The public URL of the instance, for example `https://vcsstar.example.com`. Without it, the VCSStar routes answer `503`. |
| `REACTORCIDE_VCS_VCSSTAR_TOKEN` | Optional. The API token of the service account, for projects that have no VCSStar credential of their own. |
| `REACTORCIDE_VCS_VCSSTAR_SECRET` | Optional. The webhook secret for projects that have no VCSStar webhook secret of their own. |

`REACTORCIDE_VCS_ENABLED` must be `true`. Prefer project secrets to the
global token and secret.

With the Helm chart, set `vcs.vcsstarURL`. The `jobs/deploy-to-k8s.yaml` job
sets it from `REACTORCIDE_VCS_VCSSTAR_URL`.

### 2. Make the Service Account on VCSStar

Make a service account in the organization of the repository, and give it
the `write` role on the repository. VCSStar requires `write` for
`Statuses set`. Reads need no scope. Give its token only these scopes:

| Scope | Use |
| --- | --- |
| `statuses:write` | Always. The statuses. |
| `pr:write` | Only when Reactorcide writes pull request comments (report mode `full`, and the replies to `/reactorcide` commands). VCSStar has no narrower scope for comments, and `pr:write` also lets the token open, close and reopen pull requests. With report mode `statuses_only` ([Reporting and Ownership](./reporting-and-ownership.md)), leave it out. |

```bash
vcsstar api ServiceAccounts create --set org=example --set name=reactorcide
vcsstar api Repos set-grant --set 'repo={"org":"example","name":"app"}' \
  --set 'grant={"grantee_kind":"identity","grantee":"<user_id>@svc.<host>","role":"write"}'
```

`ServiceAccounts create` returns the identity of the account
(`<user_id>@svc.<host>`). The token secret is in the `create-token` response
only. Send it to the Reactorcide secrets store in the same pipe, so that it
does not show in the terminal:

```bash
vcsstar api ServiceAccounts create-token --set org=example --set name=reactorcide \
  --set token_name=reactorcide-coordinator --set 'scopes=["statuses:write","pr:write"]' \
  | jq -r .secret | reactorcide secrets set --stdin vcs/example/app vcsstar_token
```

### 3. Give the Project Its Credentials

Make a webhook secret and store it, for example at
`webhooks/example/app:vcsstar_secret`. Then update the project. The two maps
replace the stored maps, so include every provider of the project:

```yaml
# app-vcsstar.yaml
vcs_token_secrets:
  github: "vcs/example/app:api_token"
  vcsstar: "vcs/example/app:vcsstar_token"
webhook_secrets:
  github: "webhooks/example/app:secret"
  vcsstar: "webhooks/example/app:vcsstar_secret"
```

```bash
reactorcide projects update <project-id> --file app-vcsstar.yaml
```

### 4. Bind the Project

```bash
reactorcide projects vcsstar set <project-id> --repository example/app --inactive
```

The response shows the webhook URL of the project. Options:

- `--inactive`: the coordinator checks the signature and the repository of
  each delivery, then answers `ignored`. It records nothing and starts
  nothing. The GitHub webhook stays the event source. Use it while you set
  up the VCSStar webhook.
- `--checkout project`: jobs clone the repository URL of the project (the
  GitHub mirror) in place of VCSStar. A fork head is always cloned from
  VCSStar, because a VCSStar fork is not on GitHub.
- `--no-base-move-reevaluation`: see [Base Moves](#base-moves).

`reactorcide projects vcsstar get <project-id>` shows the binding.
`reactorcide projects vcsstar delete <project-id>` removes it.

The REST API is `GET`, `PUT` and `DELETE` on
`/api/v1/projects/<project-id>/vcsstar`. `PUT` takes
`{"repository": "org/name", "active": true, "checkout": "vcsstar",
"reevaluate_on_base_move": true}`. A read needs `projects:read`. A change
needs `projects:manage` in the organization of the project, or a user who
owns the project. The admin token can do both.

### 5. Make the Webhook on VCSStar

Make an HTTPS endpoint with the JSON content type and the webhook secret of
step 3. The `hooks:manage` scope is necessary. Send at least these kinds:

```bash
vcsstar api Hooks create-endpoint --set org=example --set repo=app --set kind=https \
  --set url=https://reactorcide.example.com/api/v1/webhooks/vcsstar/<project-id> \
  --set content_type=json \
  --set 'event_filter=["push","tag_create","pr_opened","pr_reopened","pr_head_moved","pr_retargeted","pr_ready_for_review","pr_merged","pr_closed","pr_comment","pr_review"]' \
  --set "secret=$(reactorcide secrets get webhooks/example/app vcsstar_secret)"
```

The command substitution gives the secret to `vcsstar` and does not print
it.

Then make the binding active. From then on, deliveries of the GitHub
repository of the project start nothing:

```bash
reactorcide projects vcsstar set <project-id> --repository example/app
```

### 6. Require the Checks on VCSStar

Set the branch protection of the default branch:

- `required_checks`: `Reactorcide Checks` and the contexts of your
  workflows (for example `Reactorcide Jobs`).
- `required_check_reporters`: the identity of the service account. VCSStar
  trusts a status only from a listed reporter. With an empty list, no
  status satisfies a required check.
- `require_base_approval`: `true`. VCSStar then also requires that the
  status names the current base revision.

## Events

| VCSStar kind | Reactorcide event | Notes |
| --- | --- | --- |
| `pr_opened`, `pr_reopened` | `pull_request_opened` | |
| `pr_ready_for_review` | `pull_request_updated` | CI can run on the same head after a skipped draft. |
| `pr_head_moved` | `pull_request_updated` | |
| `pr_retargeted` | `pull_request_updated` | The base changed, so the old result is not valid. |
| `pr_merged` | `pull_request_merged` | The merged commit comes from `PullRequests get`. A merge without a merged commit is refused, and VCSStar retries it. |
| `pr_closed` | `pull_request_closed` | |
| `push` to `refs/heads/*` | `push` | Also starts [base moves](#base-moves). |
| `tag_create`, `push` to `refs/tags/*` | `tag_created` | |
| `pr_comment` | A `/reactorcide` command | The comment is read with `PullRequests list-comments`. |
| `pr_review` | An accept or a revoke | The review is read with `PullRequests list-reviews`. |
| `status_set` and every other kind | Nothing | |

If an existing webhook filters event kinds, add `pr_ready_for_review` to its filter. Keep its other subscribed kinds.

The project filters (`target_branches`, `allowed_event_types`) apply as for
GitHub.

VCSStar names the head and base branch of a pull request with the full ref
(`refs/heads/main`). Reactorcide changes them to the short branch name
(`main`), as GitHub gives them. So `target_branches`, the workflow branch
filters and `REACTORCIDE_BRANCH` use the same names for both providers. The
job checks out the revision, not the branch. A push ref stays full
(`refs/heads/main`), as on GitHub.

For a pull request event, the coordinator reads the pull request with
`PullRequests get`. It uses the head repository, the refs and the revisions
of that response. When the head is not the head that the signed event names,
the event is superseded: the coordinator answers `ignored` and the newer
event evaluates the new head. For a fork, the fork is the source of the
application code. The trusted CI definitions come from the base, as for a
GitHub fork.

## Delivery Checks

The coordinator checks a delivery in this order. It calls VCSStar and records
an event only after all checks pass.

1. The project of the URL has a binding.
2. `X-Vcsstar-Signature-256` is the HMAC-SHA256 of the raw body with the
   webhook secret of the project. A bad signature gets `401`.
3. `X-Vcsstar-Event` is the kind in the signed body. A difference gets
   `400`.
4. The repository and the lane of the event are the bound repository, on
   the configured instance. Another repository gets `200` with
   `{"status":"ignored"}`, so VCSStar does not retry it.

`X-Vcsstar-Delivery` is recorded as the delivery ID of the event.

## Replays and Echoes

- **Replay.** The idempotency key of an event is
  `vcsstar:<instance>:<lane>:<seq>`. A retry, a redelivery from the VCSStar
  UI, and a delivery to a second endpoint have the same key, so they start
  no second evaluation.
- **Mirror echo.** While the binding is active, a GitHub delivery of the
  project gets `200` with `{"status":"ignored"}`. Team events of GitHub still
  sync groups.

## Statuses

Reactorcide reports to VCSStar with `Statuses set`, as the service account.
Each status has the pull request head, the base revision that the
evaluation tested (`base_sha`), the state, and the run link. A push has no
tested base, so its statuses have no `base_sha`.

States use the GitHub mapping: a running job is `pending`, and a cancelled
job is `error`.

A late result cannot replace a newer one. The newest event of a commit owns
its `Reactorcide Checks` status, and the status is computed and posted under
a lock on that event.

VCSStar mirrors each status to GitHub. Reactorcide does not write to GitHub
for a project whose binding is active.

## Base Moves

VCSStar moves the base revision of an open pull request when its base branch
gets a push. It sends no pull request event. A result for the old base then
does not satisfy `require_base_approval`.

When `reevaluate_on_base_move` is on (the default), a push to a branch
starts a new evaluation of each open pull request into that branch, at most
50. The event source is `base_moved`. The evaluation tests the new base. Its
admission actor is the earlier actor of the head, not the person who pushed
the base. The pusher is recorded as the starter.

The coordinator also evaluates required reviews against the changed files for
the new base. It posts `Reactorcide Reviews` with the head SHA and the base
SHA of that evaluation. An acceptance still applies to the same head. A new
head needs a new acceptance if a required review applies.

### Difference from GitHub

GitHub's strict rule ("Require branches to be up to date") requires that the
head contains the base. The author must merge or rebase. VCSStar with
`require_base_approval` requires a passing result for the current base, so
Reactorcide tests the head with the new base and no author action is
necessary. A pull request that is behind its base can merge on VCSStar when
that result passes.

## Release Jobs

A job that pushes commits or tags pushes to `origin`, which is the clone URL
of the event.

- With `checkout vcsstar` (the default), `origin` is VCSStar. The job needs a
  credential for VCSStar Git, and VCSStar mirrors the push to GitHub.
- With `checkout project`, `origin` is the repository URL of the project.
  Use it only for a project that does not push to VCSStar.

A job that writes a credential for `github.com` only (for example a
`.git-credentials` line for `https://github.com`) cannot push to VCSStar.
Change the job and its secrets to use a VCSStar credential before you make
the binding active. The merge event uses the merged commit from
`PullRequests get`, so the release job builds the commit that is on the base
branch.

## Identities

A VCSStar identity is a LinkKeys identity, `user_id@domain`. In policies it
is `vcs_user:vcsstar/<user_id>@<domain>`.

VCSStar makes a shadow identity for each GitHub account of a mirrored
repository. Its domain is `github.com` and its handle is the GitHub login.
Reactorcide records such an actor as `github/<login>` and resolves it as the
GitHub account: `vcs_user:github/<login>`, the GitHub identity links and the
GitHub principal apply. A policy written for GitHub therefore also applies to
a change that comes through the mirror. This is intentional: a person can
work on GitHub, on VCSStar, or on a federated VCSStar instance, and is the
same actor for Reactorcide.

## Limits

- VCSStar has no operation that gives the repository role of another
  identity. A native VCSStar identity therefore gets no `repository_write`
  subject, and a rule that needs it fails closed. Name the identity in the
  policy until VCSStar adds the operation
  (`vscstar/request-repository-role-lookup.md`).
- Inbound GitHub status sync on VCSStar can replace a status of the service
  account with an older echo (`vscstar/request-status-sync-keeps-trusted-reporter.md`).
  Until that is fixed, a late echo can make a required check untrusted until
  the next report.

## Database

Migration 000075 adds `vcsstar_repository_bindings` and the `base_moved`
event source. It adds no data.

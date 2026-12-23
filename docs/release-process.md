# Reactorcide Release Process

Reactorcide uses two workflows to create a release.

## Tag Workflow

The `Reactorcide Release Tag` workflow starts after a pull request merges into
`main`.

The workflow runs one runnerlib lifecycle job. This job:

1. Runs semver-tags in dry-run mode to calculate the next version.
2. Creates a GitHub draft release for the source commit.
3. Runs semver-tags with the CI GitHub credential.
4. Pushes the new version tag.

The job uses the `catalystcommunity/ci:githubpat` secret. The token does not
appear in the Git remote URL or command arguments. Git receives the token
through a temporary askpass program.

## Artifact Workflow

The `Reactorcide Release` workflow starts only for a `tag_created` event whose
tag matches `v*`.

The Reactorcide project must include `tag_created` in `allowed_event_types`.
The project target branch list does not filter tag events.

The prepare job checks all of these conditions:

- The event is `tag_created`.
- The tag has a valid release version.
- A CI-created draft release exists for the source commit.
- The draft release tag matches the pushed tag.
- The Git tag points to the source commit.

These checks prevent a normal tag push from authorizing a release. The CI tag
workflow must create the matching draft first.

After the prepare job succeeds, the image and CLI jobs run in parallel. The
publish job runs after all build jobs succeed.

The egress proxy image has its own node, `image-egress`
(`.reactorcide/jobs/release-image-egress.yaml`). A cold release build of the
Rust proxy takes longer and uses more memory than the Go images, so this job
has a timeout of 3600 seconds and the resources CPU 2 to 4 and memory 6Gi.

Each image is built for `linux/amd64` and `linux/arm64` and pushed as one
index, and the job fails when the pushed tag does not have both platforms. The
jobs run on an amd64 node:

- The Go programs, the egress proxy, and its helper are cross-compiled.
- BuildKit runs the other arm64 `RUN` steps with its own QEMU emulator. The
  node needs no setup. The `runnerbase` image has most of these steps, so the
  image jobs have a timeout of 3600 seconds.

After a merge, the workflow `reactorcide-arm64` runs the coordinator and
runnerlib tests on an arm64 node. It is not a part of the release: an outage
of the arm64 node does not stop pull requests or releases.

## Retry Behavior

If the tag job fails before it pushes the tag, retry that job. The job reuses
the draft release and tries the tag push again.

If an artifact job fails, retry the unsuccessful jobs in the artifact
workflow. The build jobs reuse the draft release.

Do not create a release tag by hand. A hand-created tag does not have the
CI-created draft marker, so the prepare job rejects it.

## Bootstrap After a Release Workflow Change

An older coordinator can use the pull request base commit as the trusted CI
source for a merged event. In that case, a release workflow change cannot run
for its own merge.

Use two pull requests:

1. Merge the release workflow change.
2. Add `tag_created` to the live project's allowed events.
3. Temporarily clear the live project's target branch list. The old
   coordinator applies this list to tag events.
4. Merge a second normal change.

The second merge uses the first merge as its trusted CI source. It can run the
new tag workflow. Deploy the new coordinator image. The new coordinator uses
the merge commit for both source code and trusted CI. It also does not apply
the target branch list to tags. You can then restore the target branch list to
`main`. Keep `tag_created` in the allowed event list.

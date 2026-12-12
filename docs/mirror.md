# GitLab mirror

GitHub is the source of truth for `kamenxrider/hollis`. The optional
[GitLab mirror workflow](../.github/workflows/mirror.yml) updates an existing
private GitLab project with the same path. It starts disabled. A skipped job
provides no evidence of synchronization.

The workflow covers `main` and top-level release tags matching `v*` or
`plugin-v*`. It compares tag object IDs, so a change to an annotation or
signature counts as a moved tag even if the commit is unchanged. Other
branches and tags stay untouched. Release files, issues, settings and access
permissions are outside the mirror.

| Trigger | Action |
| --- | --- |
| Push to GitHub `main` | Fast-forward GitLab `main` and add missing release tags |
| Push that requests the [Release](../.github/workflows/release.yml) or [Plugin package](../.github/workflows/plugin-release.yml) workflow | Synchronize the same refs immediately, independent of packaging success |
| Daily at 05:37 UTC | Compare only. Differences fail the job |
| **Actions → GitLab mirror → Run workflow** on `main` | Compare only unless **apply** is selected |

Each run compares the entire selected set. Tag pushes supply only a workflow
notification from this repository. The protected job checks out the helper
from `main`. It never downloads another job's artifacts or checks out tagged
code. If a tag lacks a release workflow, a notification is missed or an
upstream workflow is renamed, the daily comparison can still detect drift.

## Enable after review

1. Assign an owner to monitor failed runs. Verify GitHub's protected default
   branch is `main`, require review of changes to the workflow and
   [helper](../scripts/release/sync_mirror.py), and restrict release tag
   creation. Compare both hosts before enabling any writes. Confirm GitLab
   is private, has an existing `main`, and has no competing mirror or automatic
   deployment triggered by these refs.
2. Set up a dedicated write-enabled SSH deploy key scoped to this GitLab
   project only. Allow that key to fast-forward protected `main` and create
   the intended protected tags. Keep force pushes and tag replacement disabled.
   If the host cannot grant this access safely, leave the workflow disabled.
3. Create a GitHub environment called `gitlab-mirror`. Under deployment
   branches and tags allow only the **branch** `main`, with no allowed tag.
   Put the private key in the **environment secret** `GITLAB_MIRROR_SSH_KEY`.
   Keep it out of repository-wide secrets. Choose required reviewers if each
   run should wait for approval, including scheduled checks.
4. Set `GITLAB_MIRROR_HOST_KEY` in that environment to the independently
   verified public GitLab.com host key in the form `ssh-ed25519 <base64>`.
   Omit the hostname and comment. Verify the fingerprint through a trusted
   channel before accepting a new host key. The runner uses strict host
   checking and a temporary SSH agent. GitHub permissions are read-only.
5. Once authorized to synchronize on future pushes, set the **repository
   variable** `GITLAB_MIRROR_ENABLED` to `true`. Immediately run a manual
   comparison on `main` with **apply** off. Confirm the verified commit and
   tag count. Check both hosts again after the next approved branch and tag
   updates. Verify that the designated owner receives a failed-run alert
   before relying on scheduled detection.

## Failure and recovery

The [helper](../scripts/release/sync_mirror.py) checks the source against the
reviewed checkout and the fetched objects. It refuses missing `main`,
divergent history and extra or moved downstream release tags. It rereads both
hosts before a single atomic push of exact object IDs and verifies both
afterward. It performs no force push, deletion, automatic retry or rollback.
The two hosts cannot be locked together. A failure during or after a push can
mean some or all of the intended refs are already present.

The workflow reports failures through GitHub Actions. Configure failed-run
notifications for the owner and check the last scheduled run regularly.
A skipped, disabled or pending job may produce no failure notification.
Server and hook output is withheld from the public job log.

To pause, remove the repository variable or set it to `false`. Check for
queued and active runs separately. Revoke the dedicated key if access is in
doubt. Compare both hosts' `main` and release tag object IDs, preserve any
downstream-only work, and investigate unexpected changes before another
write. Restore the host pin or permissions only after verification. If the
only differences are a fast-forward or missing tags, an approved manual run
with **apply** can catch up. Follow with a comparison. Resolve divergent
history and conflicting tags separately with the maintainers.

## Offline verification

Run `python3 -m unittest discover -s scripts/release -p 'test_sync_mirror.py'`.
The tests use disposable local bare repositories and simulated transport
environments. They check atomic rejection, selection, comparison, races and
guard conditions. They do not prove hosted permissions, notification delivery
or live synchronization.

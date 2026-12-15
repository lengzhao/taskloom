# Merge and release

## Merge gate
```sh
gh pr view <n> --json state,reviewDecision,mergeStateStatus,headRefOid
gh pr checks <n> --json name,bucket,state
```

Merge only when all hold:
- Every required check passes on `headRefOid`.
- `reviewDecision` is `APPROVED`, or the repository doesn't require review.
- `mergeStateStatus` is `CLEAN` (or `HAS_HOOKS`). `BEHIND` means merge main and re-run checks; `DIRTY` means a conflict to resolve on your branch.
- The task authorizes it. A merge that deploys to production needs explicit approval from the task owner.

Use the repository's merge method (squash unless the repo says otherwise). With a merge queue, `gh pr merge <n> --squash` adds the PR to the queue. Either way, read it back:

```sh
gh pr view <n> --json state,mergedAt,mergeCommit --jq '{state, mergedAt, sha: .mergeCommit.oid}'
```

Only `MERGED` with a merge commit counts.

## Serial queue for ordered releases
When releases to one target are ordered (one deploy at a time, a release canary, or PRs that depend on each other):
1. Order the PRs by dependency: schema before the code that uses it. Record the order with `post_message`.
2. Check nothing else is releasing to the target: `gh run list --workflow <release workflow> --status in_progress`.
3. Merge the first PR. Follow its release until the target serves it.
4. Merge the next only after that. If a release fails, stop the queue; later PRs wait.

## Follow the release
If the repository has a release-follow script, use it. It should exit non-zero unless the target serves the merge, and write the evidence file. Otherwise:

```sh
SHA=$(gh pr view <n> --json mergeCommit --jq .mergeCommit.oid)
gh run list --commit "$SHA" --json databaseId,workflowName,status,conclusion
gh run watch <run-id> --exit-status
```

Then confirm the target serves the merge, with whichever the service exposes:
- A version endpoint: `curl -fsS https://staging.example.com/version`.
- The workload's image: `kubectl get deploy <name> -n <ns> -o jsonpath='{.spec.template.spec.containers[*].image}'`.
- A release or tag: `gh release view <tag> --json tagName,targetCommitish`.

Set a deadline before you start (about twice the usual release time). Past it, the item is not released: record that and diagnose.

## Release evidence
Write `run/evidence/release-pr<n>.md` from the prove-it-live skill's `references/evidence.md`:
- **Claim:** `<target>` serves merge `<sha>` of PR `<n>`.
- **Target:** environment and the version, commit or digest observed.
- **Treatment:** the command above and its output.
- **Verdict:** `VERIFIED` only for "the version is served".

This proves the version is out, not that the behaviour works. That is `prove-it-live`'s job.


---
Adapted from istack `land/references` (MIT, © 2026 ilexpwh; see LICENSE-istack).

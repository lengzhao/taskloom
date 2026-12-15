# CI loop and review threads

## Commands
```sh
gh pr view --json number,url,headRefName,headRefOid           # resolve the PR for this branch
gh pr checks <pr> --json name,bucket,state,workflow,link        # every attached check, not only Actions
gh pr checks <pr> --watch --fail-fast                           # wait; stop at the first failure
gh run view <run-id> --log-failed                               # failed steps only (run id is in the check link)
gh run rerun <run-id> --failed                                  # one retry of the failed jobs
```

Run the watch in the background where the host supports it, and react when it exits. Don't poll `gh pr checks` in a tight loop.

## Triage each failure
Read the first actionable error, not the last line of the log.

| What you find | Do this |
|---|---|
| Caused by this diff | Smallest fix for that one cause, own commit, push, re-query the full check set. |
| Unrelated, already fixed on main | `git fetch origin && git merge origin/main`, push. Don't copy the fix into this PR. |
| Unrelated, also failing on main | Don't fix it here. Record it with `post_message` and the evidence; tell the owner. If it blocks a required check, `ask` the task owner. |
| Flaky: no relation to the diff, passes elsewhere | Retry once. Write `run/evidence/flake-pr<n>-<check>.md` with both run links and the failing line. A second failure is real. |
| Runner, quota, missing secret or permission | Don't work around it (`denied-means-stop`). `ask` with the exact step. |
| A check outside GitHub Actions | Open its `link`, find the failing command, reproduce it locally. |

**Stop rule.** If the same check still fails after two different fixes, stop guessing. Reproduce locally and run `../../diagnose/SKILL.md`.

**Never:** `--no-verify`, skipping or deleting a test, marking a required check optional, or editing CI config to hide a failure.

## Review threads
```sh
gh pr view <pr> --json reviewDecision,reviews,comments
gh api repos/{owner}/{repo}/pulls/<n>/comments --paginate \
  --jq '.[] | {id, path, line, user: .user.login, in_reply_to_id, body}'
```

Open threads only (GraphQL):

```sh
gh api graphql -F owner=<owner> -F repo=<repo> -F n=<n> -f query='
query($owner:String!,$repo:String!,$n:Int!){repository(owner:$owner,name:$repo){pullRequest(number:$n){
  reviewThreads(first:100){nodes{isResolved path comments(first:1){nodes{databaseId author{login} body}}}}}}}'
```

For each thread:
1. Restate the claim and check it against the code or a test.
2. Real: fix it, push, then reply citing the commit.
3. Not real: reply with the concrete disproof (file, line, test).
4. Billing, data loss, auth or security: escalate to the human in `blocked`, even if you think it's noise.

Reply from a file, never from text built in the shell:

```sh
gh api --method POST repos/{owner}/{repo}/pulls/<n>/comments/<comment-id>/replies -F body=@run/messages/<slug>.md
gh pr comment <n> --body-file run/messages/<slug>.md
```


---
Adapted from istack `land/references` (MIT, © 2026 ilexpwh; see LICENSE-istack).

# Making a PR easy to review

## Split or polish?
Recommend a split instead of polishing when any of these hold:
- More than one reason to change (a refactor plus a behaviour change, two features).
- Hand-written logic over roughly 400 changed lines, or a reviewer would need more than one sitting.
- Generated or mechanical files (lockfiles, snapshots, renames) hide the logic change.
- Different parts need different reviewers.

Split into separate slices (`../../plan-slices/SKILL.md`) or a stack of PRs, each landable on its own.

## Commit order
Group commits in dependency order, one reason each:
1. Schema, storage, generated API definitions.
2. Core logic.
3. Wiring and integration.
4. UI or other surface behaviour.
5. Tests (or tests alongside the commit they cover, if the repo prefers).

Mechanical changes (formatting, renames, moves) go in their own commit, first.

## Tree check around a rewrite
A history rewrite must not change the final content. Record the tree and the head before touching history, and refuse to push if the tree moved.

```sh
mkdir -p "$RUN/evidence"
git rev-parse HEAD^{tree} > "$RUN/evidence/tree-<id>.txt"
git rev-parse HEAD >> "$RUN/evidence/tree-<id>.txt"
```

Rewrite without interactive tools: soft-reset to the merge base and recommit in order.

```sh
git reset --soft "$(git merge-base origin/main HEAD)"
git restore --staged .
git add <schema paths>  && git commit -F <message-file-1>
git add <core paths>    && git commit -F <message-file-2>
# ...one group per commit, messages from files
```

Then compare:

```sh
test "$(git rev-parse HEAD^{tree})" = "$(head -1 "$RUN/evidence/tree-<id>.txt")" \
  && echo "tree unchanged" || echo "TREE CHANGED: do not push"
```

If the tree changed, return to the recorded head with `git reset --soft <old head>` and recommit, or stop and report. Never `git reset --hard`.

## Pushing a rewritten branch
- Never pushed: push normally.
- Pushed, you are the only contributor, and the user explicitly authorized rewriting this branch (otherwise push a follow-up commit): `git push --force-with-lease=<branch>:<old head> origin <branch>`.
- Anyone else pushes to it, or it is shared: don't rewrite. Explain the order in the PR body instead.

## Reviewer guidance in the PR body
In the template's **How to review** section:
- The order to read files in, core first, generated last.
- The one decision worth checking, and the alternative you rejected.
- Migrations, rollout order and anything irreversible.
- Which files are mechanical and can be skimmed.


---
Adapted from istack `land/references` (MIT, © 2026 ilexpwh; see LICENSE-istack).

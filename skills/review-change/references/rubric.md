# Review rubric

The reviewer reads this file in full before reading the diff. Every finding names the bar it breaks, the evidence that shows it, and the smallest fix.

## Severity

| Severity | Meaning | Effect on merge |
|---|---|---|
| critical | Breaks the stated intent, loses or corrupts data, opens a security hole, or the build or tests fail on the reviewed head | Blocks |
| warning | A demonstrated defect or debt: a swallowed error, new behaviour without a test, a near-duplicate helper, a change too large to read | Fix before merge, or the author answers why not |
| note | An optional improvement | Never blocks |

A defect that already exists on the base is `pre-existing`. It is never critical for this change unless the change makes it reachable.

## Evidence a finding needs

One of these, attached to the finding:
- **Run:** the command and the output it printed (a failing test, a small reproduction script, a type error, a lint error).
- **Trace:** `file:line` steps from an entry point to the wrong result, plus the input that drives it.
- **Count:** for a measured bar (size, file length, duplicates), the command that produced the number.

No evidence means drop the finding and add one to the dropped count. "Could", "might" and "consider" with no trace are opinions. "No findings" is a valid result.

## Axis 1: Correctness against intent

- **C1.** Each acceptance criterion or intent statement maps to code that implements it. A criterion with no implementation is critical.
- **C2.** Behaviour the intent didn't ask for (scope creep, an unrelated fix) is a warning: split it out.
- **C3.** Error paths are not swallowed: no empty `catch` or `except: pass`, no catch-log-continue where the caller needs to know, no ignored returned error, no promise left unawaited. Warning; critical when it hides data loss.
- **C4.** Edge inputs at the changed function behave as the intent says: empty, null, zero, negative, maximum, Unicode, time zones and daylight saving. Show the input that fails.
- **C5.** Ordering and concurrency hold: no check-then-act on shared state, no multi-step update that can stop half done, no retry that repeats a side effect. Show the interleaving.
- **C6.** The build, typecheck and tests pass on the reviewed head. Run them. A failure is critical.
- **C7.** Work that scales with input stays bounded: no query per item in a loop, no unbounded fetch, no missing pagination on a list. Show the count or the loop. Latency budgets belong to a separate performance review.

## Axis 2: Design and maintainability

- **D1.** Changed lines, without lockfiles, generated files and snapshots, stay under about 1,000. Over that, warn and propose a cut (stacked changes, vertical slices, or refactor first then feature). Count with `git diff --numstat <base> <head> -- . ':(exclude)*.lock' ':(exclude)package-lock.json'`.
- **D2.** No file goes from under 1,000 lines to over 1,000 lines in this change. Warning: decompose first.
- **D3.** No special-case branch bolted onto an unrelated flow, and no repeated conditional on the same shape. Warning: name the missing model, dispatcher or helper.
- **D4.** No wrapper, factory or interface with a single use that adds nothing. Warning: inline it.
- **D5.** No near-duplicate of an existing helper. Warning: name the existing one, with the `rg` result as evidence.
- **D6.** Feature logic stays out of shared modules and sits in the layer that owns the concept. Warning.
- **D7.** A refactor and a behaviour change are separate changes. Warning: split.
- **D8.** No new dependency where the standard library or an existing dependency already does the job. Warning.

## Axis 3: Readability

- **R1.** Names say what the thing does. A misleading name (a `get` that writes) is a warning; a vague one (`data`, `temp`) is a note.
- **R2.** No nesting deeper than three levels and no nested ternaries in changed code. Note: early returns.
- **R3.** Comments explain why, not what. Narrating comments are a note . A non-obvious constraint with no comment is a note.
- **R4.** No `any`, double cast, `@ts-ignore`, `# type: ignore` or unchecked assertion that hides a real type mismatch. Warning.
- **R5.** No dead code, commented-out code or unused parameters left by the change. Note.

## Axis 4: Tests

- **T1.** New behaviour has a test that fails without it. A bug fix has a regression test. Missing either is a warning.
- **T2.** Mutation check: copy one changed file, invert one condition the change adds (drop a `not`, swap `<` for `<=`, `&&` for `||`), run the suite, then restore the file from the copy. A suite that stays green is a warning that names the missing case.
- **T3.** Tests assert behaviour, not private calls or mocks of the unit under test. Note.
- **T4.** No flaky construct: sleeps, real network, the real clock, order dependence. Warning.
- **T5.** No test deleted, skipped or loosened (`skip`, `xfail`, a lowered threshold) unless the intent says so. Warning.

## Axis 5: Security

- **S1.** The diff touches a trust boundary when it changes authentication, sessions, permissions, secrets or config that holds them, crypto, outbound calls, webhooks, uploads, file paths, URLs, deserialization, shell, SQL or template construction, dependency manifests, lockfiles, CI workflows, or agent tool permissions. List those files and recommend a dedicated security review. Don't run the full security review here.
- **S2.** A secret-shaped value, `.env` file, key file or credential in the diff is critical.
- **S3.** Plain cases with a trace are critical: external input concatenated into SQL or a shell command, TLS verification turned off, an authorization check removed.

## Reviewer brief

Copy this, fill the angle brackets, and send it as the whole prompt:

```
You review a change you did not write. Don't start other agents. Don't edit files,
except the T2 mutation inside the review worktree, restored before you hand back.
Packet: <path to packet-<id>.md>  (intent, diff, changed files, test commands)
Worktree at the reviewed head: <path>
Rubric: <path to this file>. Read it in full first.

1. Read the intent, then the tests in the diff, then the code.
2. Run the test, typecheck and lint commands in the worktree. Record each result.
3. Judge every changed file against the five axes and their bars.
4. Keep a finding only with evidence as the rubric defines it. Count the rest as dropped.
5. Do the T2 mutation check on the one condition that matters most.
6. List files that touch a trust boundary (bar S1).

Hand back in the output shape below. "No findings" is a valid result.
```

## Output shape

```
Verdict (suggested): approve | approve with notes | changes needed | split first
Tests run: <command> -> <result>, one per line
Findings:
- [critical|warning|note] <bar id> <file:line>: <what breaks, against which intent line>
  Evidence: <command and output excerpt, or the trace>
  Fix: <smallest change>
Dropped: <n> (<one line on why>)
Trust boundary files: <paths> | none
```


---
Adapted from istack `review-change/references/rubric.md` (MIT, © 2026 ilexpwh; see LICENSE-istack).

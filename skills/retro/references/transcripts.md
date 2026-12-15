# Reading the human's turns from transcripts

Transcripts are local, private and large. Extract only the human's turns, trimmed, for the scoped project and window. Never paste them into a public file, a PR or an issue.

## Where they are
| Host | Location | Human turns |
|---|---|---|
| Claude Code | `~/.claude/projects/<project>/*.jsonl`, where `<project>` is the working directory with every character other than a letter or digit replaced by `-` | records with `"type": "user"` whose `message.content` is text, not a tool result |
| Codex | `~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl`; the `session_meta` record's `payload.cwd` names the project | `response_item` records with `payload.role` = `user`, minus injected instruction and environment blocks |

Find this project's Claude Code files, newest first:

```sh
ls -t ~/.claude/projects/"$(pwd | sed 's/[^A-Za-z0-9]/-/g')"/*.jsonl
```

## Extract
Pass the project directory and the files. The script prints one line per human turn: host, file, time, first 300 characters.

```sh
python3 -I - "$PWD" FILE... <<'PY'
import json, sys
project, files = sys.argv[1], sys.argv[2:]
INJECTED = ("<environment_context>", "<user_instructions>", "# AGENTS.md", "<command-", "<local-command")
for path in files:
    rows, cwd = [], None
    for line in open(path, encoding="utf-8", errors="replace"):
        try:
            r = json.loads(line)
        except ValueError:
            continue
        p = r.get("payload") if isinstance(r.get("payload"), dict) else {}
        if r.get("type") == "session_meta":
            cwd = p.get("cwd")
        if r.get("type") == "user":                              # Claude Code
            c = (r.get("message") or {}).get("content")
            if isinstance(c, list):
                if any(isinstance(b, dict) and b.get("type") == "tool_result" for b in c):
                    continue
                c = " ".join(b.get("text", "") for b in c if isinstance(b, dict))
            rows.append(("claude", r.get("timestamp", ""), c or ""))
        elif r.get("type") == "response_item" and p.get("role") == "user":   # Codex
            c = " ".join(b.get("text", "") for b in p.get("content") or [] if isinstance(b, dict))
            rows.append(("codex", r.get("timestamp", ""), c))
    if cwd is not None and cwd != project:
        continue                                                  # another project's Codex session
    for host, when, text in rows:
        text = " ".join(text.split())
        if text and not text.startswith(INJECTED):
            print(f"{host}\t{path.rsplit('/', 1)[-1]}\t{when}\t{text[:300]}")
PY
```

For Codex, list candidate files for the window first, for example `ls ~/.codex/sessions/2026/11/*/rollout-*.jsonl`; the script skips sessions whose `cwd` is another project.

## Reduce
- Keep turns that correct, re-teach, redirect or repeat. Drop thanks, approvals and one-word nudges unless they follow a long silence.
- Record each as: trigger, what the human corrected, file and time. Paraphrase; don't keep the quote.
- Drop anything that looks like a secret, a hostname, a person's name or customer data before recording a local summary. Do not forward raw transcripts.


---
From istack `retro/references/transcripts.md` (MIT, © 2026 ilexpwh; see LICENSE-istack).

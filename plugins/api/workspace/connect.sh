#!/bin/sh
# Connects this computer to Taskloom. Served by Taskloom itself at <API root>/connect.sh
# with DEFAULT_API_URL set to the address it was downloaded from, so:
#
#   curl -fsSL https://taskloom.example.com/v1/connect.sh | sh -s -- --target claude
#
# It opens the workbench page #/connect, where the person signs in and picks who
# the credential is for (one of their Agents, a new Agent, or themselves); the
# page posts the new credential back to a one-shot listener on 127.0.0.1, and
# this script writes it into the chosen client. The secret never appears in
# argv, the browser address or the output.
usage() {
  cat <<'USAGE'
Usage: curl -fsSL <taskloom>/v1/connect.sh | sh -s -- [options] [-- agentdock setup args]

  --target T     claude (default): `claude mcp add-json --scope user`
                 codex: [mcp_servers.<name>] in $CODEX_HOME/config.toml
                 agentdock: `agentdock setup --platform taskloom` (Agent credentials only)
                 env: $TASKLOOM_HOME/<subject>.env (TASKLOOM_API_URL, TASKLOOM_AUTHORIZATION)
  --api-url URL  Taskloom API root (default: where this script was downloaded from)
  --name N       MCP server name for claude/codex (default taskloom)
  --days N       lifetime preselected on the page: 1, 7, 30, 90, 180, 360 or 365 (default 365)
  --owners LIST  agentdock: users whose tasks may wake the agent (default the Agent's owner)
  --paste        no local listener: copy the credential from the page and paste it here
  --no-browser   print the address instead of opening a browser

Needs curl; the local listener needs python3 (otherwise --paste is used).
USAGE
}
set -eu

DEFAULT_API_URL=http://127.0.0.1:8899/v1
API_URL=$DEFAULT_API_URL
TARGET=claude NAME=taskloom DAYS=365 OWNERS='' PASTE=0 BROWSER=1
while [ $# -gt 0 ]; do
  case $1 in
    --api-url) API_URL=$2; shift 2 ;;
    --target) TARGET=$2; shift 2 ;;
    --name) NAME=$2; shift 2 ;;
    --days) DAYS=$2; shift 2 ;;
    --owners) OWNERS=$2; shift 2 ;;
    --paste) PASTE=1; shift ;;
    --no-browser) BROWSER=0; shift ;;
    --) shift; break ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown option: $1 (see --help)" >&2; exit 2 ;;
  esac
done
API_URL=${API_URL%/}
case $TARGET in claude|codex|agentdock|env) ;; *) echo "--target must be claude, codex, agentdock or env" >&2; exit 2 ;; esac
case $NAME in *[!A-Za-z0-9_-]*|'') echo "--name may only use letters, digits, _ and -" >&2; exit 2 ;; esac
case $DAYS in 1|7|30|90|180|360|365) ;; *) echo "--days must be 1, 7, 30, 90, 180, 360 or 365" >&2; exit 2 ;; esac
command -v curl >/dev/null || { echo "curl is required" >&2; exit 1; }
case $TARGET in
  claude|codex|agentdock) command -v "$TARGET" >/dev/null || { echo "$TARGET is not on PATH" >&2; exit 1; } ;;
esac
if [ "$TARGET" = agentdock ]; then
  setup_help=$(agentdock setup --help 2>&1) || { echo "Cannot inspect agentdock setup. Check your PATH." >&2; exit 1; }
  case $setup_help in
    *--restart-taskloom*) set -- --restart-taskloom "$@" ;;
    *--taskloom-owners*) echo "Older AgentDock: automatic restart and account switching unavailable. Upgrade before switching accounts." >&2 ;;
    *) echo "This agentdock does not support Taskloom. Upgrade it or check PATH before issuing credentials." >&2; exit 1 ;;
  esac
fi
# macOS ships a python3 stub that only offers to install the developer tools.
python3 -I -c 'import http.server' >/dev/null 2>&1 || PASTE=1

umask 077
work=$(mktemp -d "${TMPDIR:-/tmp}/taskloom-connect.XXXXXX")
pid=''
cleanup() {
  [ -z "$pid" ] || kill "$pid" 2>/dev/null || true
  [ "$PASTE" = 0 ] || stty echo </dev/tty 2>/dev/null || true
  rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

state=$(od -An -tx1 -N24 /dev/urandom | tr -d ' \n')
query="state=$state&client=$TARGET&days=$DAYS"

if [ "$PASTE" = 0 ]; then
  # One-shot listener: accepts a single POST /callback whose state matches,
  # writes the secret to a private file and exits; gives up after 10 minutes.
  TASKLOOM_STATE=$state TASKLOOM_OUT=$work/secret python3 -I -c '
import hmac, os, sys, threading, urllib.parse
from http.server import BaseHTTPRequestHandler, HTTPServer
state, out = os.environ["TASKLOOM_STATE"], os.environ["TASKLOOM_OUT"]
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def reply(self, code, text):
        body = ("<!doctype html><meta charset=utf-8><title>Taskloom</title><p>" + text + "</p>").encode()
        self.send_response(code); self.send_header("Content-Type", "text/html; charset=utf-8")
        self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0)
        if self.path != "/callback" or n > 4096: return self.reply(404, "Not found")
        f = urllib.parse.parse_qs(self.rfile.read(n).decode(), max_num_fields=4)
        got, secret = f.get("state", [""])[0], f.get("secret", [""])[0]
        if not secret or not hmac.compare_digest(got.encode(), state.encode()): return self.reply(400, "请求不匹配，请回到终端重新运行命令。")
        with open(out, "w") as w: w.write(secret)
        self.reply(200, "本机已收到凭证。请返回终端完成可能的账号切换确认，并查看配置结果。")
        threading.Thread(target=srv.shutdown).start()
srv = HTTPServer(("127.0.0.1", 0), H)
print(srv.server_address[1], flush=True)
t = threading.Timer(600, srv.shutdown); t.daemon = True; t.start()
srv.serve_forever()
sys.exit(0 if os.path.exists(out) else 1)
' >"$work/port" &
  pid=$!
  i=0
  while [ ! -s "$work/port" ] && [ $i -lt 50 ]; do sleep 0.1; i=$((i + 1)); done
  port=$(cat "$work/port")
  if [ -n "$port" ]; then
    query="callback=http%3A%2F%2F127.0.0.1%3A$port%2Fcallback&$query"
  else
    echo "local listener did not start; paste the credential instead" >&2
    kill "$pid" 2>/dev/null || true; pid=''; PASTE=1
  fi
fi

url="$API_URL/app#/connect?$query"
echo "Open this page to sign in and choose who connects:"
echo "  $url"
if [ "$BROWSER" = 1 ]; then
  if command -v open >/dev/null; then open "$url"; elif command -v xdg-open >/dev/null; then xdg-open "$url" >/dev/null 2>&1; fi || true
fi

if [ "$PASTE" = 0 ]; then
  echo "Waiting for the browser (10 minutes)..."
  wait "$pid" || true
  pid=''
  [ -s "$work/secret" ] || { echo "no credential arrived" >&2; exit 1; }
  secret=$(cat "$work/secret")
else
  # stdin may be the script itself (curl | sh): read the terminal.
  [ -r /dev/tty ] || { echo "--paste needs a terminal" >&2; exit 1; }
  printf 'Paste the credential shown on the page (input hidden): '
  stty -echo </dev/tty 2>/dev/null || true
  IFS= read -r secret </dev/tty || true
  stty echo </dev/tty 2>/dev/null || true
  echo
fi
case $secret in
  ''|*[!A-Za-z0-9_.-]*) echo "that does not look like a Taskloom credential" >&2; exit 1 ;;
esac

# Learn whom the credential belongs to; the header goes through a private file.
printf 'Authorization: Bearer %s\n' "$secret" > "$work/auth"
me=$(curl -fsS -H @"$work/auth" "$API_URL/me") || { echo "Taskloom rejected the credential at $API_URL/me" >&2; exit 1; }
field() { printf '%s' "$1" | sed -n "s/.*\"$2\": *\"\([^\"]*\)\".*/\1/p"; }
subject=$(field "$me" Subject) kind=$(field "$me" Kind)
[ -n "$subject" ] || { echo "unexpected /me answer" >&2; exit 1; }
echo "Taskloom credential verified for $subject ($kind). Configuring $TARGET..."
mcp_url="$API_URL/mcp"

case $TARGET in
claude)
  claude mcp remove --scope user "$NAME" >/dev/null 2>&1 || true
  printf '{"type":"http","url":"%s","headers":{"Authorization":"Bearer %s"}}' "$mcp_url" "$secret" |
    claude mcp add-json --scope user "$NAME" - >/dev/null
  echo "Added MCP server '$NAME' to Claude Code (user scope)."
  ;;
codex)
  config=${CODEX_HOME:-$HOME/.codex}/config.toml
  codex mcp remove "$NAME" >/dev/null 2>&1 || true
  mkdir -p "$(dirname "$config")"; touch "$config"; chmod go-rwx "$config"
  if grep -q "^\[mcp_servers\.$NAME\]" "$config"; then echo "[mcp_servers.$NAME] is still in $config; remove it and retry" >&2; exit 1; fi
  printf '\n[mcp_servers.%s]\nurl = "%s"\nhttp_headers = { Authorization = "Bearer %s" }\n' "$NAME" "$mcp_url" "$secret" >> "$config"
  codex mcp get "$NAME" >/dev/null || { echo "codex does not read the new entry in $config" >&2; exit 1; }
  echo "Added MCP server '$NAME' to $config."
  ;;
agentdock)
  [ "$kind" = agent ] || { echo "AgentDock needs an Agent credential; choose an Agent on the page" >&2; exit 1; }
  if [ -z "$OWNERS" ]; then
    people=$(curl -fsS -H @"$work/auth" "$API_URL/people?kind=agent&q=$subject") || people=''
    OWNERS=$(printf '%s' "$people" | sed -n "s/.*\"Subject\": *\"$subject\"[^}]*\"OwnerID\": *\"\([^\"]*\)\".*/\1/p")
    [ -n "$OWNERS" ] || { echo "could not read the Agent's owner; pass --owners" >&2; exit 1; }
  fi
  if ! printf '%s\n' "$secret" | agentdock setup --platform taskloom --taskloom-url "$API_URL" --taskloom-owners "$OWNERS" --app-secret-stdin "$@"; then
    echo "AgentDock setup or restart failed. Check the error above. The new connection is not confirmed." >&2
    exit 1
  fi
  ;;
env)
  dir=${TASKLOOM_HOME:-$HOME/.taskloom}
  mkdir -p "$dir"
  # Quoted so the file can be sourced by a POSIX shell (the value has a space).
  printf "TASKLOOM_API_URL='%s'\nTASKLOOM_AUTHORIZATION='Bearer %s'\n" "$API_URL" "$secret" > "$dir/$(printf %s "$subject" | tr -c 'A-Za-z0-9_.:-' _).env"
  echo "Wrote $dir/$(printf %s "$subject" | tr -c 'A-Za-z0-9_.:-' _).env"
  ;;
esac

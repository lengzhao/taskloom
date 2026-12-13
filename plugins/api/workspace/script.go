package workspace

import (
	_ "embed"
	"net/http"
	"regexp"
	"strings"

	"github.com/lengzhao/taskloom/runtime/httpx"
)

// connectScript is the local connect script (`curl -fsSL <API root>/connect.sh | sh`).
// It is served with its default API root set to the address it was downloaded
// from, so the script and the #/connect page always come from one server and
// one version.
//
//go:embed connect.sh
var connectScript string

const scriptDefaultLine = "DEFAULT_API_URL=http://127.0.0.1:8899/v1\n"

// safeAPIRoot keeps the substituted value to URL characters that need no shell
// quoting beyond single quotes, so a Host header cannot inject shell code.
var safeAPIRoot = regexp.MustCompile(`^https?://([A-Za-z0-9.\-]+|\[[0-9A-Fa-f:.]+\])(:[0-9]+)?(/[A-Za-z0-9._~\-/]*)?$`)

func serveConnectScript(w http.ResponseWriter, r *http.Request) {
	root := httpx.BaseURL(r, "/connect.sh")
	if !safeAPIRoot.MatchString(root) {
		httpx.Reject(w, 400, "host_invalid", "无法从请求地址推导 Taskloom 地址")
		return
	}
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Write([]byte(strings.Replace(connectScript, scriptDefaultLine, "DEFAULT_API_URL='"+root+"'\n", 1)))
}

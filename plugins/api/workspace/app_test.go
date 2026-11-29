package workspace

import (
	"strings"
	"testing"
)

// The embedded workbench offers configured external logins, reports a failed
// one, and never offers a password to an external identity.
func TestAppMentionsExternalLogin(t *testing.T) {
	b, e := assets.ReadFile("app.html")
	if e != nil {
		t.Fatal(e)
	}
	page := string(b)
	for _, want := range []string{"/session/providers", "login=failed", "session/oauth/", "external(viewer.Subject)", "external(m.Subject)"} {
		if !strings.Contains(page, want) {
			t.Errorf("app.html lacks %q", want)
		}
	}
}

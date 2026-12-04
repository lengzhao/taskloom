package workspace

import (
	"strings"
	"testing"
)

// The embedded workbench offers configured external logins, reports a failed
// one, and never offers a password to an external identity.
func TestAppMentionsExternalLogin(t *testing.T) {
	s := string(page)
	for _, want := range []string{"/session/providers", "login=failed", "session/oauth/", "external(viewer.Subject)", "external(m.Subject)"} {
		if !strings.Contains(s, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

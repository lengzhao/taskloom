package workspace

import (
	"strings"
	"testing"
)

// A goal is a task carrying the built-in tag, set from the goals page or the
// task's properties; it is no longer a level derived from subtasks.
func TestAppGoalsAreTagged(t *testing.T) {
	s := string(page)
	for _, want := range []string{"新建目标", "设为目标", "取消目标", "GOAL_TAG='goal'"} {
		if !strings.Contains(s, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(s, "['goal', '目标']") {
		t.Error("goal is still offered as a level")
	}
}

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

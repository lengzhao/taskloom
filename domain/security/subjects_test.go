package security

import "testing"

func TestExternal(t *testing.T) {
	for subject, want := range map[string]bool{"lark:ou_1": true, "alice": false, ":": true, "": false} {
		if got := External(subject); got != want {
			t.Errorf("External(%q) = %v, want %v", subject, got, want)
		}
	}
}

package workspace

import "testing"

func TestPortableProfile(t *testing.T) {
	raw := "name: Swift\nruntime: codex\n"
	p, e := parseProfile(raw + "model: small\neffort: low\ninstructions: |\n  hello\n")
	if e != nil || p.Name != "Swift" || p.Model != "small" || p.Effort != "low" || p.Prompt != "hello\n" {
		t.Fatal(p, e)
	}
	for _, bad := range []string{"env: X", "name: Override", "command: test", "model: [one,two]", "---\nname: Other", "<<: {model: hidden}"} {
		if _, err := parseProfile(raw + bad); err == nil {
			t.Error("accepted", bad)
		}
	}
}

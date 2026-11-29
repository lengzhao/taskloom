package security

import (
	"strings"
	"testing"
)

func TestValidName(t *testing.T) {
	for _, c := range []struct {
		in, want string
		ok       bool
	}{
		{" 张三 ", "张三", true},
		{"", "", true},
		{strings.Repeat("字", 64), strings.Repeat("字", 64), true},
		{strings.Repeat("字", 65), "", false},
		{strings.Repeat("😀", 64), strings.Repeat("😀", 64), true},
		{"a\nb", "", false},
		{"a\x00", "", false},
	} {
		got, ok := ValidName(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("ValidName(%q) = %q,%v; want %q,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}

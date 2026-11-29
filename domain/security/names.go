package security

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxNameRunes bounds a display name in characters, not bytes.
const MaxNameRunes = 64

// ValidName trims a display name and reports whether it is acceptable.
// The empty name is valid: it clears the name and the ID is shown instead.
func ValidName(name string) (string, bool) {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > MaxNameRunes || !utf8.ValidString(name) {
		return "", false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	return name, true
}

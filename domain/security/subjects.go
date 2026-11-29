package security

import "strings"

// External reports whether a subject belongs to an external login provider.
// Such subjects are "<provider>:<external ID>"; password accounts never
// contain ":", so the two kinds cannot collide or be merged.
func External(subject string) bool { return strings.Contains(subject, ":") }

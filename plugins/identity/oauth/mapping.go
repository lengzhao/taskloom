package oauth

import (
	"encoding/json"
	"strconv"
	"strings"
)

// identify reads the external ID and display name from a userinfo response
// and checks the provider's admission facts. reason names the first failure
// for the log: "userinfo", "require" or "subject".
func identify(p Provider, userinfo []byte) (subject, name, reason string) {
	var doc map[string]any
	if json.Unmarshal(userinfo, &doc) != nil || doc == nil {
		return "", "", "userinfo"
	}
	for path, want := range p.Require {
		if got, ok := text(lookup(doc, path)); !ok || got != want {
			return "", "", "require"
		}
	}
	subject, _ = lookup(doc, p.Subject).(string)
	if subject == "" {
		return "", "", "subject"
	}
	if p.Name != "" {
		name, _ = lookup(doc, p.Name).(string)
	}
	return subject, name, ""
}

// lookup follows a dotted path through nested objects only.
func lookup(doc map[string]any, path string) any {
	var v any = doc
	for _, key := range strings.Split(path, ".") {
		obj, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = obj[key]
	}
	return v
}

// text compares strings as they are and booleans as "true"/"false"; any other
// value never satisfies a requirement.
func text(v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return v, true
	case bool:
		return strconv.FormatBool(v), true
	}
	return "", false
}

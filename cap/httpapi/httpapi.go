// Package httpapi defines HTTP route contributions independent of business plugins.
package httpapi

import (
	"net/http"
)

type Route struct {
	Method    string
	Path      string // Relative to the transport's API prefix; starts with '/'.
	Operation string
	Handler   http.Handler
	// External marks a route that authenticates its caller itself (for example by
	// a signature), so the transport skips the browser Origin and
	// X-Taskloom-Request checks. Security headers, logging and conflict checks
	// still apply.
	External bool
}

type Module interface{ Routes() []Route }

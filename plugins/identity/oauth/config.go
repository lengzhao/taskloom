package oauth

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
)

// Provider describes one OAuth 2.0 login source. The protocol is fixed; what
// differs between providers is endpoints and where the person's ID, name and
// admission facts sit in the userinfo response (dotted paths).
type Provider struct {
	ID           string            `json:"id"` // Subject prefix and route segment
	Label        string            `json:"label"`
	ClientID     string            `json:"clientID"`
	ClientSecret string            `json:"clientSecret"`
	AuthURL      string            `json:"authURL"`
	TokenURL     string            `json:"tokenURL"`
	UserinfoURL  string            `json:"userinfoURL"`
	RedirectURL  string            `json:"redirectURL"`
	Scopes       []string          `json:"scopes"`
	Subject      string            `json:"subject"`
	Name         string            `json:"name"`
	Require      map[string]string `json:"require"` // every path must equal its value
}

// Config has no tenant: people join the database's only tenant, so a
// misconfigured name can never provision anyone into a tenant that does not
// exist. A multi-tenant database refuses external login.
type Config struct {
	Providers []Provider `json:"providers"`
}

var providerID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

func (c *Config) Validate() error {
	if len(c.Providers) == 0 {
		return errors.New("at least one provider is required")
	}
	seen := map[string]bool{}
	for _, p := range c.Providers {
		if !providerID.MatchString(p.ID) {
			return fmt.Errorf("provider id %q must match %s", p.ID, providerID)
		}
		if seen[p.ID] {
			return fmt.Errorf("provider id %q is repeated", p.ID)
		}
		seen[p.ID] = true
		for field, v := range map[string]string{"label": p.Label, "clientID": p.ClientID, "clientSecret": p.ClientSecret, "subject": p.Subject} {
			if v == "" {
				return fmt.Errorf("provider %s: %s is required", p.ID, field)
			}
		}
		for field, v := range map[string]string{"authURL": p.AuthURL, "tokenURL": p.TokenURL, "userinfoURL": p.UserinfoURL, "redirectURL": p.RedirectURL} {
			if !secureURL(v) {
				return fmt.Errorf("provider %s: %s must be an https URL (http only on a loopback host)", p.ID, field)
			}
		}
	}
	return nil
}

func secureURL(raw string) bool {
	u, e := url.Parse(raw)
	if e != nil || u.Host == "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	return u.Scheme == "http" && (host == "localhost" || (ip != nil && ip.IsLoopback()))
}

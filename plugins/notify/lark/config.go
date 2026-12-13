// Package lark pushes "waiting on you" notifications to Feishu/Lark and
// accepts the card callbacks that act on them.
package lark

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
)

// Config is the notify/lark node configuration. Secrets live only in config.
type Config struct {
	Tenant      string `json:"tenant"`
	Provider    string `json:"provider"` // external login provider id, e.g. "lark"
	AppID       string `json:"appID"`
	AppSecret   string `json:"appSecret"`
	EncryptKey  string `json:"encryptKey"`
	APIBase     string `json:"apiBase"`     // default https://open.feishu.cn
	AppURL      string `json:"appURL"`      // workbench; task link = AppURL + "#/task/<id>"
	PollSeconds int    `json:"pollSeconds"` // default 3
	// Topics keeps one topic group per project and one topic per task.
	Topics bool `json:"topics"`
	// CallbackMode is how card actions reach Taskloom: "http" (default, the
	// callback route, signed with encryptKey) or "websocket" (long connection).
	CallbackMode string `json:"callbackMode"`
	// IDType is the Feishu ID a subject carries after "<provider>:", used
	// wherever a Feishu call names a person: "user_id" (default) or
	// "open_id" (per app: the login must use the same Feishu app).
	IDType string `json:"idType"`
	// Replies writes what people send back as comments or answers: "off"
	// (default), "mention" (topic replies that @ the app) or "all" (every
	// topic reply). A quoted reply to a card in a direct chat is written
	// unless off.
	Replies string `json:"replies"`
}

var providerRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// SetDefaults fills the optional fields.
func (c *Config) SetDefaults() {
	if c.APIBase == "" {
		c.APIBase = "https://open.feishu.cn"
	}
	if c.PollSeconds == 0 {
		c.PollSeconds = 3
	}
	if c.CallbackMode == "" {
		c.CallbackMode = "http"
	}
	if c.IDType == "" {
		c.IDType = "user_id"
	}
	if c.Replies == "" {
		c.Replies = "off"
	}
}

// Validate checks the configuration after SetDefaults.
func (c Config) Validate() error {
	for name, v := range map[string]string{
		"tenant": c.Tenant, "provider": c.Provider, "appID": c.AppID,
		"appSecret": c.AppSecret,
	} {
		if v == "" {
			return fmt.Errorf("notify/lark: %s is required", name)
		}
	}
	switch c.CallbackMode {
	case "http":
		if c.EncryptKey == "" {
			return errors.New("notify/lark: encryptKey is required")
		}
	case "websocket":
	default:
		return errors.New("notify/lark: callbackMode must be http or websocket")
	}
	if c.IDType != "user_id" && c.IDType != "open_id" {
		return errors.New("notify/lark: idType must be user_id or open_id")
	}
	switch c.Replies {
	case "off", "mention", "all":
	default:
		return errors.New("notify/lark: replies must be off, mention or all")
	}
	if !providerRE.MatchString(c.Provider) {
		return errors.New("notify/lark: provider must match ^[a-z][a-z0-9-]{0,31}$")
	}
	if err := httpsURL("apiBase", c.APIBase); err != nil {
		return err
	}
	if err := httpsURL("appURL", c.AppURL); err != nil {
		return err
	}
	if c.PollSeconds < 1 || c.PollSeconds > 60 {
		return errors.New("notify/lark: pollSeconds must be between 1 and 60")
	}
	return nil
}

// httpsURL requires https; loopback hosts may use http for local development.
func httpsURL(name, raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("notify/lark: %s must be an absolute URL", name)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		switch u.Hostname() {
		case "localhost", "127.0.0.1", "::1":
			return nil
		}
	}
	return fmt.Errorf("notify/lark: %s must be https (http only on loopback)", name)
}

package oauth

import (
	"strings"
	"testing"
)

func lark() Provider {
	return Provider{
		ID: "lark", Label: "飞书", ClientID: "cli", ClientSecret: "secret",
		AuthURL:     "https://accounts.feishu.cn/open-apis/authen/v1/authorize",
		TokenURL:    "https://accounts.feishu.cn/oauth/v3/token",
		UserinfoURL: "https://open.feishu.cn/open-apis/authen/v1/user_info",
		RedirectURL: "https://taskloom.example.com/v1/session/oauth/lark/callback",
		Scopes:      []string{"contact:user.employee_id:readonly"},
		Subject:     "data.user_id", Name: "data.name",
		Require: map[string]string{"data.tenant_key": "T"},
	}
}

func TestConfigValidate(t *testing.T) {
	ok := Config{Providers: []Provider{lark()}}
	if e := ok.Validate(); e != nil {
		t.Fatal(e)
	}
	if e := (&Config{}).Validate(); e == nil {
		t.Fatal("no providers accepted")
	}
	broken := map[string]func(*Provider){
		"id":           func(p *Provider) { p.ID = "" },
		"label":        func(p *Provider) { p.Label = "" },
		"clientID":     func(p *Provider) { p.ClientID = "" },
		"clientSecret": func(p *Provider) { p.ClientSecret = "" },
		"authURL":      func(p *Provider) { p.AuthURL = "" },
		"tokenURL":     func(p *Provider) { p.TokenURL = "" },
		"userinfoURL":  func(p *Provider) { p.UserinfoURL = "" },
		"redirectURL":  func(p *Provider) { p.RedirectURL = "" },
		"subject":      func(p *Provider) { p.Subject = "" },
		"upper id":     func(p *Provider) { p.ID = "Lark" },
		"digit id":     func(p *Provider) { p.ID = "1a" },
		"plain http":   func(p *Provider) { p.AuthURL = "http://example.com/authorize" },
	}
	for name, breakIt := range broken {
		p := lark()
		breakIt(&p)
		if e := (&Config{Providers: []Provider{p}}).Validate(); e == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if e := (&Config{Providers: []Provider{lark(), lark()}}).Validate(); e == nil || !strings.Contains(e.Error(), "lark") {
		t.Fatalf("duplicate id: %v", e)
	}
	local := lark()
	local.AuthURL, local.TokenURL, local.UserinfoURL = "http://127.0.0.1:9/a", "http://localhost:9/t", "http://[::1]:9/u"
	if e := (&Config{Providers: []Provider{local}}).Validate(); e != nil {
		t.Fatalf("loopback http: %v", e)
	}
}

package oauth

import (
	"strings"
	"testing"
)

func TestIdentify(t *testing.T) {
	google := Provider{Subject: "sub", Name: "name", Require: map[string]string{"email_verified": "true", "hd": "ex.com"}}
	cases := []struct {
		name, userinfo       string
		p                    Provider
		subject, who, reason string
	}{
		{"lark", `{"code":0,"data":{"user_id":"u1","name":"张三","tenant_key":"T"}}`, lark(), "u1", "张三", ""},
		{"other tenant", `{"data":{"user_id":"u1","tenant_key":"X"}}`, lark(), "", "", "require"},
		{"tenant missing", `{"data":{"user_id":"u1"}}`, lark(), "", "", "require"},
		{"tenant null", `{"data":{"user_id":"u1","tenant_key":null}}`, lark(), "", "", "require"},
		{"google", `{"sub":"1","name":"Ann","email_verified":true,"hd":"ex.com"}`, google, "1", "Ann", ""},
		{"unverified", `{"sub":"1","email_verified":false,"hd":"ex.com"}`, google, "", "", "require"},
		{"number is not text", `{"sub":"1","email_verified":1,"hd":"ex.com"}`, google, "", "", "require"},
		{"numeric subject", `{"sub":123,"email_verified":true,"hd":"ex.com"}`, google, "", "", "subject"},
		{"empty subject", `{"sub":"","email_verified":true,"hd":"ex.com"}`, google, "", "", "subject"},
		{"object subject", `{"sub":{},"email_verified":true,"hd":"ex.com"}`, google, "", "", "subject"},
		{"array on the path", `{"data":[1]}`, Provider{Subject: "data.user_id"}, "", "", "subject"},
		{"not json", `<html>`, google, "", "", "userinfo"},
		{"json array", `[1]`, google, "", "", "userinfo"},
		{"no name", `{"data":{"user_id":"u1","tenant_key":"T"}}`, lark(), "u1", "", ""},
	}
	for _, c := range cases {
		subject, who, reason := identify(c.p, []byte(c.userinfo))
		if subject != c.subject || who != c.who || reason != c.reason {
			t.Errorf("%s: got (%q, %q, %q), want (%q, %q, %q)", c.name, subject, who, reason, c.subject, c.who, c.reason)
		}
	}
	if _, _, reason := identify(lark(), []byte(strings.Repeat(" ", 10))); reason != "userinfo" {
		t.Fatalf("blank body: %q", reason)
	}
}

package config_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cfg "github.com/lengzhao/taskloom/runtime/config"
)

// The OAuth login overlay adds its node to the real default graph.
func TestOAuthExampleOverlayBuilds(t *testing.T) {
	if _, _, err := cfg.BuildFiles(context.Background(), "../../base.yaml", "../../examples/login/oauth.config.yaml"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../examples/login/oauth.config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.Replace(raw, []byte("authURL: https://"), []byte("authURL: http://"), 1)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = cfg.BuildFiles(context.Background(), "../../base.yaml", path); err == nil || !strings.Contains(err.Error(), "oauth-login") {
		t.Fatalf("plain http authURL: %v", err)
	}
}

// External login joins the database's only tenant; naming one is refused, so
// a typo can never provision people into a tenant that does not exist.
func TestOAuthTenantIsNotConfigurable(t *testing.T) {
	raw, err := os.ReadFile("../../examples/login/oauth.config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.Replace(raw, []byte("    providers:\n"), []byte("    tenant: acme\n    providers:\n"), 1)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = cfg.BuildFiles(context.Background(), "../../base.yaml", path); err == nil {
		t.Fatal("tenant accepted")
	}
}

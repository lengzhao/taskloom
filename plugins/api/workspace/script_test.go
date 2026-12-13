package workspace

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// The served script defaults to the API root it was fetched from, behind a
// TLS proxy too, and a Host that is not plain URL characters is refused
// rather than written into a shell script.
func TestConnectScriptDefaultsToItsOwnAddress(t *testing.T) {
	for _, c := range []struct{ host, proto, want string }{
		{"127.0.0.1:8899", "", "DEFAULT_API_URL='http://127.0.0.1:8899/v1'\n"},
		{"taskloom.example.com", "https", "DEFAULT_API_URL='https://taskloom.example.com/v1'\n"},
		{"[::1]:8090", "", "DEFAULT_API_URL='http://[::1]:8090/v1'\n"},
	} {
		r := httptest.NewRequest("GET", "/v1/connect.sh", nil)
		r.Host = c.host
		if c.proto != "" {
			r.Header.Set("X-Forwarded-Proto", c.proto)
		}
		w := httptest.NewRecorder()
		serveConnectScript(w, r)
		body := w.Body.String()
		if w.Code != 200 || !strings.Contains(body, c.want) || strings.Contains(body, scriptDefaultLine) || !strings.HasPrefix(body, "#!/bin/sh\n") {
			t.Errorf("%s: status %d, default line missing or not replaced", c.host, w.Code)
		}
	}
	r := httptest.NewRequest("GET", "/v1/connect.sh", nil)
	r.Host = "x'$(id)"
	w := httptest.NewRecorder()
	serveConnectScript(w, r)
	if w.Code != 400 || strings.Contains(w.Body.String(), "#!/bin/sh") {
		t.Fatalf("unsafe host served a script: %d", w.Code)
	}
}

func TestCredentialDaysDefault(t *testing.T) {
	if !strings.Contains(connectScript, "DAYS=365 ") || !strings.Contains(connectScript, "|360|365)") {
		t.Fatal("connect script must default to 365 days and accept the previous maximum")
	}
	if !strings.Contains(string(page), "days.value = '365'") || !strings.Contains(string(page), "360, 365]") {
		t.Fatal("credential lifetime picker must offer and default to 365 days")
	}
}

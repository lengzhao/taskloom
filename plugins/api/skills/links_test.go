package skills_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// tool calls one MCP tool as token and decodes its JSON text; isError
// results come back as their text.
func (f *fixture) tool(token, name string, args map[string]any, out any) (bool, string) {
	f.t.Helper()
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	req, _ := http.NewRequest("POST", f.srv.URL+"/v1/mcp", strings.NewReader(string(raw)))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	var rpc struct {
		Result struct {
			Content []struct{ Text string }
			IsError bool
		}
	}
	if err = json.NewDecoder(resp.Body).Decode(&rpc); err != nil || len(rpc.Result.Content) != 1 {
		f.t.Fatal("mcp", name, err, rpc)
	}
	text := rpc.Result.Content[0].Text
	if !rpc.Result.IsError && out != nil {
		if err = json.Unmarshal([]byte(text), out); err != nil {
			f.t.Fatal(err, text)
		}
	}
	return rpc.Result.IsError, text
}

type shelf struct {
	BaseURL    string `json:"base_url"`
	ExpiresAt  string `json:"expires_at"`
	NextCursor string `json:"next_cursor"`
	Skills     []struct {
		Name, Version, Description, SHA256, URL string
		Size                                    int64
	}
}

func get(t *testing.T, u string) (int, []byte) {
	t.Helper()
	resp, err := http.Get(u) // no credential: the signature is the authorization
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// An Agent finds approved skills over MCP, downloads one by its signed link
// without a credential, and reads its files without downloading.
func TestSkillShelfOverMCP(t *testing.T) {
	f := setup(t)
	zipped := skill(t, "deploy-check", "1.2.0", "Checks a staging deploy end to end.", "references/checklist.md", "scripts/run.sh")
	code, rel, body := f.publish(f.agent, "p1", zipped)
	if code != 200 {
		t.Fatal("publish", code, string(body))
	}

	// Unreviewed releases are neither listed nor readable.
	var s shelf
	if bad, text := f.tool(f.agent, "find_skills", nil, &s); bad || len(s.Skills) != 0 {
		t.Fatal("unreviewed listed", text)
	}
	if bad, _ := f.tool(f.agent, "read_skill_file", map[string]any{"name": "deploy-check"}, nil); !bad {
		t.Fatal("unreviewed readable")
	}
	if code := f.json("POST", "/admin/releases/"+rel.Ref+"/reviews", f.owner, "r1", map[string]string{"Verdict": "approved"}, nil); code != 200 {
		t.Fatal("approve", code)
	}

	if bad, text := f.tool(f.agent, "find_skills", map[string]any{"query": "staging deploy"}, &s); bad || len(s.Skills) != 1 {
		t.Fatal("find", text)
	}
	it := s.Skills[0]
	if s.BaseURL != f.srv.URL+"/v1" || s.ExpiresAt == "" || it.Name != "deploy-check" || it.Version != "1.2.0" || it.SHA256 != rel.Digest || it.Size != int64(len(zipped)) {
		t.Fatalf("shelf %+v", s)
	}
	code, got := get(t, s.BaseURL+it.URL)
	sum := sha256.Sum256(got)
	if code != 200 || hex.EncodeToString(sum[:]) != it.SHA256 {
		t.Fatal("signed download", code)
	}

	// Every grant field is bound by the signature.
	u, _ := url.Parse(s.BaseURL + it.URL)
	for field, value := range map[string]string{"sig": "AAAA", "s": "other", "e": "9999999999", "t": "elsewhere"} {
		q := u.Query()
		q.Set(field, value)
		if code, b := get(t, s.BaseURL+strings.SplitN(it.URL, "?", 2)[0]+"?"+q.Encode()); code != 401 || !strings.Contains(string(b), "skill_link_invalid") {
			t.Fatal("tampered", field, code, string(b))
		}
	}
	// Without a signature the route still needs a credential.
	if code, _ := get(t, s.BaseURL+strings.SplitN(it.URL, "?", 2)[0]); code != 401 {
		t.Fatal("unsigned anonymous", code)
	}

	// Visibility still applies to finding: the skill is private to its owner.
	if bad, text := f.tool(f.other, "find_skills", nil, &s); bad || len(s.Skills) != 0 {
		t.Fatal("private listed to other", text)
	}

	var file struct {
		Name, Version, Path, Text, Message string
		Files                              []struct{ Path string }
	}
	if bad, text := f.tool(f.agent, "read_skill_file", map[string]any{"name": "deploy-check"}, &file); bad || !strings.Contains(file.Text, "# deploy-check") || len(file.Files) != 3 {
		t.Fatal("read SKILL.md", text)
	}
	if bad, text := f.tool(f.agent, "read_skill_file", map[string]any{"name": "deploy-check", "path": "references/checklist.md"}, &file); bad || file.Text != "references/checklist.md" {
		t.Fatal("read reference", text)
	}
	for _, p := range []string{"../deploy-check/SKILL.md", "/etc/passwd", "missing.md"} {
		if bad, _ := f.tool(f.agent, "read_skill_file", map[string]any{"name": "deploy-check", "path": p}, nil); !bad {
			t.Fatal("path accepted", p)
		}
	}

	// Archiving stops an outstanding link.
	if code := f.json("POST", "/capabilities/"+rel.CapabilityID+"/archive", f.agent, "a1", nil, nil); code != 200 {
		t.Fatal("archive", code)
	}
	if code, _ := get(t, s.BaseURL+it.URL); code != 404 {
		t.Fatal("archived link", code)
	}
}

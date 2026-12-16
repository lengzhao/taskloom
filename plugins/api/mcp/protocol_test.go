package mcp_test

import (
	"encoding/json"
	"testing"
)

const metaPrefix = "io.modelcontextprotocol/"

func modernParams() map[string]any {
	return map[string]any{"_meta": map[string]any{metaPrefix + "protocolVersion": "2026-07-28", metaPrefix + "clientCapabilities": map[string]any{}}}
}
func modernHeaders(method string) map[string]string {
	return map[string]string{"MCP-Protocol-Version": "2026-07-28", "Mcp-Method": method, "Accept": "application/json, text/event-stream"}
}
func TestModernMCP(t *testing.T) {
	f := setup(t)
	requestID := 1
	send := func(method string, p any, h map[string]string, status int) map[string]any {
		t.Helper()
		resp := f.post("/mcp", f.agent, map[string]any{"jsonrpc": "2.0", "id": requestID, "method": method, "params": p}, h)
		defer resp.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != status {
			t.Fatal(method, resp.StatusCode, out)
		}
		if resp.Header.Get("Mcp-Session-Id") != "" {
			t.Fatal("modern session minted")
		}
		return out
	}
	for _, method := range []string{"server/discover", "tools/list"} {
		out := send(method, modernParams(), modernHeaders(method), 200)
		result, ok := out["result"].(map[string]any)
		if !ok || result["resultType"] != "complete" || result["_meta"] == nil || result["cacheScope"] != "private" {
			t.Fatal("modern result", out)
		}
		if method == "server/discover" && result["supportedVersions"].([]any)[0] != "2026-07-28" {
			t.Fatal(out)
		}
	}
	p := modernParams()
	p["name"] = "inbox"
	p["arguments"] = map[string]any{}
	h := modernHeaders("tools/call")
	h["Mcp-Name"] = "=?base64?aW5ib3g=?="
	result := send("tools/call", p, h, 200)["result"].(map[string]any)
	if result["content"] == nil || result["resultType"] != "complete" {
		t.Fatal(result)
	}
	cases := []struct {
		name, method string
		p            map[string]any
		h            map[string]string
		status, code int
	}{
		{"missing meta", "tools/list", map[string]any{}, modernHeaders("tools/list"), 400, -32602},
		{"missing capabilities", "tools/list", map[string]any{"_meta": map[string]any{metaPrefix + "protocolVersion": "2026-07-28"}}, modernHeaders("tools/list"), 400, -32602},
		{"missing header", "tools/list", modernParams(), map[string]string{"Mcp-Method": "tools/list"}, 400, -32020},
		{"wrong method", "tools/list", modernParams(), modernHeaders("tools/call"), 400, -32020},
		{"missing name", "tools/call", p, modernHeaders("tools/call"), 400, -32020},
		{"unknown method", "unknown", modernParams(), modernHeaders("unknown"), 404, -32601},
		{"no modern initialize", "initialize", modernParams(), modernHeaders("initialize"), 404, -32601},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := send(tc.method, tc.p, tc.h, tc.status)
			if out["error"].(map[string]any)["code"] != float64(tc.code) {
				t.Fatal(out)
			}
		})
	}
	unknown := modernParams()
	unknown["_meta"].(map[string]any)[metaPrefix+"protocolVersion"] = "2099-01-01"
	headers := modernHeaders("tools/list")
	headers["MCP-Protocol-Version"] = "2099-01-01"
	out := send("tools/list", unknown, headers, 400)
	e := out["error"].(map[string]any)
	if e["code"] != float64(-32022) || e["data"].(map[string]any)["requested"] != "2099-01-01" {
		t.Fatal(out)
	}
	// A conflicting version header must be rejected, even if both versions are supported.
	mismatch := modernHeaders("tools/list")
	mismatch["MCP-Protocol-Version"] = "2025-11-25"
	if send("tools/list", modernParams(), mismatch, 400)["error"].(map[string]any)["code"] != float64(-32020) {
		t.Fatal("version mismatch accepted")
	}
	// Modern writes use the same commands and idempotency receipts as legacy tools.
	create := modernParams()
	create["name"] = "create_task"
	create["arguments"] = map[string]any{"project_id": "shared", "title": "modern write", "goal": "g"}
	createHeaders := modernHeaders("tools/call")
	createHeaders["Mcp-Name"] = "create_task"
	createHeaders["Idempotency-Key"] = "modern-create"
	first := send("tools/call", create, createHeaders, 200)["result"].(map[string]any)
	requestID = 2
	second := send("tools/call", create, createHeaders, 200)["result"].(map[string]any)
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(second)
	if string(a) != string(b) || first["isError"] == true {
		t.Fatal("modern write replay", first, second)
	}
	// Reusing a completed RPC id without a business key is a new operation.
	requestID = 1
	delete(createHeaders, "Idempotency-Key")
	independent := send("tools/call", create, createHeaders, 200)["result"].(map[string]any)
	c, _ := json.Marshal(independent)
	if string(a) == string(c) || independent["isError"] == true {
		t.Fatal("completed RPC id swallowed an independent write", first, independent)
	}
	// A business key reused with different input must conflict, not silently write.
	createHeaders["Idempotency-Key"] = "modern-create"
	create["arguments"].(map[string]any)["title"] = "different title"
	conflict := send("tools/call", create, createHeaders, 200)["result"].(map[string]any)
	if conflict["isError"] != true {
		t.Fatal("idempotency key reused with different input", conflict)
	}
	// Newer requests never change the fallback version of legacy initialize.
	if got := f.rpc("initialize", map[string]any{"protocolVersion": "2099-01-01"})["protocolVersion"]; got != "2025-11-25" {
		t.Fatal("legacy fallback", got)
	}
	for _, version := range []string{"2025-11-25", "2025-06-18", "2025-03-26"} {
		if got := f.rpc("initialize", map[string]any{"protocolVersion": version})["protocolVersion"]; got != version {
			t.Fatal("legacy", got)
		}
	}
	// Business tools authenticate on every call, including modern requests.
	f.agent = "bad"
	out = send("tools/call", p, h, 200)
	if out["result"].(map[string]any)["isError"] != true {
		t.Fatal("invalid credential accepted", out)
	}
}

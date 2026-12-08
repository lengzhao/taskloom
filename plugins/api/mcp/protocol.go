package mcp

import (
	"encoding/base64"
	"encoding/json"
	"mime"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"
)

const modernVersion = "2026-07-28"
const metaPrefix = "io.modelcontextprotocol/"

func supportedVersions() []string { return append([]string{modernVersion}, protocolVersions...) }

// protocol checks the per-request envelope before dispatch. It carries no
// client state across requests; a legacy initialize still negotiates only legacy versions.
func protocol(r *http.Request, msg rpcMessage) (modern bool, problem *rpcError) {
	header := strings.Trim(r.Header.Get("MCP-Protocol-Version"), " \t")
	var params struct {
		Meta map[string]json.RawMessage `json:"_meta"`
		Name string                     `json:"name"`
		URI  string                     `json:"uri"`
	}
	_ = json.Unmarshal(msg.Params, &params)
	rawVersion, claimed := params.Meta[metaPrefix+"protocolVersion"]
	version := ""
	if claimed && (json.Unmarshal(rawVersion, &version) != nil || version == "") {
		return true, &rpcError{Code: -32602, Message: "params._meta protocolVersion must be a nonempty string"}
	}
	modern = (claimed && version >= modernVersion) || header >= modernVersion
	if claimed && header != "" && version != header {
		return modern, &rpcError{Code: -32020, Message: "MCP-Protocol-Version does not match params._meta"}
	}
	requested := header
	if claimed {
		requested = version
	}
	if requested != "" && !slices.Contains(supportedVersions(), requested) {
		return true, &rpcError{Code: -32022, Message: "Unsupported protocol version", Data: map[string]any{"supported": supportedVersions(), "requested": requested}}
	}
	if !modern {
		return false, nil
	}
	// Notifications have no per-request metadata requirements in this revision.
	if len(msg.ID) == 0 {
		return true, nil
	}
	if !claimed {
		return true, &rpcError{Code: -32602, Message: "params._meta protocolVersion is required"}
	}
	var caps map[string]json.RawMessage
	rawCaps := params.Meta[metaPrefix+"clientCapabilities"]
	if json.Unmarshal(rawCaps, &caps) != nil || caps == nil {
		return true, &rpcError{Code: -32602, Message: "params._meta clientCapabilities must be an object"}
	}
	if raw, ok := params.Meta[metaPrefix+"clientInfo"]; ok {
		var info struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		}
		if json.Unmarshal(raw, &info) != nil || info.Name == "" || info.Version == "" {
			return true, &rpcError{Code: -32602, Message: "clientInfo needs name and version"}
		}
	}
	if header != version || strings.Trim(r.Header.Get("Mcp-Method"), " \t") != msg.Method {
		return true, &rpcError{Code: -32020, Message: "MCP-Protocol-Version and Mcp-Method must match the request"}
	}
	field := ""
	switch msg.Method {
	case "tools/call", "prompts/get":
		field = params.Name
	case "resources/read":
		field = params.URI
	}
	if msg.Method == "tools/call" || msg.Method == "prompts/get" || msg.Method == "resources/read" {
		name, ok := decodeHeader(r.Header.Get("Mcp-Name"))
		if !ok || name != field {
			return true, &rpcError{Code: -32020, Message: "Mcp-Name must match the request name or uri"}
		}
	}
	return true, nil
}

func decodeHeader(value string) (string, bool) {
	if value == "" {
		return "", false
	}
	value = strings.Trim(value, " \t")
	for _, c := range []byte(value) {
		if c != 9 && (c < 32 || c > 126) {
			return "", false
		}
	}
	if strings.HasPrefix(value, "=?base64?") && strings.HasSuffix(value, "?=") {
		raw, err := base64.StdEncoding.DecodeString(value[len("=?base64?") : len(value)-2])
		return string(raw), err == nil && utf8.Valid(raw)
	}
	return value, true
}

func writeProtocolError(w http.ResponseWriter, id json.RawMessage, status int, problem *rpcError) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	writeRPC(w, rpcResponse{JSONRPC: "2.0", ID: id, Error: problem})
}

func (m *Module) serveModern(w http.ResponseWriter, r *http.Request, msg rpcMessage, token string) {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" {
		writeProtocolError(w, msg.ID, http.StatusUnsupportedMediaType, &rpcError{Code: -32600, Message: "send application/json"})
		return
	}
	if len(msg.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	var response rpcResponse
	switch msg.Method {
	case "server/discover":
		response = rpcResponse{JSONRPC: "2.0", ID: msg.ID, Result: map[string]any{"supportedVersions": supportedVersions(), "capabilities": map[string]any{"tools": map[string]any{}}, "instructions": m.instructions()}}
	case "tools/list", "tools/call":
		// The shared command adapter retains authorization and idempotency.
		operationKey := r.Header.Get("Idempotency-Key")
		if operationKey == "" {
			operationKey = newSession()
		}
		response = m.handle(r.Context(), call{token: token, operationKey: operationKey, request: msg.ID, baseURL: baseURL(r)}, msg)
	default:
		writeProtocolError(w, msg.ID, http.StatusNotFound, &rpcError{Code: -32601, Message: "method not found: " + msg.Method})
		return
	}
	if response.Error != nil {
		writeProtocolError(w, msg.ID, http.StatusBadRequest, response.Error)
		return
	}
	result := response.Result.(map[string]any)
	result["resultType"] = "complete"
	result["_meta"] = map[string]any{metaPrefix + "serverInfo": map[string]any{"name": "taskloom", "version": serverVersion}}
	if msg.Method == "server/discover" || msg.Method == "tools/list" {
		result["ttlMs"] = 60000
		result["cacheScope"] = "private"
	}
	writeRPC(w, response)
}

func validRequestID(raw json.RawMessage) bool {
	var id any
	if json.Unmarshal(raw, &id) != nil {
		return false
	}
	switch v := id.(type) {
	case string:
		return true
	case float64:
		return v == float64(int64(v))
	}
	return false
}

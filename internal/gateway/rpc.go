//go:build unix

package gateway

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"
)

const (
	// ErrCodeInvalidParams is the JSON-RPC / MCP error code for invalid params or disallowed tools.
	ErrCodeInvalidParams int64 = -32602
	// ErrCodeMethodNotFound is the JSON-RPC error code for unsupported or out-of-scope methods.
	ErrCodeMethodNotFound int64 = -32601
	// ErrCodeInternal is the JSON-RPC error code for internal gateway/server failures.
	ErrCodeInternal int64 = -32603
)

// RPCMessage holds the inspected fields of a single JSON-RPC 2.0 message posted
// to the gateway, together with its canonicalized JSON bytes so what was checked
// is exactly what is forwarded upstream.
type RPCMessage struct {
	ID        any
	HasID     bool
	Method    string
	HasMethod bool
	Tool      string
	HasTool   bool
	Canonical []byte
	Parsed    map[string]any
}

// IsRequest reports whether the message has both an id and a method.
func (m *RPCMessage) IsRequest() bool {
	return m != nil && m.HasID && m.HasMethod
}

// ReadRPC parses and validates one JSON-RPC message from body.
// Batches, non-object bodies, non-string methods, notifications with an id, and
// tools/call requests without params.name are all rejected.
func ReadRPC(body []byte) (*RPCMessage, error) {
	var raw any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, errors.New("the body isn't JSON")
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("send one JSON-RPC message per request; batches aren't supported")
	}

	var method string
	var hasMethod bool
	if mVal, exists := obj["method"]; exists {
		ms, isStr := mVal.(string)
		if !isStr {
			return nil, errors.New("a message's method must be a string")
		}
		method = ms
		hasMethod = true
	}

	idVal, hasID := obj["id"]
	if hasMethod && strings.HasPrefix(method, "notifications/") && hasID {
		return nil, errors.New("a notification carries no id")
	}

	var tool string
	var hasTool bool
	if hasMethod && method == "tools/call" {
		if params, isMap := obj["params"].(map[string]any); isMap {
			if name, isStr := params["name"].(string); isStr {
				tool = name
				hasTool = true
			}
		}
		if !hasTool {
			return nil, errors.New("tools/call needs params.name")
		}
	}

	canonical, err := json.Marshal(obj)
	if err != nil {
		return nil, errors.New("the body isn't JSON")
	}
	return &RPCMessage{
		ID:        idVal,
		HasID:     hasID,
		Method:    method,
		HasMethod: hasMethod,
		Tool:      tool,
		HasTool:   hasTool,
		Canonical: canonical,
		Parsed:    obj,
	}, nil
}

// ScopedMethodAllowed reports whether a server with a `tools` allowlist may
// accept the given JSON-RPC method (handshake, discovery, pings, notifications,
// replies to server-initiated requests, and tool methods).
func ScopedMethodAllowed(method string, hasMethod bool) bool {
	if !hasMethod {
		return true
	}
	switch method {
	case "initialize", "ping", "tools/list", "tools/call", "server/discover":
		return true
	default:
		return strings.HasPrefix(method, "notifications/")
	}
}

// decodeSEPHeaderText decodes a SEP-2243 header value: either plain text or
// `=?base64?<standard base64>?=`.
func decodeSEPHeaderText(val string) (string, bool) {
	if inner, ok := strings.CutPrefix(val, "=?base64?"); ok {
		if b64, ok2 := strings.CutSuffix(inner, "?="); ok2 {
			decoded, err := base64.StdEncoding.DecodeString(b64)
			if err != nil || !utf8.Valid(decoded) {
				return "", false
			}
			return string(decoded), true
		}
	}
	return val, true
}

// HeadersAgree reports whether any Mcp-Method and (for tools/call) Mcp-Name
// headers present match the parsed JSON-RPC body. Each header may appear at
// most once.
func HeadersAgree(headers http.Header, msg *RPCMessage) bool {
	checkOne := func(canonicalKey string, want string, wantPresent bool) bool {
		vals := headers.Values(canonicalKey)
		switch len(vals) {
		case 0:
			return true
		case 1:
			if !wantPresent {
				return false
			}
			got, ok := decodeSEPHeaderText(vals[0])
			return ok && got == want
		default:
			return false
		}
	}
	if !checkOne("Mcp-Method", msg.Method, msg.HasMethod) {
		return false
	}
	if msg.HasTool && !checkOne("Mcp-Name", msg.Tool, true) {
		return false
	}
	return true
}

// RPCError builds a JSON-RPC 2.0 error object.
func RPCError(id any, code int64, message string) map[string]any {
	return map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	}
}

// FilterTools removes tools rejected by allowed from a parsed tools/list result in place.
func FilterTools(msg map[string]any, allowed func(string) bool) {
	if msg == nil {
		return
	}
	result, ok := msg["result"].(map[string]any)
	if !ok {
		return
	}
	tools, ok := result["tools"].([]any)
	if !ok {
		return
	}
	kept := make([]any, 0, len(tools))
	for _, item := range tools {
		obj, isObj := item.(map[string]any)
		if !isObj {
			continue
		}
		name, isStr := obj["name"].(string)
		if isStr && allowed(name) {
			kept = append(kept, item)
		}
	}
	result["tools"] = kept
}

// FilterBody filters a tools/list response encoded as JSON or SSE
// (text/event-stream). Unparseable payloads are replaced with a JSON-RPC error
// and never forwarded unfiltered.
func FilterBody(body []byte, sse bool, allowed func(string) bool) []byte {
	marshalErr := func() []byte {
		b, err := json.Marshal(RPCError(nil, ErrCodeInternal, "The server's tool list wasn't JSON."))
		if err != nil {
			return nil
		}
		return b
	}
	if !sse {
		var parsed map[string]any
		if err := json.Unmarshal(body, &parsed); err != nil || parsed == nil {
			return marshalErr()
		}
		FilterTools(parsed, allowed)
		out, err := json.Marshal(parsed)
		if err != nil {
			return marshalErr()
		}
		return out
	}

	text := strings.ReplaceAll(string(body), "\r\n", "\n")
	var out strings.Builder
	out.Grow(len(text))
	for _, event := range strings.Split(text, "\n\n") {
		if strings.TrimSpace(event) == "" {
			continue
		}
		var dataLines []string
		for _, line := range strings.Split(event, "\n") {
			if rest, isData := strings.CutPrefix(line, "data:"); isData {
				rest = strings.TrimPrefix(rest, " ")
				dataLines = append(dataLines, rest)
			} else {
				out.WriteString(line)
				out.WriteByte('\n')
			}
		}
		if len(dataLines) > 0 {
			joined := strings.Join(dataLines, "\n")
			var rewritten string
			var parsed map[string]any
			if err := json.Unmarshal([]byte(joined), &parsed); err == nil && parsed != nil {
				FilterTools(parsed, allowed)
				if b, mErr := json.Marshal(parsed); mErr == nil {
					rewritten = string(b)
				}
			} else if strings.TrimSpace(joined) == "" {
				rewritten = ""
			} else {
				rewritten = string(marshalErr())
			}
			out.WriteString("data: ")
			out.WriteString(rewritten)
			out.WriteByte('\n')
		}
		out.WriteByte('\n')
	}
	return []byte(out.String())
}

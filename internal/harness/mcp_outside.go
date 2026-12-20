package harness

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/secret"
)

// OutsideFile pairs a harness kind with a home-relative MCP config file Mixtape scans read-only.
type OutsideFile struct {
	Kind Kind
	File string
}

// OutsideFiles lists every harness MCP config file scanned for outside servers.
var OutsideFiles = []OutsideFile{
	{HarnessClaudeCode, ".claude.json"},
	{HarnessClaudeDesktop, ClaudeDesktopMCPConfig},
	{HarnessCodex, ".codex/config.toml"},
	{HarnessOpenCode, ".config/opencode/opencode.jsonc"},
	{HarnessOpenCode, ".config/opencode/opencode.json"},
	{HarnessPi, ".pi/agent/mcp.json"},
	{HarnessAntigravity, ".gemini/config/mcp_config.json"},
	{HarnessCursor, ".cursor/mcp.json"},
	{HarnessGemini, ".gemini/settings.json"},
	{HarnessCopilot, ".copilot/mcp-config.json"},
	{HarnessAmp, ".config/amp/settings.json"},
	{HarnessMuse, ".config/muse/settings.json"},
	{HarnessGrok, ".grok/config.toml"},
	{HarnessT3, ".t3/userdata/settings.json"},
}

// FoundServer describes one MCP server discovered outside Mixtape in a harness config.
// Secret values are never retained: when KeyHeld is true, Command, Args, and Env values are cleared.
type FoundServer struct {
	Name       string
	Remote     bool
	Transport  OutsideMCPTransport
	KeyHeld    bool
	Command    string
	Args       []string
	Env        map[string]string
	URL        string
	HasURL     bool
	SecretKeys []string
	Shown      string
}

func jsonStringSlice(v *JSONValue) []string {
	arr, ok := v.AsArray()
	if !ok {
		return nil
	}
	out := make([]string, len(arr))
	for i, x := range arr {
		if s, okS := x.AsString(); okS {
			out[i] = s
		} else {
			out[i] = x.EncodeCompact()
		}
	}
	return out
}

func jsonStringMap(v *JSONValue) map[string]string {
	obj, ok := v.AsObject()
	if !ok {
		return make(map[string]string)
	}
	out := make(map[string]string, obj.Len())
	for _, m := range obj.Members {
		if s, okS := m.Value.AsString(); okS {
			out[m.Key] = s
		} else {
			out[m.Key] = m.Value.EncodeCompact()
		}
	}
	return out
}

func buildFoundServer(
	name string,
	command string,
	args []string,
	env map[string]string,
	url string,
	hasURL bool,
	headers map[string]string,
	needsToken bool,
	transportHint string,
	extraSecretKeys []string,
) FoundServer {
	var urlRedacted RedactedURL
	urlHasSecret := false
	if hasURL {
		urlRedacted = RedactMCPURL(url)
		urlHasSecret = secret.LooksLikeSecret(url) || urlRedacted.HadSecret
	}

	var secretKeys []string
	for k, v := range env {
		if secret.InEnv(k, v) && !secret.KeyLikeName(k) && !secret.LooksLikeSecret(k) {
			secretKeys = append(secretKeys, k)
		}
	}
	for k, v := range headers {
		if (secret.IsName(k) || secret.LooksLikeSecret(v)) && !secret.KeyLikeName(k) && !secret.LooksLikeSecret(k) {
			secretKeys = append(secretKeys, k)
		}
	}
	for _, k := range extraSecretKeys {
		if k != "" && !secret.KeyLikeName(k) && !secret.LooksLikeSecret(k) {
			secretKeys = append(secretKeys, k)
		}
	}
	slices.Sort(secretKeys)
	secretKeys = slices.Compact(secretKeys)

	argHoldsSecret := false
	for _, a := range args {
		if CommandHoldsSecret(a) {
			argHoldsSecret = true
			break
		}
	}
	envHasSecret := false
	for k, v := range env {
		if secret.InEnv(k, v) {
			envHasSecret = true
			break
		}
	}
	headerHasSecret := false
	for k, v := range headers {
		if secret.IsName(k) || secret.LooksLikeSecret(v) {
			headerHasSecret = true
			break
		}
	}

	keyHeld := needsToken ||
		secret.LooksLikeSecret(command) ||
		CommandHoldsSecret(command) ||
		secret.InCommand(command, args) ||
		argHoldsSecret ||
		envHasSecret ||
		headerHasSecret ||
		urlHasSecret

	remote := hasURL && command == ""
	safeURL := ""
	hasSafeURL := false
	if remote && urlRedacted.HasURL {
		safeURL = urlRedacted.URL
		hasSafeURL = true
	}

	transport := TransportStdio
	if remote {
		if strings.EqualFold(transportHint, "sse") || (hasSafeURL && strings.HasSuffix(safeURL, "/sse")) {
			transport = TransportSSE
		} else {
			transport = TransportHTTP
		}
	}

	var shown string
	if remote {
		if hasSafeURL {
			shown = safeURL
		} else {
			shown = "a remote server"
		}
	} else if keyHeld {
		shown = commandOnly(command)
	} else {
		masked := secret.MaskCommand(command, args)
		parts := make([]string, 0, 1+len(masked))
		parts = append(parts, command)
		parts = append(parts, masked...)
		shown = strings.Join(parts, " ")
	}

	if keyHeld {
		cleanEnv := make(map[string]string)
		for k := range env {
			if !secret.KeyLikeName(k) {
				cleanEnv[k] = ""
			}
		}
		return FoundServer{
			Name:       name,
			Remote:     remote,
			Transport:  transport,
			KeyHeld:    true,
			Env:        cleanEnv,
			URL:        safeURL,
			HasURL:     hasSafeURL,
			SecretKeys: secretKeys,
			Shown:      shown,
		}
	}
	if remote {
		return FoundServer{
			Name:       name,
			Remote:     true,
			Transport:  transport,
			KeyHeld:    false,
			Env:        make(map[string]string),
			URL:        safeURL,
			HasURL:     hasSafeURL,
			SecretKeys: secretKeys,
			Shown:      shown,
		}
	}
	return FoundServer{
		Name:       name,
		Remote:     false,
		Transport:  transport,
		KeyHeld:    false,
		Command:    command,
		Args:       args,
		Env:        env,
		URL:        safeURL,
		HasURL:     hasSafeURL,
		SecretKeys: secretKeys,
		Shown:      shown,
	}
}

func commandOnly(command string) string {
	if secret.LooksLikeSecret(command) {
		return ""
	}
	if CommandHoldsSecret(command) {
		fields := strings.Fields(command)
		if len(fields) == 0 {
			return ""
		}
		first := fields[0]
		if first == "" || secret.LooksLikeSecret(first) || CommandHoldsSecret(first) {
			return ""
		}
		return first
	}
	return command
}

func outsideFromJSONMap(m *OrderedObject, skip []string) []FoundServer {
	var out []FoundServer
	for _, entry := range m.Members {
		if slices.Contains(skip, entry.Key) {
			continue
		}
		o, ok := entry.Value.AsObject()
		if !ok {
			continue
		}
		command, _ := o.Get("command").AsString()
		urlVal := o.Get("url")
		if urlVal == nil {
			urlVal = o.Get("serverUrl")
		}
		if urlVal == nil {
			urlVal = o.Get("httpUrl")
		}
		url, hasURL := urlVal.AsString()
		tVal := o.Get("type")
		if tVal == nil {
			tVal = o.Get("transport")
		}
		transportHint, _ := tVal.AsString()
		out = append(out, buildFoundServer(
			entry.Key,
			command,
			jsonStringSlice(o.Get("args")),
			jsonStringMap(o.Get("env")),
			url,
			hasURL,
			jsonStringMap(o.Get("headers")),
			false,
			transportHint,
			nil,
		))
	}
	return out
}

// OutsideServers reads non-Mixtape MCP servers from kind's config file bytes.
func OutsideServers(kind Kind, file string, data []byte) []FoundServer {
	return OutsideServersKnown(kind, file, data, nil)
}

// OutsideServersKnown reads non-Mixtape MCP servers, skipping entries matched by known fingerprints.
func OutsideServersKnown(kind Kind, file string, data []byte, known Known) []FoundServer {
	switch kind {
	case HarnessCodex, HarnessGrok:
		return outsideTOMLServers(data, known)
	case HarnessOpenCode:
		return outsideOpenCodeServers(data)
	case HarnessT3:
		return outsideT3Servers(data, known)
	case HarnessClaudeDesktop:
		return outsideClaudeDesktopServers(data, known)
	case HarnessAmp:
		doc := parseJSONObjectOpt(data)
		if doc == nil {
			return nil
		}
		m, ok := doc.Get("amp.mcpServers").AsObject()
		if !ok {
			return nil
		}
		return outsideFromJSONMap(m, nil)
	case HarnessClaudeCode, HarnessPi, HarnessAntigravity, HarnessMuse, HarnessCursor, HarnessGemini, HarnessCopilot, HarnessKiro, HarnessHerdr:
		doc := parseJSONObjectOpt(data)
		if doc == nil {
			return nil
		}
		var skip []string
		if !strings.HasSuffix(file, ".claude.json") {
			skip = jsonStringSlice(doc.Get(mcpJSONRecordKey))
		}
		m, ok := doc.Get(mcpJSONKey).AsObject()
		if !ok {
			return nil
		}
		return outsideFromJSONMap(m, skip)
	}
	return []FoundServer{}
}

func outsideClaudeDesktopServers(data []byte, known Known) []FoundServer {
	doc := parseJSONObjectOpt(data)
	if doc == nil {
		return nil
	}
	servers, ok := doc.Get(mcpJSONKey).AsObject()
	if !ok {
		return nil
	}
	var skip []string
	for _, m := range servers.Members {
		if claudeDesktopMatchesKnown(m.Key, m.Value, known) {
			skip = append(skip, m.Key)
		}
	}
	return outsideFromJSONMap(servers, skip)
}

func outsideT3Servers(data []byte, known Known) []FoundServer {
	doc := parseJSONObjectOpt(data)
	if doc == nil {
		return nil
	}
	servers, ok := doc.Get(mcpJSONKey).AsObject()
	if !ok {
		return nil
	}
	var out []FoundServer
	for _, sm := range servers.Members {
		if t3MatchesKnown(sm.Key, sm.Value, known) {
			continue
		}
		obj, okObj := sm.Value.AsObject()
		if !okObj {
			continue
		}
		if en, okEn := obj.Get("enabled").AsBool(); okEn && !en {
			continue
		}
		transport, okT := obj.Get("transport").AsObject()
		if !okT {
			continue
		}
		if tType, okType := transport.Get("type").AsString(); !okType || tType != "stdio" {
			continue
		}
		command, okCmd := transport.Get("command").AsString()
		if !okCmd || command == "" {
			continue
		}
		args := jsonStringSlice(transport.Get("args"))
		needsToken := false
		var sensitiveKeys []string
		env := make(map[string]string)
		if arr, okArr := transport.Get("env").AsArray(); okArr {
			for _, item := range arr {
				pair, okP := item.AsObject()
				if !okP {
					continue
				}
				k, okK := pair.Get("name").AsString()
				if !okK {
					continue
				}
				sens, _ := pair.Get("sensitive").AsBool()
				redacted, _ := pair.Get("valueRedacted").AsBool()
				isSens := sens || redacted || pair.Has("storedAs")
				if isSens {
					needsToken = true
					sensitiveKeys = append(sensitiveKeys, k)
				}
				v := ""
				if rawV := pair.Get("value"); rawV != nil {
					if s, okS := rawV.AsString(); okS {
						v = s
					} else {
						v = rawV.EncodeCompact()
					}
				}
				env[k] = v
			}
		}
		out = append(out, buildFoundServer(
			sm.Key,
			command,
			args,
			env,
			"",
			false,
			nil,
			needsToken,
			"stdio",
			sensitiveKeys,
		))
	}
	return out
}

func outsideTOMLServers(data []byte, known Known) []FoundServer {
	if !utf8.Valid(data) {
		return nil
	}
	doc, err := parseTOMLDoc(string(data))
	if err != nil {
		return nil
	}
	ours := managedCodexMCPKnown(data, known)

	// Collect all servers under [mcp_servers.<name>] and their subtables (env, http_headers, headers, env_http_headers).
	type rawTOMLSrv struct {
		name      string
		mainSec   *tomlSection
		subtables map[string]*tomlSection
	}
	var order []string
	byName := make(map[string]*rawTOMLSrv)
	for _, sec := range doc.sections {
		if sec.isArray || len(sec.path) < 2 || sec.path[0] != codexMCPKey {
			continue
		}
		name := sec.path[1]
		srv, ok := byName[name]
		if !ok {
			srv = &rawTOMLSrv{name: name, subtables: make(map[string]*tomlSection)}
			byName[name] = srv
			order = append(order, name)
		}
		if len(sec.path) == 2 {
			srv.mainSec = sec
		} else if len(sec.path) == 3 {
			srv.subtables[sec.path[2]] = sec
		}
	}

	readMap := func(srv *rawTOMLSrv, key string) map[string]string {
		out := make(map[string]string)
		if srv.mainSec != nil {
			if kvs, ok := srv.mainSec.getSubtableKeys(key); ok {
				for _, kv := range kvs {
					if len(kv.key) == 1 {
						out[kv.key[0]] = kv.val.displayString()
					}
				}
			}
		}
		if sub, ok := srv.subtables[key]; ok {
			for _, kv := range sub.entries {
				if len(kv.key) == 1 {
					out[kv.key[0]] = kv.val.displayString()
				}
			}
		}
		return out
	}

	var out []FoundServer
	for _, name := range order {
		if slices.Contains(ours, name) {
			continue
		}
		srv, okSrv := byName[name]
		if !okSrv || srv == nil {
			continue
		}
		getStr := func(k string) (string, bool) {
			if srv.mainSec == nil {
				return "", false
			}
			v, ok := srv.mainSec.getKey(k)
			if !ok {
				return "", false
			}
			return v.asStr()
		}
		hasField := func(k string) bool {
			if _, ok := srv.subtables[k]; ok {
				return true
			}
			if srv.mainSec == nil {
				return false
			}
			if _, ok := srv.mainSec.getKey(k); ok {
				return true
			}
			_, okSub := srv.mainSec.getSubtableKeys(k)
			return okSub
		}
		command, _ := getStr("command")
		var args []string
		if srv.mainSec != nil {
			if av, ok := srv.mainSec.getKey("args"); ok {
				if arr, okA := av.asArray(); okA {
					args = make([]string, len(arr))
					for i, elem := range arr {
						args[i] = elem.displayString()
					}
				}
			}
		}
		headers := readMap(srv, "http_headers")
		for k, v := range readMap(srv, "headers") {
			headers[k] = v
		}
		var extraSecretKeys []string
		if v, ok := getStr("bearer_token_env_var"); ok {
			extraSecretKeys = append(extraSecretKeys, v)
		}
		if hasField("bearer_token") {
			extraSecretKeys = append(extraSecretKeys, "Authorization")
		}
		for k := range readMap(srv, "env_http_headers") {
			extraSecretKeys = append(extraSecretKeys, k)
		}
		needsToken := hasField("bearer_token_env_var") || hasField("bearer_token") || hasField("env_http_headers")
		url, hasURL := getStr("url")
		transportHint, _ := getStr("type")

		out = append(out, buildFoundServer(
			name,
			command,
			args,
			readMap(srv, "env"),
			url,
			hasURL,
			headers,
			needsToken,
			transportHint,
			extraSecretKeys,
		))
	}
	return out
}

func outsideOpenCodeServers(data []byte) []FoundServer {
	if !utf8.Valid(data) {
		return nil
	}
	text := string(data)
	ours := managedOpenCodeMCP(data)
	val, err := ParseStrictJSON([]byte(StripJSONC(text)))
	if err != nil {
		return nil
	}
	doc, ok := val.AsObject()
	if !ok {
		return nil
	}
	mcp, okM := doc.Get(openCodeMCPKey).AsObject()
	if !okM {
		return nil
	}
	var out []FoundServer
	for _, entry := range mcp.Members {
		if slices.Contains(ours, entry.Key) {
			continue
		}
		o, okO := entry.Value.AsObject()
		if !okO {
			continue
		}
		cmd := jsonStringSlice(o.Get("command"))
		command := ""
		var args []string
		if len(cmd) > 0 {
			command = cmd[0]
			args = cmd[1:]
		}
		url, hasURL := o.Get("url").AsString()
		transportHint, _ := o.Get("type").AsString()
		out = append(out, buildFoundServer(
			entry.Key,
			command,
			args,
			jsonStringMap(o.Get("environment")),
			url,
			hasURL,
			jsonStringMap(o.Get("headers")),
			false,
			transportHint,
			nil,
		))
	}
	return out
}

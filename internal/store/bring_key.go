package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/keystore"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// RefusedError reports why an outside MCP server's credential could not be extracted
// or quarantined safely. It never embeds secret values.
type RefusedError struct {
	Reason string
}

func (e *RefusedError) Error() string {
	return e.Reason
}

// BringKeyPlan describes a dry-run preview of moving one credential from an outside
// harness MCP config into the hub keystore without ever exposing the secret value.
type BringKeyPlan struct {
	Kind       kernel.HarnessKind
	File       string
	ServerName string
	KeyName    string
	EnvVar     string
	IsHeader   bool
	HeaderName string
	RemoteURL  string
	Editable   bool
	Notice     string
}

// EditableMCPConfig reports whether (kind, file) is one of the allowlisted outside
// MCP config files that Mixtape may safely strip an imported server entry from.
// Matches crates/mixtape-fs/src/bring_key.rs::editable (Mixtape never edits ~/.claude.json).
func EditableMCPConfig(kind kernel.HarnessKind, file string) bool {
	switch {
	case kind == kernel.HarnessPi && file == ".pi/agent/mcp.json":
		return true
	case kind == kernel.HarnessAntigravity && file == ".gemini/config/mcp_config.json":
		return true
	case kind == kernel.HarnessCodex && file == ".codex/config.toml":
		return true
	default:
		return false
	}
}

// ManualMCPCleanupNotice returns guidance when the source config file cannot be edited
// automatically (matching crates/mixtape-fs/src/bring_key.rs::manual_cleanup_notice).
func ManualMCPCleanupNotice(kind kernel.HarnessKind, file, name string) string {
	if EditableMCPConfig(kind, file) {
		return ""
	}
	if kind == kernel.HarnessClaudeCode {
		return fmt.Sprintf("Mixtape never edits ~/.claude.json. After importing, run claude mcp remove %s -s user (or remove %s from ~/.claude.json) so it doesn't run twice.", name, name)
	}
	if kind == kernel.HarnessOpenCode {
		return fmt.Sprintf("Mixtape leaves ~/%s untouched to preserve comments. Remove %s from ~/%s after syncing so it doesn't run twice.", file, name, file)
	}
	return fmt.Sprintf("Mixtape leaves ~/%s untouched. Remove %s from ~/%s after syncing so it doesn't run twice.", file, name, file)
}

// PlanBringKey inspects an outside harness MCP config for serverName and plans moving
// its secret into keystore entry keyName, without returning the secret bytes.
func PlanBringKey(home string, kind kernel.HarnessKind, file, serverName, keyName string) (*BringKeyPlan, error) {
	if !catalog.ValidKeyName(keyName) {
		return nil, &RefusedError{Reason: "invalid key name"}
	}
	extracted, err := extractOutsideServerSecret(home, kind, file, serverName)
	if err != nil {
		return nil, err
	}
	extracted.value.Zero()
	return &BringKeyPlan{
		Kind:       kind,
		File:       file,
		ServerName: serverName,
		KeyName:    keyName,
		EnvVar:     extracted.envVar,
		IsHeader:   extracted.isHeader,
		HeaderName: extracted.headerName,
		RemoteURL:  extracted.remoteURL,
		Editable:   EditableMCPConfig(kind, file),
		Notice:     ManualMCPCleanupNotice(kind, file, serverName),
	}, nil
}

// TakeBringKey extracts the single credential value from an outside harness MCP config
// as a zeroizable *crypto.SecretBytes without leaving secret text in logs or errors.
func TakeBringKey(home string, kind kernel.HarnessKind, file, serverName string) (*BringKeyPlan, *crypto.SecretBytes, error) {
	extracted, err := extractOutsideServerSecret(home, kind, file, serverName)
	if err != nil {
		return nil, nil, err
	}
	plan := &BringKeyPlan{
		Kind:       kind,
		File:       file,
		ServerName: serverName,
		EnvVar:     extracted.envVar,
		IsHeader:   extracted.isHeader,
		HeaderName: extracted.headerName,
		RemoteURL:  extracted.remoteURL,
		Editable:   EditableMCPConfig(kind, file),
		Notice:     ManualMCPCleanupNotice(kind, file, serverName),
	}
	return plan, extracted.value, nil
}

// SaveBroughtKey extracts a secret from an outside harness MCP config and writes it
// directly into the hub's keystore under keyName, zeroizing the in-memory copy on return.
// Secret bytes never enter any git repository or mcp.toml file.
func SaveBroughtKey(ks *keystore.Keystore, home string, kind kernel.HarnessKind, file, serverName, keyName string) (*BringKeyPlan, error) {
	if ks == nil {
		return nil, &RefusedError{Reason: "keystore is required"}
	}
	if !catalog.ValidKeyName(keyName) {
		return nil, &RefusedError{Reason: "invalid key name"}
	}
	plan, sec, err := TakeBringKey(home, kind, file, serverName)
	if err != nil {
		return nil, err
	}
	defer sec.Zero()
	if err := ks.Set(keyName, sec); err != nil {
		return nil, fmt.Errorf("store key in keystore: %w", err)
	}
	plan.KeyName = keyName
	return plan, nil
}

// WithoutMCPEntry removes serverName from an outside MCP config's JSON or TOML text,
// preserving unrelated entries and returning updated bytes plus whether anything changed.
func WithoutMCPEntry(kind kernel.HarnessKind, file string, data []byte, serverName string) ([]byte, bool, error) {
	if strings.HasSuffix(strings.ToLower(file), ".toml") {
		return withoutTOMLMCPEntry(data, serverName)
	}
	return withoutJSONMCPEntry(kind, data, serverName)
}

// WithoutMCPKey replaces any literal credential inside serverName's entry with a
// placeholder or removes the secret field so a backup/redacted copy never leaks keys.
func WithoutMCPKey(kind kernel.HarnessKind, file string, data []byte, serverName string) ([]byte, bool, error) {
	if strings.HasSuffix(strings.ToLower(file), ".toml") {
		return redactTOMLMCPKey(data, serverName)
	}
	return redactJSONMCPKey(kind, data, serverName)
}

// HoldsKey reports whether an outside MCP config entry for serverName holds a literal key.
func HoldsKey(home string, kind kernel.HarnessKind, file, serverName string) bool {
	extracted, err := extractOutsideServerSecret(home, kind, file, serverName)
	if err != nil {
		return false
	}
	extracted.value.Zero()
	return true
}

type extractedSecret struct {
	value      *crypto.SecretBytes
	envVar     string
	isHeader   bool
	headerName string
	remoteURL  string
}

func extractOutsideServerSecret(home string, kind kernel.HarnessKind, file, serverName string) (*extractedSecret, error) {
	if !isAllowedOutsideMCPFile(kind, file) {
		return nil, &RefusedError{Reason: "config path is not a recognized harness MCP config"}
	}
	full := filepath.Join(home, filepath.FromSlash(file))
	ok, err := checkNoSymlinksUnder(home, full, false)
	if err != nil {
		return nil, &RefusedError{Reason: "config path contains a symlink"}
	}
	if !ok {
		return nil, &RefusedError{Reason: "config file does not exist"}
	}
	data, err := safefs.ReadBoundedRegular(full, maxMCPConfig)
	if err != nil {
		return nil, &RefusedError{Reason: "could not read config file"}
	}
	if strings.HasSuffix(strings.ToLower(file), ".toml") {
		return extractFromTOMLConfig(data, serverName)
	}
	return extractFromJSONConfig(kind, data, serverName)
}

func isAllowedOutsideMCPFile(kind kernel.HarnessKind, file string) bool {
	hKind := kernelKindToHarness(kind)
	for _, entry := range harness.OutsideFiles {
		if entry.Kind == hKind && entry.File == file {
			return true
		}
	}
	if cfg, has := harness.MCPConfig(hKind); has && cfg == file {
		return true
	}
	return false
}

func extractFromTOMLConfig(data []byte, serverName string) (*extractedSecret, error) {
	root, err := parseTOML(string(data))
	if err != nil {
		return nil, &RefusedError{Reason: "config file is not valid TOML"}
	}
	serversVal, ok := root.get("mcp_servers")
	if !ok {
		return nil, &RefusedError{Reason: "no mcp_servers table in config"}
	}
	servers, ok := serversVal.asTable()
	if !ok {
		return nil, &RefusedError{Reason: "no mcp_servers table in config"}
	}
	srvVal, ok := servers.get(serverName)
	if !ok {
		return nil, &RefusedError{Reason: "server not found in config"}
	}
	srv, ok := srvVal.asTable()
	if !ok {
		return nil, &RefusedError{Reason: "server not found in config"}
	}
	if srv.has("bearer_token_env_var") || srv.has("env_http_headers") {
		return nil, &RefusedError{
			Reason: "This server reads its key from the agent's environment, not its file; import its config and set the key under Secrets.",
		}
	}
	return extractFromGenericMap(tomlTableToAnyMap(srv))
}

func tomlTableToAnyMap(tbl *tomlTableMap) map[string]any {
	out := make(map[string]any, len(tbl.vals))
	for _, k := range tbl.keys {
		v := tbl.vals[k]
		switch v.kind {
		case tomlString:
			out[k] = v.str
		case tomlBool:
			out[k] = v.boolVal
		case tomlInt:
			out[k] = v.intVal
		case tomlFloat:
			out[k] = v.floatVal
		case tomlTable:
			if v.table != nil {
				out[k] = tomlTableToAnyMap(v.table)
			}
		case tomlArray:
			arr := make([]any, 0, len(v.arr))
			for _, elem := range v.arr {
				if s, ok := tomlCoercedArg(elem); ok {
					arr = append(arr, s)
				}
			}
			out[k] = arr
		case tomlDatetime:
			out[k] = v.raw
		}
	}
	return out
}

func extractFromJSONConfig(kind kernel.HarnessKind, data []byte, serverName string) (*extractedSecret, error) {
	stripped := harness.StripJSONC(string(data))
	var root map[string]any
	if err := json.Unmarshal([]byte(stripped), &root); err != nil {
		return nil, &RefusedError{Reason: "config file is not valid JSON"}
	}
	srvMap := findJSONServerObject(kind, root, serverName)
	if srvMap == nil {
		return nil, &RefusedError{Reason: "server not found in config"}
	}
	if kind == kernel.HarnessT3 {
		normalized, err := normalizeT3ServerMap(srvMap)
		if err != nil {
			return nil, err
		}
		return extractFromGenericMap(normalized)
	}
	return extractFromGenericMap(srvMap)
}

func normalizeT3ServerMap(srv map[string]any) (map[string]any, error) {
	transport, ok := srv["transport"].(map[string]any)
	if !ok {
		return nil, &RefusedError{Reason: "server not found in config"}
	}
	out := make(map[string]any, 3)
	if cmd, okStr := transport["command"].(string); okStr {
		out["command"] = cmd
	}
	if rawArgs, okArr := transport["args"].([]any); okArr {
		out["args"] = rawArgs
	}
	envMap := make(map[string]any)
	if rawEnv, okEnv := transport["env"].([]any); okEnv {
		for _, item := range rawEnv {
			pair, okPair := item.(map[string]any)
			if !okPair {
				continue
			}
			redacted, okRedacted := pair["valueRedacted"].(bool)
			_, hasStoredAs := pair["storedAs"]
			if (okRedacted && redacted) || hasStoredAs {
				return nil, &RefusedError{
					Reason: "T3 Code stores this secret in your OS keychain rather than settings.json; import its config and set the key under Secrets.",
				}
			}
			name, okName := pair["name"].(string)
			val, okVal := pair["value"].(string)
			if okName && okVal {
				envMap[name] = val
			}
		}
	}
	if len(envMap) > 0 {
		out["env"] = envMap
	}
	return out, nil
}

func jsonServerContainerKeys(kind kernel.HarnessKind) []string {
	switch kind {
	case kernel.HarnessOpenCode:
		return []string{"mcp", "mcpServers", "amp.mcpServers", "servers"}
	case kernel.HarnessAmp:
		return []string{"amp.mcpServers", "mcpServers", "mcp", "servers"}
	case kernel.HarnessClaudeCode, kernel.HarnessClaudeDesktop, kernel.HarnessCodex,
		kernel.HarnessPi, kernel.HarnessAntigravity, kernel.HarnessMuse,
		kernel.HarnessGrok, kernel.HarnessCursor, kernel.HarnessCopilot,
		kernel.HarnessKiro, kernel.HarnessT3, kernel.HarnessHerdr:
		return []string{"mcpServers", "amp.mcpServers", "mcp", "servers"}
	default:
		return []string{"mcpServers", "amp.mcpServers", "mcp", "servers"}
	}
}

func findJSONServerObject(kind kernel.HarnessKind, root map[string]any, serverName string) map[string]any {
	for _, k := range jsonServerContainerKeys(kind) {
		container, ok := root[k].(map[string]any)
		if !ok {
			continue
		}
		if srv, okSrv := container[serverName].(map[string]any); okSrv {
			return srv
		}
	}
	return nil
}

func extractCommandAndArgs(srv map[string]any) (string, []string) {
	var command string
	var args []string
	switch c := srv["command"].(type) {
	case string:
		command = c
	case []any:
		// OpenCode stores command as ["cmd", "arg1", "arg2"].
		cmdList := toStringSliceAny(c)
		if len(cmdList) > 0 {
			command = cmdList[0]
			args = append(args, cmdList[1:]...)
		}
	}
	if extra := toStringSliceAny(srv["args"]); len(extra) > 0 {
		args = append(args, extra...)
	}
	return command, args
}

func toStringSliceAny(raw any) []string {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		switch v := item.(type) {
		case string:
			out = append(out, v)
		case float64:
			out = append(out, fmt.Sprintf("%g", v))
		case int64:
			out = append(out, fmt.Sprintf("%d", v))
		case bool:
			if v {
				out = append(out, "true")
			} else {
				out = append(out, "false")
			}
		}
	}
	return out
}

func extractFromGenericMap(srv map[string]any) (*extractedSecret, error) {
	command, args := extractCommandAndArgs(srv)
	var remoteURL string
	for _, uk := range []string{"url", "serverUrl", "httpUrl"} {
		if u, ok := srv[uk].(string); ok && strings.TrimSpace(u) != "" {
			remoteURL = strings.TrimSpace(u)
			break
		}
	}

	// Remote server (URL set and no local command).
	if remoteURL != "" && strings.TrimSpace(command) == "" {
		redacted := catalog.RedactMCPURL(remoteURL)
		if secret.LooksLikeSecret(remoteURL) || redacted.HadSecret {
			return nil, &RefusedError{Reason: "server URL holds a credential; move it manually"}
		}
		allHeaders := make(map[string]string)
		for _, hk := range []string{"http_headers", "headers"} {
			for k, v := range toStringMapAny(srv[hk]) {
				allHeaders[k] = v
			}
		}
		names := make([]string, 0, len(allHeaders))
		for k := range allHeaders {
			names = append(names, k)
		}
		sort.Strings(names)
		type hdrCandidate struct {
			name string
			val  string
		}
		var secretHeaders []hdrCandidate
		for _, k := range names {
			v := allHeaders[k]
			if _, isRef := catalog.SecretRef(v); isRef {
				continue
			}
			if secret.IsName(k) || secret.LooksLikeSecret(v) {
				secretHeaders = append(secretHeaders, hdrCandidate{name: k, val: v})
			}
		}
		if len(secretHeaders) == 0 {
			return nil, &RefusedError{Reason: "no key found in this server entry"}
		}
		if len(secretHeaders) > 1 {
			return nil, &RefusedError{Reason: "server entry holds more than one key; move them manually"}
		}
		if len(allHeaders) > 1 {
			return nil, &RefusedError{Reason: "It sends other headers too, which Mixtape doesn't support yet; move it by hand."}
		}
		h := secretHeaders[0]
		headerName := h.name
		val := h.val
		if strings.EqualFold(h.name, "authorization") {
			trimmed := strings.TrimSpace(h.val)
			if len(trimmed) <= 7 || !strings.EqualFold(trimmed[:7], "bearer ") {
				return nil, &RefusedError{Reason: "Its Authorization header isn't a Bearer token; move it by hand."}
			}
			val = strings.TrimSpace(trimmed[7:])
			if val == "" {
				return nil, &RefusedError{Reason: "Its Authorization header isn't a Bearer token; move it by hand."}
			}
			headerName = "bearer"
		}
		return &extractedSecret{
			value:      crypto.NewSecretBytes([]byte(val)),
			isHeader:   true,
			headerName: headerName,
			remoteURL:  remoteURL,
		}, nil
	}

	if strings.TrimSpace(command) != "" {
		argHasSecret := false
		for _, a := range args {
			if catalog.CommandHoldsSecret(a) {
				argHasSecret = true
				break
			}
		}
		if secret.LooksLikeSecret(command) ||
			catalog.CommandHoldsSecret(command) ||
			secret.InCommand(command, args) ||
			argHasSecret {
			return nil, &RefusedError{Reason: "Its key is in its command line; Mixtape moves only a key held in env. Move it by hand."}
		}
	}

	type candidate struct {
		val    string
		envVar string
	}
	var found []candidate

	// Check env / environment maps.
	for _, ek := range []string{"env", "environment"} {
		envMap := toStringMapAny(srv[ek])
		if len(envMap) == 0 {
			continue
		}
		names := make([]string, 0, len(envMap))
		for k := range envMap {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			v := envMap[k]
			if _, isRef := catalog.SecretRef(v); isRef {
				continue
			}
			if secret.InEnv(k, v) || secret.LooksLikeSecret(v) {
				found = append(found, candidate{val: v, envVar: k})
			}
		}
	}

	if len(found) == 0 {
		return nil, &RefusedError{Reason: "no key found in this server entry"}
	}
	if len(found) > 1 {
		return nil, &RefusedError{Reason: "server entry holds more than one key; move them manually"}
	}
	c := found[0]
	return &extractedSecret{
		value:  crypto.NewSecretBytes([]byte(c.val)),
		envVar: c.envVar,
	}, nil
}

func toStringMapAny(raw any) map[string]string {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if s, okStr := v.(string); okStr {
			out[k] = s
		}
	}
	return out
}

func withoutJSONMCPEntry(kind kernel.HarnessKind, data []byte, serverName string) ([]byte, bool, error) {
	stripped := harness.StripJSONC(string(data))
	docVal, err := harness.ParseStrictJSON([]byte(stripped))
	if err != nil {
		return nil, false, err
	}
	root, ok := docVal.AsObject()
	if !ok {
		return nil, false, errors.New("config root is not a JSON object")
	}
	changed := false
	for _, k := range jsonServerContainerKeys(kind) {
		containerVal := root.Get(k)
		if containerVal == nil {
			continue
		}
		container, okObj := containerVal.AsObject()
		if !okObj {
			continue
		}
		if _, deleted := container.Delete(serverName); deleted {
			changed = true
		}
	}
	if !changed {
		return data, false, nil
	}
	return docVal.EncodePrettyBytes(), true, nil
}

const movedSecretNotePrefix = "(moved to the Mixtape keystore as "

func movedSecretNote(serverName string) string {
	safe := strings.Map(func(r rune) rune {
		if r == '"' || r == '\'' || r == '\\' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, serverName)
	return movedSecretNotePrefix + safe + ")"
}

func jsonEscapedSecret(raw string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(raw); err != nil {
		return raw
	}
	s := strings.TrimSpace(buf.String())
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

func tomlEscapedSecret(raw string) string {
	s := formatTOMLBasicString(raw)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

func replaceExtractedSecretBytes(data []byte, rawSecret, serverName string, isTOML bool) ([]byte, bool) {
	if rawSecret == "" {
		return data, false
	}
	note := []byte(movedSecretNote(serverName))
	out := bytes.ReplaceAll(data, []byte(rawSecret), note)
	changed := !bytes.Equal(out, data)
	var escaped string
	if isTOML {
		escaped = tomlEscapedSecret(rawSecret)
	} else {
		escaped = jsonEscapedSecret(rawSecret)
	}
	if escaped != "" && escaped != rawSecret {
		next := bytes.ReplaceAll(out, []byte(escaped), note)
		if !bytes.Equal(next, out) {
			out = next
			changed = true
		}
	}
	return out, changed
}

func shouldMaskRedactedString(fieldName, val string) bool {
	if val == secret.Hidden || strings.Contains(val, movedSecretNotePrefix) {
		return false
	}
	if secret.LooksLikeSecret(val) {
		return true
	}
	if fieldName != "" && secret.InEnv(fieldName, val) {
		return true
	}
	return false
}

func maskStringSliceSecrets(command string, list []string) ([]string, bool) {
	masked := secret.MaskCommand(command, list)
	changed := false
	for i, a := range masked {
		if shouldMaskRedactedString("", a) {
			masked[i] = secret.Hidden
		}
		if masked[i] != list[i] {
			changed = true
		}
	}
	return masked, changed
}

func redactJSONMCPKey(kind kernel.HarnessKind, data []byte, serverName string) ([]byte, bool, error) {
	work := data
	changed := false
	if extracted, err := extractFromJSONConfig(kind, data, serverName); err == nil && extracted != nil {
		rawSec := string(extracted.value.Bytes())
		extracted.value.Zero()
		var replaced bool
		work, replaced = replaceExtractedSecretBytes(work, rawSec, serverName, false)
		if replaced {
			changed = true
		}
	}

	stripped := harness.StripJSONC(string(work))
	docVal, err := harness.ParseStrictJSON([]byte(stripped))
	if err != nil {
		return nil, false, err
	}
	if redactJSONValue(docVal, "", "") {
		changed = true
	}
	if !changed {
		return data, false, nil
	}
	return docVal.EncodePrettyBytes(), true, nil
}

func redactJSONValue(v *harness.JSONValue, fieldName, siblingCommand string) bool {
	if v == nil {
		return false
	}
	switch v.Kind {
	case harness.JSONString:
		if shouldMaskRedactedString(fieldName, v.Str) || (fieldName == "command" && catalog.CommandHoldsSecret(v.Str)) {
			v.Str = secret.Hidden
			return true
		}
		return false
	case harness.JSONArray:
		strs := make([]string, len(v.Array))
		allCoerced := true
		for i, elem := range v.Array {
			s, ok := jsonCoercedArg(elem)
			if !ok {
				allCoerced = false
				break
			}
			strs[i] = s
		}
		changed := false
		maskedIdx := make([]bool, len(v.Array))
		if allCoerced && len(strs) > 0 {
			cmd := siblingCommand
			if fieldName == "command" {
				cmd = strs[0]
			}
			if masked, didMask := maskStringSliceSecrets(cmd, strs); didMask {
				for i, m := range masked {
					if m != strs[i] {
						v.Array[i] = harness.JSONStringVal(m)
						maskedIdx[i] = true
					}
				}
				changed = true
			}
		}
		for i, elem := range v.Array {
			if maskedIdx[i] {
				continue
			}
			if redactJSONValue(elem, fieldName, "") {
				changed = true
			}
		}
		return changed
	case harness.JSONObject:
		if v.Object == nil {
			return false
		}
		cmd := ""
		if cv := v.Object.Get("command"); cv != nil {
			if s, ok := cv.AsString(); ok {
				cmd = s
			}
		}
		// Handle T3 Code env entry objects: {"name": "GITHUB_TOKEN", "value": "..."}.
		envPairName := ""
		if nv := v.Object.Get("name"); nv != nil && v.Object.Has("value") {
			if s, ok := nv.AsString(); ok {
				envPairName = s
			}
		}
		changed := false
		for i := range v.Object.Members {
			m := v.Object.Members[i]
			keyForVal := m.Key
			if envPairName != "" && m.Key == "value" {
				keyForVal = envPairName
			}
			passCmd := ""
			if m.Key == "args" {
				passCmd = cmd
			}
			if redactJSONValue(m.Value, keyForVal, passCmd) {
				changed = true
			}
		}
		return changed
	case harness.JSONNumber:
		if fieldName != "" && (secret.IsName(fieldName) || secret.InEnv(fieldName, v.Num)) {
			v.Kind = harness.JSONString
			v.Str = secret.Hidden
			v.Num = ""
			return true
		}
		return false
	case harness.JSONNull, harness.JSONBool:
		return false
	}
	return false
}

func jsonCoercedArg(v *harness.JSONValue) (string, bool) {
	if v == nil {
		return "", false
	}
	switch v.Kind {
	case harness.JSONString:
		return v.Str, true
	case harness.JSONNumber:
		return v.Num, true
	case harness.JSONBool:
		if v.Bool {
			return "true", true
		}
		return "false", true
	case harness.JSONNull, harness.JSONArray, harness.JSONObject:
		return "", false
	}
	return "", false
}

func parseTOMLTableHeaderLine(line string) ([]string, bool) {
	p := &tomlParser{text: line}
	p.skipSpaces()
	if p.pos >= len(p.text) || p.text[p.pos] != '[' {
		return nil, false
	}
	isArray := false
	p.pos++
	if p.pos < len(p.text) && p.text[p.pos] == '[' {
		isArray = true
		p.pos++
	}
	path, err := p.parseKeyPath()
	if err != nil || len(path) == 0 {
		return nil, false
	}
	p.skipSpaces()
	if isArray {
		if p.pos+1 >= len(p.text) || p.text[p.pos] != ']' || p.text[p.pos+1] != ']' {
			return nil, false
		}
		p.pos += 2
	} else {
		if p.pos >= len(p.text) || p.text[p.pos] != ']' {
			return nil, false
		}
		p.pos++
	}
	if err := p.consumeEOL(); err != nil {
		return nil, false
	}
	return path, true
}

func withoutTOMLMCPEntry(data []byte, serverName string) ([]byte, bool, error) {
	current := string(data)
	if strings.TrimSpace(current) == "" {
		return data, false, nil
	}
	root, err := parseTOML(current)
	if err != nil {
		return nil, false, err
	}
	sv, ok := root.get("mcp_servers")
	if !ok {
		return data, false, nil
	}
	servers, ok := sv.asTable()
	if !ok || !servers.has(serverName) {
		return data, false, nil
	}

	rendered, removed := removeTOMLMCPEntryInText(current, serverName)
	if removed {
		if reRoot, checkErr := parseTOML(rendered); checkErr == nil {
			stillPresent := false
			if rsv, hasSrv := reRoot.get("mcp_servers"); hasSrv {
				if rtbl, okTbl := rsv.asTable(); okTbl && rtbl.has(serverName) {
					stillPresent = true
				}
			}
			if !stillPresent {
				return []byte(rendered), true, nil
			}
		}
	}

	// Fallback to structural re-render when inline-table, multiline, or dotted layouts
	// couldn't be cleanly stripped line-by-line.
	servers.remove(serverName)
	var b strings.Builder
	writeGenericTOML(&b, root)
	return []byte(b.String()), true, nil
}

func removeTOMLMCPEntryInText(current, serverName string) (string, bool) {
	sections := splitTOMLSections(current)
	removed := false
	var out []tomlTextSection
	for _, sec := range sections {
		if len(sec.path) >= 2 && sec.path[0] == "mcp_servers" && sec.path[1] == serverName {
			removed = true
			continue
		}
		if len(sec.path) == 0 || (len(sec.path) == 1 && sec.path[0] == "mcp_servers") {
			filtered := make([]string, 0, len(sec.lines))
			for _, line := range sec.lines {
				if kp, ok := parseTOMLAssignKeyPath(line); ok {
					if len(sec.path) == 0 && len(kp) >= 2 && kp[0] == "mcp_servers" && kp[1] == serverName {
						removed = true
						continue
					}
					if len(sec.path) == 1 && sec.path[0] == "mcp_servers" && len(kp) >= 1 && kp[0] == serverName {
						removed = true
						continue
					}
				}
				filtered = append(filtered, line)
			}
			sec.lines = filtered
		}
		out = append(out, sec)
	}
	if !removed {
		return current, false
	}
	return joinTOMLSections(out), true
}

func redactTOMLMCPKey(data []byte, serverName string) ([]byte, bool, error) {
	work := data
	changed := false
	if extracted, err := extractFromTOMLConfig(data, serverName); err == nil && extracted != nil {
		rawSec := string(extracted.value.Bytes())
		extracted.value.Zero()
		var replaced bool
		work, replaced = replaceExtractedSecretBytes(work, rawSec, serverName, true)
		if replaced {
			changed = true
		}
	}

	root, err := parseTOML(string(work))
	if err != nil {
		return nil, false, err
	}
	if redactTOMLTable(root) {
		changed = true
	}
	if !changed {
		return data, false, nil
	}
	var b strings.Builder
	writeGenericTOML(&b, root)
	return []byte(b.String()), true, nil
}

func redactTOMLTable(tbl *tomlTableMap) bool {
	if tbl == nil {
		return false
	}
	cmd := ""
	if cv, ok := tbl.get("command"); ok {
		if s, okStr := cv.asString(); okStr {
			cmd = s
		}
	}
	changed := false
	for _, k := range tbl.keys {
		v := tbl.vals[k]
		passCmd := ""
		if k == "args" {
			passCmd = cmd
		}
		next, didChange := redactTOMLValue(k, passCmd, v)
		if didChange {
			tbl.vals[k] = next
			changed = true
		}
	}
	return changed
}

func redactTOMLValue(fieldName, siblingCommand string, v tomlValue) (tomlValue, bool) {
	switch v.kind {
	case tomlString:
		if shouldMaskRedactedString(fieldName, v.str) || (fieldName == "command" && catalog.CommandHoldsSecret(v.str)) {
			return tomlStrVal(secret.Hidden), true
		}
		return v, false
	case tomlInt, tomlFloat:
		if fieldName != "" && (secret.IsName(fieldName) || secret.InEnv(fieldName, v.displayScalar())) {
			return tomlStrVal(secret.Hidden), true
		}
		return v, false
	case tomlArray:
		strs := make([]string, len(v.arr))
		allCoerced := true
		for i, elem := range v.arr {
			s, ok := tomlCoercedArg(elem)
			if !ok {
				allCoerced = false
				break
			}
			strs[i] = s
		}
		changed := false
		maskedIdx := make([]bool, len(v.arr))
		if allCoerced && len(strs) > 0 {
			cmd := siblingCommand
			if fieldName == "command" {
				cmd = strs[0]
			}
			if masked, didMask := maskStringSliceSecrets(cmd, strs); didMask {
				nextArr := make([]tomlValue, len(v.arr))
				for i, elem := range v.arr {
					if masked[i] != strs[i] {
						nextArr[i] = tomlStrVal(masked[i])
						maskedIdx[i] = true
					} else {
						nextArr[i] = elem
					}
				}
				v.arr = nextArr
				changed = true
			}
		}
		for i, elem := range v.arr {
			if maskedIdx[i] {
				continue
			}
			next, didChange := redactTOMLValue(fieldName, "", elem)
			if didChange {
				v.arr[i] = next
				changed = true
			}
		}
		return v, changed
	case tomlTable:
		if redactTOMLTable(v.table) {
			return v, true
		}
		return v, false
	case tomlBool, tomlDatetime:
		return v, false
	}
	return v, false
}

func writeGenericTOML(b *strings.Builder, root *tomlTableMap) {
	keys := append([]string(nil), root.keys...)
	sort.Strings(keys)
	for _, k := range keys {
		v := root.vals[k]
		if v.kind == tomlTable {
			continue
		}
		b.WriteString(formatTOMLKey(k))
		b.WriteString(" = ")
		b.WriteString(formatTOMLValue(v))
		b.WriteByte('\n')
	}
	for _, k := range keys {
		v := root.vals[k]
		if tbl, ok := v.asTable(); ok {
			writeNestedTOMLTable(b, []string{k}, tbl)
		}
	}
}

func writeNestedTOMLTable(b *strings.Builder, path []string, tbl *tomlTableMap) {
	var scalars []string
	var subs []string
	for _, k := range tbl.keys {
		if tbl.vals[k].kind == tomlTable {
			subs = append(subs, k)
		} else {
			scalars = append(scalars, k)
		}
	}
	sort.Strings(scalars)
	sort.Strings(subs)
	if len(scalars) > 0 || len(subs) == 0 {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteByte('[')
		for i, seg := range path {
			if i > 0 {
				b.WriteByte('.')
			}
			b.WriteString(formatTOMLKey(seg))
		}
		b.WriteString("]\n")
		for _, k := range scalars {
			b.WriteString(formatTOMLKey(k))
			b.WriteString(" = ")
			b.WriteString(formatTOMLValue(tbl.vals[k]))
			b.WriteByte('\n')
		}
	}
	for _, k := range subs {
		if subTbl, ok := tbl.vals[k].asTable(); ok {
			next := append(append([]string(nil), path...), k)
			writeNestedTOMLTable(b, next, subTbl)
		}
	}
}

// EnsureBringKeySafeWrite atomically updates an allowlisted outside harness MCP config
// file (refusing symlinks along the path from home).
func EnsureBringKeySafeWrite(home, relFile string, data []byte) error {
	full := filepath.Join(home, filepath.FromSlash(relFile))
	ok, err := checkNoSymlinksUnder(home, full, true)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("parent directory does not exist")
	}
	return safefs.WriteAtomicPath(full, data, 0o600)
}

// CheckOutsideConfigSymlinkFree reports whether home/relFile has no symlink ancestors
// and is not itself a symlink.
func CheckOutsideConfigSymlinkFree(home, relFile string) bool {
	full := filepath.Join(home, filepath.FromSlash(relFile))
	ok, err := checkNoSymlinksUnder(home, full, false)
	if err != nil || !ok {
		return false
	}
	fi, err := os.Lstat(full)
	if err != nil || fi == nil {
		return false
	}
	return fi.Mode()&os.ModeSymlink == 0 && fi.Mode().IsRegular()
}

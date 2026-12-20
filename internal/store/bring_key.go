package store

import (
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
		case tomlDatetime, tomlArray:
			// Not needed when extracting scalar/map credentials.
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
	return extractFromGenericMap(srvMap)
}

func findJSONServerObject(kind kernel.HarnessKind, root map[string]any, serverName string) map[string]any {
	keys := []string{"mcpServers", "mcp", "servers"}
	if kind == kernel.HarnessOpenCode {
		keys = []string{"mcp", "mcpServers", "servers"}
	}
	for _, k := range keys {
		container, ok := root[k].(map[string]any)
		if !ok {
			continue
		}
		if srv, ok := container[serverName].(map[string]any); ok {
			return srv
		}
	}
	return nil
}

func extractFromGenericMap(srv map[string]any) (*extractedSecret, error) {
	var remoteURL string
	for _, uk := range []string{"url", "serverUrl", "httpUrl"} {
		if u, ok := srv[uk].(string); ok && strings.TrimSpace(u) != "" {
			remoteURL = strings.TrimSpace(u)
			break
		}
	}
	if remoteURL != "" {
		redacted := catalog.RedactMCPURL(remoteURL)
		if secret.LooksLikeSecret(remoteURL) || redacted.HadSecret {
			return nil, &RefusedError{Reason: "server URL holds a credential; move it manually"}
		}
	}

	type candidate struct {
		val        string
		envVar     string
		isHeader   bool
		headerName string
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

	// Check HTTP headers.
	for _, hk := range []string{"headers", "http_headers"} {
		hdrMap := toStringMapAny(srv[hk])
		if len(hdrMap) == 0 {
			continue
		}
		names := make([]string, 0, len(hdrMap))
		for k := range hdrMap {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			v := hdrMap[k]
			if _, isRef := catalog.SecretRef(v); isRef {
				continue
			}
			cleanVal := stripBearerPrefix(v)
			if secret.InEnv(k, cleanVal) || secret.LooksLikeSecret(cleanVal) || strings.EqualFold(k, "authorization") {
				if cleanVal != "" {
					found = append(found, candidate{
						val:        cleanVal,
						isHeader:   true,
						headerName: k,
					})
				}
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
		value:      crypto.NewSecretBytes([]byte(c.val)),
		envVar:     c.envVar,
		isHeader:   c.isHeader,
		headerName: c.headerName,
		remoteURL:  remoteURL,
	}, nil
}

func stripBearerPrefix(v string) string {
	trimmed := strings.TrimSpace(v)
	if len(trimmed) > 7 && strings.EqualFold(trimmed[:7], "bearer ") {
		return strings.TrimSpace(trimmed[7:])
	}
	return trimmed
}

func toStringMapAny(raw any) map[string]string {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

func withoutJSONMCPEntry(kind kernel.HarnessKind, data []byte, serverName string) ([]byte, bool, error) {
	stripped := harness.StripJSONC(string(data))
	var root map[string]any
	if err := json.Unmarshal([]byte(stripped), &root); err != nil {
		return nil, false, err
	}
	keys := []string{"mcpServers", "mcp", "servers"}
	if kind == kernel.HarnessOpenCode {
		keys = []string{"mcp", "mcpServers", "servers"}
	}
	changed := false
	for _, k := range keys {
		container, ok := root[k].(map[string]any)
		if !ok {
			continue
		}
		if _, exists := container[serverName]; exists {
			delete(container, serverName)
			changed = true
		}
	}
	if !changed {
		return data, false, nil
	}
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, false, err
	}
	return append(out, '\n'), true, nil
}

func redactJSONMCPKey(kind kernel.HarnessKind, data []byte, serverName string) ([]byte, bool, error) {
	stripped := harness.StripJSONC(string(data))
	var root map[string]any
	if err := json.Unmarshal([]byte(stripped), &root); err != nil {
		return nil, false, err
	}
	srv := findJSONServerObject(kind, root, serverName)
	if srv == nil {
		return data, false, nil
	}
	changed := redactMapSecrets(srv)
	if !changed {
		return data, false, nil
	}
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, false, err
	}
	return append(out, '\n'), true, nil
}

func redactMapSecrets(srv map[string]any) bool {
	changed := false
	for _, ek := range []string{"env", "environment"} {
		if m, ok := srv[ek].(map[string]any); ok {
			for k, raw := range m {
				s, ok := raw.(string)
				if !ok {
					continue
				}
				if _, isRef := catalog.SecretRef(s); isRef {
					continue
				}
				if secret.InEnv(k, s) || secret.LooksLikeSecret(s) {
					delete(m, k)
					changed = true
				}
			}
		}
	}
	for _, hk := range []string{"headers", "http_headers"} {
		if m, ok := srv[hk].(map[string]any); ok {
			for k, raw := range m {
				s, ok := raw.(string)
				if !ok {
					continue
				}
				clean := stripBearerPrefix(s)
				if strings.EqualFold(k, "authorization") || secret.InEnv(k, clean) || secret.LooksLikeSecret(clean) {
					delete(m, k)
					changed = true
				}
			}
		}
	}
	return changed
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
	lines := strings.Split(string(data), "\n")
	var out []string
	skipping := false
	changed := false
	for _, line := range lines {
		if path, isHeader := parseTOMLTableHeaderLine(line); isHeader {
			if len(path) >= 2 && path[0] == "mcp_servers" && path[1] == serverName {
				skipping = true
				changed = true
				continue
			}
			skipping = false
		}
		if !skipping {
			out = append(out, line)
		}
	}
	if !changed {
		return data, false, nil
	}
	res := strings.TrimLeft(strings.Join(out, "\n"), "\n")
	if res != "" && !strings.HasSuffix(res, "\n") {
		res += "\n"
	}
	return []byte(res), true, nil
}

func redactTOMLMCPKey(data []byte, serverName string) ([]byte, bool, error) {
	root, err := parseTOML(string(data))
	if err != nil {
		return nil, false, err
	}
	serversVal, ok := root.get("mcp_servers")
	if !ok {
		return data, false, nil
	}
	servers, ok := serversVal.asTable()
	if !ok {
		return data, false, nil
	}
	srvVal, ok := servers.get(serverName)
	if !ok {
		return data, false, nil
	}
	srv, ok := srvVal.asTable()
	if !ok {
		return data, false, nil
	}
	changed := false
	for _, k := range []string{"env", "http_headers", "headers"} {
		mVal, ok := srv.get(k)
		if !ok {
			continue
		}
		m, ok := mVal.asTable()
		if !ok {
			continue
		}
		var toRemove []string
		for _, field := range m.keys {
			s, ok := m.vals[field].asString()
			if !ok {
				continue
			}
			clean := stripBearerPrefix(s)
			if strings.EqualFold(field, "authorization") || secret.InEnv(field, clean) || secret.LooksLikeSecret(clean) {
				toRemove = append(toRemove, field)
			}
		}
		for _, field := range toRemove {
			m.remove(field)
			changed = true
		}
	}
	if !changed {
		return data, false, nil
	}
	var b strings.Builder
	writeGenericTOML(&b, root)
	return []byte(b.String()), true, nil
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

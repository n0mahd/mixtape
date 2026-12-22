package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	maxMCPFileBytes = 512 * 1024
	maxMCPConfig    = 16 * 1024 * 1024
	mcpTypeErrorMsg = "a setting has the wrong type (text, a list or a table where another belongs)"
)

// MCPList is the parsed contents of mcp.toml.
type MCPList struct {
	Servers     []catalog.LocalServer
	Gateway     []catalog.GatewayServer
	GatewayMode catalog.GatewayMode
	Unparsed    []MCPFileError
}

// MCPFileError records one server entry or file-level error in mcp.toml without
// ever exposing secret values.
type MCPFileError struct {
	Server string
	Reason string
}

// ParseMCP parses mcp.toml bytes into validated LocalServer and GatewayServer lists,
// scrubbing any secret values out of error messages.
func ParseMCP(text string) MCPList {
	var out MCPList
	out.GatewayMode = catalog.GatewayModePerServer
	if strings.TrimSpace(text) == "" {
		return out
	}

	root, err := parseTOML(text)
	if err != nil {
		out.Unparsed = append(out.Unparsed, MCPFileError{
			Reason: scrubTOMLError(err),
		})
		return out
	}

	for _, k := range root.keys {
		switch k {
		case "version", "gateway_mode", "gateway", "servers":
		default:
			out.Unparsed = append(out.Unparsed, MCPFileError{
				Reason: fmt.Sprintf("unknown key `%s`; expected `version`, `gateway_mode`, `gateway` and `servers`", shownMCPName(k)),
			})
			return out
		}
	}

	if verVal, ok := root.get("version"); ok {
		if ver, okInt := verVal.asInt(); !okInt || ver != catalog.MCPVersion {
			out.Unparsed = append(out.Unparsed, MCPFileError{
				Reason: fmt.Sprintf("this version isn't one this Mixtape reads (expected %d)", catalog.MCPVersion),
			})
			return out
		}
	}

	if gmVal, ok := root.get("gateway_mode"); ok {
		modeStr, okStr := gmVal.asString()
		if !okStr {
			out.Unparsed = append(out.Unparsed, MCPFileError{
				Server: "gateway",
				Reason: "`gateway_mode` must be \"per-server\" or \"unified\"",
			})
			return out
		}
		switch catalog.GatewayMode(modeStr) {
		case catalog.GatewayModePerServer, catalog.GatewayModeUnified:
			out.GatewayMode = catalog.GatewayMode(modeStr)
		default:
			out.Unparsed = append(out.Unparsed, MCPFileError{
				Server: "gateway",
				Reason: "`gateway_mode` must be \"per-server\" or \"unified\"",
			})
			return out
		}
	}

	if gwVal, ok := root.get("gateway"); ok {
		gwTbl, okTbl := gwVal.asTable()
		if !okTbl {
			out.Unparsed = append(out.Unparsed, MCPFileError{
				Server: "gateway",
				Reason: "`gateway` must be a table",
			})
			return out
		}
		for _, k := range gwTbl.keys {
			if k != "mode" {
				out.Unparsed = append(out.Unparsed, MCPFileError{
					Server: "gateway",
					Reason: fmt.Sprintf("unknown key `%s` in [gateway]", shownMCPName(k)),
				})
				return out
			}
		}
		if mVal, okM := gwTbl.get("mode"); okM {
			modeStr, okStr := mVal.asString()
			if !okStr {
				out.Unparsed = append(out.Unparsed, MCPFileError{
					Server: "gateway",
					Reason: "`gateway.mode` must be \"per-server\" or \"unified\"",
				})
				return out
			}
			switch catalog.GatewayMode(modeStr) {
			case catalog.GatewayModePerServer, catalog.GatewayModeUnified:
				out.GatewayMode = catalog.GatewayMode(modeStr)
			default:
				out.Unparsed = append(out.Unparsed, MCPFileError{
					Server: "gateway",
					Reason: "`gateway.mode` must be \"per-server\" or \"unified\"",
				})
				return out
			}
		}
	}

	serversVal, ok := root.get("servers")
	if !ok {
		return out
	}
	serversTbl, ok := serversVal.asTable()
	if !ok {
		out.Unparsed = append(out.Unparsed, MCPFileError{
			Reason: "`servers` must be a table",
		})
		return out
	}
	names := append([]string(nil), serversTbl.keys...)
	sort.Strings(names)

	for _, name := range names {
		displayName := shownMCPName(name)
		rawEntry, okTbl := serversTbl.vals[name].asTable()
		if !okTbl {
			out.Unparsed = append(out.Unparsed, MCPFileError{
				Server: displayName,
				Reason: "entry must be a table",
			})
			continue
		}
		if MCPTableHoldsKey(rawEntry) {
			out.Unparsed = append(out.Unparsed, MCPFileError{
				Server: displayName,
				Reason: secret.Refusal,
			})
			continue
		}
		var kindStr string
		if kv, hasKind := rawEntry.get("kind"); hasKind {
			s, okKind := kv.asString()
			if !okKind {
				out.Unparsed = append(out.Unparsed, MCPFileError{
					Server: displayName,
					Reason: mcpTypeErrorMsg,
				})
				continue
			}
			kindStr = s
		}
		kind := catalog.MCPKind(kindStr)
		if kind == "" {
			kind = catalog.MCPKindLocal
		}
		switch kind {
		case catalog.MCPKindLocal:
			if badKey, hasBad := unknownServerKey(rawEntry, false); hasBad {
				out.Unparsed = append(out.Unparsed, MCPFileError{
					Server: displayName,
					Reason: fmt.Sprintf("unknown key `%s`", shownMCPName(badKey)),
				})
				continue
			}
			def, dErr := decodeLocalMCPDef(rawEntry)
			if dErr != nil {
				out.Unparsed = append(out.Unparsed, MCPFileError{
					Server: displayName,
					Reason: scrubMCPErrorForTable(dErr, rawEntry),
				})
				continue
			}
			srv, sErr := catalog.NewLocalServer(name, def)
			if sErr != nil {
				out.Unparsed = append(out.Unparsed, MCPFileError{
					Server: displayName,
					Reason: scrubMCPErrorForTable(sErr, rawEntry),
				})
				continue
			}
			out.Servers = append(out.Servers, srv)
		case catalog.MCPKindHub, catalog.MCPKindRemote:
			if badKey, hasBad := unknownServerKey(rawEntry, true); hasBad {
				out.Unparsed = append(out.Unparsed, MCPFileError{
					Server: displayName,
					Reason: fmt.Sprintf("unknown key `%s`", shownMCPName(badKey)),
				})
				continue
			}
			def, dErr := decodeGatewayMCPDef(kind, rawEntry)
			if dErr != nil {
				out.Unparsed = append(out.Unparsed, MCPFileError{
					Server: displayName,
					Reason: scrubMCPErrorForTable(dErr, rawEntry),
				})
				continue
			}
			srv, sErr := catalog.NewGatewayServer(name, def)
			if sErr != nil {
				out.Unparsed = append(out.Unparsed, MCPFileError{
					Server: displayName,
					Reason: scrubMCPErrorForTable(sErr, rawEntry),
				})
				continue
			}
			out.Gateway = append(out.Gateway, srv)
		default:
			out.Unparsed = append(out.Unparsed, MCPFileError{
				Server: displayName,
				Reason: scrubMCPErrorForTable(fmt.Errorf("unknown server kind `%s`", shownMCPName(kindStr)), rawEntry),
			})
		}
	}
	return out
}

func shownMCPName(name string) string {
	if secret.LooksLikeSecret(name) {
		return "(a name that looks like a key)"
	}
	return name
}

func unknownServerKey(tbl *tomlTableMap, gateway bool) (string, bool) {
	for _, k := range tbl.keys {
		if gateway {
			switch k {
			case "kind", "command", "args", "env", "url", "key", "header",
				"tools", "approve_tools", "approve_destructive", "auth",
				"oauth_scopes", "oauth_client_id", "oauth_client_secret",
				"oauth_authorize_url", "oauth_token_url", "machines",
				"harnesses", "description", "network":
				continue
			}
			return k, true
		}
		switch k {
		case "kind", "command", "args", "env", "requires", "machines", "harnesses", "description":
			continue
		}
		return k, true
	}
	return "", false
}

type mcpTOMLAt uint8

const (
	mcpAtFile mcpTOMLAt = iota
	mcpAtServers
	mcpAtServer
	mcpAtInside
)

// MCPHoldsKey reports whether raw mcp.toml text (including comments, broken TOML,
// or numeric credential values) contains anything that looks like a literal key/token.
func MCPHoldsKey(text string) bool {
	if strings.Contains(text, "-----BEGIN") && strings.Contains(text, "PRIVATE KEY") {
		return true
	}
	for _, c := range tomlComments(text) {
		if secret.LooksLikeSecret(c) || secret.InArgs(quotedStrings(c)) {
			return true
		}
		if ct, err := parseTOML(strings.TrimSpace(c)); err == nil {
			if tomlValueHoldsKey("", "", tomlValue{kind: tomlTable, table: ct}, mcpAtInside) {
				return true
			}
		}
	}
	root, err := parseTOML(text)
	if err != nil {
		for _, line := range strings.Split(text, "\n") {
			if secret.LooksLikeSecret(line) {
				return true
			}
		}
		if secret.InArgs(quotedStrings(text)) {
			return true
		}
		return rawTextHoldsKeyAssignment(text)
	}
	return tomlValueHoldsKey("", "", tomlValue{kind: tomlTable, table: root}, mcpAtFile)
}

// MCPTableHoldsKey reports whether a parsed [servers.<name>] TOML table contains
// any literal credential value.
func MCPTableHoldsKey(tbl *tomlTableMap) bool {
	return tomlValueHoldsKey("", "", tomlValue{kind: tomlTable, table: tbl}, mcpAtServer)
}

func tomlValueHoldsKey(key, siblingCommand string, val tomlValue, at mcpTOMLAt) bool {
	switch val.kind {
	case tomlTable:
		if val.table == nil {
			return false
		}
		cmd := ""
		if cv, ok := val.table.get("command"); ok {
			if s, okStr := cv.asString(); okStr {
				cmd = s
			}
		}
		remote := at == mcpAtServer && isRemoteServerTable(val.table)
		for _, k := range val.table.keys {
			child := val.table.vals[k]
			if remote && isSafeRemoteMetadataField(k, child) {
				continue
			}
			if secret.LooksLikeSecret(k) {
				return true
			}
			next := mcpAtInside
			switch {
			case at == mcpAtFile && k == "servers":
				next = mcpAtServers
			case at == mcpAtServers:
				next = mcpAtServer
			}
			passCmd := ""
			if k == "args" && child.kind == tomlArray {
				passCmd = cmd
			}
			if tomlValueHoldsKey(k, passCmd, child, next) {
				return true
			}
		}
		return false
	case tomlArray:
		args := make([]string, 0, len(val.arr))
		for _, elem := range val.arr {
			if s, ok := tomlCoercedArg(elem); ok {
				args = append(args, s)
			}
		}
		if len(args) > 0 && secret.InCommand(siblingCommand, args) {
			return true
		}
		for _, elem := range val.arr {
			if tomlValueHoldsKey(key, "", elem, mcpAtInside) {
				return true
			}
		}
		return false
	case tomlString:
		if _, isRef := catalog.SecretRef(val.str); isRef {
			return false
		}
		if key != "" && secret.InEnv(key, val.str) {
			return true
		}
		return secret.LooksLikeSecret(val.str)
	case tomlInt, tomlFloat:
		if key == "" {
			return false
		}
		return secret.IsName(key) || secret.InEnv(key, val.displayScalar())
	case tomlBool, tomlDatetime:
		return false
	}
	return false
}

func tomlCoercedArg(v tomlValue) (string, bool) {
	switch v.kind {
	case tomlString:
		return v.str, true
	case tomlInt:
		return strconv.FormatInt(v.intVal, 10), true
	case tomlFloat:
		if v.raw != "" {
			return v.raw, true
		}
		return strconv.FormatFloat(v.floatVal, 'g', -1, 64), true
	case tomlBool:
		if v.boolVal {
			return "true", true
		}
		return "false", true
	case tomlDatetime, tomlArray, tomlTable:
		return "", false
	}
	return "", false
}

func isRemoteServerTable(tbl *tomlTableMap) bool {
	if tbl == nil {
		return false
	}
	kv, ok := tbl.get("kind")
	if !ok {
		return false
	}
	s, ok := kv.asString()
	return ok && s == string(catalog.MCPKindRemote)
}

func isSafeRemoteMetadataField(k string, v tomlValue) bool {
	s, ok := v.asString()
	if !ok {
		return false
	}
	switch k {
	case "auth":
		return s == "oauth2"
	case "key", "oauth_client_secret":
		return catalog.ValidKeyName(s) && !secret.LooksLikeSecret(s)
	case "header":
		if s == "" || secret.LooksLikeSecret(s) {
			return false
		}
		for i := range len(s) {
			b := s[i]
			if (b < 'a' || b > 'z') && (b < 'A' || b > 'Z') && (b < '0' || b > '9') && b != '-' {
				return false
			}
		}
		return true
	case "oauth_token_url":
		return safeOAuthTokenURL(s)
	default:
		return false
	}
}

func safeOAuthTokenURL(u string) bool {
	if strings.Contains(u, "@") || strings.Contains(u, "{secret:") || secret.LooksLikeSecret(u) {
		return false
	}
	for _, r := range u {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '\\' {
			return false
		}
	}
	if rest, ok := strings.CutPrefix(u, "https://"); ok {
		return rest != ""
	}
	if rest, ok := strings.CutPrefix(u, "http://"); ok {
		if after, okV4 := strings.CutPrefix(rest, "127.0.0.1"); okV4 {
			return after == "" || strings.HasPrefix(after, "/") || strings.HasPrefix(after, ":")
		}
		if after, okV6 := strings.CutPrefix(rest, "[::1]"); okV6 {
			return after == "" || strings.HasPrefix(after, "/") || strings.HasPrefix(after, ":")
		}
	}
	return false
}

func tomlComments(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		var quote byte
		escaped := false
		for i := 0; i < len(line); i++ {
			c := line[i]
			switch {
			case quote == '"' && escaped:
				escaped = false
			case quote == '"' && c == '\\':
				escaped = true
			case quote != 0 && c == quote:
				quote = 0
			case quote == 0 && (c == '"' || c == '\''):
				quote = c
			case quote == 0 && c == '#':
				out = append(out, line[i+1:])
				i = len(line)
			}
		}
	}
	return out
}

func quotedStrings(text string) []string {
	var out []string
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c != '"' && c != '\'' {
			continue
		}
		var b strings.Builder
		escaped := false
		for i++; i < len(text); i++ {
			d := text[i]
			if c == '"' && escaped {
				b.WriteByte(d)
				escaped = false
				continue
			}
			if c == '"' && d == '\\' {
				escaped = true
				continue
			}
			if d == c || d == '\n' {
				break
			}
			b.WriteByte(d)
		}
		out = append(out, b.String())
	}
	return out
}

func rawTextHoldsKeyAssignment(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		eq := strings.IndexByte(trimmed, '=')
		if eq <= 0 {
			continue
		}
		k := strings.Trim(strings.TrimSpace(trimmed[:eq]), `"'`)
		v := strings.Trim(strings.TrimSpace(trimmed[eq+1:]), `"'`)
		if _, isRef := catalog.SecretRef(v); isRef {
			continue
		}
		if secret.InEnv(k, v) || secret.LooksLikeSecret(v) {
			return true
		}
	}
	return false
}

func scrubTOMLError(err error) string {
	var se *tomlSyntaxError
	if errors.As(err, &se) {
		if se.msg == "" {
			return fmt.Sprintf("not valid TOML at line %d, column %d", se.line, se.col)
		}
		return fmt.Sprintf("not valid TOML at line %d, column %d: %s", se.line, se.col, scrubMCPError(se.msg))
	}
	return scrubMCPError(err.Error())
}

func scrubMCPErrorForTable(err error, tbl *tomlTableMap) string {
	var me catalog.MCPError
	if errors.As(err, &me) && me.Kind == catalog.MCPErrSecret {
		return me.Error()
	}
	msg := err.Error()
	if tbl != nil {
		var vals []string
		collectTOMLScalars(tomlValue{kind: tomlTable, table: tbl}, &vals)
		sort.Slice(vals, func(i, j int) bool {
			return len(vals[i]) > len(vals[j])
		})
		for _, v := range vals {
			if len(v) >= 3 {
				msg = strings.ReplaceAll(msg, v, "…")
			}
		}
	}
	return scrubMCPError(msg)
}

func collectTOMLScalars(v tomlValue, out *[]string) {
	switch v.kind {
	case tomlString:
		*out = append(*out, v.str)
	case tomlInt:
		*out = append(*out, strconv.FormatInt(v.intVal, 10))
		if v.raw != "" {
			*out = append(*out, v.raw)
		}
	case tomlFloat:
		if v.raw != "" {
			*out = append(*out, v.raw)
		}
		*out = append(*out, strconv.FormatFloat(v.floatVal, 'g', -1, 64))
	case tomlDatetime:
		if v.raw != "" {
			*out = append(*out, v.raw)
		}
	case tomlBool:
	case tomlArray:
		for _, elem := range v.arr {
			collectTOMLScalars(elem, out)
		}
	case tomlTable:
		if v.table != nil {
			for _, k := range v.table.keys {
				collectTOMLScalars(v.table.vals[k], out)
			}
		}
	}
}

func scrubMCPError(msg string) string {
	if first, _, cut := strings.Cut(msg, "\n"); cut {
		msg = first
	}
	msg = scrubQuotedSnippets(msg)
	msg = scrubBacktickSnippets(msg)
	words := strings.Split(msg, " ")
	for i, w := range words {
		trimmed := strings.Trim(w, "\"'`,;()")
		if trimmed != "" && secret.LooksLikeSecret(trimmed) {
			words[i] = "…"
		}
	}
	out := strings.Join(words, " ")
	if secret.LooksLikeSecret(out) || secret.InScript(out) {
		return secret.Refusal
	}
	return out
}

func isSafeQuotedLiteral(s string) bool {
	switch s {
	case "…", "oauth2", "per-server", "unified", "bearer", "local", "hub", "remote",
		"{secret:<name>}", "mixtape", "all", "only", "except":
		return true
	default:
		return isPlainTOMLFieldName(s)
	}
}

func isPlainTOMLFieldName(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for i := range len(s) {
		b := s[i]
		if (b < 'a' || b > 'z') && b != '_' {
			return false
		}
	}
	return true
}

func isSafeBacktickToken(s string) bool {
	if s == "…" || isPlainTOMLFieldName(s) {
		return true
	}
	switch s {
	case "$NAME", "${…}", "{env:…}", "{file:…}", "$HOME/", "!", "..", "[…]", `\`,
		"gateway.mode", "oauth2", "per-server", "unified", "bearer",
		"(a name that looks like a key)":
		return true
	default:
		return false
	}
}

func scrubQuotedSnippets(msg string) string {
	var b strings.Builder
	b.Grow(len(msg))
	for i := 0; i < len(msg); {
		if msg[i] != '"' {
			b.WriteByte(msg[i])
			i++
			continue
		}
		j := i + 1
		escaped := false
		closed := false
		for j < len(msg) {
			c := msg[j]
			if escaped {
				escaped = false
				j++
				continue
			}
			if c == '\\' {
				escaped = true
				j++
				continue
			}
			if c == '"' {
				closed = true
				break
			}
			j++
		}
		if !closed {
			b.WriteString(`"…"`)
			break
		}
		inner := msg[i+1 : j]
		if isSafeQuotedLiteral(inner) {
			b.WriteString(msg[i : j+1])
		} else {
			b.WriteString(`"…"`)
		}
		i = j + 1
	}
	return b.String()
}

func scrubBacktickSnippets(msg string) string {
	parts := strings.Split(msg, "`")
	if len(parts) < 3 {
		return msg
	}
	for i := 1; i+1 < len(parts); i += 2 {
		if !isSafeBacktickToken(parts[i]) {
			parts[i] = "…"
		}
	}
	return strings.Join(parts, "`")
}

func decodeLocalMCPDef(tbl *tomlTableMap) (catalog.MCPServerDef, error) {
	var def catalog.MCPServerDef
	def.Kind = catalog.MCPKindLocal
	if v, ok := tbl.get("command"); ok {
		s, okStr := v.asString()
		if !okStr {
			return def, &userError{msg: mcpTypeErrorMsg}
		}
		def.Command = s
	}
	var err error
	if def.Args, err = tomlStringSlice(tbl, "args"); err != nil {
		return def, err
	}
	if def.Env, err = tomlStringMap(tbl, "env"); err != nil {
		return def, err
	}
	if def.Requires, err = tomlStringSlice(tbl, "requires"); err != nil {
		return def, err
	}
	if def.Machines, err = tomlStringSlice(tbl, "machines"); err != nil {
		return def, err
	}
	if def.Harnesses, err = decodeHarnessFilter(tbl); err != nil {
		return def, err
	}
	if v, ok := tbl.get("description"); ok {
		desc, okStr := v.asString()
		if !okStr {
			return def, &userError{msg: mcpTypeErrorMsg}
		}
		def.Description = &desc
	}
	return def, nil
}

func decodeGatewayMCPDef(kind catalog.MCPKind, tbl *tomlTableMap) (catalog.GatewayDef, error) {
	var def catalog.GatewayDef
	def.Kind = kind
	var err error
	if def.Command, err = tomlOptStringChecked(tbl, "command"); err != nil {
		return def, err
	}
	if def.Args, err = tomlStringSlice(tbl, "args"); err != nil {
		return def, err
	}
	if def.Env, err = tomlStringMap(tbl, "env"); err != nil {
		return def, err
	}
	if def.URL, err = tomlOptStringChecked(tbl, "url"); err != nil {
		return def, err
	}
	if def.Key, err = tomlOptStringChecked(tbl, "key"); err != nil {
		return def, err
	}
	if def.Header, err = tomlOptStringChecked(tbl, "header"); err != nil {
		return def, err
	}
	if def.Tools, err = tomlStringSlice(tbl, "tools"); err != nil {
		return def, err
	}
	if def.ApproveTools, err = tomlStringSlice(tbl, "approve_tools"); err != nil {
		return def, err
	}
	if v, ok := tbl.get("approve_destructive"); ok {
		b, okBool := v.asBool()
		if !okBool {
			return def, &userError{msg: mcpTypeErrorMsg}
		}
		def.ApproveDestructive = b
	}
	if def.Auth, err = tomlOptStringChecked(tbl, "auth"); err != nil {
		return def, err
	}
	if def.OAuthScopes, err = tomlStringSlice(tbl, "oauth_scopes"); err != nil {
		return def, err
	}
	if def.OAuthClientID, err = tomlOptStringChecked(tbl, "oauth_client_id"); err != nil {
		return def, err
	}
	if def.OAuthClientSecret, err = tomlOptStringChecked(tbl, "oauth_client_secret"); err != nil {
		return def, err
	}
	if def.OAuthAuthorizeURL, err = tomlOptStringChecked(tbl, "oauth_authorize_url"); err != nil {
		return def, err
	}
	if def.OAuthTokenURL, err = tomlOptStringChecked(tbl, "oauth_token_url"); err != nil {
		return def, err
	}
	if def.Machines, err = tomlStringSlice(tbl, "machines"); err != nil {
		return def, err
	}
	if def.Harnesses, err = decodeHarnessFilter(tbl); err != nil {
		return def, err
	}
	if def.Description, err = tomlOptStringChecked(tbl, "description"); err != nil {
		return def, err
	}
	if v, ok := tbl.get("network"); ok {
		b, okBool := v.asBool()
		if !okBool {
			return def, &userError{msg: mcpTypeErrorMsg}
		}
		def.Network = &b
	}
	return def, nil
}

func tomlOptStringChecked(tbl *tomlTableMap, key string) (*string, error) {
	v, ok := tbl.get(key)
	if !ok {
		return nil, nil //nolint:nilnil // optional TOML field absent
	}
	s, okStr := v.asString()
	if !okStr {
		return nil, &userError{msg: mcpTypeErrorMsg}
	}
	return &s, nil
}

func decodeHarnessFilter(tbl *tomlTableMap) (*catalog.HarnessFilter, error) {
	raw, exists := tbl.get("harnesses")
	if !exists {
		return nil, nil //nolint:nilnil // optional TOML field absent
	}
	switch raw.kind {
	case tomlArray:
		kinds, err := parseMCPHarnessList(raw.arr)
		if err != nil {
			return nil, err
		}
		return &catalog.HarnessFilter{Value: catalog.HarnessFilterOnly{Harnesses: kinds}}, nil
	case tomlTable:
		if raw.table == nil {
			return nil, fmt.Errorf("harnesses table must have 'only' or 'except'")
		}
		for _, k := range raw.table.keys {
			if k != "only" && k != "except" {
				return nil, fmt.Errorf("unknown key `%s` in harnesses", shownMCPName(k))
			}
		}
		_, hasOnly := raw.table.get("only")
		_, hasExcept := raw.table.get("except")
		if hasOnly && hasExcept {
			return nil, fmt.Errorf("harnesses table must have 'only' or 'except', not both")
		}
		if onlyVal, ok := raw.table.get("only"); ok {
			arr, okArr := onlyVal.asArray()
			if !okArr {
				return nil, fmt.Errorf("harnesses.only must be an array")
			}
			list, err := parseMCPHarnessList(arr)
			if err != nil {
				return nil, err
			}
			return &catalog.HarnessFilter{Value: catalog.HarnessFilterOnly{Harnesses: list}}, nil
		}
		if exceptVal, ok := raw.table.get("except"); ok {
			arr, okArr := exceptVal.asArray()
			if !okArr {
				return nil, fmt.Errorf("harnesses.except must be an array")
			}
			list, err := parseMCPHarnessList(arr)
			if err != nil {
				return nil, err
			}
			return &catalog.HarnessFilter{Value: catalog.HarnessFilterExcept{Harnesses: list}}, nil
		}
		return nil, fmt.Errorf("harnesses table must have 'only' or 'except'")
	case tomlString, tomlBool, tomlInt, tomlFloat, tomlDatetime:
		return nil, fmt.Errorf("harnesses must be a list or table")
	}
	return nil, fmt.Errorf("harnesses must be a list or table")
}

func parseMCPHarnessList(arr []tomlValue) ([]kernel.HarnessKind, error) {
	out := make([]kernel.HarnessKind, 0, len(arr))
	for _, item := range arr {
		s, ok := item.asString()
		if !ok {
			return nil, fmt.Errorf("harnesses entry must be a string")
		}
		if kernel.IsRetiredHarness(s) {
			continue
		}
		k, err := kernel.ParseHarnessKind(s)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, nil
}

func tomlStringSlice(tbl *tomlTableMap, key string) ([]string, error) {
	raw, exists := tbl.get(key)
	if !exists {
		return nil, nil
	}
	arr, ok := raw.asArray()
	if !ok {
		return nil, fmt.Errorf("%s must be a list of strings", key)
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		s, ok := item.asString()
		if !ok {
			return nil, fmt.Errorf("%s entries must be strings", key)
		}
		out = append(out, s)
	}
	return out, nil
}

func tomlStringMap(tbl *tomlTableMap, key string) (map[string]string, error) {
	raw, exists := tbl.get(key)
	if !exists {
		return nil, nil //nolint:nilnil // optional TOML field absent
	}
	m, ok := raw.asTable()
	if !ok {
		return nil, fmt.Errorf("%s must be a table of strings", key)
	}
	out := make(map[string]string, len(m.vals))
	for _, k := range m.keys {
		s, ok := m.vals[k].asString()
		if !ok {
			return nil, fmt.Errorf("%s.%s must be a string", key, k)
		}
		out[k] = s
	}
	return out, nil
}

// Unpinned tracks the set of MCP servers currently present in mcp.toml so outside
// scanners can tell managed servers from unmanaged ones.
type Unpinned struct {
	names map[string]struct{}
}

// NewUnpinned constructs an Unpinned set from a parsed MCPList.
func NewUnpinned(list MCPList) Unpinned {
	names := make(map[string]struct{}, len(list.Servers)+len(list.Gateway))
	for _, s := range list.Servers {
		names[s.Name.String()] = struct{}{}
	}
	for _, s := range list.Gateway {
		names[s.Name.String()] = struct{}{}
	}
	return Unpinned{names: names}
}

// UnpinnedForHub reads knowledge/mcp.toml (when present) and builds an Unpinned set.
func UnpinnedForHub(knowledge string) Unpinned {
	data, err := safefs.ReadBoundedRegular(filepath.Join(knowledge, catalog.MCPFile), maxMCPFileBytes)
	if err != nil {
		return Unpinned{}
	}
	return NewUnpinned(ParseMCP(string(data)))
}

// Holds reports whether name is in the managed MCP set.
func (u Unpinned) Holds(name string) bool {
	_, ok := u.names[name]
	return ok
}

// OutsideServer describes one unmanaged MCP server discovered in a harness config.
type OutsideServer struct {
	Key        string
	Kind       kernel.HarnessKind
	File       string
	Shown      string
	Name       string
	Remote     bool
	Transport  catalog.OutsideMCPTransport
	KeyHeld    bool
	Command    string
	Args       []string
	Env        map[string]string
	URL        string
	HasURL     bool
	SecretKeys []string
	Kept       bool
}

func readKnownMCPRecord(home string, kind harness.Kind) harness.Known {
	var rel string
	switch kind {
	case harness.HarnessCodex:
		rel = ".local/state/mixtape-client/codex-mcp.json"
	case harness.HarnessT3:
		rel = ".local/state/mixtape-client/t3-mcp.json"
	case harness.HarnessClaudeDesktop:
		rel = ".local/state/mixtape-client/claude-desktop-mcp.json"
	case harness.HarnessClaudeCode, harness.HarnessOpenCode, harness.HarnessPi,
		harness.HarnessAntigravity, harness.HarnessAmp, harness.HarnessMuse,
		harness.HarnessGrok, harness.HarnessCursor, harness.HarnessCopilot,
		harness.HarnessKiro, harness.HarnessHerdr:
		return nil
	default:
		return nil
	}
	raw, err := safefs.ReadBoundedRegular(filepath.Join(home, filepath.FromSlash(rel)), maxMCPConfig)
	if err != nil {
		return nil
	}
	var wire map[string][]string
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil
	}
	out := make(harness.Known, len(wire))
	for name, fps := range wire {
		set := make(map[string]struct{}, len(fps))
		for _, fp := range fps {
			set[fp] = struct{}{}
		}
		out[name] = set
	}
	return out
}

// ScanOutsideMCP scans all known harness MCP config files under home for unmanaged
// MCP servers without modifying any file.
func ScanOutsideMCP(home string, managed Unpinned, keep catalog.Keep) []OutsideServer {
	var out []OutsideServer
	for _, entry := range harness.OutsideFiles {
		full := filepath.Join(home, filepath.FromSlash(entry.File))
		data, err := safefs.ReadBoundedRegular(full, maxMCPConfig)
		if err != nil {
			continue
		}
		known := readKnownMCPRecord(home, entry.Kind)
		found := harness.OutsideServersKnown(entry.Kind, entry.File, data, known)
		for _, srv := range found {
			if managed.Holds(srv.Name) {
				continue
			}
			kKind := harnessKindToKernel(entry.Kind)
			shown := srv.Shown
			if shown == "" {
				shown = entry.File + ":" + srv.Name
			}
			displayFile := entry.File
			if !strings.HasPrefix(displayFile, "~/") && !strings.HasPrefix(displayFile, "/") {
				displayFile = "~/" + displayFile
			}
			mcpKey := fmt.Sprintf("mcp:%s:%s#%s", kKind.ID(), displayFile, srv.Name)
			legacyKey := fmt.Sprintf("mcp:%s:%s#%s", kKind.ID(), entry.File, srv.Name)
			kept := slices.Contains(keep.Items, mcpKey) || slices.Contains(keep.Items, legacyKey)
			var transport catalog.OutsideMCPTransport
			switch srv.Transport {
			case harness.TransportHTTP:
				transport = catalog.TransportHTTP
			case harness.TransportSSE:
				transport = catalog.TransportSSE
			case harness.TransportStdio:
				transport = catalog.TransportStdio
			default:
				transport = catalog.TransportStdio
			}
			out = append(out, OutsideServer{
				Key:        mcpKey,
				Kind:       kKind,
				File:       entry.File,
				Shown:      shown,
				Name:       srv.Name,
				Remote:     srv.Remote,
				Transport:  transport,
				KeyHeld:    srv.KeyHeld,
				Command:    srv.Command,
				Args:       srv.Args,
				Env:        srv.Env,
				URL:        srv.URL,
				HasURL:     srv.HasURL,
				SecretKeys: srv.SecretKeys,
				Kept:       kept,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].File < out[j].File
	})
	return out
}

// SuggestMCPSlug produces a valid slug candidate from an outside MCP server name.
func SuggestMCPSlug(raw string) string {
	slug := slugifyName(raw)
	if slug == "" {
		return "mcp-server"
	}
	if len(slug) > kernel.MaxSlugLen {
		slug = strings.TrimRight(slug[:kernel.MaxSlugLen], "-")
	}
	return slug
}

// OutsideMCPCleanupNotice explains when an imported MCP server cannot be auto-removed
// from its source config file.
func OutsideMCPCleanupNotice(kind kernel.HarnessKind, file string) string {
	hKind := kernelKindToHarness(kind)
	cfg, has := harness.MCPConfig(hKind)
	if has && cfg == file {
		return ""
	}
	return "Remove the old entry from " + file + " yourself"
}

// RemoteAuth configures authentication for a remote MCP server in mcp.toml.
type RemoteAuth struct {
	Key               string
	Header            string
	OAuth             bool
	OAuthScopes       []string
	OAuthClientID     string
	OAuthClientSecret string
	OAuthAuthorizeURL string
	OAuthTokenURL     string
}

// ServerInput carries the fields for creating or updating one [servers.<name>]
// entry in mcp.toml.
type ServerInput struct {
	Name               string
	Kind               catalog.MCPKind
	Command            string
	Args               []string
	Env                map[string]string
	Requires           []string
	URL                string
	Auth               RemoteAuth
	Tools              []string
	ApproveTools       []string
	ApproveDestructive bool
	Machines           []string
	Harnesses          *catalog.HarnessFilter
	Description        string
	Network            *bool
}

// CheckMCPServer validates ServerInput and ensures no literal secrets enter mcp.toml.
func CheckMCPServer(in ServerInput) error {
	if _, err := kernel.NewSlug(in.Name); err != nil {
		return err
	}
	for k, v := range in.Env {
		if _, isRef := catalog.SecretRef(v); isRef {
			continue
		}
		if secret.InEnv(k, v) || secret.LooksLikeSecret(v) {
			return &userError{msg: secret.Refusal}
		}
	}
	if secret.InCommand(in.Command, in.Args) {
		return &userError{msg: secret.Refusal}
	}
	if in.URL != "" && secret.LooksLikeSecret(in.URL) {
		return &userError{msg: secret.Refusal}
	}
	kind := in.Kind
	if kind == "" {
		kind = catalog.MCPKindLocal
	}
	switch kind {
	case catalog.MCPKindLocal:
		def := catalog.MCPServerDef{
			Kind:      catalog.MCPKindLocal,
			Command:   in.Command,
			Args:      in.Args,
			Env:       in.Env,
			Requires:  in.Requires,
			Machines:  in.Machines,
			Harnesses: in.Harnesses,
		}
		if in.Description != "" {
			desc := in.Description
			def.Description = &desc
		}
		_, err := catalog.NewLocalServer(in.Name, def)
		return err
	case catalog.MCPKindHub, catalog.MCPKindRemote:
		def := gatewayDefFromInput(in)
		_, err := catalog.NewGatewayServer(in.Name, def)
		return err
	default:
		return fmt.Errorf("unknown server kind %q", kind)
	}
}

func gatewayDefFromInput(in ServerInput) catalog.GatewayDef {
	def := catalog.GatewayDef{
		Kind:               in.Kind,
		Args:               in.Args,
		Env:                in.Env,
		Tools:              in.Tools,
		ApproveTools:       in.ApproveTools,
		ApproveDestructive: in.ApproveDestructive,
		Machines:           in.Machines,
		Harnesses:          in.Harnesses,
		Network:            in.Network,
	}
	if in.Command != "" {
		cmd := in.Command
		def.Command = &cmd
	}
	if in.URL != "" {
		u := in.URL
		def.URL = &u
	}
	if in.Auth.Key != "" {
		k := in.Auth.Key
		def.Key = &k
	}
	if in.Auth.Header != "" {
		h := in.Auth.Header
		def.Header = &h
	}
	if in.Auth.OAuth {
		auth := "oauth2"
		def.Auth = &auth
		def.OAuthScopes = in.Auth.OAuthScopes
		if in.Auth.OAuthClientID != "" {
			v := in.Auth.OAuthClientID
			def.OAuthClientID = &v
		}
		if in.Auth.OAuthClientSecret != "" {
			v := in.Auth.OAuthClientSecret
			def.OAuthClientSecret = &v
		}
		if in.Auth.OAuthAuthorizeURL != "" {
			v := in.Auth.OAuthAuthorizeURL
			def.OAuthAuthorizeURL = &v
		}
		if in.Auth.OAuthTokenURL != "" {
			v := in.Auth.OAuthTokenURL
			def.OAuthTokenURL = &v
		}
	}
	if in.Description != "" {
		desc := in.Description
		def.Description = &desc
	}
	return def
}

// UpsertMCPServer returns updated mcp.toml text with server in added or replaced,
// preserving version = 1, comments, and unmanaged top-level fields.
func UpsertMCPServer(current string, in ServerInput) (string, error) {
	if err := CheckMCPServer(in); err != nil {
		return "", err
	}
	if strings.TrimSpace(current) == "" {
		rendered := "version = 1\n\n" + renderMCPServerSection(in.Name, serverInputToTOML(in))
		if MCPHoldsKey(rendered) {
			return "", &userError{msg: secret.Refusal}
		}
		return rendered, nil
	}
	root, err := parseTOML(current)
	if err != nil {
		return "", fmt.Errorf("parse mcp.toml: %s", scrubTOMLError(err))
	}
	if sv, ok := root.get("servers"); ok {
		if _, okTbl := sv.asTable(); !okTbl {
			return "", &userError{msg: "`servers` in mcp.toml isn't a table, so Mixtape won't change it."}
		}
	}
	section := renderMCPServerSection(in.Name, serverInputToTOML(in))
	rendered := upsertMCPServerInText(current, in.Name, section)
	if _, checkErr := parseTOML(rendered); checkErr != nil {
		// Fallback for unusual inline `servers = { ... }` layouts.
		var servers *tomlTableMap
		if sv, ok := root.get("servers"); ok {
			if st, okTbl := sv.asTable(); okTbl {
				servers = st
			}
		}
		if servers == nil {
			servers = newTOMLTable()
			root.set("servers", tomlValue{kind: tomlTable, table: servers})
		}
		servers.set(in.Name, tomlValue{kind: tomlTable, table: serverInputToTOML(in)})
		rendered = renderMCPTOML(root)
	}
	if MCPHoldsKey(rendered) {
		return "", &userError{msg: secret.Refusal}
	}
	return rendered, nil
}

// RemoveMCPServer returns updated mcp.toml text with server name removed,
// preserving version = 1, comments, and unmanaged top-level fields.
func RemoveMCPServer(current, name string) (string, bool, error) {
	if strings.TrimSpace(current) == "" {
		return current, false, nil
	}
	root, err := parseTOML(current)
	if err != nil {
		return "", false, fmt.Errorf("parse mcp.toml: %s", scrubTOMLError(err))
	}
	sv, ok := root.get("servers")
	if !ok {
		return current, false, nil
	}
	servers, ok := sv.asTable()
	if !ok {
		return current, false, nil
	}
	if !servers.has(name) {
		return current, false, nil
	}
	rendered, removed := removeMCPServerInText(current, name)
	if !removed {
		servers.remove(name)
		return renderMCPTOML(root), true, nil
	}
	if _, checkErr := parseTOML(rendered); checkErr != nil {
		servers.remove(name)
		// Fallback to structural re-render when inline table text couldn't be cleanly stripped.
		return renderMCPTOML(root), true, nil //nolint:nilerr // intentional structural fallback after valid initial parse
	}
	return rendered, true, nil
}

// SetMCPGatewayMode updates [gateway].mode (or top-level gateway_mode if present) in mcp.toml,
// preserving version = 1, comments, and unmanaged top-level fields.
func SetMCPGatewayMode(current string, mode catalog.GatewayMode) (string, error) {
	if mode != catalog.GatewayModePerServer && mode != catalog.GatewayModeUnified {
		return "", fmt.Errorf("invalid gateway mode %q", mode)
	}
	if strings.TrimSpace(current) == "" {
		return fmt.Sprintf("version = 1\n\n[gateway]\nmode = %s\n", formatTOMLBasicString(string(mode))), nil
	}
	root, err := parseTOML(current)
	if err != nil {
		return "", fmt.Errorf("parse mcp.toml: %s", scrubTOMLError(err))
	}
	rendered := setMCPGatewayModeInText(current, mode)
	if _, checkErr := parseTOML(rendered); checkErr != nil {
		var gw *tomlTableMap
		if gv, ok := root.get("gateway"); ok {
			if gt, okTbl := gv.asTable(); okTbl {
				gw = gt
			}
		}
		if gw == nil {
			gw = newTOMLTable()
			root.set("gateway", tomlValue{kind: tomlTable, table: gw})
		}
		gw.set("mode", tomlStrVal(string(mode)))
		return renderMCPTOML(root), nil
	}
	return rendered, nil
}

func tomlStrVal(s string) tomlValue {
	return tomlValue{kind: tomlString, str: s}
}

func tomlBoolVal(b bool) tomlValue {
	return tomlValue{kind: tomlBool, boolVal: b}
}

func tomlStrArrVal(ss []string) tomlValue {
	arr := make([]tomlValue, len(ss))
	for i, s := range ss {
		arr[i] = tomlStrVal(s)
	}
	return tomlValue{kind: tomlArray, arr: arr}
}

func serverInputToTOML(in ServerInput) *tomlTableMap {
	tbl := newTOMLTable()
	kind := in.Kind
	if kind == "" {
		kind = catalog.MCPKindLocal
	}
	if kind != catalog.MCPKindLocal {
		tbl.set("kind", tomlStrVal(string(kind)))
	}
	if in.Command != "" {
		tbl.set("command", tomlStrVal(in.Command))
	}
	if len(in.Args) > 0 {
		tbl.set("args", tomlStrArrVal(in.Args))
	}
	if len(in.Env) > 0 {
		envTbl := newTOMLTable()
		keys := sortedKeysStringMap(in.Env)
		for _, k := range keys {
			envTbl.set(k, tomlStrVal(in.Env[k]))
		}
		tbl.set("env", tomlValue{kind: tomlTable, table: envTbl})
	}
	if len(in.Requires) > 0 {
		tbl.set("requires", tomlStrArrVal(in.Requires))
	}
	if in.URL != "" {
		tbl.set("url", tomlStrVal(in.URL))
	}
	if in.Auth.Key != "" {
		tbl.set("key", tomlStrVal(in.Auth.Key))
	}
	if in.Auth.Header != "" && in.Auth.Header != "bearer" {
		tbl.set("header", tomlStrVal(in.Auth.Header))
	}
	if in.Auth.OAuth {
		tbl.set("auth", tomlStrVal("oauth2"))
		if len(in.Auth.OAuthScopes) > 0 {
			tbl.set("oauth_scopes", tomlStrArrVal(in.Auth.OAuthScopes))
		}
		if in.Auth.OAuthClientID != "" {
			tbl.set("oauth_client_id", tomlStrVal(in.Auth.OAuthClientID))
		}
		if in.Auth.OAuthClientSecret != "" {
			tbl.set("oauth_client_secret", tomlStrVal(in.Auth.OAuthClientSecret))
		}
		if in.Auth.OAuthAuthorizeURL != "" {
			tbl.set("oauth_authorize_url", tomlStrVal(in.Auth.OAuthAuthorizeURL))
		}
		if in.Auth.OAuthTokenURL != "" {
			tbl.set("oauth_token_url", tomlStrVal(in.Auth.OAuthTokenURL))
		}
	}
	if len(in.Tools) > 0 {
		tbl.set("tools", tomlStrArrVal(in.Tools))
	}
	if len(in.ApproveTools) > 0 {
		tbl.set("approve_tools", tomlStrArrVal(in.ApproveTools))
	}
	if in.ApproveDestructive {
		tbl.set("approve_destructive", tomlBoolVal(true))
	}
	if len(in.Machines) > 0 {
		tbl.set("machines", tomlStrArrVal(in.Machines))
	}
	if in.Harnesses != nil {
		switch fv := in.Harnesses.Value.(type) {
		case catalog.HarnessFilterOnly:
			ss := make([]string, len(fv.Harnesses))
			for i, h := range fv.Harnesses {
				ss[i] = string(h)
			}
			tbl.set("harnesses", tomlStrArrVal(ss))
		case catalog.HarnessFilterExcept:
			ss := make([]string, len(fv.Harnesses))
			for i, h := range fv.Harnesses {
				ss[i] = string(h)
			}
			sub := newTOMLTable()
			sub.set("except", tomlStrArrVal(ss))
			tbl.set("harnesses", tomlValue{kind: tomlTable, table: sub})
		}
	}
	if in.Description != "" {
		tbl.set("description", tomlStrVal(in.Description))
	}
	if in.Network != nil {
		tbl.set("network", tomlBoolVal(*in.Network))
	}
	return tbl
}

func renderMCPServerSection(name string, srvTbl *tomlTableMap) string {
	var b strings.Builder
	b.WriteString("[servers.")
	b.WriteString(formatTOMLKey(name))
	b.WriteString("]\n")
	writeTOMLServerFields(&b, name, srvTbl)
	return b.String()
}

type tomlTextSection struct {
	path  []string // nil for top-level header before first [table]
	lines []string
}

func splitTOMLSections(text string) []tomlTextSection {
	norm := strings.ReplaceAll(text, "\r\n", "\n")
	rawLines := strings.Split(strings.TrimSuffix(norm, "\n"), "\n")
	sections := []tomlTextSection{{path: nil}}
	for _, line := range rawLines {
		if path, isHdr := parseTOMLTableHeaderLine(line); isHdr {
			sections = append(sections, tomlTextSection{
				path:  path,
				lines: []string{line},
			})
			continue
		}
		cur := &sections[len(sections)-1]
		cur.lines = append(cur.lines, line)
	}
	return sections
}

func splitTrailingComments(lines []string) (body, trailing []string) {
	// Keep trailing comment lines attached to the next section when replacing/removing.
	end := len(lines)
	i := end
	for i > 0 && strings.TrimSpace(lines[i-1]) == "" {
		i--
	}
	// If the non-blank lines immediately before the next section are comments (preceded by a blank line or start),
	// leave them in body for normal preservation; only split blank lines if needed.
	return lines[:i], lines[i:]
}

func joinTOMLSections(sections []tomlTextSection) string {
	var lines []string
	for idx, sec := range sections {
		if len(sec.lines) == 0 {
			continue
		}
		if idx > 0 && len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) != "" {
			lines = append(lines, "")
		}
		lines = append(lines, sec.lines...)
	}
	// Collapse 3+ consecutive blank lines down to 1 blank line and trim leading blank lines.
	var cleaned []string
	blanks := 0
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			if len(cleaned) == 0 {
				continue
			}
			blanks++
			if blanks <= 1 {
				cleaned = append(cleaned, "")
			}
			continue
		}
		blanks = 0
		cleaned = append(cleaned, l)
	}
	for len(cleaned) > 0 && strings.TrimSpace(cleaned[len(cleaned)-1]) == "" {
		cleaned = cleaned[:len(cleaned)-1]
	}
	if len(cleaned) == 0 {
		return ""
	}
	return strings.Join(cleaned, "\n") + "\n"
}

func isServerSection(path []string, name string) bool {
	return len(path) >= 2 && path[0] == "servers" && path[1] == name
}

func parseTOMLAssignKeyPath(line string) ([]string, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "[") {
		return nil, false
	}
	p := &tomlParser{text: trimmed}
	path, err := p.parseKeyPath()
	if err != nil || len(path) == 0 {
		return nil, false
	}
	p.skipSpaces()
	if p.pos >= len(p.text) || p.text[p.pos] != '=' {
		return nil, false
	}
	return path, true
}

func upsertMCPServerInText(current, name, renderedSection string) string {
	sections := splitTOMLSections(current)
	newLines := strings.Split(strings.TrimSuffix(renderedSection, "\n"), "\n")

	replaced := false
	var out []tomlTextSection
	for _, sec := range sections {
		if isServerSection(sec.path, name) {
			if !replaced {
				// Preserve trailing comments that belonged to the following section.
				body, trailing := splitTrailingComments(sec.lines)
				var keepComments []string
				for j := len(body) - 1; j >= 0; j-- {
					t := strings.TrimSpace(body[j])
					if strings.HasPrefix(t, "#") {
						keepComments = append([]string{body[j]}, keepComments...)
					} else {
						break
					}
				}
				// Only preserve trailing comments if preceded by a blank line (so they were header comments for the next section).
				if len(keepComments) > 0 && len(body) > len(keepComments) && strings.TrimSpace(body[len(body)-len(keepComments)-1]) != "" {
					keepComments = nil
				}
				merged := append([]string(nil), newLines...)
				if len(keepComments) > 0 {
					merged = append(merged, "")
					merged = append(merged, keepComments...)
				}
				merged = append(merged, trailing...)
				out = append(out, tomlTextSection{path: []string{"servers", name}, lines: merged})
				replaced = true
			}
			continue
		}
		// Strip any dotted assignments for this server in root or [servers] section.
		if len(sec.path) == 0 || (len(sec.path) == 1 && sec.path[0] == "servers") {
			filtered := make([]string, 0, len(sec.lines))
			for _, line := range sec.lines {
				if kp, ok := parseTOMLAssignKeyPath(line); ok {
					if len(sec.path) == 0 && len(kp) >= 2 && kp[0] == "servers" && kp[1] == name {
						continue
					}
					if len(sec.path) == 1 && sec.path[0] == "servers" && len(kp) >= 1 && kp[0] == name {
						continue
					}
				}
				filtered = append(filtered, line)
			}
			sec.lines = filtered
		}
		out = append(out, sec)
	}
	if !replaced {
		out = append(out, tomlTextSection{path: []string{"servers", name}, lines: newLines})
	}
	return joinTOMLSections(out)
}

func removeMCPServerInText(current, name string) (string, bool) {
	sections := splitTOMLSections(current)
	removed := false
	var out []tomlTextSection
	for _, sec := range sections {
		if isServerSection(sec.path, name) {
			removed = true
			continue
		}
		if len(sec.path) == 0 || (len(sec.path) == 1 && sec.path[0] == "servers") {
			filtered := make([]string, 0, len(sec.lines))
			for _, line := range sec.lines {
				if kp, ok := parseTOMLAssignKeyPath(line); ok {
					if len(sec.path) == 0 && len(kp) >= 2 && kp[0] == "servers" && kp[1] == name {
						removed = true
						continue
					}
					if len(sec.path) == 1 && sec.path[0] == "servers" && len(kp) >= 1 && kp[0] == name {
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

func setMCPGatewayModeInText(current string, mode catalog.GatewayMode) string {
	sections := splitTOMLSections(current)
	modeVal := formatTOMLBasicString(string(mode))

	hasGatewaySection := false
	hasTopGatewayMode := false
	for _, sec := range sections {
		if len(sec.path) == 1 && sec.path[0] == "gateway" {
			hasGatewaySection = true
		}
		if len(sec.path) == 0 {
			for _, line := range sec.lines {
				if kp, ok := parseTOMLAssignKeyPath(line); ok && len(kp) == 1 && kp[0] == "gateway_mode" {
					hasTopGatewayMode = true
				}
			}
		}
	}

	if hasGatewaySection {
		for i := range sections {
			if len(sections[i].path) == 0 && hasTopGatewayMode {
				for j, line := range sections[i].lines {
					if kp, ok := parseTOMLAssignKeyPath(line); ok && len(kp) == 1 && kp[0] == "gateway_mode" {
						sections[i].lines[j] = "gateway_mode = " + modeVal
					}
				}
			}
			if len(sections[i].path) == 1 && sections[i].path[0] == "gateway" {
				updated := false
				for j, line := range sections[i].lines {
					if kp, ok := parseTOMLAssignKeyPath(line); ok && len(kp) == 1 && kp[0] == "mode" {
						sections[i].lines[j] = "mode = " + modeVal
						updated = true
					}
				}
				if !updated {
					body, trailing := splitTrailingComments(sections[i].lines)
					body = append(body, "mode = "+modeVal)
					sections[i].lines = append(body, trailing...)
				}
			}
		}
		return joinTOMLSections(sections)
	}

	if hasTopGatewayMode {
		for j, line := range sections[0].lines {
			if kp, ok := parseTOMLAssignKeyPath(line); ok && len(kp) == 1 && kp[0] == "gateway_mode" {
				sections[0].lines[j] = "gateway_mode = " + modeVal
			}
		}
		return joinTOMLSections(sections)
	}

	// Insert [gateway] section immediately after the top-level header (preserving version = 1, comments, and unmanaged top-level fields).
	gwSec := tomlTextSection{
		path:  []string{"gateway"},
		lines: []string{"[gateway]", "mode = " + modeVal},
	}
	out := make([]tomlTextSection, 0, len(sections)+1)
	out = append(out, sections[0], gwSec)
	out = append(out, sections[1:]...)
	return joinTOMLSections(out)
}

func renderMCPTOML(root *tomlTableMap) string {
	var b strings.Builder
	wroteTop := false
	// Preserve version first, then any other top-level non-table fields (e.g. gateway_mode or unmanaged fields).
	if vv, ok := root.get("version"); ok && vv.kind != tomlTable {
		b.WriteString("version = ")
		b.WriteString(formatTOMLValue(vv))
		b.WriteByte('\n')
		wroteTop = true
	}
	for _, k := range root.keys {
		if k == "version" || k == "gateway" || k == "servers" {
			continue
		}
		v := root.vals[k]
		if v.kind == tomlTable {
			continue
		}
		b.WriteString(formatTOMLKey(k))
		b.WriteString(" = ")
		b.WriteString(formatTOMLValue(v))
		b.WriteByte('\n')
		wroteTop = true
	}
	wroteSection := wroteTop
	if gv, ok := root.get("gateway"); ok {
		if gw, okTbl := gv.asTable(); okTbl && len(gw.keys) > 0 {
			if wroteSection {
				b.WriteByte('\n')
			}
			b.WriteString("[gateway]\n")
			writeTOMLTableFields(&b, gw)
			wroteSection = true
		}
	}
	for _, k := range root.keys {
		if k == "version" || k == "gateway" || k == "servers" {
			continue
		}
		if tbl, okTbl := root.vals[k].asTable(); okTbl {
			if wroteSection {
				b.WriteByte('\n')
			}
			writeNestedTOMLTable(&b, []string{k}, tbl)
			wroteSection = true
		}
	}
	if sv, ok := root.get("servers"); ok {
		if servers, okTbl := sv.asTable(); okTbl && len(servers.keys) > 0 {
			names := append([]string(nil), servers.keys...)
			sort.Strings(names)
			for _, name := range names {
				srvTbl, okSrv := servers.vals[name].asTable()
				if !okSrv {
					continue
				}
				if wroteSection {
					b.WriteByte('\n')
				}
				wroteSection = true
				b.WriteString("[servers.")
				b.WriteString(formatTOMLKey(name))
				b.WriteString("]\n")
				writeTOMLServerFields(&b, name, srvTbl)
			}
		}
	}
	return b.String()
}

func writeTOMLTableFields(b *strings.Builder, tbl *tomlTableMap) {
	keys := append([]string(nil), tbl.keys...)
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteString(formatTOMLKey(k))
		b.WriteString(" = ")
		b.WriteString(formatTOMLValue(tbl.vals[k]))
		b.WriteByte('\n')
	}
}

func writeTOMLServerFields(b *strings.Builder, name string, tbl *tomlTableMap) {
	preferred := []string{
		"kind", "description", "command", "args", "url", "key", "header",
		"auth", "oauth_scopes", "oauth_client_id", "oauth_client_secret",
		"oauth_authorize_url", "oauth_token_url", "tools", "approve_tools",
		"approve_destructive", "requires", "machines", "harnesses", "network",
	}
	seen := make(map[string]struct{}, len(tbl.vals))
	for _, k := range preferred {
		val, exists := tbl.get(k)
		if !exists || k == "env" {
			continue
		}
		seen[k] = struct{}{}
		b.WriteString(formatTOMLKey(k))
		b.WriteString(" = ")
		b.WriteString(formatTOMLValue(val))
		b.WriteByte('\n')
	}
	var extra []string
	for _, k := range tbl.keys {
		if k == "env" {
			continue
		}
		if _, ok := seen[k]; !ok {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	for _, k := range extra {
		b.WriteString(formatTOMLKey(k))
		b.WriteString(" = ")
		b.WriteString(formatTOMLValue(tbl.vals[k]))
		b.WriteByte('\n')
	}
	if ev, ok := tbl.get("env"); ok {
		if env, ok := ev.asTable(); ok && len(env.keys) > 0 {
			b.WriteString("\n[servers.")
			b.WriteString(formatTOMLKey(name))
			b.WriteString(".env]\n")
			writeTOMLTableFields(b, env)
		}
	}
}

// userError carries a user-facing message sentence (e.g., matching Rust copy verbatim)
// without tripping revive's error-strings check on errors.New/fmt.Errorf literals.
type userError struct {
	msg string
}

func (e *userError) Error() string {
	return e.msg
}

// ReadMCPFile reads knowledge/mcp.toml when present, returning empty string on ENOENT.
func ReadMCPFile(knowledge string) (string, error) {
	path := filepath.Join(knowledge, catalog.MCPFile)
	data, err := safefs.ReadBoundedRegular(path, maxMCPFileBytes)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return string(data), nil
}

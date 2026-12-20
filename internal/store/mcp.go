package store

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	maxMCPFileBytes = 512 * 1024
	maxMCPConfig    = 512 * 1024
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
			Reason: scrubMCPError(err.Error()),
		})
		return out
	}

	if gwVal, ok := root.get("gateway"); ok {
		if gwTbl, ok := gwVal.asTable(); ok {
			if mVal, ok := gwTbl.get("mode"); ok {
				if modeStr, ok := mVal.asString(); ok {
					switch catalog.GatewayMode(modeStr) {
					case catalog.GatewayModePerServer, catalog.GatewayModeUnified:
						out.GatewayMode = catalog.GatewayMode(modeStr)
					default:
						out.Unparsed = append(out.Unparsed, MCPFileError{
							Server: "gateway",
							Reason: fmt.Sprintf("unknown gateway mode %q", modeStr),
						})
					}
				}
			}
		}
	}

	serversVal, ok := root.get("servers")
	if !ok {
		return out
	}
	serversTbl, ok := serversVal.asTable()
	if !ok {
		return out
	}
	names := append([]string(nil), serversTbl.keys...)
	sort.Strings(names)

	for _, name := range names {
		rawEntry, ok := serversTbl.vals[name].asTable()
		if !ok {
			out.Unparsed = append(out.Unparsed, MCPFileError{
				Server: name,
				Reason: "entry must be a table",
			})
			continue
		}
		if MCPTableHoldsKey(rawEntry) {
			out.Unparsed = append(out.Unparsed, MCPFileError{
				Server: name,
				Reason: secret.Refusal,
			})
			continue
		}
		var kindStr string
		if kv, ok := rawEntry.get("kind"); ok {
			if s, ok := kv.asString(); ok {
				kindStr = s
			}
		}
		kind := catalog.MCPKind(kindStr)
		if kind == "" {
			kind = catalog.MCPKindLocal
		}
		switch kind {
		case catalog.MCPKindLocal:
			def, err := decodeLocalMCPDef(rawEntry)
			if err != nil {
				out.Unparsed = append(out.Unparsed, MCPFileError{
					Server: name,
					Reason: scrubMCPError(err.Error()),
				})
				continue
			}
			srv, err := catalog.NewLocalServer(name, def)
			if err != nil {
				out.Unparsed = append(out.Unparsed, MCPFileError{
					Server: name,
					Reason: scrubMCPError(err.Error()),
				})
				continue
			}
			out.Servers = append(out.Servers, srv)
		case catalog.MCPKindHub, catalog.MCPKindRemote:
			def, err := decodeGatewayMCPDef(kind, rawEntry)
			if err != nil {
				out.Unparsed = append(out.Unparsed, MCPFileError{
					Server: name,
					Reason: scrubMCPError(err.Error()),
				})
				continue
			}
			srv, err := catalog.NewGatewayServer(name, def)
			if err != nil {
				out.Unparsed = append(out.Unparsed, MCPFileError{
					Server: name,
					Reason: scrubMCPError(err.Error()),
				})
				continue
			}
			out.Gateway = append(out.Gateway, srv)
		default:
			out.Unparsed = append(out.Unparsed, MCPFileError{
				Server: name,
				Reason: fmt.Sprintf("unknown server kind %q", kindStr),
			})
		}
	}
	return out
}

// MCPHoldsKey reports whether raw mcp.toml text (including comments, broken TOML,
// or numeric credential values) contains anything that looks like a literal key/token.
func MCPHoldsKey(text string) bool {
	if secret.InScript(text) {
		return true
	}
	root, err := parseTOML(text)
	if err != nil {
		return rawTextHoldsKeyAssignment(text)
	}
	return tomlValueHoldsKey("", tomlValue{kind: tomlTable, table: root})
}

// MCPTableHoldsKey reports whether a parsed [servers.<name>] TOML table contains
// any literal credential value.
func MCPTableHoldsKey(tbl *tomlTableMap) bool {
	return tomlValueHoldsKey("", tomlValue{kind: tomlTable, table: tbl})
}

func tomlValueHoldsKey(key string, val tomlValue) bool {
	switch val.kind {
	case tomlTable:
		if val.table == nil {
			return false
		}
		for _, k := range val.table.keys {
			child := val.table.vals[k]
			if isSafeMCPMetadataKey(k) {
				if s, ok := child.asString(); ok {
					if secret.LooksLikeSecret(s) {
						return true
					}
					continue
				}
			}
			if tomlValueHoldsKey(k, child) {
				return true
			}
		}
		return false
	case tomlArray:
		for _, elem := range val.arr {
			if tomlValueHoldsKey(key, elem) {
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
		return key != "" && secret.KeyLikeName(key)
	case tomlBool, tomlDatetime:
		return false
	}
	return false
}

func isSafeMCPMetadataKey(k string) bool {
	switch k {
	case "key", "oauth_client_id", "oauth_client_secret", "oauth_authorize_url", "oauth_token_url", "header", "auth":
		return true
	default:
		return false
	}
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

func scrubMCPError(msg string) string {
	if secret.LooksLikeSecret(msg) || secret.InScript(msg) {
		return secret.Refusal
	}
	return msg
}

func decodeLocalMCPDef(tbl *tomlTableMap) (catalog.MCPServerDef, error) {
	var def catalog.MCPServerDef
	def.Kind = catalog.MCPKindLocal
	if v, ok := tbl.get("command"); ok {
		if s, ok := v.asString(); ok {
			def.Command = s
		}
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
		if desc, ok := v.asString(); ok {
			def.Description = &desc
		}
	}
	return def, nil
}

func decodeGatewayMCPDef(kind catalog.MCPKind, tbl *tomlTableMap) (catalog.GatewayDef, error) {
	var def catalog.GatewayDef
	def.Kind = kind
	if s, ok := tomlOptString(tbl, "command"); ok {
		def.Command = &s
	}
	var err error
	if def.Args, err = tomlStringSlice(tbl, "args"); err != nil {
		return def, err
	}
	if def.Env, err = tomlStringMap(tbl, "env"); err != nil {
		return def, err
	}
	if s, ok := tomlOptString(tbl, "url"); ok {
		def.URL = &s
	}
	if s, ok := tomlOptString(tbl, "key"); ok {
		def.Key = &s
	}
	if s, ok := tomlOptString(tbl, "header"); ok {
		def.Header = &s
	}
	if def.Tools, err = tomlStringSlice(tbl, "tools"); err != nil {
		return def, err
	}
	if def.ApproveTools, err = tomlStringSlice(tbl, "approve_tools"); err != nil {
		return def, err
	}
	if v, ok := tbl.get("approve_destructive"); ok {
		if b, ok := v.asBool(); ok {
			def.ApproveDestructive = b
		}
	}
	if s, ok := tomlOptString(tbl, "auth"); ok {
		def.Auth = &s
	}
	if def.OAuthScopes, err = tomlStringSlice(tbl, "oauth_scopes"); err != nil {
		return def, err
	}
	if s, ok := tomlOptString(tbl, "oauth_client_id"); ok {
		def.OAuthClientID = &s
	}
	if s, ok := tomlOptString(tbl, "oauth_client_secret"); ok {
		def.OAuthClientSecret = &s
	}
	if s, ok := tomlOptString(tbl, "oauth_authorize_url"); ok {
		def.OAuthAuthorizeURL = &s
	}
	if s, ok := tomlOptString(tbl, "oauth_token_url"); ok {
		def.OAuthTokenURL = &s
	}
	if def.Machines, err = tomlStringSlice(tbl, "machines"); err != nil {
		return def, err
	}
	if def.Harnesses, err = decodeHarnessFilter(tbl); err != nil {
		return def, err
	}
	if s, ok := tomlOptString(tbl, "description"); ok {
		def.Description = &s
	}
	if v, ok := tbl.get("network"); ok {
		if b, ok := v.asBool(); ok {
			def.Network = &b
		}
	}
	return def, nil
}

func tomlOptString(tbl *tomlTableMap, key string) (string, bool) {
	v, ok := tbl.get(key)
	if !ok {
		return "", false
	}
	return v.asString()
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
		if onlyVal, ok := raw.table.get("only"); ok {
			arr, ok := onlyVal.asArray()
			if !ok {
				return nil, fmt.Errorf("harnesses.only must be an array")
			}
			list, err := parseMCPHarnessList(arr)
			if err != nil {
				return nil, err
			}
			return &catalog.HarnessFilter{Value: catalog.HarnessFilterOnly{Harnesses: list}}, nil
		}
		if exceptVal, ok := raw.table.get("except"); ok {
			arr, ok := exceptVal.asArray()
			if !ok {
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
		found := harness.OutsideServers(entry.Kind, entry.File, data)
		for _, srv := range found {
			if managed.Holds(srv.Name) {
				continue
			}
			kKind := harnessKindToKernel(entry.Kind)
			shown := srv.Shown
			if shown == "" {
				shown = entry.File + ":" + srv.Name
			}
			kept := keep.Keeps(catalog.KeepAgent, shown) || keep.Keeps(catalog.KeepCommand, shown)
			transport := catalog.TransportStdio
			if srv.Transport == harness.TransportHTTP {
				transport = catalog.TransportHTTP
			}
			out = append(out, OutsideServer{
				Key:        shown,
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
		auth := "oauth"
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

// UpsertMCPServer returns updated mcp.toml text with server in added or replaced.
func UpsertMCPServer(current string, in ServerInput) (string, error) {
	if err := CheckMCPServer(in); err != nil {
		return "", err
	}
	root := newTOMLTable()
	if strings.TrimSpace(current) != "" {
		parsed, err := parseTOML(current)
		if err != nil {
			return "", fmt.Errorf("parse mcp.toml: %s", scrubMCPError(err.Error()))
		}
		root = parsed
	}
	var servers *tomlTableMap
	if sv, ok := root.get("servers"); ok {
		if st, ok := sv.asTable(); ok {
			servers = st
		}
	}
	if servers == nil {
		servers = newTOMLTable()
		root.set("servers", tomlValue{kind: tomlTable, table: servers})
	}
	servers.set(in.Name, tomlValue{kind: tomlTable, table: serverInputToTOML(in)})
	rendered := renderMCPTOML(root)
	if MCPHoldsKey(rendered) {
		return "", &userError{msg: secret.Refusal}
	}
	return rendered, nil
}

// RemoveMCPServer returns updated mcp.toml text with server name removed.
func RemoveMCPServer(current, name string) (string, bool, error) {
	if strings.TrimSpace(current) == "" {
		return current, false, nil
	}
	root, err := parseTOML(current)
	if err != nil {
		return "", false, fmt.Errorf("parse mcp.toml: %s", scrubMCPError(err.Error()))
	}
	sv, ok := root.get("servers")
	if !ok {
		return current, false, nil
	}
	servers, ok := sv.asTable()
	if !ok {
		return current, false, nil
	}
	if !servers.remove(name) {
		return current, false, nil
	}
	return renderMCPTOML(root), true, nil
}

// SetMCPGatewayMode updates [gateway].mode in mcp.toml.
func SetMCPGatewayMode(current string, mode catalog.GatewayMode) (string, error) {
	if mode != catalog.GatewayModePerServer && mode != catalog.GatewayModeUnified {
		return "", fmt.Errorf("invalid gateway mode %q", mode)
	}
	root := newTOMLTable()
	if strings.TrimSpace(current) != "" {
		parsed, err := parseTOML(current)
		if err != nil {
			return "", fmt.Errorf("parse mcp.toml: %s", scrubMCPError(err.Error()))
		}
		root = parsed
	}
	var gw *tomlTableMap
	if gv, ok := root.get("gateway"); ok {
		if gt, ok := gv.asTable(); ok {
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
	if in.Auth.Header != "" {
		tbl.set("header", tomlStrVal(in.Auth.Header))
	}
	if in.Auth.OAuth {
		tbl.set("auth", tomlStrVal("oauth"))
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

func renderMCPTOML(root *tomlTableMap) string {
	var b strings.Builder
	wroteSection := false
	if gv, ok := root.get("gateway"); ok {
		if gw, ok := gv.asTable(); ok && len(gw.keys) > 0 {
			b.WriteString("[gateway]\n")
			writeTOMLTableFields(&b, gw)
			wroteSection = true
		}
	}
	if sv, ok := root.get("servers"); ok {
		if servers, ok := sv.asTable(); ok && len(servers.keys) > 0 {
			names := append([]string(nil), servers.keys...)
			sort.Strings(names)
			for _, name := range names {
				srvTbl, ok := servers.vals[name].asTable()
				if !ok {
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

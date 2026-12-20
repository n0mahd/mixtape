//go:build unix

// Package gateway implements Mixtape's pure-Go MCP gateway: Streamable HTTP
// forwarding for remote servers, bubblewrap-sandboxed stdio bridging for
// hub-run servers, bounded response secret masking, OAuth2 PKCE + token
// refresh, passkey-backed tool approvals, cached tool discovery, machine
// gateway tokens, JSONL activity logging, and the /gateway/all meta-gateway.
package gateway

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/keystore"
)

const (
	// BuiltinServer is the reserved server name for the hub's built-in Mixtape MCP server.
	BuiltinServer = "mixtape"
	// MetaServer is the reserved server name for the unified lazy meta-gateway (/gateway/all).
	MetaServer = "all"
	// GatewayVersion is reported in MCP clientInfo and serverInfo payloads.
	GatewayVersion = "0.1.0"
)

// KeyHeaderKind selects how a static keystore secret is attached to upstream HTTP requests.
type KeyHeaderKind int

const (
	// KeyHeaderBearer sends `Authorization: Bearer <key>`.
	KeyHeaderBearer KeyHeaderKind = iota
	// KeyHeaderNamed sends `<Name>: <key>`, such as `X-Api-Key`.
	KeyHeaderNamed
)

// KeyHeader specifies how a remote server's key is placed on upstream requests.
type KeyHeader struct {
	Kind KeyHeaderKind
	Name string
}

// BearerHeader returns a KeyHeader that sends `Authorization: Bearer <key>`.
func BearerHeader() KeyHeader {
	return KeyHeader{Kind: KeyHeaderBearer}
}

// NamedHeader returns a KeyHeader that sends `<name>: <key>`.
func NamedHeader(name string) KeyHeader {
	return KeyHeader{Kind: KeyHeaderNamed, Name: name}
}

// EnvValueKind distinguishes plain environment values from keystore secret references.
type EnvValueKind int

const (
	// EnvPlain holds a literal non-secret environment string.
	EnvPlain EnvValueKind = iota
	// EnvSecret holds the keystore secret name referenced by `{secret:<name>}`.
	EnvSecret
)

// EnvValue represents one environment variable entry for a hub-run server.
type EnvValue struct {
	Kind  EnvValueKind
	Value string
}

// PlainEnv constructs a plain non-secret environment value.
func PlainEnv(v string) EnvValue {
	return EnvValue{Kind: EnvPlain, Value: v}
}

// SecretEnv constructs a keystore secret reference environment value.
func SecretEnv(keyName string) EnvValue {
	return EnvValue{Kind: EnvSecret, Value: keyName}
}

// OAuthSpec configures hub-managed OAuth2 for a remote MCP server.
type OAuthSpec struct {
	// TokenKey is the keystore name holding the sealed OAuthTokenBundle JSON.
	TokenKey        string
	Scopes          []string
	ClientID        string
	ClientSecretKey string
	AuthorizeURL    string
	TokenURL        string
}

// ServerKind distinguishes hub-run stdio servers from remote HTTP servers.
type ServerKind int

const (
	// ServerKindRemote forwards Streamable HTTP requests to an upstream URL.
	ServerKindRemote ServerKind = iota
	// ServerKindHub bridges Streamable HTTP requests to a sandboxed stdio child process.
	ServerKindHub
)

// HubConfig defines a hub-run stdio MCP server.
type HubConfig struct {
	Command string
	Args    []string
	Env     map[string]EnvValue
	// Network controls whether the bubblewrap sandbox shares the hub's network.
	Network bool
}

// RemoteConfig defines a remote HTTP MCP server.
type RemoteConfig struct {
	URL    string
	Key    string
	Header KeyHeader
	OAuth  *OAuthSpec
}

// Server is a validated MCP server configuration served by the gateway.
type Server struct {
	Name   string
	Kind   ServerKind
	Hub    *HubConfig
	Remote *RemoteConfig
	// Tools restricts callable and listed tools when non-nil.
	Tools map[string]struct{}
	// ApproveTools lists tools that always pause for owner approval.
	ApproveTools map[string]struct{}
	// ApproveDestructive pauses any tool annotated with destructiveHint=true (and not readOnlyHint=true).
	ApproveDestructive bool
	// Machines restricts allowed machine names (lowercase) when non-nil.
	Machines    map[string]struct{}
	Description string
}

// AllowsTool reports whether tool may be listed and invoked on this server.
func (s *Server) AllowsTool(tool string) bool {
	if s.Tools == nil {
		return true
	}
	_, ok := s.Tools[tool]
	return ok
}

// RequiresApproval reports whether invoking tool must pause for owner approval.
func (s *Server) RequiresApproval(tool string, isDestructive bool) bool {
	if _, ok := s.ApproveTools[tool]; ok {
		return true
	}
	return s.ApproveDestructive && isDestructive
}

// IsOAuth reports whether this server uses hub-managed OAuth2 authentication.
func (s *Server) IsOAuth() bool {
	return s.Kind == ServerKindRemote && s.Remote != nil && s.Remote.OAuth != nil
}

// AllowsMachine reports whether machine is permitted to access this server.
func (s *Server) AllowsMachine(machine string) bool {
	if s.Machines == nil {
		return true
	}
	_, ok := s.Machines[strings.ToLower(machine)]
	return ok
}

// KeyNames returns the sorted, deduplicated keystore key names referenced by this server.
func (s *Server) KeyNames() []string {
	var out []string
	switch s.Kind {
	case ServerKindRemote:
		if s.Remote != nil {
			if s.Remote.Key != "" {
				out = append(out, s.Remote.Key)
			}
			if s.Remote.OAuth != nil {
				if s.Remote.OAuth.TokenKey != "" {
					out = append(out, s.Remote.OAuth.TokenKey)
				}
				if s.Remote.OAuth.ClientSecretKey != "" {
					out = append(out, s.Remote.OAuth.ClientSecretKey)
				}
			}
		}
	case ServerKindHub:
		if s.Hub != nil {
			for _, v := range s.Hub.Env {
				if v.Kind == EnvSecret && v.Value != "" {
					out = append(out, v.Value)
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// ValidSlug reports whether name is a valid Mixtape slug: 1..64 lowercase ASCII
// letters, digits, and single internal hyphens.
func ValidSlug(name string) bool {
	if len(name) == 0 || len(name) > 64 {
		return false
	}
	prevHyphen := true
	for i := range len(name) {
		b := name[i]
		if (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') {
			prevHyphen = false
			continue
		}
		if b == '-' && !prevHyphen && i < len(name)-1 {
			prevHyphen = true
			continue
		}
		return false
	}
	return true
}

// ValidKeyName reports whether name is a valid Mixtape keystore key name.
func ValidKeyName(name string) bool {
	return keystore.ValidName(name)
}

// SecretRef parses a whole-value `{secret:<name>}` reference and returns the
// validated keystore name when matched.
func SecretRef(value string) (string, bool) {
	inner, ok := strings.CutPrefix(value, "{secret:")
	if !ok {
		return "", false
	}
	name, ok := strings.CutSuffix(inner, "}")
	if !ok || !ValidKeyName(name) {
		return "", false
	}
	return name, true
}

var loaderEnvNames = map[string]struct{}{
	"GCONV_PATH":       {},
	"GLIBC_TUNABLES":   {},
	"HOSTALIASES":      {},
	"LOCALDOMAIN":      {},
	"RES_OPTIONS":      {},
	"LOCPATH":          {},
	"NLSPATH":          {},
	"GETCONF_DIR":      {},
	"RESOLV_HOST_CONF": {},
	"NIS_PATH":         {},
	"IFS":              {},
	"BASH_ENV":         {},
	"ENV":              {},
	"ZDOTDIR":          {},
	"HOME":             {},
	"PATH":             {},
}

// LoaderEnv reports whether env name k is a dynamic linker, libc, shell startup,
// or hub-managed environment variable that a hub-run command may never set.
func LoaderEnv(k string) bool {
	up := strings.ToUpper(k)
	if strings.HasPrefix(up, "LD_") || strings.HasPrefix(up, "MALLOC_") {
		return true
	}
	_, blocked := loaderEnvNames[up]
	return blocked
}

// IsEnvName reports whether k is an allowed plain environment variable name
// (ASCII letters, digits, `_`, not starting with a digit, at most 128 bytes,
// and not a loader variable).
func IsEnvName(k string) bool {
	if len(k) == 0 || len(k) > 128 {
		return false
	}
	for i := range len(k) {
		b := k[i]
		isAlpha := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
		isDigit := b >= '0' && b <= '9'
		if i == 0 && !isAlpha {
			return false
		}
		if !isAlpha && !isDigit {
			return false
		}
	}
	return !LoaderEnv(k)
}

var reservedHeaderNames = map[string]struct{}{
	"host":                 {},
	"content-length":       {},
	"content-type":         {},
	"transfer-encoding":    {},
	"connection":           {},
	"cookie":               {},
	"accept":               {},
	"mcp-session-id":       {},
	"mcp-protocol-version": {},
	"mcp-method":           {},
	"mcp-name":             {},
	"last-event-id":        {},
}

// IsHeaderName reports whether h is a safe custom upstream secret header name.
func IsHeaderName(h string) bool {
	if len(h) == 0 || len(h) > 64 {
		return false
	}
	for i := range len(h) {
		b := h[i]
		ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-'
		if !ok {
			return false
		}
	}
	low := strings.ToLower(h)
	if _, reserved := reservedHeaderNames[low]; reserved {
		return false
	}
	return !strings.HasPrefix(low, "mcp-param-")
}

// CheckedURL validates a remote MCP or OAuth URL: https:// anywhere, or http://
// strictly to loopback IP literals (127.0.0.1 or [::1]), with ASCII authority,
// no userinfo, no secret values, and no control characters or backslashes.
func CheckedURL(rawURL string) (string, error) {
	scheme, rest, ok := strings.Cut(rawURL, "://")
	if !ok {
		return "", errors.New("`url` must start with https://")
	}
	authority := rest
	if idx := strings.IndexAny(rest, "/?#"); idx >= 0 {
		authority = rest[:idx]
	}
	for i := range len(authority) {
		if authority[i] >= 0x80 {
			return "", errors.New("`url`'s host must be written in ASCII (punycode, xn--…)")
		}
	}
	if authority == "" || strings.ContainsRune(authority, '@') {
		return "", errors.New("`url` needs a host and no user name or password")
	}
	if strings.Contains(rawURL, "{secret:") || secret.LooksLikeSecret(rawURL) {
		return "", errors.New("`url` looks like a secret")
	}
	for _, r := range rawURL {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '\\' {
			return "", errors.New("`url` can't hold spaces, control characters or `\\`")
		}
	}

	var host, port string
	var hasPort bool
	if strings.HasPrefix(authority, "[") {
		end := strings.IndexByte(authority, ']')
		if end <= 1 {
			return "", errors.New("`url`'s IPv6 host must be a whole address in `[…]`")
		}
		if _, err := netip.ParseAddr(authority[1:end]); err != nil {
			return "", errors.New("`url`'s IPv6 host must be a whole address in `[…]`")
		}
		after := authority[end+1:]
		if after != "" && !strings.HasPrefix(after, ":") {
			return "", errors.New("`url`'s IPv6 host must be a whole address in `[…]`")
		}
		host = authority[:end+1]
		if after != "" {
			port = after[1:]
			hasPort = true
		}
	} else {
		host, port, hasPort = strings.Cut(authority, ":")
	}

	if host == "" {
		return "", errors.New("`url`'s host must be a name or an IP address")
	}
	if !strings.HasPrefix(host, "[") {
		for i := range len(host) {
			b := host[i]
			valid := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '.' || b == '-'
			if !valid {
				return "", errors.New("`url`'s host must be a name or an IP address")
			}
		}
	}
	if hasPort {
		if port == "" {
			return "", errors.New("`url`'s port must be a number from 1 to 65535")
		}
		for i := range len(port) {
			if port[i] < '0' || port[i] > '9' {
				return "", errors.New("`url`'s port must be a number from 1 to 65535")
			}
		}
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return "", errors.New("`url`'s port must be a number from 1 to 65535")
		}
	}

	switch strings.ToLower(scheme) {
	case "https":
		return rawURL, nil
	case "http":
		if host == "127.0.0.1" || host == "[::1]" {
			return rawURL, nil
		}
		return "", errors.New("`url` must be https (http only to the hub's own machine, as 127.0.0.1 or [::1])")
	default:
		return "", errors.New("`url` must be https (http only to the hub's own machine, as 127.0.0.1 or [::1])")
	}
}

// Validate checks a Server's invariants using Mixtape's secret detector and
// gateway policy rules. Errors name only the field, never the offending value.
func (s *Server) Validate() error {
	if s == nil {
		return errors.New("server is nil")
	}
	if !ValidSlug(s.Name) {
		return errors.New("its name must be lowercase a-z, 0-9 and single hyphens, up to 64 characters")
	}
	if s.Name == BuiltinServer || s.Name == MetaServer {
		return fmt.Errorf("the name %q is reserved by Mixtape's MCP gateway", s.Name)
	}
	if secret.LooksLikeSecret(s.Name) {
		return errors.New("its name looks like a secret")
	}
	if s.Description != "" && secret.LooksLikeSecret(s.Description) {
		return errors.New("its description looks like a secret")
	}
	switch s.Kind {
	case ServerKindRemote:
		if s.Remote == nil {
			return errors.New("remote server config is missing")
		}
		if _, err := CheckedURL(s.Remote.URL); err != nil {
			return err
		}
		if s.Remote.Key != "" {
			if !ValidKeyName(s.Remote.Key) {
				return errors.New("`key` must be a keystore name: lowercase letters, digits, `.`, `-` and `_`")
			}
			if secret.LooksLikeSecret(s.Remote.Key) {
				return errors.New("`key` looks like a secret")
			}
		}
		if s.Remote.Header.Kind == KeyHeaderNamed {
			if secret.LooksLikeSecret(s.Remote.Header.Name) {
				return errors.New("`header` looks like a secret")
			}
			if !IsHeaderName(s.Remote.Header.Name) {
				return errors.New("`header` must be \"bearer\" or a header name such as X-Api-Key")
			}
		}
		if s.Remote.OAuth != nil {
			o := s.Remote.OAuth
			if !ValidKeyName(o.TokenKey) {
				return errors.New("OAuth token key name is invalid")
			}
			if o.ClientSecretKey != "" && (!ValidKeyName(o.ClientSecretKey) || secret.LooksLikeSecret(o.ClientSecretKey)) {
				return errors.New("`oauth_client_secret` must be a keystore name, never the secret itself")
			}
			if o.AuthorizeURL != "" {
				if _, err := CheckedURL(o.AuthorizeURL); err != nil {
					return err
				}
			}
			if o.TokenURL != "" {
				if _, err := CheckedURL(o.TokenURL); err != nil {
					return err
				}
			}
		}
	case ServerKindHub:
		if s.Hub == nil {
			return errors.New("hub server config is missing")
		}
		if strings.TrimSpace(s.Hub.Command) == "" {
			return errors.New("`command` is missing")
		}
		if strings.ContainsRune(s.Hub.Command, '/') && !strings.HasPrefix(s.Hub.Command, "/") && !strings.HasPrefix(s.Hub.Command, "~/") {
			return errors.New("`command` must be a name on the hub's PATH or a full path (/… or ~/…)")
		}
		if strings.Contains(s.Hub.Command, "{secret:") || secret.LooksLikeSecret(s.Hub.Command) {
			return errors.New("its command looks like a secret")
		}
		for _, a := range s.Hub.Args {
			if strings.Contains(a, "{secret:") {
				return errors.New("an argument references a secret (keys go in `env` as \"{secret:<name>}\")")
			}
		}
		if secret.InCommand(s.Hub.Command, s.Hub.Args) {
			return errors.New("an argument looks like a secret (keys go in `env` as \"{secret:<name>}\")")
		}
		for k, v := range s.Hub.Env {
			if secret.KeyLikeName(k) {
				return errors.New("an env name looks like a secret")
			}
			if LoaderEnv(k) {
				return fmt.Errorf("env %s can't be set: it changes how the command starts (HOME and PATH are the hub's)", k)
			}
			if !IsEnvName(k) {
				return errors.New("an env name must be letters, digits and _, not starting with a digit")
			}
			switch v.Kind {
			case EnvSecret:
				if !ValidKeyName(v.Value) || secret.LooksLikeSecret(v.Value) {
					return fmt.Errorf("env %s: invalid secret key name", k)
				}
			case EnvPlain:
				if secret.InEnv(k, v.Value) {
					return fmt.Errorf("env %s looks like a secret", k)
				}
			}
		}
	}
	return nil
}

// StringSet constructs a string set from slice elements.
func StringSet(items ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(items))
	for _, it := range items {
		m[it] = struct{}{}
	}
	return m
}

// LowerStringSet constructs a lowercase string set from slice elements.
func LowerStringSet(items ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(items))
	for _, it := range items {
		m[strings.ToLower(it)] = struct{}{}
	}
	return m
}

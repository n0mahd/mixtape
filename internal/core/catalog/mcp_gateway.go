package catalog

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

// ValidKeyName validates a keystore key name: [a-z0-9][a-z0-9._-]{0,63}.
func ValidKeyName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	b0 := name[0]
	if (b0 < 'a' || b0 > 'z') && (b0 < '0' || b0 > '9') {
		return false
	}
	for i := 1; i < len(name); i++ {
		b := name[i]
		ok := (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '.' || b == '_' || b == '-'
		if !ok {
			return false
		}
	}
	return true
}

// SecretRef extracts the keystore key name from a whole-value "{secret:<name>}" reference.
func SecretRef(value string) (string, bool) {
	rest, ok := strings.CutPrefix(value, "{secret:")
	if !ok {
		return "", false
	}
	name, ok := strings.CutSuffix(rest, "}")
	if !ok || !ValidKeyName(name) {
		return "", false
	}
	return name, true
}

// GatewayDef models one hub or remote [servers.<name>] entry in mcp.toml.
type GatewayDef struct {
	Kind               MCPKind
	Command            *string
	Args               []string
	Env                map[string]string
	URL                *string
	Key                *string
	Header             *string
	Tools              []string
	ApproveTools       []string
	ApproveDestructive bool
	Auth               *string
	OAuthScopes        []string
	OAuthClientID      *string
	OAuthClientSecret  *string
	OAuthAuthorizeURL  *string
	OAuthTokenURL      *string
	Machines           []string
	Harnesses          *HarnessFilter
	Description        *string
	Network            *bool
}

// KeyHeader is the sealed sum type describing how a remote server's key is sent upstream.
//
//sumtype:decl
type KeyHeader interface {
	isKeyHeader()
}

// KeyHeaderBearer sends `Authorization: Bearer <key>`.
type KeyHeaderBearer struct{}

func (KeyHeaderBearer) isKeyHeader() {}

// KeyHeaderNamed sends `<Name>: <key>`.
type KeyHeaderNamed struct{ Name string }

func (KeyHeaderNamed) isKeyHeader() {}

// EnvValue is the sealed sum type for one hub-run server environment value.
//
//sumtype:decl
type EnvValue interface {
	isEnvValue()
}

// EnvPlain is a literal non-secret environment string.
type EnvPlain struct{ Value string }

func (EnvPlain) isEnvValue() {}

// EnvSecret references a keystore entry `{secret:<KeyName>}`.
type EnvSecret struct{ KeyName string }

func (EnvSecret) isEnvValue() {}

// OAuthSpec holds validated hub-managed OAuth2 configuration for a remote MCP server.
type OAuthSpec struct {
	TokenKey        string
	Scopes          []string
	ClientID        *string
	ClientSecretKey *string
	AuthorizeURL    *string
	TokenURL        *string
}

// GatewayKind is the sealed sum type distinguishing hub-run vs remote gateway servers.
//
//sumtype:decl
type GatewayKind interface {
	isGatewayKind()
}

// GatewayHub runs a sandboxed stdio command on the hub.
type GatewayHub struct {
	Command string
	Args    []string
	Env     map[string]EnvValue
	Network bool
}

func (GatewayHub) isGatewayKind() {}

// GatewayRemote forwards Streamable HTTP requests to an upstream URL.
type GatewayRemote struct {
	URL    string
	Key    *string
	Header KeyHeader
	OAuth  *OAuthSpec
}

func (GatewayRemote) isGatewayKind() {}

// GatewayServer is a validated hub or remote MCP server behind the hub's gateway.
type GatewayServer struct {
	Name               kernel.Slug
	Kind               GatewayKind
	Tools              map[string]struct{}
	ApproveTools       map[string]struct{}
	ApproveDestructive bool
	Machines           map[string]struct{}
	Harnesses          *HarnessFilter
	Description        *string
}

var reservedGatewayHeaders = [...]string{
	"host", "content-length", "content-type", "transfer-encoding",
	"connection", "cookie", "accept", "mcp-session-id",
	"mcp-protocol-version", "mcp-method", "mcp-name", "last-event-id",
}

func isGatewayHeaderName(h string) bool {
	if h == "" || len(h) > 64 {
		return false
	}
	for i := range len(h) {
		b := h[i]
		ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-'
		if !ok {
			return false
		}
	}
	lower := strings.ToLower(h)
	if slices.Contains(reservedGatewayHeaders[:], lower) || strings.HasPrefix(lower, "mcp-param-") {
		return false
	}
	return true
}

// isValidIPv6Literal validates a standard RFC 4291 IPv6 text address (pure, zero net import).
func isValidIPv6Literal(s string) bool {
	if s == "" || strings.Count(s, "::") > 1 {
		return false
	}
	checkGroup := func(g string) bool {
		if g == "" || len(g) > 4 {
			return false
		}
		for i := range len(g) {
			b := g[i]
			ok := (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
			if !ok {
				return false
			}
		}
		return true
	}
	if left, right, compressed := strings.Cut(s, "::"); compressed {
		count := 0
		if left != "" {
			for g := range strings.SplitSeq(left, ":") {
				if !checkGroup(g) {
					return false
				}
				count++
			}
		}
		if right != "" {
			for g := range strings.SplitSeq(right, ":") {
				if !checkGroup(g) {
					return false
				}
				count++
			}
		}
		return count < 8
	}
	groups := strings.Split(s, ":")
	if len(groups) != 8 {
		return false
	}
	for _, g := range groups {
		if !checkGroup(g) {
			return false
		}
	}
	return true
}

func checkedGatewayURL(url string) (string, error) {
	bad := func(m string) error { return MCPError{Kind: MCPErrInvalid, Message: m} }
	scheme, rest, ok := strings.Cut(url, "://")
	if !ok {
		return "", bad("`url` must start with https://")
	}
	authority := rest
	if idx := strings.IndexAny(rest, "/?#"); idx >= 0 {
		authority = rest[:idx]
	}
	for i := range len(authority) {
		if authority[i] >= 0x80 {
			return "", bad("`url`'s host must be written in ASCII (punycode, xn--…)")
		}
	}
	if authority == "" || strings.Contains(authority, "@") {
		return "", bad("`url` needs a host and no user name or password")
	}
	if strings.Contains(url, "{secret:") || secret.LooksLikeSecret(url) {
		return "", MCPError{Kind: MCPErrSecret, Field: "its url"}
	}
	for _, r := range url {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '\\' {
			return "", bad("`url` can't hold spaces, control characters or `\\`")
		}
	}
	var host string
	var port *string
	if strings.HasPrefix(authority, "[") {
		end := strings.IndexByte(authority, ']')
		if end <= 0 || !isValidIPv6Literal(authority[1:end]) {
			return "", bad("`url`'s IPv6 host must be a whole address in `[…]`")
		}
		after := authority[end+1:]
		if after != "" && !strings.HasPrefix(after, ":") {
			return "", bad("`url`'s IPv6 host must be a whole address in `[…]`")
		}
		host = authority[:end+1]
		if p, hasPort := strings.CutPrefix(after, ":"); hasPort {
			port = &p
		}
	} else if h, p, hasPort := strings.Cut(authority, ":"); hasPort {
		host = h
		port = &p
	} else {
		host = authority
	}
	if host == "" {
		return "", bad("`url`'s host must be a name or an IP address")
	}
	if !strings.HasPrefix(host, "[") {
		for i := range len(host) {
			b := host[i]
			okByte := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '.' || b == '-'
			if !okByte {
				return "", bad("`url`'s host must be a name or an IP address")
			}
		}
	}
	if port != nil {
		p := *port
		if p == "" || !allHookDigits(p) {
			return "", bad("`url`'s port must be a number from 1 to 65535")
		}
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return "", bad("`url`'s port must be a number from 1 to 65535")
		}
	}
	switch strings.ToLower(scheme) {
	case "https":
		return url, nil
	case "http":
		if host == "127.0.0.1" || host == "[::1]" {
			return url, nil
		}
		return "", bad("`url` must be https (http only to the hub's own machine, as 127.0.0.1 or [::1])")
	default:
		return "", bad("`url` must be https (http only to the hub's own machine, as 127.0.0.1 or [::1])")
	}
}

var loaderEnvNames = [...]string{
	"GCONV_PATH", "GLIBC_TUNABLES", "HOSTALIASES", "LOCALDOMAIN", "RES_OPTIONS",
	"LOCPATH", "NLSPATH", "GETCONF_DIR", "RESOLV_HOST_CONF", "NIS_PATH",
	"IFS", "BASH_ENV", "ENV", "ZDOTDIR", "HOME", "PATH",
}

// LoaderEnv reports whether env name k changes dynamic linking or startup behavior
// and may never be supplied to a hub-run server.
func LoaderEnv(k string) bool {
	up := strings.ToUpper(k)
	return strings.HasPrefix(up, "LD_") || strings.HasPrefix(up, "MALLOC_") || slices.Contains(loaderEnvNames[:], up)
}

// IsEnvName reports whether k is a valid non-loader environment variable name for a hub server.
func IsEnvName(k string) bool {
	return isLocalEnvName(k) && !LoaderEnv(k)
}

func parseScopedNames(list []string, what string, lower bool) (map[string]struct{}, error) {
	out := make(map[string]struct{}, len(list))
	for _, n := range list {
		if !isPlainScopedWord(n) {
			return nil, MCPError{Kind: MCPErrInvalid, Message: fmt.Sprintf("`%s` holds a name that isn't letters, digits, `.`, `_`, `-` or `/`", what)}
		}
		if secret.LooksLikeSecret(n) {
			return nil, MCPError{Kind: MCPErrSecret, Field: fmt.Sprintf("`%s`", what)}
		}
		if lower {
			n = strings.ToLower(n)
		}
		out[n] = struct{}{}
	}
	return out, nil
}

// NewGatewayServer validates a hub or remote MCP server definition.
func NewGatewayServer(name string, def GatewayDef) (GatewayServer, error) {
	slug, err := kernel.NewSlug(name)
	if err != nil {
		return GatewayServer{}, MCPError{Kind: MCPErrInvalid, Message: "its name must be lowercase a-z, 0-9 and single hyphens, up to 64 characters"}
	}
	if string(slug) == BuiltinServer || string(slug) == MetaServer {
		return GatewayServer{}, MCPError{Kind: MCPErrInvalid, Message: fmt.Sprintf("the name %q is reserved by Mixtape's MCP gateway", string(slug))}
	}
	if secret.LooksLikeSecret(string(slug)) {
		return GatewayServer{}, MCPError{Kind: MCPErrSecret, Field: "its name"}
	}
	if def.Description != nil && secret.LooksLikeSecret(*def.Description) {
		return GatewayServer{}, MCPError{Kind: MCPErrSecret, Field: "its description"}
	}
	var tools map[string]struct{}
	if def.Tools != nil {
		tools, err = parseScopedNames(def.Tools, "tools", false)
		if err != nil {
			return GatewayServer{}, err
		}
	}
	approveTools := make(map[string]struct{})
	if def.ApproveTools != nil {
		approveTools, err = parseScopedNames(def.ApproveTools, "approve_tools", false)
		if err != nil {
			return GatewayServer{}, err
		}
	}
	var machines map[string]struct{}
	if def.Machines != nil {
		machines, err = parseScopedNames(def.Machines, "machines", true)
		if err != nil {
			return GatewayServer{}, err
		}
	}

	var kind GatewayKind
	switch def.Kind {
	case MCPKindLocal:
		return GatewayServer{}, MCPError{Kind: MCPErrInvalid, Message: "not a hub or remote server"}
	case MCPKindRemote:
		kind, err = validateRemoteGateway(string(slug), def)
		if err != nil {
			return GatewayServer{}, err
		}
	case MCPKindHub:
		kind, err = validateHubGateway(def)
		if err != nil {
			return GatewayServer{}, err
		}
	default:
		return GatewayServer{}, MCPError{Kind: MCPErrInvalid, Message: "not a hub or remote server"}
	}

	return GatewayServer{
		Name:               slug,
		Kind:               kind,
		Tools:              tools,
		ApproveTools:       approveTools,
		ApproveDestructive: def.ApproveDestructive,
		Machines:           machines,
		Harnesses:          def.Harnesses,
		Description:        def.Description,
	}, nil
}

func validateRemoteGateway(serverName string, def GatewayDef) (GatewayKind, error) {
	remoteDisallowed := []struct {
		field string
		set   bool
	}{
		{"command", def.Command != nil},
		{"args", len(def.Args) > 0},
		{"env", len(def.Env) > 0},
		{"network", def.Network != nil},
	}
	for _, f := range remoteDisallowed {
		if f.set {
			return nil, MCPError{Kind: MCPErrInvalid, Message: fmt.Sprintf("`%s` is only for servers that run a command; this one has a `url`", f.field)}
		}
	}
	if def.URL == nil {
		return nil, MCPError{Kind: MCPErrInvalid, Message: "`url` is missing"}
	}
	url, err := checkedGatewayURL(*def.URL)
	if err != nil {
		return nil, err
	}
	if def.Key != nil {
		if !ValidKeyName(*def.Key) {
			return nil, MCPError{Kind: MCPErrInvalid, Message: "`key` must be a keystore name: lowercase letters, digits, `.`, `-` and `_`"}
		}
		if secret.LooksLikeSecret(*def.Key) {
			return nil, MCPError{Kind: MCPErrSecret, Field: "`key`"}
		}
	}
	isOAuth := false
	if def.Auth != nil {
		if *def.Auth != "oauth2" {
			return nil, MCPError{Kind: MCPErrInvalid, Message: "`auth` must be \"oauth2\" (or omit it for a static `key`)"}
		}
		isOAuth = true
	}
	if isOAuth {
		return validateRemoteOAuth(serverName, url, def)
	}
	oauthOnly := []struct {
		field string
		set   bool
	}{
		{"oauth_scopes", len(def.OAuthScopes) > 0},
		{"oauth_client_id", def.OAuthClientID != nil},
		{"oauth_client_secret", def.OAuthClientSecret != nil},
		{"oauth_authorize_url", def.OAuthAuthorizeURL != nil},
		{"oauth_token_url", def.OAuthTokenURL != nil},
	}
	for _, f := range oauthOnly {
		if f.set {
			return nil, MCPError{Kind: MCPErrInvalid, Message: fmt.Sprintf("`%s` requires `auth = \"oauth2\"`", f.field)}
		}
	}
	var hdr KeyHeader = KeyHeaderBearer{}
	if def.Header != nil && *def.Header != "bearer" {
		if secret.LooksLikeSecret(*def.Header) {
			return nil, MCPError{Kind: MCPErrSecret, Field: "`header`"}
		}
		if !isGatewayHeaderName(*def.Header) {
			return nil, MCPError{Kind: MCPErrInvalid, Message: "`header` must be \"bearer\" or a header name such as X-Api-Key"}
		}
		hdr = KeyHeaderNamed{Name: *def.Header}
	}
	if def.Header != nil && def.Key == nil {
		return nil, MCPError{Kind: MCPErrInvalid, Message: "`header` says how to send `key`, which is missing"}
	}
	return GatewayRemote{URL: url, Key: def.Key, Header: hdr}, nil
}

func validateRemoteOAuth(serverName, url string, def GatewayDef) (GatewayKind, error) {
	if def.Header != nil {
		return nil, MCPError{Kind: MCPErrInvalid, Message: "`header` isn't used with `auth = \"oauth2\"` (OAuth2 always sends Bearer)"}
	}
	tokenKey := "oauth." + serverName
	if def.Key != nil {
		tokenKey = *def.Key
	}
	if !ValidKeyName(tokenKey) {
		return nil, MCPError{Kind: MCPErrInvalid, Message: "OAuth token key name is invalid; set `key` to a valid keystore name"}
	}
	if def.OAuthClientID != nil {
		cid := *def.OAuthClientID
		if strings.TrimSpace(cid) == "" || len(cid) > 256 || secret.LooksLikeSecret(cid) {
			return nil, MCPError{Kind: MCPErrSecret, Field: "`oauth_client_id`"}
		}
	}
	if def.OAuthClientSecret != nil {
		cs := *def.OAuthClientSecret
		if !ValidKeyName(cs) {
			return nil, MCPError{Kind: MCPErrInvalid, Message: "`oauth_client_secret` must be a keystore name, never the secret itself"}
		}
		if secret.LooksLikeSecret(cs) {
			return nil, MCPError{Kind: MCPErrSecret, Field: "`oauth_client_secret`"}
		}
	}
	for _, s := range def.OAuthScopes {
		if s == "" || len(s) > 128 || strings.ContainsFunc(s, unicode.IsSpace) || secret.LooksLikeSecret(s) {
			return nil, MCPError{Kind: MCPErrInvalid, Message: "`oauth_scopes` entries must be non-empty scope tokens"}
		}
	}
	var authURL, tokenURL *string
	if def.OAuthAuthorizeURL != nil {
		u, err := checkedGatewayURL(*def.OAuthAuthorizeURL)
		if err != nil {
			return nil, err
		}
		authURL = &u
	}
	if def.OAuthTokenURL != nil {
		u, err := checkedGatewayURL(*def.OAuthTokenURL)
		if err != nil {
			return nil, err
		}
		tokenURL = &u
	}
	return GatewayRemote{
		URL:    url,
		Header: KeyHeaderBearer{},
		OAuth: &OAuthSpec{
			TokenKey:        tokenKey,
			Scopes:          slices.Clone(def.OAuthScopes),
			ClientID:        def.OAuthClientID,
			ClientSecretKey: def.OAuthClientSecret,
			AuthorizeURL:    authURL,
			TokenURL:        tokenURL,
		},
	}, nil
}

func validateHubGateway(def GatewayDef) (GatewayKind, error) {
	hubDisallowed := []struct {
		field string
		set   bool
	}{
		{"url", def.URL != nil},
		{"key", def.Key != nil},
		{"header", def.Header != nil},
		{"auth", def.Auth != nil},
		{"oauth_scopes", len(def.OAuthScopes) > 0},
		{"oauth_client_id", def.OAuthClientID != nil},
		{"oauth_client_secret", def.OAuthClientSecret != nil},
		{"oauth_authorize_url", def.OAuthAuthorizeURL != nil},
		{"oauth_token_url", def.OAuthTokenURL != nil},
	}
	for _, f := range hubDisallowed {
		if f.set {
			return nil, MCPError{Kind: MCPErrInvalid, Message: fmt.Sprintf("`%s` is only for servers reached by URL; this one names its keys in `env`", f.field)}
		}
	}
	if def.Command == nil || strings.TrimSpace(*def.Command) == "" {
		return nil, MCPError{Kind: MCPErrInvalid, Message: "`command` is missing"}
	}
	command := *def.Command
	if strings.Contains(command, "/") && !strings.HasPrefix(command, "/") && !strings.HasPrefix(command, "~/") {
		return nil, MCPError{Kind: MCPErrInvalid, Message: "`command` must be a name on the hub's PATH or a full path (/… or ~/…)"}
	}
	envKeys := make([]string, 0, len(def.Env))
	for k := range def.Env {
		envKeys = append(envKeys, k)
	}
	slices.Sort(envKeys)
	for _, k := range envKeys {
		if secret.KeyLikeName(k) {
			return nil, MCPError{Kind: MCPErrSecret, Field: "an env name"}
		}
	}
	for _, k := range envKeys {
		if LoaderEnv(k) {
			return nil, MCPError{Kind: MCPErrInvalid, Message: fmt.Sprintf("env %s can't be set: it changes how the command starts (HOME and PATH are the hub's)", k)}
		}
	}
	for _, k := range envKeys {
		if !IsEnvName(k) {
			return nil, MCPError{Kind: MCPErrInvalid, Message: "an env name must be letters, digits and _, not starting with a digit"}
		}
	}
	if strings.Contains(command, "{secret:") || secret.LooksLikeSecret(command) {
		return nil, MCPError{Kind: MCPErrSecret, Field: "its command"}
	}
	for _, a := range def.Args {
		if strings.Contains(a, "{secret:") {
			return nil, MCPError{Kind: MCPErrSecret, Field: "an argument (keys go in `env` as \"{secret:<name>}\")"}
		}
	}
	if secret.InCommand(command, def.Args) {
		return nil, MCPError{Kind: MCPErrSecret, Field: "an argument (keys go in `env` as \"{secret:<name>}\")"}
	}

	plainVals := make([]string, 0, 1+len(def.Args)+len(def.Env))
	plainVals = append(plainVals, command)
	plainVals = append(plainVals, def.Args...)
	envOut := make(map[string]EnvValue, len(def.Env))
	for _, k := range envKeys {
		v := def.Env[k]
		if strings.Contains(v, "{secret:") {
			ref, ok := SecretRef(v)
			if !ok {
				return nil, MCPError{Kind: MCPErrInvalid, Message: fmt.Sprintf("env %s: a key reference must be the whole value, \"{secret:<name>}\"", k)}
			}
			if secret.LooksLikeSecret(ref) {
				return nil, MCPError{Kind: MCPErrSecret, Field: "env " + k}
			}
			envOut[k] = EnvSecret{KeyName: ref}
			continue
		}
		if secret.InEnv(k, v) {
			return nil, MCPError{Kind: MCPErrSecret, Field: "env " + k}
		}
		if strings.HasPrefix(v, "!") {
			return nil, MCPError{Kind: MCPErrInvalid, Message: "an env value starts with `!`; write the value out in full"}
		}
		plainVals = append(plainVals, v)
		envOut[k] = EnvPlain{Value: v}
	}
	for _, v := range plainVals {
		if strings.ContainsRune(v, '\x00') {
			return nil, MCPError{Kind: MCPErrInvalid, Message: "a value holds a NUL character"}
		}
		if FilledIn(v) {
			return nil, MCPError{Kind: MCPErrInvalid, Message: "a value uses `$NAME`, `${…}`, `{env:…}` or `{file:…}`; write it out in full"}
		}
	}
	netEnabled := true
	if def.Network != nil {
		netEnabled = *def.Network
	}
	return GatewayHub{
		Command: command,
		Args:    slices.Clone(def.Args),
		Env:     envOut,
		Network: netEnabled,
	}, nil
}

// AllowsTool reports whether tool is permitted by s's tool allowlist (all when unset).
func (s GatewayServer) AllowsTool(tool string) bool {
	if s.Tools == nil {
		return true
	}
	_, ok := s.Tools[tool]
	return ok
}

// RequiresApproval reports whether calling tool requires explicit human approval on the hub.
func (s GatewayServer) RequiresApproval(tool string, isDestructive bool) bool {
	if _, ok := s.ApproveTools[tool]; ok {
		return true
	}
	return s.ApproveDestructive && isDestructive
}

// IsOAuth reports whether s uses hub-managed OAuth2.
func (s GatewayServer) IsOAuth() bool {
	if rem, ok := s.Kind.(GatewayRemote); ok {
		return rem.OAuth != nil
	}
	return false
}

// AllowsMachine reports whether machine may reach s (case-insensitive; all when unset).
func (s GatewayServer) AllowsMachine(machine string) bool {
	if s.Machines == nil {
		return true
	}
	_, ok := s.Machines[strings.ToLower(machine)]
	return ok
}

// Wants reports whether kind should receive s.
func (s GatewayServer) Wants(kind kernel.HarnessKind) bool {
	if s.Harnesses == nil {
		return true
	}
	return s.Harnesses.Wants(kind)
}

// KeyNames returns all keystore key names referenced by s, sorted and deduplicated.
func (s GatewayServer) KeyNames() []string {
	var out []string
	switch k := s.Kind.(type) {
	case GatewayRemote:
		if k.Key != nil {
			out = append(out, *k.Key)
		}
		if k.OAuth != nil {
			out = append(out, k.OAuth.TokenKey)
			if k.OAuth.ClientSecretKey != nil {
				out = append(out, *k.OAuth.ClientSecretKey)
			}
		}
	case GatewayHub:
		for _, v := range k.Env {
			switch ev := v.(type) {
			case EnvSecret:
				out = append(out, ev.KeyName)
			case EnvPlain:
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

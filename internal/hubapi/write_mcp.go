package hubapi

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/secret"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/keystore"
	"github.com/n0mahd/mixtape/internal/store"
)

// MCPSecretRefusalMsg is the canonical user-facing refusal when a secret-shaped
// value is submitted in an MCP server definition destined for mcp.toml.
const MCPSecretRefusalMsg = "This looks like a key or token, so it can't go in mcp.toml. Set it as a key on the MCP page and name it as {secret:<name>} in a hub or remote server."

// IsMCPSecretErr reports whether err is a secret-detection refusal from catalog or secret rules.
func IsMCPSecretErr(err error) bool {
	if err == nil {
		return false
	}
	var we *WriteError
	if errors.As(err, &we) && we.Secret {
		return true
	}
	var mcpErr catalog.MCPError
	if errors.As(err, &mcpErr) && mcpErr.Kind == catalog.MCPErrSecret {
		return true
	}
	return err.Error() == secret.Refusal
}

func mcpTextHasSecret(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" {
		return false
	}
	return secret.LooksLikeSecret(v) || NoSecret(catalog.MCPFile, v) != nil
}

// ValidateNoMCPSecret performs field-level secret scanning on an MCP server input
// (plus any optional raw auxiliary values or raw env lines), preserving valid
// {secret:<name>} env references and OAuth2 oauth_client_secret keystore key
// reference names without false positives.
func ValidateNoMCPSecret(in store.ServerInput, rawEnv string, rawExtras ...string) error {
	refuse := func() error {
		return &WriteError{
			Status:  http.StatusConflict,
			Message: MCPSecretRefusalMsg,
			Secret:  true,
		}
	}
	for _, field := range []string{
		in.Name,
		in.Description,
		in.URL,
		in.Auth.Key,
		in.Auth.Header,
		in.Auth.OAuthClientID,
		in.Auth.OAuthClientSecret,
		in.Auth.OAuthAuthorizeURL,
		in.Auth.OAuthTokenURL,
	} {
		if mcpTextHasSecret(field) {
			return refuse()
		}
	}
	for _, extra := range rawExtras {
		if mcpTextHasSecret(extra) {
			return refuse()
		}
	}
	if mcpTextHasSecret(in.Command) {
		return refuse()
	}
	checkCmd := strings.TrimSpace(in.Command)
	if checkCmd == "" {
		checkCmd = "mcp"
	}
	if secret.InCommand(checkCmd, in.Args) {
		return refuse()
	}
	for _, a := range in.Args {
		if mcpTextHasSecret(a) {
			return refuse()
		}
	}
	for k, v := range in.Env {
		kTrim := strings.TrimSpace(k)
		if secret.KeyLikeName(kTrim) || secret.LooksLikeSecret(kTrim) {
			return refuse()
		}
		if ref, isRef := catalog.SecretRef(v); isRef {
			if secret.LooksLikeSecret(ref) {
				return refuse()
			}
			continue
		}
		if secret.InEnv(kTrim, v) || mcpTextHasSecret(v) {
			return refuse()
		}
	}
	if strings.TrimSpace(rawEnv) != "" {
		for _, line := range strings.Split(rawEnv, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if k, v, ok := strings.Cut(line, "="); ok {
				k = strings.TrimSpace(k)
				if secret.KeyLikeName(k) || secret.LooksLikeSecret(k) {
					return refuse()
				}
				if ref, isRef := catalog.SecretRef(v); isRef {
					if secret.LooksLikeSecret(ref) {
						return refuse()
					}
					continue
				}
				if secret.InEnv(k, v) || mcpTextHasSecret(v) {
					return refuse()
				}
			} else if mcpTextHasSecret(line) {
				return refuse()
			}
		}
	}
	for _, list := range [][]string{in.Requires, in.Tools, in.ApproveTools, in.Machines, in.Auth.OAuthScopes} {
		for _, item := range list {
			if mcpTextHasSecret(item) {
				return refuse()
			}
		}
	}
	return nil
}

// MCPServerExistsInText reports whether name is already declared in mcp.toml text.
func MCPServerExistsInText(text, name string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	parsed := store.ParseMCP(text)
	for _, srv := range parsed.Servers {
		if srv.Name.String() == name {
			return true
		}
	}
	for _, gw := range parsed.Gateway {
		if gw.Name.String() == name {
			return true
		}
	}
	return false
}

// ServerInputFromExisting converts a parsed MCP server (local, hub, or remote)
// back into a store.ServerInput for partial editing.
func ServerInputFromExisting(parsed store.MCPList, name string) (store.ServerInput, bool) {
	for _, srv := range parsed.Servers {
		if srv.Name.String() != name {
			continue
		}
		desc := ""
		if srv.Description != nil {
			desc = *srv.Description
		}
		envCopy := make(map[string]string, len(srv.Env))
		for k, v := range srv.Env {
			envCopy[k] = v
		}
		machines := make([]string, 0, len(srv.Machines))
		for m := range srv.Machines {
			machines = append(machines, m)
		}
		slices.Sort(machines)
		return store.ServerInput{
			Name:        name,
			Kind:        catalog.MCPKindLocal,
			Command:     srv.Command,
			Args:        slices.Clone(srv.Args),
			Env:         envCopy,
			Requires:    slices.Clone(srv.Requires),
			Machines:    machines,
			Harnesses:   srv.Harnesses,
			Description: desc,
		}, true
	}
	for _, gs := range parsed.Gateway {
		if gs.Name.String() != name {
			continue
		}
		desc := ""
		if gs.Description != nil {
			desc = *gs.Description
		}
		tools := make([]string, 0, len(gs.Tools))
		for t := range gs.Tools {
			tools = append(tools, t)
		}
		slices.Sort(tools)
		approveTools := make([]string, 0, len(gs.ApproveTools))
		for t := range gs.ApproveTools {
			approveTools = append(approveTools, t)
		}
		slices.Sort(approveTools)
		machines := make([]string, 0, len(gs.Machines))
		for m := range gs.Machines {
			machines = append(machines, m)
		}
		slices.Sort(machines)
		in := store.ServerInput{
			Name:               name,
			Tools:              tools,
			ApproveTools:       approveTools,
			ApproveDestructive: gs.ApproveDestructive,
			Machines:           machines,
			Harnesses:          gs.Harnesses,
			Description:        desc,
		}
		switch k := gs.Kind.(type) {
		case catalog.GatewayHub:
			in.Kind = catalog.MCPKindHub
			in.Command = k.Command
			in.Args = slices.Clone(k.Args)
			netCopy := k.Network
			in.Network = &netCopy
			envCopy := make(map[string]string, len(k.Env))
			for ek, ev := range k.Env {
				switch v := ev.(type) {
				case catalog.EnvPlain:
					envCopy[ek] = v.Value
				case catalog.EnvSecret:
					envCopy[ek] = fmt.Sprintf("{secret:%s}", v.KeyName)
				}
			}
			in.Env = envCopy
		case catalog.GatewayRemote:
			in.Kind = catalog.MCPKindRemote
			in.URL = k.URL
			if k.OAuth != nil {
				auth := store.RemoteAuth{
					OAuth:       true,
					Key:         k.OAuth.TokenKey,
					OAuthScopes: slices.Clone(k.OAuth.Scopes),
				}
				if k.OAuth.ClientID != nil {
					auth.OAuthClientID = *k.OAuth.ClientID
				}
				if k.OAuth.ClientSecretKey != nil {
					auth.OAuthClientSecret = *k.OAuth.ClientSecretKey
				}
				if k.OAuth.AuthorizeURL != nil {
					auth.OAuthAuthorizeURL = *k.OAuth.AuthorizeURL
				}
				if k.OAuth.TokenURL != nil {
					auth.OAuthTokenURL = *k.OAuth.TokenURL
				}
				in.Auth = auth
			} else if k.Key != nil {
				headerName := ""
				if named, okN := k.Header.(catalog.KeyHeaderNamed); okN {
					headerName = named.Name
				}
				in.Auth = store.RemoteAuth{
					Key:    *k.Key,
					Header: headerName,
				}
			}
		}
		return in, true
	}
	return store.ServerInput{}, false
}

func renderOAuth2ServerTOML(in store.ServerInput) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[servers.%s]\n", in.Name)
	b.WriteString("kind = \"remote\"\n")
	if in.Description != "" {
		fmt.Fprintf(&b, "description = %s\n", strconv.Quote(in.Description))
	}
	fmt.Fprintf(&b, "url = %s\n", strconv.Quote(in.URL))
	if in.Auth.Key != "" {
		fmt.Fprintf(&b, "key = %s\n", strconv.Quote(in.Auth.Key))
	}
	b.WriteString("auth = \"oauth2\"\n")
	writeStrSlice := func(key string, items []string) {
		if len(items) == 0 {
			return
		}
		quoted := make([]string, len(items))
		for i, item := range items {
			quoted[i] = strconv.Quote(item)
		}
		fmt.Fprintf(&b, "%s = [%s]\n", key, strings.Join(quoted, ", "))
	}
	writeStrSlice("oauth_scopes", in.Auth.OAuthScopes)
	if in.Auth.OAuthClientID != "" {
		fmt.Fprintf(&b, "oauth_client_id = %s\n", strconv.Quote(in.Auth.OAuthClientID))
	}
	if in.Auth.OAuthClientSecret != "" {
		fmt.Fprintf(&b, "oauth_client_secret = %s\n", strconv.Quote(in.Auth.OAuthClientSecret))
	}
	if in.Auth.OAuthAuthorizeURL != "" {
		fmt.Fprintf(&b, "oauth_authorize_url = %s\n", strconv.Quote(in.Auth.OAuthAuthorizeURL))
	}
	if in.Auth.OAuthTokenURL != "" {
		fmt.Fprintf(&b, "oauth_token_url = %s\n", strconv.Quote(in.Auth.OAuthTokenURL))
	}
	writeStrSlice("tools", in.Tools)
	writeStrSlice("approve_tools", in.ApproveTools)
	if in.ApproveDestructive {
		b.WriteString("approve_destructive = true\n")
	}
	writeStrSlice("machines", in.Machines)
	if in.Harnesses != nil {
		switch fv := in.Harnesses.Value.(type) {
		case catalog.HarnessFilterOnly:
			ss := make([]string, len(fv.Harnesses))
			for i, h := range fv.Harnesses {
				ss[i] = h.ID()
			}
			writeStrSlice("harnesses", ss)
		case catalog.HarnessFilterExcept:
			ss := make([]string, len(fv.Harnesses))
			for i, h := range fv.Harnesses {
				ss[i] = strconv.Quote(h.ID())
			}
			fmt.Fprintf(&b, "harnesses = { except = [%s] }\n", strings.Join(ss, ", "))
		}
	}
	return b.String()
}

// ValidateMCPServerInput validates a standard or OAuth2 MCP server definition.
func ValidateMCPServerInput(in store.ServerInput) error {
	if !in.Auth.OAuth {
		return store.CheckMCPServer(in)
	}
	if _, err := kernel.NewSlug(in.Name); err != nil {
		return err
	}
	authMode := "oauth2"
	def := catalog.GatewayDef{
		Kind:               catalog.MCPKindRemote,
		Auth:               &authMode,
		OAuthScopes:        in.Auth.OAuthScopes,
		Tools:              in.Tools,
		ApproveTools:       in.ApproveTools,
		ApproveDestructive: in.ApproveDestructive,
		Machines:           in.Machines,
		Harnesses:          in.Harnesses,
	}
	if in.URL != "" {
		u := in.URL
		def.URL = &u
	}
	if in.Auth.Key != "" {
		k := in.Auth.Key
		def.Key = &k
	}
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
	if in.Description != "" {
		d := in.Description
		def.Description = &d
	}
	_, err := catalog.NewGatewayServer(in.Name, def)
	return err
}

// ApplyMCPServerSave applies an add/edit/rename of an MCP server to mcp.toml text.
func ApplyMCPServerSave(current, oldName string, in store.ServerInput) (string, error) {
	if oldName != in.Name && MCPServerExistsInText(current, in.Name) {
		return "", fmt.Errorf("server named %s is already in Mixtape", in.Name)
	}
	baseText := current
	if oldName != "" && oldName != in.Name {
		removed, _, err := store.RemoveMCPServer(baseText, oldName)
		if err != nil {
			return "", err
		}
		baseText = removed
	}
	stripped, _, err := store.RemoveMCPServer(baseText, in.Name)
	if err != nil {
		return "", err
	}
	var updated string
	if in.Auth.OAuth {
		if err := ValidateMCPServerInput(in); err != nil {
			return "", err
		}
		block := renderOAuth2ServerTOML(in)
		if strings.TrimSpace(stripped) == "" {
			updated = "version = 1\n\n" + strings.TrimLeft(block, "\n")
		} else {
			updated = strings.TrimRight(stripped, "\n") + "\n\n" + strings.TrimLeft(block, "\n")
		}
	} else {
		var uErr error
		updated, uErr = store.UpsertMCPServer(stripped, in)
		if uErr != nil {
			return "", uErr
		}
	}
	parsed := store.ParseMCP(updated)
	if len(parsed.Unparsed) > 0 {
		return "", errors.New(parsed.Unparsed[0].Reason)
	}
	return updated, nil
}

// SaveMCPServerRequest describes an atomic MCP server add/edit/rename in mcp.toml.
// Callers may either pass Input + OldName directly, or provide Build to construct
// the updated ServerInput from the current mcp.toml text inside GitLock.
type SaveMCPServerRequest struct {
	OldName     string
	Input       store.ServerInput
	Build       func(current string) (oldName string, in store.ServerInput, err error)
	BaseHash    string
	RequireBase bool
	RawEnv      string
	RawExtras   []string
	Message     string
}

// MCPWriteResult summarizes a committed MCP server save.
type MCPWriteResult struct {
	Name string
	SHA  string
}

// SaveMCPServer reads mcp.toml, enforces optional/required BaseHash optimistic
// concurrency, validates secrets and server schema, applies the edit, and writes
// via store.WriteFile (os.Root, symlink-refused) — all serialized under GitLock.
func SaveMCPServer(s *State, actor Actor, req SaveMCPServerRequest) (MCPWriteResult, error) {
	if s == nil || s.Sources.Knowledge == "" {
		return MCPWriteResult{}, &WriteError{Status: http.StatusNotFound, Message: "Knowledge repository is not configured."}
	}
	if req.Build == nil {
		if secErr := ValidateNoMCPSecret(req.Input, req.RawEnv, req.RawExtras...); secErr != nil {
			return MCPWriteResult{}, secErr
		}
		if checkErr := ValidateMCPServerInput(req.Input); checkErr != nil {
			if IsMCPSecretErr(checkErr) {
				return MCPWriteResult{}, &WriteError{Status: http.StatusConflict, Message: MCPSecretRefusalMsg, Secret: true, Wrapped: checkErr}
			}
			return MCPWriteResult{}, &WriteError{Status: http.StatusBadRequest, Message: checkErr.Error(), Wrapped: checkErr}
		}
	} else {
		for _, extra := range req.RawExtras {
			if mcpTextHasSecret(extra) {
				return MCPWriteResult{}, &WriteError{Status: http.StatusConflict, Message: MCPSecretRefusalMsg, Secret: true}
			}
		}
	}

	reqBase := strings.TrimSpace(req.BaseHash)
	checkBase := req.RequireBase || reqBase != ""
	rel := catalog.MCPFile

	commitMsg := strings.TrimSpace(req.Message)
	if commitMsg == "" {
		verb := "Add"
		if strings.TrimSpace(req.OldName) != "" {
			verb = "Edit"
		}
		commitMsg = fmt.Sprintf("%s the MCP server %s in Mixtape", verb, req.Input.Name)
	}

	var (
		applyErr  *WriteError
		savedName string
	)
	outcome, cErr := CommitAs(s, actor, []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{rel},
		Message: commitMsg,
	}}, func() error {
		if checkBase {
			nowBase, _, bErr := FileSHA256Hash(s.Sources.Knowledge, rel)
			if bErr != nil {
				applyErr = &WriteError{Status: http.StatusConflict, Message: bErr.Error(), Conflict: true, Wrapped: bErr}
				return applyErr
			}
			if reqBase != nowBase {
				applyErr = &WriteError{
					Status:      http.StatusConflict,
					Message:     "mcp.toml changed since you opened this page. Reload and try again.",
					Conflict:    true,
					CurrentHash: nowBase,
				}
				return applyErr
			}
		}
		nowText, rErr := store.ReadMCPFile(s.Sources.Knowledge)
		if rErr != nil {
			nowText = ""
		}
		oldName := req.OldName
		in := req.Input
		if req.Build != nil {
			var bErr error
			oldName, in, bErr = req.Build(nowText)
			if bErr != nil {
				var we *WriteError
				if errors.As(bErr, &we) {
					applyErr = we
				} else {
					applyErr = &WriteError{Status: http.StatusBadRequest, Message: bErr.Error(), Wrapped: bErr}
				}
				return applyErr
			}
		}
		if secErr := ValidateNoMCPSecret(in, req.RawEnv, req.RawExtras...); secErr != nil {
			var we *WriteError
			if errors.As(secErr, &we) {
				applyErr = we
			} else {
				applyErr = &WriteError{Status: http.StatusConflict, Message: MCPSecretRefusalMsg, Secret: true, Wrapped: secErr}
			}
			return applyErr
		}
		if checkErr := ValidateMCPServerInput(in); checkErr != nil {
			if IsMCPSecretErr(checkErr) {
				applyErr = &WriteError{Status: http.StatusConflict, Message: MCPSecretRefusalMsg, Secret: true, Wrapped: checkErr}
			} else {
				applyErr = &WriteError{Status: http.StatusBadRequest, Message: checkErr.Error(), Wrapped: checkErr}
			}
			return applyErr
		}
		updated, uErr := ApplyMCPServerSave(nowText, oldName, in)
		if uErr != nil {
			applyErr = &WriteError{Status: http.StatusConflict, Message: uErr.Error(), Conflict: true, Wrapped: uErr}
			return applyErr
		}
		savedName = in.Name
		return store.WriteFile(s.Sources.Knowledge, rel, []byte(updated))
	})
	if applyErr != nil {
		return MCPWriteResult{}, applyErr
	}
	if cErr != nil {
		return MCPWriteResult{}, cErr
	}
	return MCPWriteResult{Name: savedName, SHA: outcome.SHA}, nil
}

// DeleteMCPServer removes an MCP server from mcp.toml under GitLock, writing
// via store.WriteFile (os.Root, symlink-refused).
func DeleteMCPServer(s *State, actor Actor, name string) (store.ChangeOutcome, error) {
	if s == nil || s.Sources.Knowledge == "" {
		return store.ChangeOutcome{}, &WriteError{Status: http.StatusNotFound, Message: "Knowledge repository is not configured."}
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return store.ChangeOutcome{}, &WriteError{Status: http.StatusBadRequest, Message: "Server name is required."}
	}
	rel := catalog.MCPFile
	var applyErr *WriteError
	outcome, cErr := CommitAs(s, actor, []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Remove MCP server " + trimmed + " in Mixtape",
	}}, func() error {
		current, rErr := store.ReadMCPFile(s.Sources.Knowledge)
		if rErr != nil {
			applyErr = &WriteError{Status: http.StatusNotFound, Message: "MCP configuration not found.", Wrapped: rErr}
			return applyErr
		}
		updated, removed, rmErr := store.RemoveMCPServer(current, trimmed)
		if rmErr != nil || !removed {
			applyErr = &WriteError{Status: http.StatusNotFound, Message: "MCP server not found.", Wrapped: rmErr}
			return applyErr
		}
		return store.WriteFile(s.Sources.Knowledge, rel, []byte(updated))
	})
	if applyErr != nil {
		return store.ChangeOutcome{}, applyErr
	}
	return outcome, cErr
}

// SetMCPSecret stores rawSecret in the hub's encrypted keystore strictly from a
// []byte buffer (never converting the secret into a Go string), notifying the
// gateway and bumping UI state caches.
func SetMCPSecret(s *State, name string, rawSecret []byte) (existed bool, err error) {
	if s == nil || s.Gateway == nil || s.Gateway.Keystore() == nil {
		return false, &WriteError{Status: http.StatusNotFound, Message: "Keystore is unavailable."}
	}
	trimmedName := strings.TrimSpace(name)
	if !keystore.ValidName(trimmedName) || !catalog.ValidKeyName(trimmedName) {
		return false, &WriteError{Status: http.StatusBadRequest, Message: "Invalid secret key name."}
	}
	if len(bytes.TrimSpace(rawSecret)) == 0 {
		return false, &WriteError{Status: http.StatusBadRequest, Message: "Secret value is required."}
	}
	if existingNames, lErr := s.Gateway.Keystore().List(); lErr == nil {
		existed = slices.Contains(existingNames, trimmedName)
	}
	sec := mcrypto.NewSecretBytes(rawSecret)
	defer sec.Zero()
	if setErr := s.Gateway.Keystore().Set(trimmedName, sec); setErr != nil {
		return false, &WriteError{Status: http.StatusInternalServerError, Message: "Could not save secret.", Wrapped: setErr}
	}
	s.Gateway.KeyChanged(trimmedName)
	s.Invalidate()
	s.UIEvents.Bump()
	return existed, nil
}

// DeleteMCPSecret removes a stored MCP secret from the hub's keystore and
// notifies the gateway and UI state caches.
func DeleteMCPSecret(s *State, name string) error {
	if s == nil || s.Gateway == nil || s.Gateway.Keystore() == nil {
		return &WriteError{Status: http.StatusNotFound, Message: "Keystore is unavailable."}
	}
	trimmedName := strings.TrimSpace(name)
	if !keystore.ValidName(trimmedName) || !catalog.ValidKeyName(trimmedName) {
		return &WriteError{Status: http.StatusBadRequest, Message: "Invalid secret key name."}
	}
	if _, delErr := s.Gateway.Keystore().Delete(trimmedName); delErr != nil {
		return &WriteError{Status: http.StatusInternalServerError, Message: "Could not remove secret.", Wrapped: delErr}
	}
	s.Gateway.KeyChanged(trimmedName)
	s.Invalidate()
	s.UIEvents.Bump()
	return nil
}

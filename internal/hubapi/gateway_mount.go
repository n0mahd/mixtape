package hubapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/store"
)

const maxSignedMCPTOMLBytes uint64 = 256 * 1024

// SignedServers loads MCP gateway servers STRICTLY from the latest stored
// signature-verified update's pinned Knowledge commit `mcp.toml` (never from
// the working copy or an unsent commit).
func SignedServers(w *Writer, knowledge string) ([]*gateway.Server, []string) {
	if w == nil || w.Releases == nil {
		return nil, nil
	}
	sig := w.CurrentSigner()
	if sig == nil {
		return nil, nil
	}
	latest := w.Releases.Latest()
	if latest == nil {
		return nil, nil
	}
	origin := w.CurrentOrigin()
	ownerKeys := sig.OwnerKeys()
	rpID := w.RPID()
	refuse := func(num uint64, why string) ([]*gateway.Server, []string) {
		return nil, []string{fmt.Sprintf("Update %d isn't used for MCP servers: %s", num, why)}
	}

	var verified *mcrypto.VerifiedRelease
	if latest.Delegated != nil {
		var prev *uint64
		if latest.Number > 1 {
			p := latest.Number - 1
			prev = &p
		}
		v, err := signer.VerifyStoredRelease(*latest, origin, ownerKeys, prev)
		if err != nil {
			ownerRel := w.Releases.LatestOwner()
			if ownerRel == nil {
				return refuse(latest.Number, err.Error())
			}
			ov, oerr := signer.VerifyRelease(*ownerRel, ownerKeys, origin, rpID)
			if oerr != nil {
				return refuse(ownerRel.Number, oerr.Error())
			}
			verified = ov
		} else {
			verified = v
		}
	} else {
		v, err := signer.VerifyRelease(*latest, ownerKeys, origin, rpID)
		if err != nil {
			return refuse(latest.Number, err.Error())
		}
		verified = v
	}

	num := verified.Number()
	manifest := verified.Manifest()
	var kSrc *mcrypto.Source
	for i := range manifest.Sources {
		if manifest.Sources[i].ID.Kind == "knowledge" {
			kSrc = &manifest.Sources[i]
			break
		}
	}
	if kSrc == nil {
		return nil, nil
	}
	repo, err := w.Repo(knowledge)
	if err != nil {
		return refuse(num, err.Error())
	}
	if !repo.HasCommit(kSrc.Commit) {
		if ferr := repo.FetchCommit(kSrc.Commit); ferr != nil {
			return refuse(num, fmt.Sprintf("its Knowledge commit isn't here: %v", ferr))
		}
	}
	tree, err := repo.TreeOf(kSrc.Commit)
	if err != nil {
		return refuse(num, err.Error())
	}
	if tree != kSrc.Tree {
		return refuse(num, "its Knowledge commit doesn't match the signed tree")
	}
	data, found, err := repo.FileAt(kSrc.Commit, "mcp.toml", maxSignedMCPTOMLBytes)
	if err != nil {
		return refuse(num, err.Error())
	}
	if !found {
		return nil, nil
	}
	return convertGatewayServers(store.ParseMCP(string(data)))
}

func convertGatewayServers(list store.MCPList) ([]*gateway.Server, []string) {
	servers := make([]*gateway.Server, 0, len(list.Gateway))
	var problems []string
	for _, p := range list.Unparsed {
		problems = append(problems, p.Reason)
	}
	for _, gs := range list.Gateway {
		desc := ""
		if gs.Description != nil {
			desc = *gs.Description
		}
		sv := &gateway.Server{
			Name:               string(gs.Name),
			Tools:              gs.Tools,
			ApproveTools:       gs.ApproveTools,
			ApproveDestructive: gs.ApproveDestructive,
			Machines:           gs.Machines,
			Description:        desc,
		}
		switch kind := gs.Kind.(type) {
		case catalog.GatewayHub:
			env := make(map[string]gateway.EnvValue, len(kind.Env))
			for k, v := range kind.Env {
				switch ev := v.(type) {
				case catalog.EnvSecret:
					env[k] = gateway.SecretEnv(ev.KeyName)
				case catalog.EnvPlain:
					env[k] = gateway.PlainEnv(ev.Value)
				}
			}
			sv.Kind = gateway.ServerKindHub
			sv.Hub = &gateway.HubConfig{
				Command: kind.Command,
				Args:    append([]string(nil), kind.Args...),
				Env:     env,
				Network: kind.Network,
			}
		case catalog.GatewayRemote:
			hdr := gateway.BearerHeader()
			if named, ok := kind.Header.(catalog.KeyHeaderNamed); ok {
				hdr = gateway.NamedHeader(named.Name)
			}
			keyName := ""
			if kind.Key != nil {
				keyName = *kind.Key
			}
			sv.Kind = gateway.ServerKindRemote
			sv.Remote = &gateway.RemoteConfig{
				URL:    kind.URL,
				Key:    keyName,
				Header: hdr,
			}
			if kind.OAuth != nil {
				spec := &gateway.OAuthSpec{
					TokenKey: kind.OAuth.TokenKey,
					Scopes:   append([]string(nil), kind.OAuth.Scopes...),
				}
				if kind.OAuth.ClientID != nil {
					spec.ClientID = *kind.OAuth.ClientID
				}
				if kind.OAuth.ClientSecretKey != nil {
					spec.ClientSecretKey = *kind.OAuth.ClientSecretKey
				}
				if kind.OAuth.AuthorizeURL != nil {
					spec.AuthorizeURL = *kind.OAuth.AuthorizeURL
				}
				if kind.OAuth.TokenURL != nil {
					spec.TokenURL = *kind.OAuth.TokenURL
				}
				sv.Remote.OAuth = spec
			}
		default:
			continue
		}
		if err := sv.Validate(); err != nil {
			problems = append(problems, fmt.Sprintf("server %s: %v", gs.Name, err))
			continue
		}
		servers = append(servers, sv)
	}
	return servers, problems
}

// NewGatewayGuard refuses hub-run commands that execute files inside Knowledge
// or PublicSkills checkouts.
func NewGatewayGuard(sources store.Sources) gateway.Guard {
	return func(cmd gateway.HubCommand) error {
		if commandRunsFromRepo(sources, &cmd) {
			return errors.New("it runs files from the knowledge or public skills repo, which the hub doesn't run")
		}
		return nil
	}
}

func commandRunsFromRepo(sources store.Sources, cmd *gateway.HubCommand) bool {
	values := make([]string, 0, 1+len(cmd.Args)+len(cmd.Env))
	values = append(values, cmd.Command)
	values = append(values, cmd.Args...)
	for _, ev := range cmd.Env {
		if ev.Kind == gateway.EnvPlain && ev.Value != "" {
			values = append(values, ev.Value)
		}
	}
	paths := catalog.PathsIn(values, sources.Home)
	if resolved, ok := gateway.ResolveHubCommand(cmd.Command, sources.Home); ok {
		paths = append(paths, resolved)
		if realPath, err := filepath.EvalSymlinks(resolved); err == nil {
			paths = append(paths, realPath)
		}
	}
	roots := []string{sources.Knowledge}
	if sources.PublicSkills != "" {
		roots = append(roots, sources.PublicSkills)
	}
	for _, root := range roots {
		if root == "" {
			continue
		}
		cleanRoot := filepath.Clean(root)
		realRoot, rerr := filepath.EvalSymlinks(cleanRoot)
		for _, p := range paths {
			clean := filepath.Clean(p)
			if clean == cleanRoot || strings.HasPrefix(clean, cleanRoot+string(filepath.Separator)) {
				return true
			}
			if rerr == nil && (clean == realRoot || strings.HasPrefix(clean, realRoot+string(filepath.Separator))) {
				return true
			}
		}
	}
	return false
}

// ReloadGateway reloads s.Gateway servers from the latest stored signed update.
func ReloadGateway(ctx context.Context, s *State) {
	if s == nil || s.Writer == nil || s.Gateway == nil {
		return
	}
	w := s.Writer
	knowledge := s.Sources.Knowledge
	sources := s.Sources
	s.Gateway.ReloadWith(ctx, func(_ context.Context) (uint64, []*gateway.Server, bool) {
		var number uint64
		if nums := w.Releases.Numbers(); len(nums) > 0 {
			number = nums[len(nums)-1]
		}
		servers, _ := SignedServers(w, knowledge)
		filtered := make([]*gateway.Server, 0, len(servers))
		for _, sv := range servers {
			if sv.Kind == gateway.ServerKindHub && sv.Hub != nil {
				cmd := &gateway.HubCommand{
					Command: sv.Hub.Command,
					Args:    sv.Hub.Args,
					Env:     sv.Hub.Env,
					Network: sv.Hub.Network,
				}
				if commandRunsFromRepo(sources, cmd) {
					continue
				}
			}
			filtered = append(filtered, sv)
		}
		return number, filtered, true
	})
}

// ForgetUnpairedGateway removes gateway tokens belonging to unpaired clients.
func ForgetUnpairedGateway(s *State) {
	if s == nil || s.Writer == nil || s.Gateway == nil {
		return
	}
	clients := s.Writer.Clients.List()
	ids := make([]string, 0, len(clients))
	for _, cl := range clients {
		ids = append(ids, cl.ID)
	}
	_, keepErr := s.Gateway.Tokens.KeepOnly(ids)
	ignoreErr(keepErr)
}

// ---------------------------------------------------------------- Gateway HTTP Endpoints

// HandleGatewayMeta serves `/gateway/all` via internal/gateway's unified lazy meta-gateway.
func (s *State) HandleGatewayMeta(w http.ResponseWriter, r *http.Request) {
	if s.Gateway == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	s.Gateway.HandleMeta(w, r)
}

// HandleGatewayServer serves `/gateway/{server}`, routing `mixtape` to Core MCP,
// `all` to the lazy meta-gateway, and all other slugs to s.Gateway.HandleServer.
func (s *State) HandleGatewayServer(w http.ResponseWriter, r *http.Request) {
	server := r.PathValue("server")
	if server == gateway.BuiltinServer {
		s.HandleCoreMCP(w, r)
		return
	}
	if server == gateway.MetaServer {
		s.HandleGatewayMeta(w, r)
		return
	}
	if s.Gateway == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	s.Gateway.HandleServer(w, r, server)
}

// HandleAPIGatewayToken serves `POST /api/gateway/token` issuing a fresh machine
// gateway token for an authenticated paired client (`NoCompress`).
func (s *State) HandleAPIGatewayToken(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil || s.Gateway == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	client, ok := s.Writer.Clients.Authenticate(r.Header)
	if !ok {
		writePlain(w, http.StatusUnauthorized, "Unknown client token.\n")
		return
	}
	tok, err := s.Gateway.Tokens.Issue(client.ID, client.Machine, client.User)
	if err != nil {
		if errors.Is(err, gateway.ErrTokenRevoked) {
			writePlain(w, http.StatusForbidden, "This machine's gateway token was revoked. Pair it again to get a new one.\n")
			return
		}
		writePlain(w, http.StatusInternalServerError, "Gateway token could not be saved.\n")
		return
	}
	s.UIEvents.Bump()
	writeJSONNoCompress(w, http.StatusOK, map[string]any{
		"token": tok,
		"url":   strings.TrimRight(s.Writer.CurrentOrigin(), "/") + "/gateway/",
	})
}

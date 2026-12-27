package web

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/webauth"
)

type parsedSecretForm struct {
	csrf  string
	grant string
	name  string
	value []byte
}

func (p *parsedSecretForm) clear() {
	clear(p.value)
	p.value = nil
}

func secretFormHexByte(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}

// queryUnescapeBytes percent-decodes an application/x-www-form-urlencoded value
// directly into a freshly allocated []byte without ever creating a Go string.
func queryUnescapeBytes(src []byte) ([]byte, error) {
	out := make([]byte, 0, len(src))
	for i := 0; i < len(src); i++ {
		switch src[i] {
		case '+':
			out = append(out, ' ')
		case '%':
			if i+2 >= len(src) {
				clear(out)
				return nil, errors.New("invalid percent-encoding")
			}
			hi, ok1 := secretFormHexByte(src[i+1])
			lo, ok2 := secretFormHexByte(src[i+2])
			if !ok1 || !ok2 {
				clear(out)
				return nil, errors.New("invalid percent-encoding")
			}
			out = append(out, (hi<<4)|lo)
			i += 2
		default:
			out = append(out, src[i])
		}
	}
	return out, nil
}

// readOwnerSecretForm reads a bounded form body into a wiped []byte buffer so
// secret values ("value") never touch a Go string or url.Values map, then
// validates the owner session and masked CSRF token.
func (s *Server) readOwnerSecretForm(w http.ResponseWriter, r *http.Request) (parsedSecretForm, string, bool) {
	if s.state == nil || s.state.Writer == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "This hub is read-only.")
		return parsedSecretForm{}, "", false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxFormBodyBytes+1))
	defer clear(raw)
	if err != nil || int64(len(raw)) > maxFormBodyBytes {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid form submission.")
		return parsedSecretForm{}, "", false
	}
	var parsed parsedSecretForm
	for _, pair := range bytes.Split(raw, []byte{'&'}) {
		if len(pair) == 0 {
			continue
		}
		kRaw, vRaw, _ := bytes.Cut(pair, []byte{'='})
		kDec, kErr := queryUnescapeBytes(kRaw)
		if kErr != nil {
			parsed.clear()
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid form submission.")
			return parsedSecretForm{}, "", false
		}
		key := string(kDec)
		clear(kDec)
		switch key {
		case "value":
			vDec, vErr := queryUnescapeBytes(vRaw)
			if vErr != nil {
				parsed.clear()
				s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid form submission.")
				return parsedSecretForm{}, "", false
			}
			clear(parsed.value)
			parsed.value = vDec
		case "csrf", "grant", "name":
			vDec, vErr := queryUnescapeBytes(vRaw)
			if vErr != nil {
				parsed.clear()
				s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid form submission.")
				return parsedSecretForm{}, "", false
			}
			val := string(vDec)
			clear(vDec)
			switch key {
			case "csrf":
				if parsed.csrf == "" {
					parsed.csrf = val
				}
			case "grant":
				if parsed.grant == "" {
					parsed.grant = val
				}
			case "name":
				if parsed.name == "" {
					parsed.name = val
				}
			}
		}
	}
	csrf := parsed.csrf
	if csrf == "" {
		csrf = csrfHeader(r.Header)
	}
	sessKey, _, ok := s.state.Writer.Auth.ValidateSessionAndCSRF(r.Header, s.state.Writer.CurrentOrigin(), csrf)
	if !ok {
		parsed.clear()
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Your session ended. Sign in again; nothing changed.")
		return parsedSecretForm{}, "", false
	}
	return parsed, sessKey, true
}

type mcpProbeResult struct {
	Name        string
	Health      string
	ToolCount   int
	HealthError string
	HasSnapshot bool
}

// probeMCPServer validates server existence in the gateway, probes it,
// invalidates cached snapshots and bumps UIEvents, and returns snapshot metrics.
func (s *Server) probeMCPServer(ctx context.Context, name string) (mcpProbeResult, error) {
	if s.state == nil || s.state.Gateway == nil {
		return mcpProbeResult{}, &hubapi.WriteError{Status: http.StatusNotFound, Message: "MCP gateway is unavailable."}
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return mcpProbeResult{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: "Server name is required."}
	}
	if _, ok := s.state.Gateway.Servers()[trimmed]; !ok {
		return mcpProbeResult{}, &hubapi.WriteError{Status: http.StatusNotFound, Message: "Gateway server not found."}
	}
	s.state.Gateway.ProbeServer(ctx, trimmed)
	s.state.Invalidate()

	res := mcpProbeResult{Name: trimmed}
	if s.state.Gateway.Catalog != nil {
		if cached, ok := s.state.Gateway.Catalog.Snapshot(trimmed); ok {
			res.HasSnapshot = true
			res.Health = cached.Health.Status.Label()
			res.ToolCount = len(cached.Tools)
			res.HealthError = cached.Health.Error
		}
	}
	return res, nil
}

type mcpOAuthStartResult struct {
	AuthURL  string
	ToolsURL string
}

// startMCPOAuth runs OAuth2 discovery, optional dynamic client registration, PKCE
// generation, pending-state storage, and sets the mcpOAuthStateCookie for both
// Web and /api/ui/action callers.
func (s *Server) startMCPOAuth(ctx context.Context, w http.ResponseWriter, name string) (mcpOAuthStartResult, error) {
	if s.state == nil || s.state.Gateway == nil || s.state.Gateway.OAuth == nil || s.state.Gateway.Keystore() == nil {
		return mcpOAuthStartResult{}, &hubapi.WriteError{Status: http.StatusNotFound, Message: "MCP OAuth is unavailable."}
	}
	sv, ok := s.state.Gateway.Servers()[name]
	if !ok || sv == nil {
		return mcpOAuthStartResult{}, &hubapi.WriteError{Status: http.StatusNotFound, Message: "Gateway server not found."}
	}
	if sv.Kind != gateway.ServerKindRemote || sv.Remote == nil || sv.Remote.OAuth == nil {
		return mcpOAuthStartResult{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: `This server isn't configured with auth = "oauth2".`}
	}
	spec := sv.Remote.OAuth
	discovered, dErr := gateway.DiscoverOAuth(ctx, s.state.Gateway.HTTPClient(), sv.Remote.URL, spec)
	if dErr != nil {
		return mcpOAuthStartResult{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: dErr.Error(), Wrapped: dErr}
	}
	callbackPath := "/mcp/" + url.PathEscape(name) + "/oauth/callback"
	origin := strings.TrimRight(s.state.Gateway.HubOrigin(), "/")
	if origin == "" && s.state.Writer != nil {
		origin = strings.TrimRight(s.state.Writer.CurrentOrigin(), "/")
	}
	redirectURI := origin + callbackPath
	clientID := spec.ClientID
	if clientID == "" {
		if discovered.RegistrationURL != "" {
			regID, regErr := gateway.RegisterDynamicClient(ctx, s.state.Gateway.HTTPClient(), discovered.RegistrationURL, redirectURI)
			if regErr != nil {
				return mcpOAuthStartResult{}, &hubapi.WriteError{Status: http.StatusBadRequest, Message: regErr.Error(), Wrapped: regErr}
			}
			clientID = regID
		} else {
			return mcpOAuthStartResult{}, &hubapi.WriteError{
				Status:  http.StatusBadRequest,
				Message: "Server does not advertise dynamic client registration; open Edit on this server to set its OAuth Client ID.",
			}
		}
	}
	verifier, challenge, pErr := gateway.PKCEPair()
	if pErr != nil {
		return mcpOAuthStartResult{}, &hubapi.WriteError{Status: http.StatusInternalServerError, Message: "Could not start OAuth sign-in.", Wrapped: pErr}
	}
	state := gateway.NewOAuthState()
	authURL := gateway.BuildAuthorizeURL(discovered.AuthorizeURL, clientID, redirectURI, state, challenge, discovered.Scopes)
	s.state.Gateway.OAuth.SavePending(gateway.PendingOAuth{
		State:           state,
		Server:          name,
		TokenKey:        spec.TokenKey,
		Verifier:        verifier,
		TokenURL:        discovered.TokenURL,
		ClientID:        clientID,
		ClientSecretKey: spec.ClientSecretKey,
		RedirectURI:     redirectURI,
		ExpiresAt:       nowUnix() + gateway.OAuthStateTTLSecs,
	})
	http.SetCookie(w, &http.Cookie{ // #nosec G124 -- Secure is true on all non-loopback origins; HttpOnly and SameSite=Lax are always set
		Name:     mcpOAuthStateCookie,
		Value:    state,
		Path:     callbackPath,
		MaxAge:   int(gateway.OAuthStateTTLSecs),
		HttpOnly: true,
		Secure:   s.state.Writer == nil || !webauth.IsLocalHTTPOrigin(s.state.Writer.CurrentOrigin()),
		SameSite: http.SameSiteLaxMode,
	})
	return mcpOAuthStartResult{
		AuthURL:  authURL,
		ToolsURL: origin + "/mcp/" + url.PathEscape(name) + "/tools",
	}, nil
}

package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

const maxTunnelBodyBytes int64 = 32 * 1024

var tunnelMigratedTmpl = template.Must(template.New("tunnel_migrated").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<title>Hub address updated · Mixtape</title>
<link rel="stylesheet" href="{{.CSSURL}}">
</head>
<body>
<main class="main" id="main">
  <section class="card">
    <h1>Hub address updated</h1>
    <p>Mixtape moved from <code>{{.PreviousOrigin}}</code> to <code>{{.NewOrigin}}</code>. Existing sessions on the old address were signed out.</p>
    <p>Open this one-time setup link (valid for 15 minutes) on the new HTTPS address to enroll your passkey:</p>
    <p><code>{{.SetupLink}}</code></p>
    {{if .HasSafeLink}}<p><a class="btn primary" href="{{.SetupLink}}" rel="noopener noreferrer">Open one-time setup link</a></p>{{end}}
  </section>
</main>
</body>
</html>
`))

type parsedTunnelRequest struct {
	apply      hubapi.TunnelApplyRequest
	csrf       string
	grant      string
	tokenBytes []byte
}

func (s *Server) handleSettingsTunnelStatus(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil || s.state.Writer.Auth == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "This hub is read-only.")
		return
	}
	if _, ok := s.state.Writer.Auth.SessionKey(r.Header); !ok {
		s.writeForbiddenOrJSON(w, r, http.StatusUnauthorized, "Sign in with a passkey first.")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSONNoCompress(w, http.StatusOK, s.state.TunnelStatus())
}

func (s *Server) handleSettingsTunnelApply(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil || s.state.Writer.Auth == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "This hub is read-only.")
		return
	}
	parsed, err := parseTunnelApplyBody(r)
	defer func() { clear(parsed.tokenBytes) }()
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, err.Error())
		return
	}

	csrf := parsed.csrf
	if csrf == "" {
		csrf = csrfHeader(r.Header)
	}
	sessKey, _, ok := s.state.Writer.Auth.ValidateSessionAndCSRF(r.Header, s.state.Writer.CurrentOrigin(), csrf)
	if !ok {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Your session ended. Sign in again; nothing changed.")
		return
	}

	// Changing outbound tunnel configuration ALWAYS requires a fresh passkey tap.
	gate := s.evaluatePasskeyGate(sessKey, parsed.grant, webauth.ConfirmTunnelConfig, passkeyGateGrantOnly)
	if !gate.Allowed {
		if wantsJSON(r.Header) {
			s.writePasskeyRequired(w, webauth.ConfirmTunnelConfig, true)
			return
		}
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a fresh passkey tap to change outbound tunnel settings.")
		return
	}

	if s.state.Tunnel == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Outbound tunnel management is unavailable in this mode.")
		return
	}

	clearOldCookie := s.state.Writer.Auth.ClearCookieHeader()
	res, applyErr := s.state.Tunnel.Apply(r.Context(), parsed.apply, parsed.tokenBytes)
	if applyErr != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, applyErr.Error())
		return
	}

	s.state.Invalidate()
	if s.htmlCache != nil {
		s.htmlCache.clear()
	}

	w.Header().Set("Cache-Control", "no-store")
	webauth.MarkNoCompress(w)
	if res.Migrated {
		w.Header().Set("Set-Cookie", clearOldCookie)
	}
	if wantsJSON(r.Header) {
		writeJSONNoCompress(w, http.StatusOK, res)
		return
	}
	if res.Migrated && res.SetupLink != "" {
		renderTunnelMigratedPage(w, res)
		return
	}
	http.Redirect(w, r, "/settings?flash=tunnel_saved#tunnel", http.StatusSeeOther)
}

func renderTunnelMigratedPage(w http.ResponseWriter, res hubapi.TunnelApplyResult) {
	var buf bytes.Buffer
	data := struct {
		CSSURL         string
		PreviousOrigin string
		NewOrigin      string
		SetupLink      string
		HasSafeLink    bool
	}{
		CSSURL:         webviews.AssetURL("mixtape.css"),
		PreviousOrigin: res.PreviousOrigin,
		NewOrigin:      res.NewOrigin,
		SetupLink:      res.SetupLink,
		HasSafeLink:    strings.HasPrefix(res.SetupLink, "https://"),
	}
	if err := tunnelMigratedTmpl.Execute(&buf, data); err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	ignoreErr(writeAll(w, buf.Bytes()))
}

func (s *Server) handleSettingsTunnelDisconnect(w http.ResponseWriter, r *http.Request) {
	if s.state == nil || s.state.Writer == nil || s.state.Writer.Auth == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "This hub is read-only.")
		return
	}

	csrf := csrfHeader(r.Header)
	if csrf == "" {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxTunnelBodyBytes+1))
		if err != nil || int64(len(raw)) > maxTunnelBodyBytes {
			s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid request body.")
			return
		}
		if isJSONContentType(r.Header.Get("Content-Type")) {
			var body struct {
				CSRF string `json:"csrf"`
			}
			if len(bytes.TrimSpace(raw)) > 0 {
				if jErr := json.Unmarshal(raw, &body); jErr != nil {
					s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid JSON request.")
					return
				}
				csrf = body.CSRF
			}
		} else if len(raw) > 0 {
			for pair := range bytes.SplitSeq(raw, []byte("&")) {
				k, v, found := bytes.Cut(pair, []byte("="))
				if !found || !bytes.Equal(k, []byte("csrf")) {
					continue
				}
				dec, dErr := percentDecodeFormBytes(v)
				if dErr == nil {
					csrf = string(dec)
				}
				break
			}
		}
	}

	// 1-click Disconnect requires signed-in session + CSRF only (NO passkey tap
	// required so the owner can cut external exposure immediately).
	if _, _, ok := s.state.Writer.Auth.ValidateSessionAndCSRF(r.Header, s.state.Writer.CurrentOrigin(), csrf); !ok {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Your session ended. Sign in again; nothing changed.")
		return
	}

	if s.state.Tunnel == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Outbound tunnel management is unavailable in this mode.")
		return
	}

	if err := s.state.Tunnel.Disconnect(r.Context()); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, err.Error())
		return
	}

	s.state.Invalidate()
	if s.htmlCache != nil {
		s.htmlCache.clear()
	}

	if wantsJSON(r.Header) {
		w.Header().Set("Cache-Control", "no-store")
		writeJSONNoCompress(w, http.StatusOK, map[string]any{
			"status": s.state.TunnelStatus(),
		})
		return
	}
	s.finishSave(w, r, "/settings?flash=tunnel_disconnected#tunnel")
}

func isJSONContentType(ct string) bool {
	media, _, _ := strings.Cut(ct, ";")
	return strings.EqualFold(strings.TrimSpace(media), "application/json")
}

// parseTunnelApplyBody reads the bounded request body and extracts the tunnel
// token strictly into a []byte buffer without ever converting it to a Go string.
func parseTunnelApplyBody(r *http.Request) (parsedTunnelRequest, error) {
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, maxTunnelBodyBytes+1))
	defer func() { clear(rawBody) }()
	if err != nil {
		return parsedTunnelRequest{}, errors.New("could not read request body")
	}
	if int64(len(rawBody)) > maxTunnelBodyBytes {
		return parsedTunnelRequest{}, errors.New("request body too large")
	}

	if isJSONContentType(r.Header.Get("Content-Type")) {
		var payload struct {
			Provider  string          `json:"provider"`
			PublicURL string          `json:"public_url"`
			RelayURL  string          `json:"relay_url"`
			Subdomain string          `json:"subdomain"`
			CSRF      string          `json:"csrf"`
			Grant     string          `json:"grant"`
			Token     json.RawMessage `json:"token"`
		}
		defer func() { clear(payload.Token) }()
		if jErr := json.Unmarshal(rawBody, &payload); jErr != nil {
			return parsedTunnelRequest{}, errors.New("invalid JSON request")
		}
		tokBytes, tErr := decodeJSONStringBytes(payload.Token)
		if tErr != nil {
			return parsedTunnelRequest{}, tErr
		}
		return parsedTunnelRequest{
			apply: hubapi.TunnelApplyRequest{
				Provider:  strings.TrimSpace(payload.Provider),
				PublicURL: strings.TrimSpace(payload.PublicURL),
				RelayURL:  strings.TrimSpace(payload.RelayURL),
				Subdomain: strings.TrimSpace(payload.Subdomain),
			},
			csrf:       strings.TrimSpace(payload.CSRF),
			grant:      strings.TrimSpace(payload.Grant),
			tokenBytes: tokBytes,
		}, nil
	}

	var out parsedTunnelRequest
	for pair := range bytes.SplitSeq(rawBody, []byte("&")) {
		if len(pair) == 0 {
			continue
		}
		rawKey, rawVal, _ := bytes.Cut(pair, []byte("="))
		keyBytes, kErr := percentDecodeFormBytes(rawKey)
		if kErr != nil {
			clear(out.tokenBytes)
			return parsedTunnelRequest{}, errors.New("invalid form encoding")
		}
		if bytes.Equal(keyBytes, []byte("token")) {
			clear(out.tokenBytes)
			tok, vErr := percentDecodeFormBytes(rawVal)
			if vErr != nil {
				return parsedTunnelRequest{}, errors.New("invalid tunnel token encoding")
			}
			out.tokenBytes = tok
			continue
		}
		valBytes, vErr := percentDecodeFormBytes(rawVal)
		if vErr != nil {
			clear(out.tokenBytes)
			return parsedTunnelRequest{}, errors.New("invalid form encoding")
		}
		val := strings.TrimSpace(string(valBytes))
		switch string(keyBytes) {
		case "provider":
			out.apply.Provider = val
		case "public_url":
			out.apply.PublicURL = val
		case "relay_url":
			out.apply.RelayURL = val
		case "subdomain":
			out.apply.Subdomain = val
		case "csrf":
			out.csrf = val
		case "grant":
			out.grant = val
		}
	}
	return out, nil
}

func percentDecodeFormBytes(raw []byte) ([]byte, error) {
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '+':
			out = append(out, ' ')
		case '%':
			if i+2 >= len(raw) {
				clear(out)
				return nil, errors.New("truncated percent escape")
			}
			hi, ok1 := unhexByte(raw[i+1])
			lo, ok2 := unhexByte(raw[i+2])
			if !ok1 || !ok2 {
				clear(out)
				return nil, errors.New("invalid percent escape")
			}
			out = append(out, (hi<<4)|lo)
			i += 2
		default:
			out = append(out, raw[i])
		}
	}
	return out, nil
}

func decodeJSONStringBytes(raw []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	if len(trimmed) < 2 || trimmed[0] != '"' || trimmed[len(trimmed)-1] != '"' {
		return nil, errors.New("tunnel token must be a JSON string")
	}
	inner := trimmed[1 : len(trimmed)-1]
	out := make([]byte, 0, len(inner))
	for i := 0; i < len(inner); i++ {
		b := inner[i]
		if b < 0x20 {
			clear(out)
			return nil, errors.New("tunnel token contains invalid control characters")
		}
		if b != '\\' {
			out = append(out, b)
			continue
		}
		i++
		if i >= len(inner) {
			clear(out)
			return nil, errors.New("invalid JSON escape in tunnel token")
		}
		switch inner[i] {
		case '"', '\\', '/':
			out = append(out, inner[i])
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'u':
			if i+4 >= len(inner) {
				clear(out)
				return nil, errors.New("truncated unicode escape in tunnel token")
			}
			r1, ok := parseHexRune4(inner[i+1 : i+5])
			if !ok {
				clear(out)
				return nil, errors.New("invalid unicode escape in tunnel token")
			}
			i += 4
			if utf16.IsSurrogate(r1) {
				if i+6 >= len(inner) || inner[i+1] != '\\' || inner[i+2] != 'u' {
					clear(out)
					return nil, errors.New("invalid unicode surrogate in tunnel token")
				}
				r2, ok2 := parseHexRune4(inner[i+3 : i+7])
				if !ok2 {
					clear(out)
					return nil, errors.New("invalid unicode surrogate in tunnel token")
				}
				i += 6
				r1 = utf16.DecodeRune(r1, r2)
			}
			out = utf8.AppendRune(out, r1)
		default:
			clear(out)
			return nil, errors.New("unsupported JSON escape in tunnel token")
		}
	}
	return out, nil
}

func unhexByte(c byte) (byte, bool) {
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

func parseHexRune4(b []byte) (rune, bool) {
	if len(b) != 4 {
		return 0, false
	}
	var v rune
	for _, c := range b {
		d, ok := unhexByte(c)
		if !ok {
			return 0, false
		}
		v = (v << 4) | rune(d)
	}
	return v, true
}

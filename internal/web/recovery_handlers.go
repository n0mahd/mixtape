package web

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

const (
	recoverySetupLinkTTL    = 15 * time.Minute
	maxRecoveryFormBytes    = 4096
	recoveryRedeemFailedMsg = "That recovery code didn't work. Check for typos or try another code."
)

func (s *Server) registerRecoveryRoutes(mux *http.ServeMux) {
	pageLimiter := webauth.NewRateLimits()
	redeemLimiter := webauth.NewRateLimits()
	mux.HandleFunc("GET /auth/recovery", func(w http.ResponseWriter, r *http.Request) {
		s.handleRecoveryPage(w, r, pageLimiter)
	})
	mux.HandleFunc("POST /auth/recovery/redeem", func(w http.ResponseWriter, r *http.Request) {
		s.handleRecoveryRedeem(w, r, redeemLimiter)
	})
	mux.HandleFunc("POST /auth/recovery/generate", s.handleRecoveryGenerate)
	mux.HandleFunc("POST /auth/recovery/revoke", s.handleRecoveryRevoke)
}

func recoveryClientIP(r *http.Request) string {
	raw := strings.TrimSpace(r.RemoteAddr)
	if raw == "" {
		return "local"
	}
	if host, _, err := net.SplitHostPort(raw); err == nil && host != "" {
		return host
	}
	return raw
}

func (s *Server) recoveryUnauthPage() webviews.Page {
	return webviews.Page{
		Title:       "Recover access",
		Section:     "/auth/recovery",
		CanSignIn:   true,
		PasskeyOnly: s.state != nil && s.state.PasskeyOnly,
	}
}

func (s *Server) renderRecoveryPageNoStore(w http.ResponseWriter, status int, data webviews.RecoveryPage) {
	webauth.MarkNoCompress(w)
	markCustomCacheControl(w, "no-store")
	w.Header().Set("Cache-Control", "no-store")

	var buf bytes.Buffer
	defer func() {
		clear(buf.Bytes())
		buf.Reset()
	}()
	if err := webviews.DefaultEngine().RenderPage(&buf, "recovery.html", data); err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	ignoreErr(writeAll(w, buf.Bytes()))
}

func (s *Server) renderRecoveryRedeemError(w http.ResponseWriter, r *http.Request, status int, msg string) {
	webauth.MarkNoCompress(w)
	markCustomCacheControl(w, "no-store")
	w.Header().Set("Cache-Control", "no-store")
	if wantsJSON(r.Header) {
		writeJSONError(w, status, msg)
		return
	}
	s.renderRecoveryPageNoStore(w, status, webviews.RecoveryPage{
		Page:  s.recoveryUnauthPage(),
		Mode:  webviews.RecoveryModeRedeem,
		Error: msg,
	})
}

func (s *Server) handleRecoveryPage(w http.ResponseWriter, r *http.Request, limiter *webauth.RateLimits) {
	webauth.MarkNoCompress(w)
	markCustomCacheControl(w, "no-store")
	if s.state == nil || s.state.Writer == nil {
		writePlain(w, http.StatusNotFound, "This hub is read-only.\n")
		return
	}
	wr := s.state.Writer
	if _, signedIn := wr.Auth.Session(r.Header); signedIn {
		http.Redirect(w, r, "/settings#passkeys", http.StatusSeeOther)
		return
	}
	if !limiter.Allow("recovery_page:"+recoveryClientIP(r), webauth.LimitRecoveryPage, webauth.RateWindow) {
		webauth.WriteRetryAfter(w, http.StatusTooManyRequests, "60", "Too many requests. Wait a minute and try again.\n")
		return
	}
	s.renderRecoveryPageNoStore(w, http.StatusOK, webviews.RecoveryPage{
		Page: s.recoveryUnauthPage(),
		Mode: webviews.RecoveryModeRedeem,
	})
}

func (s *Server) handleRecoveryRedeem(w http.ResponseWriter, r *http.Request, limiter *webauth.RateLimits) {
	webauth.MarkNoCompress(w)
	markCustomCacheControl(w, "no-store")
	if s.state == nil || s.state.Writer == nil {
		s.writeForbiddenOrJSON(w, r, http.StatusNotFound, "This hub is read-only.")
		return
	}
	wr := s.state.Writer
	if !webauth.SameOrigin(r.Header, wr.CurrentOrigin()) {
		s.renderRecoveryRedeemError(w, r, http.StatusForbidden, "Wrong origin.")
		return
	}
	clientIP := recoveryClientIP(r)
	if !limiter.Allow("recovery_redeem:ip:"+clientIP, webauth.LimitRecoveryRedeemPerIP, webauth.RecoveryRateWindow) ||
		!limiter.Allow("recovery_redeem:global", webauth.LimitRecoveryRedeemGlobal, webauth.RecoveryRateWindow) {
		webauth.WriteRetryAfter(w, http.StatusTooManyRequests, "900", "Too many recovery attempts. Wait 15 minutes and try again.\n")
		return
	}

	raw, ok := readBoundedBytes(r, maxRecoveryFormBytes)
	defer clear(raw)
	if !ok {
		s.renderRecoveryRedeemError(w, r, http.StatusForbidden, recoveryRedeemFailedMsg)
		return
	}

	codeBuf, found := extractFormFieldBytes(raw, "code")
	defer clear(codeBuf)
	clear(raw)
	if !found || len(codeBuf) == 0 {
		s.renderRecoveryRedeemError(w, r, http.StatusForbidden, recoveryRedeemFailedMsg)
		return
	}

	redeemed, err := signer.RedeemRecoveryCode(wr.StateDir, codeBuf)
	if err != nil || !redeemed {
		s.renderRecoveryRedeemError(w, r, http.StatusForbidden, recoveryRedeemFailedMsg)
		return
	}

	tok, err := hubapi.IssueSetupLink(wr.StateDir, recoverySetupLinkTTL)
	if err != nil {
		s.renderRecoveryRedeemError(w, r, http.StatusInternalServerError, "Couldn't start passkey setup. Try again.")
		return
	}
	defer tok.Zero()

	if s.state.UIEvents != nil {
		s.state.UIEvents.Bump()
	}
	http.Redirect(w, r, "/setup/"+tok.Expose(), http.StatusSeeOther) // #nosec G710 -- tok is a CSPRNG 64-hex setup token
}

func (s *Server) handleRecoveryGenerate(w http.ResponseWriter, r *http.Request) {
	webauth.MarkNoCompress(w)
	markCustomCacheControl(w, "no-store")
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if !s.evaluatePasskeyGate(sessKey, form.Get("grant"), webauth.ConfirmRecoveryGenerate, passkeyGateGrantOnly).Allowed {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a fresh passkey tap to generate new recovery codes.")
		return
	}
	frame, err := s.state.Frame()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	wr := s.state.Writer
	codes, err := signer.GenerateRecoveryCodes(wr.StateDir)
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Couldn't generate recovery codes.")
		return
	}
	defer signer.WipeRecoveryCodes(codes)

	if s.state.UIEvents != nil {
		s.state.UIEvents.Bump()
	}
	page := s.buildFramePage(r.Header, "/settings", "Recovery codes", frame)
	page.BackHref = "/settings#passkeys"
	s.renderRecoveryPageNoStore(w, http.StatusOK, webviews.RecoveryPage{
		Page:  page,
		Mode:  webviews.RecoveryModeGenerated,
		Codes: codes,
	})
}

func (s *Server) handleRecoveryRevoke(w http.ResponseWriter, r *http.Request) {
	webauth.MarkNoCompress(w)
	markCustomCacheControl(w, "no-store")
	form, sessKey, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	if !s.evaluatePasskeyGate(sessKey, form.Get("grant"), webauth.ConfirmRecoveryRevoke, passkeyGateGrantOnly).Allowed {
		s.writeForbiddenOrJSON(w, r, http.StatusForbidden, "Confirm with a fresh passkey tap to revoke recovery codes.")
		return
	}
	wr := s.state.Writer
	if err := signer.RevokeAllRecoveryCodes(wr.StateDir); err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusInternalServerError, "Couldn't revoke recovery codes.")
		return
	}
	if s.state.UIEvents != nil {
		s.state.UIEvents.Bump()
	}
	if wantsJSON(r.Header) {
		writeJSONNoCompress(w, http.StatusOK, map[string]any{
			"ok":   true,
			"next": "/settings?flash=recovery_revoked#recovery-codes",
		})
		return
	}
	http.Redirect(w, r, "/settings?flash=recovery_revoked#recovery-codes", http.StatusSeeOther)
}

func readBoundedBytes(r *http.Request, limit int64) ([]byte, bool) {
	if r == nil || r.Body == nil || limit <= 0 {
		return nil, false
	}
	buf := make([]byte, 0, 256)
	tmp := make([]byte, 512)
	defer clear(tmp)
	for {
		n, err := r.Body.Read(tmp)
		if n > 0 {
			if int64(len(buf))+int64(n) > limit {
				clear(buf)
				return nil, false
			}
			buf = append(buf, tmp[:n]...)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return buf, true
			}
			clear(buf)
			return nil, false
		}
	}
}

// extractFormFieldBytes extracts a URL-encoded form field value directly into a
// newly allocated []byte without allocating an immutable Go string copy.
func extractFormFieldBytes(body []byte, fieldName string) ([]byte, bool) {
	target := []byte(fieldName)
	for len(body) > 0 {
		pair := body
		if idx := bytes.IndexByte(body, '&'); idx >= 0 {
			pair = body[:idx]
			body = body[idx+1:]
		} else {
			body = nil
		}
		if len(pair) == 0 {
			continue
		}
		kRaw, vRaw, hasEq := bytes.Cut(pair, []byte{'='})
		if !hasEq {
			continue
		}
		kDec, kOK := decodeFormComponentBytes(kRaw)
		if !kOK {
			continue
		}
		match := bytes.Equal(kDec, target)
		clear(kDec)
		if !match {
			continue
		}
		vDec, vOK := decodeFormComponentBytes(vRaw)
		if !vOK {
			return nil, false
		}
		return vDec, true
	}
	return nil, false
}

func decodeFormComponentBytes(in []byte) ([]byte, bool) {
	out := make([]byte, 0, len(in))
	for i := 0; i < len(in); i++ {
		switch in[i] {
		case '+':
			out = append(out, ' ')
		case '%':
			if i+2 >= len(in) {
				clear(out)
				return nil, false
			}
			hi, ok1 := fromHexDigit(in[i+1])
			lo, ok2 := fromHexDigit(in[i+2])
			if !ok1 || !ok2 {
				clear(out)
				return nil, false
			}
			out = append(out, (hi<<4)|lo)
			i += 2
		default:
			out = append(out, in[i])
		}
	}
	return out, true
}

func fromHexDigit(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	default:
		return 0, false
	}
}

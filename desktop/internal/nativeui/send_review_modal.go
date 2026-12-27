//go:build unix

package nativeui

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"strings"
	"time"
	"unicode/utf8"

	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/op/paint"
	"gioui.org/text"
	"gioui.org/unit"
	"gioui.org/widget"

	coreui "github.com/n0mahd/mixtape/internal/core/ui"
)

const (
	maxSendReviewDiffLines  = 24
	maxSendReviewFileLines  = 18
	maxSendReviewOtherNames = 12
	maxSendReviewLineRunes  = 180
	maxSendReviewRiskItems  = 6
)

type sendReviewState struct {
	gen         uint64
	loading     bool
	signing     bool
	loadErr     string
	signErr     string
	cancelNote  string
	fallbackURL string
	nextRoute   string
	backRoute   string

	pendingID                  string
	number                     uint64
	code                       string
	summary                    string
	note                       string
	needsReviewFetch           bool
	needsRefreshAfterFinishErr bool
	signOptions                *PasskeyGetOptions
	review                     *SendReviewPayload

	passkeyAvailable   bool
	hasLocalCredential bool
	backendLabel       string
}

func (s *sendReviewState) clone() sendReviewState {
	if s == nil {
		return sendReviewState{}
	}
	cp := *s
	if s.signOptions != nil {
		opts := *s.signOptions
		cp.signOptions = &opts
	}
	return cp
}

// formatSendVerificationCode formats a 4-byte hex verification code (e.g. "a1b2c3d4")
// into uppercase spaced 4-character groups ("A1B2 C3D4").
func formatSendVerificationCode(raw string) string {
	clean := strings.ToUpper(strings.TrimSpace(raw))
	clean = strings.ReplaceAll(clean, " ", "")
	clean = strings.ReplaceAll(clean, "-", "")
	if clean == "" {
		return ""
	}
	if len(clean) == 8 {
		return clean[:4] + " " + clean[4:]
	}
	if len(clean) >= 8 && len(clean)%4 == 0 {
		var parts []string
		for i := 0; i < len(clean); i += 4 {
			parts = append(parts, clean[i:i+4])
		}
		return strings.Join(parts, " ")
	}
	return clean
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n >= maxRunes-1 {
			break
		}
		b.WriteRune(r)
		n++
	}
	b.WriteRune('…')
	return b.String()
}

func (d *DesktopApp) openSendReviewModal(summary, reviewURL string) {
	if d.hub == nil {
		d.setToast("Connect to your Hub to review and sign updates.", true)
		return
	}
	safeURL, err := d.hub.validateSameOriginSendReviewURL(reviewURL)
	if err != nil {
		d.setToast(err.Error(), true)
		return
	}
	if strings.TrimSpace(summary) == "" {
		summary = "Review the changes in this update and sign with your passkey."
	}

	curRoute := d.currentRoute()
	if !coreui.IsSafeRoute(curRoute) {
		curRoute = "/settings"
	}

	d.mu.Lock()
	oldPoll, oldPending := d.takeAndResetAuthModalLocked()
	gen := d.bumpAuthGenLocked()
	d.modalMode = authModalSendReview
	d.modalTitle = "SIGN UPDATE WITH PASSKEY"
	d.modalBody = summary
	d.modalURL = safeURL
	d.modalBusy = true
	d.sendReview = &sendReviewState{
		gen:          gen,
		loading:      true,
		fallbackURL:  safeURL,
		nextRoute:    curRoute,
		backRoute:    curRoute,
		backendLabel: "Passkey",
	}
	d.mu.Unlock()
	if oldPoll != nil {
		oldPoll()
	}
	oldPending.cancel()
	d.invalidate()

	go d.loadSendReview(gen, curRoute, curRoute, safeURL)
}

func (d *DesktopApp) loadSendReview(gen uint64, nextRoute, backRoute, fallbackURL string) {
	ctx, cancel := context.WithTimeout(d.ctx, 15*time.Second)
	startRes, err := d.hub.StartSend(ctx, nextRoute, backRoute, "")
	cancel()
	if !d.isAuthGen(gen) {
		return
	}
	if err != nil {
		if errors.Is(err, ErrSignInRequired) {
			if d.closeAuthModalIfGen(gen) {
				d.startSignInFlow(d.currentRoute())
			}
			return
		}
		d.setSendReviewLoadError(gen, err.Error())
		return
	}

	if startRes.Nothing {
		if d.closeAuthModalIfGen(gen) {
			msg := strings.TrimSpace(startRes.Message)
			if msg == "" {
				msg = "Your machines already have everything."
			}
			d.setToast(msg, false)
			d.fetchLiveScreen(d.currentRoute())
		}
		return
	}

	if startRes.Review != "" {
		reviewID := startRes.ReviewID
		revCtx, revCancel := context.WithTimeout(d.ctx, 15*time.Second)
		payload, revErr := d.hub.FetchSendReview(revCtx, reviewID)
		revCancel()
		if !d.isAuthGen(gen) {
			return
		}
		if revErr != nil {
			if errors.Is(revErr, ErrSignInRequired) {
				if d.closeAuthModalIfGen(gen) {
					d.startSignInFlow(d.currentRoute())
				}
				return
			}
			d.setSendReviewLoadError(gen, revErr.Error())
			return
		}

		pkAvailable, hasCred, label := d.querySendPasskeyStatus(nextRoute, nil)
		if !d.isAuthGen(gen) {
			return
		}

		browserURL := fallbackURL
		if cand, vErr := d.hub.validateSameOriginSendReviewURL(d.hub.Origin() + "/send/review/" + payload.ID); vErr == nil {
			browserURL = cand
		}

		d.mu.Lock()
		updated := d.isAuthGenLocked(gen) && d.sendReview != nil
		if updated {
			d.modalBusy = false
			d.modalURL = browserURL
			sr := d.sendReview
			sr.loading = false
			sr.loadErr = ""
			sr.pendingID = payload.ID
			sr.number = payload.Number
			sr.code = payload.Code
			sr.summary = payload.Summary
			sr.note = payload.Note
			sr.needsReviewFetch = true
			sr.signOptions = nil
			sr.review = &payload
			sr.fallbackURL = browserURL
			sr.passkeyAvailable = pkAvailable
			sr.hasLocalCredential = hasCred
			sr.backendLabel = label
		}
		d.mu.Unlock()
		if updated {
			d.invalidate()
		}
		return
	}

	// Direct-sign ready (no needsLook() review items).
	allowIDs := AllowCredentialIDs(startRes.Options.AllowCredentials)
	pkAvailable, hasCred, label := d.querySendPasskeyStatus(nextRoute, allowIDs)
	if !d.isAuthGen(gen) {
		return
	}

	optsCopy := startRes.Options
	d.mu.Lock()
	updated := d.isAuthGenLocked(gen) && d.sendReview != nil
	if updated {
		d.modalBusy = false
		sr := d.sendReview
		sr.loading = false
		sr.loadErr = ""
		sr.pendingID = startRes.Pending
		sr.number = startRes.Number
		sr.code = startRes.Code
		sr.summary = startRes.Summary
		sr.note = startRes.Note
		sr.needsReviewFetch = false
		sr.signOptions = &optsCopy
		sr.review = nil
		sr.passkeyAvailable = pkAvailable
		sr.hasLocalCredential = hasCred
		sr.backendLabel = label
	}
	d.mu.Unlock()
	if updated {
		d.invalidate()
	}
}

func (d *DesktopApp) setSendReviewLoadError(gen uint64, msg string) {
	d.mu.Lock()
	updated := d.isAuthGenLocked(gen) && d.sendReview != nil
	if updated {
		d.modalBusy = false
		d.sendReview.loading = false
		d.sendReview.loadErr = strings.TrimSpace(msg)
	}
	d.mu.Unlock()
	if updated {
		d.invalidate()
	}
}

func (d *DesktopApp) querySendPasskeyStatus(route string, allowIDs []string) (available, hasCred bool, label string) {
	label = "Passkey"
	if d.passkeys == nil {
		return false, false, label
	}
	st, err := d.passkeys.Status(route, allowIDs)
	if err != nil {
		return false, false, label
	}
	return st.Available, st.Available && st.HasCredential, backendActionLabel(st.EffectiveBackend())
}

func (d *DesktopApp) startSendReviewSign(gen uint64) {
	d.mu.Lock()
	if !d.isAuthGenLocked(gen) || d.sendReview == nil || d.sendReview.loading || d.sendReview.signing {
		d.mu.Unlock()
		return
	}
	sr := d.sendReview
	sr.signing = true
	sr.signErr = ""
	sr.cancelNote = ""
	pendingID := sr.pendingID
	nextRoute := sr.nextRoute
	backRoute := sr.backRoute
	fallbackURL := sr.fallbackURL
	number := sr.number
	prevCode := sr.code
	prevNumber := sr.number
	hadReview := sr.review != nil
	needsRefresh := sr.needsRefreshAfterFinishErr || pendingID == ""
	needsFreshStart := needsRefresh || sr.needsReviewFetch || sr.signOptions == nil
	var cachedOpts PasskeyGetOptions
	if !needsFreshStart && sr.signOptions != nil {
		cachedOpts = *sr.signOptions
	}
	d.mu.Unlock()
	d.invalidate()

	go func() {
		opts := cachedOpts
		if needsRefresh {
			refCtx, refCancel := context.WithTimeout(d.ctx, 15*time.Second)
			refRes, refErr := d.hub.StartSend(refCtx, nextRoute, backRoute, "")
			refCancel()
			if !d.isAuthGen(gen) {
				return
			}
			if refErr != nil {
				if errors.Is(refErr, ErrSignInRequired) {
					if d.closeAuthModalIfGen(gen) {
						d.startSignInFlow(d.currentRoute())
					}
					return
				}
				d.setSendReviewFinishError(gen, refErr.Error())
				return
			}
			if refRes.Nothing {
				if d.closeAuthModalIfGen(gen) {
					d.setToast(refRes.Message, false)
					d.fetchLiveScreen(d.currentRoute())
				}
				return
			}
			if refRes.Review != "" {
				revCtx, revCancel := context.WithTimeout(d.ctx, 15*time.Second)
				payload, revErr := d.hub.FetchSendReview(revCtx, refRes.ReviewID)
				revCancel()
				if !d.isAuthGen(gen) {
					return
				}
				if revErr != nil {
					if errors.Is(revErr, ErrSignInRequired) {
						if d.closeAuthModalIfGen(gen) {
							d.startSignInFlow(d.currentRoute())
						}
						return
					}
					d.setSendReviewFinishError(gen, revErr.Error())
					return
				}
				browserURL := fallbackURL
				if cand, vErr := d.hub.validateSameOriginSendReviewURL(d.hub.Origin() + "/send/review/" + payload.ID); vErr == nil {
					browserURL = cand
				}
				sameReview := hadReview && prevCode != "" && payload.Code == prevCode && payload.Number == prevNumber
				d.mu.Lock()
				updated := d.isAuthGenLocked(gen) && d.sendReview != nil
				if updated {
					d.modalURL = browserURL
					cur := d.sendReview
					cur.pendingID = payload.ID
					cur.number = payload.Number
					cur.code = payload.Code
					cur.summary = payload.Summary
					cur.note = payload.Note
					cur.needsReviewFetch = true
					cur.needsRefreshAfterFinishErr = false
					cur.signOptions = nil
					cur.review = &payload
					cur.fallbackURL = browserURL
					if !sameReview {
						cur.signing = false
						cur.signErr = ""
						cur.cancelNote = "Update details changed. Review the refreshed changes and sign again."
					}
				}
				d.mu.Unlock()
				if !updated {
					return
				}
				d.invalidate()
				if !sameReview {
					return
				}
				pendingID = payload.ID
				number = payload.Number
				needsFreshStart = true
			} else {
				pendingID = refRes.Pending
				if refRes.Number > 0 {
					number = refRes.Number
				}
				opts = refRes.Options
				needsFreshStart = false

				if allowIDs := AllowCredentialIDs(opts.AllowCredentials); len(allowIDs) > 0 && d.passkeys != nil {
					st, stErr := d.passkeys.Status(nextRoute, allowIDs)
					if !d.isAuthGen(gen) {
						return
					}
					if stErr != nil || !st.Available || !st.HasCredential {
						d.setSendReviewSignError(
							gen,
							"This update must be signed by an already-trusted passkey. Review & sign in your browser or use another trusted device.",
							true,
						)
						return
					}
					d.mu.Lock()
					if d.isAuthGenLocked(gen) && d.sendReview != nil {
						d.sendReview.backendLabel = backendActionLabel(st.EffectiveBackend())
					}
					d.mu.Unlock()
				}

				optsCopy := opts
				d.mu.Lock()
				updated := d.isAuthGenLocked(gen) && d.sendReview != nil
				if updated {
					cur := d.sendReview
					cur.pendingID = pendingID
					cur.number = number
					cur.code = refRes.Code
					cur.summary = refRes.Summary
					cur.note = refRes.Note
					cur.needsReviewFetch = false
					cur.needsRefreshAfterFinishErr = false
					cur.signOptions = &optsCopy
					cur.review = nil
				}
				d.mu.Unlock()
				if updated {
					d.invalidate()
				}
			}
		}

		if needsFreshStart {
			ctx, cancel := context.WithTimeout(d.ctx, 15*time.Second)
			res, err := d.hub.StartSend(ctx, nextRoute, backRoute, pendingID)
			cancel()
			if !d.isAuthGen(gen) {
				return
			}
			if err != nil {
				if errors.Is(err, ErrSignInRequired) {
					if d.closeAuthModalIfGen(gen) {
						d.startSignInFlow(d.currentRoute())
					}
					return
				}
				var statusErr *hubStatusError
				if errors.As(err, &statusErr) && statusErr.status == 403 {
					d.setSendReviewFinishError(gen, err.Error())
					return
				}
				d.setSendReviewSignError(gen, err.Error(), false)
				return
			}
			if res.Nothing {
				if d.closeAuthModalIfGen(gen) {
					d.setToast(res.Message, false)
					d.fetchLiveScreen(d.currentRoute())
				}
				return
			}
			if res.Review != "" || res.Options.Challenge == "" {
				d.setSendReviewSignError(gen, "Review the changes before sending or open in your browser.", false)
				return
			}
			if res.Pending != "" {
				pendingID = res.Pending
			}
			if res.Number > 0 {
				number = res.Number
			}
			opts = res.Options

			if allowIDs := AllowCredentialIDs(opts.AllowCredentials); len(allowIDs) > 0 && d.passkeys != nil {
				st, stErr := d.passkeys.Status(nextRoute, allowIDs)
				if !d.isAuthGen(gen) {
					return
				}
				if stErr != nil || !st.Available || !st.HasCredential {
					d.setSendReviewSignError(
						gen,
						"This update must be signed by an already-trusted passkey. Review & sign in your browser or use another trusted device.",
						true,
					)
					return
				}
				d.mu.Lock()
				if d.isAuthGenLocked(gen) && d.sendReview != nil {
					d.sendReview.backendLabel = backendActionLabel(st.EffectiveBackend())
					optsCopy := opts
					d.sendReview.signOptions = &optsCopy
					d.sendReview.needsReviewFetch = false
					d.sendReview.needsRefreshAfterFinishErr = false
				}
				d.mu.Unlock()
			}
		}

		if d.passkeys == nil {
			d.setSendReviewSignError(gen, "Desktop passkey storage is unavailable. Review & sign in your browser.", true)
			return
		}

		resp, getErr := d.passkeys.Get(nextRoute, opts)
		if !d.isAuthGen(gen) {
			return
		}
		if getErr != nil {
			if errors.Is(getErr, ErrPasskeyCancelled) {
				d.mu.Lock()
				updated := d.isAuthGenLocked(gen) && d.sendReview != nil
				if updated {
					d.sendReview.signing = false
					d.sendReview.signErr = ""
					d.sendReview.cancelNote = "Signing cancelled."
				}
				d.mu.Unlock()
				if updated {
					d.invalidate()
				}
				return
			}
			if errors.Is(getErr, ErrNoLocalCredential) {
				d.setSendReviewSignError(gen, "No matching passkey on this device. Enroll this device or open in your browser.", true)
				return
			}
			d.setSendReviewSignError(gen, getErr.Error(), false)
			return
		}

		finCtx, finCancel := context.WithTimeout(d.ctx, 20*time.Second)
		finRes, finErr := d.hub.FinishSend(finCtx, pendingID, nextRoute, resp.ToCryptoAssertion())
		finCancel()
		if !d.isAuthGen(gen) {
			return
		}
		if finErr != nil {
			if errors.Is(finErr, ErrSignInRequired) {
				if d.closeAuthModalIfGen(gen) {
					d.startSignInFlow(d.currentRoute())
				}
				return
			}
			// Hub handleSendFinish consumes s.sendReview[id] unconditionally before
			// verifying/pushing, so clear pendingID & signOptions so retry creates a
			// fresh pending review instead of reusing the deleted token.
			d.setSendReviewFinishError(gen, finErr.Error())
			return
		}

		if d.closeAuthModalIfGen(gen) {
			finalNum := finRes.Number
			if finalNum == 0 {
				finalNum = number
			}
			toast := "Update signed and sent."
			if finalNum > 0 {
				toast = fmt.Sprintf("Update #%d signed and sent.", finalNum)
			}
			d.setToast(toast, false)
			d.fetchLiveScreen(d.currentRoute())
		}
	}()
}

func (d *DesktopApp) setSendReviewFinishError(gen uint64, msg string) {
	d.mu.Lock()
	updated := d.isAuthGenLocked(gen) && d.sendReview != nil
	if updated {
		d.sendReview.signing = false
		d.sendReview.signErr = strings.TrimSpace(msg)
		d.sendReview.cancelNote = ""
		d.sendReview.pendingID = ""
		d.sendReview.signOptions = nil
		d.sendReview.needsReviewFetch = true
		d.sendReview.needsRefreshAfterFinishErr = true
	}
	d.mu.Unlock()
	if updated {
		d.invalidate()
	}
}

func (d *DesktopApp) setSendReviewSignError(gen uint64, msg string, clearLocalCred bool) {
	d.mu.Lock()
	updated := d.isAuthGenLocked(gen) && d.sendReview != nil
	if updated {
		d.sendReview.signing = false
		d.sendReview.signErr = strings.TrimSpace(msg)
		d.sendReview.cancelNote = ""
		if clearLocalCred {
			d.sendReview.hasLocalCredential = false
		}
	}
	d.mu.Unlock()
	if updated {
		d.invalidate()
	}
}

type sendReviewCardKind uint8

const (
	sendReviewCardBuilds sendReviewCardKind = iota
	sendReviewCardKeys
	sendReviewCardHooks
	sendReviewCardMCP
	sendReviewCardFlagged
	sendReviewCardOthers
)

func buildSendReviewCards(rev *SendReviewPayload) []sendReviewCardKind {
	if rev == nil {
		return nil
	}
	var cards []sendReviewCardKind
	if len(rev.Builds) > 0 {
		cards = append(cards, sendReviewCardBuilds)
	}
	if len(rev.Keys) > 0 || len(rev.Trusted) > 0 {
		cards = append(cards, sendReviewCardKeys)
	}
	if len(rev.Hooks) > 0 {
		cards = append(cards, sendReviewCardHooks)
	}
	if len(rev.MCP) > 0 {
		cards = append(cards, sendReviewCardMCP)
	}
	if len(rev.Flagged) > 0 {
		cards = append(cards, sendReviewCardFlagged)
	}
	if rev.Others != nil && strings.TrimSpace(rev.Others.Line) != "" {
		cards = append(cards, sendReviewCardOthers)
	}
	return cards
}

func (d *DesktopApp) layoutSendReviewModal(gtx layout.Context, th *Theme) layout.Dimensions {
	d.mu.RLock()
	title := d.modalTitle
	fallbackBody := d.modalBody
	fallbackURL := d.modalURL
	sr := d.sendReview.clone()
	hasPasskeys := d.passkeys != nil
	d.mu.RUnlock()

	if d.sendReviewListGen != sr.gen {
		d.sendReviewList.Position = layout.Position{}
		d.sendReviewList.StopMomentum()
		d.sendReviewListGen = sr.gen
	}

	if sr.fallbackURL != "" {
		fallbackURL = sr.fallbackURL
	}

	if d.modalCancelBtn.Clicked(gtx) {
		d.closeAuthModal()
		return layout.Dimensions{}
	}

	openBrowser := func() bool {
		if fallbackURL == "" {
			return false
		}
		if err := d.openExternalURL(fallbackURL); err != nil {
			d.mu.Lock()
			if d.isAuthGenLocked(sr.gen) && d.sendReview != nil {
				d.sendReview.signErr = err.Error()
			} else {
				d.modalErr = err.Error()
			}
			d.mu.Unlock()
			d.invalidate()
			return false
		}
		d.closeAuthModal()
		d.setToast("Opened Send review in your browser.", false)
		return true
	}

	if !sr.loading && !sr.signing && d.sendReviewBrowserBtn.Clicked(gtx) {
		if openBrowser() {
			return layout.Dimensions{}
		}
	}

	canLocalSign := !sr.loading && sr.loadErr == "" && sr.hasLocalCredential && hasPasskeys
	canEnroll := !sr.loading && sr.loadErr == "" && !sr.hasLocalCredential && hasPasskeys && sr.passkeyAvailable

	if !sr.loading && !sr.signing && d.modalPrimaryBtn.Clicked(gtx) {
		switch {
		case canLocalSign:
			d.startSendReviewSign(sr.gen)
		case canEnroll:
			d.startDesktopPasskeyEnrol()
			return layout.Dimensions{}
		default:
			if openBrowser() {
				return layout.Dimensions{}
			}
		}
	}

	cards := buildSendReviewCards(sr.review)
	maxModalWidth := unit.Dp(540)

	return Modal(gtx, th, maxModalWidth, func(gtx layout.Context) layout.Dimensions {
		return layout.Inset{Top: unit.Dp(6), Bottom: unit.Dp(4), Left: unit.Dp(4), Right: unit.Dp(4)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			var rows []layout.FlexChild

			// Header: Cassette mark + title + Update #N badge.
			rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return DrawCassetteMark(gtx, unit.Dp(26))
					}),
					layout.Rigid(layout.Spacer{Width: unit.Dp(10)}.Layout),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return th.TextAligned(gtx, FontDisplay(), unit.Sp(16), th.Palette.BrandInk, text.Start, 1, title)
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if sr.number == 0 {
							return layout.Dimensions{}
						}
						return layout.Inset{Left: unit.Dp(8)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return th.Badge(gtx, fmt.Sprintf("Update #%d", sr.number), BadgeAccent)
						})
					}),
				)
			}))

			// Prominent spaced 4-byte verification code pill.
			if formatted := formatSendVerificationCode(sr.code); formatted != "" {
				rows = append(rows,
					layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layoutSendCheckCodePill(gtx, th, formatted)
					}),
				)
			}

			// Summary & optional note.
			summaryLine := strings.TrimSpace(sr.summary)
			if summaryLine == "" {
				summaryLine = strings.TrimSpace(fallbackBody)
			}
			if summaryLine != "" {
				rows = append(rows,
					layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUIMedium(), unit.Sp(13), th.Palette.InkSoft, summaryLine)
					}),
				)
			}
			if note := strings.TrimSpace(sr.note); note != "" {
				rows = append(rows,
					layout.Rigid(layout.Spacer{Height: unit.Dp(4)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUI(), unit.Sp(12), th.Palette.Muted, note)
					}),
				)
			}

			// Loading state.
			if sr.loading {
				rows = append(rows,
					layout.Rigid(layout.Spacer{Height: unit.Dp(14)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.StatusLED(gtx, LEDAccent, "Loading update details…")
					}),
				)
			}

			// Scrollable change cards when review details exist.
			if !sr.loading && sr.loadErr == "" && len(cards) > 0 {
				rows = append(rows,
					layout.Rigid(layout.Spacer{Height: unit.Dp(12)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return d.layoutSendReviewCardList(gtx, th, sr.review, cards)
					}),
				)
			}

			// Fallback / signing / cancel feedback lines.
			if sr.loadErr != "" {
				rows = append(rows,
					layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUI(), unit.Sp(12.5), th.Palette.Muted, "Couldn't load the update details in-app ("+sr.loadErr+"). Review and sign safely in your browser instead.")
					}),
				)
			}
			if sr.signing {
				label := sr.backendLabel
				if label == "" {
					label = "Passkey"
				}
				rows = append(rows,
					layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.StatusLED(gtx, LEDAccent, fmt.Sprintf("Waiting for %s…", label))
					}),
				)
			} else if sr.signErr != "" {
				rows = append(rows,
					layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUIMedium(), unit.Sp(12.5), th.Palette.Problem, sr.signErr)
					}),
				)
			} else if sr.cancelNote != "" {
				rows = append(rows,
					layout.Rigid(layout.Spacer{Height: unit.Dp(10)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUI(), unit.Sp(12.5), th.Palette.Muted, sr.cancelNote)
					}),
				)
			}

			// Actions footer.
			rows = append(rows,
				layout.Rigid(layout.Spacer{Height: unit.Dp(14)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return d.layoutSendReviewFooter(gtx, th, sr, canLocalSign, canEnroll, fallbackURL != "")
				}),
			)

			return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
		})
	})
}

func layoutSendCheckCodePill(gtx layout.Context, th *Theme, formattedCode string) layout.Dimensions {
	m := op.Record(gtx.Ops)
	dims := layout.Inset{Top: unit.Dp(9), Bottom: unit.Dp(9), Left: unit.Dp(12), Right: unit.Dp(12)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return th.StatusLED(gtx, LEDAccent, "Check code")
			}),
			layout.Rigid(layout.Spacer{Width: unit.Dp(12)}.Layout),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 0)}
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				pm := op.Record(gtx.Ops)
				inner := gtx
				inner.Constraints.Min = image.Point{}
				pDims := layout.Inset{Top: unit.Dp(3), Bottom: unit.Dp(3), Left: unit.Dp(9), Right: unit.Dp(9)}.Layout(inner, func(gtx layout.Context) layout.Dimensions {
					return th.TextAligned(gtx, FontMonoMedium(), unit.Sp(15), th.Palette.Ink, text.Start, 1, formattedCode)
				})
				pCall := pm.Stop()
				pillRect := image.Rectangle{Max: pDims.Size}
				rad := gtx.Dp(unit.Dp(5))
				FillRoundedRect(gtx.Ops, pillRect, rad, th.Palette.Surface)
				StrokeRoundedRect(gtx.Ops, pillRect, rad, 1, th.Palette.HairStrong)
				pCall.Add(gtx.Ops)
				return pDims
			}),
		)
	})
	call := m.Stop()
	rect := image.Rectangle{Max: image.Pt(max(dims.Size.X, gtx.Constraints.Min.X), dims.Size.Y)}
	rad := gtx.Dp(unit.Dp(6))
	FillRoundedRect(gtx.Ops, rect, rad, th.Palette.Well)
	StrokeRoundedRect(gtx.Ops, rect, rad, 1, th.Palette.HairStrong)
	call.Add(gtx.Ops)
	return layout.Dimensions{Size: rect.Max}
}

func sendReviewPrimaryLabel(sr sendReviewState, canLocalSign, canEnroll bool) string {
	switch {
	case canLocalSign:
		if sr.signing {
			return "Signing…"
		}
		if sr.needsRefreshAfterFinishErr {
			return "Refresh & sign again"
		}
		return "Sign & Send"
	case canEnroll:
		return "Enroll this device"
	default:
		return "Review & sign in browser"
	}
}

func (d *DesktopApp) layoutSendReviewFooter(gtx layout.Context, th *Theme, sr sendReviewState, canLocalSign, canEnroll, hasBrowserURL bool) layout.Dimensions {
	if sr.loading {
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 0)}
			}),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return HardwareButton{
					Label:   "Cancel",
					Variant: ButtonSecondary,
				}.Layout(gtx, th, &d.modalCancelBtn)
			}),
		)
	}

	primaryLabel := sendReviewPrimaryLabel(sr, canLocalSign, canEnroll)
	var secondaryLabel string
	secondaryVariant := ButtonGhost
	switch {
	case canLocalSign:
		if hasBrowserURL {
			secondaryLabel = "Open in browser"
		}
	case canEnroll:
		if hasBrowserURL {
			secondaryLabel = "Review & sign in browser"
			secondaryVariant = ButtonSecondary
		}
	}

	var primaryClick *widget.Clickable
	if !sr.signing {
		primaryClick = &d.modalPrimaryBtn
	}
	var secondaryClick *widget.Clickable
	if !sr.signing {
		secondaryClick = &d.sendReviewBrowserBtn
	}

	// Narrow fallback: stack primary full-width above secondary + Cancel if container < 460dp.
	if secondaryLabel != "" && gtx.Constraints.Max.X < gtx.Dp(unit.Dp(460)) {
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return HardwareButton{
					Label:   primaryLabel,
					Variant: ButtonPrimary,
					Icon:    IconUnlock,
					Fill:    true,
				}.Layout(gtx, th, primaryClick)
			}),
			layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return HardwareButton{
							Label:   secondaryLabel,
							Variant: secondaryVariant,
							Compact: secondaryVariant == ButtonGhost,
							Fill:    secondaryVariant != ButtonGhost,
						}.Layout(gtx, th, secondaryClick)
					}),
					layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return HardwareButton{
							Label:   "Cancel",
							Variant: ButtonSecondary,
						}.Layout(gtx, th, &d.modalCancelBtn)
					}),
				)
			}),
		)
	}

	var items []layout.FlexChild
	items = append(items, layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
		return HardwareButton{
			Label:   primaryLabel,
			Variant: ButtonPrimary,
			Icon:    IconUnlock,
			Fill:    true,
		}.Layout(gtx, th, primaryClick)
	}))
	if secondaryLabel != "" {
		items = append(items,
			layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return HardwareButton{
					Label:   secondaryLabel,
					Variant: secondaryVariant,
					Compact: secondaryVariant == ButtonGhost,
				}.Layout(gtx, th, secondaryClick)
			}),
		)
	}
	items = append(items,
		layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return HardwareButton{
				Label:   "Cancel",
				Variant: ButtonSecondary,
			}.Layout(gtx, th, &d.modalCancelBtn)
		}),
	)
	return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, items...)
}

func (d *DesktopApp) layoutSendReviewCardList(gtx layout.Context, th *Theme, rev *SendReviewPayload, cards []sendReviewCardKind) layout.Dimensions {
	d.sendReviewList.Axis = layout.Vertical
	// Reserve room for modal chrome, header, check code, summary, and footer so the
	// dialog stays comfortably inside both 1280x760 and 720x760 viewports, and never
	// overshoots available height on short windows.
	maxListH := gtx.Dp(unit.Dp(340))
	if gtx.Constraints.Max.Y > 0 {
		avail := max(0, gtx.Constraints.Max.Y-gtx.Dp(unit.Dp(260)))
		maxListH = min(maxListH, avail)
	}

	listGtx := gtx
	listGtx.Constraints.Min.Y = 0
	listGtx.Constraints.Max.Y = maxListH

	m := op.Record(gtx.Ops)
	dims := d.sendReviewList.Layout(listGtx, len(cards), func(gtx layout.Context, idx int) layout.Dimensions {
		bottomGap := unit.Dp(10)
		if idx == len(cards)-1 {
			bottomGap = 0
		}
		return layout.Inset{Bottom: bottomGap, Right: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
			return layoutSendReviewCard(gtx, th, rev, cards[idx])
		})
	})
	call := m.Stop()

	box := image.Rectangle{Max: image.Pt(gtx.Constraints.Max.X, dims.Size.Y)}
	cl := clip.Rect(box).Push(gtx.Ops)
	call.Add(gtx.Ops)
	sbGtx := gtx
	sbGtx.Constraints = layout.Exact(box.Max)
	DrawScrollbarIndicator(sbGtx, th, d.sendReviewList.Position)
	cl.Pop()
	return layout.Dimensions{Size: box.Max}
}

func layoutSendReviewCard(gtx layout.Context, th *Theme, rev *SendReviewPayload, kind sendReviewCardKind) layout.Dimensions {
	switch kind {
	case sendReviewCardBuilds:
		return layoutSendReviewBuildsCard(gtx, th, rev.Builds)
	case sendReviewCardKeys:
		return layoutSendReviewKeysCard(gtx, th, rev.Keys, rev.Trusted)
	case sendReviewCardHooks:
		return layoutSendReviewHooksCard(gtx, th, rev.Hooks)
	case sendReviewCardMCP:
		return layoutSendReviewMCPCard(gtx, th, rev.MCP)
	case sendReviewCardFlagged:
		return layoutSendReviewFlaggedCard(gtx, th, rev.Flagged)
	case sendReviewCardOthers:
		return layoutSendReviewOthersCard(gtx, th, rev.Others)
	default:
		return layout.Dimensions{}
	}
}

func layoutSendReviewSubCard(gtx layout.Context, th *Theme, title, count string, badgeTone BadgeTone, body layout.Widget) layout.Dimensions {
	rad := gtx.Dp(unit.Dp(6))
	m := op.Record(gtx.Ops)
	dims := layout.Flex{Axis: layout.Vertical}.Layout(gtx,
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			hm := op.Record(gtx.Ops)
			hDims := layout.Inset{Top: unit.Dp(7), Bottom: unit.Dp(7), Left: unit.Dp(11), Right: unit.Dp(11)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUISemiBold(), unit.Sp(12.5), th.Palette.Ink, title)
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						if count == "" {
							return layout.Dimensions{}
						}
						return layout.Inset{Left: unit.Dp(7)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return th.Badge(gtx, count, badgeTone)
						})
					}),
				)
			})
			hCall := hm.Stop()
			headRect := image.Rectangle{Max: image.Pt(gtx.Constraints.Max.X, hDims.Size.Y)}
			fillTopRoundedRect(gtx.Ops, headRect, rad, th.Palette.SurfaceHead)
			div := clip.Rect(image.Rect(0, hDims.Size.Y-1, headRect.Max.X, hDims.Size.Y)).Push(gtx.Ops)
			paint.Fill(gtx.Ops, th.Palette.Hair)
			div.Pop()
			hCall.Add(gtx.Ops)
			return layout.Dimensions{Size: headRect.Max}
		}),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return layout.Inset{Top: unit.Dp(9), Bottom: unit.Dp(9), Left: unit.Dp(11), Right: unit.Dp(11)}.Layout(gtx, body)
		}),
	)
	call := m.Stop()
	cardRect := image.Rectangle{Max: image.Pt(max(dims.Size.X, gtx.Constraints.Min.X), dims.Size.Y)}
	FillRoundedRect(gtx.Ops, cardRect, rad, th.Palette.Surface)
	cl := clip.Rect(cardRect).Push(gtx.Ops)
	call.Add(gtx.Ops)
	cl.Pop()
	StrokeRoundedRect(gtx.Ops, cardRect, rad, 1, th.Palette.HairStrong)
	return layout.Dimensions{Size: cardRect.Max}
}

func layoutSendReviewBuildsCard(gtx layout.Context, th *Theme, builds []SendReviewBuildRow) layout.Dimensions {
	return layoutSendReviewSubCard(gtx, th, "Client builds", fmt.Sprintf("%d", len(builds)), BadgeAccent, func(gtx layout.Context) layout.Dimensions {
		var rows []layout.FlexChild
		rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return th.Text(gtx, FontUI(), unit.Sp(11.5), th.Palette.Muted, "Machines swap in the new build after you send and roll back if it fails.")
		}))
		for _, bc := range builds {
			b := bc
			rows = append(rows,
				layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return th.Text(gtx, FontMonoMedium(), unit.Sp(12), th.Palette.Ink, b.Target)
						}),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return th.Text(gtx, FontMono(), unit.Sp(11), th.Palette.Muted, truncateRunes(b.Text, maxSendReviewLineRunes))
						}),
					)
				}),
			)
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
	})
}

func layoutSendReviewKeysCard(gtx layout.Context, th *Theme, keys []SendReviewKeyRow, trusted []string) layout.Dimensions {
	count := len(keys)
	if count == 0 {
		count = len(trusted)
	}
	tone := BadgeNeutral
	if len(keys) > 0 {
		tone = BadgeWarn
	}
	return layoutSendReviewSubCard(gtx, th, "Passkeys", fmt.Sprintf("%d", count), tone, func(gtx layout.Context) layout.Dimensions {
		var rows []layout.FlexChild
		for i, kc := range keys {
			k := kc
			if i > 0 {
				rows = append(rows, layout.Rigid(layout.Spacer{Height: unit.Dp(5)}.Layout))
			}
			rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				pillLabel := "Removed"
				pillTone := BadgeWarn
				if k.Added {
					pillLabel = "Added"
					pillTone = BadgeSuccess
				}
				return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.Badge(gtx, pillLabel, pillTone)
					}),
					layout.Rigid(layout.Spacer{Width: unit.Dp(8)}.Layout),
					layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUIMedium(), unit.Sp(12.5), th.Palette.Ink, k.Text)
					}),
				)
			}))
		}
		if len(keys) == 0 && len(trusted) > 0 {
			rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx,
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUIMedium(), unit.Sp(12.5), th.Palette.Ink, strings.Join(trusted, ", "))
					}),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return th.Text(gtx, FontUI(), unit.Sp(11.5), th.Palette.Muted, "Trusted by your machines")
					}),
				)
			}))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
	})
}

func layoutSendReviewHooksCard(gtx layout.Context, th *Theme, hooks []SendReviewHookRow) layout.Dimensions {
	return layoutSendReviewSubCard(gtx, th, "Hooks", fmt.Sprintf("%d", len(hooks)), BadgeWarn, func(gtx layout.Context) layout.Dimensions {
		var rows []layout.FlexChild
		for i, hc := range hooks {
			h := hc
			if i > 0 {
				rows = append(rows,
					layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						st := clip.Rect(image.Rect(0, 0, gtx.Constraints.Max.X, 1)).Push(gtx.Ops)
						paint.Fill(gtx.Ops, th.Palette.Hair)
						st.Pop()
						return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 1)}
					}),
					layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
				)
			}
			rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layoutSendReviewHookRow(gtx, th, h)
			}))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
	})
}

func layoutSendReviewHookRow(gtx layout.Context, th *Theme, h SendReviewHookRow) layout.Dimensions {
	name := h.Name
	if name == "" && h.Place != "" {
		name = h.Place
	}
	var rows []layout.FlexChild
	rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
		var headerItems []layout.FlexChild
		headerItems = append(headerItems,
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				lbl := "Changed"
				tone := BadgeNeutral
				if h.New {
					lbl = "New"
					tone = BadgeAccent
				}
				return th.Badge(gtx, lbl, tone)
			}),
			layout.Rigid(layout.Spacer{Width: unit.Dp(7)}.Layout),
			layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
				return th.Text(gtx, FontUISemiBold(), unit.Sp(12.5), th.Palette.Ink, name)
			}),
		)
		if h.NotRunnable {
			headerItems = append(headerItems,
				layout.Rigid(layout.Spacer{Width: unit.Dp(6)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return th.Badge(gtx, "Not runnable", BadgeWarn)
				}),
			)
		}
		return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx, headerItems...)
	}))

	var metaParts []string
	if h.When != "" {
		metaParts = append(metaParts, h.When)
	}
	if h.Matcher != "" {
		metaParts = append(metaParts, h.Matcher)
	}
	if h.Machines != "" {
		metaParts = append(metaParts, "Only on "+h.Machines)
	}
	if len(metaParts) > 0 {
		rows = append(rows,
			layout.Rigid(layout.Spacer{Height: unit.Dp(3)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return th.Text(gtx, FontUI(), unit.Sp(11.5), th.Palette.Muted, strings.Join(metaParts, " · "))
			}),
		)
	}
	if h.Description != "" {
		rows = append(rows,
			layout.Rigid(layout.Spacer{Height: unit.Dp(3)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return th.Text(gtx, FontUI(), unit.Sp(12), th.Palette.InkSoft, h.Description)
			}),
		)
	}
	if h.NotRunnable {
		rows = append(rows,
			layout.Rigid(layout.Spacer{Height: unit.Dp(4)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return th.Text(gtx, FontUI(), unit.Sp(11.5), th.Palette.WarnInk, "Script isn't marked as runnable, so machines will skip this hook.")
			}),
		)
	}
	if h.Link != "" {
		rows = append(rows,
			layout.Rigid(layout.Spacer{Height: unit.Dp(4)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return th.Text(gtx, FontUI(), unit.Sp(11.5), th.Palette.WarnInk, h.Link)
			}),
		)
	}
	for _, c := range h.Carries {
		carried := c
		rows = append(rows,
			layout.Rigid(layout.Spacer{Height: unit.Dp(4)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return th.Text(gtx, FontUIMedium(), unit.Sp(11.5), th.Palette.Problem, "Carries "+carried+". Read it for keys before sending.")
			}),
		)
	}
	if len(h.Outside) > 0 {
		rows = append(rows,
			layout.Rigid(layout.Spacer{Height: unit.Dp(4)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return th.Text(gtx, FontUIMedium(), unit.Sp(11.5), th.Palette.Problem, "Names "+strings.Join(h.Outside, ", ")+" outside its folder.")
			}),
		)
	}
	if len(h.Diff) > 0 {
		rows = append(rows,
			layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layoutBoundedSendDiff(gtx, th, h.Diff)
			}),
		)
	} else if len(h.Files) > 0 {
		for _, f := range h.Files {
			fv := f
			rows = append(rows,
				layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return layoutBoundedSendFile(gtx, th, fv)
				}),
			)
		}
	}
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
}

func layoutSendReviewMCPCard(gtx layout.Context, th *Theme, servers []SendReviewMCPRow) layout.Dimensions {
	return layoutSendReviewSubCard(gtx, th, "MCP servers", fmt.Sprintf("%d", len(servers)), BadgeAccent, func(gtx layout.Context) layout.Dimensions {
		var rows []layout.FlexChild
		for i, mc := range servers {
			m := mc
			if i > 0 {
				rows = append(rows,
					layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
					layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						st := clip.Rect(image.Rect(0, 0, gtx.Constraints.Max.X, 1)).Push(gtx.Ops)
						paint.Fill(gtx.Ops, th.Palette.Hair)
						st.Pop()
						return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, 1)}
					}),
					layout.Rigid(layout.Spacer{Height: unit.Dp(8)}.Layout),
				)
			}
			rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				var itemRows []layout.FlexChild
				itemRows = append(itemRows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					lbl := "Changed"
					tone := BadgeNeutral
					if m.New {
						lbl = "New"
						tone = BadgeAccent
					}
					return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return th.Badge(gtx, lbl, tone)
						}),
						layout.Rigid(layout.Spacer{Width: unit.Dp(7)}.Layout),
						layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
							return th.Text(gtx, FontUISemiBold(), unit.Sp(12.5), th.Palette.Ink, m.Name)
						}),
					)
				}))
				if m.Description != "" {
					itemRows = append(itemRows,
						layout.Rigid(layout.Spacer{Height: unit.Dp(3)}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return th.Text(gtx, FontUI(), unit.Sp(12), th.Palette.InkSoft, m.Description)
						}),
					)
				}
				if m.Flag != "" {
					itemRows = append(itemRows,
						layout.Rigid(layout.Spacer{Height: unit.Dp(4)}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return th.Text(gtx, FontUI(), unit.Sp(11.5), th.Palette.WarnInk, m.Flag)
						}),
					)
				}
				for _, note := range m.Notes {
					n := note
					itemRows = append(itemRows,
						layout.Rigid(layout.Spacer{Height: unit.Dp(3)}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return th.Text(gtx, FontUI(), unit.Sp(11.5), th.Palette.Muted, n)
						}),
					)
				}
				for _, fp := range m.Facts {
					fact := fp
					itemRows = append(itemRows,
						layout.Rigid(layout.Spacer{Height: unit.Dp(3)}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return th.Text(gtx, FontMono(), unit.Sp(11), th.Palette.InkSoft, fact.Key+": "+truncateRunes(fact.Value, maxSendReviewLineRunes))
						}),
					)
				}
				if len(m.Diff) > 0 {
					itemRows = append(itemRows,
						layout.Rigid(layout.Spacer{Height: unit.Dp(6)}.Layout),
						layout.Rigid(func(gtx layout.Context) layout.Dimensions {
							return layoutBoundedSendDiff(gtx, th, m.Diff)
						}),
					)
				}
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx, itemRows...)
			}))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
	})
}

func layoutSendReviewFlaggedCard(gtx layout.Context, th *Theme, flagged []SendReviewFlaggedFile) layout.Dimensions {
	return layoutSendReviewSubCard(gtx, th, "Content-scanner flags", fmt.Sprintf("%d", len(flagged)), BadgeWarn, func(gtx layout.Context) layout.Dimensions {
		var rows []layout.FlexChild
		rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return th.Text(gtx, FontUI(), unit.Sp(11.5), th.Palette.Muted, "Read these warnings before you send. Flags never block an update.")
		}))
		for _, ff := range flagged {
			f := ff
			rows = append(rows,
				layout.Rigid(layout.Spacer{Height: unit.Dp(7)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					var fRows []layout.FlexChild
					fRows = append(fRows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layout.Flex{Axis: layout.Horizontal, Alignment: layout.Middle}.Layout(gtx,
							layout.Flexed(1, func(gtx layout.Context) layout.Dimensions {
								return th.Text(gtx, FontMonoMedium(), unit.Sp(12), th.Palette.Ink, f.Name)
							}),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								if f.Risk.Summary == "" {
									return layout.Dimensions{}
								}
								return layout.Inset{Left: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
									return th.Badge(gtx, f.Risk.Summary, BadgeWarn)
								})
							}),
						)
					}))
					limit := min(len(f.Risk.Items), maxSendReviewRiskItems)
					for _, it := range f.Risk.Items[:limit] {
						item := it
						line := item.Label
						if item.Place != "" {
							line = item.Place + " · " + line
						}
						if item.Reason != "" {
							line += ": " + item.Reason
						}
						fRows = append(fRows,
							layout.Rigid(layout.Spacer{Height: unit.Dp(2)}.Layout),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return th.Text(gtx, FontUI(), unit.Sp(11.5), th.Palette.WarnInk, truncateRunes(line, maxSendReviewLineRunes))
							}),
						)
					}
					if len(f.Risk.Items) > limit {
						more := len(f.Risk.Items) - limit
						fRows = append(fRows,
							layout.Rigid(layout.Spacer{Height: unit.Dp(2)}.Layout),
							layout.Rigid(func(gtx layout.Context) layout.Dimensions {
								return th.Text(gtx, FontUI(), unit.Sp(11), th.Palette.Muted, fmt.Sprintf("+%d more flags", more))
							}),
						)
					}
					return layout.Flex{Axis: layout.Vertical}.Layout(gtx, fRows...)
				}),
			)
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
	})
}

func layoutSendReviewOthersCard(gtx layout.Context, th *Theme, others *SendReviewOthers) layout.Dimensions {
	if others == nil {
		return layout.Dimensions{}
	}
	count := ""
	if len(others.Names) > 0 {
		count = fmt.Sprintf("%d", len(others.Names))
	}
	return layoutSendReviewSubCard(gtx, th, "Other changes", count, BadgeNeutral, func(gtx layout.Context) layout.Dimensions {
		var rows []layout.FlexChild
		rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return th.Text(gtx, FontUIMedium(), unit.Sp(12), th.Palette.InkSoft, others.Line)
		}))
		limit := min(len(others.Names), maxSendReviewOtherNames)
		for _, name := range others.Names[:limit] {
			n := name
			rows = append(rows,
				layout.Rigid(layout.Spacer{Height: unit.Dp(2)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontMono(), unit.Sp(11), th.Palette.Muted, truncateRunes(n, maxSendReviewLineRunes))
				}),
			)
		}
		if len(others.Names) > limit {
			more := len(others.Names) - limit
			rows = append(rows,
				layout.Rigid(layout.Spacer{Height: unit.Dp(3)}.Layout),
				layout.Rigid(func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontUI(), unit.Sp(11), th.Palette.Muted, fmt.Sprintf("+%d more files", more))
				}),
			)
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
	})
}

func layoutBoundedSendDiff(gtx layout.Context, th *Theme, diff []SendReviewDiffLine) layout.Dimensions {
	limit := min(len(diff), maxSendReviewDiffLines)
	m := op.Record(gtx.Ops)
	dims := layout.Inset{Top: unit.Dp(6), Bottom: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
		var rows []layout.FlexChild
		for _, dl := range diff[:limit] {
			line := dl
			rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				var bg color.NRGBA
				fg := th.Palette.CodeFg
				switch line.Class {
				case "add":
					fg = th.Palette.DiffAdd
					bg = th.Palette.DiffAddBg
				case "del":
					fg = th.Palette.DiffDel
					bg = th.Palette.DiffDelBg
				case "hunk":
					fg = th.Palette.DiffHunk
				case "file":
					fg = th.Palette.Cream
				default:
					switch {
					case strings.HasPrefix(line.Text, "@@"):
						fg = th.Palette.DiffHunk
					case strings.HasPrefix(line.Text, "+"):
						fg = th.Palette.DiffAdd
						bg = th.Palette.DiffAddBg
					case strings.HasPrefix(line.Text, "-"):
						fg = th.Palette.DiffDel
						bg = th.Palette.DiffDelBg
					}
				}
				txt := truncateRunes(line.Text, maxSendReviewLineRunes)
				if txt == "" {
					txt = " "
				}
				lm := op.Record(gtx.Ops)
				lDims := layout.Inset{Top: unit.Dp(1), Bottom: unit.Dp(1), Left: unit.Dp(10), Right: unit.Dp(10)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.TextAligned(gtx, FontMono(), unit.Sp(11), fg, text.Start, 1, txt)
				})
				lCall := lm.Stop()
				if bg.A > 0 {
					st := clip.Rect(image.Rect(0, 0, gtx.Constraints.Max.X, lDims.Size.Y)).Push(gtx.Ops)
					paint.Fill(gtx.Ops, bg)
					st.Pop()
				}
				lCall.Add(gtx.Ops)
				return layout.Dimensions{Size: image.Pt(gtx.Constraints.Max.X, lDims.Size.Y)}
			}))
		}
		if len(diff) > limit {
			more := len(diff) - limit
			rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return layout.Inset{Top: unit.Dp(4), Left: unit.Dp(10), Right: unit.Dp(10)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
					return th.Text(gtx, FontMono(), unit.Sp(10.5), th.Palette.Muted, fmt.Sprintf("… +%d more lines (open in browser for full diff)", more))
				})
			}))
		}
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
	})
	call := m.Stop()
	rect := image.Rectangle{Max: image.Pt(gtx.Constraints.Max.X, dims.Size.Y)}
	rad := gtx.Dp(unit.Dp(5))
	FillRoundedRect(gtx.Ops, rect, rad, th.Palette.CodeBg)
	cl := clip.Rect(rect).Push(gtx.Ops)
	call.Add(gtx.Ops)
	cl.Pop()
	StrokeRoundedRect(gtx.Ops, rect, rad, 1, th.Palette.Hair)
	return layout.Dimensions{Size: rect.Max}
}

func layoutBoundedSendFile(gtx layout.Context, th *Theme, fv SendReviewFileView) layout.Dimensions {
	var rows []layout.FlexChild
	if fv.Name != "" {
		rows = append(rows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			return th.Text(gtx, FontMonoMedium(), unit.Sp(11), th.Palette.Muted, fv.Name)
		}))
	}
	if fv.Note != "" {
		rows = append(rows,
			layout.Rigid(layout.Spacer{Height: unit.Dp(3)}.Layout),
			layout.Rigid(func(gtx layout.Context) layout.Dimensions {
				return th.Text(gtx, FontUI(), unit.Sp(11.5), th.Palette.WarnInk, fv.Note)
			}),
		)
		return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
	}
	lines := strings.Split(strings.TrimRight(fv.Text, "\n"), "\n")
	limit := min(len(lines), maxSendReviewFileLines)
	diffLines := make([]SendReviewDiffLine, 0, limit)
	for _, ln := range lines[:limit] {
		diffLines = append(diffLines, SendReviewDiffLine{Class: "ctx", Text: ln})
	}
	rows = append(rows,
		layout.Rigid(layout.Spacer{Height: unit.Dp(3)}.Layout),
		layout.Rigid(func(gtx layout.Context) layout.Dimensions {
			m := op.Record(gtx.Ops)
			dims := layout.Inset{Top: unit.Dp(6), Bottom: unit.Dp(6)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
				var lRows []layout.FlexChild
				for _, dl := range diffLines {
					txt := truncateRunes(dl.Text, maxSendReviewLineRunes)
					if txt == "" {
						txt = " "
					}
					lRows = append(lRows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layout.Inset{Top: unit.Dp(1), Bottom: unit.Dp(1), Left: unit.Dp(10), Right: unit.Dp(10)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return th.TextAligned(gtx, FontMono(), unit.Sp(11), th.Palette.CodeFg, text.Start, 1, txt)
						})
					}))
				}
				if len(lines) > limit {
					more := len(lines) - limit
					lRows = append(lRows, layout.Rigid(func(gtx layout.Context) layout.Dimensions {
						return layout.Inset{Top: unit.Dp(4), Left: unit.Dp(10), Right: unit.Dp(10)}.Layout(gtx, func(gtx layout.Context) layout.Dimensions {
							return th.Text(gtx, FontMono(), unit.Sp(10.5), th.Palette.Muted, fmt.Sprintf("… +%d more lines (open in browser for full file)", more))
						})
					}))
				}
				return layout.Flex{Axis: layout.Vertical}.Layout(gtx, lRows...)
			})
			call := m.Stop()
			rect := image.Rectangle{Max: image.Pt(gtx.Constraints.Max.X, dims.Size.Y)}
			rad := gtx.Dp(unit.Dp(5))
			FillRoundedRect(gtx.Ops, rect, rad, th.Palette.CodeBg)
			cl := clip.Rect(rect).Push(gtx.Ops)
			call.Add(gtx.Ops)
			cl.Pop()
			StrokeRoundedRect(gtx.Ops, rect, rad, 1, th.Palette.Hair)
			return layout.Dimensions{Size: rect.Max}
		}),
	)
	return layout.Flex{Axis: layout.Vertical}.Layout(gtx, rows...)
}

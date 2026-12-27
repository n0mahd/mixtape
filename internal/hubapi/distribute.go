package hubapi

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/cookies"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

const (
	// LatestHeader reports the newest release number on GET /api/release.
	LatestHeader = "X-Mixtape-Latest"
	// GatewayHeader reports the client's gateway token status on GET /api/release.
	GatewayHeader = "X-Mixtape-Gateway"
)

// AutoReleaseStatus describes the outcome of a background sync release attempt.
type AutoReleaseStatus int

const (
	// AutoReleaseReleased indicates a new delegated update was signed, pushed, and stored.
	AutoReleaseReleased AutoReleaseStatus = iota + 1
	// AutoReleaseUpToDate indicates machines already have the current sources and config.
	AutoReleaseUpToDate
	// AutoReleaseNeedsPasskey indicates owner-only changes (owner_keys or client_builds) wait for passkey signing.
	AutoReleaseNeedsPasskey
	// AutoReleaseNotDelegated indicates background sync is paused or not yet activated.
	AutoReleaseNotDelegated
	// AutoReleaseFailed indicates building, pushing, or storing failed.
	AutoReleaseFailed
)

// AutoReleaseOutcome reports the result of one background sync round.
type AutoReleaseOutcome struct {
	Status  AutoReleaseStatus
	Number  uint64
	Reasons []string
	Err     string
}

// PendingRelease holds an unsigned manifest waiting for the owner's passkey tap.
type PendingRelease struct {
	ID            string
	Number        uint64
	ManifestBytes []byte
	Manifest      mcrypto.Manifest
	Session       string
	ExpiresAt     time.Time
}

// SyncWorker coalesces background sync requests and signs/pushes/stores
// delegated releases cleanly off the request path.
type SyncWorker struct {
	mu      sync.Mutex
	running bool
	last    *AutoReleaseOutcome
}

// NewSyncWorker creates a SyncWorker.
func NewSyncWorker() *SyncWorker {
	return &SyncWorker{}
}

// Activity returns whether a background sync round is running and the last settled outcome.
func (w *SyncWorker) Activity() (bool, *AutoReleaseOutcome) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.last == nil {
		return w.running, nil
	}
	cp := *w.last
	return w.running, &cp
}

// NudgeSync kicks off an asynchronous background sync round if delegation is active.
func NudgeSync(s *State) {
	if s == nil || s.Writer == nil || s.Writer.Delegation == nil {
		return
	}
	if !s.Writer.Delegation.IsActive(nowUnix()) {
		return
	}
	go func() {
		_ = TryAutoRelease(context.Background(), s)
	}()
}

// TryAutoRelease attempts to build, check, sign under the hub's active
// full-scope delegation, push Knowledge if needed, verify, and store a new
// delegated release. Never alters owner_keys or client_builds.
func TryAutoRelease(ctx context.Context, s *State) AutoReleaseOutcome {
	if s == nil || s.Writer == nil || s.Writer.Delegation == nil {
		return AutoReleaseOutcome{Status: AutoReleaseNotDelegated}
	}
	w := s.Writer
	w.Sync.mu.Lock()
	w.Sync.running = true
	w.Sync.mu.Unlock()
	defer func() {
		w.Sync.mu.Lock()
		w.Sync.running = false
		w.Sync.mu.Unlock()
	}()

	outcome := runAutoReleaseRound(ctx, s, w)
	w.Sync.mu.Lock()
	cp := outcome
	w.Sync.last = &cp
	w.Sync.mu.Unlock()
	return outcome
}

// ManifestEqualContent reports whether two manifests pin identical sources,
// owner keys, projects, delegation revocation floor, and client builds.
func ManifestEqualContent(a, b mcrypto.Manifest) bool {
	if len(a.Sources) != len(b.Sources) || len(a.Projects) != len(b.Projects) ||
		len(a.OwnerKeys) != len(b.OwnerKeys) || len(a.ClientBuilds) != len(b.ClientBuilds) {
		return false
	}
	for i := range a.Sources {
		if a.Sources[i].ID != b.Sources[i].ID ||
			a.Sources[i].Commit != b.Sources[i].Commit ||
			a.Sources[i].Tree != b.Sources[i].Tree {
			return false
		}
		aRem := ""
		if a.Sources[i].Remote != nil {
			aRem = *a.Sources[i].Remote
		}
		bRem := ""
		if b.Sources[i].Remote != nil {
			bRem = *b.Sources[i].Remote
		}
		if aRem != bRem {
			return false
		}
	}
	for i := range a.Projects {
		if a.Projects[i] != b.Projects[i] {
			return false
		}
	}
	for i := range a.OwnerKeys {
		if a.OwnerKeys[i].CredentialID != b.OwnerKeys[i].CredentialID ||
			a.OwnerKeys[i].Alg != b.OwnerKeys[i].Alg ||
			a.OwnerKeys[i].PublicKey != b.OwnerKeys[i].PublicKey {
			return false
		}
	}
	for k, v := range a.ClientBuilds {
		if bv, ok := b.ClientBuilds[k]; !ok || bv.SHA256 != v.SHA256 {
			return false
		}
	}
	aRev := uint64(0)
	if a.DelegationsNotBefore != nil {
		aRev = *a.DelegationsNotBefore
	}
	bRev := uint64(0)
	if b.DelegationsNotBefore != nil {
		bRev = *b.DelegationsNotBefore
	}
	return aRev == bRev
}

func decodeStoredManifest(rel *mcrypto.SignedRelease) (mcrypto.Manifest, bool) {
	if rel == nil {
		return mcrypto.Manifest{}, false
	}
	raw, ok := decodeReleaseManifestB64(rel.Manifest)
	if !ok {
		return mcrypto.Manifest{}, false
	}
	var m mcrypto.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return mcrypto.Manifest{}, false
	}
	return m, true
}

const (
	mcpKeyMsg        = "mcp.toml holds what looks like a key or token, so Mixtape won't push or send it; set it as a key on the MCP page instead, name it in mcp.toml as {secret:<name>}, commit, then send again"
	mcpKeyEarlierMsg = "an unpushed commit has what looks like a key or token in mcp.toml, so Mixtape won't push or send; rewrite that commit so it never held the key, then send again"
)

func keysUnreadableErr(err error) error {
	return fmt.Errorf("could not read Knowledge's history to check mcp.toml for keys (%w), so it won't push or send", err)
}

// checkMCPKeys scans mcp.toml at tip and every unpushed commit touching mcp.toml
// when info has a remote URL. Fails closed if git history cannot be read.
func checkMCPKeys(repo *git.Repo, info *git.RemoteInfo, tip string) error {
	var commits []string
	if info != nil && info.URL != "" {
		unpushed, err := repo.UnpushedTouchingWith(info, tip, catalog.MCPFile)
		if err != nil {
			return keysUnreadableErr(err)
		}
		commits = unpushed
	}
	checkOne := func(commit string) error {
		data, exists, err := repo.FileAt(commit, catalog.MCPFile, math.MaxUint64)
		if err != nil {
			return keysUnreadableErr(err)
		}
		if exists && store.MCPHoldsKey(string(data)) {
			if commit == tip {
				return errors.New(mcpKeyMsg)
			}
			return errors.New(mcpKeyEarlierMsg)
		}
		return nil
	}
	if err := checkOne(tip); err != nil {
		return err
	}
	for _, c := range commits {
		if c == tip {
			continue
		}
		if err := checkOne(c); err != nil {
			return err
		}
	}
	return nil
}

// checkKnowledgeMCPKeys scans Knowledge's HEAD (and any unpushed commits touching
// mcp.toml) from already-read source repos, failing closed if history cannot be read.
func checkKnowledgeMCPKeys(read []SourceRepo) error {
	for i := range read {
		sr := &read[i]
		if sr.ID.Kind != "knowledge" {
			continue
		}
		if sr.Err != nil || sr.Repo == nil {
			if sr.Err != nil {
				return keysUnreadableErr(sr.Err)
			}
			return keysUnreadableErr(errors.New("not found"))
		}
		if sr.Info.Head == nil {
			return keysUnreadableErr(errors.New("no commits yet"))
		}
		return checkMCPKeys(sr.Repo, &sr.Info, sr.Info.Head.Commit)
	}
	return keysUnreadableErr(errors.New("not found"))
}

func runAutoReleaseRound(ctx context.Context, s *State, w *Writer) AutoReleaseOutcome {
	// Step 1: Check and sign under GitLock, taking time AFTER the lock.
	w.GitLock.Lock()
	now := nowUnix()
	if !w.Delegation.IsActive(now) {
		w.GitLock.Unlock()
		return AutoReleaseOutcome{Status: AutoReleaseNotDelegated}
	}
	nums := w.Releases.Numbers()
	var prevNum uint64
	if len(nums) > 0 {
		prevNum = nums[len(nums)-1]
	}
	nextNum := prevNum + 1
	sig := w.CurrentSigner()
	origin := w.CurrentOrigin()
	var ownerKeys []mcrypto.OwnerKey
	if sig != nil {
		ownerKeys = sig.OwnerKeys()
	}
	if len(ownerKeys) == 0 {
		w.GitLock.Unlock()
		return AutoReleaseOutcome{
			Status:  AutoReleaseNeedsPasskey,
			Reasons: []string{"No owner passkeys are enrolled."},
		}
	}

	read := ReadSourceRepos(s.Sources, w.Repo)
	if err := checkKnowledgeMCPKeys(read); err != nil {
		w.GitLock.Unlock()
		return AutoReleaseOutcome{Status: AutoReleaseFailed, Err: err.Error()}
	}
	manifest, _, err := BuildManifestFrom(read, s.Sources, w.Repo, nextNum, origin, ownerKeys, now)
	if err != nil {
		w.GitLock.Unlock()
		return AutoReleaseOutcome{Status: AutoReleaseFailed, Err: err.Error()}
	}
	if rev := w.Delegation.RevokedBefore(); rev != nil {
		v := *rev
		manifest.DelegationsNotBefore = &v
	}

	var (
		hasPrev      bool
		prevManifest mcrypto.Manifest
	)
	if latest := w.Releases.Latest(); latest != nil {
		if pm, ok := decodeStoredManifest(latest); ok {
			hasPrev = true
			prevManifest = pm
			// Carry forward client_builds unchanged (delegated updates never alter client_builds).
			if len(pm.ClientBuilds) > 0 {
				manifest.ClientBuilds = pm.ClientBuilds
			}
			// Check if owner_keys changed compared to previous signed release.
			if len(pm.OwnerKeys) != len(ownerKeys) {
				w.GitLock.Unlock()
				return AutoReleaseOutcome{
					Status:  AutoReleaseNeedsPasskey,
					Reasons: []string{"Trusted owner passkeys changed."},
				}
			}
			for i := range pm.OwnerKeys {
				if pm.OwnerKeys[i].CredentialID != ownerKeys[i].CredentialID || pm.OwnerKeys[i].PublicKey != ownerKeys[i].PublicKey {
					w.GitLock.Unlock()
					return AutoReleaseOutcome{
						Status:  AutoReleaseNeedsPasskey,
						Reasons: []string{"Trusted owner passkeys changed."},
					}
				}
			}
			if ManifestEqualContent(pm, manifest) {
				w.GitLock.Unlock()
				return AutoReleaseOutcome{Status: AutoReleaseUpToDate, Number: prevNum}
			}
		}
	}
	_ = hasPrev
	_ = prevManifest

	signed, err := w.Delegation.SignRelease(manifest, now)
	if err != nil {
		w.GitLock.Unlock()
		return AutoReleaseOutcome{Status: AutoReleaseFailed, Err: err.Error()}
	}
	var prior *uint64
	if prevNum > 0 {
		p := prevNum
		prior = &p
	}
	verified, err := signer.VerifyStoredRelease(signed, origin, ownerKeys, prior)
	if err != nil {
		w.GitLock.Unlock()
		return AutoReleaseOutcome{Status: AutoReleaseFailed, Err: fmt.Sprintf("delegated release failed verification: %v", err)}
	}

	// Determine if Knowledge needs pushing outside the lock.
	var pushCommit string
	for _, sr := range read {
		if sr.ID.Kind == "knowledge" && sr.Err == nil && sr.Info.URL != "" && sr.Info.Ahead != nil && *sr.Info.Ahead > 0 {
			for _, src := range manifest.Sources {
				if src.ID.Kind == "knowledge" {
					pushCommit = src.Commit
				}
			}
		}
	}
	w.GitLock.Unlock()

	// Step 2: Push exact pinned commit outside lock (never HEAD).
	if pushCommit != "" {
		repo, rerr := w.Repo(s.Sources.Knowledge)
		if rerr != nil {
			return AutoReleaseOutcome{Status: AutoReleaseFailed, Err: rerr.Error()}
		}
		if perr := repo.PushCommit(pushCommit); perr != nil {
			return AutoReleaseOutcome{Status: AutoReleaseFailed, Err: perr.Error()}
		}
	}

	// Step 3: Re-verify under GitLock that delegation is still active and no release intervened.
	w.GitLock.Lock()
	if !w.Delegation.IsActive(nowUnix()) {
		w.GitLock.Unlock()
		return AutoReleaseOutcome{Status: AutoReleaseNotDelegated}
	}
	afterNums := w.Releases.Numbers()
	var afterPrev uint64
	if len(afterNums) > 0 {
		afterPrev = afterNums[len(afterNums)-1]
	}
	if afterPrev != prevNum {
		w.GitLock.Unlock()
		return AutoReleaseOutcome{Status: AutoReleaseFailed, Err: "another update was stored concurrently"}
	}
	if serr := w.Releases.Save(verified); serr != nil {
		w.GitLock.Unlock()
		return AutoReleaseOutcome{Status: AutoReleaseFailed, Err: serr.Error()}
	}
	w.GitLock.Unlock()

	s.Invalidate()
	ReloadGateway(ctx, s)
	return AutoReleaseOutcome{Status: AutoReleaseReleased, Number: nextNum}
}

// ---------------------------------------------------------------- Pairing & Machine APIs

// HandleAPIPair handles `POST /api/pair` exchanging a one-time pairing code for
// a machine client token and the hub's enrolled owner passkeys.
func (s *State) HandleAPIPair(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	var req catalog.PairRequest
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		if errors.Is(err, ErrBodyTooLarge) {
			writePlain(w, http.StatusRequestEntityTooLarge, "Request body too large.\n")
			return
		}
		writePlain(w, http.StatusBadRequest, "Invalid pairing request.\n")
		return
	}
	hubOrigin := s.Writer.CurrentOrigin()
	if req.Hub != "" && strings.TrimRight(req.Hub, "/") != hubOrigin {
		writePlain(w, http.StatusBadRequest, fmt.Sprintf("This hub's address is %s; pair using that.\n", hubOrigin))
		return
	}
	outcome, err := RedeemPairingCode(s.Writer.StateDir, req.Code)
	if err != nil {
		writePlain(w, http.StatusBadRequest, err.Error()+"\n")
		return
	}
	switch outcome {
	case signer.PairingPaired:
	case signer.PairingWrong:
		writePlain(w, http.StatusForbidden, "That pairing code is wrong, has expired or was already used. Make a new one on the hub's Machines page.\n")
		return
	case signer.PairingTooMany:
		writePlain(w, http.StatusTooManyRequests, "Too many wrong codes. Wait a minute and try again.\n")
		return
	}
	replaces := ""
	if req.Replaces != nil {
		replaces = *req.Replaces
	}
	paired, err := s.Writer.Clients.Pair(req.Machine, req.User, replaces)
	if err != nil {
		writePlain(w, http.StatusBadRequest, err.Error()+"\n")
		return
	}
	ForgetUnpairedGateway(s)
	s.UIEvents.Bump()

	ownerKeys := make([]catalog.OwnerKey, 0)
	if sig := s.Writer.CurrentSigner(); sig != nil {
		for _, k := range sig.OwnerKeys() {
			ownerKeys = append(ownerKeys, catalog.OwnerKey{
				CredentialID: k.CredentialID,
				Name:         k.Name,
				Alg:          k.Alg,
				PublicKey:    k.PublicKey,
			})
		}
	}
	var latestNum *uint64
	if latest := s.Writer.Releases.Latest(); latest != nil {
		n := latest.Number
		latestNum = &n
	}
	machineName := paired.Machine
	resp := catalog.PairResponse{
		ClientID:      paired.ID,
		Token:         paired.Token,
		Hub:           hubOrigin,
		OwnerKeys:     ownerKeys,
		Machine:       &machineName,
		LatestRelease: latestNum,
	}
	writeJSONNoCompress(w, http.StatusOK, resp)
}

// HandleAPIRelease serves `GET /api/release[?applied=<N|none>]` for paired machines.
func (s *State) HandleAPIRelease(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	client, ok := s.Writer.Clients.Authenticate(r.Header)
	if !ok {
		writePlain(w, http.StatusUnauthorized, "Unknown client token.\n")
		return
	}
	_, recErr := s.Writer.Clients.Record(client.ID, nil, ClientBuildOf(r.Header))
	ignoreErr(recErr)

	if latest := s.Writer.Releases.Latest(); latest != nil {
		w.Header().Set(LatestHeader, strconv.FormatUint(latest.Number, 10))
	}
	if s.Gateway != nil {
		if held, hok := s.Gateway.Tokens.Held(client.ID); hok {
			w.Header().Set(GatewayHeader, held.Header())
		}
	}

	applied := ParseApplied(r.URL.Query().Get("applied"))
	rel := s.Writer.Releases.ForMachine(applied)
	if rel == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, rel)
}

// HandleAPIReport handles `POST /api/report` from paired machines.
func (s *State) HandleAPIReport(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	client, ok := s.Writer.Clients.Authenticate(r.Header)
	if !ok {
		writePlain(w, http.StatusUnauthorized, "Unknown client token.\n")
		return
	}
	var report catalog.Report
	if err := decodeBoundedJSON(r, DefaultMaxJSONBody, &report); err != nil {
		if errors.Is(err, ErrBodyTooLarge) {
			writePlain(w, http.StatusRequestEntityTooLarge, "Report is too large.\n")
			return
		}
		writePlain(w, http.StatusBadRequest, "Invalid report JSON.\n")
		return
	}
	if !s.Writer.Settings().Cookies || s.Cookies == nil {
		report.CookieDomainsDiscovered = nil
	} else {
		hubHost := s.Cookies.HubHost()
		idx, ierr := s.Cookies.Index()
		if ierr != nil {
			report.CookieDomainsDiscovered = nil
		} else {
			var revokedRules []string
			for _, rule := range idx.Policy.Rules {
				if rule.Verdict == cookies.VerdictRevoke {
					revokedRules = append(revokedRules, rule.Pattern)
				}
			}
			isBlocked := func(raw string) bool {
				trimmed := strings.TrimSpace(raw)
				norm, nerr := cookies.NormalizeDomain(trimmed)
				if nerr != nil {
					norm = strings.ToLower(trimmed)
				}
				if hubHost != "" && (cookies.RuleMatches(hubHost, norm) || cookies.RuleMatches(hubHost, trimmed)) {
					return true
				}
				for _, pat := range revokedRules {
					if cookies.RuleMatches(pat, norm) || cookies.RuleMatches(pat, trimmed) {
						return true
					}
				}
				return false
			}
			filtered := report.CookieDomainsDiscovered[:0]
			for _, d := range report.CookieDomainsDiscovered {
				if !isBlocked(d.Domain) {
					filtered = append(filtered, d)
				}
			}
			sanitized := cookies.SanitizeDiscoveredCookieDomains(filtered)
			final := sanitized[:0]
			for _, d := range sanitized {
				if !isBlocked(d.Domain) {
					final = append(final, d)
				}
			}
			report.CookieDomainsDiscovered = final
		}
	}

	news, err := s.Writer.Clients.Record(client.ID, &report, ClientBuildOf(r.Header))
	if err != nil {
		writePlain(w, http.StatusBadRequest, err.Error()+"\n")
		return
	}
	if news {
		s.UIEvents.Bump()
	}
	w.WriteHeader(http.StatusNoContent)
}

// HandleAPIEvents serves `GET /api/events` SSE wake stream for paired machines.
func (s *State) HandleAPIEvents(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil || s.Writer.Wake == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	webauth.MarkNoCompress(w)
	s.Writer.Wake.ServeHTTPStream(w, r, webauth.WakeStreamDeps{
		Authenticate: func(h http.Header) (string, bool) {
			cl, ok := s.Writer.Clients.Authenticate(h)
			if !ok {
				return "", false
			}
			return cl.ID, true
		},
		Knows: func(clientID string) bool {
			return s.Writer.Clients.Knows(clientID)
		},
		LatestRelease: func() (uint64, bool) {
			latest := s.Writer.Releases.Latest()
			if latest == nil {
				return 0, false
			}
			return latest.Number, true
		},
	})
}

// ---------------------------------------------------------------- Admin Machine & Pairing APIs

// HandleAdminMachinesList serves `GET /api/admin/machines`.
func (s *State) HandleAdminMachinesList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	clients := s.Writer.Clients.List()
	var latestRelease *uint64
	if nums := s.Writer.Releases.Numbers(); len(nums) > 0 {
		n := nums[len(nums)-1]
		latestRelease = &n
	}
	var names []string
	for _, n := range s.KnownMachines() {
		if !strings.EqualFold(n, s.HubName) {
			names = append(names, n)
		}
	}
	for _, cl := range clients {
		if strings.EqualFold(cl.Machine, s.HubName) {
			continue
		}
		found := false
		for _, n := range names {
			if strings.EqualFold(n, cl.Machine) {
				found = true
				break
			}
		}
		if !found {
			names = append(names, cl.Machine)
		}
	}
	toSummary := func(machine string, isHub bool) catalog.MachineSummary {
		var cs []catalog.ClientSummary
		for _, cl := range clients {
			if !strings.EqualFold(cl.Machine, machine) {
				continue
			}
			var rel *uint64
			var probs []string
			if cl.Report != nil {
				rel = cl.Report.Release
				probs = cl.Report.Problems
			}
			if probs == nil {
				probs = []string{}
			}
			cs = append(cs, catalog.ClientSummary{
				ID:       cl.ID,
				User:     cl.User,
				Paired:   cl.Paired,
				LastSeen: cl.LastSeen,
				Release:  rel,
				Problems: probs,
			})
		}
		if cs == nil {
			cs = []catalog.ClientSummary{}
		}
		return catalog.MachineSummary{Name: machine, Hub: isHub, Clients: cs}
	}
	machines := make([]catalog.MachineSummary, 0, 1+len(names))
	machines = append(machines, toSummary(s.HubName, true))
	for _, n := range names {
		machines = append(machines, toSummary(n, false))
	}
	writeJSON(w, http.StatusOK, catalog.MachinesListResponse{
		Hub:           s.HubName,
		Origin:        s.Writer.CurrentOrigin(),
		LatestRelease: latestRelease,
		Machines:      machines,
	})
}

// HandleAdminPairCode serves `POST /api/admin/pair-code`.
func (s *State) HandleAdminPairCode(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	tok, err := IssuePairingCode(s.Writer.StateDir, PairingTTL)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	code := tok.Expose()
	origin := s.Writer.CurrentOrigin()
	cmd := fmt.Sprintf("mxtp pair %s %s", origin, code)
	if HasBuilds(s.Writer.StateDir) {
		cmd = InstallCommand(origin, code)
	}
	writeJSONNoCompress(w, http.StatusOK, catalog.PairCodeResponse{
		Origin:     origin,
		Code:       code,
		Command:    cmd,
		TTLSeconds: uint64(PairingTTL.Seconds()),
	})
}

// HandleAdminAddMachine serves `POST /api/admin/machines`.
func (s *State) HandleAdminAddMachine(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	var req catalog.AddMachineRequest
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid machine request.")
		return
	}
	trimmed := strings.TrimSpace(req.Name)
	if strings.EqualFold(trimmed, s.HubName) {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("%s is already this hub.", trimmed))
		return
	}
	name, err := s.Writer.Machines.Add(trimmed)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusCreated, catalog.AddMachineRequest{Name: name})
}

// HandleAdminRemoveMachine serves `DELETE /api/admin/machines/{target}`.
func (s *State) HandleAdminRemoveMachine(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	target := strings.TrimSpace(r.PathValue("target"))
	if target == "" {
		writeJSONError(w, http.StatusBadRequest, "Give a machine name or client id.")
		return
	}
	for _, cl := range s.Writer.Clients.List() {
		if cl.ID == target {
			if err := s.Writer.Clients.Remove(target); err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			ForgetUnpairedGateway(s)
			ForgetUnpairedBoard(s)
			s.UIEvents.Bump()
			writeJSON(w, http.StatusOK, catalog.RemoveMachineResponse{
				RemovedMachine: false,
				RemovedClients: 1,
			})
			return
		}
	}
	if strings.EqualFold(target, s.HubName) {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("%s is this hub; unpair a specific client id if needed.", target))
		return
	}
	removedMachine, err := s.Writer.Machines.Remove(target)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	removedClients, err := s.Writer.Clients.RemoveMachine(target)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	ForgetUnpairedGateway(s)
	ForgetUnpairedBoard(s)
	if !removedMachine && removedClients == 0 {
		writePlain(w, http.StatusNotFound, fmt.Sprintf("No machine or paired client named %q.\n", target))
		return
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, catalog.RemoveMachineResponse{
		RemovedMachine: removedMachine,
		RemovedClients: removedClients,
	})
}

// ---------------------------------------------------------------- Delegation & Owner Send Endpoints

// HandleDelegationStatus serves `GET /delegation/status`.
func (s *State) HandleDelegationStatus(w http.ResponseWriter, _ *http.Request) {
	if s.Writer == nil || s.Writer.Delegation == nil {
		writeJSON(w, http.StatusOK, signer.DelegationStatus{})
		return
	}
	writeJSON(w, http.StatusOK, s.Writer.Delegation.Status(nowUnix()))
}

// HandleDelegationStart serves `POST /delegation/start` (requires owner session + CSRF).
func (s *State) HandleDelegationStart(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writeJSONError(w, http.StatusNotFound, "This hub is read-only.")
		return
	}
	if !s.Writer.Authorised(r.Header, csrfHeader(r.Header)) {
		writeJSONError(w, http.StatusForbidden, "Your session ended. Sign in again; nothing changed.")
		return
	}
	sessID, ok := s.Writer.SessionID(r.Header)
	if !ok {
		writeJSONError(w, http.StatusForbidden, "Sign in with a passkey first.")
		return
	}
	ceremonyID, challenge, expiresAt, err := s.Writer.Delegation.StartCeremony(s.Writer.CurrentOrigin(), sessID, nowUnix(), nil)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSONNoCompress(w, http.StatusOK, map[string]any{
		"flow":       ceremonyID,
		"challenge":  signer.B64URL(challenge[:]),
		"expires_at": expiresAt,
	})
}

type delegationFinishReq struct {
	Flow       string            `json:"flow"`
	Credential mcrypto.Assertion `json:"credential"`
}

// HandleDelegationFinish serves `POST /delegation/finish`.
func (s *State) HandleDelegationFinish(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writeJSONError(w, http.StatusNotFound, "This hub is read-only.")
		return
	}
	if !s.Writer.Authorised(r.Header, csrfHeader(r.Header)) {
		writeJSONError(w, http.StatusForbidden, "Your session ended. Sign in again; nothing changed.")
		return
	}
	sessID, ok := s.Writer.SessionID(r.Header)
	if !ok {
		writeJSONError(w, http.StatusForbidden, "Sign in with a passkey first.")
		return
	}
	var req delegationFinishReq
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid delegation completion payload.")
		return
	}
	res, err := s.Writer.Delegation.FinishCeremony(
		req.Flow,
		sessID,
		req.Credential,
		s.Writer.CurrentOrigin(),
		s.Writer.CurrentSigner(),
		nowUnix(),
		true,
	)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.UIEvents.Bump()
	NudgeSync(s)
	writeJSON(w, http.StatusOK, map[string]any{
		"active":       res.Activated,
		"expires_at":   res.ExpiresAt,
		"post_quantum": s.Writer.Delegation.Status(nowUnix()).PostQuantum,
	})
}

// HandleDelegationRevoke serves `POST /delegation/revoke` and `POST /settings/sync/pause`.
func (s *State) HandleDelegationRevoke(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writeJSONError(w, http.StatusNotFound, "This hub is read-only.")
		return
	}
	if !s.Writer.Authorised(r.Header, csrfHeader(r.Header)) {
		writeJSONError(w, http.StatusForbidden, "Your session ended. Sign in again; nothing changed.")
		return
	}
	if err := s.Writer.Delegation.Pause(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, map[string]any{"paused": true, "active": false})
}

// HandleSendStart serves `POST /send/start` (builds a manifest and returns its WebAuthn challenge).
func (s *State) HandleSendStart(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writeJSONError(w, http.StatusNotFound, "This hub is read-only.")
		return
	}
	if !s.Writer.Authorised(r.Header, csrfHeader(r.Header)) {
		writeJSONError(w, http.StatusForbidden, "Your session ended. Sign in again; nothing changed.")
		return
	}
	sessID, ok := s.Writer.SessionID(r.Header)
	if !ok {
		writeJSONError(w, http.StatusForbidden, "Sign in with a passkey first.")
		return
	}
	s.Writer.GitLock.Lock()
	nums := s.Writer.Releases.Numbers()
	var nextNum uint64 = 1
	if len(nums) > 0 {
		nextNum = nums[len(nums)-1] + 1
	}
	read := ReadSourceRepos(s.Sources, s.Writer.Repo)
	if kerr := checkKnowledgeMCPKeys(read); kerr != nil {
		s.Writer.GitLock.Unlock()
		writeJSONError(w, http.StatusBadRequest, kerr.Error())
		return
	}
	manifest, skipped, err := BuildManifestFrom(read, s.Sources, s.Writer.Repo, nextNum, s.Writer.CurrentOrigin(), s.Writer.CurrentSigner().OwnerKeys(), nowUnix())
	s.Writer.GitLock.Unlock()
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if rev := s.Writer.Delegation.RevokedBefore(); rev != nil {
		v := *rev
		manifest.DelegationsNotBefore = &v
	}
	distDir := filepath.Join(s.Writer.StateDir, "dist")
	if builds := ClientBuilds(distDir); len(builds) > 0 {
		manifest.ClientBuilds = builds
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Failed to encode manifest.")
		return
	}
	id, err := randomHex(16)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.Writer.pendingMu.Lock()
	s.Writer.pending[id] = &PendingRelease{
		ID:            id,
		Number:        nextNum,
		ManifestBytes: manifestBytes,
		Manifest:      manifest,
		Session:       sessID,
		ExpiresAt:     webauth.Now().Add(10 * time.Minute),
	}
	s.Writer.pendingMu.Unlock()

	digest := sha256.Sum256(manifestBytes)
	writeJSONNoCompress(w, http.StatusOK, map[string]any{
		"id":        id,
		"number":    nextNum,
		"challenge": signer.B64URL(digest[:]),
		"skipped":   skipped,
	})
}

type sendFinishReq struct {
	ID        string            `json:"id"`
	Signature mcrypto.Assertion `json:"signature"`
}

// HandleSendFinish serves `POST /send/finish`, verifying the owner's passkey
// assertion over the exact built manifest bytes and storing the VerifiedRelease.
func (s *State) HandleSendFinish(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writeJSONError(w, http.StatusNotFound, "This hub is read-only.")
		return
	}
	if !s.Writer.Authorised(r.Header, csrfHeader(r.Header)) {
		writeJSONError(w, http.StatusForbidden, "Your session ended. Sign in again; nothing changed.")
		return
	}
	sessID, ok := s.Writer.SessionID(r.Header)
	if !ok {
		writeJSONError(w, http.StatusForbidden, "Sign in with a passkey first.")
		return
	}
	var req sendFinishReq
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid send completion payload.")
		return
	}
	s.Writer.pendingMu.Lock()
	pending, exists := s.Writer.pending[req.ID]
	if exists {
		delete(s.Writer.pending, req.ID)
	}
	s.Writer.pendingMu.Unlock()
	if !exists || webauth.Now().After(pending.ExpiresAt) || !webauth.SameSecret(pending.Session, sessID) {
		writeJSONError(w, http.StatusBadRequest, "Pending update expired or not found.")
		return
	}
	sigCopy := req.Signature
	signed := mcrypto.SignedRelease{
		Number:    pending.Number,
		Manifest:  base64.StdEncoding.EncodeToString(pending.ManifestBytes),
		Signature: &sigCopy,
	}
	verified, err := signer.VerifyRelease(signed, s.Writer.CurrentSigner().OwnerKeys(), s.Writer.CurrentOrigin(), s.Writer.RPID())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("Signature verification failed: %v", err))
		return
	}

	// Check mcp.toml secrets and whether the pinned Knowledge commit needs pushing under GitLock.
	var (
		pushRepo   *git.Repo
		pushInfo   git.RemoteInfo
		pushCommit string
	)
	s.Writer.GitLock.Lock()
	if _, already := s.Writer.Releases.Get(verified.Number()); already {
		s.Writer.GitLock.Unlock()
		writeJSONError(w, http.StatusConflict, "Another update was sent first. Send again.")
		return
	}
	for _, src := range verified.Manifest().Sources {
		if src.ID.Kind != "knowledge" {
			continue
		}
		repo, rerr := s.Writer.Repo(s.Sources.Knowledge)
		if rerr != nil {
			s.Writer.GitLock.Unlock()
			writeJSONError(w, http.StatusBadRequest, keysUnreadableErr(rerr).Error())
			return
		}
		info, ierr := repo.RemoteInfo()
		if ierr != nil {
			s.Writer.GitLock.Unlock()
			writeJSONError(w, http.StatusBadRequest, keysUnreadableErr(ierr).Error())
			return
		}
		if src.Remote != nil && *src.Remote != "" {
			alreadyPushed, okPushed, perr := repo.IsPushedWith(&info, src.Commit)
			if perr != nil {
				s.Writer.GitLock.Unlock()
				writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("Knowledge couldn't be pushed, so nothing was sent: %v", perr))
				return
			}
			if !okPushed || !alreadyPushed {
				if kerr := checkMCPKeys(repo, &info, src.Commit); kerr != nil {
					s.Writer.GitLock.Unlock()
					writeJSONError(w, http.StatusBadRequest, kerr.Error())
					return
				}
				pushRepo = repo
				pushInfo = info
				pushCommit = src.Commit
			}
		} else {
			if kerr := checkMCPKeys(repo, &info, src.Commit); kerr != nil {
				s.Writer.GitLock.Unlock()
				writeJSONError(w, http.StatusBadRequest, kerr.Error())
				return
			}
		}
		break
	}
	s.Writer.GitLock.Unlock()

	// Push the pinned Knowledge commit outside GitLock before storing the release.
	if pushCommit != "" {
		if perr := pushRepo.PushCommitWith(&pushInfo, pushCommit); perr != nil {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("Knowledge couldn't be pushed, so nothing was sent: %v", perr))
			return
		}
	}

	s.Writer.GitLock.Lock()
	if _, already := s.Writer.Releases.Get(verified.Number()); already {
		s.Writer.GitLock.Unlock()
		writeJSONError(w, http.StatusConflict, "Another update was sent first. Send again.")
		return
	}
	saveErr := s.Writer.Releases.Save(verified)
	s.Writer.GitLock.Unlock()
	if saveErr != nil {
		writeJSONError(w, http.StatusConflict, saveErr.Error())
		return
	}
	s.Invalidate()
	ReloadGateway(r.Context(), s)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"number": pending.Number,
	})
}

// HandleAPIPending serves `GET /api/pending` returning basic unsent release summary.
func (s *State) HandleAPIPending(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writeJSONError(w, http.StatusNotFound, "This hub is read-only.")
		return
	}
	_, hasSession := s.Writer.Auth.Session(r.Header)
	_, hasCLI := s.Writer.Tokens.Check(r.Header)
	if !hasSession && !hasCLI {
		writeJSONError(w, http.StatusUnauthorized, "Sign in with a passkey or CLI token.")
		return
	}
	var latestNum *uint64
	if latest := s.Writer.Releases.Latest(); latest != nil {
		n := latest.Number
		latestNum = &n
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"latest_release": latestNum,
		"delegation":     s.Writer.Delegation.Status(nowUnix()),
	})
}

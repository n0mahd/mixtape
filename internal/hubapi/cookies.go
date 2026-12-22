package hubapi

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/keystore"
	"github.com/n0mahd/mixtape/internal/webauth"
)

const (
	cookieVaultMaxEntryBytes = 4 << 20
)

// Compile-time check that *CookieHub implements cookies.CookieStore.
var _ cookies.CookieStore = (*CookieHub)(nil)

func zeroCookieVaultEntries(entries []mcrypto.CookieVaultEntry) {
	for i := range entries {
		if entries[i].Value != nil {
			entries[i].Value.Zero()
		}
	}
}

func sameSealedBundle(a, b *mcrypto.SecretBytes) bool {
	if a == nil || b == nil {
		return false
	}
	ab, bb := a.Bytes(), b.Bytes()
	return len(ab) == len(bb) && subtle.ConstantTimeCompare(ab, bb) == 1
}

// CookieHub implements cookies.CookieStore with metadata persisted in
// `<stateDir>/cookies/index.json` (mode 0600, never holding cookie values) and
// raw cookie values quarantined inside an age-encrypted keystore.Vault under
// `<stateDir>/cookies/vault/`.
type CookieHub struct {
	mu             sync.Mutex
	indexFile      *webauth.JSONFile
	index          cookies.CookieIndex
	vault          *keystore.Vault
	hubHost        string
	hardBlockHosts []string
	hardBlockNames []string
	uiEvents       *webauth.UIEvents
}

// OpenCookieHub opens the hub's cookie metadata index and encrypted cookie vault.
func OpenCookieHub(stateDir, hubOrigin string, uiEvents *webauth.UIEvents) (*CookieHub, error) {
	ks, err := keystore.OpenOrInit(stateDir)
	if err != nil {
		return nil, err
	}
	cookieDir := filepath.Join(stateDir, "cookies")
	vault, err := ks.Vault(filepath.Join(cookieDir, "vault"), cookieVaultMaxEntryBytes)
	if err != nil {
		return nil, err
	}
	indexFile := webauth.NewJSONFile(filepath.Join(cookieDir, "index.json"))
	idx := cookies.NewCookieIndex()
	if !indexFile.LoadOptional(&idx) {
		idx = cookies.NewCookieIndex()
	}
	if idx.Machines == nil {
		idx.Machines = map[string]cookies.MachineState{}
	}
	if idx.Domains == nil {
		idx.Domains = map[string]cookies.DomainEntry{}
	}
	if idx.Seen == nil {
		idx.Seen = map[string]cookies.Seen{}
	}

	hubHost := hostFromOrigin(hubOrigin)
	hardHosts := make([]string, 0, 1)
	if hubHost != "" {
		hardHosts = append(hardHosts, hubHost)
	}
	hardNames := []string{webauth.CookieName}

	return &CookieHub{
		indexFile:      indexFile,
		index:          idx,
		vault:          vault,
		hubHost:        hubHost,
		hardBlockHosts: hardHosts,
		hardBlockNames: hardNames,
		uiEvents:       uiEvents,
	}, nil
}

func hostFromOrigin(origin string) string {
	u, err := url.Parse(strings.TrimSpace(origin))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func domainVaultKey(domain string) string {
	return mcrypto.CookieVaultEntryName(strings.ToLower(domain))
}

func (h *CookieHub) saveIndexLocked() error {
	return h.indexFile.Save(h.index)
}

func (h *CookieHub) bumpUI() {
	if h.uiEvents != nil {
		h.uiEvents.Bump()
	}
}

// Index returns a deep-enough copy of the metadata index (never holds values).
func (h *CookieHub) Index() (cookies.CookieIndex, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return cloneCookieIndex(h.index), nil
}

func cloneCookieIndex(src cookies.CookieIndex) cookies.CookieIndex {
	dst := src
	dst.Policy.Rules = append([]cookies.Rule(nil), src.Policy.Rules...)
	dst.Policy.Revoked = append([]cookies.CookieKey(nil), src.Policy.Revoked...)
	dst.Tombstones = append([]cookies.Stone(nil), src.Tombstones...)
	dst.Machines = make(map[string]cookies.MachineState, len(src.Machines))
	for k, v := range src.Machines {
		v.Browsers = append([]cookies.Browser(nil), v.Browsers...)
		dst.Machines[k] = v
	}
	dst.Domains = make(map[string]cookies.DomainEntry, len(src.Domains))
	for k, v := range src.Domains {
		v.Cookies = append([]cookies.CookieMeta(nil), v.Cookies...)
		dst.Domains[k] = v
	}
	dst.Seen = make(map[string]cookies.Seen, len(src.Seen))
	for k, v := range src.Seen {
		dst.Seen[k] = v
	}
	return dst
}

// HubHost returns the hub's own host, which is always hard-blocked from cookie sync.
func (h *CookieHub) HubHost() string {
	return h.hubHost
}

// HardBlockHosts returns all hard-blocked hosts.
func (h *CookieHub) HardBlockHosts() []string {
	return append([]string(nil), h.hardBlockHosts...)
}

// PolicyAnswer returns the client's current policy answer.
func (h *CookieHub) PolicyAnswer(client string, enabled bool) (cookies.PolicyAnswer, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.index.PolicyAnswer(client, enabled, h.hardBlockHosts, h.hardBlockNames), nil
}

// Keep adds an allow/keep rule for domain (or a single cookie).
func (h *CookieHub) Keep(domain string, cookie *cookies.CookieTarget) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.index.ApplyKeep(domain, cookie, h.hardBlockHosts); err != nil {
		return err
	}
	if err := h.saveIndexLocked(); err != nil {
		return err
	}
	h.bumpUI()
	return nil
}

func (h *CookieHub) purgeLocked(now int64, domain string) error {
	if _, err := h.vault.Delete(domainVaultKey(domain)); err != nil {
		return err
	}
	delete(h.index.Domains, domain)
	h.index.PushTombstone(now, cookies.NewTombstoneDomain(domain))
	return nil
}

func (h *CookieHub) purgeWhereLocked(now int64, match func(string, cookies.DomainEntry) bool) (int, error) {
	var gone []string
	for d, e := range h.index.Domains {
		if match(d, e) {
			gone = append(gone, d)
		}
	}
	sort.Strings(gone)
	for _, d := range gone {
		if err := h.purgeLocked(now, d); err != nil {
			return 0, err
		}
	}
	return len(gone), nil
}

// Revoke revokes a domain or specific cookie, deleting matching encrypted vault
// entries and emitting per-domain or per-cookie tombstones so sinks remove them.
func (h *CookieHub) Revoke(domain string, cookie *cookies.CookieTarget) error {
	raw, err := cookies.NormalizeSiteInput(domain)
	if err != nil {
		return err
	}
	norm := raw
	if cookie == nil {
		norm = cookies.StripWWW(raw)
	}
	h.mu.Lock()
	defer h.mu.Unlock()

	now := time.Now().Unix()
	h.index.BumpGeneration()
	h.index.BumpPolicy()

	if cookie == nil {
		if raw != norm {
			filtered := h.index.Policy.Rules[:0]
			for _, r := range h.index.Policy.Rules {
				rn, rerr := cookies.NormalizeDomain(strings.TrimPrefix(r.Pattern, "*."))
				if rerr == nil && rn == raw {
					continue
				}
				filtered = append(filtered, r)
			}
			h.index.Policy.Rules = filtered
		}
		h.index.SetRule(norm, cookies.VerdictRevoke)
		if _, perr := h.purgeWhereLocked(now, func(d string, _ cookies.DomainEntry) bool {
			return cookies.RuleMatches(norm, d)
		}); perr != nil {
			return perr
		}
		h.index.MarkReviewed(norm)
	} else {
		key := cookies.CookieKey{Domain: norm, Name: cookie.Name, Path: cookie.Path}
		if !slices.Contains(h.index.Policy.Revoked, key) {
			h.index.Policy.Revoked = append(h.index.Policy.Revoked, key)
			slices.SortFunc(h.index.Policy.Revoked, cookies.CookieKey.Compare)
		}
		if entry, exists := h.index.Domains[norm]; exists {
			kept := entry.Cookies[:0]
			for _, c := range entry.Cookies {
				if c.CookieKey != key {
					kept = append(kept, c)
				}
			}
			if len(kept) == 0 {
				if perr := h.purgeLocked(now, norm); perr != nil {
					return perr
				}
			} else {
				entry.Cookies = kept
				entry.Generation = h.index.Generation
				entry.Updated = now
				h.index.Domains[norm] = entry
				h.pruneVaultEntryLocked(norm, key)
			}
		}
		h.index.PushTombstone(now, cookies.NewTombstoneCookie(key))
	}
	h.index.PruneSeenForPolicy(h.hardBlockHosts)
	h.index.PruneTombstones(now)
	if err := h.saveIndexLocked(); err != nil {
		return err
	}
	h.bumpUI()
	return nil
}

func (h *CookieHub) pruneVaultEntryLocked(domain string, remove cookies.CookieKey) {
	vkey := domainVaultKey(domain)
	sec, ok, err := h.vault.Get(vkey)
	if err != nil || !ok || sec == nil {
		return
	}
	defer sec.Zero()
	entries, derr := mcrypto.DecodeCookieVault(domain, sec.Bytes())
	if derr != nil {
		return
	}
	defer zeroCookieVaultEntries(entries)
	kept := make([]mcrypto.CookieVaultEntry, 0, len(entries))
	for _, e := range entries {
		if e.Name == remove.Name && e.Path == remove.Path {
			continue
		}
		kept = append(kept, e)
	}
	if len(kept) == 0 {
		_, delErr := h.vault.Delete(vkey)
		ignoreErr(delErr)
		return
	}
	sb, eerr := mcrypto.EncodeCookieVault(domain, kept)
	if eerr != nil {
		return
	}
	defer sb.Zero()
	ignoreErr(h.vault.Put(vkey, sb))
}

// Remove removes a domain from policy and vault, purging any stored domains
// that are no longer kept.
func (h *CookieHub) Remove(domain string) (bool, error) {
	exact, err := cookies.NormalizeSiteInput(domain)
	if err != nil {
		return false, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()

	has := func(d string) bool {
		for _, r := range h.index.Policy.Rules {
			if r.Pattern == d {
				return true
			}
		}
		for _, k := range h.index.Policy.Revoked {
			if k.Domain == d {
				return true
			}
		}
		_, ok := h.index.Domains[d]
		return ok
	}

	target := exact
	if !has(exact) {
		stripped := cookies.StripWWW(exact)
		if !has(stripped) {
			return false, nil
		}
		target = stripped
	}

	now := time.Now().Unix()
	rules := h.index.Policy.Rules[:0]
	for _, r := range h.index.Policy.Rules {
		if r.Pattern != target {
			rules = append(rules, r)
		}
	}
	h.index.Policy.Rules = rules

	revoked := h.index.Policy.Revoked[:0]
	for _, k := range h.index.Policy.Revoked {
		if k.Domain != target {
			revoked = append(revoked, k)
		}
	}
	h.index.Policy.Revoked = revoked

	h.index.MarkReviewed(target)
	h.index.BumpGeneration()
	h.index.BumpPolicy()

	policySnapshot := h.index.Policy
	if _, perr := h.purgeWhereLocked(now, func(d string, _ cookies.DomainEntry) bool {
		return cookies.RuleMatches(target, d) && policySnapshot.DomainStatus(d, h.hardBlockHosts) != cookies.StatusKept
	}); perr != nil {
		return false, perr
	}
	h.index.PruneSeenForPolicy(h.hardBlockHosts)
	h.index.PruneTombstones(now)
	if err := h.saveIndexLocked(); err != nil {
		return false, err
	}
	h.bumpUI()
	return true, nil
}

// RevokeAll empties the vault, turns every rule into a revoking rule, resets
// policy mode to allowlist, and emits a global wipe tombstone.
func (h *CookieHub) RevokeAll() (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now().Unix()
	h.index.BumpGeneration()
	h.index.BumpPolicy()
	if _, err := h.vault.Clear(); err != nil {
		return 0, err
	}
	count := len(h.index.Domains)
	h.index.Domains = map[string]cookies.DomainEntry{}
	h.index.PushTombstone(now, cookies.NewTombstoneAll())
	h.index.Policy.Mode = cookies.ModeAllowlist
	for i := range h.index.Policy.Rules {
		h.index.Policy.Rules[i].Verdict = cookies.VerdictRevoke
	}
	h.index.PruneSeenForPolicy(h.hardBlockHosts)
	h.index.PruneTombstones(now)
	if err := h.saveIndexLocked(); err != nil {
		return 0, err
	}
	h.bumpUI()
	return count, nil
}

// SetRole sets a client's cookie sync role (off/source/sink/both) and preferred
// browser, purging stored domains sourced from that client when !role.Sources().
func (h *CookieHub) SetRole(client string, role cookies.Role, browser *cookies.Browser) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now().Unix()
	st := h.index.Machines[client]
	st.Role = role
	if browser != nil {
		b := *browser
		st.Browser = &b
	} else {
		st.Browser = nil
	}
	if !role.Sinks() {
		st.Sink = nil
	}
	h.index.Machines[client] = st
	h.index.BumpGeneration()
	h.index.BumpPolicy()
	if !role.Sources() {
		if _, perr := h.purgeWhereLocked(now, func(_ string, e cookies.DomainEntry) bool {
			return e.Source == client
		}); perr != nil {
			return perr
		}
	}
	h.index.PruneTombstones(now)
	if err := h.saveIndexLocked(); err != nil {
		return err
	}
	h.bumpUI()
	return nil
}

// SetMode changes the cookie policy mode (allowlist vs blocklist). Moving to
// allowlist purges any stored domains that are no longer kept.
func (h *CookieHub) SetMode(mode cookies.Mode) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now().Unix()
	h.index.Policy.Mode = mode
	h.index.BumpGeneration()
	h.index.BumpPolicy()
	if mode == cookies.ModeAllowlist {
		policySnapshot := h.index.Policy
		if _, perr := h.purgeWhereLocked(now, func(d string, _ cookies.DomainEntry) bool {
			return policySnapshot.DomainStatus(d, h.hardBlockHosts) != cookies.StatusKept
		}); perr != nil {
			return perr
		}
		h.index.PruneSeenForPolicy(h.hardBlockHosts)
	}
	h.index.PruneTombstones(now)
	if err := h.saveIndexLocked(); err != nil {
		return err
	}
	h.bumpUI()
	return nil
}

// On enables cookie sync policy tracking.
func (h *CookieHub) On() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.index.ApplyOn(h.hardBlockHosts)
	if err := h.saveIndexLocked(); err != nil {
		return err
	}
	h.bumpUI()
	return nil
}

// Off disables cookie sync, emptying the encrypted vault and stored domains,
// resetting every machine's role to off and clearing sink status while
// preserving the owner's Keep/Revoke policy rules.
func (h *CookieHub) Off() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now().Unix()
	h.index.BumpGeneration()
	h.index.BumpPolicy()
	if _, err := h.vault.Clear(); err != nil {
		return err
	}
	h.index.Domains = map[string]cookies.DomainEntry{}
	h.index.PushTombstone(now, cookies.NewTombstoneAll())
	for k, m := range h.index.Machines {
		m.Role = cookies.RoleOff
		m.Sink = nil
		h.index.Machines[k] = m
	}
	h.index.PruneSeenForPolicy(h.hardBlockHosts)
	h.index.PruneTombstones(now)
	if err := h.saveIndexLocked(); err != nil {
		return err
	}
	h.bumpUI()
	return nil
}

// Sync processes one POST /api/cookies/sync exchange for clientID, storing
// accepted values encrypted in keystore.Vault and decrypting sink payloads only
// for hub-assigned Sink/Both clients.
func (h *CookieHub) Sync(clientID string, enabled bool, req cookies.SyncRequest) (cookies.SyncAnswer, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	now := time.Now().Unix()
	h.index.PruneTombstones(now)

	st := h.index.Machines[clientID]
	if st.Role == "" {
		st.Role = cookies.RoleOff
	}
	st.Consent = req.Consent
	st.Browsers = req.ParsedBrowsers()
	st.LastSync = &now
	if !st.Role.Sinks() {
		st.Sink = nil
	} else if req.Sink != nil {
		sk := *req.Sink
		st.Sink = &sk
	}
	if !req.Consent.Source {
		st.Source = nil
	} else if req.Source != nil {
		sr := *req.Source
		st.Source = &sr
	}
	if enabled && st.Role.Sinks() {
		st.Applied = req.Since
	}

	accepted := 0
	dropped := 0
	changed := false

	// Source push requires BOTH owner role (Source/Both) AND client local consent.
	if enabled && st.Role.Sources() && req.Consent.Source {
		seenNow := make(map[string]struct{}, len(req.Seen))
		for _, sd := range req.Seen {
			norm, err := cookies.NormalizeDomain(sd.Domain)
			if err != nil {
				continue
			}
			if !h.index.Policy.MayObserve(norm, h.hardBlockHosts) {
				continue
			}
			seenEntry := h.index.Seen[norm]
			if seenEntry.By == nil {
				seenEntry.By = map[string]uint32{}
			}
			if seenEntry.First == 0 {
				seenEntry.First = now
			}
			seenEntry.By[clientID] = sd.Cookies
			seenEntry.Last = now
			h.index.Seen[norm] = seenEntry
			seenNow[norm] = struct{}{}
		}
		if req.Cookies != nil {
			emptyAllowlistSnapshot := h.index.Policy.EffectiveMode() == cookies.ModeAllowlist && len(*req.Cookies) == 0 && len(seenNow) == 0
			if !req.Partial && (len(seenNow) > 0 || emptyAllowlistSnapshot) {
				for d, seenEntry := range h.index.Seen {
					if _, present := seenNow[d]; !present {
						if _, had := seenEntry.By[clientID]; had {
							delete(seenEntry.By, clientID)
							if len(seenEntry.By) == 0 {
								delete(h.index.Seen, d)
							} else {
								h.index.Seen[d] = seenEntry
							}
						}
					}
				}
			}
			byDomain := map[string][]cookies.WireCookie{}
			for _, wc := range *req.Cookies {
				norm, err := cookies.NormalizeDomain(wc.Meta.Domain)
				if err != nil {
					dropped++
					continue
				}
				wc.Meta.Domain = norm
				val := ""
				if wc.Value != nil {
					val = wc.Value.Expose()
				}
				if err := wc.Meta.Validate(len(val)); err != nil {
					dropped++
					continue
				}
				if cookies.Expired(wc.Meta, now) {
					dropped++
					continue
				}
				if h.index.Policy.Decides(wc.Meta.CookieKey, h.hardBlockHosts, h.hardBlockNames) != cookies.VerdictKeep {
					dropped++
					continue
				}
				byDomain[norm] = append(byDomain[norm], wc)
				accepted++
			}
			pushDomains := make([]string, 0, len(byDomain))
			pushedSet := make(map[string]struct{}, len(byDomain))
			for domain := range byDomain {
				pushDomains = append(pushDomains, domain)
				pushedSet[domain] = struct{}{}
			}
			sort.Strings(pushDomains)
			for _, domain := range pushDomains {
				list := byDomain[domain]
				dedup := make(map[cookies.CookieKey]cookies.WireCookie, len(list))
				for _, wc := range list {
					dedup[wc.Meta.CookieKey] = wc
				}
				ordered := make([]cookies.WireCookie, 0, len(dedup))
				for _, wc := range dedup {
					ordered = append(ordered, wc)
				}
				sort.Slice(ordered, func(i, j int) bool {
					if ordered[i].Meta.Name != ordered[j].Meta.Name {
						return ordered[i].Meta.Name < ordered[j].Meta.Name
					}
					return ordered[i].Meta.Path < ordered[j].Meta.Path
				})
				metas := make([]cookies.CookieMeta, 0, len(ordered))
				sealed := make([]mcrypto.CookieVaultEntry, 0, len(ordered))
				for _, wc := range ordered {
					metas = append(metas, wc.Meta)
					val := ""
					if wc.Value != nil {
						val = wc.Value.Expose()
					}
					sealed = append(sealed, mcrypto.CookieVaultEntry{
						Name:  wc.Meta.Name,
						Path:  wc.Meta.Path,
						Value: mcrypto.NewSecretBytes([]byte(val)),
					})
				}
				sb, eerr := mcrypto.EncodeCookieVault(domain, sealed)
				zeroCookieVaultEntries(sealed)
				if eerr != nil {
					return cookies.SyncAnswer{}, eerr
				}
				vkey := domainVaultKey(domain)
				sameBundle := false
				if existing, ok, gerr := h.vault.Get(vkey); gerr == nil && ok && existing != nil {
					sameBundle = sameSealedBundle(existing, sb)
					existing.Zero()
				}
				if !sameBundle {
					perr := h.vault.Put(vkey, sb)
					sb.Zero()
					if perr != nil {
						return cookies.SyncAnswer{}, perr
					}
				} else {
					sb.Zero()
				}
				existingEntry, hasExisting := h.index.Domains[domain]
				sameMeta := hasExisting && reflect.DeepEqual(existingEntry.Cookies, metas)
				if sameBundle && sameMeta {
					continue
				}
				gen := h.index.BumpGeneration()
				h.index.Domains[domain] = cookies.DomainEntry{
					Cookies:    metas,
					Source:     clientID,
					Updated:    now,
					Generation: gen,
				}
				changed = true
			}
			// Drop domains this source previously owned that are absent from its latest full snapshot.
			if !req.Partial && (len(seenNow) > 0 || emptyAllowlistSnapshot) {
				var gone []string
				for d, e := range h.index.Domains {
					if e.Source != clientID {
						continue
					}
					if _, inPushed := pushedSet[d]; inPushed {
						continue
					}
					if _, inSeen := seenNow[d]; inSeen {
						continue
					}
					gone = append(gone, d)
				}
				if len(gone) > 0 {
					sort.Strings(gone)
					if !changed {
						h.index.BumpGeneration()
					}
					for _, d := range gone {
						if perr := h.purgeLocked(now, d); perr != nil {
							return cookies.SyncAnswer{}, perr
						}
					}
					changed = true
				}
			}
			pushTime := now
			st.LastPush = &pushTime
		}
	}

	h.index.Machines[clientID] = st
	if err := h.saveIndexLocked(); err != nil {
		return cookies.SyncAnswer{}, err
	}
	if changed {
		h.bumpUI()
	}

	policyAns := h.index.PolicyAnswer(clientID, enabled, h.hardBlockHosts, h.hardBlockNames)
	ans := cookies.SyncAnswer{
		Protocol:   cookies.Protocol,
		Enabled:    enabled,
		Role:       st.Role,
		Browser:    st.Browser,
		Policy:     policyAns,
		Accepted:   accepted,
		Dropped:    dropped,
		Generation: h.index.Generation,
		Domains:    []string{},
		Cookies:    []cookies.WireCookie{},
		Delete:     []cookies.Tombstone{},
	}

	if !enabled || !st.Role.Sinks() {
		ans.Delete = []cookies.Tombstone{cookies.NewTombstoneAll()}
		return ans, nil
	}

	// Sink pull: only hub-assigned Sink or Both machines receive values.
	full := req.Since == 0 || req.Since < h.index.Floor || req.Since > h.index.Generation
	ans.Full = full
	if !full {
		for _, stone := range h.index.Tombstones {
			if stone.Generation > req.Since {
				ans.Delete = append(ans.Delete, stone.What)
			}
		}
	}
	var domainNames []string
	for d, entry := range h.index.Domains {
		if entry.Source != clientID && (full || entry.Generation > req.Since) {
			domainNames = append(domainNames, d)
		}
	}
	sort.Strings(domainNames)
	for _, d := range domainNames {
		entry := h.index.Domains[d]
		sec, ok, verr := h.vault.Get(domainVaultKey(d))
		if verr != nil || !ok || sec == nil {
			continue
		}
		decoded, derr := mcrypto.DecodeCookieVault(d, sec.Bytes())
		sec.Zero()
		if derr != nil {
			continue
		}
		valByKey := make(map[cookies.CookieKey]*mcrypto.SecretBytes, len(decoded))
		for _, se := range decoded {
			valByKey[cookies.CookieKey{Domain: d, Name: se.Name, Path: se.Path}] = se.Value
		}
		ans.Domains = append(ans.Domains, d)
		for _, meta := range entry.Cookies {
			if cookies.Expired(meta, now) || h.index.Policy.Decides(meta.CookieKey, h.hardBlockHosts, h.hardBlockNames) != cookies.VerdictKeep {
				continue
			}
			if val, exists := valByKey[meta.CookieKey]; exists && val != nil {
				ans.Cookies = append(ans.Cookies, cookies.WireCookie{
					Meta:  meta,
					Value: kernel.NewSecretString(string(val.Bytes())),
				})
			}
		}
		zeroCookieVaultEntries(decoded)
	}
	return ans, nil
}

// ---------------------------------------------------------------- Machine Cookie HTTP APIs

// HandleAPICookiesPolicy serves `GET /api/cookies/policy[?v=<version>]`.
func (s *State) HandleAPICookiesPolicy(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil || s.Cookies == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	client, ok := s.Writer.Clients.Authenticate(r.Header)
	if !ok {
		writePlain(w, http.StatusUnauthorized, "Unknown client token.\n")
		return
	}
	ans, err := s.Cookies.PolicyAnswer(client.ID, s.Writer.Settings().Cookies)
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	if vStr := r.URL.Query().Get("v"); vStr != "" {
		if v, perr := strconv.ParseUint(vStr, 10, 64); perr == nil && v == ans.Policy.Version {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	writeJSON(w, http.StatusOK, ans)
}

// HandleAPICookiesSync serves `POST /api/cookies/sync` (never compressed, Cache-Control: no-store).
func (s *State) HandleAPICookiesSync(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil || s.Cookies == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	client, ok := s.Writer.Clients.Authenticate(r.Header)
	if !ok {
		writePlain(w, http.StatusUnauthorized, "Unknown client token.\n")
		return
	}
	var req cookies.SyncRequest
	if err := decodeBoundedJSON(r, int64(cookies.MaxBody), &req); err != nil {
		if errors.Is(err, ErrBodyTooLarge) {
			writePlain(w, http.StatusRequestEntityTooLarge, "Cookie sync request is too large.\n")
			return
		}
		writePlain(w, http.StatusBadRequest, "That isn't a cookie sync request.\n")
		return
	}
	if req.Protocol != cookies.Protocol {
		writePlain(w, http.StatusBadRequest, "This hub speaks cookie protocol 1. Update mxtp or the hub.\n")
		return
	}
	_, recErr := s.Writer.Clients.Record(client.ID, nil, ClientBuildOf(r.Header))
	ignoreErr(recErr)
	ans, err := s.Cookies.Sync(client.ID, s.Writer.Settings().Cookies, req)
	if err != nil {
		if cookies.IsBadStoreError(err) {
			writePlain(w, http.StatusBadRequest, err.Error()+"\n")
			return
		}
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	// Encode and wipe serialized cookie bytes immediately after writing.
	raw, err := json.Marshal(ans)
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	defer func() {
		for i := range raw {
			raw[i] = 0
		}
	}()
	webauth.MarkNoCompress(w)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, wErr := w.Write(raw)
	ignoreErr(wErr)
}

// HandleAPICookiesDomains serves `GET /api/cookies/domains` returning metadata
// only (domain names, counts, status — never cookie values) for paired machines.
func (s *State) HandleAPICookiesDomains(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil || s.Cookies == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	if _, ok := s.Writer.Clients.Authenticate(r.Header); !ok {
		writePlain(w, http.StatusUnauthorized, "Unknown client token.\n")
		return
	}
	idx, err := s.Cookies.Index()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	type domainSummary struct {
		Domain  string         `json:"domain"`
		Status  cookies.Status `json:"status"`
		Cookies int            `json:"cookies"`
		Updated int64          `json:"updated"`
	}
	hardHosts := s.Cookies.HardBlockHosts()
	domains := make([]domainSummary, 0, len(idx.Domains))
	for d, entry := range idx.Domains {
		domains = append(domains, domainSummary{
			Domain:  d,
			Status:  idx.Policy.DomainStatus(d, hardHosts),
			Cookies: len(entry.Cookies),
			Updated: entry.Updated,
		})
	}
	sort.Slice(domains, func(i, j int) bool { return domains[i].Domain < domains[j].Domain })
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":        s.Writer.Settings().Cookies,
		"policy_version": idx.Policy.Version,
		"domains":        domains,
	})
}

// ---------------------------------------------------------------- Admin Cookie CLI APIs

// HandleAdminCookiesList serves `GET /api/admin/cookies` (metadata only, never values).
func (s *State) HandleAdminCookiesList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	if s.Cookies == nil {
		writeJSONError(w, http.StatusNotFound, "This hub has no cookie store.")
		return
	}
	idx, err := s.Cookies.Index()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	hardHosts := s.Cookies.HardBlockHosts()
	type domainJSON struct {
		Domain  string         `json:"domain"`
		Status  cookies.Status `json:"status"`
		Cookies int            `json:"cookies"`
		Names   []string       `json:"names"`
		Source  string         `json:"source"`
	}
	domains := make([]domainJSON, 0, len(idx.Domains))
	cookiesKept := 0
	for d, entry := range idx.Domains {
		names := make([]string, 0, len(entry.Cookies))
		for _, c := range entry.Cookies {
			names = append(names, c.Name)
		}
		cookiesKept += len(entry.Cookies)
		domains = append(domains, domainJSON{
			Domain:  d,
			Status:  idx.Policy.DomainStatus(d, hardHosts),
			Cookies: len(entry.Cookies),
			Names:   names,
			Source:  entry.Source,
		})
	}
	sort.Slice(domains, func(i, j int) bool { return domains[i].Domain < domains[j].Domain })

	type machineJSON struct {
		ID            string `json:"id"`
		Name          string `json:"name"`
		Role          string `json:"role"`
		ConsentSource bool   `json:"consent_source"`
		ConsentSink   bool   `json:"consent_sink"`
	}
	clients := s.Writer.Clients.List()
	machines := make([]machineJSON, 0, len(clients))
	for _, cl := range clients {
		st := idx.Machines[cl.ID]
		role := string(st.Role)
		if role == "" {
			role = string(cookies.RoleOff)
		}
		machines = append(machines, machineJSON{
			ID:            cl.ID,
			Name:          cl.Machine,
			Role:          role,
			ConsentSource: st.Consent.Source,
			ConsentSink:   st.Consent.Sink,
		})
	}
	revoked := 0
	for _, rule := range idx.Policy.Rules {
		if rule.Verdict == cookies.VerdictRevoke {
			revoked++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":        s.Writer.Settings().Cookies,
		"mode":           idx.Policy.EffectiveMode(),
		"policy_version": idx.Policy.Version,
		"domains_kept":   len(domains),
		"cookies_kept":   cookiesKept,
		"revoked":        revoked,
		"hub_host":       s.Cookies.HubHost(),
		"machines":       machines,
		"domains":        domains,
	})
}

// HandleAdminCookiesDiscovered serves `GET /api/admin/cookies/discovered`.
func (s *State) HandleAdminCookiesDiscovered(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	if s.Cookies == nil {
		writeJSONError(w, http.StatusNotFound, "This hub has no cookie store.")
		return
	}
	type discoveredRow struct {
		Domain   string   `json:"domain"`
		Machines []string `json:"machines"`
		Browsers []string `json:"browsers"`
	}
	if !s.Writer.Settings().Cookies {
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled": false,
			"domains": []discoveredRow{},
		})
		return
	}
	byDomain := map[string]*discoveredRow{}
	for _, cl := range s.Writer.Clients.List() {
		if cl.Report == nil {
			continue
		}
		for _, d := range cl.Report.CookieDomainsDiscovered {
			row, ok := byDomain[d.Domain]
			if !ok {
				row = &discoveredRow{Domain: d.Domain}
				byDomain[d.Domain] = row
			}
			row.Machines = appendUniqueString(row.Machines, cl.Machine)
			for _, b := range d.Browsers {
				row.Browsers = appendUniqueString(row.Browsers, string(b))
			}
		}
	}
	rows := make([]discoveredRow, 0, len(byDomain))
	for _, row := range byDomain {
		sort.Strings(row.Machines)
		sort.Strings(row.Browsers)
		rows = append(rows, *row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Domain < rows[j].Domain })
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": true,
		"domains": rows,
	})
}

func appendUniqueString(list []string, item string) []string {
	for _, existing := range list {
		if existing == item {
			return list
		}
	}
	return append(list, item)
}

type adminCookieRevokeReq struct {
	Domain string  `json:"domain"`
	Name   *string `json:"name,omitempty"`
	Path   *string `json:"path,omitempty"`
}

// HandleAdminCookiesRevoke serves `POST /api/admin/cookies/revoke`.
func (s *State) HandleAdminCookiesRevoke(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	if s.Cookies == nil {
		writeJSONError(w, http.StatusNotFound, "This hub has no cookie store.")
		return
	}
	var req adminCookieRevokeReq
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid revoke request.")
		return
	}
	var target *cookies.CookieTarget
	if req.Name != nil && *req.Name != "" {
		p := "/"
		if req.Path != nil && *req.Path != "" {
			p = *req.Path
		}
		target = &cookies.CookieTarget{Name: *req.Name, Path: p}
	}
	if err := s.Cookies.Revoke(req.Domain, target); err != nil {
		if cookies.IsBadStoreError(err) {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revoked": true})
}

// HandleAdminCookiesOff serves `POST /api/admin/cookies/off`.
func (s *State) HandleAdminCookiesOff(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireCLI(w, r); !ok {
		return
	}
	if s.Cookies == nil {
		writeJSONError(w, http.StatusNotFound, "This hub has no cookie store.")
		return
	}
	settings := s.Writer.Settings()
	settings.Cookies = false
	if err := s.Writer.SaveSettings(settings); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Settings couldn't be saved.")
		return
	}
	if err := s.Cookies.Off(); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	ignoreErr(s.Writer.Clients.ClearCookieDomainsDiscovered())
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
}

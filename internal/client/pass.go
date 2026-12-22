package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

// FetchedKind classifies what GET /api/release returned.
type FetchedKind uint8

const (
	// FetchedNothing means the hub has no signed release yet (204 No Content).
	FetchedNothing FetchedKind = iota
	// FetchedRelease means the hub returned a signed release to verify and apply.
	FetchedRelease
	// FetchedUnreachable means the hub could not be reached.
	FetchedUnreachable
	// FetchedUnpaired means the hub returned 401 Unauthorized.
	FetchedUnpaired
)

// Fetched holds the outcome of fetching the hub's release.
type Fetched struct {
	Kind        FetchedKind
	Release     *crypto.SignedRelease
	Unreachable Unreachable
}

// PassResult holds everything a single sync pass produced.
type PassResult struct {
	Lines       []string
	Problems    []string
	LeftAlone   []string
	Summary     []string
	Failed      bool
	Changed     *uint64
	State       State
	Report      catalog.Report
	Detail      string
	Checkouts   []Checkout
	ArtifactsOn bool
}

// AddProblem appends a problem discovered after the pass to both output and report.
func (p *PassResult) AddProblem(kind catalog.ProblemKind, text string) {
	p.Problems = append(p.Problems, text)
	p.ReportProblem(kind, text)
}

// ReportProblem appends a problem to the hub report only.
func (p *PassResult) ReportProblem(kind catalog.ProblemKind, text string) {
	p.Report.Problems = append(p.Report.Problems, text)
	p.Report.ProblemItems = append(p.Report.ProblemItems, catalog.ReportedProblem{Kind: kind, Text: text})
}

// PassOptions configures RunPassWarm.
type PassOptions struct {
	DryRun bool
	Clock  Clock
	Warm   *Warm
}

// RunPass runs a single cold sync pass at clock.
func RunPass(ctx context.Context, paths Paths, cfg Config, state State, fetched Fetched, hub SourceHub, dryRun bool, clock Clock) PassResult {
	return RunPassWarm(ctx, paths, cfg, state, fetched, hub, PassOptions{
		DryRun: dryRun,
		Clock:  clock,
		Warm:   ColdWarm(),
	})
}

// RunPassWarm executes one full sync pass: acquire lock, recover interrupted
// copies, verify release signature & scope, sync sources, compute plan, apply
// atomically, mirror artifacts, update state, and build the machine report.
func RunPassWarm(ctx context.Context, paths Paths, cfg Config, state State, fetched Fetched, hub SourceHub, opts PassOptions) PassResult {
	now := opts.Clock.Now
	if now == 0 {
		now = NowSecs()
	}
	warm := opts.Warm
	if warm == nil {
		warm = ColdWarm()
	}
	keeper := NewKeeper(paths.Replaced, paths.Home, now)
	next := state.Clone()
	out := &passOutcome{}

	lock, busy := acquirePassLock(paths, keeper, out)
	if busy {
		return finishBusyPass(paths, cfg, state, now, keeper, out)
	}
	if lock != nil {
		defer func() {
			if closeErr := lock.Close(); closeErr != nil {
				_ = closeErr
			}
		}()
	}

	failed := false
	var changedFor *uint64

	switch fetched.Kind {
	case FetchedUnreachable:
		at := "nothing applied yet"
		if state.LastApplied != nil {
			at = fmt.Sprintf("update %d", *state.LastApplied)
		}
		out.problem(catalog.ProblemHubUnreachable{Cause: fetched.Unreachable.Cause},
			fmt.Sprintf("couldn't reach the hub (%s); agents keep using the local copies (%s)", fetched.Unreachable.Said, at))
		out.detail = fetched.Unreachable.Detail
		if state.LastContactError == nil || state.LastContactError.Kind != fetched.Unreachable.Cause {
			ce := catalog.ContactError{At: now, Kind: fetched.Unreachable.Cause}
			next.LastContactError = &ce
		}

	case FetchedUnpaired:
		failed = true
		out.problem(catalog.ProblemAuthRevoked{},
			fmt.Sprintf("this login isn't paired with %s any more, so agents keep using the local copies. %s", cfg.Hub, HowToPair))

	case FetchedNothing:
		line := "The hub has no signed update yet, so there is nothing to link."
		out.lines = append(out.lines, line)
		out.summary = append(out.summary, line)

	case FetchedRelease:
		if fetched.Release == nil {
			line := "The hub has no signed update yet, so there is nothing to link."
			out.lines = append(out.lines, line)
			out.summary = append(out.summary, line)
			break
		}
		checked, chkErr := CheckReleaseAt(*fetched.Release, state, cfg.Hub, now)
		if chkErr != nil {
			failed = true
			var kind catalog.ProblemKind = catalog.ProblemOther{}
			if fetched.Release.Delegated != nil {
				kind = catalog.ProblemDelegationRefused{}
			}
			out.problem(kind, fmt.Sprintf("refused update %d: %v", fetched.Release.Number, chkErr))
			break
		}
		if waitsForClock(checked, opts.Clock) {
			failed = true
			out.problem(catalog.ProblemClockUntrusted{},
				fmt.Sprintf("refused update %d: this machine's clock isn't synced yet, so it can't check the delegation; waiting for NTP or an owner-signed update", checked.Release.Number()))
			break
		}
		if lock == nil {
			var lockErr error
			lock, busy, lockErr = takeSourcesLock(paths)
			if busy {
				return finishBusyPass(paths, cfg, state, now, keeper, out)
			}
			if lockErr != nil {
				out.problems = append(out.problems, fmt.Sprintf("refused update %d: %v", checked.Release.Number(), lockErr))
				return finishPass(paths, cfg, state, true, nil, now, keeper, out)
			}
			defer func() {
				if closeErr := lock.Close(); closeErr != nil {
					_ = closeErr
				}
			}()
		}

		ok, ch := runCheckedRelease(ctx, paths, cfg, state, &next, checked, hub, opts.DryRun, keeper, warm, out)
		if !ok {
			failed = true
		}
		changedFor = ch
	}

	return finishPass(paths, cfg, next, failed, changedFor, now, keeper, out)
}

func waitsForClock(checked CheckedRelease, clock Clock) bool {
	if !checked.Newer {
		return false
	}
	trust := checked.Release.TrustLevel()
	if trust.Kind != crypto.TrustKindDelegated || trust.ExpiresAt == nil {
		return false
	}
	if clock.Synchronized == nil {
		return false
	}
	return clock.Synchronized() == ClockSyncNo
}

func runCheckedRelease(
	ctx context.Context,
	paths Paths,
	cfg Config,
	state State,
	next *State,
	checked CheckedRelease,
	hub SourceHub,
	dryRun bool,
	keeper Keeper,
	warm *Warm,
	out *passOutcome,
) (bool, *uint64) {
	n := checked.Release.Number()
	appliedBefore := !checked.Newer && state.LastDigest != nil && *state.LastDigest == checked.Release.DigestHex()

	if checked.Newer && checked.Release.TrustLevel().Kind == crypto.TrustKindDelegated {
		if scopeErr := ScopeCheckManifest(checked.Release.Manifest(), state); scopeErr != nil {
			out.problem(catalog.ProblemDelegationRefused{}, fmt.Sprintf("refused update %d: %v", n, scopeErr))
			return false, nil
		}
	}

	var copies Copies
	if dryRun {
		var notes []string
		copies, notes = ExistingSources(ctx, checked.Release, paths.Sources, hub, keeper)
		out.lines = append(out.lines, notes...)
	} else {
		copies = SyncSourcesWith(ctx, checked.Release, paths.Sources, hub, keeper, warm, appliedBefore)
	}
	out.lines = append(out.lines, copies.Notes...)
	recordKeptEdits(paths, copies.Kept, out)
	if copies.Refused != "" {
		out.problems = append(out.problems, fmt.Sprintf("refused update %d: %s", n, copies.Refused))
		return false, nil
	}
	out.problems = append(out.problems, copies.Problems...)

	beforeLines := len(out.lines)
	ok := applyReleaseCopies(ctx, paths, cfg, copies, checked.Release, dryRun, keeper, out)

	changed := len(out.lines) > beforeLines || state.LastApplied == nil || *state.LastApplied != n
	var changedFor *uint64
	if changed && !dryRun {
		v := n
		changedFor = &v
	}

	if !dryRun && out.artifactsOn && cfg.Artifacts.Mirror && hub != nil && hub.Artifacts() != nil {
		mirrorArtifacts(ctx, paths, cfg, hub.Artifacts(), keeper, out)
	}

	if ok && !dryRun {
		v := n
		next.LastApplied = &v
		dig := checked.Release.DigestHex()
		next.LastDigest = &dig
		if checked.Newer {
			manifest := checked.Release.Manifest()
			if checked.Release.TrustLevel().Kind == crypto.TrustKindOwner {
				next.OwnerKeys = slices.Clone(manifest.OwnerKeys)
				next.LastClientBuilds = manifest.ClientBuilds
			}
			next.LastProjects = slices.Clone(manifest.Projects)
			next.LastSources = slices.Clone(manifest.Sources)
			if manifest.DelegationsNotBefore != nil {
				cutoff := *manifest.DelegationsNotBefore
				if next.DelegationsNotBefore == nil || cutoff > *next.DelegationsNotBefore {
					next.DelegationsNotBefore = &cutoff
				}
			}
		}
		if changed {
			out.lines = append(out.lines, fmt.Sprintf("Update %d is applied.", n))
		}
	}
	return ok, changedFor
}

func applyReleaseCopies(
	ctx context.Context,
	paths Paths,
	cfg Config,
	copies Copies,
	rel ApplicableRelease,
	dryRun bool,
	keeper Keeper,
	out *passOutcome,
) bool {
	knowledgeDir := copies.Dirs["knowledge"]
	publicDir := copies.Dirs["public-skills"]
	desired := ReadDesired(knowledgeDir, publicDir)
	out.artifactsOn = desired.ArtifactsOn
	out.problems = append(out.problems, desired.Problems...)
	out.typed = append(out.typed, desired.Typed...)

	builtinProbs := AddBuiltins(paths, &desired, !dryRun)
	out.problems = append(out.problems, builtinProbs...)

	if ov, err := LoadOverrides(paths.Overrides); err != nil {
		out.problems = append(out.problems, fmt.Sprintf("%v; nothing is turned off on this machine", err))
	} else {
		ApplyOverrides(ov, &desired)
	}

	skipped := desired.KeepWhatRunsHere(paths.Home, cfg.Machine)
	out.missingRequires = desired.MissingRequires
	out.typed = append(out.typed, desired.Typed...)
	saidOnce(paths, skipped, dryRun, out)

	if desired.MCP != nil {
		desired.MCP.Machine = cfg.Machine
		if GatewayPresent(paths.Home) {
			desired.MCP.Access = &GatewayAccess{
				Base: GatewayBase(cfg.Hub),
				Dir:  filepath.Join(paths.Home, GatewayDir),
			}
		} else if !dryRun {
			needsGW := false
			for _, gs := range desired.MCP.Gateway {
				if gs.AllowsMachine(cfg.Machine) {
					needsGW = true
					break
				}
			}
			if needsGW {
				tok, err := defaultHubHTTP.GatewayToken(ctx, cfg.Hub, cfg.Token)
				if err == nil {
					if storeErr := StoreGatewayToken(paths.Home, tok); storeErr == nil {
						desired.MCP.Access = &GatewayAccess{
							Base: GatewayBase(cfg.Hub),
							Dir:  filepath.Join(paths.Home, GatewayDir),
						}
					}
				} else if errors.Is(err, ErrGatewayRevoked) {
					out.problem(catalog.ProblemAuthRevoked{}, GatewayRevokedMessage)
				}
			}
		}
	}

	managedRoots := []string{paths.Sources, paths.BuiltinSkills, paths.BuiltinT3Themes}
	managedRoots = append(managedRoots, cfg.AdoptRoots(paths.Home)...)

	manifest := rel.Manifest()
	checkouts := DiscoverCheckouts(cfg.ProjectRootPaths(paths.Home), manifest.Projects)
	out.checkouts = checkouts

	knowledgeRemote := ""
	for _, s := range manifest.Sources {
		if s.ID.Kind == "knowledge" && s.Remote != nil {
			knowledgeRemote = *s.Remote
			break
		}
	}
	memStore := ResolveMemoryStore(cfg.MemoryStore, cfg.AdoptRoots(paths.Home), paths.Home, paths.Sources, knowledgeRemote)

	stateDir := filepath.Dir(paths.State)
	plan := PlanMachineWithMemory(paths.Home, desired, managedRoots, checkouts, stateDir, memStore)
	out.problems = append(out.problems, plan.Conflicts...)
	out.leftAlone = append(out.leftAlone, plan.LeftAlone...)
	out.typed = append(out.typed, plan.Typed...)
	out.mcp = plan.MCP

	if dryRun {
		if len(plan.Actions) == 0 {
			out.lines = append(out.lines, "Nothing to change.")
		}
		for _, act := range plan.Actions {
			out.lines = append(out.lines, "would "+act.Description)
		}
		return true
	}

	applied := ApplyPlan(plan, keeper)
	out.lines = append(out.lines, applied.Lines...)
	out.problems = append(out.problems, applied.Problems...)
	out.typed = append(out.typed, applied.Typed...)
	for _, kp := range applied.Kept {
		out.kept = append(out.kept, catalog.KeptCopy{
			Original: DisplayPath(paths.Home, kp.Original),
			Copy:     DisplayPath(paths.Home, kp.Copy),
		})
	}
	if len(applied.Lines) > 0 {
		out.summary = append(out.summary, fmt.Sprintf("Applied update %d (%d change(s) across %d agent(s)).", rel.Number(), len(applied.Lines), len(plan.Agents)))
	}
	return !applied.Failed
}

const maxMirrorBlobBytes uint64 = 64 << 20

type artifactMirrorOutcome struct {
	Applied store.MirrorApplied
	OverCap []string
}

func mirrorArtifacts(ctx context.Context, paths Paths, cfg Config, src ArtifactSource, keeper Keeper, out *passOutcome) {
	keepDir := keeper.FolderFor(paths.Artifacts)
	outcome, changed, err := syncArtifactMirrorKeep(ctx, paths.Artifacts, src, cfg.Artifacts.MaxBytes(), keepDir)
	if err != nil {
		out.problem(catalog.ProblemOther{}, fmt.Sprintf("the Artifacts copy wasn't updated: %v", err))
		return
	}
	if !changed {
		return
	}
	at := DisplayPath(paths.Home, paths.Artifacts)
	if len(outcome.Applied.WrittenVersions) > 0 {
		out.lines = append(out.lines, fmt.Sprintf("Artifacts copy in %s: added %s", at, strings.Join(outcome.Applied.WrittenVersions, ", ")))
	}
	if len(outcome.Applied.RemovedVersions) > 0 {
		out.lines = append(out.lines, fmt.Sprintf("Artifacts copy in %s: removed %s", at, strings.Join(outcome.Applied.RemovedVersions, ", ")))
	}
	for _, keptPath := range outcome.Applied.KeptEdits {
		shown := DisplayPath(paths.Home, keptPath)
		line := fmt.Sprintf("Artifacts copy: kept a changed file at %s", shown)
		out.lines = append(out.lines, line)
		out.summary = append(out.summary, line)
		orig := paths.Artifacts
		if rel, rerr := filepath.Rel(keepDir, keptPath); rerr == nil && !strings.HasPrefix(rel, "..") {
			orig = filepath.Join(paths.Artifacts, rel)
		}
		out.kept = append(out.kept, catalog.KeptCopy{
			Original: DisplayPath(paths.Home, orig),
			Copy:     shown,
		})
	}
	if len(outcome.OverCap) > 0 {
		out.lines = append(out.lines, fmt.Sprintf("Artifacts copy: left out %s (over `[artifacts] max_mb`)", strings.Join(outcome.OverCap, ", ")))
	}
}

func syncArtifactMirror(ctx context.Context, mirrorDir string, src ArtifactSource, maxBytes uint64) {
	if _, _, err := syncArtifactMirrorKeep(ctx, mirrorDir, src, maxBytes, ""); err != nil {
		_ = err
	}
}

func syncArtifactMirrorKeep(ctx context.Context, mirrorDir string, src ArtifactSource, maxBytes uint64, keepRoot string) (artifactMirrorOutcome, bool, error) {
	var outcome artifactMirrorOutcome
	etag := store.MirrorEtagAt(mirrorDir)
	idx, nextEtag, notMod, err := src.ArtifactIndex(ctx, etag)
	if err != nil {
		return outcome, false, err
	}
	if notMod {
		return outcome, false, nil
	}
	mirror, err := store.OpenArtifactMirror(mirrorDir)
	if err != nil {
		return outcome, false, fmt.Errorf("%s: %w", mirrorDir, err)
	}
	rows := make([]artifacts.ArtifactSummary, 0, len(idx.Artifacts))
	for _, site := range idx.Artifacts {
		if !site.Deleted {
			rows = append(rows, site)
		}
	}
	// Newest first: past the cap, the oldest are left out.
	slices.SortFunc(rows, func(a, b artifacts.ArtifactSummary) int {
		if a.UpdatedAt != b.UpdatedAt {
			if b.UpdatedAt > a.UpdatedAt {
				return 1
			}
			return -1
		}
		return strings.Compare(a.Slug, b.Slug)
	})

	var wants []store.MirrorWant
	var used uint64
	seen := make(map[artifacts.BlobID]struct{})
	for _, site := range rows {
		slug, slugErr := artifacts.NewSiteSlug(site.Slug)
		if slugErr != nil {
			continue
		}
		var vers []artifacts.VersionNo
		if site.Live != nil {
			vers = append(vers, *site.Live)
		}
		if site.Preview != nil && (site.Live == nil || *site.Preview != *site.Live) {
			vers = append(vers, *site.Preview)
		}
		if len(vers) == 0 {
			continue
		}

		manifests := make(map[artifacts.VersionNo]*artifacts.VersionManifest, len(vers))
		fresh := make(map[artifacts.BlobID]struct{})
		var add uint64
		for _, ver := range vers {
			var m *artifacts.VersionManifest
			if mirror.HasVersion(slug, ver) {
				if cached, mErr := mirror.Manifest(slug, ver); mErr == nil && cached != nil && cached.Site == slug && cached.Version == ver {
					m = cached
				}
			}
			if m == nil {
				fetched, fErr := src.ArtifactManifest(ctx, slug, ver)
				if fErr != nil {
					return outcome, false, fErr
				}
				if fetched.Site != slug || fetched.Version != ver {
					return outcome, false, fmt.Errorf("the hub sent the wrong manifest for %s--v%s", slug, ver)
				}
				m = &fetched
			}
			for _, f := range m.Files {
				if _, ok := seen[f.Blob]; ok {
					continue
				}
				if _, ok := fresh[f.Blob]; ok {
					continue
				}
				fresh[f.Blob] = struct{}{}
				if f.Size > math.MaxUint64-add {
					add = math.MaxUint64
				} else {
					add += f.Size
				}
			}
			manifests[ver] = m
		}
		if add > maxBytes || used > maxBytes-add {
			outcome.OverCap = append(outcome.OverCap, slug.String())
			continue
		}
		for _, ver := range vers {
			m := manifests[ver]
			if m == nil || mirror.HasVersion(slug, ver) {
				continue
			}
			for _, f := range m.Files {
				if mirror.HasBlob(f.Blob) {
					continue
				}
				data, bErr := src.ArtifactBlob(ctx, f.Blob, maxMirrorBlobBytes)
				if bErr != nil {
					return outcome, false, bErr
				}
				if uint64(len(data)) != f.Size {
					return outcome, false, fmt.Errorf("the hub sent %s for %s--v%s, not the size its manifest says", f.Path, m.Site, m.Version)
				}
				if putErr := mirror.PutBlob(f.Blob, data); putErr != nil {
					return outcome, false, fmt.Errorf("blob %s: %w", f.Blob.Hex(), putErr)
				}
			}
		}
		used += add
		for blob := range fresh {
			seen[blob] = struct{}{}
		}
		want := store.MirrorWant{Slug: slug}
		if site.Live != nil {
			want.Live = manifests[*site.Live]
			want.KeepLive = want.Live != nil
		}
		if site.Preview != nil {
			want.Preview = manifests[*site.Preview]
		}
		if want.Live != nil || want.Preview != nil {
			wants = append(wants, want)
		}
	}
	applied, applyErr := mirror.ApplyKeeping(wants, keepRoot)
	if applyErr != nil {
		return outcome, false, applyErr
	}
	outcome.Applied = applied
	if nextEtag != "" {
		if setErr := mirror.SetEtag(nextEtag); setErr != nil {
			return outcome, true, setErr
		}
	}
	return outcome, true, nil
}

type passOutcome struct {
	lines           []string
	problems        []string
	leftAlone       []string
	summary         []string
	kept            []catalog.KeptCopy
	standing        []string
	mcp             MCPNotes
	typed           []catalog.ReportedProblem
	detail          string
	checkouts       []Checkout
	artifactsOn     bool
	missingRequires map[string][]string
}

func (o *passOutcome) problem(kind catalog.ProblemKind, text string) {
	o.typed = append(o.typed, catalog.ReportedProblem{Kind: kind, Text: text})
	o.problems = append(o.problems, text)
}

func (o *passOutcome) kindOf(text string) catalog.ProblemKind {
	for _, rp := range o.typed {
		if rp.Text == text {
			return rp.Kind
		}
	}
	return catalog.ProblemOther{}
}

func recordKeptEdits(paths Paths, kept []KeptPair, out *passOutcome) {
	if len(kept) == 0 {
		return
	}
	names := make([]string, 0, len(kept))
	for _, kp := range kept {
		if rel, err := filepath.Rel(paths.Sources, kp.Original); err == nil && !strings.HasPrefix(rel, "..") {
			names = append(names, filepath.ToSlash(rel))
		} else {
			names = append(names, DisplayPath(paths.Home, kp.Original))
		}
		out.kept = append(out.kept, catalog.KeptCopy{
			Original: DisplayPath(paths.Home, kp.Original),
			Copy:     DisplayPath(paths.Home, kp.Copy),
		})
	}
	line := fmt.Sprintf("Kept %d file(s) edited in Mixtape's read-only copies before updating them: %s. They're in %s.",
		len(kept), strings.Join(names, ", "), DisplayPath(paths.Home, paths.Replaced))
	out.lines = append(out.lines, line)
	out.summary = append(out.summary, line)
}

func acquirePassLock(paths Paths, keeper Keeper, out *passOutcome) (*safefs.FileLock, bool) {
	info, err := os.Stat(paths.Sources)
	if err != nil || !info.IsDir() {
		return nil, false
	}
	lock, busy, lockErr := takeSourcesLock(paths)
	if busy {
		return nil, true
	}
	if lockErr != nil {
		out.problems = append(out.problems, lockErr.Error())
		return nil, false
	}
	rec := RecoverAll(paths.Sources, keeper)
	out.lines = append(out.lines, rec.Lines...)
	out.standing = append(out.standing, rec.Standing...)
	recordKeptEdits(paths, rec.Kept, out)
	return lock, false
}

func takeSourcesLock(paths Paths) (*safefs.FileLock, bool, error) {
	if err := os.MkdirAll(paths.Sources, 0o755); err != nil { //nolint:gosec // sources dir
		return nil, false, fmt.Errorf("couldn't create %s: %w", paths.Sources, err)
	}
	lockPath := filepath.Join(paths.Sources, ".lock")
	deadline := time.Now().Add(2 * time.Second)
	for {
		lock, err := safefs.OpenFileLock(lockPath)
		if err != nil {
			return nil, false, fmt.Errorf("couldn't open mxtp's lock in %s: %w", paths.Sources, err)
		}
		acquired, tryErr := lock.TryLockExclusive()
		if tryErr != nil {
			if closeErr := lock.Close(); closeErr != nil {
				_ = closeErr
			}
			return nil, false, fmt.Errorf("couldn't take mxtp's lock in %s: %w", paths.Sources, tryErr)
		}
		if acquired {
			clearBusyCounter(paths)
			return lock, false, nil
		}
		if closeErr := lock.Close(); closeErr != nil {
			_ = closeErr
		}
		if !time.Now().Before(deadline) {
			return nil, true, nil
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func clearBusyCounter(paths Paths) {
	p := filepath.Join(filepath.Dir(paths.State), "busy-runs")
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		_ = err
	}
}

// saidOnce matches Rust pass.rs:said_once: skipped hooks/skills stay in the
// hub report every pass (standing) and are printed to stdout the first time
// (or on every dry run / status) using hooks-skipped beside state.json.
func saidOnce(paths Paths, lines []string, dryRun bool, out *passOutcome) {
	file := filepath.Join(filepath.Dir(paths.State), "hooks-skipped")
	before := make(map[string]struct{})
	if raw, err := safefs.ReadBoundedRegular(file, 256*1024); err == nil {
		for _, l := range strings.Split(string(raw), "\n") {
			if l != "" {
				before[l] = struct{}{}
			}
		}
	}
	now := make(map[string]struct{}, len(lines))
	for _, l := range lines {
		if l == "" {
			continue
		}
		now[l] = struct{}{}
		if dryRun {
			out.lines = append(out.lines, l)
		} else if _, seen := before[l]; !seen {
			out.lines = append(out.lines, l)
		}
	}
	out.standing = append(out.standing, lines...)
	if dryRun || equalKeySets(now, before) {
		return
	}
	if len(now) == 0 {
		if rmErr := os.Remove(file); rmErr != nil && !os.IsNotExist(rmErr) {
			_ = rmErr
		}
		return
	}
	sorted := make([]string, 0, len(now))
	for l := range now {
		sorted = append(sorted, l)
	}
	slices.Sort(sorted)
	data := []byte(strings.Join(sorted, "\n") + "\n")
	if wErr := writePrivateConfig(file, data); wErr != nil {
		_ = wErr
	}
}

func finishBusyPass(paths Paths, cfg Config, state State, now uint64, keeper Keeper, out *passOutcome) PassResult {
	out.lines = append(out.lines, "another mxtp run is busy with this login's files, so this one changed nothing")
	return finishPass(paths, cfg, state.Clone(), false, nil, now, keeper, out)
}

func finishPass(paths Paths, cfg Config, next State, failed bool, changed *uint64, now uint64, keeper Keeper, out *passOutcome) PassResult {
	allProblems := make([]string, 0, len(out.problems)+len(out.standing))
	allProblems = append(allProblems, out.problems...)
	allProblems = append(allProblems, out.standing...)

	problemItems := make(catalog.LenientProblems, 0, len(allProblems))
	for _, text := range allProblems {
		problemItems = append(problemItems, catalog.ReportedProblem{
			Kind: out.kindOf(text),
			Text: text,
		})
	}

	managedRoots := []string{paths.Sources, paths.BuiltinSkills, paths.BuiltinT3Themes}
	managedRoots = append(managedRoots, cfg.AdoptRoots(paths.Home)...)

	var keptEdits []catalog.KeptCopy
	for _, kp := range keeper.RecentUnder(paths.Sources, catalog.MaxKeptEdits) {
		keptEdits = append(keptEdits, catalog.KeptCopy{
			Original: DisplayPath(paths.Home, kp.Original),
			Copy:     DisplayPath(paths.Home, kp.Copy),
		})
	}
	kept := out.kept
	if len(kept) > catalog.MaxKeptEdits {
		kept = kept[:catalog.MaxKeptEdits]
	}

	ov, ovErr := LoadOverrides(paths.Overrides)
	if ovErr != nil {
		ov = catalog.Overrides{}
	}
	var ovPtr *catalog.Overrides
	if !ov.IsEmpty() {
		ovPtr = &ov
	}

	protoVer := catalog.ProtocolVersion
	clientVer := CurrentVersion()
	rep := catalog.Report{
		Release:                 next.LastApplied,
		At:                      now,
		Harnesses:               BuildHarnessReports(paths.Home, paths.Sources, managedRoots, out.mcp),
		Problems:                allProblems,
		ProblemItems:            problemItems,
		ProtocolVersion:         &protoVer,
		ClientVersion:           &clientVer,
		LastHubOKAt:             next.LastHubOKAt,
		LastContactError:        next.LastContactError,
		Outside:                 BuildOutsideSkills(paths.Home, managedRoots),
		Kept:                    kept,
		KeptEdits:               keptEdits,
		MCPSkipped:              out.mcp.Skipped,
		Overrides:               ovPtr,
		T3OverlayEnabled:        IsT3OverlayEnabledReport(paths),
		MissingRequires:         catalog.SanitizeMissingRequires(out.missingRequires),
		MemoryOutside:           BuildOutsideMemorySummaries(paths, cfg, next),
		CookieDomainsDiscovered: BuildDiscoveredCookieDomains(paths.Home, cfg),
		AgentsDiscovered:        BuildDiscoveredAgents(paths.Home, cfg),
	}

	return PassResult{
		Lines:       out.lines,
		Problems:    out.problems,
		LeftAlone:   out.leftAlone,
		Summary:     out.summary,
		Failed:      failed,
		Changed:     changed,
		State:       next,
		Report:      rep,
		Detail:      out.detail,
		Checkouts:   out.checkouts,
		ArtifactsOn: out.artifactsOn,
	}
}

// ProblemsSaid tracks standing problems across runs in problems-said.json so
// unchanged outages stay quiet in logs.
type ProblemsSaid uint8

const (
	// SaidChanged means the set of standing problems changed and should be printed.
	SaidChanged ProblemsSaid = iota
	// SaidUnchanged means the exact same problems were already printed.
	SaidUnchanged
	// SaidCleared means previously printed problems are now gone.
	SaidCleared
)

// CheckProblemsSaid compares problems against problems-said.json and updates it
// when not a dry run.
func CheckProblemsSaid(paths Paths, problems []string, dryRun bool) ProblemsSaid {
	if dryRun {
		return SaidChanged
	}
	saidPath := filepath.Join(filepath.Dir(paths.State), "problems-said.json")
	var prev []string
	if raw, err := safefs.ReadBoundedRegular(saidPath, 256*1024); err == nil {
		if uErr := json.Unmarshal(raw, &prev); uErr != nil {
			_ = uErr
		}
	}
	if slices.Equal(prev, problems) {
		return SaidUnchanged
	}
	if len(problems) == 0 {
		if rmErr := os.Remove(saidPath); rmErr != nil && !os.IsNotExist(rmErr) {
			_ = rmErr
		}
		if len(prev) > 0 {
			return SaidCleared
		}
		return SaidUnchanged
	}
	if data, err := json.Marshal(problems); err == nil {
		if wErr := writePrivateConfig(saidPath, data); wErr != nil {
			_ = wErr
		}
	}
	return SaidChanged
}

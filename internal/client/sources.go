package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

// ArtifactSource fetches artifact index, manifests, and blobs for the read-only mirror.
type ArtifactSource interface {
	ArtifactIndex(ctx context.Context, etag string) (artifacts.ArtifactIndex, string, bool, error)
	ArtifactManifest(ctx context.Context, slug artifacts.SiteSlug, version artifacts.VersionNo) (artifacts.VersionManifest, error)
	ArtifactBlob(ctx context.Context, id artifacts.BlobID, limit uint64) ([]byte, error)
}

// SourceHub supplies verified tree packs (and optionally artifact mirror reads) from the hub.
type SourceHub interface {
	TreePack(ctx context.Context, key, commit, have string) (io.ReadCloser, error)
	Artifacts() ArtifactSource
}

// Artifacts returns h as an ArtifactSource.
func (h *HubTrees) Artifacts() ArtifactSource {
	return h
}

// NoHub is a SourceHub that fails all tree pack fetches so remotes are used instead.
type NoHub struct{}

// TreePack always returns an error.
func (NoHub) TreePack(context.Context, string, string, string) (io.ReadCloser, error) {
	return nil, errors.New("no hub to fetch from")
}

// Artifacts returns nil.
func (NoHub) Artifacts() ArtifactSource {
	return nil
}

// SourceKey returns the local directory name for a crypto.SourceID.
func SourceKey(id crypto.SourceID) string {
	switch id.Kind {
	case "knowledge":
		return "knowledge"
	case "public_skills", "public-skills":
		return "public-skills"
	case "project":
		return "project-" + id.Name
	default:
		if id.Name != "" {
			return id.Kind + "-" + id.Name
		}
		return id.Kind
	}
}

func sourceLabel(id crypto.SourceID) string {
	switch id.Kind {
	case "knowledge":
		return "the knowledge repo"
	case "public_skills", "public-skills":
		return "the public skills repo"
	case "project":
		return "project " + id.Name
	default:
		return SourceKey(id)
	}
}

func feedsHome(id crypto.SourceID) bool {
	return id.Kind == "knowledge" || id.Kind == "public_skills" || id.Kind == "public-skills"
}

// Copies holds the verified local checkouts prepared for planning and applying.
type Copies struct {
	Dirs     map[string]string
	Problems []string
	Notes    []string
	Kept     []KeptPair
	Refused  string
}

// Recovery describes interrupted source checkouts restored before a pass.
type Recovery struct {
	Lines    []string
	Standing []string
	Kept     []KeptPair
}

// RecoverAll restores any copies moved aside by an interrupted update in sourcesDir.
func RecoverAll(sourcesDir string, keeper Keeper) Recovery {
	var out Recovery
	entries, err := os.ReadDir(sourcesDir)
	if err != nil {
		return out
	}
	keys := make(map[string]struct{})
	for _, entry := range entries {
		name := entry.Name()
		rest, ok := strings.CutPrefix(name, ".")
		if !ok {
			continue
		}
		if base, isRep := strings.CutSuffix(rest, ".reported"); isRep {
			tree := filepath.Join(sourcesDir, "."+base)
			if _, statErr := os.Lstat(tree); os.IsNotExist(statErr) {
				if rmErr := os.Remove(filepath.Join(sourcesDir, name)); rmErr != nil {
					_ = rmErr
				}
			}
			continue
		}
		if idx := strings.LastIndex(rest, ".mixtape-"); idx > 0 {
			keys[rest[:idx]] = struct{}{}
		}
	}
	sortedKeys := make([]string, 0, len(keys))
	for k := range keys {
		sortedKeys = append(sortedKeys, k)
	}
	slices.Sort(sortedKeys)
	for _, k := range sortedKeys {
		dir := filepath.Join(sourcesDir, k)
		recovered := git.Recover(dir, func(changes []git.LocalChange) error {
			kept, keepErr := keepLocalChanges(dir, changes, keeper)
			if keepErr != nil {
				return keepErr
			}
			out.Kept = append(out.Kept, kept...)
			return nil
		})
		for _, r := range recovered {
			switch v := r.(type) {
			case git.RecoveredPutBack:
				out.Lines = append(out.Lines, fmt.Sprintf("put back Mixtape's copy %s that an interrupted update had moved aside", dir))
			case git.RecoveredUndone:
				out.Lines = append(out.Lines, fmt.Sprintf("undid an interrupted update of Mixtape's copy %s; it is as it was before", dir))
			case git.RecoveredLeft:
				recordStanding(&out, v.Path, fmt.Sprintf("an interrupted update left Mixtape's old copy at '%s'. Its contents were kept, but newer files may have been saved there: check, then remove it with `chmod -R u+w '%s' && rm -rf '%s'`", v.Path, v.Path, v.Path))
			case git.RecoveredUnkept:
				recordStanding(&out, v.Path, fmt.Sprintf("a failed update left a new copy at '%s' with files mxtp couldn't keep: save what you need, then remove it with `chmod -R u+w '%s' && rm -rf '%s'`", v.Path, v.Path, v.Path))
			case git.RecoveredFailed:
				recordStanding(&out, v.Path, fmt.Sprintf("an interrupted update left Mixtape's copy at '%s', and it couldn't be put back (%s). Look, then remove it with `chmod -R u+w '%s' && rm -rf '%s'`", v.Path, v.Reason, v.Path, v.Path))
			}
		}
	}
	return out
}

func recordStanding(out *Recovery, treePath, text string) {
	marker := treePath + ".reported"
	if _, err := os.Lstat(marker); os.IsNotExist(err) {
		out.Lines = append(out.Lines, text)
		if writeErr := safefs.WriteAtomicPath(marker, nil, 0o600); writeErr != nil {
			_ = writeErr
		}
	}
	out.Standing = append(out.Standing, text)
}

func alreadyHere(repo *git.Repo, src crypto.Source) (string, bool, error) {
	if repo.HasCommit(src.Commit) {
		got, err := repo.TreeOf(src.Commit)
		if err != nil {
			return "", false, fmt.Errorf("couldn't read %s: %w", sourceLabel(src.ID), err)
		}
		if got != src.Tree {
			return "", false, fmt.Errorf("%s at commit %s has tree %s, but the update pins %s; not using it", sourceLabel(src.ID), src.Commit, got, src.Tree)
		}
		return src.Commit, true, nil
	}
	if head, err := repo.Head(); err == nil && head.Tree == src.Tree {
		return head.Commit, true, nil
	}
	if repo.HasTree(src.Tree) {
		commit, err := repo.CommitForTree(src.Tree)
		if err != nil {
			return "", false, fmt.Errorf("couldn't read %s: %w", sourceLabel(src.ID), err)
		}
		return commit, true, nil
	}
	return "", false, nil
}

func importFromHub(ctx context.Context, repo *git.Repo, src crypto.Source, hub SourceHub) (string, error) {
	key := SourceKey(src.ID)
	have, hasApplied, appErr := repo.AppliedTree()
	if appErr != nil || !hasApplied {
		have = ""
	}
	packReader, err := hub.TreePack(ctx, key, src.Commit, have)
	if err != nil {
		return "", err
	}
	if have != "" {
		name, deltaErr := repo.ImportVerifiedPackOnto(packReader, src.Tree, git.MaxPackBytes, git.DefaultTreeLimits)
		if closeErr := packReader.Close(); closeErr != nil {
			_ = closeErr
		}
		if deltaErr == nil {
			return name, nil
		}
		wholeReader, wholeErr := hub.TreePack(ctx, key, src.Commit, "")
		if wholeErr != nil {
			return "", wholeErr
		}
		defer func() {
			if closeErr := wholeReader.Close(); closeErr != nil {
				_ = closeErr
			}
		}()
		return repo.ImportVerifiedPackNamed(wholeReader, src.Tree, git.MaxPackBytes, git.DefaultTreeLimits)
	}
	defer func() {
		if closeErr := packReader.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	return repo.ImportVerifiedPackNamed(packReader, src.Tree, git.MaxPackBytes, git.DefaultTreeLimits)
}

type fetchedSource struct {
	src    crypto.Source
	repo   *git.Repo
	commit string
	dir    string
	pack   string
	err    error
}

func fetchAndCheckSource(ctx context.Context, src crypto.Source, dir string, hub SourceHub) fetchedSource {
	name := sourceLabel(src.ID)
	repo, err := git.InitOrOpen(dir)
	if err != nil {
		var notRepo *git.NotARepoError
		if errors.As(err, &notRepo) {
			if _, statErr := os.Stat(dir); statErr == nil {
				return fetchedSource{src: src, dir: dir, err: fmt.Errorf("the local copy of %s at %s is only partly there; finish removing it with `chmod -R u+w %s && rm -rf %s` and the next run fetches it again", name, dir, dir, dir)}
			}
		}
		return fetchedSource{src: src, dir: dir, err: fmt.Errorf("couldn't open %s's copy: %w", name, err)}
	}
	if commit, ok, chkErr := alreadyHere(repo, src); chkErr != nil {
		return fetchedSource{src: src, dir: dir, err: chkErr}
	} else if ok {
		return fetchedSource{src: src, repo: repo, commit: commit, dir: dir}
	}

	packName, hubErr := importFromHub(ctx, repo, src, hub)
	if hubErr == nil {
		commit, ok, chkErr := alreadyHere(repo, src)
		if chkErr != nil {
			return fetchedSource{src: src, dir: dir, err: chkErr}
		}
		if !ok {
			return fetchedSource{src: src, dir: dir, err: fmt.Errorf("%s from the hub can't be read back", name)}
		}
		return fetchedSource{src: src, repo: repo, commit: commit, dir: dir, pack: packName}
	}

	if src.Remote == nil || *src.Remote == "" {
		return fetchedSource{src: src, dir: dir, err: fmt.Errorf("couldn't fetch %s from the hub (%w), and the update names no remote for it; not using it", name, hubErr)}
	}
	if setErr := repo.SetOrigin(*src.Remote); setErr != nil {
		return fetchedSource{src: src, dir: dir, err: fmt.Errorf("couldn't fetch %s from the hub (%w) or from its remote: %w", name, hubErr, setErr)}
	}
	if fetchErr := repo.FetchCommit(src.Commit); fetchErr != nil {
		return fetchedSource{src: src, dir: dir, err: fmt.Errorf("couldn't fetch %s from the hub (%w) or from its remote: %w", name, hubErr, fetchErr)}
	}
	commit, ok, chkErr := alreadyHere(repo, src)
	if chkErr != nil {
		return fetchedSource{src: src, dir: dir, err: chkErr}
	}
	if !ok {
		return fetchedSource{src: src, dir: dir, err: fmt.Errorf("couldn't fetch %s from the hub (%w) or from its remote: it doesn't have commit %s", name, hubErr, src.Commit)}
	}
	if valErr := repo.ValidateTree(src.Tree, git.DefaultTreeLimits); valErr != nil {
		return fetchedSource{src: src, dir: dir, err: fmt.Errorf("%s from its remote isn't safe to check out: %w", name, valErr)}
	}
	return fetchedSource{src: src, repo: repo, commit: commit, dir: dir}
}

func keepLocalChanges(dir string, changes []git.LocalChange, keeper Keeper) ([]KeptPair, error) {
	var kept []KeptPair
	for _, ch := range changes {
		original := filepath.Join(dir, filepath.FromSlash(ch.Path))
		shown := DisplayPath(keeper.Home(), original)
		var copyPath string
		var err error
		switch c := ch.Content.(type) {
		case git.InGitContent:
			copyPath, err = keeper.File(original, c.Bytes, c.Executable)
		case git.OnDiskContent:
			info, lerr := os.Lstat(c.Path)
			if lerr != nil {
				err = fmt.Errorf("it was listed but can't be read (%w)", lerr)
			} else if info.Mode()&fs.ModeSymlink != 0 {
				folder := DisplayPath(keeper.Home(), filepath.Dir(original))
				return nil, fmt.Errorf("%s is a link or a special file, which mxtp can't copy: remove it (`chmod u+w %s && rm %s`) and the next run updates the copy", shown, folder, shown)
			} else if info.IsDir() {
				tree, tErr := store.ReadTree(c.Path)
				if tErr != nil {
					err = tErr
				} else {
					copyPath, err = keeper.Folder(original, tree)
				}
			} else if info.Mode().IsRegular() {
				data, rErr := safefs.ReadBoundedRegular(c.Path, 1024*1024)
				if rErr != nil {
					err = rErr
				} else {
					copyPath, err = keeper.File(original, data, info.Mode().Perm()&0o111 != 0)
				}
			} else {
				folder := DisplayPath(keeper.Home(), filepath.Dir(original))
				return nil, fmt.Errorf("%s is a link or a special file, which mxtp can't copy: remove it (`chmod u+w %s && rm %s`) and the next run updates the copy", shown, folder, shown)
			}
		default:
			err = errors.New("unsupported local change content")
		}
		if err != nil {
			return nil, fmt.Errorf("%s couldn't be kept (%w); move it out of Mixtape's copy to let mxtp update it", shown, err)
		}
		kept = append(kept, KeptPair{Original: original, Copy: copyPath})
	}
	return kept, nil
}

// SyncSources fetches, verifies, and checks out all sources in rel into sourcesDir.
func SyncSources(ctx context.Context, rel ApplicableRelease, sourcesDir string, hub SourceHub, keeper Keeper) Copies {
	return SyncSourcesWith(ctx, rel, sourcesDir, hub, keeper, ColdWarm(), false)
}

// SyncSourcesWith performs SyncSources using warm cache hints when appliedBefore is true.
func SyncSourcesWith(ctx context.Context, rel ApplicableRelease, sourcesDir string, hub SourceHub, keeper Keeper, warm *Warm, appliedBefore bool) Copies {
	manifest := rel.Manifest()
	digest := rel.DigestHex()
	copies := Copies{Dirs: make(map[string]string, len(manifest.Sources))}

	type todoItem struct {
		src crypto.Source
		dir string
	}
	var todo []todoItem
	for _, src := range manifest.Sources {
		key := SourceKey(src.ID)
		dir := filepath.Join(sourcesDir, key)
		if appliedBefore && warm.CopyUnchanged(key, dir, digest, src.Tree) {
			copies.Dirs[key] = dir
		} else {
			todo = append(todo, todoItem{src: src, dir: dir})
		}
	}

	results := make([]fetchedSource, len(todo))
	if len(todo) < 2 {
		for i, item := range todo {
			results[i] = fetchAndCheckSource(ctx, item.src, item.dir, hub)
		}
	} else {
		var wg sync.WaitGroup
		sem := make(chan struct{}, 4)
		for i, item := range todo {
			wg.Add(1)
			go func(idx int, it todoItem) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				results[idx] = fetchAndCheckSource(ctx, it.src, it.dir, hub)
			}(i, item)
		}
		wg.Wait()
	}

	var ready []fetchedSource
	var refused string
	for _, res := range results {
		if res.err != nil {
			if feedsHome(res.src.ID) {
				if refused == "" {
					refused = res.err.Error()
				}
			} else if refused == "" {
				copies.Problems = append(copies.Problems, res.err.Error())
			}
			continue
		}
		ready = append(ready, res)
	}
	if refused != "" {
		for _, r := range ready {
			if r.pack != "" && r.repo != nil {
				if dropErr := r.repo.DropPack(r.pack); dropErr != nil {
					_ = dropErr
				}
			}
		}
		for _, it := range todo {
			warm.ForgetCopy(SourceKey(it.src.ID))
		}
		copies.Dirs = make(map[string]string)
		copies.Refused = refused
		return copies
	}

	for _, r := range ready {
		key := SourceKey(r.src.ID)
		before := warm.BeforeCheck(r.dir)
		coErr := r.repo.CheckoutDetached(r.commit, func(changes []git.LocalChange) error {
			kept, keepErr := keepLocalChanges(r.dir, changes, keeper)
			if keepErr != nil {
				return keepErr
			}
			copies.Kept = append(copies.Kept, kept...)
			return nil
		})
		if coErr != nil {
			warm.ForgetCopy(key)
			msg := fmt.Errorf("couldn't check out %s: %w", sourceLabel(r.src.ID), coErr).Error()
			if feedsHome(r.src.ID) {
				copies.Refused = msg
				return copies
			}
			copies.Problems = append(copies.Problems, msg)
			continue
		}
		warm.Checked(key, r.dir, before, digest, r.commit, r.src.Tree)
		copies.Dirs[key] = r.dir
	}
	return copies
}

// ExistingSources inspects existing local copies for a dry-run pass, fetching
// missing home-feeding sources so the first dry-run can show a complete plan.
func ExistingSources(ctx context.Context, rel ApplicableRelease, sourcesDir string, hub SourceHub, keeper Keeper) (Copies, []string) {
	manifest := rel.Manifest()
	copies := Copies{Dirs: make(map[string]string, len(manifest.Sources))}
	var notes []string
	for _, src := range manifest.Sources {
		key := SourceKey(src.ID)
		dir := filepath.Join(sourcesDir, key)
		if repo, err := git.Open(dir); err == nil {
			if head, hErr := repo.Head(); hErr == nil && head.Tree != src.Tree {
				notes = append(notes, fmt.Sprintf("the local copy of %s isn't at this update's commit yet; this plan uses it as it stands", sourceLabel(src.ID)))
			}
			if changes, cErr := repo.LocalChanges(src.Commit); cErr == nil && len(changes) > 0 {
				names := make([]string, len(changes))
				for i, ch := range changes {
					names[i] = ch.Path
				}
				word := fmt.Sprintf("%d files", len(names))
				if len(names) == 1 {
					word = "1 file"
				}
				notes = append(notes, fmt.Sprintf("would keep %s edited on this machine in Mixtape's copy of %s before updating it: %s", word, sourceLabel(src.ID), strings.Join(names, ", ")))
			}
			copies.Dirs[key] = dir
			continue
		}
		if !feedsHome(src.ID) {
			notes = append(notes, fmt.Sprintf("%s has no local copy yet; a real run fetches it first", sourceLabel(src.ID)))
			continue
		}
		fetched := fetchAndCheckSource(ctx, src, dir, hub)
		if fetched.err != nil {
			copies.Problems = append(copies.Problems, fetched.err.Error())
			continue
		}
		coErr := fetched.repo.CheckoutDetached(fetched.commit, func(changes []git.LocalChange) error {
			kept, keepErr := keepLocalChanges(dir, changes, keeper)
			if keepErr != nil {
				return keepErr
			}
			copies.Kept = append(copies.Kept, kept...)
			return nil
		})
		if coErr != nil {
			copies.Problems = append(copies.Problems, coErr.Error())
			continue
		}
		notes = append(notes, fmt.Sprintf("fetched %s to plan from; agents use it only once a real run links it", sourceLabel(src.ID)))
		copies.Dirs[key] = dir
	}
	return copies, notes
}

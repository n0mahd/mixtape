package client

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// PreviewResult describes what an unapplied release would change on this machine.
type PreviewResult struct {
	Headline string
	Lines    []string
	Problems []string
}

var previewMu sync.Mutex

// PreviewManifest checks out manifest's pinned knowledge/public-skills commits into
// paths.Preview (never touching paths.Sources or agent folders), runs PlanMachine,
// rebases all planned paths back to paths.Sources, and drops no-op actions.
func PreviewManifest(ctx context.Context, paths Paths, cfg Config, manifest crypto.Manifest, httpClient *HubHTTPClient) (PreviewResult, error) {
	previewMu.Lock()
	defer previewMu.Unlock()

	if httpClient == nil {
		httpClient = defaultHubHTTP
	}
	hub := &HubTrees{Hub: cfg.Hub, Token: cfg.Token, HTTP: httpClient}
	dirs, err := checkoutPreviewSources(ctx, paths, manifest, hub)
	if err != nil {
		return PreviewResult{}, err
	}

	knowledgeDir := dirs["knowledge"]
	publicDir := dirs["public-skills"]
	desired := ReadDesired(knowledgeDir, publicDir)
	problems := append([]string(nil), desired.Problems...)
	problems = append(problems, AddBuiltins(paths, &desired, false)...)

	if ov, ovErr := LoadOverrides(paths.Overrides); ovErr != nil {
		problems = append(problems, fmt.Sprintf("%v; nothing is turned off on this machine", ovErr))
	} else {
		ApplyOverrides(ov, &desired)
	}

	skipped := desired.KeepWhatRunsHere(paths.Home, cfg.Machine)
	problems = append(problems, skipped...)

	if desired.MCP != nil {
		desired.MCP.Machine = cfg.Machine
		if GatewayPresent(paths.Home) {
			desired.MCP.Access = &GatewayAccess{
				Base: GatewayBase(cfg.Hub),
				Dir:  filepath.Join(paths.Home, GatewayDir),
			}
		}
	}

	roots := []string{
		paths.Preview,
		paths.Sources,
		filepath.Join(paths.Sources, "knowledge"),
		paths.BuiltinSkills,
		paths.BuiltinT3Themes,
	}
	roots = append(roots, cfg.AdoptRoots(paths.Home)...)

	checkouts := DiscoverCheckouts(cfg.ProjectRootPaths(paths.Home), manifest.Projects)
	plan := PlanMachine(paths.Home, desired, roots, checkouts, filepath.Dir(paths.State))
	problems = append(problems, plan.Conflicts...)

	rebased := make([]Action, 0, len(plan.Actions))
	for _, act := range plan.Actions {
		if r, ok := rebasePreviewAction(paths.Home, act, paths.Preview, paths.Sources); ok {
			rebased = append(rebased, r)
		}
	}
	lines := make([]string, 0, len(rebased))
	for _, act := range rebased {
		lines = append(lines, sentenceCase(act.Description))
	}
	return PreviewResult{
		Headline: previewHeadline(manifest.Number, rebased),
		Lines:    lines,
		Problems: problems,
	}, nil
}

func checkoutPreviewSources(ctx context.Context, paths Paths, manifest crypto.Manifest, hub SourceHub) (map[string]string, error) {
	dirs := make(map[string]string)
	for _, src := range manifest.Sources {
		if !feedsHome(src.ID) {
			continue
		}
		key := SourceKey(src.ID)
		what := previewSourceLabel(src.ID)
		realDir := filepath.Join(paths.Sources, key)
		prevDir := filepath.Join(paths.Preview, key)

		if err := safefs.CheckNoSymlinksAlong(paths.Preview); err != nil {
			return nil, fmt.Errorf("refusing to use preview directory %s: %w", paths.Preview, err)
		}
		if err := safefs.CheckNoSymlinksAlong(prevDir); err != nil {
			return nil, fmt.Errorf("refusing to use preview directory %s: %w", prevDir, err)
		}

		repo, err := git.InitOrOpen(prevDir)
		if err != nil {
			return nil, fmt.Errorf("couldn't fetch %s: %w", what, err)
		}

		commit, err := existingPreviewCommit(repo, src.Commit, src.Tree, what)
		if err != nil {
			return nil, err
		}
		if commit == "" {
			if info, stErr := os.Stat(filepath.Join(realDir, ".git")); stErr == nil && info.IsDir() {
				if fetchErr := repo.FetchFrom(realDir, src.Commit); fetchErr != nil {
					_ = fetchErr
				}
			}
			commit, err = existingPreviewCommit(repo, src.Commit, src.Tree, what)
			if err != nil {
				return nil, err
			}
		}
		if commit == "" {
			var hubErr error
			if hub != nil {
				pack, pErr := hub.TreePack(ctx, key, src.Commit, "")
				if pErr != nil {
					hubErr = pErr
				} else {
					impErr := repo.ImportVerifiedPack(pack, src.Tree, git.MaxPackBytes, git.DefaultTreeLimits)
					if closeErr := pack.Close(); closeErr != nil {
						_ = closeErr
					}
					if impErr != nil {
						hubErr = impErr
					} else {
						commit, err = existingPreviewCommit(repo, src.Commit, src.Tree, what)
						if err != nil {
							return nil, err
						}
					}
				}
			}
			if commit == "" {
				if src.Remote != nil && *src.Remote != "" {
					if fErr := repo.FetchFrom(*src.Remote, src.Commit); fErr != nil {
						return nil, fmt.Errorf("couldn't fetch %s: %w", what, fErr)
					}
					gotTree, tErr := repo.TreeOf(src.Commit)
					if tErr != nil {
						return nil, fmt.Errorf("couldn't fetch %s: %w", what, tErr)
					}
					if gotTree != src.Tree {
						return nil, fmt.Errorf("%s at commit %s has tree %s, but the update pins %s; it can't be shown", what, src.Commit, gotTree, src.Tree)
					}
					commit = src.Commit
				} else {
					why := "it can't be read back"
					if hubErr != nil {
						why = hubErr.Error()
					}
					return nil, fmt.Errorf("couldn't fetch %s from the hub (%s), and the update names no remote for it", what, why)
				}
			}
		}

		if err := safefs.CheckNoSymlinksAlong(paths.Preview); err != nil {
			return nil, fmt.Errorf("refusing to use preview directory %s: %w", paths.Preview, err)
		}
		if err := safefs.CheckNoSymlinksAlong(prevDir); err != nil {
			return nil, fmt.Errorf("refusing to use preview directory %s: %w", prevDir, err)
		}
		if err := repo.CheckoutDetached(commit, func([]git.LocalChange) error { return nil }); err != nil {
			return nil, fmt.Errorf("couldn't fetch %s: %w", what, err)
		}
		dirs[key] = prevDir
	}
	return dirs, nil
}

func existingPreviewCommit(repo *git.Repo, commit, tree, what string) (string, error) {
	if repo.HasCommit(commit) {
		got, err := repo.TreeOf(commit)
		if err != nil {
			return "", fmt.Errorf("couldn't read %s: %w", what, err)
		}
		if got != tree {
			return "", fmt.Errorf("%s at commit %s has tree %s, but the update pins %s; it can't be shown", what, commit, got, tree)
		}
		return commit, nil
	}
	if head, err := repo.Head(); err == nil && head.Tree == tree {
		return head.Commit, nil
	}
	if repo.HasTree(tree) {
		c, err := repo.CommitForTree(tree)
		if err != nil {
			return "", fmt.Errorf("couldn't read %s: %w", what, err)
		}
		return c, nil
	}
	return "", nil
}

func previewSourceLabel(id crypto.SourceID) string {
	switch id.Kind {
	case "knowledge":
		return "the knowledge repo"
	case "public-skills":
		return "the public skills repo"
	default:
		return "a project"
	}
}

func movePreviewPath(p, from, to string) string {
	cleanP := filepath.Clean(p)
	cleanFrom := filepath.Clean(from)
	if cleanP == cleanFrom {
		return filepath.Clean(to)
	}
	prefix := cleanFrom + string(filepath.Separator)
	if rest, ok := strings.CutPrefix(cleanP, prefix); ok {
		return filepath.Join(to, rest)
	}
	return p
}

func rebasePreviewAction(home string, act Action, from, to string) (Action, bool) {
	fromDisplay := DisplayPath(home, from)
	toDisplay := DisplayPath(home, to)

	out := act
	out.Path = movePreviewPath(act.Path, from, to)
	if act.Target != "" {
		out.Target = movePreviewPath(act.Target, from, to)
	}
	if len(act.Bytes) > 0 {
		out.Bytes = bytes.ReplaceAll(act.Bytes, []byte(from), []byte(to))
	}
	out.Description = strings.ReplaceAll(act.Description, fromDisplay, toDisplay)
	out.Description = strings.ReplaceAll(out.Description, from, to)

	switch out.Kind {
	case ActionSymlink:
		if cur, err := os.Readlink(out.Path); err == nil && filepath.Clean(cur) == filepath.Clean(out.Target) {
			return Action{}, false
		}
		return out, true
	case ActionWriteFile:
		if info, err := os.Lstat(out.Path); err == nil && info.Mode().IsRegular() {
			if cur, rErr := safefs.ReadBoundedRegular(out.Path, 4*1024*1024); rErr == nil && bytes.Equal(cur, out.Bytes) {
				return Action{}, false
			}
		}
		return out, true
	case ActionRemoveLink, ActionRemoveFile:
		return out, true
	default:
		return out, true
	}
}

func sentenceCase(text string) string {
	if text == "" {
		return ""
	}
	runes := []rune(text)
	runes[0] = unicode.ToUpper(runes[0])
	s := string(runes)
	if !strings.HasSuffix(s, ".") {
		s += "."
	}
	return s
}

func previewHeadline(number uint64, actions []Action) string {
	var links, repoints, removes, writes, keeps int
	for _, a := range actions {
		if a.KeepBefore {
			keeps++
		}
		switch a.Kind {
		case ActionSymlink:
			if strings.HasPrefix(a.Description, "repoint ") {
				repoints++
			} else {
				links++
			}
		case ActionRemoveLink, ActionRemoveFile:
			removes++
		case ActionWriteFile:
			writes++
		}
	}
	var parts []string
	addCount := func(n int, one, many string) {
		if n == 1 {
			parts = append(parts, "1 "+one)
		} else if n > 1 {
			parts = append(parts, fmt.Sprintf("%d %s", n, many))
		}
	}
	addCount(links, "new link", "new links")
	addCount(repoints, "link moved", "links moved")
	addCount(removes, "link or file removed", "links or files removed")
	addCount(writes, "file rewritten", "files rewritten")
	if len(parts) == 0 {
		return fmt.Sprintf("Update %d would change nothing on this machine.", number)
	}
	what := parts[0]
	if len(parts) > 1 {
		what = strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
	}
	kept := "; nothing of yours would be deleted"
	if keeps == 1 {
		kept = "; mxtp would keep a copy of what it replaces first"
	} else if keeps > 1 {
		kept = "; mxtp would keep a copy of each thing it replaces first"
	}
	return fmt.Sprintf("Update %d would make %s here%s.", number, what, kept)
}

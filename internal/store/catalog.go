//go:build unix

package store

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/scan"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	catalogMaxFileBytes     int64 = 1024 * 1024
	catalogMaxListedFiles         = 200
	catalogMaxMemoryPages         = 5000
	catalogMaxSkillsPerHome       = 2000
	catalogMaxSnapshotBytes int64 = 64 * 1024 * 1024
	catalogMaxDepth               = 4
	skillFilesBudget        int64 = 4 * 1024 * 1024
)

// ParseSkillFrontmatter parses a SKILL.md's frontmatter the same way LoadCatalog
// does (accepting unquoted colons in plain YAML values).
func ParseSkillFrontmatter(text string) (catalog.SkillFrontmatter, error) {
	fm, hasFM, _, err := catalog.SplitFrontmatter(text)
	if err != nil {
		return catalog.SkillFrontmatter{}, err
	}
	if !hasFM || strings.TrimSpace(string(fm)) == "" {
		return catalog.SkillFrontmatter{}, nil
	}
	m, yErr := parseYAMLMappingLenient(string(fm))
	if yErr != nil {
		return catalog.SkillFrontmatter{}, fmt.Errorf("frontmatter isn't valid YAML: %w", yErr)
	}
	return skillFrontmatterFromYAML(m), nil
}

// LoadCatalog reads everything in sources without using a cache. Unreadable items
// become Problems alongside everything that did load.
func LoadCatalog(sources Sources) catalog.StoreCatalog {
	return LoadCatalogWith(sources, nil)
}

// LoadCatalogWith reads everything in sources, reusing content scanner answers
// from cache when non-nil (for hub page snapshots only; release building and
// pre-send review always call LoadCatalog).
func LoadCatalogWith(sources Sources, cache *ReadCache) catalog.StoreCatalog {
	r := &catalogReader{
		sources: sources,
		cache:   cache,
	}

	if knowledge, ok := r.openRoot(sources.Knowledge); ok {
		r.loadInstruction(knowledge, sources.Knowledge, "AGENTS.md", kernel.GlobalScope())
		r.loadSkills(knowledge, sources.Knowledge, "skills", catalog.PrivateHome())
		r.loadMemory(knowledge, sources.Knowledge, "memory", kernel.GlobalScope(), nil)
		r.loadHooks(knowledge, sources.Knowledge, "hooks", kernel.GlobalScope())
		r.loadMCP(knowledge, sources.Knowledge)
		closeQuiet(knowledge)

		workspaces, wsProblems := loadWorkspacesWith(sources.Knowledge, r.sources.Display, r.cache, &r.bytes, catalogMaxSnapshotBytes)
		r.cat.Workspaces = append(r.cat.Workspaces, workspaces...)
		r.cat.Problems = append(r.cat.Problems, wsProblems...)

		routinesList, rtProblems := loadRoutinesWith(sources.Knowledge, r.sources.Display, r.cache, &r.bytes, catalogMaxSnapshotBytes)
		r.cat.Routines = append(r.cat.Routines, routinesList...)
		r.cat.Problems = append(r.cat.Problems, rtProblems...)

		placements, _, pErr := ReadPlacements(sources.Knowledge)
		if pErr == nil {
			r.cat.Placements = placements
		} else {
			msg := pErr.Error()
			r.cat.PlacementsError = &msg
			r.problem(filepath.Join(sources.Knowledge, filepath.FromSlash(catalog.PlacementsFile)), msg)
		}
	}

	if sources.PublicSkills != "" {
		if pub, ok := r.openRoot(sources.PublicSkills); ok {
			r.loadSkills(pub, sources.PublicSkills, ".", catalog.PublicHome())
			closeQuiet(pub)
		}
	}

	for _, project := range sources.Projects {
		claudeMem := harness.ClaudeProjectMemory(sources.Home, project.Root)
		if memDir, err := safefs.OpenRoot(claudeMem); err == nil {
			scope := kernel.ProjectScope(project.Name)
			cc := kernel.HarnessClaudeCode
			r.loadMemory(memDir, claudeMem, ".", scope, &cc)
			closeQuiet(memDir)
		}
		dir, ok := r.openRoot(project.Root)
		if !ok {
			continue
		}
		scope := kernel.ProjectScope(project.Name)
		for _, file := range [...]string{"AGENTS.md", "CLAUDE.md"} {
			r.loadInstruction(dir, project.Root, file, scope)
		}
		r.loadSkills(dir, project.Root, ".agents/skills", catalog.ProjectHome(project.Name))
		r.loadHooks(dir, project.Root, ".agents/hooks", scope)
		closeQuiet(dir)
	}

	r.flagAll()
	markShadowedSkills(&r.cat)
	r.cat.Sort()
	return r.cat
}

// AnnotateSkillSkips marks skills whose declared `requires` CLIs are not found by
// lookup (e.g. exec.LookPath) with a muted skip note without polluting Problems.
func AnnotateSkillSkips(cat *catalog.StoreCatalog, hasBin func(string) bool) {
	if cat == nil || hasBin == nil {
		return
	}
	for i := range cat.Skills {
		s := &cat.Skills[i]
		if s.Skipped != nil || len(s.Requires) == 0 {
			continue
		}
		var missing []string
		for _, bin := range s.Requires {
			if !hasBin(bin) {
				missing = append(missing, bin)
			}
		}
		if len(missing) > 0 {
			msg := "Requires " + strings.Join(missing, ", ")
			s.Skipped = &msg
		}
	}
}

func markShadowedSkills(cat *catalog.StoreCatalog) {
	for _, skill := range cat.Skills {
		if skill.Home.Kind != catalog.SkillHomePrivate && skill.Home.Kind != catalog.SkillHomePublic {
			continue
		}
		only := cat.Placements.Of(skill.Home, skill.Name).OnlyProjects
		if only == nil {
			continue
		}
		var own []string
		for _, p := range *only {
			for _, s := range cat.Skills {
				if s.Name == skill.Name && s.Home.Kind == catalog.SkillHomeProject && s.Home.Project == p {
					own = append(own, string(p))
					break
				}
			}
		}
		if len(own) == 0 {
			continue
		}
		var msg string
		if len(own) == 1 && len(*only) == 1 {
			msg = fmt.Sprintf("%s has its own %s skill, so this global one is used nowhere", own[0], skill.Name)
		} else {
			verb := "have"
			if len(own) == 1 {
				verb = "has"
			}
			msg = fmt.Sprintf("%s %s their own %s skill, so this global one isn't used there", strings.Join(own, ", "), verb, skill.Name)
		}
		cat.Problems = append(cat.Problems, catalog.Problem{
			Path:    strings.TrimSuffix(skill.Path, "/SKILL.md"),
			Message: msg,
		})
	}
}

type scanJobKind uint8

const (
	scanJobText scanJobKind = iota + 1
	scanJobFile
	scanJobReady
)

type scanJob struct {
	kind   scanJobKind
	text   string
	format scan.Format
	file   string
	hasF   bool
	path   string
	key    PathKey
	seenNS int64
	bytes  []byte
	ready  []scan.Flag
}

func (j scanJob) run(cache *ReadCache) []scan.Flag {
	tag := func(flags []scan.Flag) []scan.Flag {
		if !j.hasF {
			return flags
		}
		out := make([]scan.Flag, len(flags))
		for i, fl := range flags {
			out[i] = fl.InFile(j.file)
		}
		return out
	}
	switch j.kind {
	case scanJobText:
		var flags []scan.Flag
		if cache != nil {
			flags = cache.Scan(j.text, j.format)
		} else {
			flags = scan.Scan(j.text, j.format)
		}
		return tag(flags)
	case scanJobFile:
		var flags []scan.Flag
		if cache != nil {
			flags = cache.ScanFile(j.path, j.key, j.seenNS, j.bytes, j.format)
		} else if utf8.Valid(j.bytes) {
			flags = scan.Scan(string(j.bytes), j.format)
		}
		return tag(flags)
	case scanJobReady:
		return slices.Clone(j.ready)
	}
	return nil
}

type jobRange struct {
	start int
	end   int
}

func runScanJobs(jobs []scanJob, cache *ReadCache) [][]scan.Flag {
	n := len(jobs)
	results := make([][]scan.Flag, n)
	workers := min(runtime.GOMAXPROCS(0), 8, n/4+1)
	if workers <= 1 {
		for i, job := range jobs {
			results[i] = job.run(cache)
		}
		return results
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1) - 1)
				if i >= n {
					return
				}
				results[i] = jobs[i].run(cache)
			}
		}()
	}
	wg.Wait()
	return results
}

type catalogReader struct {
	sources Sources
	cat     catalog.StoreCatalog
	bytes   int64
	cache   *ReadCache
	jobs    []scanJob
	insRng  []jobRange
	skRng   []jobRange
	memRng  []jobRange
	hkRng   []jobRange
}

func (r *catalogReader) flagAll() {
	results := runScanJobs(r.jobs, r.cache)
	collect := func(rng jobRange) []scan.Flag {
		var out []scan.Flag
		for i := rng.start; i < rng.end; i++ {
			out = append(out, results[i]...)
		}
		return out
	}
	for i, rng := range r.insRng {
		r.cat.Instructions[i].Flags = collect(rng)
	}
	for i, rng := range r.skRng {
		r.cat.Skills[i].Flags = collect(rng)
	}
	for i, rng := range r.memRng {
		r.cat.Memory[i].Flags = collect(rng)
	}
	for i, rng := range r.hkRng {
		r.cat.Hooks[i].Flags = collect(rng)
	}
	r.jobs = nil
}

func (r *catalogReader) scanLater(text string, format scan.Format, file string, hasFile bool) {
	r.jobs = append(r.jobs, scanJob{
		kind:   scanJobText,
		text:   text,
		format: format,
		file:   file,
		hasF:   hasFile,
	})
}

func (r *catalogReader) problem(path, message string) {
	r.cat.Problems = append(r.cat.Problems, catalog.Problem{
		Path:    r.sources.Display(path),
		Message: message,
	})
}

func (r *catalogReader) openRoot(root string) (*safefs.Root, bool) {
	d, err := safefs.OpenRoot(root)
	if err != nil {
		r.problem(root, fmt.Sprintf("can't open: %s", err))
		return nil, false
	}
	return d, true
}

func (r *catalogReader) openSub(dir *safefs.Root, root, rel string) (*safefs.Root, bool) {
	if rel == "." {
		d, err := safefs.OpenRoot(root)
		if err != nil {
			return nil, false
		}
		return d, true
	}
	sub, err := dir.OpenRoot(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false
		}
		r.problem(filepath.Join(root, filepath.FromSlash(rel)), fmt.Sprintf("can't open: %s", describeRootErr(err)))
		return nil, false
	}
	return sub, true
}

type readStatus uint8

const (
	readOK readStatus = iota + 1
	readMissing
	readFailed
)

func (r *catalogReader) tryRead(dir *safefs.Root, rootPath, shown, rel string) (string, readStatus) {
	info, err := dir.Stat(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if _, lErr := dir.Lstat(rel); errors.Is(lErr, os.ErrNotExist) {
				return "", readMissing
			}
		}
		r.problem(shown, fmt.Sprintf("can't read: %s", describeRootErr(err)))
		return "", readFailed
	}
	if info.Size() > catalogMaxFileBytes {
		r.problem(shown, fmt.Sprintf("skipped: larger than %d bytes", catalogMaxFileBytes))
		return "", readFailed
	}
	if !info.Mode().IsRegular() {
		r.problem(shown, "skipped: not a regular file")
		return "", readFailed
	}
	if reason, bad := hiddenLinkTarget(rootPath, rel); bad {
		r.problem(shown, reason)
		return "", readFailed
	}
	if r.bytes > catalogMaxSnapshotBytes {
		r.problem(shown, "skipped: the store is over Mixtape's read budget")
		return "", readFailed
	}
	f, openErr := dir.OpenFile(rel, os.O_RDONLY, 0)
	if openErr != nil {
		r.problem(shown, fmt.Sprintf("can't read: %s", describeRootErr(openErr)))
		return "", readFailed
	}
	data, tooBig, readErr := readAllCapped(f, catalogMaxFileBytes)
	closeQuiet(f)
	if readErr != nil {
		r.problem(shown, fmt.Sprintf("can't read: %s", describeRootErr(readErr)))
		return "", readFailed
	}
	if tooBig {
		r.problem(shown, fmt.Sprintf("skipped: larger than %d bytes", catalogMaxFileBytes))
		return "", readFailed
	}
	if !utf8.Valid(data) {
		r.problem(shown, "can't read: file is not UTF-8")
		return "", readFailed
	}
	r.bytes += int64(len(data))
	return string(data), readOK
}

func (r *catalogReader) readText(dir *safefs.Root, rootPath, shown, rel string) (string, bool) {
	text, st := r.tryRead(dir, rootPath, shown, rel)
	return text, st == readOK
}

func (r *catalogReader) loadInstruction(dir *safefs.Root, root, file string, scope kernel.Scope) {
	shown := filepath.Join(root, file)
	text, ok := r.readText(dir, root, shown, file)
	if !ok {
		return
	}
	start := len(r.jobs)
	r.scanLater(text, scan.FormatMarkdown, "", false)
	r.insRng = append(r.insRng, jobRange{start: start, end: len(r.jobs)})
	r.cat.Instructions = append(r.cat.Instructions, catalog.InstructionFile{
		Scope:    scope,
		FileName: file,
		Path:     r.sources.Display(shown),
		Body:     kernel.NewUntrusted(kernel.Markdown(text)),
	})
}

type dirEntryKind uint8

const (
	dirEntryDir dirEntryKind = iota
	dirEntryFile
	dirEntrySymlink
)

type listedEntry struct {
	name string
	kind dirEntryKind
}

func (r *catalogReader) listVisible(dir *safefs.Root, shown string) []listedEntry {
	f, err := dir.OpenFile(".", os.O_RDONLY, 0)
	if err != nil {
		r.problem(shown, fmt.Sprintf("can't list: %s", describeRootErr(err)))
		return nil
	}
	entries, err := f.ReadDir(-1)
	closeQuiet(f)
	if err != nil {
		r.problem(shown, fmt.Sprintf("can't list: %s", describeRootErr(err)))
		return nil
	}
	var out []listedEntry
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		typ := e.Type()
		var kind dirEntryKind
		switch {
		case typ&os.ModeSymlink != 0:
			kind = dirEntrySymlink
		case typ.IsDir():
			kind = dirEntryDir
		default:
			kind = dirEntryFile
		}
		out = append(out, listedEntry{name: name, kind: kind})
	}
	slices.SortFunc(out, func(a, b listedEntry) int {
		return strings.Compare(a.name, b.name)
	})
	return out
}

func (r *catalogReader) walkFiles(dir *safefs.Root, shown, prefix string, depth, limit int, mdLinks bool, out *[]string) {
	for _, entry := range r.listVisible(dir, shown) {
		if len(*out) >= limit {
			return
		}
		rel := entry.name
		if prefix != "" {
			rel = prefix + "/" + entry.name
		}
		switch entry.kind {
		case dirEntryFile:
			*out = append(*out, rel)
		case dirEntrySymlink:
			if mdLinks && strings.HasSuffix(entry.name, ".md") {
				*out = append(*out, rel)
			}
		case dirEntryDir:
			if depth+1 < catalogMaxDepth {
				subShown := filepath.Join(shown, entry.name)
				if sub, ok := r.openSub(dir, shown, entry.name); ok {
					r.walkFiles(sub, subShown, rel, depth+1, limit, mdLinks, out)
					closeQuiet(sub)
				}
			}
		}
	}
}

func (r *catalogReader) loadSkills(dir *safefs.Root, root, rel string, home catalog.SkillHome) {
	skills, ok := r.openSub(dir, root, rel)
	if !ok {
		return
	}
	defer closeQuiet(skills)

	base := root
	if rel != "." {
		base = filepath.Join(root, filepath.FromSlash(rel))
	}
	var placedSkillRoots []string
	if home.Kind == catalog.SkillHomeProject {
		placedSkillRoots = clientPlacedSkillRootDirs(r.sources.Home)
	}
	var (
		trackedLoaded bool
		tracked       []string
		trackedErr    error
	)
	count := 0
	for _, entry := range r.listVisible(skills, base) {
		shown := filepath.Join(base, entry.name)
		switch entry.kind {
		case dirEntrySymlink:
			if home.Kind == catalog.SkillHomeProject {
				if IsManagedSkillSymlink(base, entry.name, placedSkillRoots) {
					continue
				}
				if !trackedLoaded {
					tracked, trackedErr = ReadGitIndexPaths(root)
					trackedLoaded = true
				}
				if trackedErr == nil && !GitIndexCovers(tracked, joinRel(rel, entry.name)) {
					continue
				}
			}
			r.problem(shown, "is a symlink; Mixtape doesn't follow links in the store")
			continue
		case dirEntryFile:
			continue
		case dirEntryDir:
		}
		count++
		if count > catalogMaxSkillsPerHome {
			r.problem(base, fmt.Sprintf("only the first %d skills are read", catalogMaxSkillsPerHome))
			break
		}
		slug, slugErr := kernel.NewSlug(entry.name)
		if slugErr != nil {
			r.problem(shown, "skill folder name must be lowercase a-z, 0-9 and hyphens")
			continue
		}
		folder, okF := r.openSub(skills, base, entry.name)
		if !okF {
			continue
		}
		skillMD := filepath.Join(shown, "SKILL.md")
		skillMDRel := joinRel(rel, entry.name+"/SKILL.md")
		text, st := r.tryRead(dir, root, skillMD, skillMDRel)
		if st != readOK {
			closeQuiet(folder)
			if st == readMissing && rel != "." {
				r.problem(shown, "folder has no SKILL.md")
			}
			continue
		}
		fm, body := r.parseSkillFM(skillMD, text)
		var files []string
		r.walkFiles(folder, shown, "", 0, catalogMaxListedFiles, false, &files)
		files = slices.DeleteFunc(files, func(f string) bool { return f == "SKILL.md" })
		var executables []string
		for _, f := range files {
			if linfo, lErr := folder.Lstat(f); lErr == nil && linfo.Mode().IsRegular() && linfo.Mode().Perm()&0o111 != 0 {
				executables = append(executables, f)
			}
		}

		var skipped *string
		if instErr := InstallableFolder(shown, "SKILL.md", root); instErr != nil {
			var prefix string
			if home.Kind == catalog.SkillHomeProject {
				prefix = "Not linked: "
			} else {
				prefix = "Skipped: "
			}
			msg := prefix + instErr.Error()
			skipped = &msg
			r.problem(shown, msg)
		}

		start := len(r.jobs)
		r.scanLater(text, scan.FormatMarkdown, "", false)
		r.scanSkillOtherFiles(folder, shown, files)
		r.skRng = append(r.skRng, jobRange{start: start, end: len(r.jobs)})
		closeQuiet(folder)

		var declName *string
		if fm.Name != nil && *fm.Name != string(slug) {
			n := *fm.Name
			declName = &n
		}
		var author, homepage, source *string
		if a, okA := fm.ResolvedAuthor(); okA {
			author = &a
		}
		if h, okH := fm.ResolvedHomepage(); okH {
			homepage = &h
		}
		if s, okS := fm.ResolvedSource(); okS {
			source = &s
		}

		r.cat.Skills = append(r.cat.Skills, catalog.Skill{
			Name:         slug,
			Home:         home,
			Description:  strings.TrimSpace(fm.Description),
			DeclaredName: declName,
			Author:       author,
			Homepage:     homepage,
			Source:       source,
			Path:         r.sources.Display(skillMD),
			Files:        files,
			Executables:  executables,
			Requires:     fm.ResolvedRequires(),
			Skipped:      skipped,
			Body:         kernel.NewUntrusted(kernel.Markdown(body)),
		})
	}
}

func (r *catalogReader) parseSkillFM(shown, text string) (catalog.SkillFrontmatter, string) {
	fm, hasFM, body, err := catalog.SplitFrontmatter(text)
	if err != nil {
		r.problem(shown, err.Error())
		return catalog.SkillFrontmatter{}, text
	}
	if !hasFM || strings.TrimSpace(string(fm)) == "" {
		return catalog.SkillFrontmatter{}, body
	}
	m, yErr := parseYAMLMappingLenient(string(fm))
	if yErr != nil {
		r.problem(shown, fmt.Sprintf("frontmatter isn't valid YAML: %s", yErr))
		return catalog.SkillFrontmatter{}, body
	}
	return skillFrontmatterFromYAML(m), body
}

func (r *catalogReader) parseMemoryFM(shown, text string) (catalog.MemoryFrontmatter, string) {
	fm, hasFM, body, err := catalog.SplitFrontmatter(text)
	if err != nil {
		r.problem(shown, err.Error())
		return catalog.MemoryFrontmatter{}, text
	}
	if !hasFM || strings.TrimSpace(string(fm)) == "" {
		return catalog.MemoryFrontmatter{}, body
	}
	m, yErr := parseYAMLMappingLenient(string(fm))
	if yErr != nil {
		r.problem(shown, fmt.Sprintf("frontmatter isn't valid YAML: %s", yErr))
		return catalog.MemoryFrontmatter{}, body
	}
	return memoryFrontmatterFromYAML(m), body
}

func (r *catalogReader) scanSkillOtherFiles(folder *safefs.Root, shown string, files []string) {
	var used int64
	for _, file := range files {
		info, err := folder.Stat(file)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		size := info.Size()
		if size > catalogMaxFileBytes || used+size > skillFilesBudget || r.bytes+size > catalogMaxSnapshotBytes {
			if looksLikeTextInRoot(folder, file) {
				r.jobs = append(r.jobs, scanJob{
					kind:  scanJobReady,
					ready: []scan.Flag{scan.NotScanned("Too large to check, or past what Mixtape reads for one skill").InFile(file)},
				})
			}
			continue
		}
		format := scan.FormatOf(file)
		fullPath := filepath.Join(shown, filepath.FromSlash(file))
		seen := NowNS()
		var key PathKey
		hasKey := false
		if r.cache != nil {
			if linfo, lErr := folder.Lstat(file); lErr == nil && linfo.Mode()&os.ModeSymlink == 0 && linfo.Mode().IsRegular() {
				if sk, okSK := extractStatKey(linfo); okSK {
					key = PathKey{Lstat: sk}
					hasKey = true
				}
			}
		}
		if r.cache != nil && hasKey && size >= 0 && key.Lstat.Size == uint64(size) {
			if flags, hit := r.cache.ScanUnread(fullPath, key, format); hit {
				used += size
				r.bytes += size
				tagged := make([]scan.Flag, len(flags))
				for i, fl := range flags {
					tagged[i] = fl.InFile(file)
				}
				r.jobs = append(r.jobs, scanJob{kind: scanJobReady, ready: tagged})
				continue
			}
		}
		f, openErr := folder.OpenFile(file, os.O_RDONLY, 0)
		if openErr != nil {
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(f, catalogMaxFileBytes))
		closeQuiet(f)
		if readErr != nil {
			continue
		}
		used += int64(len(data))
		r.bytes += int64(len(data))
		if r.cache != nil && hasKey {
			r.jobs = append(r.jobs, scanJob{
				kind:   scanJobFile,
				path:   fullPath,
				key:    key,
				seenNS: seen,
				bytes:  data,
				format: format,
				file:   file,
				hasF:   true,
			})
		} else if utf8.Valid(data) {
			r.jobs = append(r.jobs, scanJob{
				kind:   scanJobText,
				text:   string(data),
				format: format,
				file:   file,
				hasF:   true,
			})
		}
	}
}

func (r *catalogReader) loadMemory(rootDir *safefs.Root, root, rel string, scope kernel.Scope, keptBy *kernel.HarnessKind) {
	memory, ok := r.openSub(rootDir, root, rel)
	if !ok {
		return
	}
	defer closeQuiet(memory)

	base := root
	if rel != "." {
		base = filepath.Join(root, filepath.FromSlash(rel))
	}
	var files []string
	r.walkFiles(memory, base, "", 0, catalogMaxMemoryPages, true, &files)
	if len(files) >= catalogMaxMemoryPages {
		r.problem(base, fmt.Sprintf("only the first %d memory files are read", catalogMaxMemoryPages))
	}
	relBase := "."
	if rb, err := filepath.Rel(root, base); err == nil && rb != "" {
		relBase = filepath.ToSlash(rb)
	}
	for _, fRel := range files {
		stem, okMD := strings.CutSuffix(fRel, ".md")
		if !okMD {
			continue
		}
		fileName := fRel
		if idx := strings.LastIndexByte(fRel, '/'); idx >= 0 {
			fileName = fRel[idx+1:]
		}
		if fileName == "index.md" || fileName == "MEMORY.md" {
			continue
		}
		shown := filepath.Join(base, filepath.FromSlash(fRel))
		inRepo := joinRel(relBase, fRel)

		pageScope := scope
		if keptBy == nil && scope.IsGlobal() {
			if rest, okP := strings.CutPrefix(inRepo, "memory/projects/"); okP {
				if projName, _, okSlash := strings.Cut(rest, "/"); okSlash {
					for _, p := range r.sources.Projects {
						if string(p.Name) == projName {
							pageScope = kernel.ProjectScope(p.Name)
							break
						}
					}
				}
			}
		}
		if keptBy != nil {
			if projSlug, isProj := pageScope.ProjectSlug(); isProj {
				storeRel := fmt.Sprintf("memory/projects/%s/%s", projSlug, fRel)
				dup := false
				for _, m := range r.cat.Memory {
					if m.InStore() && m.Scope == pageScope && m.File == storeRel {
						dup = true
						break
					}
				}
				if dup {
					continue
				}
			}
		}
		text, okT := r.readText(rootDir, root, shown, inRepo)
		if !okT {
			continue
		}
		fm, body := r.parseMemoryFM(shown, text)
		name := stem
		if idx := strings.LastIndexByte(stem, '/'); idx >= 0 {
			name = stem[idx+1:]
		}
		if fm.Name != nil && strings.TrimSpace(*fm.Name) != "" {
			name = *fm.Name
		}
		page := catalog.NewMemoryPage(name, r.sources.Display(shown), fm, body)
		page.Scope = pageScope
		page.KeptBy = keptBy
		page.File = inRepo

		start := len(r.jobs)
		r.scanLater(text, scan.FormatMarkdown, "", false)
		r.memRng = append(r.memRng, jobRange{start: start, end: len(r.jobs)})
		r.cat.Memory = append(r.cat.Memory, page)
	}
}

func (r *catalogReader) loadMCP(dir *safefs.Root, root string) {
	shown := filepath.Join(root, catalog.MCPFile)
	text, st := r.tryRead(dir, root, shown, catalog.MCPFile)
	if st != readOK {
		return
	}
	list := ParseMCP(text)
	for _, prob := range list.Unparsed {
		if prob.Server == "" {
			r.problem(shown, fmt.Sprintf("mcp.toml isn't valid: %s", prob.Reason))
		} else {
			r.problem(shown, fmt.Sprintf("server %s skipped: %s", prob.Server, prob.Reason))
		}
	}
	r.cat.MCPServers = list.Servers
	r.cat.MCPGateway = list.Gateway
	r.cat.MCPGatewayMode = list.GatewayMode
}

func (r *catalogReader) loadHooks(dir *safefs.Root, root, rel string, scope kernel.Scope) {
	hooks, ok := r.openSub(dir, root, rel)
	if !ok {
		return
	}
	defer closeQuiet(hooks)

	base := filepath.Join(root, filepath.FromSlash(rel))
	for _, entry := range r.listVisible(hooks, base) {
		shown := filepath.Join(base, entry.name)
		if entry.kind != dirEntryDir {
			if entry.kind == dirEntrySymlink {
				r.problem(shown, "is a symlink; Mixtape doesn't follow links in the store")
			}
			continue
		}
		slug, slugErr := kernel.NewSlug(entry.name)
		if slugErr != nil {
			r.problem(shown, "hook folder name must be lowercase a-z, 0-9 and hyphens")
			continue
		}
		folder, okF := r.openSub(hooks, base, entry.name)
		if !okF {
			continue
		}
		manifestPath := filepath.Join(shown, HookManifestName)
		text, st := r.tryRead(dir, root, manifestPath, joinRel(rel, entry.name+"/"+HookManifestName))
		if st != readOK {
			closeQuiet(folder)
			if st == readMissing {
				r.problem(shown, "folder has no hook.toml")
			}
			continue
		}
		manifest, mErr := ParseHookManifest(text)
		if mErr != nil {
			closeQuiet(folder)
			r.problem(manifestPath, fmt.Sprintf("hook.toml isn't valid: %s", mErr))
			continue
		}
		plainName := manifest.Run != "" && !strings.ContainsAny(manifest.Run, `/\`) && !strings.HasPrefix(manifest.Run, ".")
		if !plainName {
			r.problem(manifestPath, "`run` must name a file in the hook's own folder")
		}
		scriptPresent := false
		if plainName {
			if info, stErr := folder.Stat(manifest.Run); stErr == nil && info.Mode().IsRegular() {
				scriptPresent = true
			}
		}
		if plainName && !scriptPresent {
			r.problem(manifestPath, fmt.Sprintf("script %q is missing", manifest.Run))
		}
		var scriptLine *string
		if scriptPresent {
			if wl, okW := wrapperLineInRoot(folder, manifest.Run); okW {
				scriptLine = &wl
			}
		}
		start := len(r.jobs)
		r.scanLater(text, scan.FormatCode, HookManifestName, true)
		var scriptPreview *string
		if scriptPresent {
			scriptRel := joinRel(rel, entry.name+"/"+manifest.Run)
			if body, okB := r.readText(dir, root, filepath.Join(shown, manifest.Run), scriptRel); okB {
				if pv, okP := boundedScriptPreview(body); okP {
					scriptPreview = &pv
				}
				r.scanLater(body, scan.FormatCode, manifest.Run, true)
			}
		}
		r.hkRng = append(r.hkRng, jobRange{start: start, end: len(r.jobs)})
		closeQuiet(folder)

		r.cat.Hooks = append(r.cat.Hooks, catalog.HookDef{
			Name:          slug,
			Scope:         scope,
			Manifest:      manifest,
			Path:          r.sources.Display(manifestPath),
			ScriptPresent: scriptPresent,
			ScriptLine:    scriptLine,
			ScriptPreview: scriptPreview,
		})
	}
}

func looksLikeTextInRoot(dir *safefs.Root, rel string) bool {
	f, err := dir.OpenFile(rel, os.O_RDONLY, 0)
	if err != nil {
		return false
	}
	head, err := io.ReadAll(io.LimitReader(f, 4096))
	closeQuiet(f)
	if err != nil {
		return false
	}
	if utf8.Valid(head) {
		return true
	}
	// Allow a multi-byte UTF-8 character cut off at the 4096-byte boundary.
	for cut := 1; cut <= 3 && cut < len(head); cut++ {
		if utf8.Valid(head[:len(head)-cut]) {
			return true
		}
	}
	return false
}

func hiddenLinkTarget(rootPath, rel string) (string, bool) {
	full := filepath.Join(rootPath, filepath.FromSlash(rel))
	info, err := os.Lstat(full)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return "", false
	}
	target, err := os.Readlink(full)
	if err != nil {
		return "", false
	}
	for seg := range strings.SplitSeq(filepath.ToSlash(target), "/") {
		if strings.HasPrefix(seg, ".") && seg != "." && seg != ".." {
			return fmt.Sprintf("skipped: links to a hidden file (%s)", target), true
		}
	}
	return "", false
}

func joinRel(base, rest string) string {
	if base == "." || base == "" {
		return rest
	}
	return base + "/" + rest
}

func describeRootErr(err error) string {
	text := err.Error()
	if strings.Contains(text, "escapes from parent") || strings.Contains(text, "outside of the filesystem") || errors.Is(err, os.ErrPermission) {
		return "it points outside the repo or isn't allowed"
	}
	return text
}

func boundedScriptPreview(body string) (string, bool) {
	const (
		maxLines = 24
		maxChars = 2048
	)
	trimmed := strings.TrimRight(body, "\n\r")
	if trimmed == "" {
		return "", false
	}
	var out strings.Builder
	truncated := false
	chars := 0
	for idx, line := range strings.Split(trimmed, "\n") {
		if idx >= maxLines {
			truncated = true
			break
		}
		if idx > 0 {
			out.WriteByte('\n')
			chars++
		}
		rem := maxChars - chars
		if rem <= 0 {
			truncated = true
			break
		}
		lineRunes := utf8.RuneCountInString(line)
		if lineRunes > rem {
			count := 0
			for _, r := range line {
				if count >= rem {
					break
				}
				out.WriteRune(r)
				count++
			}
			truncated = true
			break
		}
		out.WriteString(line)
		chars += lineRunes
	}
	if truncated {
		out.WriteString("\n…")
	}
	return out.String(), true
}

func wrapperLineInRoot(folder *safefs.Root, run string) (string, bool) {
	const maxWrapper int64 = 64 * 1024
	info, err := folder.Lstat(run)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() > maxWrapper {
		return "", false
	}
	data, err := folder.ReadFileCapped(run, maxWrapper)
	if err != nil || !utf8.Valid(data) {
		return "", false
	}
	return catalog.WrapperLine(string(data))
}

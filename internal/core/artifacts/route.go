package artifacts

import (
	"slices"
	"strings"
)

// Resolution is the sealed sum type returned by Resolve for a site request path.
//
//sumtype:decl
type Resolution interface {
	isResolution()
}

// ResolutionFile serves a static file with HTTP status Status.
type ResolutionFile struct {
	Path   FilePath
	Status uint16
}

func (ResolutionFile) isResolution() {}

// ResolutionMarkdown renders a Markdown file (unless ?raw is requested).
type ResolutionMarkdown struct {
	Path FilePath
}

func (ResolutionMarkdown) isResolution() {}

// ResolutionRedirect answers with an HTTP redirect to Location.
type ResolutionRedirect struct {
	Status   uint16
	Location string
}

func (ResolutionRedirect) isResolution() {}

// ResolutionListing renders a directory listing for Dir ("" for root).
type ResolutionListing struct {
	Dir string
}

func (ResolutionListing) isResolution() {}

// ResolutionNotFound indicates 404, optionally paired with the site's 404.html.
type ResolutionNotFound struct {
	Page *FilePath
}

func (ResolutionNotFound) isResolution() {}

func lookupFile(files map[FilePath]FileEntry, p string) (FilePath, bool) {
	fp, err := NewFilePath(p)
	if err != nil {
		return "", false
	}
	if _, ok := files[fp]; !ok {
		return "", false
	}
	return fp, true
}

func foundResolution(fp FilePath, status uint16) Resolution {
	if fp.Extension() == "md" && status == 200 {
		return ResolutionMarkdown{Path: fp}
	}
	return ResolutionFile{Path: fp, Status: status}
}

func indexOf(files map[FilePath]FileEntry, dir string) (FilePath, bool) {
	for _, name := range [...]string{"index.html", "index.htm", "index.md"} {
		if fp, ok := lookupFile(files, dir+name); ok {
			return fp, true
		}
	}
	return "", false
}

// Resolve resolves a percent-encoded request path starting with '/' against
// a version's files and config in fixed precedence order.
func Resolve(files map[FilePath]FileEntry, config SiteConfig, path string, wantsHTML bool) Resolution {
	notFound := func() Resolution {
		if fp, ok := lookupFile(files, "404.html"); ok {
			return ResolutionNotFound{Page: &fp}
		}
		return ResolutionNotFound{}
	}

	decoded, ok := PercentDecode(path)
	if !ok || !strings.HasPrefix(decoded, "/") {
		return notFound()
	}

	// 1. Redirects.
	for _, r := range config.Redirects {
		if caps, matched := r.From.Matches(decoded); matched {
			return ResolutionRedirect{
				Status:   r.Status,
				Location: caps.Apply(r.To),
			}
		}
	}

	rel := decoded[1:]
	if strings.Contains(rel, `\`) {
		return notFound()
	}
	for seg := range strings.SplitSeq(rel, "/") {
		if seg == "." || seg == ".." {
			return notFound()
		}
	}

	// 2. Exact file.
	if rel != "" && !strings.HasSuffix(rel, "/") {
		if fp, exists := lookupFile(files, rel); exists {
			ext := fp.Extension()
			if config.CleanURLs && (ext == "html" || ext == "htm") {
				stem := rel
				if idx := strings.LastIndexByte(rel, '.'); idx >= 0 {
					stem = rel[:idx]
				}
				var loc string
				if dir, isIndex := strings.CutSuffix(stem, "index"); isIndex && (dir == "" || strings.HasSuffix(dir, "/")) {
					loc = "/" + dir
				} else {
					loc = "/" + stem
				}
				return ResolutionRedirect{Status: 308, Location: loc}
			}
			return foundResolution(fp, 200)
		}
	}

	// 3. Clean URLs and folder indexes.
	if rel == "" || strings.HasSuffix(rel, "/") {
		if fp, exists := indexOf(files, rel); exists {
			return foundResolution(fp, 200)
		}
	} else {
		if config.CleanURLs {
			for _, ext := range [...]string{"html", "htm", "md"} {
				if fp, exists := lookupFile(files, rel+"."+ext); exists {
					return foundResolution(fp, 200)
				}
			}
		}
		// 4. /d -> /d/ when d/ has an index.
		if _, exists := indexOf(files, rel+"/"); exists {
			return ResolutionRedirect{Status: 308, Location: "/" + rel + "/"}
		}
	}

	// 5. SPA fallback for navigations only.
	if wantsHTML && config.Fallback != nil {
		if _, exists := files[*config.Fallback]; exists {
			return ResolutionFile{Path: *config.Fallback, Status: 200}
		}
	}

	// 6. Site 404.html.
	if fp, exists := lookupFile(files, "404.html"); exists {
		return ResolutionNotFound{Page: &fp}
	}

	// 7. Directory listing when enabled.
	if config.Listing {
		dir := rel
		if dir != "" && !strings.HasSuffix(dir, "/") {
			dir += "/"
		}
		has := dir == ""
		if !has {
			for k := range files {
				if strings.HasPrefix(string(k), dir) {
					has = true
					break
				}
			}
		}
		if has {
			if rel != "" && !strings.HasSuffix(rel, "/") {
				return ResolutionRedirect{Status: 308, Location: "/" + dir}
			}
			return ResolutionListing{Dir: dir}
		}
	}

	return ResolutionNotFound{}
}

// ListingEntry is one child in a directory listing.
type ListingEntry struct {
	Name     string
	IsFolder bool
}

// Listing returns the direct children inside dir ("" for root), sorted with folders first.
func Listing(files map[FilePath]FileEntry, dir string) []ListingEntry {
	folderSet := make(map[string]struct{})
	var names []string
	for k := range files {
		rest, ok := strings.CutPrefix(string(k), dir)
		if !ok {
			continue
		}
		if folder, _, isSub := strings.Cut(rest, "/"); isSub {
			folderSet[folder] = struct{}{}
		} else {
			names = append(names, rest)
		}
	}
	folders := make([]string, 0, len(folderSet))
	for f := range folderSet {
		folders = append(folders, f)
	}
	slices.Sort(folders)
	slices.Sort(names)

	out := make([]ListingEntry, 0, len(folders)+len(names))
	for _, f := range folders {
		out = append(out, ListingEntry{Name: f, IsFolder: true})
	}
	for _, n := range names {
		out = append(out, ListingEntry{Name: n, IsFolder: false})
	}
	return out
}

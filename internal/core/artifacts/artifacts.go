// Package artifacts holds the pure domain model, validation rules, site config
// parser, URL router, DNS packet codec, access policy, wire DTOs, and hexagonal
// ArtifactStore port for Mixtape Artifacts (Decision 0111).
package artifacts

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/kernel"
)

// ArtifactsFile is the Knowledge repo file that turns Artifacts on (`enabled = true`).
const ArtifactsFile = "mixtape/artifacts.toml"

// Hard limits protecting the hub's disk and memory.
const (
	MaxFileBytes           uint64 = 25 << 20
	MaxVersionBytes        uint64 = 100 << 20
	MaxFilesPerVersion            = 5_000
	DefaultQuotaBytes      uint64 = 5 << 30
	MaxInlineMCPBytes      uint64 = 8 << 20
	MaxZipRatio            uint64 = 100
	MaxCommentsPerArtifact        = 2_000
	MaxMessageChars               = 500
	MaxCommentChars               = 4_000
	MaxPathBytes                  = 512
	MaxSegmentBytes               = 255
	MaxTitleChars                 = 120
	MaxDescriptionChars           = 500
)

// ReservedSlugs are slugs that would shadow a hub path or well-known host label.
var ReservedSlugs = []string{
	"www", "api", "admin", "mixtape", "hub", "static",
	"s", "a", "well-known", "domains", "upload", "index", "blob",
}

// ConfigFiles are root files holding a site's config, never served as site files.
var ConfigFiles = []string{"mixtape-artifact.json", "sf.jsonc"}

// NameError explains why a slug, path, hash, or domain name was refused.
type NameError struct {
	Message string
}

func (e NameError) Error() string { return e.Message }

func badName(msg string) NameError { return NameError{Message: msg} }

// SiteSlug is an artifact's name: [a-z0-9-], 1..=50 chars, no leading/trailing '-',
// never "--", and not reserved.
type SiteSlug string

// NewSiteSlug validates and wraps s as a SiteSlug.
func NewSiteSlug(s string) (SiteSlug, error) {
	if s == "" || len(s) > 50 {
		return "", badName("A name is 1 to 50 characters.")
	}
	for i := range len(s) {
		b := s[i]
		ok := (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '-'
		if !ok {
			return "", badName("A name uses only lowercase letters, digits and hyphens.")
		}
	}
	if strings.HasPrefix(s, "-") || strings.HasSuffix(s, "-") {
		return "", badName("A name doesn't start or end with a hyphen.")
	}
	if strings.Contains(s, "--") {
		return "", badName("A name never has two hyphens in a row.")
	}
	if slices.Contains(ReservedSlugs, s) {
		return "", badName(fmt.Sprintf("%s is reserved; pick another name.", s))
	}
	return SiteSlug(s), nil
}

// SuggestSiteSlug turns an arbitrary title into a valid SiteSlug, or ("", false).
func SuggestSiteSlug(title string) (SiteSlug, bool) {
	var out strings.Builder
	for _, r := range title {
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			out.WriteRune(r)
		} else if out.Len() > 0 && !strings.HasSuffix(out.String(), "-") {
			out.WriteByte('-')
		}
		if out.Len() >= 50 {
			break
		}
	}
	trimmed := strings.TrimRight(out.String(), "-")
	if slug, err := NewSiteSlug(trimmed); err == nil {
		return slug, true
	}
	if slug, err := NewSiteSlug(trimmed + "-site"); err == nil {
		return slug, true
	}
	return "", false
}

// String returns the slug string.
func (s SiteSlug) String() string { return string(s) }

// MarshalJSON encodes SiteSlug as a JSON string.
func (s SiteSlug) MarshalJSON() ([]byte, error) { return json.Marshal(string(s)) }

// UnmarshalJSON validates SiteSlug on decode.
func (s *SiteSlug) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := NewSiteSlug(raw)
	if err != nil {
		return err
	}
	*s = parsed
	return nil
}

// VersionNo is a strictly positive (1+) version number.
type VersionNo uint32

// NewVersionNo validates that n >= 1.
func NewVersionNo(n uint32) (VersionNo, bool) {
	if n == 0 {
		return 0, false
	}
	return VersionNo(n), true
}

// Get returns the underlying uint32 version number.
func (v VersionNo) Get() uint32 { return uint32(v) }

// String formats v as a decimal integer.
func (v VersionNo) String() string { return strconv.FormatUint(uint64(v), 10) }

// UnmarshalJSON ensures VersionNo is non-zero.
func (v *VersionNo) UnmarshalJSON(data []byte) error {
	var raw uint32
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, ok := NewVersionNo(raw)
	if !ok {
		return badName("A version number starts at 1.")
	}
	*v = parsed
	return nil
}

// SiteRef names either an artifact's live version or a pinned version (slug--vN).
//
//sumtype:decl
type SiteRef interface {
	isSiteRef()
	Slug() SiteSlug
	Version() (VersionNo, bool)
	String() string
}

// SiteRefLive refers to the live version of SlugValue.
type SiteRefLive struct {
	SlugValue SiteSlug
}

func (SiteRefLive) isSiteRef() {}

// Slug returns the referenced artifact's slug.
func (r SiteRefLive) Slug() SiteSlug { return r.SlugValue }

// Version returns (0, false) for a live reference.
func (SiteRefLive) Version() (VersionNo, bool) { return 0, false }

// String formats r as "<slug>".
func (r SiteRefLive) String() string { return string(r.SlugValue) }

// SiteRefVersion refers to a specific immutable version of SlugValue.
type SiteRefVersion struct {
	SlugValue    SiteSlug
	VersionValue VersionNo
}

func (SiteRefVersion) isSiteRef() {}

// Slug returns the referenced artifact's slug.
func (r SiteRefVersion) Slug() SiteSlug { return r.SlugValue }

// Version returns the pinned version number and true.
func (r SiteRefVersion) Version() (VersionNo, bool) { return r.VersionValue, true }

// String formats r as "<slug>--v<n>".
func (r SiteRefVersion) String() string {
	return fmt.Sprintf("%s--v%d", r.SlugValue, r.VersionValue)
}

// ParseSiteRef parses "<slug>" or "<slug>--v<n>".
func ParseSiteRef(s string) (SiteRef, error) {
	slugPart, vPart, hasSep := strings.Cut(s, "--")
	if !hasSep {
		slug, err := NewSiteSlug(s)
		if err != nil {
			return nil, err
		}
		return SiteRefLive{SlugValue: slug}, nil
	}
	digits, ok := strings.CutPrefix(vPart, "v")
	if !ok || digits == "" || len(digits) > 9 || digits[0] == '0' {
		return nil, badName("A version is written --v and a number, such as --v2.")
	}
	for i := range len(digits) {
		if digits[i] < '0' || digits[i] > '9' {
			return nil, badName("A version is written --v and a number, such as --v2.")
		}
	}
	n64, err := strconv.ParseUint(digits, 10, 32)
	if err != nil {
		return nil, badName("A version is written --v and a number, such as --v2.")
	}
	vn, ok := NewVersionNo(uint32(n64))
	if !ok {
		return nil, badName("A version is written --v and a number, such as --v2.")
	}
	slug, err := NewSiteSlug(slugPart)
	if err != nil {
		return nil, err
	}
	return SiteRefVersion{SlugValue: slug, VersionValue: vn}, nil
}

// PercentDecode performs one strict percent-decoding pass, returning ("", false)
// on any malformed escape or invalid UTF-8 result.
func PercentDecode(s string) (string, bool) {
	out := make([]byte, 0, len(s))
	hexVal := func(b byte) (byte, bool) {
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
	for i := 0; i < len(s); {
		if s[i] == '%' {
			if i+2 >= len(s) {
				return "", false
			}
			hi, okHi := hexVal(s[i+1])
			lo, okLo := hexVal(s[i+2])
			if !okHi || !okLo {
				return "", false
			}
			out = append(out, (hi<<4)|lo)
			i += 3
		} else {
			out = append(out, s[i])
			i++
		}
	}
	if !utf8.Valid(out) {
		return "", false
	}
	return string(out), true
}

// FilePath is a validated site-relative file path safe across disks and URLs.
type FilePath string

// NewFilePath validates and wraps s as a FilePath.
func NewFilePath(s string) (FilePath, error) {
	if s == "" {
		return "", badName("A file path can't be empty.")
	}
	if len(s) > MaxPathBytes {
		return "", badName("A file path is at most 512 bytes.")
	}
	if strings.HasPrefix(s, "/") {
		return "", badName(fmt.Sprintf("%s: a file path is relative to the site.", s))
	}
	if strings.Contains(s, `\`) {
		return "", badName(fmt.Sprintf("%s: a file path uses / between folders.", s))
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", badName("A file path has no control characters.")
		}
	}
	for seg := range strings.SplitSeq(s, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", badName(fmt.Sprintf("%s: empty, . and .. folders aren't allowed.", s))
		}
		if len(seg) > MaxSegmentBytes {
			return "", badName("A file or folder name is at most 255 bytes.")
		}
		if strings.Contains(seg, "%") {
			decoded, ok := PercentDecode(seg)
			hasBad := !ok || decoded == "" || decoded == "." || decoded == ".." || strings.ContainsAny(decoded, `/\`)
			if !hasBad {
				for _, r := range decoded {
					if unicode.IsControl(r) {
						hasBad = true
						break
					}
				}
			}
			if hasBad {
				return "", badName(fmt.Sprintf("%s: an escaped name may not leave the site.", s))
			}
		}
	}
	if slices.Contains(ConfigFiles, s) {
		return "", badName(fmt.Sprintf("%s is the site's config, not a file to serve.", s))
	}
	return FilePath(s), nil
}

// String returns the path string.
func (p FilePath) String() string { return string(p) }

// Name returns the last path segment.
func (p FilePath) Name() string {
	s := string(p)
	if idx := strings.LastIndexByte(s, '/'); idx >= 0 {
		return s[idx+1:]
	}
	return s
}

// Extension returns the lowercased extension after the last '.' of Name, or "".
func (p FilePath) Extension() string {
	name := p.Name()
	idx := strings.LastIndexByte(name, '.')
	if idx < 0 {
		return ""
	}
	return strings.ToLower(name[idx+1:])
}

// MarshalText implements encoding.TextMarshaler (enables map[FilePath]T JSON keys).
func (p FilePath) MarshalText() ([]byte, error) { return []byte(p), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (p *FilePath) UnmarshalText(text []byte) error {
	parsed, err := NewFilePath(string(text))
	if err != nil {
		return err
	}
	*p = parsed
	return nil
}

// MarshalJSON encodes FilePath as a JSON string.
func (p FilePath) MarshalJSON() ([]byte, error) { return json.Marshal(string(p)) }

// UnmarshalJSON validates FilePath on decode.
func (p *FilePath) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := NewFilePath(raw)
	if err != nil {
		return err
	}
	*p = parsed
	return nil
}

// BlobID is a SHA-256 content address encoded on the wire as 64 lowercase hex digits.
type BlobID [32]byte

// ParseBlobID decodes 64 ASCII hex digits into a BlobID.
func ParseBlobID(s string) (BlobID, error) {
	b, ok := kernel.HexDecode32(s)
	if !ok {
		return BlobID{}, badName("A content hash is 64 hex digits.")
	}
	return BlobID(b), nil
}

// Hex returns the 64 lowercase hex digit representation.
func (id BlobID) Hex() string { return kernel.HexEncode(id[:]) }

// String returns the 64 lowercase hex digit representation.
func (id BlobID) String() string { return id.Hex() }

// MarshalJSON encodes BlobID as a 64-character lowercase hex string.
func (id BlobID) MarshalJSON() ([]byte, error) { return json.Marshal(id.Hex()) }

// UnmarshalJSON decodes a 64-character hex string into BlobID.
func (id *BlobID) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := ParseBlobID(raw)
	if err != nil {
		return err
	}
	*id = parsed
	return nil
}

// FileEntry describes one file inside an artifact version.
type FileEntry struct {
	Path FilePath `json:"path"`
	Blob BlobID   `json:"blob"`
	Size uint64   `json:"size"`
	MIME string   `json:"mime"`
}

// FileSet collects a version's files while rejecting case-insensitive collisions
// (both filenames and folders) and file-vs-folder name conflicts.
type FileSet struct {
	files  map[FilePath]FileEntry
	folded map[string]FilePath
	dirs   map[string]string
}

// NewFileSet returns an empty FileSet.
func NewFileSet() *FileSet {
	return &FileSet{
		files:  make(map[FilePath]FileEntry),
		folded: make(map[string]FilePath),
		dirs:   make(map[string]string),
	}
}

// Insert adds entry to the set after checking limits and case-folding invariants.
func (s *FileSet) Insert(entry FileEntry) error {
	if s.files == nil {
		s.files = make(map[FilePath]FileEntry)
		s.folded = make(map[string]FilePath)
		s.dirs = make(map[string]string)
	}
	if len(s.files) >= MaxFilesPerVersion {
		return badName("A version holds at most 5,000 files.")
	}
	p := string(entry.Path)
	folded := strings.ToLower(p)
	if other, ok := s.folded[folded]; ok {
		return badName(fmt.Sprintf("%s and %s differ only in case; rename one.", entry.Path, other))
	}
	if dir, ok := s.dirs[folded]; ok {
		return badName(fmt.Sprintf("%s is a file and %s/ a folder; rename one.", entry.Path, dir))
	}
	type dirPair struct{ key, orig string }
	var newDirs []dirPair
	for i := range len(p) {
		if p[i] != '/' {
			continue
		}
		dir := p[:i]
		key := strings.ToLower(dir)
		if file, ok := s.folded[key]; ok {
			return badName(fmt.Sprintf("%s is a file and %s/ a folder; rename one.", file, dir))
		}
		if seen, ok := s.dirs[key]; ok {
			if seen != dir {
				return badName(fmt.Sprintf("The folders %s/ and %s/ differ only in case; rename one.", dir, seen))
			}
		} else {
			newDirs = append(newDirs, dirPair{key: key, orig: dir})
		}
	}
	for _, nd := range newDirs {
		s.dirs[nd.key] = nd.orig
	}
	s.folded[folded] = entry.Path
	s.files[entry.Path] = entry
	return nil
}

// Len returns the number of files in the set.
func (s *FileSet) Len() int { return len(s.files) }

// IsEmpty returns true when the set has no files.
func (s *FileSet) IsEmpty() bool { return len(s.files) == 0 }

// TotalBytes returns the sum of file sizes in the set.
func (s *FileSet) TotalBytes() uint64 {
	var total uint64
	for _, f := range s.files {
		total += f.Size
	}
	return total
}

// Map returns the underlying map of FilePath -> FileEntry.
func (s *FileSet) Map() map[FilePath]FileEntry { return s.files }

// PublisherVariant is the sealed sum type identifying who initiated an artifact change.
//
//sumtype:decl
type PublisherVariant interface {
	isPublisherVariant()
}

// PublisherOwner represents the owner via a hub passkey session.
type PublisherOwner struct{}

func (PublisherOwner) isPublisherVariant() {}

// PublisherCLI represents the owner via a CLI token.
type PublisherCLI struct{}

func (PublisherCLI) isPublisherVariant() {}

// PublisherAgent represents an agent on a paired machine via MCP.
type PublisherAgent struct {
	Machine string
}

func (PublisherAgent) isPublisherVariant() {}

// Publisher wraps PublisherVariant with Rust-compatible JSON encoding
// (`{"kind":"owner"}`, `{"kind":"cli"}`, `{"kind":"agent","machine":"..."}`).
type Publisher struct {
	Value PublisherVariant
}

// OwnerPublisher returns the owner Publisher.
func OwnerPublisher() Publisher { return Publisher{Value: PublisherOwner{}} }

// CLIPublisher returns the CLI Publisher.
func CLIPublisher() Publisher { return Publisher{Value: PublisherCLI{}} }

// AgentPublisher returns an agent Publisher for machine.
func AgentPublisher(machine string) Publisher {
	return Publisher{Value: PublisherAgent{Machine: machine}}
}

// IsAgent returns true when p is a PublisherAgent.
func (p Publisher) IsAgent() bool {
	_, ok := p.Value.(PublisherAgent)
	return ok
}

// Words returns "you", "your CLI", or "an agent on <machine>".
func (p Publisher) Words() string {
	switch v := p.Value.(type) {
	case PublisherOwner:
		return "you"
	case PublisherCLI:
		return "your CLI"
	case PublisherAgent:
		return "an agent on " + v.Machine
	default:
		return ""
	}
}

// MarshalJSON encodes Publisher matching Rust's internally tagged enum.
func (p Publisher) MarshalJSON() ([]byte, error) {
	switch v := p.Value.(type) {
	case PublisherOwner:
		return json.Marshal(struct {
			Kind string `json:"kind"`
		}{Kind: "owner"})
	case PublisherCLI:
		return json.Marshal(struct {
			Kind string `json:"kind"`
		}{Kind: "cli"})
	case PublisherAgent:
		return json.Marshal(struct {
			Kind    string `json:"kind"`
			Machine string `json:"machine"`
		}{Kind: "agent", Machine: v.Machine})
	default:
		return nil, errors.New("empty publisher")
	}
}

// UnmarshalJSON decodes Rust's internally tagged Publisher JSON.
func (p *Publisher) UnmarshalJSON(data []byte) error {
	var raw struct {
		Kind    string  `json:"kind"`
		Machine *string `json:"machine"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch raw.Kind {
	case "owner":
		p.Value = PublisherOwner{}
	case "cli":
		p.Value = PublisherCLI{}
	case "agent":
		if raw.Machine == nil {
			return errors.New("agent publisher requires machine")
		}
		p.Value = PublisherAgent{Machine: *raw.Machine}
	default:
		return fmt.Errorf("unknown publisher kind %q", raw.Kind)
	}
	return nil
}

// Target selects whether a publish lands in Live or Preview.
type Target string

const (
	// TargetLive publishes directly to the live slot.
	TargetLive Target = "live"
	// TargetPreview publishes to the owner-reviewed preview slot.
	TargetPreview Target = "preview"
)

// Effective returns TargetLive for the zero value.
func (t Target) Effective() Target {
	if t == "" {
		return TargetLive
	}
	return t
}

// MarshalJSON defaults the zero value to "live".
func (t Target) MarshalJSON() ([]byte, error) { return json.Marshal(string(t.Effective())) }

// UnmarshalJSON validates Target.
func (t *Target) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch Target(raw) {
	case TargetLive:
		*t = TargetLive
	case TargetPreview:
		*t = TargetPreview
	default:
		return fmt.Errorf("unknown artifact target %q", raw)
	}
	return nil
}

// Visibility controls who may see an artifact's live version without a share link.
type Visibility string

const (
	// VisibilityPrivate restricts access to the owner and share-link holders.
	VisibilityPrivate Visibility = "private"
	// VisibilityPublic serves the artifact on attached public domains.
	VisibilityPublic Visibility = "public"
)

// Effective returns VisibilityPrivate for the zero value.
func (v Visibility) Effective() Visibility {
	if v == "" {
		return VisibilityPrivate
	}
	return v
}

// MarshalJSON defaults the zero value to "private".
func (v Visibility) MarshalJSON() ([]byte, error) { return json.Marshal(string(v.Effective())) }

// UnmarshalJSON validates Visibility.
func (v *Visibility) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch Visibility(raw) {
	case VisibilityPrivate:
		*v = VisibilityPrivate
	case VisibilityPublic:
		*v = VisibilityPublic
	default:
		return fmt.Errorf("unknown artifact visibility %q", raw)
	}
	return nil
}

// Artifact holds the metadata and slot pointers for one published site.
type Artifact struct {
	Slug           SiteSlug    `json:"slug"`
	Title          string      `json:"title"`
	Description    string      `json:"description"`
	Visibility     Visibility  `json:"visibility"`
	Live           *VersionNo  `json:"live"`
	Preview        *VersionNo  `json:"preview"`
	Latest         uint32      `json:"latest"`
	CreatedAt      uint64      `json:"created_at"`
	UpdatedAt      uint64      `json:"updated_at"`
	DeletedAt      *uint64     `json:"deleted_at"`
	PublicVersions []VersionNo `json:"public_versions,omitempty"`
}

// ServesPublicly reports whether version v may be served at its public address.
func (a Artifact) ServesPublicly(v VersionNo) bool {
	if a.Visibility.Effective() != VisibilityPublic || a.DeletedAt != nil {
		return false
	}
	if a.Live != nil && *a.Live == v {
		return true
	}
	return slices.Contains(a.PublicVersions, v)
}

// WentLive records that v became live, pruning later public versions on rollback.
func (a *Artifact) WentLive(v VersionNo) {
	if a.Live != nil && v < *a.Live {
		kept := a.PublicVersions[:0]
		for _, p := range a.PublicVersions {
			if p <= v {
				kept = append(kept, p)
			}
		}
		a.PublicVersions = kept
	}
	vc := v
	a.Live = &vc
	a.NotePublicLive()
}

// NotePublicLive records the live version in PublicVersions while the artifact is public.
func (a *Artifact) NotePublicLive() {
	if a.Visibility.Effective() == VisibilityPublic && a.Live != nil {
		v := *a.Live
		if !slices.Contains(a.PublicVersions, v) {
			a.PublicVersions = append(a.PublicVersions, v)
			slices.Sort(a.PublicVersions)
		}
	}
}

// VersionManifest is the immutable record of one published artifact version.
type VersionManifest struct {
	Site       SiteSlug               `json:"site"`
	Version    VersionNo              `json:"version"`
	Files      map[FilePath]FileEntry `json:"files"`
	Config     SiteConfig             `json:"config"`
	Message    string                 `json:"message"`
	By         Publisher              `json:"by"`
	At         uint64                 `json:"at"`
	TotalBytes uint64                 `json:"total_bytes"`
	NewBytes   uint64                 `json:"new_bytes"`
}

// Hex16 is a 16-byte array encoded in JSON as 32 lowercase hex digits.
type Hex16 [16]byte

// MarshalJSON encodes Hex16 as 32 lowercase hex digits.
func (h Hex16) MarshalJSON() ([]byte, error) { return json.Marshal(kernel.HexEncode(h[:])) }

// UnmarshalJSON decodes 32 hex digits into Hex16.
func (h *Hex16) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	v, ok := kernel.HexDecode16(raw)
	if !ok {
		return errors.New("expected 32 hex digits")
	}
	*h = Hex16(v)
	return nil
}

// Hex32 is a 32-byte array encoded in JSON as 64 lowercase hex digits.
type Hex32 [32]byte

// MarshalJSON encodes Hex32 as 64 lowercase hex digits.
func (h Hex32) MarshalJSON() ([]byte, error) { return json.Marshal(kernel.HexEncode(h[:])) }

// UnmarshalJSON decodes 64 hex digits into Hex32.
func (h *Hex32) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	v, ok := kernel.HexDecode32(raw)
	if !ok {
		return errors.New("expected 64 hex digits")
	}
	*h = Hex32(v)
	return nil
}

// PasswordHash stores a PBKDF2-HMAC-SHA256 password hash.
type PasswordHash struct {
	Salt  Hex16  `json:"salt"`
	Iters uint32 `json:"iters"`
	Hash  Hex32  `json:"hash"`
}

// ShareLink grants access to one artifact to whoever holds the bearer token.
type ShareLink struct {
	ID        string        `json:"id"`
	TokenHash Hex32         `json:"token_hash"`
	Version   *VersionNo    `json:"version"`
	ExpiresAt *uint64       `json:"expires_at"`
	Password  *PasswordHash `json:"password"`
	PwEpoch   uint32        `json:"pw_epoch"`
	Label     string        `json:"label"`
	CreatedAt uint64        `json:"created_at"`
	Revoked   bool          `json:"revoked"`
}

// Live reports whether the share link is unrevoked and not expired at now.
func (s ShareLink) Live(now uint64) bool {
	return !s.Revoked && (s.ExpiresAt == nil || now < *s.ExpiresAt)
}

// Comment is a review note attached to one artifact version (and optionally one file).
type Comment struct {
	ID       string    `json:"id"`
	Version  VersionNo `json:"version"`
	Path     *FilePath `json:"path"`
	Body     string    `json:"body"`
	By       Publisher `json:"by"`
	At       uint64    `json:"at"`
	ReplyTo  *string   `json:"reply_to"`
	Resolved bool      `json:"resolved"`
}

// ValidHost reports whether s is a lowercase dotted DNS host (2+ labels, each 1..=63
// chars of [a-z0-9-] without leading/trailing '-', <= 253 bytes).
func ValidHost(s string) bool {
	if len(s) > 253 || !strings.Contains(s, ".") {
		return false
	}
	for l := range strings.SplitSeq(s, ".") {
		if l == "" || len(l) > 63 || strings.HasPrefix(l, "-") || strings.HasSuffix(l, "-") {
			return false
		}
		for i := range len(l) {
			b := l[i]
			ok := (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '-'
			if !ok {
				return false
			}
		}
	}
	return true
}

// DomainNameVariant is the sealed sum type for exact vs wildcard public domains.
//
//sumtype:decl
type DomainNameVariant interface {
	isDomainNameVariant()
}

// DomainExact represents an exact hostname like docs.example.org.
type DomainExact struct{ Name string }

func (DomainExact) isDomainNameVariant() {}

// DomainWildcard represents *.base (stored as base without "*.").
type DomainWildcard struct{ Base string }

func (DomainWildcard) isDomainNameVariant() {}

// DomainName wraps DomainNameVariant with Rust-compatible JSON encoding.
type DomainName struct {
	Value DomainNameVariant
}

// ParseDomainName parses "docs.example.org" or "*.sites.example.org", lowercased.
func ParseDomainName(s string) (DomainName, error) {
	clean := strings.ToLower(strings.TrimRight(strings.TrimSpace(s), "."))
	base, wild := strings.CutPrefix(clean, "*.")
	if !ValidHost(base) {
		return DomainName{}, badName("Write a domain such as docs.example.org or *.sites.example.org.")
	}
	if wild {
		return DomainName{Value: DomainWildcard{Base: base}}, nil
	}
	return DomainName{Value: DomainExact{Name: base}}, nil
}

// Display formats d as typed ("docs.example.org" or "*.sites.example.org").
func (d DomainName) Display() string {
	switch v := d.Value.(type) {
	case DomainExact:
		return v.Name
	case DomainWildcard:
		return "*." + v.Base
	default:
		return ""
	}
}

// Base returns the DNS name the challenge TXT record hangs under.
func (d DomainName) Base() string {
	switch v := d.Value.(type) {
	case DomainExact:
		return v.Name
	case DomainWildcard:
		return v.Base
	default:
		return ""
	}
}

// MarshalJSON encodes DomainName matching Rust's adjacently tagged format.
func (d DomainName) MarshalJSON() ([]byte, error) {
	switch v := d.Value.(type) {
	case DomainExact:
		return json.Marshal(struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
		}{Kind: "exact", Name: v.Name})
	case DomainWildcard:
		return json.Marshal(struct {
			Kind string `json:"kind"`
			Name string `json:"name"`
		}{Kind: "wildcard", Name: v.Base})
	default:
		return nil, errors.New("empty domain name")
	}
}

// UnmarshalJSON decodes Rust's adjacently tagged DomainName JSON.
func (d *DomainName) UnmarshalJSON(data []byte) error {
	var raw struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch raw.Kind {
	case "exact":
		d.Value = DomainExact{Name: raw.Name}
	case "wildcard":
		d.Value = DomainWildcard{Base: raw.Name}
	default:
		return fmt.Errorf("unknown domain kind %q", raw.Kind)
	}
	return nil
}

// DomainStatusVariant is the sealed sum type describing DNS/routing verification state.
//
//sumtype:decl
type DomainStatusVariant interface {
	isDomainStatusVariant()
}

// DomainPendingDNS means the challenge TXT record is not yet observed.
type DomainPendingDNS struct{}

func (DomainPendingDNS) isDomainStatusVariant() {}

// DomainVerified means the challenge TXT record was verified.
type DomainVerified struct{}

func (DomainVerified) isDomainStatusVariant() {}

// DomainActive means the domain is verified and the routing probe reached this hub.
type DomainActive struct{}

func (DomainActive) isDomainStatusVariant() {}

// DomainFailing means a check failed with reason Why.
type DomainFailing struct{ Why string }

func (DomainFailing) isDomainStatusVariant() {}

// DomainStatus wraps DomainStatusVariant with Rust-compatible JSON encoding.
type DomainStatus struct {
	Value DomainStatusVariant
}

// Serves reports whether requests for a domain in this status are served.
func (s DomainStatus) Serves() bool {
	switch s.Value.(type) {
	case DomainVerified, DomainActive:
		return true
	case DomainPendingDNS, DomainFailing:
		return false
	default:
		return false
	}
}

// MarshalJSON encodes DomainStatus matching Rust's adjacently tagged format.
func (s DomainStatus) MarshalJSON() ([]byte, error) {
	switch v := s.Value.(type) {
	case DomainPendingDNS:
		return json.Marshal(struct {
			State string `json:"state"`
		}{State: "pending_dns"})
	case DomainVerified:
		return json.Marshal(struct {
			State string `json:"state"`
		}{State: "verified"})
	case DomainActive:
		return json.Marshal(struct {
			State string `json:"state"`
		}{State: "active"})
	case DomainFailing:
		return json.Marshal(struct {
			State string `json:"state"`
			Why   string `json:"why"`
		}{State: "failing", Why: v.Why})
	default:
		return nil, errors.New("empty domain status")
	}
}

// UnmarshalJSON decodes Rust's adjacently tagged DomainStatus JSON.
func (s *DomainStatus) UnmarshalJSON(data []byte) error {
	var raw struct {
		State string `json:"state"`
		Why   string `json:"why"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch raw.State {
	case "pending_dns":
		s.Value = DomainPendingDNS{}
	case "verified":
		s.Value = DomainVerified{}
	case "active":
		s.Value = DomainActive{}
	case "failing":
		s.Value = DomainFailing{Why: raw.Why}
	default:
		return fmt.Errorf("unknown domain state %q", raw.State)
	}
	return nil
}

// DomainTargetVariant is the sealed sum type for what a custom domain serves.
//
//sumtype:decl
type DomainTargetVariant interface {
	isDomainTargetVariant()
}

// DomainTargetArtifact aims a domain at one specific artifact.
type DomainTargetArtifact struct{ Slug SiteSlug }

func (DomainTargetArtifact) isDomainTargetVariant() {}

// DomainTargetAllPublic serves all public artifacts under a wildcard or path prefix.
type DomainTargetAllPublic struct{}

func (DomainTargetAllPublic) isDomainTargetVariant() {}

// DomainTarget wraps DomainTargetVariant with Rust-compatible JSON encoding.
type DomainTarget struct {
	Value DomainTargetVariant
}

// MarshalJSON encodes DomainTarget matching Rust's adjacently tagged format.
func (t DomainTarget) MarshalJSON() ([]byte, error) {
	switch v := t.Value.(type) {
	case DomainTargetArtifact:
		return json.Marshal(struct {
			Kind string   `json:"kind"`
			Slug SiteSlug `json:"slug"`
		}{Kind: "artifact", Slug: v.Slug})
	case DomainTargetAllPublic:
		return json.Marshal(struct {
			Kind string `json:"kind"`
		}{Kind: "all_public"})
	default:
		return nil, errors.New("empty domain target")
	}
}

// UnmarshalJSON decodes Rust's adjacently tagged DomainTarget JSON.
func (t *DomainTarget) UnmarshalJSON(data []byte) error {
	var raw struct {
		Kind string    `json:"kind"`
		Slug *SiteSlug `json:"slug"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch raw.Kind {
	case "artifact":
		if raw.Slug == nil {
			return errors.New("artifact target requires slug")
		}
		t.Value = DomainTargetArtifact{Slug: *raw.Slug}
	case "all_public":
		t.Value = DomainTargetAllPublic{}
	default:
		return fmt.Errorf("unknown domain target kind %q", raw.Kind)
	}
	return nil
}

// Domain describes a custom public domain attached to Mixtape Artifacts.
type Domain struct {
	Name      DomainName   `json:"name"`
	Challenge string       `json:"challenge"`
	Status    DomainStatus `json:"status"`
	Target    DomainTarget `json:"target"`
	CheckedAt *uint64      `json:"checked_at"`
}

// Check enforces that wildcard domains always target AllPublic.
func (d Domain) Check() error {
	if _, wild := d.Name.Value.(DomainWildcard); wild {
		if _, all := d.Target.Value.(DomainTargetAllPublic); !all {
			return badName("A wildcard domain serves every public artifact, each on its own name.")
		}
	}
	return nil
}

// Settings models mixtape/artifacts.toml.
type Settings struct {
	Enabled bool `json:"enabled"`
}

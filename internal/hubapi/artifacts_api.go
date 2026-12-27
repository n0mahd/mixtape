package hubapi

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/secret"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

const (
	artifactBlobBodyCap int64 = 26 << 20
	artifactZipBodyCap  int64 = 101 << 20
)

func (s *State) artifactCaller(w http.ResponseWriter, r *http.Request) (artifacts.Publisher, bool) {
	if s.ArtifactsActive() == nil {
		writeJSONError(w, http.StatusNotFound, "Artifacts is off.")
		return artifacts.Publisher{}, false
	}
	if s.Writer == nil {
		writeJSONError(w, http.StatusForbidden, "This hub is read-only, so it takes no tokens.")
		return artifacts.Publisher{}, false
	}
	if _, ok := s.Writer.Tokens.Check(r.Header); ok {
		return artifacts.CLIPublisher(), true
	}
	if cl, ok := s.Writer.Clients.Authenticate(r.Header); ok {
		return artifacts.AgentPublisher(cl.Machine), true
	}
	writeJSONError(w, http.StatusUnauthorized, "Send your CLI token (`mxtp login`) or this machine's client token as a Bearer token.")
	return artifacts.Publisher{}, false
}

func (s *State) artifactOwnerCLI(w http.ResponseWriter, r *http.Request) (artifacts.Publisher, bool) {
	by, ok := s.artifactCaller(w, r)
	if !ok {
		return artifacts.Publisher{}, false
	}
	if by.IsAgent() {
		writeJSONError(w, http.StatusForbidden, "Agents can't change who sees an artifact, share it, manage domains or delete it; ask the owner to do it in the hub or with the CLI token.")
		return artifacts.Publisher{}, false
	}
	return by, true
}

func (s *State) requireActiveArtifactStore(w http.ResponseWriter) (artifacts.ArtifactStore, bool) {
	st := s.ArtifactsActive()
	if st == nil {
		writeJSONError(w, http.StatusNotFound, "Artifacts is off.")
		return nil, false
	}
	return st, true
}

func writeArtifactStoreErr(w http.ResponseWriter, err error) {
	var se artifacts.StoreError
	if errors.As(err, &se) {
		status := http.StatusBadRequest
		switch se.Kind {
		case artifacts.StoreErrInvalid, artifacts.StoreErrSecret:
			status = http.StatusBadRequest
		case artifacts.StoreErrNotFound:
			status = http.StatusNotFound
		case artifacts.StoreErrRefused:
			status = http.StatusForbidden
		case artifacts.StoreErrQuota:
			status = http.StatusRequestEntityTooLarge
		case artifacts.StoreErrConflict:
			status = http.StatusConflict
		case artifacts.StoreErrIO:
			status = http.StatusInternalServerError
		}
		writeJSONError(w, status, se.Error())
		return
	}
	writeJSONError(w, http.StatusInternalServerError, err.Error())
}

func etagMatches(h http.Header, etag string) bool {
	for _, val := range h.Values("If-None-Match") {
		for _, part := range strings.Split(val, ",") {
			t := strings.TrimSpace(part)
			if t == "*" || strings.TrimPrefix(t, "W/") == etag {
				return true
			}
		}
	}
	return false
}

// HandleAPIArtifactsIndex serves `GET /api/artifacts/index` with ETag/304 support.
func (s *State) HandleAPIArtifactsIndex(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.artifactCaller(w, r); !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	etag := fmt.Sprintf(`"%d"`, st.Generation())
	if etagMatches(r.Header, etag) {
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	list, err := st.List(false)
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	summaries := make([]artifacts.ArtifactSummary, 0, len(list))
	for _, a := range list {
		summaries = append(summaries, artifacts.ArtifactSummaryOf(a, liveShareCount(st, a.Slug)))
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	writeJSON(w, http.StatusOK, artifacts.ArtifactIndex{
		Artifacts:  summaries,
		UsageBytes: st.UsageBytes(),
		QuotaBytes: st.QuotaBytes(),
	})
}

// HandleAPIArtifactShow serves `GET /api/artifacts/{slug}`.
func (s *State) HandleAPIArtifactShow(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactCaller(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	art, err := st.Get(slug)
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	if _, err := artifacts.May(by, artifacts.ActionRead{}, art, 0); err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	if art == nil {
		writeJSONError(w, http.StatusNotFound, "Artifact not found.")
		return
	}
	type versionRow struct {
		Version    artifacts.VersionNo `json:"version"`
		Message    string              `json:"message"`
		By         artifacts.Publisher `json:"by"`
		At         uint64              `json:"at"`
		TotalBytes uint64              `json:"total_bytes"`
		NewBytes   uint64              `json:"new_bytes"`
		Files      int                 `json:"files"`
	}
	versions := make([]versionRow, 0)
	for n := art.Latest; n >= 1 && len(versions) < 200; n-- {
		v, vok := artifacts.NewVersionNo(n)
		if !vok {
			continue
		}
		if m, merr := st.Manifest(slug, v); merr == nil && m != nil {
			versions = append(versions, versionRow{
				Version:    v,
				Message:    m.Message,
				By:         m.By,
				At:         m.At,
				TotalBytes: m.TotalBytes,
				NewBytes:   m.NewBytes,
				Files:      len(m.Files),
			})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"artifact": art,
		"shares":   liveShareCount(st, slug),
		"versions": versions,
	})
}

// HandleAPIArtifactManifest serves `GET /api/artifacts/{slug}/v/{n}`.
func (s *State) HandleAPIArtifactManifest(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactCaller(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	n, err := strconv.ParseUint(r.PathValue("n"), 10, 32)
	if err != nil || n == 0 {
		writeJSONError(w, http.StatusNotFound, "Invalid version number.")
		return
	}
	v, _ := artifacts.NewVersionNo(uint32(n))
	art, err := st.Get(slug)
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	if _, mayErr := artifacts.May(by, artifacts.ActionRead{}, art, 0); mayErr != nil {
		writeArtifactStoreErr(w, mayErr)
		return
	}
	m, err := st.Manifest(slug, v)
	if err != nil || m == nil {
		writeJSONError(w, http.StatusNotFound, "Version not found.")
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// handleAPIArtifactTwoSeg dispatches `GET /api/artifacts/blob/{sha}`,
// `GET /api/artifacts/{slug}/comments`, and `GET /api/artifacts/{slug}/export.zip`
// cleanly without Go ServeMux wildcard ambiguity.
func (s *State) handleAPIArtifactTwoSeg(w http.ResponseWriter, r *http.Request) {
	a := r.PathValue("a")
	b := r.PathValue("b")
	if a == "blob" {
		r.SetPathValue("sha", b)
		s.HandleAPIArtifactBlob(w, r)
		return
	}
	if b == "comments" {
		r.SetPathValue("slug", a)
		s.HandleAPIArtifactCommentsGet(w, r)
		return
	}
	if b == "export.zip" {
		r.SetPathValue("slug", a)
		s.HandleAPIArtifactExportZip(w, r)
		return
	}
	writeJSONError(w, http.StatusNotFound, "Not in the mixtape.")
}

// HandleAPIArtifactBlob serves `GET /api/artifacts/blob/{sha}` (immutable, NoCompress).
func (s *State) HandleAPIArtifactBlob(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.artifactCaller(w, r); !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	id, err := artifacts.ParseBlobID(r.PathValue("sha"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "That isn't a SHA-256.")
		return
	}
	// Verify blob belongs to at least one live (non-deleted) artifact version.
	referenced := false
	list, err := st.List(false)
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	for _, a := range list {
		for n := a.Latest; n >= 1; n-- {
			v, vok := artifacts.NewVersionNo(n)
			if !vok {
				continue
			}
			m, merr := st.Manifest(a.Slug, v)
			if merr != nil || m == nil {
				continue
			}
			for _, f := range m.Files {
				if f.Blob == id {
					referenced = true
					break
				}
			}
			if referenced {
				break
			}
		}
		if referenced {
			break
		}
	}
	if !referenced {
		writeJSONError(w, http.StatusNotFound, "No version names that blob.")
		return
	}
	rc, err := st.OpenBlob(id)
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	defer func() { ignoreErr(rc.Close()) }()
	webauth.MarkNoCompress(w)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	w.Header().Set("Content-Disposition", "attachment")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("ETag", fmt.Sprintf(`"%s"`, id.Hex()))
	w.WriteHeader(http.StatusOK)
	_, cErr := io.Copy(w, rc)
	ignoreErr(cErr)
}

// HandleAPIArtifactPublishStart serves `POST /api/artifacts/{slug}/publish/start`.
func (s *State) HandleAPIArtifactPublishStart(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactCaller(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	var req artifacts.PublishStart
	if derr := decodeBoundedJSON(r, DefaultMaxJSONBody, &req); derr != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid publish start request.")
		return
	}
	req.Slug = string(slug)
	res, err := st.Start(by, req)
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// HandleAPIArtifactPutBlob serves `PUT /api/artifacts/{slug}/draft/{id}/blob/{sha}`.
func (s *State) HandleAPIArtifactPutBlob(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactCaller(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	expected, err := artifacts.ParseBlobID(r.PathValue("sha"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "That isn't a SHA-256.")
		return
	}
	data, err := readBoundedBody(r, artifactBlobBodyCap)
	if err != nil {
		if errors.Is(err, ErrBodyTooLarge) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "Blob exceeds size cap.")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "Couldn't read blob.")
		return
	}
	id, err := st.PutBlob(by, &expected, artifacts.MaxFileBytes, bytes.NewReader(data))
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sha256": id.Hex()})
}

// HandleAPIArtifactFinish serves `POST /api/artifacts/{slug}/draft/{id}/finish`.
func (s *State) HandleAPIArtifactFinish(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactCaller(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	draft := r.PathValue("id")
	pub, err := st.Finish(by, artifacts.PublishFinish{Draft: draft})
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, pub)
}

// HandleAPIArtifactPromote serves `POST /api/artifacts/{slug}/promote`.
func (s *State) HandleAPIArtifactPromote(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactCaller(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	var req artifacts.Promote
	if derr := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); derr != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid promote payload.")
		return
	}
	art, err := st.Promote(by, slug, req.Version)
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, art)
}

// HandleAPIArtifactCommentsGet serves `GET /api/artifacts/{slug}/comments[?version=N&unresolved=true]`.
func (s *State) HandleAPIArtifactCommentsGet(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactCaller(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	var wantVersion *uint32
	if rawV := strings.TrimSpace(r.URL.Query().Get("version")); rawV != "" {
		n, perr := strconv.ParseUint(rawV, 10, 32)
		if perr != nil || n == 0 {
			writeJSONError(w, http.StatusBadRequest, "Invalid version filter.")
			return
		}
		v := uint32(n)
		wantVersion = &v
	}
	unresolvedOnly := false
	if rawU := strings.TrimSpace(r.URL.Query().Get("unresolved")); rawU != "" {
		if strings.EqualFold(rawU, "true") || rawU == "1" {
			unresolvedOnly = true
		} else if !strings.EqualFold(rawU, "false") && rawU != "0" {
			writeJSONError(w, http.StatusBadRequest, "Invalid unresolved filter.")
			return
		}
	}
	art, err := st.Get(slug)
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	if _, mayErr := artifacts.May(by, artifacts.ActionRead{}, art, 0); mayErr != nil {
		writeArtifactStoreErr(w, mayErr)
		return
	}
	list, err := st.Comments(slug)
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	filtered := make([]artifacts.Comment, 0, len(list))
	for _, c := range list {
		if wantVersion != nil && uint32(c.Version) != *wantVersion {
			continue
		}
		if unresolvedOnly && c.Resolved {
			continue
		}
		filtered = append(filtered, c)
	}
	writeJSON(w, http.StatusOK, map[string]any{"comments": filtered})
}

type apiCommentPostReq struct {
	Version  *artifacts.VersionNo `json:"version,omitempty"`
	Path     *string              `json:"path,omitempty"`
	Body     string               `json:"body"`
	ReplyTo  *string              `json:"reply_to,omitempty"`
	Resolve  *string              `json:"resolve,omitempty"`
	Resolved *bool                `json:"resolved,omitempty"`
}

// HandleAPIArtifactCommentsPost serves `POST /api/artifacts/{slug}/comments`.
func (s *State) HandleAPIArtifactCommentsPost(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactCaller(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	var req apiCommentPostReq
	if derr := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); derr != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid comment request.")
		return
	}
	if req.Resolve != nil {
		on := true
		if req.Resolved != nil {
			on = *req.Resolved
		}
		if rerr := st.ResolveComment(by, slug, *req.Resolve, on); rerr != nil {
			writeArtifactStoreErr(w, rerr)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": *req.Resolve, "resolved": on})
		return
	}
	var ver artifacts.VersionNo
	if req.Version != nil {
		ver = *req.Version
	} else if req.ReplyTo != nil {
		comments, cerr := st.Comments(slug)
		if cerr != nil {
			writeArtifactStoreErr(w, cerr)
			return
		}
		found := false
		for _, c := range comments {
			if c.ID == *req.ReplyTo {
				ver = c.Version
				found = true
				break
			}
		}
		if !found {
			writeJSONError(w, http.StatusBadRequest, "That comment isn't there any more.")
			return
		}
	} else {
		writeJSONError(w, http.StatusBadRequest, "Pick a version.")
		return
	}
	made, err := st.AddComment(by, slug, artifacts.NewComment{
		Version: ver,
		Path:    req.Path,
		Body:    req.Body,
		ReplyTo: req.ReplyTo,
	})
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, made)
}

// ---------------------------------------------------------------- Zip Import & Export

const (
	zipEOCDSig             uint32 = 0x06054b50
	zip64LocatorSig        uint32 = 0x07064b50
	zipCDHSig              uint32 = 0x02014b50
	zipLFHSig              uint32 = 0x04034b50
	artifactProbeMax              = 256
	artifactProbeDelay            = 5 * time.Second
	artifactDNSTimeout            = 3 * time.Second
	artifactMaxConfigBytes        = uint64(64 * 1024)
)

type parsedZipEntry struct {
	name   string
	method uint16
	crc    uint32
	csize  uint64
	usize  uint64
	dataAt int
}

func zipU16(b []byte, at int) (uint16, error) {
	if at < 0 || at+2 > len(b) {
		return 0, errors.New("that isn't a zip file Mixtape can read: cut short")
	}
	return binary.LittleEndian.Uint16(b[at : at+2]), nil
}

func zipU32(b []byte, at int) (uint32, error) {
	if at < 0 || at+4 > len(b) {
		return 0, errors.New("that isn't a zip file Mixtape can read: cut short")
	}
	return binary.LittleEndian.Uint32(b[at : at+4]), nil
}

func zipHas64Extra(extra []byte) bool {
	for i := 0; i+4 <= len(extra); {
		id := binary.LittleEndian.Uint16(extra[i : i+2])
		sz := int(binary.LittleEndian.Uint16(extra[i+2 : i+4]))
		if id == 0x0001 {
			return true
		}
		i += 4 + sz
	}
	return false
}

func zipSkippable(name string) bool {
	if strings.HasPrefix(name, "__MACOSX/") {
		return true
	}
	parts := strings.Split(name, "/")
	return len(parts) > 0 && parts[len(parts)-1] == ".DS_Store"
}

func parseStrictZipEntries(b []byte) ([]parsedZipEntry, error) {
	if len(b) < 22 {
		return nil, errors.New("that isn't a zip file Mixtape can read: too short")
	}
	lowest := 0
	if len(b) > 22+65535 {
		lowest = len(b) - (22 + 65535)
	}
	eocd := -1
	for i := len(b) - 22; i >= lowest; i-- {
		if sig, err := zipU32(b, i); err == nil && sig == zipEOCDSig {
			eocd = i
			break
		}
	}
	if eocd < 0 {
		return nil, errors.New("that isn't a zip file Mixtape can read: no end of central directory")
	}
	if eocd >= 20 {
		if sig, err := zipU32(b, eocd-20); err == nil && sig == zip64LocatorSig {
			return nil, errors.New("zip64 archives aren't supported; zip a smaller site")
		}
	}
	disk, err := zipU16(b, eocd+4)
	if err != nil {
		return nil, err
	}
	cdDisk, err := zipU16(b, eocd+6)
	if err != nil {
		return nil, err
	}
	diskEntries, err := zipU16(b, eocd+8)
	if err != nil {
		return nil, err
	}
	count, err := zipU16(b, eocd+10)
	if err != nil {
		return nil, err
	}
	cdSize, err := zipU32(b, eocd+12)
	if err != nil {
		return nil, err
	}
	cdAt, err := zipU32(b, eocd+16)
	if err != nil {
		return nil, err
	}
	if count == 0xFFFF || cdSize == 0xFFFFFFFF || cdAt == 0xFFFFFFFF {
		return nil, errors.New("zip64 archives aren't supported; zip a smaller site")
	}
	if disk != 0 || cdDisk != 0 || diskEntries != count {
		return nil, errors.New("split zip archives aren't supported")
	}
	cdStart := int(cdAt)
	cdEnd := cdStart + int(cdSize)
	if cdStart < 0 || cdEnd < cdStart || cdEnd > eocd {
		return nil, errors.New("that isn't a zip file Mixtape can read: central directory out of bounds")
	}

	var out []parsedZipEntry
	seenExact := map[string]struct{}{}
	pos := cdStart
	var totalBytes uint64
	filesCount := 0

	for range int(count) {
		sig, err := zipU32(b, pos)
		if err != nil || sig != zipCDHSig {
			return nil, errors.New("that isn't a zip file Mixtape can read: bad central directory entry")
		}
		madeBy, err := zipU16(b, pos+4)
		if err != nil {
			return nil, err
		}
		flags, err := zipU16(b, pos+8)
		if err != nil {
			return nil, err
		}
		method, err := zipU16(b, pos+10)
		if err != nil {
			return nil, err
		}
		crc, err := zipU32(b, pos+16)
		if err != nil {
			return nil, err
		}
		csize32, err := zipU32(b, pos+20)
		if err != nil {
			return nil, err
		}
		usize32, err := zipU32(b, pos+24)
		if err != nil {
			return nil, err
		}
		nlen, err := zipU16(b, pos+28)
		if err != nil {
			return nil, err
		}
		elen, err := zipU16(b, pos+30)
		if err != nil {
			return nil, err
		}
		clen, err := zipU16(b, pos+32)
		if err != nil {
			return nil, err
		}
		attrs, err := zipU32(b, pos+38)
		if err != nil {
			return nil, err
		}
		local32, err := zipU32(b, pos+42)
		if err != nil {
			return nil, err
		}
		nameStart := pos + 46
		nameEnd := nameStart + int(nlen)
		extraEnd := nameEnd + int(elen)
		nextPos := extraEnd + int(clen)
		if nextPos > eocd {
			return nil, errors.New("that isn't a zip file Mixtape can read: central directory out of bounds")
		}
		nameBytes := b[nameStart:nameEnd]
		extra := b[nameEnd:extraEnd]
		pos = nextPos

		if csize32 == 0xFFFFFFFF || usize32 == 0xFFFFFFFF || local32 == 0xFFFFFFFF || zipHas64Extra(extra) {
			return nil, errors.New("zip64 archives aren't supported; zip a smaller site")
		}
		if !utf8.Valid(nameBytes) {
			return nil, errors.New("a file name in the zip isn't UTF-8")
		}
		name := string(nameBytes)
		if flags&0x0001 != 0 || flags&0x0040 != 0 {
			return nil, fmt.Errorf("%s is encrypted; zip it without a password", name)
		}
		// POSIX external file attributes apply to Unix (3) and macOS (19).
		if hostOS := madeBy >> 8; hostOS == 3 || hostOS == 19 {
			ft := (attrs >> 16) & 0o170000
			if ft == 0o120000 {
				return nil, fmt.Errorf("%s is a symlink; zips may hold only files", name)
			}
			if strings.HasSuffix(name, "/") {
				if ft != 0 && ft != 0o040000 {
					return nil, fmt.Errorf("%s has an unsupported file type; zips may hold only regular files and directories", name)
				}
			} else if ft != 0 && ft != 0o100000 {
				return nil, fmt.Errorf("%s is not a regular file; zips may hold only regular files", name)
			}
		}
		if _, dup := seenExact[name]; dup {
			return nil, fmt.Errorf("%s is in the zip twice", name)
		}
		seenExact[name] = struct{}{}
		if strings.HasSuffix(name, "/") {
			continue
		}
		if method != 0 && method != 8 {
			return nil, fmt.Errorf("%s uses a compression Mixtape can't read; use plain zip (deflate)", name)
		}
		csize := uint64(csize32)
		usize := uint64(usize32)
		if method == 0 && csize != usize {
			return nil, errors.New("that isn't a zip file Mixtape can read: stored entry sizes differ")
		}
		if usize > artifacts.MaxFileBytes {
			return nil, fmt.Errorf("%s is over %d MB", name, artifacts.MaxFileBytes>>20)
		}
		denom := csize
		if denom == 0 {
			denom = 1
		}
		if usize > denom*artifacts.MaxZipRatio {
			return nil, fmt.Errorf("%s inflates more than %d to 1; that looks like a zip bomb", name, artifacts.MaxZipRatio)
		}
		totalBytes += usize
		if totalBytes > artifacts.MaxVersionBytes {
			return nil, fmt.Errorf("the zip unpacks to more than %d MB", artifacts.MaxVersionBytes>>20)
		}
		filesCount++
		if filesCount > artifacts.MaxFilesPerVersion {
			return nil, fmt.Errorf("the zip holds more than %d files", artifacts.MaxFilesPerVersion)
		}

		// Local header must match central directory.
		local := int(local32)
		lsig, err := zipU32(b, local)
		if err != nil || lsig != zipLFHSig {
			return nil, errors.New("that isn't a zip file Mixtape can read: bad local header")
		}
		lflags, err := zipU16(b, local+6)
		if err != nil {
			return nil, err
		}
		lmethod, err := zipU16(b, local+8)
		if err != nil {
			return nil, err
		}
		lnlen, err := zipU16(b, local+26)
		if err != nil {
			return nil, err
		}
		lextra, err := zipU16(b, local+28)
		if err != nil {
			return nil, err
		}
		lnameStart := local + 30
		lnameEnd := lnameStart + int(lnlen)
		dataAt := lnameEnd + int(lextra)
		if dataAt > cdStart || dataAt < lnameStart {
			return nil, errors.New("that isn't a zip file Mixtape can read: cut short")
		}
		lname := b[lnameStart:lnameEnd]
		if !bytes.Equal(lname, nameBytes) || lmethod != method || (lflags&0x0001) != (flags&0x0001) {
			return nil, fmt.Errorf("%s: the zip's directory and its file headers disagree", name)
		}
		if lflags&0x0008 == 0 {
			lcrc, crcErr := zipU32(b, local+14)
			if crcErr != nil {
				return nil, crcErr
			}
			lc, lcErr := zipU32(b, local+18)
			if lcErr != nil {
				return nil, lcErr
			}
			lu, luErr := zipU32(b, local+22)
			if luErr != nil {
				return nil, luErr
			}
			if lcrc != crc || uint64(lc) != csize || uint64(lu) != usize {
				return nil, fmt.Errorf("%s: the zip's directory and its file headers disagree", name)
			}
		}
		if csize > uint64(cdStart-dataAt) { // #nosec G115 -- cdStart >= dataAt verified above
			return nil, errors.New("that isn't a zip file Mixtape can read: entry out of bounds")
		}
		out = append(out, parsedZipEntry{
			name:   name,
			method: method,
			crc:    crc,
			csize:  csize,
			usize:  usize,
			dataAt: dataAt,
		})
	}
	return out, nil
}

func inflateCheckedZipEntry(b []byte, e parsedZipEntry) ([]byte, error) {
	if e.dataAt < 0 || e.dataAt > len(b) || e.csize > uint64(len(b)-e.dataAt) { // #nosec G115 -- len(b) >= e.dataAt checked above
		return nil, fmt.Errorf("%s: entry out of bounds", e.name)
	}
	raw := b[e.dataAt : e.dataAt+int(e.csize)] // #nosec G115 -- e.csize bounded by len(b)-e.dataAt above
	var src io.Reader
	if e.method == 8 {
		fr := flate.NewReader(bytes.NewReader(raw))
		defer func() { ignoreErr(fr.Close()) }()
		src = fr
	} else {
		src = bytes.NewReader(raw)
	}
	if e.usize > artifacts.MaxFileBytes {
		return nil, fmt.Errorf("%s: exceeds max file size", e.name)
	}
	limited := io.LimitReader(src, int64(e.usize)+1) // #nosec G115 -- e.usize <= artifacts.MaxFileBytes (25 MiB)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("%s: failed to decompress: %w", e.name, err)
	}
	if uint64(len(data)) > e.usize {
		return nil, fmt.Errorf("%s: entry is longer than its header says", e.name)
	}
	if uint64(len(data)) != e.usize {
		return nil, fmt.Errorf("%s: entry size doesn't match its header", e.name)
	}
	if crc32.ChecksumIEEE(data) != e.crc {
		return nil, fmt.Errorf("%s: entry checksum doesn't match", e.name)
	}
	return data, nil
}

const artifactZipBinaryPrintableRunMinBytes = 16

// scanZipEntryForSecret scans both valid UTF-8 text and printable ASCII runs
// inside binary payloads so secrets cannot bypass the pre-PutBlob gate
// (matching internal/store/artifacts_store.go).
func scanZipEntryForSecret(data []byte) (line int, found bool) {
	if utf8.Valid(data) {
		if ln, ok := secret.FirstLine(string(data)); ok {
			return ln, true
		}
		return 0, false
	}
	var runs []string
	start := -1
	for i, b := range data {
		isPrintable := (b >= 0x20 && b <= 0x7e) || b == '\t'
		if isPrintable {
			if start < 0 {
				start = i
			}
		} else if start >= 0 {
			if i-start >= artifactZipBinaryPrintableRunMinBytes {
				runs = append(runs, string(data[start:i]))
			}
			start = -1
		}
	}
	if start >= 0 && len(data)-start >= artifactZipBinaryPrintableRunMinBytes {
		runs = append(runs, string(data[start:]))
	}
	if len(runs) == 0 {
		return 0, false
	}
	if ln, ok := secret.FirstLine(strings.Join(runs, "\n")); ok {
		return ln, true
	}
	return 0, false
}

// HandleAPIArtifactZip serves `POST /api/artifacts/{slug}/zip`.
func (s *State) HandleAPIArtifactZip(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactCaller(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	q := r.URL.Query()
	var title *string
	if t := strings.TrimSpace(q.Get("title")); t != "" {
		title = &t
	}
	message := strings.TrimSpace(q.Get("message"))
	if message == "" {
		message = "Uploaded a .zip"
	}
	target := artifacts.TargetLive
	if rawTarget := strings.TrimSpace(q.Get("target")); rawTarget != "" {
		if strings.EqualFold(rawTarget, "preview") {
			target = artifacts.TargetPreview
		} else if !strings.EqualFold(rawTarget, "live") {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("Unknown target %q; use live or preview.", rawTarget))
			return
		}
	}

	existing, err := st.Get(slug)
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	if _, mayErr := artifacts.May(by, artifacts.ActionPublish{Target: target}, existing, liveShareCount(st, slug)); mayErr != nil {
		writeArtifactStoreErr(w, mayErr)
		return
	}

	body, err := readBoundedBody(r, artifactZipBodyCap)
	if err != nil {
		if errors.Is(err, ErrBodyTooLarge) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "Zip exceeds maximum upload size.")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "Couldn't read zip upload.")
		return
	}

	allEntries, err := parseStrictZipEntries(body)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	kept := make([]parsedZipEntry, 0, len(allEntries))
	for _, e := range allEntries {
		if !zipSkippable(e.name) {
			kept = append(kept, e)
		}
	}
	if len(kept) == 0 {
		writeJSONError(w, http.StatusBadRequest, "The zip holds no files.")
		return
	}

	// Strip a single common top-level directory prefix if all kept entries share it.
	prefix := ""
	if top, _, hasSlash := strings.Cut(kept[0].name, "/"); hasSlash {
		if _, fpErr := artifacts.NewFilePath(top); fpErr == nil {
			cand := top + "/"
			allMatch := true
			for _, e := range kept {
				if !strings.HasPrefix(e.name, cand) {
					allMatch = false
					break
				}
			}
			if allMatch {
				prefix = cand
			}
		}
	}

	type stagedZipFile struct {
		path artifacts.FilePath
		data []byte
	}
	var (
		staged    []stagedZipFile
		configPtr *string
		seenLower = map[string]struct{}{}
	)
	// Pass 1: inflate, validate, and secret-scan ALL entries before writing any blob.
	for _, e := range kept {
		rel := strings.TrimPrefix(e.name, prefix)
		low := strings.ToLower(rel)
		if _, dup := seenLower[low]; dup {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("%s is in the zip twice (or in two cases).", rel))
			return
		}
		seenLower[low] = struct{}{}

		data, infErr := inflateCheckedZipEntry(body, e)
		if infErr != nil {
			writeJSONError(w, http.StatusBadRequest, infErr.Error())
			return
		}
		if isArtifactConfigPath(rel) {
			if uint64(len(data)) > artifactMaxConfigBytes {
				writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("%s exceeds %d bytes.", rel, artifactMaxConfigBytes))
				return
			}
			if !utf8.Valid(data) {
				writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("%s isn't UTF-8 text.", rel))
				return
			}
			txt := string(data)
			if serr := NoSecret(rel, txt); serr != nil {
				writeJSONError(w, http.StatusBadRequest, serr.Error())
				return
			}
			if configPtr == nil || rel == "mixtape-artifact.json" {
				cp := txt
				configPtr = &cp
			}
			continue
		}
		fp, fpErr := artifacts.NewFilePath(rel)
		if fpErr != nil {
			writeJSONError(w, http.StatusBadRequest, fpErr.Error())
			return
		}
		if line, bad := scanZipEntryForSecret(data); bad {
			writeArtifactStoreErr(w, artifacts.StoreError{
				Kind: artifacts.StoreErrSecret,
				Path: fp.String(),
				Line: line,
			})
			return
		}
		staged = append(staged, stagedZipFile{path: fp, data: data})
	}
	if len(staged) == 0 {
		writeJSONError(w, http.StatusBadRequest, "The zip holds no files to serve.")
		return
	}

	// Pass 2: persist blobs only after every zip entry has passed validation and secret scanning.
	wireFiles := make([]artifacts.WireFile, 0, len(staged))
	for _, sf := range staged {
		blobID, putErr := st.PutBlob(by, nil, uint64(len(sf.data)), bytes.NewReader(sf.data))
		if putErr != nil {
			writeArtifactStoreErr(w, putErr)
			return
		}
		wireFiles = append(wireFiles, artifacts.WireFile{
			Path:   sf.path.String(),
			SHA256: blobID,
			Size:   uint64(len(sf.data)),
		})
	}

	started, err := st.Start(by, artifacts.PublishStart{
		Slug:    slug.String(),
		Title:   title,
		Files:   wireFiles,
		Config:  configPtr,
		Message: &message,
		Target:  target,
	})
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	if len(started.Missing) > 0 {
		writeJSONError(w, http.StatusBadRequest, "The zip's files didn't all reach the store.")
		return
	}
	pub, err := st.Finish(by, artifacts.PublishFinish{Draft: started.Draft})
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	if len(started.Warnings) > 0 {
		pub.Warnings = append(started.Warnings, pub.Warnings...)
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, pub)
}

func siteConfigIsDefault(cfg artifacts.SiteConfig) bool {
	def := artifacts.DefaultSiteConfig()
	return cfg.CleanURLs == def.CleanURLs &&
		cfg.Listing == def.Listing &&
		cfg.Fallback == nil &&
		len(cfg.Redirects) == 0 &&
		len(cfg.Headers) == 0 &&
		cfg.Meta.Title == "" &&
		cfg.Meta.Description == "" &&
		cfg.Meta.Favicon == nil
}

// HandleAPIArtifactExportZip serves `GET /api/artifacts/{slug}/export.zip[?v=N]`.
func (s *State) HandleAPIArtifactExportZip(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactCaller(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	art, err := st.Get(slug)
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	if _, mayErr := artifacts.May(by, artifacts.ActionRead{}, art, 0); mayErr != nil {
		writeArtifactStoreErr(w, mayErr)
		return
	}
	if art == nil {
		writeJSONError(w, http.StatusNotFound, "Artifact not found.")
		return
	}
	var wantVer artifacts.VersionNo
	if rawV := strings.TrimSpace(r.URL.Query().Get("v")); rawV != "" {
		n, perr := strconv.ParseUint(rawV, 10, 32)
		if perr != nil || n == 0 {
			writeJSONError(w, http.StatusNotFound, "Invalid version number.")
			return
		}
		v, vok := artifacts.NewVersionNo(uint32(n))
		if !vok {
			writeJSONError(w, http.StatusNotFound, "Invalid version number.")
			return
		}
		wantVer = v
	} else {
		switch {
		case art.Live != nil:
			wantVer = *art.Live
		case art.Preview != nil:
			wantVer = *art.Preview
		default:
			v, vok := artifacts.NewVersionNo(art.Latest)
			if !vok {
				writeJSONError(w, http.StatusNotFound, "Version not found.")
				return
			}
			wantVer = v
		}
	}
	manifest, err := st.Manifest(slug, wantVer)
	if err != nil || manifest == nil {
		writeJSONError(w, http.StatusNotFound, "Version not found.")
		return
	}

	paths := make([]artifacts.FilePath, 0, len(manifest.Files))
	for fp := range manifest.Files {
		paths = append(paths, fp)
	}
	sort.Slice(paths, func(i, j int) bool { return paths[i].String() < paths[j].String() })

	// Stream zip entries into response with NoCompress.
	fileName := fmt.Sprintf("%s-v%d.zip", slug.String(), manifest.Version.Get())
	webauth.MarkNoCompress(w)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, fileName))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)

	zw := zip.NewWriter(w)
	for _, fp := range paths {
		entry := manifest.Files[fp]
		rc, oErr := st.OpenBlob(entry.Blob)
		if oErr != nil {
			ignoreErr(zw.Close())
			return
		}
		hdr := &zip.FileHeader{
			Name:   fp.String(),
			Method: zip.Deflate,
		}
		fw, cErr := zw.CreateHeader(hdr)
		if cErr != nil {
			ignoreErr(rc.Close())
			ignoreErr(zw.Close())
			return
		}
		_, cpErr := io.Copy(fw, io.LimitReader(rc, int64(artifacts.MaxFileBytes)+1))
		ignoreErr(rc.Close())
		if cpErr != nil {
			ignoreErr(zw.Close())
			return
		}
	}
	if !siteConfigIsDefault(manifest.Config) {
		if cfgJSON := artifactConfigToJSON(manifest.Config); cfgJSON != nil {
			if fw, cErr := zw.CreateHeader(&zip.FileHeader{Name: "mixtape-artifact.json", Method: zip.Deflate}); cErr == nil {
				_, wErr := fw.Write([]byte(*cfgJSON))
				ignoreErr(wErr)
			}
		}
	}
	ignoreErr(zw.Close())
}

// ---------------------------------------------------------------- Owner CLI Artifact Admin APIs

type visibilityReq struct {
	Visibility artifacts.Visibility `json:"visibility"`
}

// HandleAdminArtifactVisibility serves `POST /api/admin/artifacts/{slug}/visibility`.
func (s *State) HandleAdminArtifactVisibility(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactOwnerCLI(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	var req visibilityReq
	if derr := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); derr != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid visibility request.")
		return
	}
	art, err := st.SetVisibility(by, slug, req.Visibility)
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, art)
}

// HandleAdminArtifactDelete serves `POST /api/admin/artifacts/{slug}/delete`.
func (s *State) HandleAdminArtifactDelete(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactOwnerCLI(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	if err := st.Delete(by, slug); err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

// HandleAdminArtifactRestore serves `POST /api/admin/artifacts/{slug}/restore`.
func (s *State) HandleAdminArtifactRestore(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactOwnerCLI(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	if err := st.Restore(by, slug); err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, map[string]any{"restored": true})
}

// adminShareView serializes a ShareLink without its token hash or password hash.
type adminShareView struct {
	ID        string               `json:"id"`
	Label     string               `json:"label"`
	Version   *artifacts.VersionNo `json:"version"`
	ExpiresAt *uint64              `json:"expires_at"`
	Password  bool                 `json:"password"`
	CreatedAt uint64               `json:"created_at"`
	Revoked   bool                 `json:"revoked"`
	Live      bool                 `json:"live"`
}

func makeAdminShareView(l artifacts.ShareLink, now uint64) adminShareView {
	return adminShareView{
		ID:        l.ID,
		Label:     l.Label,
		Version:   l.Version,
		ExpiresAt: l.ExpiresAt,
		Password:  l.Password != nil,
		CreatedAt: l.CreatedAt,
		Revoked:   l.Revoked,
		Live:      l.Live(now),
	}
}

func (s *State) artifactPublicOrigin() string {
	if orig := strings.TrimRight(strings.TrimSpace(s.ArtifactPublicOrigin), "/"); orig != "" {
		return orig
	}
	if s.Writer != nil && s.Writer.StateDir != "" {
		p := filepath.Join(s.Writer.StateDir, "artifacts", "public.json")
		if raw, err := safefs.ReadBoundedRegular(p, 64*1024); err == nil {
			var saved struct {
				PublicURL string `json:"public_url"`
			}
			if json.Unmarshal(raw, &saved) == nil {
				if orig := strings.TrimRight(strings.TrimSpace(saved.PublicURL), "/"); orig != "" {
					return orig
				}
			}
		}
	}
	if s.Writer != nil {
		return strings.TrimRight(strings.TrimSpace(s.Writer.CurrentOrigin()), "/")
	}
	return ""
}

func parseShareExpiresDays(raw *string) (uint64, bool, error) {
	if raw == nil {
		return 0, false, nil
	}
	trimmed := strings.TrimSpace(*raw)
	if trimmed == "" || strings.EqualFold(trimmed, "never") {
		return 0, false, nil
	}
	trimmed = strings.TrimSuffix(trimmed, "d")
	d, err := strconv.ParseUint(trimmed, 10, 64)
	if err != nil || d < 1 || d > 365 {
		return 0, false, errors.New("a link expires in 1 to 365 days (1d, 7d, 30d) or never")
	}
	return d, true, nil
}

// HandleAdminArtifactSharesList serves `GET /api/admin/artifacts/{slug}/shares`.
func (s *State) HandleAdminArtifactSharesList(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactOwnerCLI(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	art, err := st.Get(slug)
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	if _, mayErr := artifacts.May(by, artifacts.ActionRead{}, art, 0); mayErr != nil {
		writeArtifactStoreErr(w, mayErr)
		return
	}
	shares, err := st.Shares(slug)
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	now := nowUnix()
	views := make([]adminShareView, 0, len(shares))
	for _, l := range shares {
		views = append(views, makeAdminShareView(l, now))
	}
	writeJSON(w, http.StatusOK, map[string]any{"shares": views})
}

type adminShareCreateReq struct {
	Label    string               `json:"label,omitempty"`
	Version  *artifacts.VersionNo `json:"version,omitempty"`
	Expires  *string              `json:"expires,omitempty"`
	Password *string              `json:"password,omitempty"`
}

// HandleAdminArtifactShareCreate serves `POST /api/admin/artifacts/{slug}/shares`.
// The bearer token URL is returned once in this response (with NoCompress set) and never stored in plaintext.
func (s *State) HandleAdminArtifactShareCreate(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactOwnerCLI(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	var req adminShareCreateReq
	if derr := decodeOptionalBoundedJSON(r, DefaultMaxSmallJSONBody, &req); derr != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid share request.")
		return
	}
	days, hasDays, err := parseShareExpiresDays(req.Expires)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	now := nowUnix()
	var expiresAt *uint64
	if hasDays {
		exp := now + days*86400
		expiresAt = &exp
	}
	var pwHash *artifacts.PasswordHash
	if req.Password != nil && *req.Password != "" {
		if utf8.RuneCountInString(*req.Password) > 200 {
			writeJSONError(w, http.StatusBadRequest, "That password is too long.")
			return
		}
		h, hErr := mcrypto.HashArtifactPassword(*req.Password, s.ArtifactSharePBKDF2Rounds)
		if hErr != nil {
			writeJSONError(w, http.StatusInternalServerError, "Failed to hash share password.")
			return
		}
		pwHash = &artifacts.PasswordHash{
			Salt:  artifacts.Hex16(h.Salt),
			Iters: h.Iters,
			Hash:  artifacts.Hex32(h.Hash),
		}
	}
	tokStr, tokHash, err := mcrypto.NewArtifactShareToken()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "Failed to generate share token.")
		return
	}
	var idRaw [12]byte
	if _, rErr := rand.Read(idRaw[:]); rErr != nil {
		writeJSONError(w, http.StatusInternalServerError, "Failed to generate share id.")
		return
	}
	link := artifacts.ShareLink{
		ID:        base64.RawURLEncoding.EncodeToString(idRaw[:]),
		TokenHash: artifacts.Hex32(tokHash),
		Version:   req.Version,
		ExpiresAt: expiresAt,
		Password:  pwHash,
		Label:     strings.TrimSpace(req.Label),
		CreatedAt: now,
	}
	made, err := st.CreateShare(by, slug, link)
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	s.UIEvents.Bump()
	shareURL := "/s/" + tokStr + "/"
	if origin := s.artifactPublicOrigin(); origin != "" {
		shareURL = origin + "/s/" + tokStr + "/"
	}
	webauth.MarkNoCompress(w)
	writeJSON(w, http.StatusOK, map[string]any{
		"share": makeAdminShareView(made, now),
		"url":   shareURL,
	})
}

// HandleAdminArtifactShareRevoke serves `POST /api/admin/artifacts/{slug}/shares/{id}/revoke`.
func (s *State) HandleAdminArtifactShareRevoke(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactOwnerCLI(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	slug, err := artifacts.NewSiteSlug(r.PathValue("slug"))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	id := r.PathValue("id")
	if err := st.RevokeShare(by, slug, id); err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked": id})
}

func adminDomainView(d artifacts.Domain) map[string]any {
	records := []map[string]string{
		{
			"type":  "TXT",
			"name":  "_mixtape-challenge." + d.Name.Base(),
			"value": "mixtape-verify=" + d.Challenge,
		},
		{
			"type":  "CNAME or A",
			"name":  d.Name.Display(),
			"value": "your proxy (the machine running Caddy, cloudflared or Nginx)",
		},
	}
	return map[string]any{
		"name":       d.Name.Display(),
		"status":     d.Status,
		"target":     d.Target,
		"checked_at": d.CheckedAt,
		"records":    records,
	}
}

func (s *State) artifactOwnHosts() []string {
	var out []string
	addHost := func(rawURL string) {
		u, err := url.Parse(strings.TrimSpace(rawURL))
		if err == nil && u.Hostname() != "" {
			out = append(out, strings.ToLower(u.Hostname()))
		}
	}
	if s.Writer != nil {
		addHost(s.Writer.CurrentOrigin())
	}
	addHost(s.artifactPublicOrigin())
	return out
}

func artifactDomainIsReserved(dn artifacts.DomainName, own []string) bool {
	base := dn.Base()
	for _, h := range own {
		if h == "" {
			continue
		}
		if base == h || strings.HasSuffix(base, "."+h) {
			return true
		}
	}
	return false
}

func parseAdminDomainTarget(raw string) (artifacts.DomainTarget, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "all" {
		return artifacts.DomainTarget{Value: artifacts.DomainTargetAllPublic{}}, nil
	}
	slug, err := artifacts.NewSiteSlug(trimmed)
	if err != nil {
		return artifacts.DomainTarget{}, err
	}
	return artifacts.DomainTarget{Value: artifacts.DomainTargetArtifact{Slug: slug}}, nil
}

func adminLookupDNS(ctx context.Context, resolverAddr, name string, qtype artifacts.QType) ([]artifacts.Record, error) {
	var idBytes [2]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return nil, err
	}
	id := binary.BigEndian.Uint16(idBytes[:])
	query, err := artifacts.EncodeQuery(id, name, qtype)
	if err != nil {
		return nil, err
	}
	dialer := net.Dialer{Timeout: artifactDNSTimeout}
	conn, err := dialer.DialContext(ctx, "udp", resolverAddr)
	if err != nil {
		return nil, err
	}
	defer func() { ignoreErr(conn.Close()) }()
	deadline := time.Now().Add(artifactDNSTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	ignoreErr(conn.SetDeadline(deadline))
	if _, wErr := conn.Write(query); wErr != nil {
		return nil, wErr
	}
	buf := make([]byte, 4096)
	for {
		n, rErr := conn.Read(buf)
		if rErr != nil {
			var ne net.Error
			if errors.As(rErr, &ne) && ne.Timeout() {
				return nil, errors.New("dns server didn't answer in time")
			}
			return nil, rErr
		}
		recs, pErr := artifacts.ParseAnswer(buf[:n], id, name)
		var dnsErr artifacts.DNSError
		if errors.As(pErr, &dnsErr) && dnsErr.Kind == artifacts.DNSErrMismatch {
			continue
		}
		return recs, pErr
	}
}

func adminProbeDomainOutward(ctx context.Context, probeHost, challenge string) error {
	probeCtx, cancel := context.WithTimeout(ctx, artifactProbeDelay)
	defer cancel()
	tr := &http.Transport{
		DialContext:           gateway.OutwardDialContext,
		TLSHandshakeTimeout:   artifactProbeDelay,
		ResponseHeaderTimeout: artifactProbeDelay,
		DisableKeepAlives:     true,
	}
	client := &http.Client{
		Transport: tr,
		Timeout:   artifactProbeDelay,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	probeURL := "https://" + probeHost + "/.well-known/mixtape-artifacts/" + url.PathEscape(challenge)
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, probeURL, http.NoBody)
	if err != nil {
		return errors.New("the check couldn't start")
	}
	req.Header.Set("User-Agent", "mixtape-hub-domain-check")
	resp, err := client.Do(req) // #nosec G704 -- gateway.OutwardDialContext refuses inward/private/loopback/tailnet IPs and CheckRedirect refuses redirects
	if err != nil {
		return fmt.Errorf("%s isn't reaching the public listener yet", probeHost)
	}
	defer func() { ignoreErr(resp.Body.Close()) }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s isn't reaching the public listener yet", probeHost)
	}
	body, rErr := io.ReadAll(io.LimitReader(resp.Body, artifactProbeMax+1))
	if rErr != nil {
		return fmt.Errorf("%s isn't reaching the public listener yet", probeHost)
	}
	if len(body) > artifactProbeMax || strings.TrimSpace(string(body)) != challenge {
		return fmt.Errorf("%s answered with something else", probeHost)
	}
	return nil
}

func (s *State) checkAdminDomainStatus(ctx context.Context, d artifacts.Domain) artifacts.DomainStatus {
	resolverAddr := strings.TrimSpace(s.ArtifactDNSResolver)
	if resolverAddr == "" {
		return artifacts.DomainStatus{Value: artifacts.DomainFailing{Why: "No DNS resolver is configured on this hub. Ask the hub administrator to configure one."}}
	}
	if _, _, err := net.SplitHostPort(resolverAddr); err != nil {
		resolverAddr = net.JoinHostPort(resolverAddr, "53")
	}
	challengeName := "_mixtape-challenge." + d.Name.Base()
	want := "mixtape-verify=" + d.Challenge
	recs, err := adminLookupDNS(ctx, resolverAddr, challengeName, artifacts.QTypeTXT)
	if err != nil {
		return artifacts.DomainStatus{Value: artifacts.DomainFailing{Why: err.Error()}}
	}
	found := false
	for _, rec := range recs {
		if txt, ok := rec.(artifacts.RecordTXT); ok && strings.TrimSpace(txt.Value) == want {
			found = true
			break
		}
	}
	if !found {
		return artifacts.DomainStatus{Value: artifacts.DomainPendingDNS{}}
	}
	probeHost := d.Name.Base()
	if _, isWild := d.Name.Value.(artifacts.DomainWildcard); isWild {
		probeHost = "mixtape-probe." + d.Name.Base()
	}
	probeFn := adminProbeDomainOutward
	if s.ArtifactDomainProbe != nil {
		probeFn = s.ArtifactDomainProbe
	}
	if pErr := probeFn(ctx, probeHost, d.Challenge); pErr == nil {
		return artifacts.DomainStatus{Value: artifacts.DomainActive{}}
	}
	return artifacts.DomainStatus{Value: artifacts.DomainVerified{}}
}

type adminDomainReq struct {
	Name   string `json:"name"`
	Target string `json:"target,omitempty"`
}

// HandleAdminArtifactDomainsList serves `GET /api/admin/artifacts/domains`.
func (s *State) HandleAdminArtifactDomainsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.artifactOwnerCLI(w, r); !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	domains, err := st.Domains()
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	views := make([]map[string]any, 0, len(domains))
	for _, d := range domains {
		views = append(views, adminDomainView(d))
	}
	writeJSON(w, http.StatusOK, map[string]any{"domains": views})
}

// HandleAdminArtifactDomainAdd serves `POST /api/admin/artifacts/domains`.
func (s *State) HandleAdminArtifactDomainAdd(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactOwnerCLI(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	var req adminDomainReq
	if derr := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); derr != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid domain request.")
		return
	}
	dn, err := artifacts.ParseDomainName(req.Name)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if artifactDomainIsReserved(dn, s.artifactOwnHosts()) {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("%s is this hub's own address or the share host; use a name of your own.", dn.Display()))
		return
	}
	var target artifacts.DomainTarget
	if _, isWild := dn.Value.(artifacts.DomainWildcard); isWild {
		target = artifacts.DomainTarget{Value: artifacts.DomainTargetAllPublic{}}
	} else {
		var tErr error
		target, tErr = parseAdminDomainTarget(req.Target)
		if tErr != nil {
			writeJSONError(w, http.StatusBadRequest, tErr.Error())
			return
		}
	}
	existing, err := st.Domains()
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	shown := dn.Display()
	for _, x := range existing {
		if x.Name.Display() == shown {
			writeJSONError(w, http.StatusConflict, fmt.Sprintf("%s is already here.", shown))
			return
		}
	}
	var chal [16]byte
	if _, rErr := rand.Read(chal[:]); rErr != nil {
		writeJSONError(w, http.StatusInternalServerError, "Randomness error.")
		return
	}
	d := artifacts.Domain{
		Name:      dn,
		Challenge: hex.EncodeToString(chal[:]),
		Status:    artifacts.DomainStatus{Value: artifacts.DomainPendingDNS{}},
		Target:    target,
	}
	if err := st.UpsertDomain(by, d); err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, adminDomainView(d))
}

// HandleAdminArtifactDomainCheck serves `POST /api/admin/artifacts/domains/check`.
func (s *State) HandleAdminArtifactDomainCheck(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactOwnerCLI(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	var req adminDomainReq
	if derr := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); derr != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid domain check request.")
		return
	}
	name := strings.TrimSpace(req.Name)
	domains, err := st.Domains()
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	var found *artifacts.Domain
	for i := range domains {
		if strings.EqualFold(domains[i].Name.Display(), name) {
			cp := domains[i]
			found = &cp
			break
		}
	}
	if found == nil {
		writeJSONError(w, http.StatusNotFound, "Domain not found.")
		return
	}
	now := nowUnix()
	found.Status = s.checkAdminDomainStatus(r.Context(), *found)
	found.CheckedAt = &now
	if err := st.UpsertDomain(by, *found); err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, adminDomainView(*found))
}

// HandleAdminArtifactDomainAttach serves `POST /api/admin/artifacts/domains/attach`.
func (s *State) HandleAdminArtifactDomainAttach(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactOwnerCLI(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	var req adminDomainReq
	if derr := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); derr != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid domain attach request.")
		return
	}
	target, err := parseAdminDomainTarget(req.Target)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := st.AttachDomain(by, strings.TrimSpace(req.Name), target); err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// HandleAdminArtifactDomainRemove serves `POST /api/admin/artifacts/domains/remove`.
func (s *State) HandleAdminArtifactDomainRemove(w http.ResponseWriter, r *http.Request) {
	by, ok := s.artifactOwnerCLI(w, r)
	if !ok {
		return
	}
	st, ok := s.requireActiveArtifactStore(w)
	if !ok {
		return
	}
	var req adminDomainReq
	if derr := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); derr != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid domain remove request.")
		return
	}
	if err := st.RemoveDomain(by, strings.TrimSpace(req.Name)); err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	s.UIEvents.Bump()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type artifactsSwitchReq struct {
	Enabled bool `json:"enabled"`
}

// HandleAdminSettingsArtifacts serves `POST /api/admin/settings/artifacts`.
func (s *State) HandleAdminSettingsArtifacts(w http.ResponseWriter, r *http.Request) {
	auth, ok := s.requireCLI(w, r)
	if !ok {
		return
	}
	var req artifactsSwitchReq
	if err := decodeBoundedJSON(r, DefaultMaxSmallJSONBody, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "Invalid request body.")
		return
	}
	content := fmt.Sprintf("enabled = %t\n", req.Enabled)
	root := s.Sources.Knowledge
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    root,
		Paths:   []string{artifacts.ArtifactsFile},
		Message: fmt.Sprintf("Set artifacts enabled=%t", req.Enabled),
	}}
	outcome, cerr := CommitAs(s, CLIActor(auth), repos, func() error {
		return store.WriteFileMode(root, artifacts.ArtifactsFile, []byte(content), false)
	})
	if cerr != nil {
		WriteChangeError(w, r, cerr)
		return
	}
	s.writeSavedResponse(r.Context(), w, outcome, []string{artifacts.ArtifactsFile})
}

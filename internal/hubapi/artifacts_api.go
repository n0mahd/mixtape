package hubapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/core/catalog"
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

// handleAPIArtifactTwoSeg dispatches `GET /api/artifacts/blob/{sha}` and
// `GET /api/artifacts/{slug}/comments` cleanly without Go ServeMux wildcard ambiguity.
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

// HandleAdminArtifactSharesList serves `GET /api/admin/artifacts/{slug}/shares`.
func (s *State) HandleAdminArtifactSharesList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.artifactOwnerCLI(w, r); !ok {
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
	shares, err := st.Shares(slug)
	if err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"shares": shares})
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
	if err := st.RevokeShare(by, slug, r.PathValue("id")); err != nil {
		writeArtifactStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revoked": true})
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
	writeJSON(w, http.StatusOK, map[string]any{"domains": domains})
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

var _ = artifactZipBodyCap
var _ = json.Marshal

package hubapi

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
)

// WriteError describes a structured failure from a shared hubapi write use case.
type WriteError struct {
	Status      int
	Message     string
	Conflict    bool
	CurrentHash string
	Secret      bool
	Wrapped     error
}

// Error implements the error interface.
func (e *WriteError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Wrapped != nil {
		return e.Wrapped.Error()
	}
	return "The change failed."
}

// Unwrap returns the wrapped error, if any.
func (e *WriteError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Wrapped
}

// HTTPStatus returns the HTTP status code for this write error.
func (e *WriteError) HTTPStatus() int {
	if e != nil && e.Status > 0 {
		return e.Status
	}
	return http.StatusInternalServerError
}

// WriteErrorStatus maps any hubapi write/change error to its HTTP status code.
func WriteErrorStatus(err error) int {
	var we *WriteError
	if errors.As(err, &we) {
		return we.HTTPStatus()
	}
	var ce *ChangeError
	if errors.As(err, &ce) {
		return ce.HTTPStatus()
	}
	return http.StatusInternalServerError
}

func isAgentScope(raw string) bool {
	return strings.HasPrefix(strings.TrimSpace(raw), "agent:")
}

func checkNoSymlinkFileErr(err error) *WriteError {
	if err == nil {
		return nil
	}
	if errors.Is(err, safefs.ErrSymlink) {
		return &WriteError{
			Status:  http.StatusConflict,
			Message: "This file is a symlink; Mixtape only edits real files.",
			Wrapped: err,
		}
	}
	return nil
}

// ResolveStoreMemoryRelPath resolves a store-backed memory note (under Knowledge's
// memory/ directory) by name and optional scope ("", "global", or a project slug).
// It rejects traversal, non-store notes, and agent workspace scopes, and uses Lstat
// so symlinks are never followed silently.
func ResolveStoreMemoryRelPath(s *State, name, scopeParam string) (rel, full string, ok bool) {
	if s == nil || s.Sources.Knowledge == "" {
		return "", "", false
	}
	if name == "" || strings.Contains(name, "..") || strings.Contains(name, "/") || strings.Contains(name, "\\") {
		return "", "", false
	}
	if isAgentScope(name) || isAgentScope(scopeParam) {
		return "", "", false
	}
	scopeParam = strings.TrimSpace(scopeParam)
	wantProject := ""
	if scopeParam != "" && scopeParam != "global" {
		sl, err := kernel.NewSlug(scopeParam)
		if err != nil {
			return "", "", false
		}
		wantProject = sl.String()
	}
	if cat, err := s.Catalog(); err == nil && cat != nil {
		var unscopedFallbackRel, unscopedFallbackFull string
		for _, n := range cat.Memory {
			if n.Name != name || n.File == "" || !n.InStore() {
				continue
			}
			cleanRel := filepath.ToSlash(filepath.Clean(n.File))
			if !strings.HasPrefix(cleanRel, "memory/") || strings.HasPrefix(cleanRel, "..") {
				continue
			}
			cleanFull := filepath.Join(s.Sources.Knowledge, filepath.FromSlash(cleanRel))
			if wantProject != "" {
				if !n.Scope.IsGlobal() && n.Scope.Project.String() == wantProject {
					return cleanRel, cleanFull, true
				}
				continue
			}
			if scopeParam == "global" {
				if n.Scope.IsGlobal() {
					return cleanRel, cleanFull, true
				}
				continue
			}
			if n.Scope.IsGlobal() {
				return cleanRel, cleanFull, true
			}
			if unscopedFallbackRel == "" {
				unscopedFallbackRel = cleanRel
				unscopedFallbackFull = cleanFull
			}
		}
		if unscopedFallbackRel != "" {
			return unscopedFallbackRel, unscopedFallbackFull, true
		}
	}
	if wantProject != "" {
		candidateRel := "memory/projects/" + wantProject + "/" + name + ".md"
		candidateFull := filepath.Join(s.Sources.Knowledge, filepath.FromSlash(candidateRel))
		if _, err := os.Lstat(candidateFull); err == nil { // #nosec G703 -- name and project slug validated under Knowledge/memory
			return candidateRel, candidateFull, true
		}
		return "", "", false
	}
	candidateRel := "memory/" + name + ".md"
	candidateFull := filepath.Join(s.Sources.Knowledge, filepath.FromSlash(candidateRel))
	if _, err := os.Lstat(candidateFull); err == nil { // #nosec G703 -- name validated under Knowledge/memory
		return candidateRel, candidateFull, true
	}
	return "", "", false
}

// CreateMemoryRequest describes creating a new memory note in Knowledge.
type CreateMemoryRequest struct {
	Name  string
	Scope string
	Body  string
}

// SaveMemoryRequest describes editing an existing memory note in Knowledge.
type SaveMemoryRequest struct {
	Name     string
	Scope    string
	Text     string
	BaseHash string
	Message  string
}

// DuplicateMemoryRequest describes duplicating an existing memory note.
type DuplicateMemoryRequest struct {
	Name    string
	Scope   string
	NewName string
}

// DeleteMemoryRequest describes deleting a single memory note.
type DeleteMemoryRequest struct {
	Name  string
	Scope string
}

// MemoryWriteResult summarizes a completed memory mutation.
type MemoryWriteResult struct {
	Name      string
	Rel       string
	Full      string
	SHA       string
	Unchanged bool
}

// CreateMemory creates a new memory note, enforcing slug validation, secret refusal,
// symlink-refused Lstat duplicate check under GitLock, and store.WriteFile.
func CreateMemory(s *State, actor Actor, req CreateMemoryRequest) (MemoryWriteResult, error) {
	if isAgentScope(req.Name) || isAgentScope(req.Scope) {
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusForbidden,
			Message: "Agent workspace memory notes are read-only.",
		}
	}
	nameRaw := strings.TrimSuffix(strings.TrimSpace(req.Name), ".md")
	slug, err := kernel.NewSlug(nameRaw)
	if err != nil {
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Invalid memory note name.",
		}
	}
	prepared, err := catalog.PrepareEdit(req.Body, true)
	if err != nil {
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Invalid memory note content.",
		}
	}
	scopeParam := strings.TrimSpace(req.Scope)
	rel := "memory/" + slug.String() + ".md"
	if scopeParam != "" && scopeParam != "global" {
		projSlug, pErr := kernel.NewSlug(scopeParam)
		if pErr != nil {
			return MemoryWriteResult{}, &WriteError{
				Status:  http.StatusBadRequest,
				Message: "Invalid memory scope.",
			}
		}
		rel = "memory/projects/" + projSlug.String() + "/" + slug.String() + ".md"
	}
	if secErr := NoSecret(rel, prepared); secErr != nil {
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusConflict,
			Message: secErr.Error(),
			Secret:  true,
			Wrapped: secErr,
		}
	}
	if s == nil || s.Sources.Knowledge == "" {
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Knowledge repository is not configured.",
		}
	}
	full := filepath.Join(s.Sources.Knowledge, filepath.FromSlash(rel))
	if _, stErr := os.Lstat(full); stErr == nil || !os.IsNotExist(stErr) { // #nosec G703 -- rel constrained by validated slug under Knowledge/memory
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusConflict,
			Message: "A memory note with that name already exists.",
		}
	}
	var applyErr *WriteError
	outcome, cErr := CommitAs(s, actor, []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Add memory " + slug.String(),
	}}, func() error {
		if _, stErr := os.Lstat(full); stErr == nil || !os.IsNotExist(stErr) { // #nosec G703 -- rel constrained by validated slug under Knowledge/memory
			applyErr = &WriteError{
				Status:  http.StatusConflict,
				Message: "A memory note with that name already exists.",
			}
			return applyErr
		}
		return store.WriteFile(s.Sources.Knowledge, rel, []byte(prepared))
	})
	if applyErr != nil {
		return MemoryWriteResult{}, applyErr
	}
	if cErr != nil {
		return MemoryWriteResult{}, cErr
	}
	return MemoryWriteResult{
		Name: slug.String(),
		Rel:  rel,
		Full: full,
		SHA:  outcome.SHA,
	}, nil
}

// SaveMemory saves an existing memory note with symlink refusal, optional BaseHash
// optimistic concurrency verification under GitLock, mandatory NoSecret, and store.WriteFile.
func SaveMemory(s *State, actor Actor, req SaveMemoryRequest) (MemoryWriteResult, error) {
	name := strings.TrimSpace(req.Name)
	scopeParam := strings.TrimSpace(req.Scope)
	if isAgentScope(name) || isAgentScope(scopeParam) {
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusForbidden,
			Message: "Agent workspace memory notes are read-only.",
		}
	}
	if name == "" || strings.Contains(name, "..") || strings.Contains(name, "/") || strings.Contains(name, "\\") {
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Invalid memory note name.",
		}
	}
	rel, full, ok := ResolveStoreMemoryRelPath(s, name, scopeParam)
	if !ok {
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusNotFound,
			Message: "Memory note not found.",
		}
	}
	curRaw, rErr := safefs.ReadBoundedRegularUnder(s.Sources.Knowledge, full, 1024*1024)
	if symErr := checkNoSymlinkFileErr(rErr); symErr != nil {
		return MemoryWriteResult{Name: name, Rel: rel, Full: full}, symErr
	}
	if rErr != nil {
		if os.IsNotExist(rErr) {
			if req.BaseHash != "" {
				return MemoryWriteResult{Name: name, Rel: rel, Full: full}, &WriteError{
					Status:   http.StatusConflict,
					Message:  "The file changed since you opened it. Your text is below; copy what you need and reload. Nothing changed.",
					Conflict: true,
					Wrapped:  rErr,
				}
			}
			return MemoryWriteResult{Name: name, Rel: rel, Full: full}, &WriteError{
				Status:  http.StatusNotFound,
				Message: "Memory note not found.",
				Wrapped: rErr,
			}
		}
		return MemoryWriteResult{Name: name, Rel: rel, Full: full}, &WriteError{
			Status:  http.StatusConflict,
			Message: rErr.Error(),
			Wrapped: rErr,
		}
	}
	if req.BaseHash != "" {
		curHash, exists, hErr := FileSHA256Hash(s.Sources.Knowledge, rel)
		if hErr != nil {
			return MemoryWriteResult{Name: name, Rel: rel, Full: full}, &WriteError{
				Status:  http.StatusConflict,
				Message: hErr.Error(),
				Wrapped: hErr,
			}
		}
		if !exists || req.BaseHash != curHash {
			return MemoryWriteResult{Name: name, Rel: rel, Full: full}, &WriteError{
				Status:      http.StatusConflict,
				Message:     "The file changed since you opened it. Your text is below; copy what you need and reload. Nothing changed.",
				Conflict:    true,
				CurrentHash: curHash,
			}
		}
	}
	if req.Text == string(curRaw) {
		return MemoryWriteResult{Name: name, Rel: rel, Full: full, Unchanged: true}, nil
	}
	if secErr := NoSecret(name+".md", req.Text); secErr != nil {
		return MemoryWriteResult{Name: name, Rel: rel, Full: full}, &WriteError{
			Status:  http.StatusConflict,
			Message: secErr.Error(),
			Secret:  true,
			Wrapped: secErr,
		}
	}
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		msg = "Edit memory " + name + " in Mixtape"
	}
	var applyErr *WriteError
	outcome, cErr := CommitAs(s, actor, []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{rel},
		Message: msg,
	}}, func() error {
		if req.BaseHash != "" {
			curHash, exists, hErr := FileSHA256Hash(s.Sources.Knowledge, rel)
			if hErr != nil {
				applyErr = &WriteError{Status: http.StatusConflict, Message: hErr.Error(), Wrapped: hErr}
				return applyErr
			}
			if !exists || req.BaseHash != curHash {
				applyErr = &WriteError{
					Status:      http.StatusConflict,
					Message:     "The file changed since you opened it. Your text is below; copy what you need and reload. Nothing changed.",
					Conflict:    true,
					CurrentHash: curHash,
				}
				return applyErr
			}
		}
		return store.WriteFile(s.Sources.Knowledge, rel, []byte(req.Text))
	})
	if applyErr != nil {
		return MemoryWriteResult{Name: name, Rel: rel, Full: full}, applyErr
	}
	if cErr != nil {
		return MemoryWriteResult{Name: name, Rel: rel, Full: full}, cErr
	}
	return MemoryWriteResult{
		Name: name,
		Rel:  rel,
		Full: full,
		SHA:  outcome.SHA,
	}, nil
}

// DuplicateMemory copies a store-backed memory note to a new slug, enforcing
// symlink refusal on read/write, mandatory NoSecret, Lstat collision refusal under
// GitLock, and store.WriteFile.
func DuplicateMemory(s *State, actor Actor, req DuplicateMemoryRequest) (MemoryWriteResult, error) {
	name := strings.TrimSpace(req.Name)
	scopeParam := strings.TrimSpace(req.Scope)
	if isAgentScope(name) || isAgentScope(scopeParam) {
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusForbidden,
			Message: "Agent workspace memory notes are read-only.",
		}
	}
	rel, src, ok := ResolveStoreMemoryRelPath(s, name, scopeParam)
	if !ok {
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusNotFound,
			Message: "Memory note not found.",
		}
	}
	raw, err := safefs.ReadBoundedRegularUnder(s.Sources.Knowledge, src, 1024*1024)
	if err != nil {
		if symErr := checkNoSymlinkFileErr(err); symErr != nil {
			return MemoryWriteResult{}, symErr
		}
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusNotFound,
			Message: "Memory note not found.",
			Wrapped: err,
		}
	}
	dstName := strings.TrimSpace(req.NewName)
	if dstName == "" {
		dstName = name + "-copy"
	}
	dstSlug, sErr := kernel.NewSlug(dstName)
	if sErr != nil {
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Memory note name must be a lowercase slug.",
		}
	}
	dstName = dstSlug.String()
	dstDir := filepath.ToSlash(filepath.Dir(filepath.FromSlash(rel)))
	dstRel := filepath.ToSlash(filepath.Clean(dstDir + "/" + dstName + ".md"))
	if !strings.HasPrefix(dstRel, "memory/") {
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Invalid memory note path.",
		}
	}
	dstFull := filepath.Join(s.Sources.Knowledge, filepath.FromSlash(dstRel))
	if _, statErr := os.Lstat(dstFull); statErr == nil || !os.IsNotExist(statErr) { // #nosec G703 -- dstName validated as slug under Knowledge/memory
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusConflict,
			Message: "A memory note with that name already exists.",
		}
	}
	body := rewriteFrontmatterName(string(raw), dstName)
	if secErr := NoSecret(dstRel, body); secErr != nil {
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusConflict,
			Message: secErr.Error(),
			Secret:  true,
			Wrapped: secErr,
		}
	}
	var applyErr *WriteError
	outcome, cErr := CommitAs(s, actor, []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{dstRel},
		Message: fmt.Sprintf("Duplicate memory %s as %s in Mixtape", name, dstName),
	}}, func() error {
		if _, statErr := os.Lstat(dstFull); statErr == nil || !os.IsNotExist(statErr) { // #nosec G703 -- dstName validated as slug under Knowledge/memory
			applyErr = &WriteError{
				Status:  http.StatusConflict,
				Message: "A memory note with that name already exists.",
			}
			return applyErr
		}
		return store.WriteFile(s.Sources.Knowledge, dstRel, []byte(body))
	})
	if applyErr != nil {
		return MemoryWriteResult{}, applyErr
	}
	if cErr != nil {
		return MemoryWriteResult{}, cErr
	}
	return MemoryWriteResult{
		Name: dstName,
		Rel:  dstRel,
		Full: dstFull,
		SHA:  outcome.SHA,
	}, nil
}

// DeleteMemory deletes a store-backed memory note using store.RemoveFile (os.Root,
// symlink-refused).
func DeleteMemory(s *State, actor Actor, req DeleteMemoryRequest) (MemoryWriteResult, error) {
	name := strings.TrimSpace(req.Name)
	scopeParam := strings.TrimSpace(req.Scope)
	if isAgentScope(name) || isAgentScope(scopeParam) {
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusForbidden,
			Message: "Agent workspace memory notes are read-only.",
		}
	}
	rel, full, ok := ResolveStoreMemoryRelPath(s, name, scopeParam)
	if !ok {
		return MemoryWriteResult{}, &WriteError{
			Status:  http.StatusNotFound,
			Message: "Memory note not found.",
		}
	}
	outcome, cErr := CommitAs(s, actor, []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   []string{rel},
		Message: "Delete memory " + name + " in Mixtape",
	}}, func() error {
		return store.RemoveFile(s.Sources.Knowledge, rel)
	})
	if cErr != nil {
		return MemoryWriteResult{}, cErr
	}
	return MemoryWriteResult{
		Name: name,
		Rel:  rel,
		Full: full,
		SHA:  outcome.SHA,
	}, nil
}

// BulkDeleteMemory deletes multiple store-backed memory notes under memory/
// atomically in one commit using store.RemoveFile (symlink-refused).
func BulkDeleteMemory(s *State, actor Actor, rels []string) (store.ChangeOutcome, error) {
	if s == nil || s.Sources.Knowledge == "" {
		return store.ChangeOutcome{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Knowledge repository is not configured.",
		}
	}
	var cleanRels []string
	var names []string
	seen := make(map[string]struct{}, len(rels))
	for _, rawF := range rels {
		rel := filepath.ToSlash(filepath.Clean(strings.TrimSpace(rawF)))
		if rel == "" || strings.HasPrefix(rel, "..") || strings.HasPrefix(rel, "/") || !strings.HasPrefix(rel, "memory/") {
			continue
		}
		if _, dup := seen[rel]; dup {
			continue
		}
		full := filepath.Join(s.Sources.Knowledge, filepath.FromSlash(rel))
		if _, statErr := os.Lstat(full); statErr != nil { // #nosec G703 -- rel validated under Knowledge/memory
			continue
		}
		seen[rel] = struct{}{}
		cleanRels = append(cleanRels, rel)
		names = append(names, strings.TrimSuffix(filepath.Base(rel), filepath.Ext(rel)))
	}
	if len(cleanRels) == 0 {
		return store.ChangeOutcome{}, &WriteError{
			Status:  http.StatusBadRequest,
			Message: "Choose at least one note first.",
		}
	}
	msg := fmt.Sprintf("Delete %d memory notes in Mixtape", len(cleanRels))
	if len(cleanRels) == 1 && len(names) == 1 {
		msg = "Delete memory " + names[0] + " in Mixtape"
	}
	return CommitAs(s, actor, []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    s.Sources.Knowledge,
		Paths:   cleanRels,
		Message: msg,
	}}, func() error {
		for _, rel := range cleanRels {
			if err := store.RemoveFile(s.Sources.Knowledge, rel); err != nil {
				return err
			}
		}
		return nil
	})
}

func rewriteFrontmatterName(body, dstName string) string {
	if !strings.HasPrefix(body, "---\n") {
		return body
	}
	endIdx := strings.Index(body[4:], "\n---")
	if endIdx < 0 {
		return body
	}
	fm := body[4 : 4+endIdx]
	rest := body[4+endIdx:]
	lines := strings.Split(fm, "\n")
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "name:") {
			lines[i] = "name: " + dstName
			break
		}
	}
	return "---\n" + strings.Join(lines, "\n") + rest
}

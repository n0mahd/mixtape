package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/webauth"
	"github.com/n0mahd/mixtape/internal/webviews"
)

func (s *Server) routineStatesList() []coreroutines.SyncState {
	if s.state == nil || s.state.RoutineStates == nil {
		return nil
	}
	listed, err := s.state.RoutineStates.List()
	if err != nil {
		return nil
	}
	return listed
}

func (s *Server) handleRoutinesPage(w http.ResponseWriter, r *http.Request) {
	s.serveCachedPage(w, r, "/routines", "", s.handleRoutinesPageInner)
}

func (s *Server) handleRoutinesPageInner(w http.ResponseWriter, r *http.Request) {
	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	q := r.URL.Query()
	page := s.buildPageForRequest(r, "/settings", "T3 Code tasks", snap, "global", false)
	page.IsDetail = true
	page.BackHref = "/settings#t3-routines"

	if q.Get("t3_backup") == "true" {
		page.Flash = "Automatic T3 Code task backup turned on."
	} else if q.Get("t3_backup") == "false" {
		page.Flash = "Automatic T3 Code task backup turned off."
	} else if removed := strings.TrimSpace(q.Get("routine_removed")); removed != "" {
		if slug, okErr := kernel.NewSlug(removed); okErr == nil {
			page.Flash = fmt.Sprintf("Removed %s backup from Mixtape. Git history is preserved.", slug)
		} else {
			page.Flash = "Removed routine backup from Mixtape. Git history is preserved."
		}
	} else if removed := strings.TrimSpace(q.Get("removed")); removed != "" {
		if slug, okErr := kernel.NewSlug(removed); okErr == nil {
			page.Flash = fmt.Sprintf("Removed %s backup from Mixtape. Git history is preserved.", slug)
		} else {
			page.Flash = "Removed routine backup from Mixtape. Git history is preserved."
		}
	} else if q.Get("sent") == "1" {
		page.Flash = "Saved"
	}

	routineSettings := hubapi.ReadRoutineSettings(s.state.Sources.Knowledge)
	v := webviews.BuildRoutinesListView(
		snap.Catalog.Routines,
		s.routineStatesList(),
		routineSettings.T3Backup,
		q.Get("source"),
		formatRelTime,
	)
	page.Totals = webviews.Plural(v.TotalCount, "task", "tasks")
	s.renderPageForRequest(w, r, "routines.html", page, webviews.RoutinesPage{
		Page: page,
		V:    v,
	})
}

func routineBackTarget(rawBack, defaultTarget string) string {
	trimmed := strings.TrimSpace(rawBack)
	if trimmed == "" {
		return defaultTarget
	}
	if webauth.SafeNext(trimmed) != trimmed {
		return defaultTarget
	}
	return trimmed
}

func appendQueryParamPreservingFragment(target, key, val string) string {
	base, frag, hasFrag := strings.Cut(target, "#")
	u, err := url.Parse(base)
	if err != nil {
		return target
	}
	q := u.Query()
	q.Set(key, val)
	u.RawQuery = q.Encode()
	out := u.String()
	if hasFrag {
		out += "#" + frag
	}
	return out
}

func (s *Server) handleRoutinesSettings(w http.ResponseWriter, r *http.Request) {
	formVals, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}

	raw := strings.ToLower(strings.TrimSpace(formVals.Get("t3_backup")))
	var enabled bool
	switch raw {
	case "true", "1", "on":
		enabled = true
	case "false", "0", "off":
		enabled = false
	default:
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "t3_backup must be true or false.")
		return
	}

	if _, changeErr := hubapi.SaveRoutineBackupEnabled(s.state, hubapi.OwnerActor(r.Header, resolvedFormCSRF(formVals, r.Header)), enabled); changeErr != nil {
		s.writeOpsError(w, r, changeErr)
		return
	}
	back := routineBackTarget(formVals.Get("back"), "/settings#t3-routines")
	s.finishSave(w, r, appendQueryParamPreservingFragment(back, "t3_backup", strconv.FormatBool(enabled)))
}

func (s *Server) handleRoutineDetail(w http.ResponseWriter, r *http.Request) {
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		s.handleNotFound(w, r)
		return
	}

	snap, err := s.state.Snapshot()
	if err != nil {
		writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
		return
	}
	rv, found := webviews.FindRoutineBySlug(snap.Catalog.Routines, slug)
	if !found {
		s.handleNotFound(w, r)
		return
	}

	promptText, gateText, hasGate, readErr := webviews.ReadRoutineFilesSafe(s.state.Sources.Knowledge, slug)
	if readErr != nil {
		if errors.Is(readErr, safefs.ErrSymlink) {
			writePlain(w, http.StatusBadRequest, "Refused to read symlinked routine file.\n")
			return
		}
		s.handleNotFound(w, r)
		return
	}

	stPtr := webviews.LookupRoutineSyncState(s.routineStatesList(), rv)
	v := webviews.BuildRoutineDetailViewModel(
		rv,
		promptText,
		gateText,
		hasGate,
		stPtr,
		s.state.Sources.Home,
		"",
		formatRelTime,
	)

	page := s.buildPage(r.Header, "/settings", v.Title, snap, "global", false)
	page.IsDetail = true
	page.BackHref = "/routines"
	page.Totals = v.ScheduleText
	if r.URL.Query().Get("sent") == "1" {
		page.Flash = "Saved"
	}

	s.renderPage(w, "routine_detail.html", webviews.RoutineDetailPage{
		Page: page,
		V:    v,
	})
}

func (s *Server) handleRoutineRemove(w http.ResponseWriter, r *http.Request) {
	formVals, _, ok := s.requireOwnerForm(w, r)
	if !ok {
		return
	}
	slug, err := kernel.NewSlug(strings.TrimSpace(r.PathValue("slug")))
	if err != nil {
		s.writeForbiddenOrJSON(w, r, http.StatusBadRequest, "Invalid routine slug.")
		return
	}
	if remErr := hubapi.RemoveRoutineBackup(s.state, hubapi.OwnerActor(r.Header, resolvedFormCSRF(formVals, r.Header)), slug); remErr != nil {
		s.writeOpsError(w, r, remErr)
		return
	}
	back := routineBackTarget(formVals.Get("back"), "/routines")
	s.finishSave(w, r, appendQueryParamPreservingFragment(back, "routine_removed", string(slug)))
}

func resolvedFormCSRF(form url.Values, h http.Header) string {
	if tok := form.Get("csrf"); tok != "" {
		return tok
	}
	return csrfHeader(h)
}

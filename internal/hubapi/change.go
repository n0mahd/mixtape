package hubapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/secret"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

// ChangeErrorKind classifies why a store change could not proceed.
type ChangeErrorKind int

const (
	// ChangeErrReadOnly indicates the hub has no configured Writer.
	ChangeErrReadOnly ChangeErrorKind = iota + 1
	// ChangeErrForbidden indicates an unauthenticated, cross-origin, or invalid-CSRF request.
	ChangeErrForbidden
	// ChangeErrRefused indicates a validation, policy, or git commit refusal.
	ChangeErrRefused
)

// ChangeError is returned by transactional store commit operations.
type ChangeError struct {
	Kind    ChangeErrorKind
	Message string
}

// Error implements the error interface.
func (e *ChangeError) Error() string {
	switch e.Kind {
	case ChangeErrReadOnly:
		return "This hub is read-only."
	case ChangeErrForbidden:
		return "Your session ended. Sign in again; nothing changed."
	case ChangeErrRefused:
		if e.Message != "" {
			return e.Message
		}
		return "The change was refused."
	default:
		return "The change failed."
	}
}

// HTTPStatus maps a ChangeError to its canonical HTTP status code.
func (e *ChangeError) HTTPStatus() int {
	switch e.Kind {
	case ChangeErrReadOnly:
		return http.StatusNotFound
	case ChangeErrForbidden:
		return http.StatusForbidden
	case ChangeErrRefused:
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

// WriteChangeError writes a ChangeError as JSON or plain text matching Accept.
func WriteChangeError(w http.ResponseWriter, r *http.Request, err error) {
	var ce *ChangeError
	if errors.As(err, &ce) {
		status := ce.HTTPStatus()
		msg := ce.Error()
		if r != nil && wantsJSON(r.Header) {
			writeJSONError(w, status, msg)
			return
		}
		writePlain(w, status, msg+"\n")
		return
	}
	if r != nil && wantsJSON(r.Header) {
		writeJSONError(w, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	writePlain(w, http.StatusInternalServerError, "Something went wrong.\n")
}

// NoSecret refuses text holding a key, token, or password, naming the line
// number without ever echoing the secret value.
func NoSecret(what, text string) error {
	line, found := secret.FirstLine(text)
	if !found {
		return nil
	}
	return fmt.Errorf(
		"line %d of %s looks like a key, token or password, so it wasn't saved: secrets never go in git; read it from an environment variable instead",
		line, what,
	)
}

// ActorKind identifies who initiated a store change.
type ActorKind int

const (
	// ActorOwner represents a passkey-authenticated owner in the hub web UI.
	ActorOwner ActorKind = iota + 1
	// ActorCLI represents the owner's remote CLI using a live CLI admin token.
	ActorCLI
	// ActorAgent represents an agent calling the built-in MCP server.
	ActorAgent
)

// Actor identifies the caller making a store mutation and drives commit
// trailers, project-repo push behavior, and agent-side restrictions.
type Actor struct {
	Kind    ActorKind
	Headers http.Header
	CSRF    string
	CLIAuth webauth.CLIAuth
	Machine string
}

// OwnerActor constructs an Actor for a browser owner request.
func OwnerActor(h http.Header, csrf string) Actor {
	return Actor{Kind: ActorOwner, Headers: h, CSRF: csrf}
}

// CLIActor constructs an Actor for an authenticated CLI token request.
func CLIActor(auth webauth.CLIAuth) Actor {
	return Actor{Kind: ActorCLI, CLIAuth: auth}
}

// AgentActor constructs an Actor for an authenticated MCP agent call.
func AgentActor(machine string) Actor {
	return Actor{Kind: ActorAgent, Machine: machine}
}

// IsAgent reports whether this actor is an AI agent (which can never
// self-approve staged proposals/hooks or write executable scripts).
func (a Actor) IsAgent() bool {
	return a.Kind == ActorAgent
}

// Authorise checks that the hub is writable and the actor is authorised.
func (a Actor) Authorise(s *State) error {
	if s == nil || s.Writer == nil {
		return &ChangeError{Kind: ChangeErrReadOnly}
	}
	switch a.Kind {
	case ActorOwner:
		if !s.Writer.Authorised(a.Headers, a.CSRF) {
			return &ChangeError{Kind: ChangeErrForbidden}
		}
		return nil
	case ActorCLI:
		if strings.TrimSpace(a.CLIAuth.ID) == "" {
			return &ChangeError{Kind: ChangeErrForbidden}
		}
		return nil
	case ActorAgent:
		return nil
	default:
		return &ChangeError{Kind: ChangeErrForbidden}
	}
}

// CommitMessage attaches the actor's audit trailer (`Mixtape-Change: cli` or
// `Mixtape-Change: mcp`) to message.
func (a Actor) CommitMessage(message string) string {
	switch a.Kind {
	case ActorOwner:
		return message
	case ActorCLI:
		return git.WithCLITrailer(message, a.CLIAuth.ID)
	case ActorAgent:
		return git.WithMCPTrailer(message, a.Machine)
	default:
		return message
	}
}

// CommitAs checks actor authorisation, runs apply and commits repos atomically
// through store.RunChangeWith under the hub's git lock, and invalidates cached
// snapshots and notifies live UI streams.
//
// Agent writes never push project repositories and never sign releases directly.
func CommitAs(s *State, actor Actor, repos []store.RepoChange, apply func() error) (store.ChangeOutcome, error) {
	if err := actor.Authorise(s); err != nil {
		return store.ChangeOutcome{}, err
	}
	w := s.Writer
	push := !actor.IsAgent() && w.Settings().PushAfterSave

	prepared := make([]store.RepoChange, len(repos))
	for i, rc := range repos {
		rc.Message = actor.CommitMessage(rc.Message)
		prepared[i] = rc
	}

	outcome, err := store.RunChangeWith(&w.GitLock, push, prepared, apply, w.Repo)
	s.Invalidate()
	if err != nil {
		return store.ChangeOutcome{}, &ChangeError{Kind: ChangeErrRefused, Message: err.Error()}
	}
	return outcome, nil
}

// CommitChange is a convenience wrapper around CommitAs for browser owner saves.
func CommitChange(s *State, h http.Header, csrf string, repos []store.RepoChange, apply func() error) (store.ChangeOutcome, error) {
	return CommitAs(s, OwnerActor(h, csrf), repos, apply)
}

// CommitAutoUpdate commits a clean, unflagged background skill auto-update with
// the `Mixtape-Change: auto-update` trailer and push disabled.
func CommitAutoUpdate(s *State, repos []store.RepoChange, apply func() error) (store.ChangeOutcome, error) {
	if s == nil || s.Writer == nil {
		return store.ChangeOutcome{}, &ChangeError{Kind: ChangeErrReadOnly}
	}
	w := s.Writer
	prepared := make([]store.RepoChange, len(repos))
	for i, rc := range repos {
		rc.Message = git.WithAutoUpdateTrailer(rc.Message)
		prepared[i] = rc
	}
	outcome, err := store.RunChangeWith(&w.GitLock, false, prepared, apply, w.Repo)
	s.Invalidate()
	if err != nil {
		return store.ChangeOutcome{}, &ChangeError{Kind: ChangeErrRefused, Message: err.Error()}
	}
	return outcome, nil
}

// EditPlacements mutates mixtape/placements.toml atomically in one Knowledge
// commit under the hub git lock.
func EditPlacements(s *State, actor Actor, message string, edit func(*catalog.Placements) error) (store.ChangeOutcome, error) {
	if s == nil {
		return store.ChangeOutcome{}, &ChangeError{Kind: ChangeErrReadOnly}
	}
	root := s.Sources.Knowledge
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    root,
		Paths:   []string{catalog.PlacementsFile},
		Message: message,
	}}
	return CommitAs(s, actor, repos, func() error {
		return store.RewritePlacements(root, edit)
	})
}

// Done is the JSON answer for optimistic page saves (matching Rust change::Done).
type Done struct {
	OK           bool              `json:"ok"`
	Next         string            `json:"next"`
	Send         bool              `json:"send"`
	NeedsPasskey bool              `json:"needs_passkey"`
	Sent         bool              `json:"sent"`
	Update       *uint64           `json:"update,omitempty"`
	Message      string            `json:"message"`
	Fragments    map[string]string `json:"fragments,omitempty"`
}

// NewDone constructs a Done payload for a completed page save.
func NewDone(next string, sent bool, update *uint64) Done {
	msg := "Saved"
	if sent {
		msg = "Syncing to your machines"
	}
	return Done{
		OK:      true,
		Next:    webauth.SafeNext(next),
		Sent:    sent,
		Update:  update,
		Message: msg,
	}
}

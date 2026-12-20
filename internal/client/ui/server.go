package ui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/n0mahd/mixtape/internal/safefs"
)

// OpenMode controls whether `mxtp ui` opens the default browser or prints the URL.
type OpenMode uint8

const (
	// OpenBrowser opens the 0600 redirect HTML page in the system browser.
	OpenBrowser OpenMode = iota
	// OpenPrint prints the loopback URL to stdout instead of launching a browser.
	OpenPrint
)

const (
	// IdleShutdownDuration stops Local Mixtape after 1 hour with no requests.
	IdleShutdownDuration = time.Hour
	maxFormBodyBytes     = 2 * 1024 * 1024
)

// AgentRow describes one agent shown on the This machine page.
type AgentRow struct {
	Name         string
	Skills       string
	Flag         string
	Instructions string
	Dirs         []string
}

// FoundRow describes one outside item shown on the This machine page.
type FoundRow struct {
	Kind    string
	Name    string
	Detail  string
	Key     string
	Blocked string
}

// LastUpdateView holds the rendered Last update card on This machine.
type LastUpdateView struct {
	Title    string
	Summary  []string
	Lines    []string
	Problems []string
}

// NextView holds the rendered /next fragment on This machine.
type NextView struct {
	Title    string
	Lines    []string
	Problems []string
}

// MachineView holds data rendered by machine.html.
type MachineView struct {
	Machine     string
	Hub         string
	Totals      string
	Headline    string
	LastSummary string
	Applied     string
	Agents      []AgentRow
	Found       []FoundRow
	Last        *LastUpdateView
}

// SwitchItem holds one skill or hook toggle row for off.html.
type SwitchItem struct {
	Kind  string
	Name  string
	IsOff bool
}

// OutboxRow describes one waiting proposal in the local outbox.
type OutboxRow struct {
	Key   string
	Kind  string
	Name  string
	Found string
}

// HubProposalRow describes one proposal status fetched from the hub.
type HubProposalRow struct {
	Kind  string
	Name  string
	State string
	Note  string
}

// ProjectSkillRow describes one skill inside a local project checkout.
type ProjectSkillRow struct {
	Name        string
	Description string
	RelPath     string
}

// ProjectCheckoutRow describes one local project checkout.
type ProjectCheckoutRow struct {
	Name   string
	Shown  string
	Skills []ProjectSkillRow
}

// Backend supplies local filesystem and hub operations to the Local Mixtape UI
// without creating an import cycle with internal/client.
type Backend interface {
	UIDir() string
	MachineView(ctx context.Context) MachineView
	NextPreview(ctx context.Context) NextView
	BringOutside(ctx context.Context, key string) (notice string, err error)
	ListWaitingProposals() []OutboxRow
	ListHubProposals(ctx context.Context) ([]HubProposalRow, error)
	FlushProposals(ctx context.Context) (notice string, err error)
	RemoveProposal(key string) error
	ListSwitches() []SwitchItem
	ToggleSwitch(kind, name string, off bool) error
	ListProjects() (roots string, checkouts []ProjectCheckoutRow)
	OpenProjectSkill(project, skill string) (shown, relPath, content string, err error)
	SaveProjectSkill(project, skill, content string) (shortSHA string, unchanged bool, err error)
}

// NavItem represents one link in the Local Mixtape navigation rail.
type NavItem struct {
	Href   string
	Label  string
	Active bool
}

// Frame holds the shared page chrome passed to base.html.
type Frame struct {
	Base   string
	CSRF   string
	Title  string
	Folio  string
	Totals string
	Hub    string
	Notice string
	Back   string
	Nav    []NavItem
}

// Server serves all 12 Local Mixtape routes behind Gate.
type Server struct {
	gate      *Gate
	backend   Backend
	templates map[string]*template.Template
	handler   http.Handler
}

// NewServer constructs a Local Mixtape Server bound to gate and backend.
func NewServer(gate *Gate, backend Backend) (*Server, error) {
	tmpls, err := loadTemplates()
	if err != nil {
		return nil, fmt.Errorf("load local ui templates: %w", err)
	}
	s := &Server{
		gate:      gate,
		backend:   backend,
		templates: tmpls,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handleMachine)
	mux.HandleFunc("GET /next", s.handleNext)
	mux.HandleFunc("POST /bring", s.handleBring)
	mux.HandleFunc("GET /proposals", s.handleProposals)
	mux.HandleFunc("GET /proposals/hub", s.handleProposalsHub)
	mux.HandleFunc("POST /proposals/send", s.handleProposalsSend)
	mux.HandleFunc("POST /proposals/remove", s.handleProposalsRemove)
	mux.HandleFunc("GET /off", s.handleOffPage)
	mux.HandleFunc("POST /off", s.handleOffToggle)
	mux.HandleFunc("GET /projects", s.handleProjects)
	mux.HandleFunc("GET /projects/{project}/{skill}", s.handleProjectSkillOpen)
	mux.HandleFunc("POST /projects/{project}/{skill}", s.handleProjectSkillSave)
	mux.HandleFunc("GET /alive", s.handleAlive)
	mux.HandleFunc("GET /static/{path...}", serveStatic)
	s.handler = gate.Wrap(mux)
	return s, nil
}

// Handler returns the Gate-protected http.Handler for all 12 Local Mixtape routes.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// Gate returns the server's Gate (for URL/CSRF inspection in tests and launcher).
func (s *Server) Gate() *Gate {
	return s.gate
}

func (s *Server) frame(section, title, machine, hub, notice, back string) Frame {
	base := s.gate.Base()
	folio := "Local Mixtape"
	if machine != "" {
		folio = "Local Mixtape · " + machine
	}
	return Frame{
		Base:   base,
		CSRF:   s.gate.CSRF(),
		Title:  title,
		Folio:  folio,
		Hub:    hub,
		Notice: notice,
		Back:   back,
		Nav: []NavItem{
			{Href: base, Label: "This machine", Active: section == "machine"},
			{Href: base + "proposals", Label: "Proposals", Active: section == "proposals"},
			{Href: base + "projects", Label: "Projects", Active: section == "projects"},
			{Href: base + "off", Label: "Turned off here", Active: section == "off"},
		},
	}
}

func (s *Server) render(w http.ResponseWriter, name string, data any) {
	s.renderStatus(w, http.StatusOK, name, data)
}

func (s *Server) renderStatus(w http.ResponseWriter, status int, name string, data any) {
	t, ok := s.templates[name]
	if !ok {
		http.Error(w, "Something went wrong.", http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		http.Error(w, "Something went wrong.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if _, err := w.Write(buf.Bytes()); err != nil {
		_ = err
	}
}

func (s *Server) renderMessage(w http.ResponseWriter, status int, title, message string) {
	s.renderStatus(w, status, "message.html", struct {
		Page    Frame
		Message string
	}{
		Page:    s.frame("", title, "", "", "", ""),
		Message: message,
	})
}

func (s *Server) parseCheckedForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return false
	}
	if !s.gate.CSRFOK(r.PostFormValue("csrf")) {
		http.Error(w, "Changes are accepted only from Local Mixtape's own page.", http.StatusForbidden)
		return false
	}
	return true
}

func (s *Server) handleAlive(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if _, err := io.WriteString(w, AliveSentinel); err != nil {
		_ = err
	}
}

func (s *Server) handleMachine(w http.ResponseWriter, r *http.Request) {
	mv := s.backend.MachineView(r.Context())
	notice := noticeFromDone(r.URL.Query().Get("done"))
	frame := s.frame("machine", "This machine", mv.Machine, mv.Hub, notice, "")
	frame.Totals = mv.Totals
	s.render(w, "machine.html", struct {
		Page        Frame
		Headline    string
		LastSummary string
		Applied     string
		Agents      []AgentRow
		Found       []FoundRow
		Last        *LastUpdateView
	}{
		Page:        frame,
		Headline:    mv.Headline,
		LastSummary: mv.LastSummary,
		Applied:     mv.Applied,
		Agents:      mv.Agents,
		Found:       mv.Found,
		Last:        mv.Last,
	})
}

func (s *Server) handleNext(w http.ResponseWriter, r *http.Request) {
	nv := s.backend.NextPreview(r.Context())
	s.render(w, "next.html", nv)
}

func (s *Server) handleBring(w http.ResponseWriter, r *http.Request) {
	if !s.parseCheckedForm(w, r) {
		return
	}
	key := strings.TrimSpace(r.PostFormValue("key"))
	if key == "" {
		s.renderMessage(w, http.StatusBadRequest, "Bring into Mixtape", "Missing item key.")
		return
	}
	doneTag, err := s.backend.BringOutside(r.Context(), key)
	if err != nil {
		s.renderMessage(w, http.StatusBadRequest, "Bring into Mixtape", err.Error())
		return
	}
	http.Redirect(w, r, s.gate.Base()+"proposals?done="+safeDoneTag(doneTag), http.StatusSeeOther) //nolint:gosec // allowlisted query tag on local gate prefix
}

func (s *Server) handleProposals(w http.ResponseWriter, r *http.Request) {
	mv := s.backend.MachineView(r.Context())
	waiting := s.backend.ListWaitingProposals()
	notice := noticeFromDone(r.URL.Query().Get("done"))
	s.render(w, "proposals.html", struct {
		Page    Frame
		Waiting []OutboxRow
	}{
		Page:    s.frame("proposals", "Proposals", mv.Machine, mv.Hub, notice, ""),
		Waiting: waiting,
	})
}

func (s *Server) handleProposalsHub(w http.ResponseWriter, r *http.Request) {
	items, err := s.backend.ListHubProposals(r.Context())
	errMsg := ""
	if err != nil {
		errMsg = err.Error()
	}
	s.render(w, "proposals_hub.html", struct {
		Items []HubProposalRow
		Error string
	}{
		Items: items,
		Error: errMsg,
	})
}

func (s *Server) handleProposalsSend(w http.ResponseWriter, r *http.Request) {
	if !s.parseCheckedForm(w, r) {
		return
	}
	doneTag, err := s.backend.FlushProposals(r.Context())
	if err != nil {
		s.renderMessage(w, http.StatusBadRequest, "Send proposals", err.Error())
		return
	}
	http.Redirect(w, r, s.gate.Base()+"proposals?done="+safeDoneTag(doneTag), http.StatusSeeOther) //nolint:gosec // allowlisted query tag on local gate prefix
}

func (s *Server) handleProposalsRemove(w http.ResponseWriter, r *http.Request) {
	if !s.parseCheckedForm(w, r) {
		return
	}
	key := strings.TrimSpace(r.PostFormValue("key"))
	if err := s.backend.RemoveProposal(key); err != nil {
		s.renderMessage(w, http.StatusBadRequest, "Remove proposal", err.Error())
		return
	}
	http.Redirect(w, r, s.gate.Base()+"proposals?done=removed", http.StatusSeeOther)
}

func (s *Server) handleOffPage(w http.ResponseWriter, r *http.Request) {
	mv := s.backend.MachineView(r.Context())
	items := s.backend.ListSwitches()
	type rowView struct {
		Base  string
		CSRF  string
		Kind  string
		Name  string
		IsOff bool
	}
	rows := make([]rowView, 0, len(items))
	for _, it := range items {
		rows = append(rows, rowView{
			Base:  s.gate.Base(),
			CSRF:  s.gate.CSRF(),
			Kind:  it.Kind,
			Name:  it.Name,
			IsOff: it.IsOff,
		})
	}
	notice := noticeFromDone(r.URL.Query().Get("done"))
	s.render(w, "off.html", struct {
		Page Frame
		Rows []rowView
	}{
		Page: s.frame("off", "Turned off here", mv.Machine, mv.Hub, notice, ""),
		Rows: rows,
	})
}

func (s *Server) handleOffToggle(w http.ResponseWriter, r *http.Request) {
	if !s.parseCheckedForm(w, r) {
		return
	}
	kind := r.PostFormValue("kind")
	name := r.PostFormValue("name")
	off := r.PostFormValue("off") == "1"
	if err := s.backend.ToggleSwitch(kind, name, off); err != nil {
		s.renderMessage(w, http.StatusBadRequest, "Overrides", err.Error())
		return
	}
	tag := "on"
	if off {
		tag = "off"
	}
	http.Redirect(w, r, s.gate.Base()+"off?done="+tag, http.StatusSeeOther)
}

func (s *Server) handleProjects(w http.ResponseWriter, r *http.Request) {
	mv := s.backend.MachineView(r.Context())
	roots, checkouts := s.backend.ListProjects()
	notice := ""
	if saved := r.URL.Query().Get("saved"); saved != "" && len(saved) <= 12 && isHexStr(saved) {
		notice = fmt.Sprintf("Committed as %s in the project's checkout. Push it when you're ready.", saved)
	} else if r.URL.Query().Get("unchanged") != "" {
		notice = "Nothing changed, so nothing was committed."
	}
	s.render(w, "projects.html", struct {
		Page      Frame
		Roots     string
		Checkouts []ProjectCheckoutRow
	}{
		Page:      s.frame("projects", "Projects", mv.Machine, mv.Hub, notice, ""),
		Roots:     roots,
		Checkouts: checkouts,
	})
}

func (s *Server) handleProjectSkillOpen(w http.ResponseWriter, r *http.Request) {
	project := r.PathValue("project")
	skill := r.PathValue("skill")
	shown, relPath, content, err := s.backend.OpenProjectSkill(project, skill)
	if err != nil {
		s.renderMessage(w, http.StatusNotFound, "Project skill", err.Error())
		return
	}
	mv := s.backend.MachineView(r.Context())
	s.render(w, "project_skill.html", struct {
		Page    Frame
		Project string
		Skill   string
		Shown   string
		RelPath string
		Content string
	}{
		Page:    s.frame("projects", project+" · "+skill, mv.Machine, mv.Hub, "", s.gate.Base()+"projects"),
		Project: project,
		Skill:   skill,
		Shown:   shown,
		RelPath: relPath,
		Content: content,
	})
}

func (s *Server) handleProjectSkillSave(w http.ResponseWriter, r *http.Request) {
	if !s.parseCheckedForm(w, r) {
		return
	}
	project := r.PathValue("project")
	skill := r.PathValue("skill")
	content := r.PostFormValue("content")
	shortSHA, unchanged, err := s.backend.SaveProjectSkill(project, skill, content)
	if err != nil {
		s.renderMessage(w, http.StatusBadRequest, "Save project skill", err.Error())
		return
	}
	if unchanged {
		http.Redirect(w, r, s.gate.Base()+"projects?unchanged=1", http.StatusSeeOther)
		return
	}
	if !isHexStr(shortSHA) || len(shortSHA) > 12 {
		http.Redirect(w, r, s.gate.Base()+"projects", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, s.gate.Base()+"projects?saved="+shortSHA, http.StatusSeeOther) //nolint:gosec // validated short hex SHA on local gate prefix
}

func safeDoneTag(raw string) string {
	switch raw {
	case "sent", "queued", "removed", "off", "on":
		return raw
	default:
		return "sent"
	}
}

func noticeFromDone(done string) string {
	switch done {
	case "sent":
		return "Sent to the hub for your review."
	case "queued":
		return "Saved in this machine's outbox; it will send when the hub is reachable."
	case "removed":
		return "Removed from this machine's outbox."
	case "off":
		return "Turned off on this machine. Run `mxtp run` (or wait a minute) to apply."
	case "on":
		return "Turned back on for this machine."
	default:
		return ""
	}
}

func isHexStr(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// Run starts Local Mixtape on 127.0.0.1:0 (or opens an already-running instance),
// writes the 0600 redirect opener page, and serves until idle timeout or ctx cancellation.
func Run(ctx context.Context, backend Backend, mode OpenMode, runtimeDir string, out io.Writer) error {
	uiDir := backend.UIDir()
	if err := ensurePrivateDir(uiDir); err != nil {
		return fmt.Errorf("can't prepare %s: %w", uiDir, err)
	}
	lockPath := filepath.Join(uiDir, "lock")
	addrPath := filepath.Join(uiDir, "address")
	openerPath := filepath.Join(uiDir, "mixtape-open.html")
	if runtime.GOOS != "darwin" && runtimeDir != "" && filepath.IsAbs(runtimeDir) {
		openerPath = filepath.Join(runtimeDir, "mixtape-open.html")
	}

	lock, err := safefs.OpenFileLock(lockPath)
	if err != nil {
		return fmt.Errorf("can't open %s: %w", lockPath, err)
	}
	defer func() {
		if closeErr := lock.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	acquired, err := lock.TryLockExclusive()
	if err != nil {
		return fmt.Errorf("can't lock %s: %w", lockPath, err)
	}
	if !acquired {
		addr, rErr := waitForHolderAddress(addrPath)
		if rErr != nil {
			return rErr
		}
		if wErr := writeOpenerHTML(openerPath, addr); wErr != nil {
			return wErr
		}
		showAddress(openerPath, addr, mode, out)
		return nil
	}

	lc := net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("can't listen on 127.0.0.1: %w", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		if closeErr := ln.Close(); closeErr != nil {
			_ = closeErr
		}
		return errors.New("unexpected listener address")
	}
	gate, err := NewGate(uint16(tcpAddr.Port)) //nolint:gosec // valid TCP port
	if err != nil {
		if closeErr := ln.Close(); closeErr != nil {
			_ = closeErr
		}
		return err
	}
	srv, err := NewServer(gate, backend)
	if err != nil {
		if closeErr := ln.Close(); closeErr != nil {
			_ = closeErr
		}
		return err
	}

	addr := gate.Address()
	if wErr := safefs.WriteAtomicPath(addrPath, []byte(addr+"\n"), 0o600); wErr != nil {
		if closeErr := ln.Close(); closeErr != nil {
			_ = closeErr
		}
		return wErr
	}
	if wErr := writeOpenerHTML(openerPath, addr); wErr != nil {
		if rmErr := os.Remove(addrPath); rmErr != nil && !os.IsNotExist(rmErr) {
			_ = rmErr
		}
		if closeErr := ln.Close(); closeErr != nil {
			_ = closeErr
		}
		return wErr
	}
	defer func() {
		if rmErr := os.Remove(openerPath); rmErr != nil && !os.IsNotExist(rmErr) {
			_ = rmErr
		}
		if rmErr := os.Remove(addrPath); rmErr != nil && !os.IsNotExist(rmErr) {
			_ = rmErr
		}
	}()

	httpServer := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	showAddress(openerPath, addr, mode, out)

	serveDone := make(chan error, 1)
	go func() {
		serveErr := httpServer.Serve(ln)
		if errors.Is(serveErr, http.ErrServerClosed) {
			serveErr = nil
		}
		serveDone <- serveErr
	}()

	idleTicker := time.NewTicker(time.Minute)
	defer idleTicker.Stop()

	for {
		select {
		case err := <-serveDone:
			return err
		case <-ctx.Done():
			shCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if shErr := httpServer.Shutdown(shCtx); shErr != nil {
				_ = shErr
			}
			cancel()
			return <-serveDone
		case <-idleTicker.C:
			if gate.IdleSeconds() >= int64(IdleShutdownDuration.Seconds()) {
				shCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				if shErr := httpServer.Shutdown(shCtx); shErr != nil {
					_ = shErr
				}
				cancel()
				return <-serveDone
			}
		}
	}
}

func waitForHolderAddress(addrPath string) (string, error) {
	for range 30 {
		raw, err := safefs.ReadBoundedRegular(addrPath, 1024)
		if err == nil {
			addr := strings.TrimSpace(string(raw))
			if WellFormedLocalAddress(addr) {
				return addr, nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return "", errors.New("local mixtape is starting or stopping; try again in a moment")
}

func ensurePrivateDir(dir string) error {
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := safefs.CheckNoSymlinksAlong(dir); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%s is not a real directory", dir)
	}
	return os.Chmod(dir, 0o700) //nolint:gosec // G302: private directory requires execute bit 0700
}

func writeOpenerHTML(path, address string) error {
	if !WellFormedLocalAddress(address) {
		return errors.New("refusing to write opener for malformed local address")
	}
	if err := ensurePrivateDir(filepath.Dir(path)); err != nil {
		return err
	}
	page := fmt.Sprintf("<!doctype html><meta charset=\"utf-8\"><meta name=\"referrer\" content=\"no-referrer\">"+
		"<meta http-equiv=\"refresh\" content=\"0;url=%s\"><title>Mixtape</title><p>Opening Mixtape…</p>\n", address)
	return safefs.WriteAtomicPath(path, []byte(page), 0o600)
}

func showAddress(openerPath, address string, mode OpenMode, out io.Writer) {
	if mode == OpenPrint || !openBrowser(openerPath) {
		if _, err := fmt.Fprintf(out, "Local Mixtape is at %s\n", address); err != nil {
			_ = err
		}
		if _, err := fmt.Fprintln(out, "Open it in a browser on this machine. Anyone with this address can use it as you."); err != nil {
			_ = err
		}
	}
}

func openBrowser(file string) bool {
	prog := "xdg-open"
	if runtime.GOOS == "darwin" {
		prog = "open"
	}
	cmd := exec.Command(prog, file) //nolint:gosec,noctx // fixed OS opener + 0600 local HTML redirect
	return cmd.Run() == nil
}

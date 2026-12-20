//go:build unix

package gateway

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/keystore"
)

const (
	// HandshakeVersion is the MCP protocol version sent to hub-run stdio children.
	HandshakeVersion = "2025-11-25"
	// CallTimeout is the maximum time a caller waits for a hub-run stdio child to answer.
	CallTimeout = 5 * time.Minute
	// MaxLineBytes caps any single stdout JSON-RPC line from a hub-run child (16 MiB).
	MaxLineBytes = 16 * 1024 * 1024
	// MaxPendingCalls caps concurrent in-flight calls per hub-run child.
	MaxPendingCalls = 1024
	// sweepEvery is how often abandoned callers are pruned from a child's pending table.
	sweepEvery = 30 * time.Second
)

// HubCommand describes the command, arguments, environment, and network setting
// for one hub-run stdio MCP server.
type HubCommand struct {
	Command string
	Args    []string
	Env     map[string]EnvValue
	Network bool
}

func (c HubCommand) equal(other HubCommand) bool {
	if c.Command != other.Command || c.Network != other.Network {
		return false
	}
	if !slices.Equal(c.Args, other.Args) {
		return false
	}
	return maps.Equal(c.Env, other.Env)
}

func (c HubCommand) clone() HubCommand {
	envCopy := make(map[string]EnvValue, len(c.Env))
	maps.Copy(envCopy, c.Env)
	return HubCommand{
		Command: c.Command,
		Args:    slices.Clone(c.Args),
		Env:     envCopy,
		Network: c.Network,
	}
}

// Guard checks a HubCommand right before spawning; a non-nil error refuses startup.
type Guard func(HubCommand) error

type stdioCall struct {
	ctx   context.Context
	msg   map[string]any
	reply chan map[string]any
}

// initWatch broadcasts the child's handshake result to waiting callers and resets on restart.
type initWatch struct {
	mu      sync.Mutex
	val     map[string]any
	changed chan struct{}
}

func newInitWatch() *initWatch {
	return &initWatch{changed: make(chan struct{})}
}

func (w *initWatch) set(v map[string]any) {
	w.mu.Lock()
	w.val = v
	close(w.changed)
	w.changed = make(chan struct{})
	w.mu.Unlock()
}

func (w *initWatch) get() map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.val
}

func (w *initWatch) waitReady(ctx context.Context, wait time.Duration) (map[string]any, bool) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		w.mu.Lock()
		if w.val != nil {
			v := w.val
			w.mu.Unlock()
			return v, true
		}
		ch := w.changed
		w.mu.Unlock()
		select {
		case <-ch:
		case <-timer.C:
			return nil, false
		case <-ctx.Done():
			return nil, false
		}
	}
}

// StdioHandle sends JSON-RPC requests to one supervised hub-run stdio child.
type StdioHandle struct {
	calls chan stdioCall
	done  <-chan struct{}
	init  *initWatch
}

// Init waits up to wait for the child's MCP initialize result.
func (h *StdioHandle) Init(ctx context.Context, wait time.Duration) (map[string]any, bool) {
	if h == nil {
		return nil, false
	}
	return h.init.waitReady(ctx, wait)
}

// Request sends msg to the child and waits for its response (with caller's original id restored).
func (h *StdioHandle) Request(ctx context.Context, msg map[string]any) (map[string]any, bool) {
	if h == nil {
		return nil, false
	}
	reqCtx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()

	reply := make(chan map[string]any, 1)
	c := stdioCall{ctx: reqCtx, msg: msg, reply: reply}
	select {
	case h.calls <- c:
	case <-h.done:
		return nil, false
	case <-reqCtx.Done():
		return nil, false
	}
	select {
	case resp, ok := <-reply:
		return resp, ok
	case <-h.done:
		return nil, false
	case <-reqCtx.Done():
		return nil, false
	}
}

type runningChild struct {
	config HubCommand
	handle *StdioHandle
	cancel context.CancelFunc
	done   chan struct{}
}

type startConfig struct {
	keystore *keystore.Keystore
	home     string
	folder   string
	guard    Guard
	walls    Walls
}

// Supervisor manages long-lived bubblewrap-sandboxed stdio MCP children by server name.
type Supervisor struct {
	keystore *keystore.Keystore
	home     string
	folders  string

	mu      sync.Mutex
	running map[string]*runningChild
	guard   Guard
	walls   Walls

	bgWG sync.WaitGroup
}

// NewSupervisor creates a Supervisor with fail-closed default Walls (no server
// starts until SetWalls configures a verified bubblewrap Isolation).
func NewSupervisor(ks *keystore.Keystore, home, stateDir string) *Supervisor {
	return &Supervisor{
		keystore: ks,
		home:     home,
		folders:  filepath.Join(stateDir, "mcp-servers"),
		running:  make(map[string]*runningChild),
		walls:    Walls{Isolation: Isolation{Kind: IsolationMissing}},
	}
}

// SetWalls sets the sandbox isolation and hidden paths used for subsequent starts.
func (s *Supervisor) SetWalls(w Walls) {
	s.mu.Lock()
	s.walls = Walls{
		Isolation: w.Isolation,
		Hidden:    slices.Clone(w.Hidden),
	}
	s.mu.Unlock()
}

// Isolation returns the configured sandbox isolation status.
func (s *Supervisor) Isolation() Isolation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.walls.Isolation
}

// SetGuard installs a pre-start validation callback for hub-run commands.
func (s *Supervisor) SetGuard(g Guard) {
	s.mu.Lock()
	s.guard = g
	s.mu.Unlock()
}

// Handle returns the StdioHandle for a currently supervised server.
func (s *Supervisor) Handle(name string) (*StdioHandle, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.running[name]
	if !ok {
		return nil, false
	}
	return r.handle, true
}

// Sync reconciles running hub-run children with wanted: starts new ones,
// restarts changed ones (wiping home if command or args changed), and stops
// removed ones (cleaning up their folders once exited).
func (s *Supervisor) Sync(wanted map[string]HubCommand) {
	s.mu.Lock()
	old := s.running
	s.running = make(map[string]*runningChild, len(wanted))
	var stopped []<-chan struct{}

	for name, cfg := range wanted {
		if prev, ok := old[name]; ok {
			delete(old, name)
			if prev.config.equal(cfg) {
				s.running[name] = prev
				continue
			}
			prev.cancel()
			wipe := prev.config.Command != cfg.Command || !slices.Equal(prev.config.Args, cfg.Args)
			s.running[name] = s.startLocked(name, cfg, prev.done, wipe)
		} else {
			s.running[name] = s.startLocked(name, cfg, nil, false)
		}
	}
	for _, prev := range old {
		prev.cancel()
		stopped = append(stopped, prev.done)
	}
	s.mu.Unlock()

	if len(stopped) > 0 {
		s.bgWG.Add(1)
		go func() {
			defer s.bgWG.Done()
			for _, done := range stopped {
				<-done
			}
			s.cleanupUnusedFolders()
		}()
	}
}

func (s *Supervisor) cleanupUnusedFolders() {
	entries, err := os.ReadDir(s.folders)
	if err != nil {
		return
	}
	var trash []string
	s.mu.Lock()
	for _, e := range entries {
		if _, active := s.running[e.Name()]; !active {
			if moved, ok := setAsideFolder(filepath.Join(s.folders, e.Name())); ok {
				trash = append(trash, moved)
			}
		}
	}
	s.mu.Unlock()
	for _, p := range trash {
		ignoreErr(os.RemoveAll(p))
	}
}

// RestartUsing restarts every running hub-run server whose Env references key,
// preserving its home folder.
func (s *Supervisor) RestartUsing(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, r := range s.running {
		uses := false
		for _, v := range r.config.Env {
			if v.Kind == EnvSecret && v.Value == key {
				uses = true
				break
			}
		}
		if !uses {
			continue
		}
		r.cancel()
		s.running[name] = s.startLocked(name, r.config, r.done, false)
	}
}

// Close cancels and waits for all running children and background cleanup goroutines.
func (s *Supervisor) Close() {
	s.mu.Lock()
	old := s.running
	s.running = make(map[string]*runningChild)
	s.mu.Unlock()

	for _, r := range old {
		r.cancel()
	}
	for _, r := range old {
		<-r.done
	}
	s.bgWG.Wait()
}

func (s *Supervisor) startLocked(name string, cfg HubCommand, after <-chan struct{}, wipeHome bool) *runningChild {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	calls := make(chan stdioCall, 64)
	initW := newInitWatch()
	sc := startConfig{
		keystore: s.keystore,
		home:     s.home,
		folder:   filepath.Join(s.folders, name),
		guard:    s.guard,
		walls: Walls{
			Isolation: s.walls.Isolation,
			Hidden:    slices.Clone(s.walls.Hidden),
		},
	}
	cfgCopy := cfg.clone()
	go func() {
		defer close(done)
		if after != nil {
			<-after
		}
		superviseChild(ctx, name, cfgCopy, sc, calls, initW, wipeHome)
	}()
	return &runningChild{
		config: cfgCopy,
		handle: &StdioHandle{calls: calls, done: done, init: initW},
		cancel: cancel,
		done:   done,
	}
}

func childPathEnv() string {
	if p, ok := os.LookupEnv("PATH"); ok {
		return p
	}
	return "/usr/local/bin:/usr/bin:/bin"
}

// ResolveHubCommand resolves command relative to home (~/) or on the hub's PATH.
func ResolveHubCommand(command, home string) (string, bool) {
	if strings.ContainsRune(command, '/') {
		if rest, ok := strings.CutPrefix(command, "~/"); ok {
			return filepath.Join(home, rest), true
		}
		return command, true
	}
	return FindExecutable(command, childPathEnv())
}

func randomHex(numBytes int) string {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func setAsideFolder(p string) (string, bool) {
	to := filepath.Join(filepath.Dir(p), ".gone-"+randomHex(16))
	if err := os.Rename(p, to); err != nil {
		return "", false
	}
	return to, true
}

type childFolders struct {
	home string
	work string
}

func makeChildFolders(folder string) (*childFolders, error) {
	homeDir := filepath.Join(folder, "home")
	workDir := filepath.Join(folder, "work-"+randomHex(16))
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return nil, err
	}
	// #nosec G302 -- directory mode 0700 requires execute bit for owner traversal.
	if err := os.Chmod(homeDir, 0o700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		return nil, err
	}
	// #nosec G302 -- directory mode 0700 requires execute bit for owner traversal.
	if err := os.Chmod(workDir, 0o700); err != nil {
		return nil, err
	}
	return &childFolders{home: homeDir, work: workDir}, nil
}

func (f *childFolders) cleanupWork() {
	if f != nil && f.work != "" {
		ignoreErr(os.RemoveAll(f.work))
	}
}

func tidyServerFolder(folder string, wipeHome bool) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return
	}
	for _, e := range entries {
		n := e.Name()
		if strings.HasPrefix(n, "work-") || strings.HasPrefix(n, ".gone-") || (wipeHome && n == "home") {
			ignoreErr(os.RemoveAll(filepath.Join(folder, n)))
		}
	}
}

// buildSandboxedCmd prepares the bubblewrap-wrapped exec.Cmd with cleared host env
// (only keystore secrets passed via cmd.Env; HOME, PATH, and plain env via --setenv).
// Returns (nil, false) when refused by guard, missing bwrap, invalid env, or missing secret.
func buildSandboxedCmd(ctx context.Context, cfg HubCommand, sc startConfig, folders *childFolders) (*exec.Cmd, []*crypto.SecretBytes, bool) {
	if sc.guard != nil {
		if err := sc.guard(cfg); err != nil {
			return nil, nil, false
		}
	}
	if sc.walls.Isolation.Kind != IsolationBwrap || sc.walls.Isolation.Path == "" {
		return nil, nil, false
	}
	exe, ok := ResolveHubCommand(cfg.Command, sc.home)
	if !ok {
		return nil, nil, false
	}
	for k := range cfg.Env {
		if !IsEnvName(k) {
			return nil, nil, false
		}
	}
	pathEnv := childPathEnv()
	hidden := slices.Clone(sc.walls.Hidden)
	stateDir := filepath.Dir(filepath.Dir(sc.folder))
	if filepath.IsAbs(stateDir) {
		hidden = append(hidden, stateDir)
	}
	plain := make(map[string]string)
	var secretKeys []string
	for k, v := range cfg.Env {
		switch v.Kind {
		case EnvPlain:
			plain[k] = v.Value
		case EnvSecret:
			secretKeys = append(secretKeys, k)
		}
	}
	slices.Sort(secretKeys)

	args := bwrapArgs(&bwrapPlan{
		Exe:     exe,
		Args:    cfg.Args,
		Home:    sc.home,
		OwnHome: folders.home,
		Work:    folders.work,
		PathEnv: pathEnv,
		Hidden:  hidden,
		Env:     plain,
		Network: cfg.Network,
	})

	// Non-nil empty slice guarantees cleared host environment (nil inherits parent env in Go!).
	envList := make([]string, 0, len(secretKeys))
	loadedSecrets := make([]*crypto.SecretBytes, 0, len(secretKeys))
	for _, envName := range secretKeys {
		keyName := cfg.Env[envName].Value
		sec, found, err := sc.keystore.Get(keyName)
		if err != nil || !found || sec == nil {
			for _, s := range loadedSecrets {
				s.Zero()
			}
			return nil, nil, false
		}
		loadedSecrets = append(loadedSecrets, sec)
		// Single exit point for hub-run server keystore secrets: child process env only.
		envList = append(envList, envName+"="+string(sec.Bytes()))
	}

	// #nosec G204 -- Isolation.Path is verified root-owned bubblewrap from CheckIsolation.
	cmd := exec.CommandContext(ctx, sc.walls.Isolation.Path, args...)
	cmd.Env = envList
	cmd.Dir = folders.work
	cmd.Stderr = nil // Discard stderr to /dev/null; never retain child logs.
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return cmd.Process.Kill()
	}
	return cmd, loadedSecrets, true
}

func unavailableRPCError(msg map[string]any) map[string]any {
	var id any
	if msg != nil {
		id = msg["id"]
	}
	return RPCError(id, ErrCodeInternal, "The server isn't running on the hub right now; try again shortly.")
}

func superviseChild(
	ctx context.Context,
	_ string,
	cfg HubCommand,
	sc startConfig,
	calls <-chan stdioCall,
	initW *initWatch,
	wipeHome bool,
) {
	if why, refused := sc.walls.Isolation.Refusal(); refused {
		for {
			select {
			case <-ctx.Done():
				return
			case c := <-calls:
				var id any
				if c.msg != nil {
					id = c.msg["id"]
				}
				select {
				case c.reply <- RPCError(id, ErrCodeInternal, why):
				default:
				}
			}
		}
	}

	tidyServerFolder(sc.folder, wipeHome)
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		started := time.Now()
		folders, err := makeChildFolders(sc.folder)
		if err == nil {
			cmd, secs, ok := buildSandboxedCmd(ctx, cfg, sc, folders)
			if ok {
				runSandboxedChild(ctx, cmd, calls, initW)
				for _, s := range secs {
					s.Zero()
				}
			}
			folders.cleanupWork()
		}
		initW.set(nil)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) >= time.Minute {
			backoff = time.Second
		}
		timer := time.NewTimer(backoff)
	waitLoop:
		for {
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				break waitLoop
			case c := <-calls:
				select {
				case c.reply <- unavailableRPCError(c.msg):
				default:
				}
			}
		}
		backoff *= 2
		if backoff > time.Minute {
			backoff = time.Minute
		}
	}
}

// boundedLineReader reads newline-delimited lines holding at most max bytes per
// line; lines exceeding max are skipped as they stream and reported as tooLong.
type boundedLineReader struct {
	r   *bufio.Reader
	max int
}

func newBoundedLineReader(r io.Reader, bufSize, max int) *boundedLineReader {
	return &boundedLineReader{
		r:   bufio.NewReaderSize(r, bufSize),
		max: max,
	}
}

func (b *boundedLineReader) next() (line []byte, tooLong bool, err error) {
	var acc []byte
	skipping := false
	for {
		chunk, rErr := b.r.ReadSlice('\n')
		if errors.Is(rErr, bufio.ErrBufferFull) {
			if !skipping {
				if len(acc)+len(chunk) > b.max {
					skipping = true
					acc = nil
				} else {
					acc = append(acc, chunk...)
				}
			}
			continue
		}
		if rErr != nil && !errors.Is(rErr, io.EOF) {
			return nil, false, rErr
		}
		// Strip trailing newline if present.
		if len(chunk) > 0 && chunk[len(chunk)-1] == '\n' {
			chunk = chunk[:len(chunk)-1]
			if !skipping {
				if len(acc)+len(chunk) > b.max {
					return nil, true, nil
				}
				acc = append(acc, chunk...)
				return acc, false, nil
			}
			return nil, true, nil
		}
		// EOF reached without trailing newline.
		if len(chunk) == 0 && len(acc) == 0 && !skipping {
			return nil, false, io.EOF
		}
		if skipping || len(acc)+len(chunk) > b.max {
			return nil, true, nil
		}
		acc = append(acc, chunk...)
		return acc, false, nil
	}
}

type pendingEntry struct {
	ctx     context.Context
	theirID any
	reply   chan map[string]any
}

type pendingTable struct {
	calls map[uint64]pendingEntry
	max   int
}

func newPendingTable(max int) *pendingTable {
	return &pendingTable{
		calls: make(map[uint64]pendingEntry),
		max:   max,
	}
}

func (p *pendingTable) sweep() {
	for k, e := range p.calls {
		if e.ctx.Err() != nil {
			delete(p.calls, k)
		}
	}
}

func (p *pendingTable) hasRoom() bool {
	if len(p.calls) >= p.max {
		p.sweep()
	}
	return len(p.calls) < p.max
}

func (p *pendingTable) insert(ours uint64, entry pendingEntry) {
	p.calls[ours] = entry
}

func (p *pendingTable) take(ours uint64) (pendingEntry, bool) {
	e, ok := p.calls[ours]
	if ok {
		delete(p.calls, ours)
	}
	return e, ok
}

func (p *pendingTable) drainUnavailable() {
	for k, e := range p.calls {
		select {
		case e.reply <- unavailableRPCError(map[string]any{"id": e.theirID}):
		default:
		}
		delete(p.calls, k)
	}
}

func writeJSONLine(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = w.Write(b)
	return err
}

type lineEvent struct {
	data    []byte
	tooLong bool
	eof     bool
	err     error
}

func runSandboxedChild(
	ctx context.Context,
	cmd *exec.Cmd,
	calls <-chan stdioCall,
	initW *initWatch,
) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		closeIgnoreErr(stdin)
		return
	}
	if startErr := cmd.Start(); startErr != nil {
		closeIgnoreErr(stdin)
		return
	}

	childCtx, childCancel := context.WithCancel(ctx)
	defer childCancel()

	lineCh := make(chan lineEvent, 16)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		lr := newBoundedLineReader(stdout, 64*1024, MaxLineBytes)
		for {
			data, tooLong, rErr := lr.next()
			if errors.Is(rErr, io.EOF) {
				select {
				case lineCh <- lineEvent{eof: true}:
				case <-childCtx.Done():
				}
				return
			}
			if rErr != nil {
				select {
				case lineCh <- lineEvent{err: rErr}:
				case <-childCtx.Done():
				}
				return
			}
			select {
			case lineCh <- lineEvent{data: data, tooLong: tooLong}:
			case <-childCtx.Done():
				return
			}
		}
	}()

	cleanup := func(pending *pendingTable) {
		childCancel()
		closeIgnoreErr(stdin)
		if cmd.Process != nil {
			ignoreErr(cmd.Process.Kill())
		}
		ignoreErr(cmd.Wait())
		<-readerDone
		if pending != nil {
			pending.drainUnavailable()
		}
	}

	pending := newPendingTable(MaxPendingCalls)
	defer func() { cleanup(pending) }()

	hello := map[string]any{
		"jsonrpc": "2.0",
		"id":      0,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": HandshakeVersion,
			"capabilities":    map[string]any{},
			"clientInfo": map[string]any{
				"name":    "mixtape-gateway",
				"version": GatewayVersion,
			},
		},
	}
	if wErr := writeJSONLine(stdin, hello); wErr != nil {
		return
	}

	var nextID uint64 = 1
	initialized := false
	sweep := time.NewTicker(sweepEvery)
	defer sweep.Stop()

	for {
		var activeCalls <-chan stdioCall
		if initialized {
			activeCalls = calls
		}
		select {
		case <-ctx.Done():
			return
		case ev := <-lineCh:
			if ev.eof || ev.err != nil {
				return
			}
			if ev.tooLong {
				continue
			}
			var msg map[string]any
			if uErr := json.Unmarshal(ev.data, &msg); uErr != nil || msg == nil {
				continue
			}
			_, hasMethod := msg["method"]
			idVal, hasID := msg["id"]
			if hasMethod && hasID {
				no := RPCError(idVal, ErrCodeMethodNotFound, "Not offered through the Mixtape gateway.")
				if wErr := writeJSONLine(stdin, no); wErr != nil {
					return
				}
				continue
			}
			if !hasMethod && hasID {
				numID, isNum := jsonUint64(idVal)
				if isNum && numID == 0 && !initialized {
					res, ok := msg["result"].(map[string]any)
					if !ok {
						return
					}
					if wErr := writeJSONLine(stdin, map[string]any{
						"jsonrpc": "2.0",
						"method":  "notifications/initialized",
					}); wErr != nil {
						return
					}
					initialized = true
					initW.set(res)
					continue
				}
				if isNum {
					if entry, found := pending.take(numID); found {
						msg["id"] = entry.theirID
						select {
						case entry.reply <- msg:
						default:
						}
					}
				}
			}
		case <-sweep.C:
			pending.sweep()
		case c := <-activeCalls:
			if !pending.hasRoom() {
				select {
				case c.reply <- RPCError(c.msg["id"], ErrCodeInternal, "The server on the hub is busy with other calls; try again shortly."):
				default:
				}
				continue
			}
			theirID := c.msg["id"]
			ours := nextID
			nextID++
			outbound := make(map[string]any, len(c.msg))
			maps.Copy(outbound, c.msg)
			outbound["id"] = ours
			pending.insert(ours, pendingEntry{
				ctx:     c.ctx,
				theirID: theirID,
				reply:   c.reply,
			})
			if wErr := writeJSONLine(stdin, outbound); wErr != nil {
				return
			}
		}
	}
}

func jsonUint64(v any) (uint64, bool) {
	switch n := v.(type) {
	case float64:
		if n < 0 || n != float64(uint64(n)) {
			return 0, false
		}
		return uint64(n), true
	case int:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	case uint64:
		return n, true
	default:
		return 0, false
	}
}

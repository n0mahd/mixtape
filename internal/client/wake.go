package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// WakeCooldown is the minimum interval between wake-started passes.
	WakeCooldown = 5 * time.Second
	// WakeRetrySame is the minimum interval before retrying the same release number.
	WakeRetrySame = 20 * time.Second
	// WakeTriesPerUpdate caps how many passes a single release number may start.
	WakeTriesPerUpdate uint32 = 3
	// WakeIdleTimeout closes a silent SSE stream (hub sends keepalives every 25s).
	WakeIdleTimeout = 90 * time.Second
	// WakeUnpairedWait is the pause between retries while unpaired (401).
	WakeUnpairedWait = time.Minute
	// WakeMaxLineBytes caps any single SSE line or event data payload (4 KiB).
	WakeMaxLineBytes = 4096

	launchdLabel       = "dev.mxtp.mxtp"
	legacyLaunchdLabel = "dev.mixtapeai.mixtaped"
)

// ErrSSELineTooLong is returned when the hub sends an SSE line/data exceeding WakeMaxLineBytes.
var ErrSSELineTooLong = errors.New("the hub sent a line too long to be an event")

// SSEParser parses Server-Sent Events and extracts release numbers from
// `event: release` + `data: {"latest": N}` frames, ignoring everything else.
type SSEParser struct {
	line    []byte
	event   string
	data    strings.Builder
	afterCR bool
}

// Feed consumes raw bytes from the SSE stream and returns any completed release numbers.
func (p *SSEParser) Feed(chunk []byte) ([]uint64, error) {
	var out []uint64
	for _, b := range chunk {
		wasCR := p.afterCR
		p.afterCR = false
		if b == '\n' && wasCR {
			continue
		}
		if b == '\n' || b == '\r' {
			p.afterCR = b == '\r'
			line := string(p.line)
			p.line = p.line[:0]
			n, ok, err := p.lineDone(line)
			if err != nil {
				return nil, err
			}
			if ok {
				out = append(out, n)
			}
			continue
		}
		if len(p.line) >= WakeMaxLineBytes {
			return nil, ErrSSELineTooLong
		}
		p.line = append(p.line, b)
	}
	return out, nil
}

func (p *SSEParser) lineDone(line string) (uint64, bool, error) {
	if line == "" {
		ev := p.event
		data := p.data.String()
		p.event = ""
		p.data.Reset()
		if ev != "release" || data == "" {
			return 0, false, nil
		}
		var payload struct {
			Latest *uint64 `json:"latest"`
		}
		if jErr := json.Unmarshal([]byte(data), &payload); jErr != nil || payload.Latest == nil {
			return 0, false, nil //nolint:nilerr // ignore malformed or unrelated SSE event data
		}
		return *payload.Latest, true, nil
	}
	if strings.HasPrefix(line, ":") {
		return 0, false, nil
	}
	field, value, found := strings.Cut(line, ":")
	if !found {
		field = line
		value = ""
	}
	value = strings.TrimPrefix(value, " ")
	switch field {
	case "event":
		p.event = value
	case "data":
		addLen := len(value)
		if p.data.Len() > 0 {
			addLen++
		}
		if p.data.Len()+addLen > WakeMaxLineBytes {
			return 0, false, ErrSSELineTooLong
		}
		if p.data.Len() > 0 {
			p.data.WriteByte('\n')
		}
		p.data.WriteString(value)
	}
	return 0, false, nil
}

// WakeNextKind classifies what Waker decides to do next.
type WakeNextKind uint8

const (
	// WakeNextIdle means nothing to start until another event arrives.
	WakeNextIdle WakeNextKind = iota
	// WakeNextStart means start a sync pass immediately.
	WakeNextStart
	// WakeNextAt means wait until At (or a new event) before re-evaluating.
	WakeNextAt
)

// WakeNext is the decision returned by Waker.Next.
type WakeNext struct {
	Kind WakeNextKind
	At   time.Time
}

// Waker enforces cooldown, retry cap, and monotonic comparison against lastApplied.
type Waker struct {
	newest    uint64
	lastStart time.Time
	hasStart  bool
	triedNum  uint64
	tries     uint32
}

// Heard records a release number announced on the SSE stream.
func (w *Waker) Heard(latest uint64) {
	if latest > w.newest {
		w.newest = latest
	}
}

// Next decides whether to start a pass at now given the locally applied release number.
func (w *Waker) Next(applied func() uint64, now time.Time) WakeNext {
	if w.newest == 0 || w.newest <= applied() {
		return WakeNext{Kind: WakeNextIdle}
	}
	n := w.newest
	var tries uint32
	gap := WakeCooldown
	if w.triedNum == n {
		tries = w.tries
		gap = WakeRetrySame
	}
	if tries >= WakeTriesPerUpdate {
		return WakeNext{Kind: WakeNextIdle}
	}
	if w.hasStart {
		at := w.lastStart.Add(gap)
		if at.After(now) {
			return WakeNext{Kind: WakeNextAt, At: at}
		}
	}
	w.lastStart = now
	w.hasStart = true
	w.triedNum = n
	w.tries = tries + 1
	return WakeNext{Kind: WakeNextStart}
}

// WakeBackoff computes exponential reconnect delays: 1, 2, 4, 8, 16, 32, 60s.
type WakeBackoff struct {
	failures uint32
}

// Wait returns the next reconnect delay and increments the failure counter.
func (b *WakeBackoff) Wait() time.Duration {
	shift := min(b.failures, 6)
	secs := int64(1) << shift
	d := time.Duration(secs) * time.Second
	if d > time.Minute {
		d = time.Minute
	}
	b.failures++
	return d
}

// Reset restores backoff to 1s after a healthy connection.
func (b *WakeBackoff) Reset() {
	b.failures = 0
}

// WakeTrigger selects the fixed local command used to trigger a sync pass when
// no `mxtp daemon` listens on apply.sock.
type WakeTrigger uint8

const (
	// TriggerSystemd runs `systemctl --user start --no-block mxtp.service`.
	TriggerSystemd WakeTrigger = iota + 1
	// TriggerLaunchd runs `launchctl kickstart gui/<uid>/dev.mxtp.mxtp`.
	TriggerLaunchd
	// TriggerExec spawns `<self> run` as a child process.
	TriggerExec
)

// ParseWakeTrigger parses `--trigger=` flag values.
func ParseWakeTrigger(raw string) (WakeTrigger, bool) {
	switch raw {
	case "systemd":
		return TriggerSystemd, true
	case "launchd":
		return TriggerLaunchd, true
	case "exec":
		return TriggerExec, true
	default:
		return 0, false
	}
}

// DetectWakeTrigger chooses launchd on macOS, systemd when running under systemd
// or with a user bus, else exec.
func DetectWakeTrigger() WakeTrigger {
	if runtime.GOOS == "darwin" {
		return TriggerLaunchd
	}
	if os.Getenv("INVOCATION_ID") != "" {
		return TriggerSystemd
	}
	if rd := RuntimeDir(); rd != "" {
		if _, err := os.Stat(filepath.Join(rd, "bus")); err == nil {
			return TriggerSystemd
		}
	}
	return TriggerExec
}

// WakeStarter abstracts pass execution for testing.
type WakeStarter interface {
	Busy() bool
	Start(ctx context.Context) error
}

// WakeRunner pokes the daemon socket first, falling back to a fixed trigger command.
type WakeRunner struct {
	Trigger    WakeTrigger
	DaemonSock string
	running    atomic.Bool
}

// Busy reports whether an exec-spawned pass is currently running.
func (r *WakeRunner) Busy() bool {
	return r.running.Load()
}

// Start pokes DaemonSock if listening, otherwise runs the configured trigger.
func (r *WakeRunner) Start(ctx context.Context) error {
	if r.DaemonSock != "" && PokeDaemon(r.DaemonSock) == nil {
		return nil
	}
	return r.runTrigger(ctx)
}

func (r *WakeRunner) runTrigger(ctx context.Context) error {
	switch r.Trigger {
	case TriggerSystemd:
		cmd := exec.CommandContext(ctx, "systemctl", "--user", "start", "--no-block", "mxtp.service")
		if err := cmd.Run(); err != nil {
			fallback := exec.CommandContext(ctx, "systemctl", "--user", "start", "--no-block", "mixtaped.service")
			return fallback.Run()
		}
		return nil
	case TriggerLaunchd:
		uidStr := strconv.Itoa(os.Getuid())
		var lastErr error
		for _, label := range []string{launchdLabel, legacyLaunchdLabel} {
			for _, domain := range []string{"gui", "user"} {
				target := fmt.Sprintf("%s/%s/%s", domain, uidStr, label)
				cmd := exec.CommandContext(ctx, "launchctl", "kickstart", target) //nolint:gosec // fixed launchd domain + uid + allowlisted label
				if err := cmd.Run(); err == nil {
					return nil
				} else {
					lastErr = err
				}
			}
		}
		if lastErr != nil {
			return lastErr
		}
		return errors.New("launchctl kickstart failed")
	case TriggerExec:
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, exe, "run") //nolint:gosec // fixed self binary + fixed arg
		if err := cmd.Start(); err != nil {
			return err
		}
		r.running.Store(true)
		go func() {
			if waitErr := cmd.Wait(); waitErr != nil {
				_ = waitErr
			}
			r.running.Store(false)
		}()
		return nil
	default:
		return errors.New("unknown wake trigger")
	}
}

// WakeEnded describes how one SSE connection ended.
type WakeEnded struct {
	Unpaired bool
	Canceled bool
	Heard    bool
	Why      string
}

// ListenWake holds one SSE connection to `<hub>/api/events` open until EOF,
// error, idle timeout, 401, or ctx cancellation. Zero goroutine leaks on return.
func ListenWake(
	ctx context.Context,
	httpClient *http.Client,
	hub string,
	token SecretString,
	applied func() uint64,
	waker *Waker,
	starter WakeStarter,
	onOpen func(),
	onStarted func(),
) WakeEnded {
	if httpClient == nil {
		httpClient = NewNoRedirectHTTPClient(0)
	}
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, strings.TrimRight(hub, "/")+"/api/events", nil)
	if err != nil {
		return WakeEnded{Why: err.Error()}
	}
	setCommonHeaders(req, token)
	req.Header.Set("Accept", "text/event-stream")

	resp, err := httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return WakeEnded{Canceled: true}
		}
		return WakeEnded{Why: UnreachableFromError(err).Said}
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	if resp.StatusCode == http.StatusUnauthorized {
		return WakeEnded{Unpaired: true}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return WakeEnded{Why: fmt.Sprintf("the hub answered %s", resp.Status)}
	}
	if onOpen != nil {
		onOpen()
	}

	type readResult struct {
		data []byte
		err  error
	}
	chunks := make(chan readResult, 1)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		br := bufio.NewReaderSize(resp.Body, 4096)
		buf := make([]byte, 4096)
		for {
			n, rErr := br.Read(buf)
			if n > 0 {
				cp := make([]byte, n)
				copy(cp, buf[:n])
				select {
				case chunks <- readResult{data: cp}:
				case <-streamCtx.Done():
					return
				}
			}
			if rErr != nil {
				select {
				case chunks <- readResult{err: rErr}:
				case <-streamCtx.Done():
				}
				return
			}
		}
	}()

	finish := func(res WakeEnded) WakeEnded {
		cancel()
		if closeErr := resp.Body.Close(); closeErr != nil {
			_ = closeErr
		}
		<-readDone
		return res
	}

	var parser SSEParser
	heard := false
	idleTimer := time.NewTimer(WakeIdleTimeout)
	defer idleTimer.Stop()

	for {
		var wait WakeNext
		if starter.Busy() {
			wait = WakeNext{Kind: WakeNextAt, At: time.Now().Add(time.Second)}
		} else {
			wait = waker.Next(applied, time.Now())
		}
		if wait.Kind == WakeNextStart {
			if startErr := starter.Start(streamCtx); startErr == nil {
				if onStarted != nil {
					onStarted()
				}
			}
			continue
		}

		var wakeCh <-chan time.Time
		var wakeTimer *time.Timer
		if wait.Kind == WakeNextAt {
			d := time.Until(wait.At)
			if d < 0 {
				d = 0
			}
			wakeTimer = time.NewTimer(d)
			wakeCh = wakeTimer.C
		}

		select {
		case <-ctx.Done():
			if wakeTimer != nil {
				wakeTimer.Stop()
			}
			return finish(WakeEnded{Canceled: true, Heard: heard})

		case <-idleTimer.C:
			if wakeTimer != nil {
				wakeTimer.Stop()
			}
			return finish(WakeEnded{Heard: heard, Why: "the stream went silent"})

		case <-wakeCh:
			if wakeTimer != nil {
				wakeTimer.Stop()
			}

		case res := <-chunks:
			if wakeTimer != nil {
				wakeTimer.Stop()
			}
			if !idleTimer.Stop() {
				select {
				case <-idleTimer.C:
				default:
				}
			}
			idleTimer.Reset(WakeIdleTimeout)

			if len(res.data) > 0 {
				heard = true
				nums, pErr := parser.Feed(res.data)
				if pErr != nil {
					return finish(WakeEnded{Heard: heard, Why: pErr.Error()})
				}
				for _, n := range nums {
					waker.Heard(n)
				}
			}
			if res.err != nil {
				if errors.Is(res.err, io.EOF) {
					return finish(WakeEnded{Heard: heard, Why: "the hub closed the stream"})
				}
				return finish(WakeEnded{Heard: heard, Why: UnreachableFromError(res.err).Said})
			}
		}
	}
}

// RunWake runs the `mxtp wake` loop until ctx is canceled.
func RunWake(ctx context.Context, paths Paths, trigger WakeTrigger, out, errOut io.Writer) error {
	TuneRuntimeMemory()
	defer ReleaseIdleMemory()

	httpClient := NewNoRedirectHTTPClient(0)
	starter := &WakeRunner{
		Trigger:    trigger,
		DaemonSock: DaemonSocketPath(paths, RuntimeDir()),
	}
	var waker Waker
	var backoff WakeBackoff
	var lastSaid string
	listening := false

	appliedFn := func() uint64 {
		st, err := LoadState(paths.State)
		if err != nil || st.LastApplied == nil {
			return 0
		}
		return *st.LastApplied
	}

	for {
		if ctx.Err() != nil {
			return nil
		}
		cfg, err := LoadConfig(paths.Config)
		var line string
		var wait time.Duration
		if err != nil {
			line = fmt.Sprintf("not paired (%v); waiting to be paired", err)
			wait = WakeUnpairedWait
		} else {
			ended := ListenWake(
				ctx,
				httpClient,
				cfg.Hub,
				cfg.Token,
				appliedFn,
				&waker,
				starter,
				func() {
					if !listening {
						writeFmt(out, "Listening to %s for new updates.\n", cfg.Hub)
						listening = true
					}
					lastSaid = ""
				},
				func() {
					writeLine(out, "The hub has a newer update; started a pass.")
				},
			)
			if ended.Canceled || ctx.Err() != nil {
				return nil
			}
			if ended.Unpaired {
				line = fmt.Sprintf("%s says this login isn't paired; waiting to be paired again", cfg.Hub)
				wait = WakeUnpairedWait
			} else {
				if ended.Heard {
					backoff.Reset()
				}
				line = fmt.Sprintf("lost %s (%s); trying again", cfg.Hub, ended.Why)
				wait = backoff.Wait()
			}
		}
		if lastSaid != line {
			writeLine(errOut, line)
			lastSaid = line
			listening = false
		}
		ReleaseIdleMemory()
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

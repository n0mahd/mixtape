//go:build unix

package passkey

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

const defaultPromptTimeout = 120 * time.Second

type promptOutcome struct {
	pin *SecretPIN
	err error
}

type activePrompt struct {
	id        uint64
	req       PinPromptRequest
	responder chan promptOutcome
}

// PromptManager coordinates isolated local Tier B unlock PIN prompts with single-active-prompt
// locking, monotonic IDs (preventing stale window-close events from cancelling back-to-back
// prompts), and guaranteed PIN zeroing on any error or overwrite.
type PromptManager struct {
	nextID  atomic.Uint64
	timeout time.Duration

	mu     sync.Mutex
	active *activePrompt
}

// NewPromptManager returns a PromptManager with the standard 120-second timeout.
func NewPromptManager() *PromptManager {
	return &PromptManager{timeout: defaultPromptTimeout}
}

// NewPromptManagerWithTimeout returns a PromptManager with a custom timeout (for tests).
func NewPromptManagerWithTimeout(timeout time.Duration) *PromptManager {
	if timeout <= 0 {
		timeout = defaultPromptTimeout
	}
	return &PromptManager{timeout: timeout}
}

// IsActive reports whether a PIN prompt is currently waiting for user input.
func (pm *PromptManager) IsActive() bool {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	return pm.active != nil
}

// CurrentInfo returns the non-secret metadata of the currently active PIN prompt.
func (pm *PromptManager) CurrentInfo() (PinPromptRequest, error) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.active == nil {
		return PinPromptRequest{}, errors.New("no passkey prompt is active")
	}
	return pm.active.req, nil
}

// Begin installs a new active prompt and returns its monotonic ID and result channel.
// Rejects concurrent prompts fail-closed.
func (pm *PromptManager) Begin(req PinPromptRequest) (uint64, <-chan promptOutcome, error) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.active != nil {
		return 0, nil, ErrNotAllowed("Another passkey prompt is already open.")
	}
	id := pm.nextID.Add(1)
	ch := make(chan promptOutcome, 1)
	pm.active = &activePrompt{
		id:        id,
		req:       req,
		responder: ch,
	}
	return id, ch, nil
}

// SubmitPIN delivers pin to the currently active prompt. If validation fails or no prompt
// is active, pin is immediately zeroed before returning an error.
func (pm *PromptManager) SubmitPIN(pin *SecretPIN) error {
	if err := validatePIN(pin); err != nil {
		pin.Zero()
		return fmt.Errorf("use at least %d characters", MinPINLen)
	}
	pm.mu.Lock()
	active := pm.active
	pm.active = nil
	pm.mu.Unlock()
	if active == nil {
		pin.Zero()
		return errors.New("no passkey prompt is active")
	}
	select {
	case active.responder <- promptOutcome{pin: pin}:
		return nil
	default:
		pin.Zero()
		return errors.New("passkey prompt already resolved")
	}
}

// CancelIfID cancels the active prompt ONLY if its monotonic ID matches promptID.
// Returns true iff the matching prompt was cancelled.
func (pm *PromptManager) CancelIfID(promptID uint64, reason string) bool {
	pm.mu.Lock()
	var active *activePrompt
	if pm.active != nil && pm.active.id == promptID {
		active = pm.active
		pm.active = nil
	}
	pm.mu.Unlock()
	if active == nil {
		return false
	}
	select {
	case active.responder <- promptOutcome{err: ErrNotAllowed(reason)}:
	default:
	}
	return true
}

// CancelActive cancels any currently active prompt cleanly (failing closed).
func (pm *PromptManager) CancelActive(reason string) {
	pm.mu.Lock()
	active := pm.active
	pm.active = nil
	pm.mu.Unlock()
	if active == nil {
		return
	}
	select {
	case active.responder <- promptOutcome{err: ErrNotAllowed(reason)}:
	default:
	}
}

// Wait blocks until the prompt resolves, times out, or is cancelled.
func (pm *PromptManager) Wait(promptID uint64, ch <-chan promptOutcome) (*SecretPIN, error) {
	timer := time.NewTimer(pm.timeout)
	defer timer.Stop()
	select {
	case res := <-ch:
		if res.err != nil {
			res.pin.Zero()
			return nil, res.err
		}
		if res.pin == nil {
			return nil, ErrNotAllowed("Passkey prompt was cancelled.")
		}
		return res.pin, nil
	case <-timer.C:
		pm.CancelIfID(promptID, "Passkey unlock prompt timed out.")
		return nil, ErrNotAllowed("Passkey unlock prompt timed out.")
	}
}

// PromptLauncher opens an isolated local passkey-prompt UI window for promptID and returns
// a cleanup function that closes the window if it has not already exited.
type PromptLauncher func(promptID uint64, req PinPromptRequest) (closeWindow func(), err error)

// UIPinProvider implements PinProvider using PromptManager and an isolated UI launcher.
type UIPinProvider struct {
	Manager  *PromptManager
	Launcher PromptLauncher
}

// RequestPIN opens the isolated local PIN modal, waits up to the prompt timeout, and
// ensures the modal window is torn down immediately on completion.
func (p *UIPinProvider) RequestPIN(req PinPromptRequest) (*SecretPIN, error) {
	if p == nil || p.Manager == nil || p.Launcher == nil {
		return nil, ErrNotAllowed("Passkey PIN prompt UI is unavailable.")
	}
	id, ch, err := p.Manager.Begin(req)
	if err != nil {
		return nil, err
	}
	closeWin, err := p.Launcher(id, req)
	if err != nil {
		p.Manager.CancelIfID(id, fmt.Sprintf("Couldn't open passkey unlock window: %v", err))
		return nil, ErrNotAllowed(fmt.Sprintf("Couldn't open passkey unlock window: %v", err))
	}
	if closeWin != nil {
		defer closeWin()
	}
	return p.Manager.Wait(id, ch)
}

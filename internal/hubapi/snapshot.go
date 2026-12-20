package hubapi

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/store"
)

const (
	// SnapshotTTL is how long one read of a store slice serves requests before
	// a background refresh begins.
	SnapshotTTL = 3 * time.Second
	// SnapshotWatchInterval is how often the background store watcher polls for
	// outside filesystem edits while at least one /ui/events SSE client is connected.
	SnapshotWatchInterval = 2 * time.Second
	// SnapshotWatchIdleInterval is how often the background store watcher polls
	// when no /ui/events SSE clients are connected.
	SnapshotWatchIdleInterval = 30 * time.Second
	// MemoMaxAge caps how long a keyed Memo entry is retained even if its key matches.
	MemoMaxAge = 60 * time.Second
)

type slotEntry[T any] struct {
	generation uint64
	at         time.Time
	value      T
}

// Slot holds one cached slice of the store. Concurrent requests arriving while
// a read is in flight share that single read; saves bump the shared generation
// counter so stale reads from before a save are never served after it.
type Slot[T any] struct {
	mu      sync.RWMutex
	current *slotEntry[T]

	readMu sync.Mutex
	ttl    time.Duration
}

// NewSlot creates a Slot with the default SnapshotTTL.
func NewSlot[T any]() *Slot[T] {
	return NewSlotWithTTL[T](SnapshotTTL)
}

// NewSlotWithTTL creates a Slot with a custom TTL.
func NewSlotWithTTL[T any](ttl time.Duration) *Slot[T] {
	return &Slot[T]{ttl: ttl}
}

func (s *Slot[T]) entry() (slotEntry[T], bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.current == nil {
		var zero slotEntry[T]
		return zero, false
	}
	return *s.current, true
}

// Peek returns the most recently cached value regardless of generation or age.
func (s *Slot[T]) Peek() (T, bool) {
	e, ok := s.entry()
	if !ok {
		var zero T
		return zero, false
	}
	return e.value, true
}

func (s *Slot[T]) keep(generation uint64, value T) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current == nil || s.current.generation <= generation {
		s.current = &slotEntry[T]{
			generation: generation,
			at:         time.Now(),
			value:      value,
		}
	}
}

// Get returns the slice for the current generation, invoking read at most once
// concurrently. When an entry of the current generation is past its TTL, it is
// served immediately while a single background refresh runs.
func (s *Slot[T]) Get(generation *atomic.Uint64, read func() (T, bool)) (T, bool) {
	askedAt := generation.Load()
	if e, ok := s.entry(); ok && e.generation == askedAt {
		if time.Since(e.at) >= s.ttl {
			s.refreshBehind(generation, read)
		}
		return e.value, true
	}

	s.readMu.Lock()
	defer s.readMu.Unlock()

	if e, ok := s.entry(); ok && e.generation >= askedAt {
		return e.value, true
	}
	readAt := generation.Load()
	val, ok := read()
	if !ok {
		var zero T
		return zero, false
	}
	s.keep(readAt, val)
	return val, true
}

func (s *Slot[T]) refreshBehind(generation *atomic.Uint64, read func() (T, bool)) {
	if !s.readMu.TryLock() {
		return
	}
	go func() {
		defer s.readMu.Unlock()
		readAt := generation.Load()
		if val, ok := read(); ok {
			s.keep(readAt, val)
		}
	}()
}

// Frame holds the lightweight header information needed by pages that do not
// inspect the full catalog (Settings, Machines).
type Frame struct {
	Projects []catalog.ProjectView
	Problems int
}

// MachineFacts holds this machine's scanned harness folders without reading the
// store catalog.
type MachineFacts struct {
	Harnesses []catalog.HarnessView
}

// Snapshot holds a full read of the store, local harnesses, projects, outside
// items, and active owner flag dismissals.
type Snapshot struct {
	Catalog        *catalog.StoreCatalog
	Harnesses      []catalog.HarnessView
	Projects       []catalog.ProjectView
	Outside        store.Outside
	Delivered      bool
	DismissedFlags map[string]struct{}
}

// MemoKey identifies what a cached Memo entry depends on.
type MemoKey struct {
	Generation uint64
	Releases   store.PathKey
	HasRelease bool
	Repos      uint64
}

// Memo retains one computed answer while its MemoKey matches and it is younger
// than MemoMaxAge.
type Memo[T any] struct {
	mu    sync.Mutex
	set   bool
	key   MemoKey
	at    time.Time
	value T
}

// Get returns the cached value if key matches and the entry has not expired.
func (m *Memo[T]) Get(key MemoKey) (T, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.set && m.key == key && time.Since(m.at) < MemoMaxAge {
		return m.value, true
	}
	var zero T
	return zero, false
}

// Keep stores value under key.
func (m *Memo[T]) Keep(key MemoKey, value T) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.set = true
	m.key = key
	m.at = time.Now()
	m.value = value
}

// Slices coordinates all store read slices, the shared generation counter, the
// scanner/digest ReadCache, and the background outside-edit watcher.
type Slices struct {
	Generation atomic.Uint64
	Cache      *store.ReadCache
	Catalog    *Slot[*catalog.StoreCatalog]
	Projects   *Slot[[]catalog.ProjectView]
	Machine    *Slot[*MachineFacts]
	Full       *Slot[*Snapshot]

	watchOnce       sync.Once
	watchStop       context.CancelFunc
	watchWake       chan struct{}
	watchMu         sync.Mutex
	activeInterval  time.Duration
	idleInterval    time.Duration
	subscriberCount func() int
}

// NewSlices initializes a fresh Slices container.
func NewSlices() *Slices {
	return &Slices{
		Cache:          store.NewReadCache(),
		Catalog:        NewSlot[*catalog.StoreCatalog](),
		Projects:       NewSlot[[]catalog.ProjectView](),
		Machine:        NewSlot[*MachineFacts](),
		Full:           NewSlot[*Snapshot](),
		watchWake:      make(chan struct{}, 1),
		activeInterval: SnapshotWatchInterval,
		idleInterval:   SnapshotWatchIdleInterval,
	}
}

// SetSubscriberCount configures a callback reporting the number of live
// /ui/events SSE subscribers so Watch can back off when idle.
func (sl *Slices) SetSubscriberCount(fn func() int) {
	sl.watchMu.Lock()
	sl.subscriberCount = fn
	sl.watchMu.Unlock()
}

// SetWatchIntervals overrides the active and idle polling intervals (used by
// tests for deterministic timing).
func (sl *Slices) SetWatchIntervals(active, idle time.Duration) {
	sl.watchMu.Lock()
	if active > 0 {
		sl.activeInterval = active
	}
	if idle > 0 {
		sl.idleInterval = idle
	}
	sl.watchMu.Unlock()
}

func (sl *Slices) nextWatchInterval() time.Duration {
	sl.watchMu.Lock()
	active := sl.activeInterval
	idle := sl.idleInterval
	subFn := sl.subscriberCount
	sl.watchMu.Unlock()
	if active <= 0 {
		active = SnapshotWatchInterval
	}
	if idle <= 0 {
		idle = SnapshotWatchIdleInterval
	}
	if subFn != nil && subFn() == 0 {
		return idle
	}
	return active
}

// Invalidate bumps the generation counter without blocking so the very next
// request observes recent saves and any in-flight earlier read cannot overwrite it.
func (sl *Slices) Invalidate() uint64 {
	return sl.Generation.Add(1)
}

// WakeWatch nudges the background watcher to poll and re-evaluate its interval
// immediately (e.g. when the first /ui/events subscriber connects while idle).
func (sl *Slices) WakeWatch() {
	if sl == nil || sl.watchWake == nil {
		return
	}
	select {
	case sl.watchWake <- struct{}{}:
	default:
	}
}

// Watch starts the background store fingerprint poller once. Calling StopWatch
// terminates it cleanly. When a subscriber-count callback is wired and reports
// zero connected /ui/events clients, Watch backs off to the idle interval and
// wakes immediately when WakeWatch is called.
func (sl *Slices) Watch(sources store.Sources, extra []string) {
	sl.watchOnce.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		sl.watchStop = cancel
		extraCopy := append([]string(nil), extra...)
		wake := sl.watchWake
		go func() {
			var (
				last    uint64
				hasLast bool
			)
			timer := time.NewTimer(sl.nextWatchInterval())
			defer timer.Stop()
			for {
				fp := store.Fingerprint(sources, extraCopy)
				if hasLast && fp != last {
					sl.Invalidate()
				}
				last = fp
				hasLast = true
				timer.Reset(sl.nextWatchInterval())
				select {
				case <-ctx.Done():
					return
				case <-timer.C:
				case <-wake:
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
				}
			}
		}()
	})
}

// StopWatch stops the background watcher if it was started.
func (sl *Slices) StopWatch() {
	if sl.watchStop != nil {
		sl.watchStop()
	}
}

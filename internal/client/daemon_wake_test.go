package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDaemonSocketPermissionsPokeAndZeroGoroutineLeak(t *testing.T) {
	// Keep Unix socket path well under macOS's 104-byte sun_path limit.
	tmp, tmpErr := os.MkdirTemp("/tmp", "mt-*")
	if tmpErr != nil {
		t.Fatal(tmpErr)
	}
	t.Cleanup(func() {
		if rmErr := os.RemoveAll(tmp); rmErr != nil {
			t.Errorf("RemoveAll(%q): %v", tmp, rmErr)
		}
	})
	sockDir := filepath.Join(tmp, "mixtape")
	if err := os.MkdirAll(sockDir, 0o750); err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(sockDir, DaemonSocketName)

	ln, err := ListenDaemonSocket(sockPath)
	if err != nil {
		t.Fatalf("ListenDaemonSocket: %v", err)
	}
	dirInfo, err := os.Lstat(sockDir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("expected 0700 socket dir, got %o", dirInfo.Mode().Perm())
	}
	sockInfo, err := os.Lstat(sockPath)
	if err != nil {
		t.Fatal(err)
	}
	if sockInfo.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 socket, got %o", sockInfo.Mode().Perm())
	}

	// Second daemon on same socket must be refused.
	if _, dupErr := ListenDaemonSocket(sockPath); dupErr == nil || !strings.Contains(dupErr.Error(), "another mxtp daemon") {
		t.Fatalf("expected duplicate daemon refusal, got %v", dupErr)
	}

	// Regular file at socket path must be refused and left untouched.
	nonSock := filepath.Join(sockDir, "regular.sock")
	if err := os.WriteFile(nonSock, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenDaemonSocket(nonSock); err == nil || !strings.Contains(err.Error(), "isn't a socket") {
		t.Fatalf("expected non-socket refusal, got %v", err)
	}

	// Verify ServeDaemon tick + poke + clean shutdown without goroutine leak.
	beforeG := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var whys []DaemonWhy
	done := make(chan int, 1)
	go func() {
		code := ServeDaemon(ctx, ln, DaemonTiming{
			Tick:     2 * time.Second,
			Cooldown: 50 * time.Millisecond,
		}, func(why DaemonWhy) DaemonAfter {
			whys = append(whys, why)
			if len(whys) == 1 {
				go func() {
					time.Sleep(15 * time.Millisecond)
					if pErr := PokeDaemon(sockPath); pErr != nil {
						_ = pErr
					}
				}()
			}
			if len(whys) >= 2 {
				return DaemonAfter{Exit: true, ExitCode: 0}
			}
			return DaemonAfter{}
		})
		done <- code
	}()

	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("unexpected exit code %d", code)
		}
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("ServeDaemon timed out")
	}
	cancel()

	if len(whys) != 2 || whys[0] != DaemonWhyTick || whys[1] != DaemonWhyPoked {
		t.Fatalf("expected [Tick, Poked], got %v", whys)
	}

	// Wait briefly for goroutines to exit and verify zero leaks.
	deadline := time.Now().Add(time.Second)
	for runtime.NumGoroutine() > beforeG && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if afterG := runtime.NumGoroutine(); afterG > beforeG {
		t.Fatalf("goroutine leak in ServeDaemon: before=%d after=%d", beforeG, afterG)
	}
}

type fakeWakeStarter struct {
	starts atomic.Int32
}

func (f *fakeWakeStarter) Busy() bool { return false }
func (f *fakeWakeStarter) Start(context.Context) error {
	f.starts.Add(1)
	return nil
}

func TestWakeSSEParserBackoffAndCleanShutdown(t *testing.T) {
	// 1. SSEParser handles split chunks, CRLF/CR, ignores non-release events, rejects >4KiB lines.
	var p SSEParser
	var got []uint64
	for _, chunk := range []string{
		": keepalive\n\n",
		"event: command\ndata: {\"latest\":1}\n\n",
		"eve", "nt: release\r\ndata: {\"lat", "est\": 42}\r\n\r\n",
	} {
		nums, err := p.Feed([]byte(chunk))
		if err != nil {
			t.Fatalf("Feed failed: %v", err)
		}
		got = append(got, nums...)
	}
	if len(got) != 1 || got[0] != 42 {
		t.Fatalf("expected [42], got %v", got)
	}
	var p2 SSEParser
	if _, err := p2.Feed([]byte(strings.Repeat("x", WakeMaxLineBytes+1))); !errors.Is(err, ErrSSELineTooLong) {
		t.Fatalf("expected ErrSSELineTooLong, got %v", err)
	}

	// 2. Backoff progression 1, 2, 4, 8, 16, 32, 60, 60 and Reset().
	var b WakeBackoff
	wantSecs := []float64{1, 2, 4, 8, 16, 32, 60, 60}
	for i, w := range wantSecs {
		if d := b.Wait().Seconds(); d != w {
			t.Fatalf("step %d: got %v want %v", i, d, w)
		}
	}
	b.Reset()
	if b.Wait() != time.Second {
		t.Fatal("expected reset backoff to 1s")
	}

	// 3. Live loopback SSE server + ListenWake + clean cancel with zero goroutine leak.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/events" || r.Header.Get("Authorization") != "Bearer tok-wake" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			return
		}
		if _, wErr := fmt.Fprint(w, "event: release\ndata: {\"latest\":7}\n\n"); wErr != nil {
			_ = wErr
		}
		flusher.Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()

	beforeG := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(context.Background())
	starter := &fakeWakeStarter{}
	var waker Waker
	startedCh := make(chan struct{}, 1)

	done := make(chan WakeEnded, 1)
	go func() {
		ended := ListenWake(
			ctx,
			srv.Client(),
			srv.URL,
			NewSecretString("tok-wake"),
			func() uint64 { return 5 },
			&waker,
			starter,
			nil,
			func() {
				select {
				case startedCh <- struct{}{}:
				default:
				}
			},
		)
		done <- ended
	}()

	select {
	case <-startedCh:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("ListenWake did not trigger starter on SSE release event")
	}
	cancel()

	select {
	case ended := <-done:
		if !ended.Canceled {
			t.Fatalf("expected Canceled=true, got %+v", ended)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ListenWake did not return on context cancel")
	}

	if starter.starts.Load() != 1 {
		t.Fatalf("expected 1 start, got %d", starter.starts.Load())
	}

	deadline := time.Now().Add(time.Second)
	for runtime.NumGoroutine() > beforeG+1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if afterG := runtime.NumGoroutine(); afterG > beforeG+1 {
		t.Fatalf("goroutine leak in ListenWake: before=%d after=%d", beforeG, afterG)
	}
}

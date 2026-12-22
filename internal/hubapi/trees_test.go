package hubapi

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
)

func TestPackCacheDoesNotMemoizeTransientErrors(t *testing.T) {
	pc := NewPackCache()
	key := packKey{source: "knowledge", tree: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}

	var calls atomic.Int32
	// 1. First call returns 503 errPackBusy -> must NOT be cached.
	res, err := pc.getOrFill(key, func() (*packedResult, error) {
		calls.Add(1)
		return nil, errPackBusy
	})
	if !errors.Is(err, errPackBusy) || res != nil {
		t.Fatalf("expected errPackBusy, got (%+v, %v)", res, err)
	}

	// 2. Second call returns transient git error -> must NOT be cached.
	transient := errors.New("transient git failure")
	res, err = pc.getOrFill(key, func() (*packedResult, error) {
		calls.Add(1)
		return nil, transient
	})
	if !errors.Is(err, transient) || res != nil {
		t.Fatalf("expected transient error, got (%+v, %v)", res, err)
	}

	// 3. Third call succeeds -> cached for subsequent hits.
	wantBytes := []byte("PACK-verified-bytes")
	res, err = pc.getOrFill(key, func() (*packedResult, error) {
		calls.Add(1)
		return &packedResult{kind: packBytes, bytes: wantBytes}, nil
	})
	if err != nil || res == nil || !bytes.Equal(res.bytes, wantBytes) {
		t.Fatalf("expected success on retry, got (%+v, %v)", res, err)
	}

	// 4. Fourth call hits cache without invoking fill again.
	res, err = pc.getOrFill(key, func() (*packedResult, error) {
		calls.Add(1)
		return nil, errors.New("should not run")
	})
	if err != nil || res == nil || !bytes.Equal(res.bytes, wantBytes) {
		t.Fatalf("expected cached hit, got (%+v, %v)", res, err)
	}
	if calls.Load() != 3 {
		t.Fatalf("expected exactly 3 fill calls (2 failures + 1 cached success), got %d", calls.Load())
	}
}

func TestPackCacheConcurrentFillAndTrimRace(t *testing.T) {
	pc := NewPackCache()
	payload := bytes.Repeat([]byte("P"), 2<<20) // 2 MiB each so >8 entries trigger keptBytesCap trim

	var wg sync.WaitGroup
	for g := range 32 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 24 {
				k := packKey{
					source: "knowledge",
					tree:   fmt.Sprintf("%040x", (id+i)%20),
				}
				res, err := pc.getOrFill(k, func() (*packedResult, error) {
					if i%5 == 0 {
						return nil, errPackBusy
					}
					return &packedResult{kind: packBytes, bytes: payload}, nil
				})
				if err == nil && (res == nil || len(res.bytes) != len(payload)) {
					t.Errorf("unexpected result for %v: %+v", k, res)
				}
			}
		}(g)
	}
	wg.Wait()
}

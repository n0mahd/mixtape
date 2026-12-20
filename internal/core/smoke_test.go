package core

import (
	"sync"
	"testing"
)

func TestKeyAlgWireName(t *testing.T) {
	tests := []struct {
		alg  KeyAlg
		want string
	}{
		{KeyAlgES256, "es256"},
		{KeyAlgEdDSA, "eddsa"},
		{KeyAlgEd25519MLDSA87, "ed25519+ml-dsa-87"},
	}
	for _, tc := range tests {
		if got := tc.alg.WireName(); got != tc.want {
			t.Fatalf("KeyAlg(%d).WireName() = %q, want %q", tc.alg, got, tc.want)
		}
	}
}

func TestSignerSummary(t *testing.T) {
	if got := SignerSummary(OwnerPasskeySigner{KeyID: "pk-1"}); got != "owner:pk-1" {
		t.Fatalf("SignerSummary(owner) = %q, want %q", got, "owner:pk-1")
	}
	if got := SignerSummary(DelegatedKeySigner{Algorithm: KeyAlgEd25519MLDSA87}); got != "delegated:ed25519+ml-dsa-87" {
		t.Fatalf("SignerSummary(delegated) = %q, want %q", got, "delegated:ed25519+ml-dsa-87")
	}
}

func TestOptionalLabel(t *testing.T) {
	if got := OptionalLabel(nil, "default"); got != "default" {
		t.Fatalf("OptionalLabel(nil) = %q, want %q", got, "default")
	}
	empty := ""
	if got := OptionalLabel(&empty, "default"); got != "default" {
		t.Fatalf("OptionalLabel(empty) = %q, want %q", got, "default")
	}
	val := "custom"
	if got := OptionalLabel(&val, "default"); got != "custom" {
		t.Fatalf("OptionalLabel(custom) = %q, want %q", got, "custom")
	}
}

func TestConcurrentReadRaceSafe(t *testing.T) {
	const workers = 8
	signers := []ReleaseSigner{
		OwnerPasskeySigner{KeyID: "pk-1"},
		DelegatedKeySigner{Algorithm: KeyAlgEd25519MLDSA87},
	}

	var (
		mu      sync.Mutex
		results = make([]string, 0, workers*len(signers))
		wg      sync.WaitGroup
	)

	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := make([]string, 0, len(signers))
			for _, s := range signers {
				local = append(local, SignerSummary(s))
			}
			mu.Lock()
			results = append(results, local...)
			mu.Unlock()
		}()
	}
	wg.Wait()

	if len(results) != workers*len(signers) {
		t.Fatalf("got %d results, want %d", len(results), workers*len(signers))
	}
}

//go:build unix

package cookies

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchPolicyUsesVQueryParamFor304Caching(t *testing.T) {
	var seenRawQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/cookies/policy" {
			http.NotFound(w, r)
			return
		}
		seenRawQuery = r.URL.RawQuery
		if r.URL.Query().Get("v") == "7" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.WriteHeader(http.StatusOK)
		if _, wErr := w.Write([]byte(`{"enabled":true,"role":"sink","policy":{"version":7,"mode":"allowlist","rules":[]}}`)); wErr != nil {
			t.Errorf("write policy response: %v", wErr)
		}
	}))
	defer srv.Close()

	tr := &HTTPHubTransport{Client: srv.Client()}

	// First fetch with nil version returns policy v=7.
	pol, changed, err := tr.FetchPolicy(context.Background(), srv.URL, "tok", nil)
	if err != nil || !changed || pol == nil || pol.Policy.Version != 7 {
		t.Fatalf("initial FetchPolicy: pol=%+v changed=%v err=%v", pol, changed, err)
	}
	if seenRawQuery != "" {
		t.Fatalf("initial FetchPolicy query = %q, want empty", seenRawQuery)
	}

	// Second fetch with known version 7 MUST send ?v=7 (not ?since=7) and handle 304 Not Modified.
	v := uint64(7)
	pol, changed, err = tr.FetchPolicy(context.Background(), srv.URL, "tok", &v)
	if err != nil || changed || pol != nil {
		t.Fatalf("cached FetchPolicy: pol=%+v changed=%v err=%v", pol, changed, err)
	}
	if seenRawQuery != "v=7" {
		t.Fatalf("cached FetchPolicy query = %q, want %q", seenRawQuery, "v=7")
	}
}

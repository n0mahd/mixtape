//go:build unix

package app

import (
	"errors"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
)

func TestValidateFirstRunSetupURL(t *testing.T) {
	validTok := strings.Repeat("a1b2c3d4", 8) // 64 hex chars

	validCases := []struct {
		origin string
		path   string
		want   string
	}{
		{
			origin: "http://localhost:7443",
			path:   "/setup/" + validTok,
			want:   "http://localhost:7443/setup/" + validTok,
		},
		{
			origin: "https://hub.example.ts.net:7443",
			path:   "/setup/" + strings.ToUpper(validTok),
			want:   "https://hub.example.ts.net:7443/setup/" + strings.ToUpper(validTok),
		},
		{
			origin: "https://hub.example.com:443",
			path:   "/setup/" + validTok,
			want:   "https://hub.example.com/setup/" + validTok,
		},
	}
	for _, tc := range validCases {
		got, err := ValidateFirstRunSetupURL(tc.origin, tc.path)
		if err != nil {
			t.Errorf("ValidateFirstRunSetupURL(%q, %q) unexpected error: %v", tc.origin, tc.path, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ValidateFirstRunSetupURL(%q, %q) = %q, want %q", tc.origin, tc.path, got, tc.want)
		}
	}

	invalidCases := []struct {
		name   string
		origin string
		path   string
	}{
		{"remote_http_rejected", "http://evil.example:7443", "/setup/" + validTok},
		{"javascript_origin", "javascript:alert(1)", "/setup/" + validTok},
		{"file_origin", "file:///etc/passwd", "/setup/" + validTok},
		{"userinfo_origin", "https://user:pass@hub.example.com", "/setup/" + validTok},
		{"origin_with_path", "https://hub.example.com/extra", "/setup/" + validTok},
		{"empty_token", "http://localhost:7443", "/setup/"},
		{"short_token", "http://localhost:7443", "/setup/deadbeef"},
		{"63_hex", "http://localhost:7443", "/setup/" + validTok[:63]},
		{"65_hex", "http://localhost:7443", "/setup/" + validTok + "a"},
		{"non_hex_token", "http://localhost:7443", "/setup/" + strings.Repeat("z", 64)},
		{"query_injection", "http://localhost:7443", "/setup/" + validTok + "?next=https://evil.example"},
		{"fragment_injection", "http://localhost:7443", "/setup/" + validTok + "#frag"},
		{"extra_path_segment", "http://localhost:7443", "/setup/" + validTok + "/extra"},
		{"wrong_prefix", "http://localhost:7443", "/signin/" + validTok},
		{"dot_traversal", "http://localhost:7443", "/../setup/" + validTok},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateFirstRunSetupURL(tc.origin, tc.path)
			if err == nil {
				t.Fatalf("ValidateFirstRunSetupURL(%q, %q) = %q, want error", tc.origin, tc.path, got)
			}
			if !errors.Is(err, policy.ErrSecurity) {
				t.Fatalf("ValidateFirstRunSetupURL(%q, %q) error = %v, want wrapped policy.ErrSecurity", tc.origin, tc.path, err)
			}
		})
	}
}

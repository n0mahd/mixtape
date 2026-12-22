package kernel

import (
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestSlugValidationAndJSON(t *testing.T) {
	for _, ok := range []string{"a", "skill", "code-review", "mcp-2", strings.Repeat("x", 64)} {
		if _, err := NewSlug(ok); err != nil {
			t.Errorf("NewSlug(%q) unexpected error: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "..", ".hidden", "a/b", `a\b`, "Skill", "a_b",
		"-a", "a-", "a--b", "a b", "é", strings.Repeat("x", 65),
	} {
		if _, err := NewSlug(bad); err == nil {
			t.Errorf("NewSlug(%q) expected error", bad)
		}
	}

	var good Slug
	if err := json.Unmarshal([]byte(`"good-name"`), &good); err != nil || good != "good-name" {
		t.Fatalf("json.Unmarshal valid slug: got (%q, %v)", good, err)
	}
	var bad Slug
	if err := json.Unmarshal([]byte(`"../etc"`), &bad); err == nil {
		t.Fatalf("json.Unmarshal invalid slug expected error")
	}
}

func TestTreeHashAndCommitID(t *testing.T) {
	sha1 := "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	sha256 := strings.Repeat("a", 64)
	if _, err := NewTreeHash(sha1); err != nil {
		t.Fatalf("NewTreeHash(sha1): %v", err)
	}
	if _, err := NewTreeHash(sha256); err != nil {
		t.Fatalf("NewTreeHash(sha256): %v", err)
	}
	if _, err := NewCommitID(sha1); err != nil {
		t.Fatalf("NewCommitID(sha1): %v", err)
	}
	if _, err := NewCommitID(sha256); err != nil {
		t.Fatalf("NewCommitID(sha256): %v", err)
	}
	for _, bad := range []string{
		"",
		"4B825DC642CB6EB9A060E54BF8D69288FBEE4904",
		"4b825dc",
		strings.Repeat("g", 40),
		strings.Repeat("a", 41),
	} {
		if _, err := NewTreeHash(bad); err == nil {
			t.Errorf("NewTreeHash(%q) expected error", bad)
		}
		if _, err := NewCommitID(bad); err == nil {
			t.Errorf("NewCommitID(%q) expected error", bad)
		}
	}
}

func TestHarnessKindRoundTripAndHosts(t *testing.T) {
	all := AllHarnesses()
	if len(all) != 14 {
		t.Fatalf("len(AllHarnesses) = %d, want 14", len(all))
	}
	for _, h := range all {
		parsed, err := ParseHarnessKind(h.ID())
		if err != nil || parsed != h {
			t.Fatalf("ParseHarnessKind(%q) = (%v, %v), want %v", h.ID(), parsed, err, h)
		}
		raw, err := json.Marshal(h)
		if err != nil {
			t.Fatalf("json.Marshal(%v): %v", h, err)
		}
		want := fmt.Sprintf("%q", h.ID())
		if string(raw) != want {
			t.Fatalf("json.Marshal(%v) = %s, want %s", h, raw, want)
		}
		var back HarnessKind
		if err := json.Unmarshal(raw, &back); err != nil || back != h {
			t.Fatalf("json.Unmarshal(%s) = (%v, %v), want %v", raw, back, err, h)
		}
	}
	if _, err := ParseHarnessKind("vim"); err == nil {
		t.Fatal("ParseHarnessKind(vim) expected error")
	}
	for _, retired := range []string{"gemini", "gemini-cli"} {
		if _, err := ParseHarnessKind(retired); err == nil {
			t.Fatalf("ParseHarnessKind(%q) expected error", retired)
		}
		if !IsRetiredHarness(retired) {
			t.Fatalf("IsRetiredHarness(%q) = false, want true", retired)
		}
	}
	if IsRetiredHarness("vim") || IsRetiredHarness("antigravity") {
		t.Fatal("IsRetiredHarness matched active/unknown harness")
	}
	agents := AgentHarnesses()
	if len(agents) != 11 {
		t.Fatalf("len(AgentHarnesses) = %d, want 11", len(agents))
	}
	for _, host := range []HarnessKind{HarnessT3, HarnessHerdr, HarnessClaudeDesktop} {
		if !host.IsHost() {
			t.Errorf("%v.IsHost() = false, want true", host)
		}
	}
}

func TestScopeJSON(t *testing.T) {
	slug, err := NewSlug("mixtape")
	if err != nil {
		t.Fatal(err)
	}
	proj := ProjectScope(slug)
	b, err := json.Marshal(proj)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"scope":"project","project":"mixtape"}` {
		t.Fatalf("project scope json = %s", b)
	}
	var back Scope
	if err = json.Unmarshal(b, &back); err != nil || back != proj {
		t.Fatalf("unmarshal project scope: (%+v, %v)", back, err)
	}

	g, err := json.Marshal(GlobalScope())
	if err != nil {
		t.Fatal(err)
	}
	if string(g) != `{"scope":"global"}` {
		t.Fatalf("global scope json = %s", g)
	}
	var backGlobal Scope
	if err = json.Unmarshal(g, &backGlobal); err != nil || backGlobal != GlobalScope() {
		t.Fatalf("unmarshal global scope: (%+v, %v)", backGlobal, err)
	}
}

func TestIDsTargetsAndSourceID(t *testing.T) {
	if _, err := NewRelPath("skills/tidy/SKILL.md"); err != nil {
		t.Fatalf("valid RelPath rejected: %v", err)
	}
	for _, bad := range []string{"", "/abs", "a//b", "a/../b", `a\b`, "a\x00b"} {
		if _, err := NewRelPath(bad); err == nil {
			t.Errorf("NewRelPath(%q) expected error", bad)
		}
	}
	if _, err := NewMachineID("workstation-1"); err != nil {
		t.Fatalf("valid MachineID rejected: %v", err)
	}
	for _, bad := range []string{"", "-flag", ".hidden", "a..b", "has space"} {
		if _, err := NewMachineID(bad); err == nil {
			t.Errorf("NewMachineID(%q) expected error", bad)
		}
	}
	if _, err := NewClientID("client_01-abc"); err != nil {
		t.Fatalf("valid ClientID rejected: %v", err)
	}
	for _, bad := range []string{"", "a/b", "a.b", strings.Repeat("a", 33)} {
		if _, err := NewClientID(bad); err == nil {
			t.Errorf("NewClientID(%q) expected error", bad)
		}
	}

	for _, target := range AllTargets() {
		parsed, err := ParseTarget(target.String())
		if err != nil || parsed != target {
			t.Fatalf("ParseTarget(%q) = (%v, %v)", target, parsed, err)
		}
	}
	if _, err := ParseTarget("windows-x86_64"); err == nil {
		t.Fatal("expected error for unknown target")
	}

	shop, err := NewSlug("shop")
	if err != nil {
		t.Fatal(err)
	}
	p := ProjectSourceID(shop)
	pb, err := json.Marshal(p)
	if err != nil || string(pb) != `{"kind":"project","name":"shop"}` {
		t.Fatalf("ProjectSourceID json = (%s, %v)", pb, err)
	}
	kb, err := json.Marshal(KnowledgeSourceID())
	if err != nil || string(kb) != `{"kind":"knowledge"}` {
		t.Fatalf("KnowledgeSourceID json = (%s, %v)", kb, err)
	}
	for _, sid := range []SourceID{KnowledgeSourceID(), PublicSkillsSourceID(), p} {
		got, ok := ParseSourceIDKey(sid.Key())
		if !ok || got != sid {
			t.Fatalf("ParseSourceIDKey(%q) = (%+v, %v), want %+v", sid.Key(), got, ok, sid)
		}
		switch v := sid.Variant().(type) {
		case KnowledgeSource:
			if sid.Kind != SourceKindKnowledge {
				t.Fatalf("unexpected variant %T", v)
			}
		case PublicSkillsSource:
			if sid.Kind != SourceKindPublicSkills {
				t.Fatalf("unexpected variant %T", v)
			}
		case ProjectSource:
			if v.Name != shop {
				t.Fatalf("unexpected project slug %q", v.Name)
			}
		}
	}
	if _, ok := ParseSourceIDKey("project-"); ok {
		t.Fatal("expected project- to fail")
	}
	if _, ok := ParseSourceIDKey("../knowledge"); ok {
		t.Fatal("expected ../knowledge to fail")
	}
}

func TestVersionSemVer2(t *testing.T) {
	if got := ResolveVersion("", "0.1.0"); got != "0.1.0" {
		t.Fatalf("ResolveVersion empty = %q", got)
	}
	if got := ResolveVersion("   ", "0.1.0"); got != "0.1.0" {
		t.Fatalf("ResolveVersion spaces = %q", got)
	}
	if got := ResolveVersion("v", "0.1.0"); got != "0.1.0" {
		t.Fatalf("ResolveVersion v = %q", got)
	}
	if got := ResolveVersion("v0.1.4", "0.1.0"); got != "0.1.4" {
		t.Fatalf("ResolveVersion v0.1.4 = %q", got)
	}
	if got := ResolveVersion(" V0.2.0-rc.1 ", "0.1.0"); got != "0.2.0-rc.1" {
		t.Fatalf("ResolveVersion V0.2.0-rc.1 = %q", got)
	}

	newerCases := [][2]string{
		{"0.1.3", "0.1.4"},
		{"v0.1.3", "v0.1.4"},
		{"0.1.9", "0.1.10"},
		{"0.1.4-rc.1", "0.1.4-rc.2"},
		{"0.1.4-rc.2", "0.1.4-rc.10"},
		{"0.1.4-rc.1", "0.1.4"},
		{"0.1.4-alpha", "0.1.4-alpha.1"},
		{"0.1.4-1", "0.1.4-alpha"},
	}
	for _, tc := range newerCases {
		if !IsNewer(tc[0], tc[1]) {
			t.Errorf("IsNewer(%q, %q) = false, want true", tc[0], tc[1])
		}
	}

	notNewerCases := [][2]string{
		{"0.1.4", "0.1.4"},
		{"v0.1.4", "0.1.4+build.7"},
		{"0.1.4", "0.1.3"},
		{"0.1.10", "0.1.9"},
		{"0.1.4", "0.1.4-rc.1"},
		{"0.1.3", "latest"},
		{"0.1.3", "0.1"},
		{"0.1.3", "0.1.4.1"},
		{"0.1.3", "vv0.1.4"},
		{"0.1.3", "0.1.4 "},
		{"0.1.3", "0.1.4-"},
		{"0.1.3", "0.1.4+"},
		{"0.1.3", "0.1.4-rc..1"},
		{"bad", "0.1.4"},
	}
	for _, tc := range notNewerCases {
		if IsNewer(tc[0], tc[1]) {
			t.Errorf("IsNewer(%q, %q) = true, want false", tc[0], tc[1])
		}
	}

	v, ok := ParseVersion("v1.2.3-rc.1+abc")
	if !ok || v.String() != "1.2.3-rc.1" {
		t.Fatalf("ParseVersion(v1.2.3-rc.1+abc) = (%v, %v)", v, ok)
	}
	if got := NormalizeVersionDisplay(" v0.1.5 "); got != "0.1.5" {
		t.Fatalf("NormalizeVersionDisplay = %q", got)
	}
	if got := NormalizeVersionDisplay("V0.1.5"); got != "0.1.5" {
		t.Fatalf("NormalizeVersionDisplay V = %q", got)
	}

	// Leading-zero rejection per SemVer 2.0.
	for _, bad := range []string{
		"01.2.3", "1.02.3", "1.2.03", "00.0.0", "v01.2.3",
		"1.0.0-01", "1.0.0-00", "1.0.0-rc.01", "1.0.0-alpha.007",
	} {
		if _, ok := ParseVersion(bad); ok {
			t.Errorf("ParseVersion(%q) should reject leading zero", bad)
		}
	}

	validLeadingZeroCases := []struct {
		raw  string
		want Version
	}{
		{"0.0.0", Version{0, 0, 0, ""}},
		{"1.0.0-0", Version{1, 0, 0, "0"}},
		{"1.0.0-rc.0", Version{1, 0, 0, "rc.0"}},
		{"1.0.0-01a", Version{1, 0, 0, "01a"}},
		{"1.0.0+001", Version{1, 0, 0, ""}},
	}
	for _, tc := range validLeadingZeroCases {
		got, ok := ParseVersion(tc.raw)
		if !ok || got != tc.want {
			t.Errorf("ParseVersion(%q) = (%+v, %v), want (%+v, true)", tc.raw, got, ok, tc.want)
		}
	}
	a, _ := ParseVersion("1.0.0-1")
	b, _ := ParseVersion("1.0.0-01a")
	if a == b || a.Compare(b) >= 0 {
		t.Fatalf("expected 1.0.0-1 < 1.0.0-01a, got cmp=%d", a.Compare(b))
	}
}

func TestHexAndTimeAndWrappers(t *testing.T) {
	bytes := [32]byte{
		0x00, 0x01, 0x0f, 0x10, 0xab, 0xcd, 0xef, 0xff, 0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc,
		0xde, 0xf0, 0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0xfe, 0xdc, 0xba, 0x98,
		0x76, 0x54, 0x32, 0x10,
	}
	encoded := HexEncode(bytes[:])
	if len(encoded) != 64 || !IsHex(encoded, 64) || !IsASCIIHex(encoded, 64) {
		t.Fatalf("bad encoded hex: %q", encoded)
	}
	if decoded, ok := HexDecode32(encoded); !ok || decoded != bytes {
		t.Fatalf("HexDecode32 lower mismatch")
	}
	upper := strings.ToUpper(encoded)
	if decoded, ok := HexDecode32(upper); !ok || decoded != bytes {
		t.Fatalf("HexDecode32 upper mismatch")
	}
	if IsHex(upper, 64) || !IsASCIIHex(upper, 64) {
		t.Fatal("case sensitivity mismatch")
	}
	for _, bad := range []string{"", strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("a", 62) + "zz"} {
		if _, ok := HexDecode32(bad); ok {
			t.Errorf("HexDecode32(%q) should fail", bad)
		}
	}

	if y, m, d := CivilFromDays(0); y != 1970 || m != 1 || d != 1 {
		t.Fatalf("CivilFromDays(0) = (%d,%d,%d)", y, m, d)
	}
	if y, m, d := CivilFromDays(-1); y != 1969 || m != 12 || d != 31 {
		t.Fatalf("CivilFromDays(-1) = (%d,%d,%d)", y, m, d)
	}
	if y, m, d := CivilFromDays(11016); y != 2000 || m != 2 || d != 29 {
		t.Fatalf("CivilFromDays(11016) = (%d,%d,%d)", y, m, d)
	}
	if y, m, d := CivilFromDays(19782); y != 2024 || m != 2 || d != 29 {
		t.Fatalf("CivilFromDays(19782) = (%d,%d,%d)", y, m, d)
	}
	if got := FormatUTCDate(0); got != "1970-01-01" {
		t.Fatalf("FormatUTCDate(0) = %q", got)
	}
	if got := FormatUTCMillis(0); got != "1970-01-01T00:00:00.000Z" {
		t.Fatalf("FormatUTCMillis(0) = %q", got)
	}
	if got := FormatUTCSecsMillis(1735689599, 999); got != "2024-12-31T23:59:59.999Z" {
		t.Fatalf("FormatUTCSecsMillis = %q", got)
	}
	if got := FormatUTCMillis(1709210096*time.Second + 789*time.Millisecond); got != "2024-02-29T12:34:56.789Z" {
		t.Fatalf("FormatUTCMillis leap = %q", got)
	}

	u := NewUntrusted(Markdown("<script>alert(1)</script>"))
	if fmt.Sprint(u) != "Untrusted(..)" || u.Raw().AsStr() != "<script>alert(1)</script>" {
		t.Fatalf("Untrusted mismatch: %q", fmt.Sprint(u))
	}

	sec := NewSecretString("test-key-not-real-0001")
	if fmt.Sprint(sec) != "[REDACTED]" || sec.Len() != 22 || sec.Expose() != "test-key-not-real-0001" {
		t.Fatalf("SecretString behavior mismatch")
	}
	if _, err := json.Marshal(sec); !errors.Is(err, ErrSecretMarshal) {
		t.Fatalf("SecretString MarshalJSON err = %v, want ErrSecretMarshal", err)
	}
	sec.Clear()
	if sec.Len() != 0 || sec.Expose() != "" {
		t.Fatalf("SecretString Clear failed")
	}
}

func TestSecretValueAndPointerRedactionAndMarshalRefusal(t *testing.T) {
	// Compile-time interface checks for both value and pointer types.
	var (
		_ fmt.Stringer           = SecretBytes{}
		_ fmt.GoStringer         = SecretBytes{}
		_ json.Marshaler         = SecretBytes{}
		_ encoding.TextMarshaler = SecretBytes{}
		_ fmt.Stringer           = (*SecretBytes)(nil)
		_ fmt.GoStringer         = (*SecretBytes)(nil)
		_ json.Marshaler         = (*SecretBytes)(nil)
		_ encoding.TextMarshaler = (*SecretBytes)(nil)

		_ fmt.Stringer           = SecretString{}
		_ fmt.GoStringer         = SecretString{}
		_ json.Marshaler         = SecretString{}
		_ encoding.TextMarshaler = SecretString{}
		_ fmt.Stringer           = (*SecretString)(nil)
		_ fmt.GoStringer         = (*SecretString)(nil)
		_ json.Marshaler         = (*SecretString)(nil)
		_ encoding.TextMarshaler = (*SecretString)(nil)
	)

	const rawText = "super-sensitive-token-value"
	sb := NewSecretBytes([]byte(rawText))
	ss := NewSecretString(rawText)

	// Pointer and by-value fmt formatting must never leak raw bytes or string.
	for _, tc := range []struct {
		name string
		got  string
		want string
	}{
		{
			name: "SecretBytes pointer",
			got:  fmt.Sprintf("%v %+v %#v", sb, sb, sb),
			want: "[REDACTED] [REDACTED] SecretBytes([REDACTED])",
		},
		{
			name: "SecretBytes value",
			got:  fmt.Sprintf("%v %+v %#v", *sb, *sb, *sb),
			want: "[REDACTED] [REDACTED] SecretBytes([REDACTED])",
		},
		{
			name: "SecretString pointer",
			got:  fmt.Sprintf("%v %+v %#v", ss, ss, ss),
			want: "[REDACTED] [REDACTED] SecretString([REDACTED])",
		},
		{
			name: "SecretString value",
			got:  fmt.Sprintf("%v %+v %#v", *ss, *ss, *ss),
			want: "[REDACTED] [REDACTED] SecretString([REDACTED])",
		},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, tc.got, tc.want)
		}
		if strings.Contains(tc.got, rawText) {
			t.Errorf("%s leaked secret: %q", tc.name, tc.got)
		}
	}

	// json.Marshal and MarshalText must refuse both pointer and by-value receivers.
	if _, err := json.Marshal(sb); !errors.Is(err, ErrSecretMarshal) {
		t.Errorf("json.Marshal(sb) = %v, want ErrSecretMarshal", err)
	}
	if _, err := json.Marshal(*sb); !errors.Is(err, ErrSecretMarshal) {
		t.Errorf("json.Marshal(*sb) = %v, want ErrSecretMarshal", err)
	}
	if _, err := sb.MarshalText(); !errors.Is(err, ErrSecretMarshal) {
		t.Errorf("sb.MarshalText() = %v, want ErrSecretMarshal", err)
	}
	if _, err := (*sb).MarshalText(); !errors.Is(err, ErrSecretMarshal) {
		t.Errorf("(*sb).MarshalText() = %v, want ErrSecretMarshal", err)
	}

	if _, err := json.Marshal(ss); !errors.Is(err, ErrSecretMarshal) {
		t.Errorf("json.Marshal(ss) = %v, want ErrSecretMarshal", err)
	}
	if _, err := json.Marshal(*ss); !errors.Is(err, ErrSecretMarshal) {
		t.Errorf("json.Marshal(*ss) = %v, want ErrSecretMarshal", err)
	}
	if _, err := ss.MarshalText(); !errors.Is(err, ErrSecretMarshal) {
		t.Errorf("ss.MarshalText() = %v, want ErrSecretMarshal", err)
	}
	if _, err := (*ss).MarshalText(); !errors.Is(err, ErrSecretMarshal) {
		t.Errorf("(*ss).MarshalText() = %v, want ErrSecretMarshal", err)
	}

	// Typed-nil pointers must format cleanly without panicking.
	var nilSB *SecretBytes
	var nilSS *SecretString
	gotNilSB := fmt.Sprintf("%v %+v %#v", nilSB, nilSB, nilSB)
	if gotNilSB != "<nil> <nil> <nil>" {
		t.Errorf("typed-nil *SecretBytes fmt = %q, want %q", gotNilSB, "<nil> <nil> <nil>")
	}
	gotNilSS := fmt.Sprintf("%v %+v %#v", nilSS, nilSS, nilSS)
	if gotNilSS != "<nil> <nil> <nil>" {
		t.Errorf("typed-nil *SecretString fmt = %q, want %q", gotNilSS, "<nil> <nil> <nil>")
	}
	if nilSB.Len() != 0 || nilSB.Expose() != nil {
		t.Errorf("typed-nil *SecretBytes Len/Expose mismatch")
	}
	if nilSS.Len() != 0 || nilSS.Expose() != "" {
		t.Errorf("typed-nil *SecretString Len/Expose mismatch")
	}
	nilSB.Clear()
	nilSS.Clear()
}

func TestNewSecretStringBytesDefensiveCopyAndWipe(t *testing.T) {
	src := []byte("byte-only-secret-0123456789")
	ss := NewSecretStringBytes(src)

	// Mutating the caller slice must not affect SecretString.
	for i := range src {
		src[i] = 'X'
	}
	if got := ss.Expose(); got != "byte-only-secret-0123456789" {
		t.Fatalf("NewSecretStringBytes did not defensively copy: got %q", got)
	}
	if ss.Len() != len("byte-only-secret-0123456789") {
		t.Fatalf("Len() = %d, want %d", ss.Len(), len("byte-only-secret-0123456789"))
	}
	if fmt.Sprint(ss) != "[REDACTED]" || fmt.Sprintf("%#v", ss) != "SecretString([REDACTED])" {
		t.Fatalf("unexpected fmt output: %v / %#v", ss, ss)
	}
	if _, err := json.Marshal(ss); !errors.Is(err, ErrSecretMarshal) {
		t.Fatalf("MarshalJSON err = %v, want ErrSecretMarshal", err)
	}
	if _, err := ss.MarshalText(); !errors.Is(err, ErrSecretMarshal) {
		t.Fatalf("MarshalText err = %v, want ErrSecretMarshal", err)
	}

	backing := ss.buf
	ss.Clear()
	if ss.Len() != 0 || ss.Expose() != "" {
		t.Fatalf("Clear did not reset SecretString")
	}
	for i, b := range backing {
		if b != 0 {
			t.Fatalf("Clear did not zero backing byte at index %d: got %d", i, b)
		}
	}
}

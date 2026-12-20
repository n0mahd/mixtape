package secret

import "testing"

func TestNeedlesFoundInEitherCaseAndNowhereElse(t *testing.T) {
	n := NewNeedles("hook", "bearer ", "pw")
	cases := []struct {
		hay   string
		found bool
	}{
		{"a WebHook here", true},
		{"BEARER x", true},
		{"bearer", false},
		{"DB_PW", true},
		{"p w", false},
		{"hoo", false},
		{"ünïcödé hoök", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := n.InText(tc.hay); got != tc.found {
			t.Errorf("InText(%q) = %v, want %v", tc.hay, got, tc.found)
		}
	}
}

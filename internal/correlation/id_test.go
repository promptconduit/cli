package correlation

import (
	"regexp"
	"testing"
)

func TestNewSpanID_Format(t *testing.T) {
	id := NewSpanID()
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(id) {
		t.Fatalf("span id %q is not 16 lowercase hex chars", id)
	}
}

func TestNewTraceID_Uniqueness(t *testing.T) {
	const n = 100000
	seen := make(map[string]struct{}, n)
	for i := 0; i < n; i++ {
		id := NewTraceID()
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate trace id at iteration %d: %s", i, id)
		}
		seen[id] = struct{}{}
	}
}

func TestNewSpanID_Uniqueness(t *testing.T) {
	const n = 100000
	seen := make(map[string]struct{}, n)
	for i := 0; i < n; i++ {
		id := NewSpanID()
		if _, dup := seen[id]; dup {
			t.Fatalf("duplicate span id at iteration %d: %s", i, id)
		}
		seen[id] = struct{}{}
	}
}

func TestIsValidTraceID(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"4bf92f3577b34da6a3ce929d0e0e4736", true},
		{"00000000000000000000000000000000", false},  // all-zero
		{"4BF92F3577B34DA6A3CE929D0E0E4736", false},  // uppercase
		{"4bf92f3577b34da6a3ce929d0e0e473", false},   // 31 chars
		{"4bf92f3577b34da6a3ce929d0e0e47366", false}, // 33 chars
		{"zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz", false},  // non-hex
		{"", false},
	}
	for _, tc := range cases {
		got := IsValidTraceID(tc.in)
		if got != tc.want {
			t.Errorf("IsValidTraceID(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

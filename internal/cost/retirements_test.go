package cost

import (
	"testing"
	"time"
)

func TestRetirementsForModelIDs(t *testing.T) {
	for model, want := range map[string]int{
		"claude-opus-4-1":                         2,
		"claude-opus-4.1":                         2,
		"claude-4.1-opus-thinking":                2,
		"anthropic.claude-opus-4-1-20250805-v1:0": 1,
		"claude-opus-4-1@20250805":                1,
		"claude-opus-4-10":                        0,
		"claude-opus-4":                           0,
		"claude-opus-4-8":                         0,
		"":                                        0,
	} {
		if got := len(RetirementsFor([]string{model}, time.Now())); got != want {
			t.Errorf("%q: %d entries, want %d", model, got, want)
		}
	}
}

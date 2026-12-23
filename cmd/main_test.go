package cmd

import (
	"os"
	"testing"
)

// TestMain keeps every test offline: the memory search model "downloads"
// from an address nothing listens on, so a search falls back to keyword
// ranking unless a test serves a model itself.
func TestMain(m *testing.M) {
	embedModelSpec.BaseURL = "http://127.0.0.1:1"
	// A developer's own Pi folders must not leak into tests.
	_ = os.Unsetenv("PI_CODING_AGENT_DIR")
	_ = os.Unsetenv("PI_CODING_AGENT_SESSION_DIR")
	os.Exit(m.Run())
}

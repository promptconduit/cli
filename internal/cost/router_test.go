package cost

import (
	"strings"
	"testing"
)

func TestCursorRouterIsUnpricedOnPurpose(t *testing.T) {
	table, err := LoadBundledPriceTable()
	if err != nil {
		t.Fatal(err)
	}
	if key, _, ok := table.resolve(CursorRouterModel); ok {
		t.Errorf("%s resolved to %q; a router has no single rate", CursorRouterModel, key)
	}
	if note := RouterNote("gpt-5", CursorRouterModel); !strings.Contains(note, "Cursor Router") {
		t.Errorf("note = %q", note)
	}
	if note := RouterNote("gpt-5"); note != "" {
		t.Errorf("note without a router = %q", note)
	}
}

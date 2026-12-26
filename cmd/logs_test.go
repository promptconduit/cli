package cmd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadLogFromStartsOverWhenTheFileShrinks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli.log")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("one\ntwo\n")
	got, offset := readLogFrom(path, 4)
	if got != "two\n" || offset != 8 {
		t.Fatalf("got %q at %d", got, offset)
	}
	write("new\n") // cleared, then written again
	if got, offset = readLogFrom(path, offset); got != "new\n" || offset != 4 {
		t.Errorf("after the file shrank: got %q at %d", got, offset)
	}
}

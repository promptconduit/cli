package cmd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadAppendedStartsOverWhenTheFileShrinks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli.log")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func(offset int64) (got string, next int64) {
		next = readAppended(path, offset, func(line string) { got += line })
		return got, next
	}
	write("one\ntwo\n")
	got, offset := read(4)
	if got != "two\n" || offset != 8 {
		t.Fatalf("got %q at %d", got, offset)
	}
	write("new\n") // cleared, then written again
	if got, offset = read(offset); got != "new\n" || offset != 4 {
		t.Errorf("after the file shrank: got %q at %d", got, offset)
	}
}

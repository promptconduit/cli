package campaign

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	c, ok := Parse("havoptic/house-promptconduit-test-feed\n")
	if !ok || c.Source != "havoptic" || c.Campaign != "house-promptconduit-test-feed" {
		t.Fatalf("Parse = %+v, %v", c, ok)
	}
	for _, bad := range []string{"", "nocampaign", "/x", "x/", "Havoptic/x", "a/b/c", "a/$(id)", "a/b c"} {
		if _, ok := Parse(bad); ok {
			t.Errorf("Parse(%q) accepted", bad)
		}
	}
}

func TestLoad(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	t.Setenv(EnvVar, "")

	if _, ok := Load(dir, now); ok {
		t.Fatal("no file, no env: want no campaign")
	}

	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, []byte("havoptic/feed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, ok := Load(dir, now); !ok || c.Campaign != "feed" {
		t.Fatalf("saved file: got %+v, %v", c, ok)
	}
	if _, ok := Load(dir, now.Add(MaxAge+time.Hour)); ok {
		t.Fatal("expired file: want no campaign")
	}

	t.Setenv(EnvVar, "reddit/spring")
	if c, ok := Load(dir, now); !ok || c.Source != "reddit" {
		t.Fatalf("env wins: got %+v, %v", c, ok)
	}
	t.Setenv(EnvVar, "not valid")
	if _, ok := Load(dir, now); ok {
		t.Fatal("invalid env: want no campaign (and no fallback)")
	}
}

func TestAddToURL(t *testing.T) {
	c := Campaign{Source: "havoptic", Campaign: "house-promptconduit-test-feed"}
	got := c.AddToURL("https://app.promptconduit.dev/device?code=ABCD-EFGH")
	want := "https://app.promptconduit.dev/device?code=ABCD-EFGH&utm_campaign=house-promptconduit-test-feed&utm_source=havoptic"
	if got != want {
		t.Fatalf("AddToURL = %q, want %q", got, want)
	}

	raw := "https://app.promptconduit.dev/device?code=ABCD-EFGH"
	if got := (Campaign{}).AddToURL(raw); got != raw {
		t.Fatalf("no campaign must leave the URL as is, got %q", got)
	}
	tagged := raw + "&utm_campaign=other"
	if got := c.AddToURL(tagged); got != tagged {
		t.Fatalf("an existing campaign wins, got %q", got)
	}
	if (Campaign{}).Params() != nil {
		t.Fatal("no campaign: Params must be nil")
	}
}

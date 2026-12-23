package cost

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testdata/pi holds sessions recorded with Pi 1.11.0 against a mock provider,
// and stats.json, the totals Pi itself reported for them (/session). original
// has tool calls, a tool that spends, three models, an aborted reply, a
// compaction and an abandoned branch; fork and clone were made from it.
func piFixtures(t *testing.T) (map[string]PiSession, []PiSession) {
	t.Helper()
	all := ReadPiSessions([]string{"testdata/pi"}, time.Time{}, piTable(t))
	names := map[string]string{}
	for name, s := range piStats(t) {
		names[s.SessionID] = name
	}
	byName := map[string]PiSession{}
	for _, s := range all {
		byName[names[s.ID]] = s
	}
	if len(all) != 3 || len(byName) != 3 {
		t.Fatalf("read %d sessions, want the 3 recorded ones", len(all))
	}
	return byName, all
}

type piStat struct {
	SessionID string `json:"sessionId"`
	Tokens    struct{ Input, Output, CacheRead, CacheWrite, Total int64 }
	Cost      float64
}

func piStats(t *testing.T) map[string]piStat {
	t.Helper()
	data, err := os.ReadFile("testdata/pi/stats.json")
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]piStat
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func piTable(t *testing.T) *PriceTable {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // the built-in rates only
	t.Setenv("XDG_CONFIG_HOME", "")
	table, err := LoadPriceTable()
	if err != nil {
		t.Fatal(err)
	}
	return table
}

func TestPiTotalsMatchPisOwn(t *testing.T) {
	sessions, _ := piFixtures(t)
	for name, want := range piStats(t) {
		got := sessions[name].Summary()
		tot := got.Totals
		if tot.Input != want.Tokens.Input || tot.Output != want.Tokens.Output ||
			tot.CacheRead != want.Tokens.CacheRead || tot.CacheWrite != want.Tokens.CacheWrite ||
			tot.Input+tot.Output+tot.CacheRead+tot.CacheWrite != want.Tokens.Total {
			t.Errorf("%s: tokens %+v, Pi says %+v", name, tot, want.Tokens)
		}
		if math.Abs(tot.CostTotal-want.Cost) > 1e-9 {
			t.Errorf("%s: cost %.9f, Pi says %.9f", name, tot.CostTotal, want.Cost)
			for _, m := range got.ByModel {
				t.Logf("  %+v", m)
			}
		}
	}
}

func TestPiForkAndCloneAddOnlyNewUsage(t *testing.T) {
	byName, all := piFixtures(t)
	total := func(ss []PiSession) (n int64) {
		for _, s := range ss {
			tot := s.Summary().Totals
			n += tot.Input + tot.Output + tot.CacheRead + tot.CacheWrite
		}
		return n
	}
	original := byName["original"]
	owned := map[string]bool{}
	for _, r := range original.Requests {
		owned[r.ID] = true
	}
	var fresh int64
	copied := 0
	for _, s := range all {
		if s.ID == original.ID {
			continue
		}
		for _, r := range s.Requests {
			if owned[r.ID] {
				copied++
				continue
			}
			owned[r.ID] = true
			fresh += r.Tokens.Input + r.Tokens.Output + r.Tokens.CacheRead + r.Tokens.CacheWrite
		}
	}
	if copied == 0 || fresh == 0 {
		t.Fatalf("fixtures must hold copied (%d) and new (%d) usage", copied, fresh)
	}
	got := total(DedupePiSessions(all))
	if want := total([]PiSession{original}) + fresh; got != want {
		t.Errorf("deduped total %d, want original + new usage = %d", got, want)
	}
	if got >= total(all) {
		t.Error("dedupe removed nothing")
	}
	// With the original gone, the fork is the only record of what it copied.
	alone := []PiSession{byName["fork"]}
	if total(DedupePiSessions(alone)) != total(alone) {
		t.Error("a fork lost usage although its parent is gone")
	}
}

func TestPiRequestPricing(t *testing.T) {
	table := piTable(t)
	price := func(model, usage string) PiRequest {
		t.Helper()
		var e piEntry
		line := `{"type":"message","id":"a1","timestamp":"2026-12-01T00:00:00.000Z","message":{"role":"assistant","model":"` + model + `","usage":` + usage + `}}`
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		r, ok := e.request("s", table)
		if !ok {
			t.Fatal("no request")
		}
		return r
	}
	const million = `{"input":1000000,"output":0,"cacheRead":0,"cacheWrite":0,"cost":{"input":9,"total":9%s}}`
	ours := func(s string) string { return strings.Replace(million, "%s", s, 1) }

	if r := price("claude-opus-5-5", ours(`,"totalFromProvider":true`)); !r.ModelPriced || r.Cost.Total != 9 {
		t.Errorf("provider-reported cost not used: %+v", r)
	}
	if r := price("claude-opus-5-5", ours("")); !r.ModelPriced || r.Cost.Total == 9 || r.Cost.Total == 0 {
		t.Errorf("known model not priced from our table: %+v", r)
	}
	if r := price("claude-opus-99-local", ours("")); !r.ModelPriced || r.Cost.Total != 9 {
		t.Errorf("unknown model should keep Pi's cost: %+v", r)
	}
	if r := price("claude-opus-99-local", `{"input":1000000,"cost":{"total":0}}`); r.ModelPriced || r.Cost.Total != 0 {
		t.Errorf("unknown free model borrowed a rate: %+v", r)
	}
}

func TestPiReaderToleratesOtherAndPartialFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("other.jsonl", `{"type":"message","usage":{}}`+"\n")
	write("empty.jsonl", "")
	write("t_abc.jsonl", `{"type":"session","id":"abc","timestamp":"2026-12-01T00:00:00.000Z","cwd":"/w"}
not json "usage"
{"type":"message","id":"e","timestamp":"2026-12-01T00:00:01.000Z","message":{"role":"assistant","model":"m","stopReason":"error","usage":{"input":0}}}
{"type":"message","id":"f","timestamp":"2026-12-01T00:00:02.000Z","message":{"role":"assistant","model":"m","stopReason":"aborted","usage":{"input":0}}}
{"type":"message","id":"g","timestamp":"2026-12-01T00:00:03.000Z","message":{"role":"assistant","model":"m","usage":{"input":5,"output":1}}}
{"type":"message","id":"h","message":{"role":"assistant","usage":{"inp`)
	got := ReadPiSessions([]string{dir}, time.Time{}, piTable(t))
	if len(got) != 1 || got[0].ID != "abc" {
		t.Fatalf("sessions = %+v", got)
	}
	s := got[0].Summary()
	if s.Requests != 1 || s.MissingUsageRequests != 1 || s.Totals.Input != 5 {
		t.Errorf("summary = %+v", s)
	}
	if n := len(ReadPiSessions([]string{dir}, time.Now().Add(time.Hour), piTable(t))); n != 0 {
		t.Errorf("files older than the window were read: %d", n)
	}
}

func TestPiSessionDirs(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	mk := func(p string) string {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		real, _ := filepath.EvalSymlinks(p)
		return real
	}
	set := func(p, body string) {
		mk(filepath.Dir(p))
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PI_CODING_AGENT_DIR", "~/custom")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "~/env")
	set(filepath.Join(home, "custom", "settings.json"), `{"sessionDir":"~/user"}`)
	set(filepath.Join(cwd, ".pi", "settings.json"), `{"sessionDir":"local"}`)
	want := []string{
		mk(filepath.Join(home, "custom", "sessions")), mk(filepath.Join(home, "env")),
		mk(filepath.Join(home, "user")), mk(filepath.Join(cwd, "local")),
	}
	got := PiSessionDirs(home, cwd)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("dirs = %v, want %v", got, want)
	}
}

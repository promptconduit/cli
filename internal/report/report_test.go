package report

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/promptconduit/cli/internal/cost"
)

func names(rows []Row) string {
	var n []string
	for _, r := range rows {
		n = append(n, r.Name)
	}
	return strings.Join(n, ",")
}

func TestBuild(t *testing.T) {
	now := time.Date(2026, 12, 29, 1, 0, 0, 0, time.FixedZone("UTC-5", -5*3600))
	req := func(day int, session, model, cwd string, usd float64, priced bool) cost.ScannedRequest {
		return cost.ScannedRequest{
			// 03:00 UTC is still the previous day at UTC-5.
			Time: time.Date(2026, 12, day, 3, 0, 0, 0, time.UTC), SessionID: session, Model: model, Cwd: cwd,
			USD: usd, Priced: priced, Tokens: cost.Tokens{Input: 1000},
		}
	}
	reqs := []cost.ScannedRequest{
		req(28, "s1", "opus", "/w/a", 1200, true),
		req(28, "s1", "haiku", "/w/a/sub", 34.5, true),
		req(29, "s2", "mystery", "/w/b", 0, false),
		req(30, "s3", "opus", "/w/b", 9, true), // after now
	}
	reqs[1].PricedAs = "haiku-old"
	rep := Build(cost.Scan{Requests: reqs, Unreadable: 2}, Options{Now: now, Days: 7, Timeline: true, Repos: func(dirs []string) map[string]string {
		m := map[string]string{}
		for _, d := range dirs {
			m[d] = "acme/" + strings.Split(d, "/")[2]
		}
		return m
	}})
	if rep.From != "2026-12-23" || rep.To != "2026-12-29" || rep.Sessions != 2 || rep.Requests != 3 || rep.USD != 1234.5 || rep.Unpriced != 1 || rep.Unreadable != 2 {
		t.Fatalf("totals = %+v", rep)
	}
	for got, want := range map[string]string{
		names(rep.ByDay):   "2026-12-28,2026-12-27",
		names(rep.ByModel): "opus,haiku,mystery",
		names(rep.ByRepo):  "acme/a,acme/b",
	} {
		if got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
	if rep.FallbackModels["haiku"] != "haiku-old" {
		t.Errorf("fallbacks = %v", rep.FallbackModels)
	}
	if len(rep.strip) != 7 || rep.strip[4].USD != 1234.5 || rep.strip[4].Bins[22*6] != 1234.5 || rep.strip[0].Requests != 0 {
		t.Errorf("strip = %+v", rep.strip)
	}
}

func TestSpansSplitOnQuietTime(t *testing.T) {
	line := newTimeline(time.UTC)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, m := range []int{0, 5, 9, 60, 61} {
		line.add(cost.ScannedRequest{SessionID: "s1", Time: at.Add(time.Duration(m) * time.Minute), USD: 1}, "a")
	}
	line.add(cost.ScannedRequest{SessionID: "s2", Time: at.Add(7 * time.Minute), USD: 1}, "b")
	d := line.days(at.Add(time.Hour*2), 1, map[string]string{"s1": "first"})[0]
	if d.Peak != 2 || d.Sessions != 2 || len(d.Repos) != 2 || d.Repos[0].Name != "a" {
		t.Fatalf("day = %+v", d)
	}
	s := d.Repos[0].Spans
	if len(s) != 2 || s[0].Start != 540 || s[0].End != 549 || s[0].Requests != 3 || s[1].Start != 600 || s[0].Title != "first" {
		t.Errorf("spans = %+v", s)
	}
}

func TestFormats(t *testing.T) {
	for v, want := range map[float64]string{0: "0.00", 999.999: "1,000.00", 1234567.8: "1,234,567.80", 12.3: "12.30"} {
		if got := Dollars(v); got != want {
			t.Errorf("Dollars(%v) = %q, want %q", v, got, want)
		}
	}
	for v, want := range map[int64]string{12: "12", 63_400: "63K", 999_700: "1.0M", 2_100_000_000: "2.1B"} {
		if got := Tokens(v); got != want {
			t.Errorf("Tokens(%v) = %q, want %q", v, got, want)
		}
	}
}

// The sample is a month of an invented team's work, written as transcripts and
// read back through the real scanner. Set REPORT_SAMPLE_OUT to a path to save
// its page, which is the sample on promptconduit.dev.
func TestSampleReport(t *testing.T) {
	rep := sampleReport(t, false, "")
	ids := map[string]bool{}
	last := math.Inf(1)
	for _, f := range rep.Findings {
		ids[f.ID] = true
		if f.USD > last || f.USD <= 0 || f.USD > rep.USD || f.Why == "" || f.Fix == "" {
			t.Errorf("finding out of order or incomplete: %+v", f)
		}
		last = f.USD
	}
	for _, id := range []string{"idle_rebuilds", "session_starts", "dear_subagents"} {
		if !ids[id] {
			t.Errorf("missing finding %s in %v", id, ids)
		}
	}
	var kinds, days, prompts float64
	for _, k := range rep.ByKind {
		kinds += k.USD
	}
	for _, d := range rep.strip {
		days += d.USD
	}
	for _, p := range rep.TopPrompts {
		prompts += p.USD
	}
	if math.Abs(kinds-rep.USD) > .01 || math.Abs(days-rep.USD) > .01 || prompts > rep.USD || prompts <= 0 {
		t.Errorf("total %.2f, by kind %.2f, by day %.2f, top prompts %.2f", rep.USD, kinds, days, prompts)
	}
	if len(rep.BySubagent) == 0 || len(rep.BySkill) == 0 || len(rep.ByEffort) == 0 || rep.CacheSaved <= 0 {
		t.Errorf("breakdowns = %+v %+v %+v, saved %f", rep.BySubagent, rep.BySkill, rep.ByEffort, rep.CacheSaved)
	}

	if out := os.Getenv("REPORT_SAMPLE_OUT"); out != "" {
		b, err := page(rep, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(out, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPageIsSelfContainedAndSafe(t *testing.T) {
	b, err := Page(sampleReport(t, false, hostilePrompt))
	if err != nil {
		t.Fatal(err)
	}
	html := string(b)
	for _, bad := range []string{fontSlot, dataSlot, "ghp_0123456789", "</script><b>", "<script src", "@import", "fetch(", "innerHTML"} {
		if strings.Contains(html, bad) {
			t.Errorf("page contains %q", bad)
		}
	}
	// Links a person can follow are fine; anything the page would load isn't.
	if m := regexp.MustCompile(`(?:src|url)\s*[=(]\s*["']?(?:https?:)?//[^"')]*`).FindString(html); m != "" {
		t.Errorf("page loads %s", m)
	}
	if strings.Count(html, "@font-face{") != 4 {
		t.Errorf("the page lost its fonts")
	}
	if !strings.Contains(html, "Deploy with") {
		t.Error("the prompt that held a token is missing")
	}

	hidden := sampleReport(t, true, hostilePrompt)
	b, err = Page(hidden)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "Deploy with") || strings.Contains(string(b), samplePrompts[0]) {
		t.Error("--no-prompts left a prompt in the page")
	}
	if len(hidden.TopPrompts) == 0 || hidden.TopPrompts[0].USD <= 0 {
		t.Error("--no-prompts must keep the amounts")
	}
}

func TestNothingStandsOutInSmallUse(t *testing.T) {
	rep := Build(cost.Scan{}, Options{Now: time.Now(), Days: 7, Timeline: true, Repos: func([]string) map[string]string { return nil }})
	if rep.Findings == nil || len(rep.Findings) != 0 || len(rep.strip) != 7 {
		t.Errorf("empty report = %+v", rep)
	}
	if _, err := Page(rep); err != nil {
		t.Error(err)
	}
}

var samplePrompts = []string{
	"Move the checkout form to the new payments API and keep the old one behind a flag",
	"The nightly import fails on files with a byte order mark. Find out why and fix it",
	"Write tests for the discount rules, including the edge cases in the spec",
	"Review this branch for bugs before I open the pull request",
	"Why is the orders page slow for stores with many products?",
	"Add dark mode to the settings screen",
	"Upgrade the router to the next major version",
	"The flaky test in the search suite is back. Make it stop for good",
	"Add a CSV export to the reports page",
	"Look for unused code in the API and remove what is safe to remove",
	"Update the docs for the new webhook signatures",
}

// sampleJobs are the large ones, each asked once.
var sampleJobs = []string{
	"Split the billing module out of the monolith. Plan it first, then do it in steps",
	"Go through every screen of the app and fix what a screen reader can't use",
	"Move the product search to the new index, with a way back if it's slower",
	"Audit the public API for endpoints that skip the permission check",
	"Translate the storefront to French and German, and check that nothing overflows",
	"Replace the date library everywhere and prove that no displayed date changed",
	"Find out why checkout takes four seconds on a phone and make it take one",
	"Write the missing end-to-end tests for orders, refunds and exchanges",
}

const hostilePrompt = "Deploy with ghp_0123456789abcdefghijABCDEFGHIJ012345 </script><b>and tell me when it is live"

func sampleReport(t *testing.T, hide bool, opening string) Report {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	loc := time.FixedZone("UTC-5", -5*3600)
	now := time.Date(2026, 12, 18, 18, 40, 0, 0, loc)
	writeSample(t, home, now, opening)
	table, err := cost.LoadBundledPriceTable()
	if err != nil {
		t.Fatal(err)
	}
	scan, err := cost.ScanTranscripts(table, Start(now, 30))
	if err != nil || scan.Unreadable != 0 {
		t.Fatalf("%v, %d unreadable", err, scan.Unreadable)
	}
	return Build(scan, Options{
		Now: now, Days: 30, Table: table, Home: home, HidePrompts: hide, Timeline: true,
		Repos: func(dirs []string) map[string]string {
			m := map[string]string{}
			for _, d := range dirs {
				m[d] = "acme/" + filepath.Base(d)
			}
			return m
		},
	})
}

// writeSample writes the invented transcripts. opening, when set, replaces
// what the last day's first session asks. The seed is fixed, so the
// sample only changes when this function or the rates do.
func writeSample(t *testing.T, home string, now time.Time, opening string) {
	t.Helper()
	rnd := rand.New(rand.NewSource(11))
	const opus, sonnet = "claude-opus-5-6", "claude-sonnet-5-6"
	repos := []string{"storefront", "storefront", "storefront", "api", "api", "search", "mobile-app", "docs"}
	seq, job := 0, 0
	next := func(prefix string) string { seq++; return fmt.Sprintf("%s%05d", prefix, seq) }
	save := func(rel string, b *strings.Builder) {
		p := filepath.Join(home, ".claude", "projects", "-work", rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	line := func(b *strings.Builder, v map[string]any) {
		j, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(append(j, '\n'))
	}

	// thread is one conversation with its own prompt cache.
	type thread struct {
		b            *strings.Builder
		session, cwd string
		model        string
		ctx          int
		at           time.Time
		ttl          time.Duration
		skill, agent string
		lastUse      time.Time
	}
	prompt := func(th *thread, id, text string) {
		line(th.b, map[string]any{"type": "user", "uuid": next("u"), "promptId": id, "sessionId": th.session, "cwd": th.cwd,
			"timestamp": th.at.UTC().Format(time.RFC3339), "origin": map[string]string{"kind": "human"}, "message": map[string]any{"content": text}})
	}
	step := func(th *thread, grow, out int) {
		read, write := th.ctx, grow
		if th.lastUse.IsZero() || th.at.Sub(th.lastUse) > th.ttl {
			read, write = 0, th.ctx+grow
		}
		th.ctx += grow
		th.lastUse = th.at
		tier := map[string]int{"ephemeral_1h_input_tokens": write}
		if th.ttl < time.Hour {
			tier = map[string]int{"ephemeral_5m_input_tokens": write}
		}
		v := map[string]any{"type": "assistant", "requestId": next("r"), "sessionId": th.session, "cwd": th.cwd, "effort": "medium",
			"timestamp": th.at.UTC().Format(time.RFC3339), "message": map[string]any{"model": th.model, "usage": map[string]any{
				"input_tokens": 4, "output_tokens": out, "cache_read_input_tokens": read, "cache_creation_input_tokens": write, "cache_creation": tier}}}
		if th.skill != "" {
			v["attributionSkill"] = th.skill
		}
		if th.agent != "" {
			v["attributionAgent"] = th.agent
			v["isSidechain"] = true
		}
		line(th.b, v)
	}

	for d := 29; d >= 0; d-- {
		day := Start(now, 1).AddDate(0, 0, -d)
		sessions := 2 + rnd.Intn(4)
		if wd := day.Weekday(); wd == time.Saturday || wd == time.Sunday {
			sessions = rnd.Intn(2)
		}
		for i := 0; i < sessions; i++ {
			th := &thread{b: &strings.Builder{}, session: fmt.Sprintf("5a3b1e00-0000-4000-8000-%012d", d*10+i), cwd: "/work/" + repos[rnd.Intn(len(repos))],
				model: opus, ctx: 42_000 + rnd.Intn(14_000), ttl: time.Hour, at: day.Add(8*time.Hour + time.Duration(rnd.Intn(8*60))*time.Minute)}
			if rnd.Intn(4) == 0 {
				th.model = sonnet
			}
			for n := 1 + rnd.Intn(5); n > 0; n-- {
				id, text := next("p"), samplePrompts[rnd.Intn(len(samplePrompts))]
				if d == 0 && i == 0 && opening != "" {
					text = opening
				}
				big := job < len(sampleJobs) && rnd.Intn(14) == 0
				if big {
					text = sampleJobs[job]
					job++
				}
				th.skill = ""
				if strings.HasPrefix(text, "Review") {
					th.skill = "code-review"
				}
				prompt(th, id, text)
				for s := 5 + rnd.Intn(28); s > 0; s-- {
					th.at = th.at.Add(time.Duration(15+rnd.Intn(70)) * time.Second)
					if th.at.After(now) {
						break
					}
					step(th, 900+rnd.Intn(4200), 250+rnd.Intn(1500))
				}
				if agents := rnd.Intn(3); big || agents == 2 {
					if big {
						agents = 4 + rnd.Intn(9)
					}
					for a := 0; a < agents; a++ {
						kind := []string{"Explore", "general-purpose", "general-purpose"}[rnd.Intn(3)]
						sub := &thread{b: &strings.Builder{}, session: th.session, cwd: th.cwd, model: th.model, ctx: 18_000, ttl: 5 * time.Minute,
							at: th.at.Add(time.Duration(a*20) * time.Second), agent: kind}
						prompt(sub, id, "Work on your part")
						for s := 10 + rnd.Intn(35); s > 0 && sub.at.Before(now); s-- {
							step(sub, 1200+rnd.Intn(3800), 200+rnd.Intn(900))
							sub.at = sub.at.Add(time.Duration(8+rnd.Intn(40)) * time.Second)
						}
						save(th.session+"/subagents/"+next("agent-")+".jsonl", sub.b)
					}
				}
				// Some breaks are longer than the cache lasts.
				pause := time.Duration(2+rnd.Intn(25)) * time.Minute
				if rnd.Intn(4) == 0 {
					pause = time.Duration(65+rnd.Intn(110)) * time.Minute
				}
				if th.at = th.at.Add(pause); th.at.After(now) || th.at.After(day.Add(21*time.Hour)) {
					break
				}
			}
			save(th.session+".jsonl", th.b)
		}
	}
}

// Package report turns the requests and prompts read from Claude Code's own
// transcripts into a cost report: totals, breakdowns, what stands out, and a
// self-contained page to look at. Everything happens on this machine.
package report

import (
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/promptconduit/cli/internal/cost"
	"github.com/promptconduit/cli/internal/share"
)

// Row is one line of a breakdown.
type Row struct {
	Name     string  `json:"name"`
	USD      float64 `json:"usd"`
	Requests int     `json:"requests"`
	Tokens   int64   `json:"tokens"`
	// Unpriced counts requests on models missing from the rate table: their
	// tokens count, their cost doesn't.
	Unpriced int `json:"unpriced_requests"`
}

// Kind is one kind of token, and what it cost.
type Kind struct {
	Name   string  `json:"name"`
	USD    float64 `json:"usd"`
	Tokens int64   `json:"tokens"`
}

// Rebuilds counts how often context that was already cached was paid for again.
type Rebuilds struct {
	Count   int            `json:"count"`
	USD     float64        `json:"usd"`
	ByCause []RebuildCause `json:"by_cause"`
}

// RebuildCause is the rebuilds with one cause: idle, model_switch or changed.
type RebuildCause struct {
	Cause        string  `json:"cause"`
	Count        int     `json:"count"`
	USD          float64 `json:"usd"`
	MedianTokens int64   `json:"median_tokens"`

	tokens []int64
	ttls   map[time.Duration]int
}

// Prompt is one prompt and everything it set off, subagents included.
type Prompt struct {
	Time     time.Time `json:"time"`
	Session  string    `json:"session_id"`
	Repo     string    `json:"repo"`
	Text     string    `json:"text,omitempty"`
	Model    string    `json:"model"`
	USD      float64   `json:"usd"`
	Requests int       `json:"requests"`
	// SubagentRequests and SubagentUSD are the part its subagents did.
	SubagentRequests int     `json:"subagent_requests"`
	SubagentUSD      float64 `json:"subagent_usd"`
	// PeakContext is the largest context one of its requests carried.
	PeakContext int64   `json:"peak_context_tokens"`
	RebuildUSD  float64 `json:"cache_rebuild_usd"`
	Unpriced    int     `json:"unpriced_requests"`
	// Minutes is the time from its first request to its last.
	Minutes float64 `json:"minutes"`

	id       string
	last     time.Time
	modelUSD map[string]float64
}

// Report is what one machine's Claude Code usage cost over a window.
type Report struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Days     int    `json:"window_days"`
	Sessions int    `json:"sessions"`
	Row
	ByDay   []Row `json:"by_day"`
	ByModel []Row `json:"by_model"`
	ByRepo  []Row `json:"by_repo"`
	// BySubagent, BySkill and ByEffort cover the requests that have one.
	BySubagent []Row `json:"by_subagent"`
	BySkill    []Row `json:"by_skill"`
	ByEffort   []Row `json:"by_effort"`

	ByKind []Kind `json:"by_token_kind"`
	// CacheSaved is what the cache reads would have cost more as fresh input.
	CacheSaved float64  `json:"cache_saved_usd"`
	Rebuilds   Rebuilds `json:"cache_rebuilds"`

	Findings   []Finding `json:"findings"`
	TopPrompts []Prompt  `json:"top_prompts"`
	// FallbackModels maps each model priced at another model's rates to it.
	FallbackModels map[string]string `json:"fallback_models,omitempty"`
	// Unreadable counts transcripts that couldn't be read to the end.
	Unreadable int `json:"unreadable_transcripts"`

	strip         []day // the page's timeline
	promptsHidden bool
}

// Options say how to build a Report.
type Options struct {
	Now  time.Time
	Days int
	// Repos names the repo of each working directory.
	Repos func(dirs []string) map[string]string
	// HidePrompts leaves out everything a person typed.
	HidePrompts bool
	// Home is the home directory to mask in prompts.
	Home  string
	Table *cost.PriceTable
	// Timeline also builds what only the page shows.
	Timeline bool
}

const (
	topPrompts = 25
	promptMax  = 600 // characters of a prompt the report keeps
	titleMax   = 90  // characters of a session's first prompt on the timeline
)

// Start is local midnight of the first of `days` days ending today.
func Start(now time.Time, days int) time.Time {
	y, m, d := now.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, now.Location()).AddDate(0, 0, -(days - 1))
}

func tokenTotal(t cost.Tokens) int64 { return t.Input + t.Output + t.CacheRead + t.CacheWrite }

func (r *Row) add(q cost.ScannedRequest) {
	r.Requests++
	r.Tokens += tokenTotal(q.Tokens)
	if q.Priced {
		r.USD += q.USD
	} else {
		r.Unpriced++
	}
}

// group collects rows by name.
type group map[string]*Row

func (g group) add(name string, q cost.ScannedRequest) {
	if name == "" {
		return
	}
	if g[name] == nil {
		g[name] = &Row{Name: name}
	}
	g[name].add(q)
}

func (g group) rows(less func(a, b Row) bool) []Row {
	out := make([]Row, 0, len(g))
	for _, r := range g {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return less(out[i], out[j]) })
	return out
}

func bySpend(a, b Row) bool {
	if a.USD != b.USD {
		return a.USD > b.USD
	}
	if a.Tokens != b.Tokens {
		return a.Tokens > b.Tokens
	}
	return a.Name < b.Name
}

// Build groups what a scan read by local day, model, repo, subagent, skill and
// prompt, and works out what stands out.
func Build(scan cost.Scan, o Options) Report {
	loc := o.Now.Location()
	rep := Report{
		From: Start(o.Now, o.Days).Format("2006-01-02"),
		To:   o.Now.Format("2006-01-02"),
		Days: o.Days, FallbackModels: map[string]string{}, Unreadable: scan.Unreadable, promptsHidden: o.HidePrompts,
	}
	rep.Name = "total"
	var dirs []string
	known := map[string]bool{}
	dir := func(d string) {
		if !known[d] {
			known[d] = true
			dirs = append(dirs, d)
		}
	}
	for _, q := range scan.Requests {
		dir(q.Cwd)
		if p, ok := scan.Prompts[q.Prompt]; ok {
			dir(p.Cwd)
		}
	}
	repos := o.Repos(dirs)
	byDay, byModel, byRepo := group{}, group{}, group{}
	byAgent, bySkill, byEffort := group{}, group{}, group{}
	sessions := map[string]bool{}
	prompts := map[string]*Prompt{}
	kinds := [4]Kind{{Name: "cache writes"}, {Name: "cache reads"}, {Name: "output"}, {Name: "fresh input"}}
	causes := map[string]*RebuildCause{}
	facts := facts{table: o.Table}
	line := newTimeline(loc)

	for _, q := range scan.Requests {
		if q.Time.After(o.Now) {
			continue
		}
		repo, model := repos[q.Cwd], q.Model
		if model == "" {
			model = "unknown"
		}
		rep.add(q)
		sessions[q.SessionID] = true
		byDay.add(q.Time.In(loc).Format("2006-01-02"), q)
		byModel.add(model, q)
		byRepo.add(repo, q)
		bySkill.add(q.Skill, q)
		byEffort.add(q.Effort, q)
		if q.Subagent {
			byAgent.add(q.Agent, q)
		}
		if q.PricedAs != "" {
			rep.FallbackModels[model] = q.PricedAs
		}
		for i, k := range []struct {
			usd    float64
			tokens int64
		}{
			{q.Cost.CacheWrite, q.Tokens.CacheWrite}, {q.Cost.CacheRead, q.Tokens.CacheRead},
			{q.Cost.Output, q.Tokens.Output}, {q.Cost.Input, q.Tokens.Input},
		} {
			kinds[i].Tokens += k.tokens
			if q.Priced {
				kinds[i].USD += k.usd
			}
		}
		if b := q.Rebuild; b != nil {
			c := causes[b.Cause]
			if c == nil {
				c = &RebuildCause{Cause: b.Cause, ttls: map[time.Duration]int{}}
				causes[b.Cause] = c
			}
			c.Count++
			c.USD += b.USD
			c.tokens = append(c.tokens, b.Tokens)
			c.ttls[b.TTL]++
			rep.Rebuilds.Count++
			rep.Rebuilds.USD += b.USD
		}
		facts.add(q)
		line.add(q, repo)

		src, ok := scan.Prompts[q.Prompt]
		if !ok {
			continue
		}
		p := prompts[q.Prompt]
		if p == nil {
			p = &Prompt{id: q.Prompt, Time: src.Time, Session: src.SessionID, Repo: repos[src.Cwd], last: q.Time, modelUSD: map[string]float64{}}
			prompts[q.Prompt] = p
		}
		p.Requests++
		p.USD += q.USD
		p.modelUSD[model] += q.USD
		if !q.Priced {
			p.Unpriced++
		}
		if q.Subagent {
			p.SubagentRequests++
			p.SubagentUSD += q.USD
		}
		if b := q.Rebuild; b != nil {
			p.RebuildUSD += b.USD
		}
		p.PeakContext = max(p.PeakContext, q.Context())
		if q.Time.After(p.last) {
			p.last = q.Time
		}
	}

	rep.Sessions = len(sessions)
	rep.ByDay = byDay.rows(func(a, b Row) bool { return a.Name > b.Name })
	rep.ByModel, rep.ByRepo = byModel.rows(bySpend), byRepo.rows(bySpend)
	rep.BySubagent, rep.BySkill, rep.ByEffort = byAgent.rows(bySpend), bySkill.rows(bySpend), byEffort.rows(bySpend)
	rep.ByKind = kinds[:]
	sort.SliceStable(rep.ByKind, func(i, j int) bool { return rep.ByKind[i].USD > rep.ByKind[j].USD })
	rep.CacheSaved = facts.cacheSaved
	rep.Rebuilds.ByCause = []RebuildCause{}
	for _, c := range causes {
		c.MedianTokens = median(c.tokens)
		rep.Rebuilds.ByCause = append(rep.Rebuilds.ByCause, *c)
	}
	sort.Slice(rep.Rebuilds.ByCause, func(i, j int) bool {
		a, b := rep.Rebuilds.ByCause[i], rep.Rebuilds.ByCause[j]
		if a.USD != b.USD {
			return a.USD > b.USD
		}
		return a.Cause < b.Cause
	})

	text := func(string, int) string { return "" }
	if !o.HidePrompts {
		text = func(id string, n int) string {
			// A Redactor counts what it masks, so it isn't shared between goroutines.
			return preview(share.NewRedactor(o.Home, nil, nil), scan.Prompts[id].Text, n)
		}
	}
	rep.TopPrompts = topOf(prompts)
	for i := range rep.TopPrompts {
		p := &rep.TopPrompts[i]
		p.Text = text(p.id, promptMax)
		p.Minutes = float64(int(p.last.Sub(p.Time).Minutes()*10)) / 10
		best := -1.0
		for m, usd := range p.modelUSD {
			if usd > best || (usd == best && m < p.Model) {
				best, p.Model = usd, m
			}
		}
	}
	rep.Findings = facts.findings(rep, loc)

	if o.Timeline {
		rep.strip = line.days(o.Now, o.Days, titles(scan.Prompts, sessions, text))
	}
	return rep
}

// titles gives each session the start of its first prompt. Masking is the slow
// part, so several run at once.
func titles(prompts map[string]cost.ScannedPrompt, sessions map[string]bool, text func(id string, n int) string) map[string]string {
	first := map[string]cost.ScannedPrompt{}
	for _, p := range prompts {
		if !sessions[p.SessionID] {
			continue
		}
		if f, ok := first[p.SessionID]; !ok || p.Time.Before(f.Time) || (p.Time.Equal(f.Time) && p.ID < f.ID) {
			first[p.SessionID] = p
		}
	}
	out := make(map[string]string, len(first))
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, min(runtime.NumCPU(), 8))
	for session, p := range first {
		wg.Add(1)
		slots <- struct{}{}
		go func(session, id string) {
			defer func() { <-slots; wg.Done() }()
			t := text(id, titleMax)
			mu.Lock()
			out[session] = t
			mu.Unlock()
		}(session, p.ID)
	}
	wg.Wait()
	return out
}

func topOf(m map[string]*Prompt) []Prompt {
	out := make([]Prompt, 0, len(m))
	for _, p := range m {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].USD != out[j].USD {
			return out[i].USD > out[j].USD
		}
		return out[i].id < out[j].id
	})
	return out[:min(len(out), topPrompts)]
}

var reTag = regexp.MustCompile(`</?[a-z][a-z_-]*(?:\s[^<>]*)?>`)

// preview is the start of a prompt as it was typed, on one line, with secrets
// and personal paths masked. It is masked before it is cut, so half a secret
// can't slip through.
func preview(red *share.Redactor, s string, n int) string {
	s = red.String(share.CleanPrompt(s))
	s = strings.Join(strings.Fields(reTag.ReplaceAllString(s, " ")), " ")
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n-1])) + "…"
	}
	return s
}

// median sorts v in place.
func median(v []int64) int64 {
	if len(v) == 0 {
		return 0
	}
	sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
	return v[len(v)/2]
}

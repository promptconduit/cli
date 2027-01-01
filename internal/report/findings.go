package report

import (
	"fmt"
	"math"
	"time"

	"github.com/promptconduit/cli/internal/cost"
)

// Finding is one thing that cost more than it had to, or that explains a large
// part of the total, with what to do about it. Findings overlap: one request
// can count in two of them.
type Finding struct {
	ID string `json:"id"`
	// USD is the money the finding is about, and Share its part of the total.
	USD   float64 `json:"usd"`
	Share float64 `json:"share"`
	Title string  `json:"title"`
	Why   string  `json:"why"`
	Fix   string  `json:"fix"`
}

const (
	// A finding must be worth this much of the total, and this many dollars.
	findingMinShare = 0.01
	findingMinUSD   = 1.0

	// longContext is the context size above which re-reading it is called out.
	longContext = 200_000
	// startupMin is the smallest opening context worth trimming.
	startupMin = 30_000
	// onePromptShare is the part of the total that makes one prompt a finding.
	onePromptShare = 0.05

	// cheaperModel is what subagents on a dearer model are compared with.
	cheaperModel     = "claude-sonnet-5-6"
	cheaperModelName = "Sonnet 5.6"
)

// facts adds up what the findings need.
type facts struct {
	table *cost.PriceTable

	cacheSaved float64

	starts   []int64
	startUSD float64

	longUSD   float64
	longCount int

	dearUSD, dearAsCheaper float64
	dearCount              int
}

func (f *facts) add(q cost.ScannedRequest) {
	if !q.Priced || f.table == nil {
		return
	}
	mp, ok := f.table.ResolvePrice(q.Model)
	if !ok {
		return
	}
	if q.Tokens.CacheRead > 0 && mp.CacheRead > 0 {
		// Fast mode and long-context rates scale every rate alike.
		f.cacheSaved += q.Cost.CacheRead * (mp.Input/mp.CacheRead - 1)
		if over := q.Tokens.CacheRead - longContext; over > 0 {
			f.longUSD += q.Cost.CacheRead * float64(over) / float64(q.Tokens.CacheRead)
			f.longCount++
		}
	}
	if q.First {
		f.starts = append(f.starts, q.Context())
		f.startUSD += q.USD - q.Cost.Output
	}
	if cheap, ok := f.table.ResolvePrice(cheaperModel); ok && q.Subagent && mp.Output > cheap.Output {
		c, _ := cost.CostForUsage(cost.Usage{
			InputTokens: q.Tokens.Input, OutputTokens: q.Tokens.Output,
			CacheReadInputTokens: q.Tokens.CacheRead, CacheCreationInput: q.Tokens.CacheWrite,
			Ephemeral5mTokens: q.Tokens.CacheWrite5m, Ephemeral1hTokens: q.Tokens.CacheWrite1h,
		}, cheap)
		f.dearUSD += q.USD
		f.dearAsCheaper += c.Total
		f.dearCount++
	}
}

// findings returns what stands out, largest amount first.
func (f *facts) findings(rep Report, loc *time.Location) []Finding {
	out := []Finding{}
	add := func(id string, usd float64, title, why, fix string) {
		if rep.USD <= 0 || usd < findingMinUSD || usd/rep.USD < findingMinShare {
			return
		}
		x := Finding{ID: id, USD: usd, Share: usd / rep.USD, Title: title, Why: why, Fix: fix}
		i := len(out)
		for i > 0 && out[i-1].USD < usd {
			i--
		}
		out = append(out[:i], append([]Finding{x}, out[i:]...)...)
	}

	for _, c := range rep.Rebuilds.ByCause {
		switch c.Cause {
		case cost.RebuildIdle:
			add("idle_rebuilds", c.USD, "Coming back after the cache expired",
				fmt.Sprintf("%s a session waited longer than its prompt cache lasts (%s), so the next request paid to store the whole conversation again: %s tokens in a typical case.",
					times(c.Count), ttlLabel(c.ttls), Tokens(c.MedianTokens)),
				"Before a long break, run `/compact` while the cache is still warm. For a new task, start a new session instead of returning to a large one.")
		case cost.RebuildModel:
			add("model_switches", c.USD, "Switching models mid-session",
				fmt.Sprintf("%s the model changed inside a session. Each model has its own cache, so the next request paid to store the conversation again: %s tokens in a typical case.",
					times(c.Count), Tokens(c.MedianTokens)),
				"Pick the model before you start. For a side task on another model, use a subagent or a new session.")
		case cost.RebuildChanged:
			add("changed_context", c.USD, "Cache lost in the middle of work",
				fmt.Sprintf("%s the cache missed with no break and no model change. Something early in the conversation had changed, such as the list of tools.", times(c.Count)),
				"Connect MCP servers and turn on plugins before a session starts, not during it.")
		}
	}
	if start := median(f.starts); start >= startupMin {
		add("session_starts", f.startUSD, "What a session loads before it works",
			fmt.Sprintf("%s started, and the first request of a typical one carried %s tokens: the system prompt, tools, MCP servers, skills, CLAUDE.md, memory and your prompt.",
				count(len(f.starts), "session"), Tokens(start)),
			"Run `/context` in a new session to see what fills it. Turn off the MCP servers and plugins that repo doesn't use, and shorten CLAUDE.md.")
	}
	if f.dearCount > 0 {
		saving := f.dearUSD - f.dearAsCheaper
		add("dear_subagents", saving, "Subagents on a premium model",
			fmt.Sprintf("Subagents made %s on models that cost more than %s, for $%s. The same tokens on %s would have cost $%s. The amount here is the difference.",
				count(f.dearCount, "request"), cheaperModelName, Dollars(f.dearUSD), cheaperModelName, Dollars(f.dearAsCheaper)),
			"Use a cheaper model for subagents that search, read or run checks, and keep the premium one for hard work: `model: sonnet` in the agent's file, or `CLAUDE_CODE_SUBAGENT_MODEL` for all of them.")
	}
	add("long_context", f.longUSD, "Re-reading very long conversations",
		fmt.Sprintf("%s carried more than %s cached tokens. This is the price of re-reading the part above that line, on every step.", count(f.longCount, "request"), Tokens(longContext)),
		"Run `/compact` or start a new session when a task is done. Send wide searches to a subagent, so their output stays out of the main conversation.")
	if len(rep.TopPrompts) > 0 {
		if p := rep.TopPrompts[0]; rep.USD > 0 && p.USD/rep.USD >= onePromptShare {
			add("one_prompt", p.USD, "One prompt made a large part of the total",
				fmt.Sprintf("A prompt in %s on %s set off %s, %s of them by subagents.", p.Repo, p.Time.In(loc).Format("January 2"), count(p.Requests, "request"), Thousands(int64(p.SubagentRequests))),
				"It is the first of the most expensive prompts. For work this size, ask for a plan and approve it before the subagents start.")
		}
	}
	return out
}

// ttlLabel names the cache lifetime most of the rebuilds had.
func ttlLabel(ttls map[time.Duration]int) string {
	if ttls[time.Hour] >= ttls[5*time.Minute] {
		return "1 hour"
	}
	return "5 minutes"
}

func times(n int) string {
	if n == 1 {
		return "Once,"
	}
	return Thousands(int64(n)) + " times,"
}

func count(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return Thousands(int64(n)) + " " + noun
}

// Dollars formats an amount with two decimals and thousands separators.
func Dollars(v float64) string {
	s := fmt.Sprintf("%.2f", v)
	for i := len(s) - 6; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// Thousands formats a count with thousands separators.
func Thousands(n int64) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// Tokens shortens a token count: 63K, 1.9M, 2.1B.
func Tokens(n int64) string {
	v := float64(n)
	switch {
	case v >= 999.5e6:
		return fmt.Sprintf("%.1fB", v/1e9)
	case v >= 999.5e3:
		return fmt.Sprintf("%.1fM", v/1e6)
	case v >= 1e3:
		return fmt.Sprintf("%.0fK", math.Round(v/1e3))
	}
	return fmt.Sprint(n)
}

package cmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"time"
)

// explainTopSessions is how many sessions the human --explain view lists.
const explainTopSessions = 5

// blockSession is one session's share of a block's priced spend.
type blockSession struct {
	SessionID string  `json:"session_id"`
	Tool      string  `json:"tool,omitempty"`
	Repo      string  `json:"repo,omitempty"`
	USD       float64 `json:"usd"`
	Requests  int     `json:"requests"`
	// Share is USD as a fraction (0 to 1) of the block's priced spend.
	Share float64 `json:"share"`
}

// blockNonPrompt is the part of a block's spend that no user prompt started:
// subagent runs and requests logged before the session's first prompt. It is
// already counted in the sessions; this line shows how much of it there is.
type blockNonPrompt struct {
	USD      float64 `json:"usd"`
	Requests int     `json:"requests"`
	Share    float64 `json:"share"`
}

// blockExplanation is the attribution of one window.
type blockExplanation struct {
	Sessions  []blockSession
	NonPrompt blockNonPrompt
}

// explainEnvelope is the slice of a v2 envelope that block attribution reads.
type explainEnvelope struct {
	Tool        string `json:"tool"`
	SessionID   string `json:"session_id"`
	PromptID    string `json:"prompt_id"`
	CapturedAt  string `json:"captured_at"`
	Enrichments struct {
		VCS *struct {
			Repo string `json:"repo"`
		} `json:"vcs"`
		Cost     *historyEnvelopeCost `json:"cost"`
		Subagent *historySubagent     `json:"subagent"`
	} `json:"enrichments"`
}

// explainBlocks attributes each window's priced spend to the sessions that
// incurred it. Windows must not overlap; a request belongs to the window
// containing its time (start inclusive, end exclusive, nothing after now).
// Requests count once. tool "" or "all" keeps every capture tool. The result
// has one entry per window, in order, and each window's shares add up to 1.
func explainBlocks(r io.Reader, wins []usageWindow, now time.Time, tool string) ([]blockExplanation, error) {
	sessions := make([]map[string]*blockSession, len(wins))
	nonPrompt := make([]blockNonPrompt, len(wins))
	for i := range sessions {
		sessions[i] = map[string]*blockSession{}
	}
	promptSeen := map[string]bool{} // session -> a prompt was seen
	seen := map[string]bool{}

	add := func(env explainEnvelope, ts string, usd float64, requests int, hasPrompt bool) {
		t, ok := requestTime(ts, env.CapturedAt)
		if !ok || t.After(now) {
			return
		}
		for i, w := range wins {
			if t.Before(w.Start) || !t.Before(w.End) {
				continue
			}
			s := sessions[i][env.SessionID]
			if s == nil {
				s = &blockSession{SessionID: env.SessionID, Tool: env.Tool}
				sessions[i][env.SessionID] = s
			}
			if v := env.Enrichments.VCS; v != nil && v.Repo != "" {
				s.Repo = v.Repo
			}
			s.USD += usd
			s.Requests += requests
			if !hasPrompt {
				nonPrompt[i].USD += usd
				nonPrompt[i].Requests += requests
			}
			return
		}
	}

	br := bufio.NewReader(r)
	for {
		line, readErr := br.ReadBytes('\n')
		isPrompt := bytes.Contains(line, promptSubmitEvent) || bytes.Contains(line, promptSubmitCur)
		if len(line) > 0 && (isPrompt || bytes.Contains(line, costEnrichmentKey) || bytes.Contains(line, subagentEnrichmentKey)) {
			var env explainEnvelope
			if json.Unmarshal(line, &env) == nil && env.SessionID != "" && (tool == "" || tool == "all" || env.Tool == tool) {
				if isPrompt {
					promptSeen[env.SessionID] = true
				}
				hasPrompt := env.PromptID != "" || promptSeen[env.SessionID]
				if c := env.Enrichments.Cost; c != nil {
					for _, req := range c.Requests {
						if req.RequestID == "" || seen[req.RequestID] {
							continue
						}
						if _, ok := requestTime(req.Timestamp, env.CapturedAt); !ok {
							continue
						}
						seen[req.RequestID] = true
						usd := 0.0
						if req.ModelPriced {
							usd = req.USD.Total
						}
						add(env, req.Timestamp, usd, 1, hasPrompt)
					}
				}
				if sa := env.Enrichments.Subagent; sa != nil && sa.Phase == "stop" && sa.AgentID != "" && sa.Tokens != nil && !seen["subagent:"+sa.AgentID] {
					seen["subagent:"+sa.AgentID] = true
					usd := 0.0
					if sa.USD != nil {
						usd = sa.USD.Total
					}
					// Subagents run outside the prompt's own request loop.
					add(env, "", usd, sa.Requests, false)
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}

	out := make([]blockExplanation, len(wins))
	for i := range wins {
		total := 0.0
		rows := make([]blockSession, 0, len(sessions[i]))
		for _, s := range sessions[i] {
			total += s.USD
			rows = append(rows, *s)
		}
		sort.Slice(rows, func(a, b int) bool {
			if rows[a].USD != rows[b].USD {
				return rows[a].USD > rows[b].USD
			}
			if rows[a].Requests != rows[b].Requests {
				return rows[a].Requests > rows[b].Requests
			}
			return rows[a].SessionID < rows[b].SessionID
		})
		for j := range rows {
			if total > 0 {
				rows[j].Share = round4(rows[j].USD / total)
			}
			rows[j].USD = round4(rows[j].USD)
		}
		np := nonPrompt[i]
		if total > 0 {
			np.Share = round4(np.USD / total)
		}
		np.USD = round4(np.USD)
		out[i] = blockExplanation{Sessions: rows, NonPrompt: np}
	}
	return out, nil
}

// explainWindows picks the windows --explain covers: the current block and the
// one before it, or just the latest block when none is active. Indexes are into
// rep.Blocks.
func explainWindows(rep blocksReport) []int {
	n := len(rep.Blocks)
	switch {
	case n == 0:
		return nil
	case rep.Blocks[n-1].Active && n >= 2:
		return []int{n - 2, n - 1}
	}
	return []int{n - 1}
}

// attachExplanations fills Sessions and NonPrompt on the chosen blocks (and on
// rep.Current, a copy of the active one) from the event log
// and Pi's sessions. With neither they stay empty.
func attachExplanations(rep *blocksReport, now time.Time) error {
	idx := explainWindows(*rep)
	if len(idx) == 0 {
		return nil
	}
	f, err := openCostLog(rep.Blocks[idx[0]].Start)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read event log: %w", err)
	}
	defer func() { _ = f.Close() }()
	wins := make([]usageWindow, len(idx))
	for k, i := range idx {
		wins[k] = rep.Blocks[i]
	}
	ex, err := explainBlocks(f, wins, now, rep.Tool)
	if err != nil {
		return fmt.Errorf("read event log: %w", err)
	}
	for k, i := range idx {
		np := ex[k].NonPrompt
		rep.Blocks[i].Sessions = ex[k].Sessions
		rep.Blocks[i].NonPrompt = &np
		if rep.Current != nil && rep.Blocks[i].Active {
			rep.Current.Sessions = rep.Blocks[i].Sessions
			rep.Current.NonPrompt = rep.Blocks[i].NonPrompt
		}
	}
	return nil
}

func renderExplainHuman(out io.Writer, r blocksReport, now time.Time) {
	idx := explainWindows(r)
	if len(idx) == 0 {
		_, _ = fmt.Fprintln(out, "\nNothing to explain yet: no usage in the event log. Send a request in Claude Code, then run this again.")
		return
	}
	for k := len(idx) - 1; k >= 0; k-- {
		b := r.Blocks[idx[k]]
		label := "previous block"
		if b.Active {
			label = "current block"
		}
		_, _ = fmt.Fprintf(out, "\nWhere the %s went (%s – %s, %s)\n", label, clock(b.Start, now), clock(b.End, now), fmtUSD(b.USD))
		if len(b.Sessions) == 0 {
			_, _ = fmt.Fprintln(out, "  no priced spend in this block")
			continue
		}
		_, _ = fmt.Fprintf(out, "  %-9s %-12s %-28s %10s %9s %6s\n", "SESSION", "TOOL", "REPO", "USD", "REQUESTS", "SHARE")
		for i, s := range b.Sessions {
			if i == explainTopSessions {
				_, _ = fmt.Fprintf(out, "  … and %d more sessions\n", len(b.Sessions)-explainTopSessions)
				break
			}
			repo := s.Repo
			if repo == "" {
				repo = "-"
			}
			_, _ = fmt.Fprintf(out, "  %-9s %-12s %-28s %10.2f %9d %5.0f%%\n", sessionLabel(s.SessionID, s.Tool), s.Tool, truncateString(repo, 28), s.USD, s.Requests, s.Share*100)
		}
		if np := b.NonPrompt; np != nil {
			_, _ = fmt.Fprintf(out, "  outside any prompt (subagents, background): %s · %d requests · %.0f%% of the block\n", fmtUSD(np.USD), np.Requests, np.Share*100)
		}
	}
}

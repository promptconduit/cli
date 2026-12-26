package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/promptconduit/cli/internal/git"
	"github.com/promptconduit/cli/internal/memory"
	intsync "github.com/promptconduit/cli/internal/sync"
	"github.com/spf13/cobra"
)

// `memory propose` drafts memory entries from local Claude Code transcripts
// with the user's own AI (the same provider path as `skills generate
// --local`), and queues them as proposals. Nothing joins the store until a
// person approves one with `memory approve`.

const (
	proposeDefaultSince    = "14d"
	proposeDefaultSessions = 20
	proposeMaxPrompts      = 15  // user prompts kept per session
	proposePromptChars     = 500 // per user prompt
	proposeReplyChars      = 600 // the session's last assistant reply
	proposeMaxDigestChars  = 90000
	proposeMaxExisting     = 80
	proposeMaxCandidates   = 8
)

var proposeFlags struct {
	since    string
	repo     string
	sessions int
	dryRun   bool
	force    bool
	json     bool
}

var proposalFlags struct {
	status string
	json   bool
}

var approveFlags struct {
	text, scope, kind string
	asNew, private    bool
	json              bool
}

// memoryProposeAI calls the model; swapped in tests.
var memoryProposeAI = func(provider, system, prompt string) (string, error) {
	switch provider {
	case "claude-cli":
		return callViaClaudeCLI(system, prompt)
	case "anthropic":
		return callViaAnthropicAPI(os.Getenv("ANTHROPIC_API_KEY"), system, prompt)
	case "openai":
		return callViaOpenAI(os.Getenv("OPENAI_API_KEY"), system, prompt)
	}
	return "", fmt.Errorf("unknown provider: %s", provider)
}

// memoryProposeProvider picks the model provider; swapped in tests.
var memoryProposeProvider = detectLocalAIProvider

// memoryTranscriptParser reads Claude Code transcripts; swapped in tests.
var memoryTranscriptParser = func() (intsync.Parser, error) { return intsync.NewClaudeCodeParser() }

var memoryProposeCmd = &cobra.Command{
	Use:   "propose",
	Short: "Draft memory entries from recent Claude Code sessions, for you to approve",
	Long: `Read recent Claude Code transcripts on this machine and draft the decisions,
facts and lessons worth remembering. The drafts wait as proposals: nothing
joins memory until you approve one ('memory proposals', 'memory approve',
'memory reject').

Drafting runs on this machine with your own AI: the Claude Code CLI (your
subscription) when it is installed, else ANTHROPIC_API_KEY or OPENAI_API_KEY.
No PromptConduit account is needed and nothing is uploaded; an approved entry
reaches the cloud only if you turned on 'memory sync'.

Each transcript is read once (--force reads them again). Drafts that match the
deny list or contain a street address are dropped, so are ones you rejected
before. A draft that restates an existing entry is flagged as a possible
supersede of it.`,
	Example: `  promptconduit memory propose                  # this project, last 14 days
  promptconduit memory propose --since 30d --repo ''   # every project
  promptconduit memory propose --dry-run --json`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE:         runMemoryPropose,
}

var memoryProposalsCmd = &cobra.Command{
	Use:          "proposals",
	Short:        "List drafted entries waiting for approval",
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		if teamMemFlags.team {
			return runTeamProposals(cmd)
		}
		st := memoryStore()
		status := strings.ToLower(proposalFlags.status)
		if status == "all" {
			status = ""
		}
		switch status {
		case "", memory.ProposalPending, memory.ProposalApproved, memory.ProposalRejected:
		default:
			return fmt.Errorf("--status must be pending, approved, rejected or all, got %q", proposalFlags.status)
		}
		ps, err := st.Proposals(status)
		if err != nil {
			return err
		}
		counts, err := st.CountProposals()
		if err != nil {
			return err
		}
		if proposalFlags.json {
			if ps == nil {
				ps = []memory.Proposal{}
			}
			return printMemoryJSON(cmd.OutOrStdout(), map[string]interface{}{"proposals": ps, "counts": counts})
		}
		if len(ps) == 0 {
			if status == memory.ProposalPending {
				cmd.Println("No memory proposals waiting. Draft some with: promptconduit memory propose")
			} else {
				cmd.Println("No memory proposals.")
			}
			return nil
		}
		printProposalTable(cmd.OutOrStdout(), ps)
		if status == memory.ProposalPending {
			cmd.Println("\nApprove with: promptconduit memory approve <id>   Reject with: promptconduit memory reject <id>")
		}
		return nil
	},
}

var memoryApproveCmd = &cobra.Command{
	Use:   "approve <proposal-id>",
	Short: "Save a proposal as a memory entry",
	Long: `Write a pending proposal to memory, with the session it came from as its
source. A proposal flagged as restating existing entries supersedes them;
pass --new to keep them and add a separate entry. --text, --scope and --kind
change the proposal as it is saved.

With --team, approve a proposal to your team's shared memory instead (owners
and admins). --text, --scope and --kind edit it as it is approved; every
member gets it on their next 'promptconduit memory sync'.`,
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		if teamMemFlags.team {
			return runTeamApprove(cmd, args[0])
		}
		st, done := writeStore()
		defer done()
		e, p, err := st.ApproveProposal(args[0], memory.ApproveOptions{
			Body: approveFlags.text, Scope: approveFlags.scope, Kind: approveFlags.kind,
			Private: approveFlags.private, AsNew: approveFlags.asNew,
		})
		if err != nil {
			return err
		}
		if approveFlags.json {
			return printMemoryJSON(cmd.OutOrStdout(), map[string]interface{}{"proposal": p, "entry": e})
		}
		verb := "Approved " + p.ID + " as"
		if len(e.Supersedes) > 0 {
			verb += " (superseding " + strings.Join(e.Supersedes, ", ") + ")"
		}
		memFlags.json = false
		return printMemoryEntry(cmd.OutOrStdout(), e, verb)
	},
}

var memoryRejectCmd = &cobra.Command{
	Use:          "reject <proposal-id>",
	Short:        "Drop a proposal; the same idea is not proposed again",
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		if teamMemFlags.team {
			return runTeamReject(cmd, args[0])
		}
		p, err := memoryStore().RejectProposal(args[0])
		if err != nil {
			return err
		}
		if proposalFlags.json {
			return printMemoryJSON(cmd.OutOrStdout(), p)
		}
		cmd.Printf("Rejected %s\n", p.ID)
		return nil
	},
}

// proposeSession is one transcript picked for drafting.
type proposeSession struct {
	conv  *intsync.ParsedConversation
	scope string // the project scope its entries get
	end   time.Time
}

// proposeResult is what `memory propose --json` prints.
type proposeResult struct {
	Sessions int                   `json:"sessions"`
	Provider string                `json:"provider"`
	DryRun   bool                  `json:"dry_run"`
	Proposed []memory.Proposal     `json:"proposed"`
	Drafts   []memory.Candidate    `json:"drafts,omitempty"`
	Skipped  []memory.ProposalSkip `json:"skipped"`
}

func runMemoryPropose(cmd *cobra.Command, args []string) error {
	out := cmd.OutOrStdout()
	since, err := parseSince(proposeFlags.since, time.Now())
	if err != nil {
		return err
	}
	repo := strings.ToLower(strings.TrimSpace(proposeFlags.repo))
	if !cmd.Flags().Changed("repo") {
		if cwd, err := os.Getwd(); err == nil {
			repo = strings.ToLower(git.GetRepoName(cwd))
		}
	}
	st := memoryStore()

	sessions, err := pickProposeSessions(st, since, repo, proposeFlags.sessions, proposeFlags.force)
	if err != nil {
		return err
	}
	if len(sessions) == 0 {
		where := "any project"
		if repo != "" {
			where = repo + " (--repo '' reads every project)"
		}
		msg := fmt.Sprintf("No new Claude Code sessions since %s in %s.", since.Format("2006-01-02"), where)
		if !proposeFlags.force {
			msg += " Sessions already read are skipped; --force reads them again."
		}
		if proposeFlags.json {
			return printMemoryJSON(out, proposeResult{Proposed: []memory.Proposal{}, Skipped: []memory.ProposalSkip{}, DryRun: proposeFlags.dryRun})
		}
		_, _ = fmt.Fprintln(out, msg)
		return nil
	}

	provider, err := memoryProposeProvider()
	if err != nil {
		return err
	}

	existing := proposeExistingEntries(st, sessions)
	prompt, read := buildMemoryProposePrompt(sessions, existing, time.Now())
	if !proposeFlags.json {
		left := ""
		if n := len(sessions) - read; n > 0 {
			left = fmt.Sprintf(" (%d more didn't fit; run this again for them)", n)
		}
		_, _ = fmt.Fprintf(out, "Reading %d session(s) with %s%s...\n", read, providerLabel(provider), left)
	}
	// Only what the model reads counts as read below.
	sessions = sessions[:read]
	text, err := memoryProposeAI(provider, memoryProposeSystemPrompt, prompt)
	if err != nil {
		return fmt.Errorf("drafting memories failed: %w", err)
	}
	cands, err := parseMemoryProposals(text, sessions)
	if err != nil {
		return err
	}

	res := proposeResult{Sessions: len(sessions), Provider: provider, DryRun: proposeFlags.dryRun, Proposed: []memory.Proposal{}, Skipped: []memory.ProposalSkip{}}
	if proposeFlags.dryRun {
		res.Drafts = cands
		if proposeFlags.json {
			return printMemoryJSON(out, res)
		}
		_, _ = fmt.Fprintf(out, "Dry run: %d draft(s), nothing queued.\n\n", len(cands))
		for _, c := range cands {
			_, _ = fmt.Fprintf(out, "  [%s, %s] %s\n", c.Kind, c.Scope, c.Body)
		}
		return nil
	}

	added, skipped, err := st.Propose(cands)
	if err != nil {
		return err
	}
	hashes := make([]string, 0, len(sessions))
	for _, s := range sessions {
		hashes = append(hashes, s.conv.SourceFileHash)
	}
	if err := st.MarkAnalyzed(hashes); err != nil {
		return err
	}
	if added != nil {
		res.Proposed = added
	}
	if skipped != nil {
		res.Skipped = skipped
	}
	if proposeFlags.json {
		return printMemoryJSON(out, res)
	}
	if len(added) == 0 {
		_, _ = fmt.Fprintln(out, "No new memories to propose.")
	} else {
		_, _ = fmt.Fprintf(out, "Proposed %d memor%s:\n\n", len(added), map[bool]string{true: "y", false: "ies"}[len(added) == 1])
		printProposalTable(out, added)
	}
	if len(skipped) > 0 {
		_, _ = fmt.Fprintf(out, "\nSkipped %d draft(s):\n", len(skipped))
		for _, s := range skipped {
			_, _ = fmt.Fprintf(out, "  %s: %s\n", s.Reason, oneLineMax(s.Body, 70))
		}
	}
	if len(added) > 0 {
		_, _ = fmt.Fprintln(out, "\nNothing is saved yet. Approve with: promptconduit memory approve <id>   Reject with: promptconduit memory reject <id>")
	}
	return nil
}

var sinceRe = regexp.MustCompile(`^(\d+)([dh])$`)

// parseSince reads "14d", "36h" or "2026-12-01".
func parseSince(v string, now time.Time) (time.Time, error) {
	v = strings.TrimSpace(v)
	if m := sinceRe.FindStringSubmatch(v); m != nil {
		n, _ := strconv.Atoi(m[1])
		unit := 24 * time.Hour
		if m[2] == "h" {
			unit = time.Hour
		}
		return now.Add(-time.Duration(n) * unit), nil
	}
	if t, err := time.ParseInLocation("2006-01-02", v, time.Local); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("--since must look like 14d, 36h or 2026-12-01, got %q", v)
}

// pickProposeSessions returns the newest Claude Code sessions that ended
// after since, in repo ("" = any), not yet read (unless force).
func pickProposeSessions(st *memory.Store, since time.Time, repo string, max int, force bool) ([]proposeSession, error) {
	if max <= 0 {
		max = proposeDefaultSessions
	}
	p, err := memoryTranscriptParser()
	if err != nil {
		return nil, err
	}
	paths, err := p.GetTranscriptPaths()
	if err != nil {
		return nil, err
	}
	analyzed := map[string]bool{}
	if !force {
		if analyzed, err = st.Analyzed(); err != nil {
			return nil, err
		}
	}
	scopeCache := map[string][]string{}
	scopesOf := func(dir string) []string {
		if v, ok := scopeCache[dir]; ok {
			return v
		}
		v := projectScopes(dir)
		scopeCache[dir] = v
		return v
	}
	var out []proposeSession
	for _, path := range paths {
		if strings.Contains(filepath.ToSlash(path), "/subagents/") {
			continue // a subagent's transcript repeats its parent's work
		}
		info, err := os.Stat(path)
		if err != nil || info.ModTime().Before(since) {
			continue
		}
		conv, err := p.ParseFile(path)
		if err != nil || conv == nil || len(conv.Messages) == 0 {
			continue
		}
		if conv.SourceFileHash != "" && analyzed[conv.SourceFileHash] {
			continue
		}
		end, _ := time.Parse(time.RFC3339Nano, conv.EndedAt)
		if !end.IsZero() && end.Before(since) {
			continue
		}
		scopes := scopesOf(conv.WorkingDirectory)
		if repo != "" && !strings.EqualFold(conv.RepoName, repo) && !containsFold(scopes, repo) {
			continue
		}
		if len(userPrompts(conv)) == 0 {
			continue
		}
		out = append(out, proposeSession{conv: conv, scope: sessionScope(conv, scopes, repo), end: end})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].end.After(out[j].end) })
	if len(out) > max {
		out = out[:max]
	}
	return out, nil
}

func containsFold(list []string, v string) bool {
	for _, s := range list {
		if strings.EqualFold(s, v) {
			return true
		}
	}
	return false
}

// sessionScope is the project scope for entries from conv: --repo when set,
// else the repo name (projectScopes' second, unslashed form), else the folder.
func sessionScope(conv *intsync.ParsedConversation, scopes []string, repo string) string {
	if repo != "" {
		return repo
	}
	for _, s := range scopes {
		if !strings.Contains(s, "/") {
			return s
		}
	}
	return strings.ToLower(conv.RepoName)
}

// userPrompts returns what the person typed in conv, minus tool results and
// harness-injected blocks.
func userPrompts(conv *intsync.ParsedConversation) []string {
	var out []string
	for _, m := range conv.Messages {
		if m.Type != "user" || m.ToolUseID != "" {
			continue
		}
		c := strings.TrimSpace(m.Content)
		if c == "" || strings.HasPrefix(c, "<") || strings.HasPrefix(c, "Caveat:") {
			continue
		}
		out = append(out, c)
	}
	return out
}

// lastReply is the last assistant text in conv (not a tool call).
func lastReply(conv *intsync.ParsedConversation) string {
	for i := len(conv.Messages) - 1; i >= 0; i-- {
		m := conv.Messages[i]
		if m.Type == "assistant" && m.ToolName == "" && m.ToolUseID == "" && strings.TrimSpace(m.Content) != "" {
			return strings.TrimSpace(m.Content)
		}
	}
	return ""
}

// proposeExistingEntries lists live entries in the sessions' scopes (plus
// portfolio) so the model can avoid duplicates and point at supersedes.
func proposeExistingEntries(st *memory.Store, sessions []proposeSession) []memory.Entry {
	scopes := map[string]bool{memory.ScopePortfolio: true}
	for _, s := range sessions {
		scopes[s.scope] = true
	}
	all, err := st.List(memory.Filter{})
	if err != nil {
		return nil
	}
	var out []memory.Entry
	for _, e := range all {
		if scopes[e.Scope] {
			out = append(out, e)
			if len(out) == proposeMaxExisting {
				break
			}
		}
	}
	return out
}

const memoryProposeSystemPrompt = `You read summaries of a developer's AI coding sessions and pick out what is worth remembering for future sessions: durable decisions the developer made, facts about their projects and tools, and lessons learned from mistakes.

Rules:
- Only things the developer said, decided or confirmed, or a lesson a session clearly learned. Never invent.
- Only things that will still matter in a month. Skip one-off task details, progress updates and anything already in the EXISTING list.
- Each entry is one short, self-contained paragraph (under 400 characters) that makes sense without the session. Say who decided and when when you know it.
- Never include secrets, tokens, passwords, personal data, email addresses or street addresses.
- If an entry updates or contradicts one in EXISTING, put that entry's id in supersedes.
- Fewer, better entries. Zero is a fine answer.

Output JSON only.`

// buildMemoryProposePrompt returns the prompt and how many of the sessions fit
// in it (the first n).
func buildMemoryProposePrompt(sessions []proposeSession, existing []memory.Entry, now time.Time) (string, int) {
	var b strings.Builder
	fmt.Fprintf(&b, "Today is %s.\n\nSESSIONS:\n", now.Format("2006-01-02"))
	read := 0
	for i, s := range sessions {
		if b.Len() > proposeMaxDigestChars {
			break
		}
		read++
		date := ""
		if !s.end.IsZero() {
			date = s.end.Format("2006-01-02")
		}
		fmt.Fprintf(&b, "\n[%d] project=%s date=%s", i+1, s.scope, date)
		if t := strings.TrimSpace(s.conv.Title); t != "" {
			fmt.Fprintf(&b, " title=%q", oneLineMax(t, 120))
		}
		b.WriteString("\n")
		prompts := userPrompts(s.conv)
		if len(prompts) > proposeMaxPrompts {
			// Keep the start (the ask) and the end (where decisions land).
			prompts = append(prompts[:5], prompts[len(prompts)-(proposeMaxPrompts-5):]...)
		}
		for _, p := range prompts {
			fmt.Fprintf(&b, "  user: %s\n", oneLineMax(p, proposePromptChars))
		}
		if r := lastReply(s.conv); r != "" {
			fmt.Fprintf(&b, "  assistant (last reply): %s\n", oneLineMax(r, proposeReplyChars))
		}
	}
	b.WriteString("\nEXISTING (already remembered):\n")
	if len(existing) == 0 {
		b.WriteString("  (none)\n")
	}
	for _, e := range existing {
		fmt.Fprintf(&b, "  %s [%s, %s] %s\n", e.ID, e.Kind, e.Scope, oneLineMax(e.Body, 200))
	}
	fmt.Fprintf(&b, `
Return at most %d entries:
{"memories":[{"session":1,"kind":"decision|fact|lesson","scope":"project|portfolio","text":"...","date":"YYYY-MM-DD","why":"one line: what in the session shows it","supersedes":[],"confidence":0.0}]}
"session" is the [number] above. "scope" is "project" when it only applies to that session's project, "portfolio" when it applies everywhere.`, proposeMaxCandidates)
	return b.String(), read
}

type draftedMemory struct {
	Session    int      `json:"session"`
	Kind       string   `json:"kind"`
	Scope      string   `json:"scope"`
	Text       string   `json:"text"`
	Date       string   `json:"date"`
	Why        string   `json:"why"`
	Supersedes []string `json:"supersedes"`
	Confidence float64  `json:"confidence"`
}

// parseMemoryProposals turns the model's JSON into candidates tied to their
// sessions. Entries naming an unknown session are dropped.
func parseMemoryProposals(text string, sessions []proposeSession) ([]memory.Candidate, error) {
	text = strings.TrimSpace(text)
	if m := codeFenceRe.FindStringSubmatch(text); len(m) > 1 {
		text = strings.TrimSpace(m[1])
	}
	start, end := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if start < 0 || end <= start {
		return nil, fmt.Errorf("the model's reply had no JSON (got: %s)", oneLineMax(text, 200))
	}
	var parsed struct {
		Memories []draftedMemory `json:"memories"`
	}
	if err := json.Unmarshal([]byte(text[start:end+1]), &parsed); err != nil {
		return nil, fmt.Errorf("the model's reply was not valid JSON: %w", err)
	}
	var out []memory.Candidate
	for _, d := range parsed.Memories {
		if d.Session < 1 || d.Session > len(sessions) || strings.TrimSpace(d.Text) == "" {
			continue
		}
		s := sessions[d.Session-1]
		scope := s.scope
		if strings.EqualFold(strings.TrimSpace(d.Scope), memory.ScopePortfolio) || scope == "" {
			scope = memory.ScopePortfolio
		}
		date := d.Date
		if _, err := time.Parse("2006-01-02", date); err != nil {
			date = ""
			if !s.end.IsZero() {
				date = s.end.Format("2006-01-02")
			}
		}
		out = append(out, memory.Candidate{
			Scope: scope, Kind: strings.ToLower(strings.TrimSpace(d.Kind)), Date: date, Body: d.Text,
			Source: "transcript:" + s.conv.Tool + "/" + s.conv.SessionID, SessionID: s.conv.SessionID,
			Repo: s.conv.RepoName, Why: d.Why, Confidence: d.Confidence, Supersedes: d.Supersedes,
		})
		if len(out) == proposeMaxCandidates {
			break
		}
	}
	return out, nil
}

func oneLineMax(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		return s[:max-3] + "..."
	}
	return s
}

func printProposalTable(w io.Writer, ps []memory.Proposal) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tSTATUS\tSCOPE\tKIND\tTEXT")
	for _, p := range ps {
		text := oneLineMax(p.Body, 80)
		if len(p.PossibleSupersedes) > 0 && p.Status == memory.ProposalPending {
			text = "(replaces " + strings.Join(p.PossibleSupersedes, ", ") + "?) " + text
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", p.ID, p.Status, p.Scope, p.Kind, text)
	}
	_ = tw.Flush()
}

func init() {
	f := memoryProposeCmd.Flags()
	f.StringVar(&proposeFlags.since, "since", proposeDefaultSince, "Read sessions from this far back: 14d, 36h or a date (2026-12-01)")
	f.StringVar(&proposeFlags.repo, "repo", "", "Only sessions in this project (default: the current repo; '' for every project)")
	f.IntVar(&proposeFlags.sessions, "sessions", proposeDefaultSessions, "Max sessions to read, newest first")
	f.BoolVar(&proposeFlags.dryRun, "dry-run", false, "Show the drafts without queueing them")
	f.BoolVar(&proposeFlags.force, "force", false, "Read sessions that were already read")
	f.BoolVar(&proposeFlags.json, "json", false, "Output JSON")

	memoryProposalsCmd.Flags().StringVar(&proposalFlags.status, "status", memory.ProposalPending, "pending, approved, rejected or all")
	memoryProposalsCmd.Flags().BoolVar(&proposalFlags.json, "json", false, "Output JSON")
	memoryRejectCmd.Flags().BoolVar(&proposalFlags.json, "json", false, "Output JSON")

	af := memoryApproveCmd.Flags()
	af.StringVar(&approveFlags.text, "text", "", "Save this text instead of the drafted text")
	af.StringVar(&approveFlags.scope, "scope", "", "Save with this scope instead")
	af.StringVar(&approveFlags.kind, "kind", "", "Save as this kind instead: decision, fact or lesson")
	af.BoolVar(&approveFlags.asNew, "new", false, "Add a separate entry instead of superseding the entries it restates")
	af.BoolVar(&approveFlags.private, "private", false, "Mark the entry private (never synced or shared)")
	af.BoolVar(&approveFlags.json, "json", false, "Output JSON")

	addTeamTargetFlags(memoryProposalsCmd, false)
	addTeamTargetFlags(memoryApproveCmd, false)
	addTeamTargetFlags(memoryRejectCmd, false)
	memoryRejectCmd.Flags().StringVar(&teamMemFlags.note, "note", "", "With --team: a note to the proposer saying why")

	memoryCmd.AddCommand(memoryProposeCmd, memoryProposalsCmd, memoryApproveCmd, memoryRejectCmd)
}

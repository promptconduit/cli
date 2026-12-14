package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"text/tabwriter"

	"github.com/promptconduit/cli/internal/eventlog"
	"github.com/promptconduit/cli/internal/memory"
	"github.com/spf13/cobra"
)

// memoryStore is the local store at ~/.promptconduit/memory.
func memoryStore() *memory.Store {
	return memory.New(filepath.Join(eventlog.Dir(), "memory"))
}

var memoryCmd = &cobra.Command{
	Use:   "memory",
	Short: "Remember decisions, facts and lessons for your agents (local; cloud sync is opt-in)",
	Long: `A local memory your agents can search before asking you the same question
twice. Each entry is one short paragraph: a decision, a fact or a lesson,
scoped to "portfolio" (applies everywhere) or to one project.

Entries are Markdown files in ~/.promptconduit/memory/, one per entry. Nothing
leaves this machine unless you turn on 'promptconduit memory sync', which keeps
a copy in your PromptConduit account (off by default). Search merges keyword
ranking (BM25) with meaning from a small local embedding model, downloaded
once on first search ('memory embeddings' turns it off or pulls it now).

When a decision changes, write the new one with 'supersede': the old entry
drops out of search (see it again with --all).

To keep something out of memory for good, list it in
~/.promptconduit/memory/.deny, one pattern per line: plain text matches
case-insensitively anywhere, a line starting with "re:" is a regular
expression, and # starts a comment. 'write' refuses entries that match.

'memory propose' drafts entries from your recent Claude Code sessions with
your own AI; they wait in 'memory proposals' until you approve or reject them.

Team memory is shared by everyone on a PromptConduit team. 'memory write
--team' and 'memory promote <id>' propose an entry to the team; owners and
admins review with 'memory proposals --team' and 'memory approve|reject
<id> --team'. Approved entries arrive in your store on 'memory sync' (even
with your own memory sync off), show up in search and in new sessions marked
as team, and change only through the team. Private entries never go to a team.

Agents reach the same store through the MCP tools memory_search,
memory_write, memory_proposals, memory_approve and memory_reject
('promptconduit mcp'). New Claude Code sessions also start with
this project's top entries in their context ('memory context' shows them,
'memory inject off' stops it).`,
	Example: `  promptconduit memory write --kind decision --scope acme-api "Merge your own PRs once CI is green."
  promptconduit memory search "who merges PRs"
  promptconduit memory list --scope acme-api --json
  promptconduit memory supersede 01JF3Q... "Merges need a second reviewer from 2027-01-01."
  promptconduit memory show 01JF3Q...
  promptconduit memory propose && promptconduit memory proposals
  promptconduit memory promote 01JF3Q...          # propose one of yours to your team
  promptconduit memory proposals --team           # owners/admins: review team proposals`,
}

type memoryFlagSet struct {
	scope, kind, source, date string
	supersedes                []string
	private, all, json        bool
	keyword                   bool
	limit                     int
}

var memFlags memoryFlagSet

func addMemoryFilterFlags(c *cobra.Command) {
	c.Flags().StringVar(&memFlags.scope, "scope", "", "Only this project's entries plus portfolio-wide ones")
	c.Flags().StringVar(&memFlags.kind, "kind", "", "Only this kind: decision, fact or lesson")
	c.Flags().BoolVar(&memFlags.all, "all", false, "Include superseded entries")
	c.Flags().IntVar(&memFlags.limit, "limit", 0, "Max entries (default 10 for search, all for list)")
	c.Flags().BoolVar(&memFlags.json, "json", false, "Output JSON")
}

func addMemoryWriteFlags(c *cobra.Command, withSupersedes bool) {
	c.Flags().StringVar(&memFlags.scope, "scope", "", `"portfolio" (default) or a project name`)
	c.Flags().StringVar(&memFlags.kind, "kind", "", "decision, fact (default) or lesson")
	c.Flags().StringVar(&memFlags.source, "source", "", "Where it came from: a URL or an id")
	c.Flags().StringVar(&memFlags.date, "date", "", "When it was decided or learned, YYYY-MM-DD (default today)")
	c.Flags().BoolVar(&memFlags.private, "private", false, "Mark the entry private (never synced or shared)")
	c.Flags().BoolVar(&memFlags.json, "json", false, "Output JSON")
	if withSupersedes {
		c.Flags().StringSliceVar(&memFlags.supersedes, "supersedes", nil, "Ids of entries this one replaces")
	}
}

var memoryWriteCmd = &cobra.Command{
	Use:          "write <text...|->",
	Short:        "Remember one decision, fact or lesson ('-' reads the text from stdin)",
	Args:         cobra.MinimumNArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		text, err := memoryText(cmd, args)
		if err != nil {
			return err
		}
		if teamMemFlags.team {
			return writeTeamEntry(cmd, memory.Entry{
				Scope: memFlags.scope, Kind: memFlags.kind, Source: memFlags.source, Date: memFlags.date,
				Supersedes: memFlags.supersedes, Private: memFlags.private, Body: text,
			})
		}
		st, done := writeStore()
		defer done()
		e, err := st.Write(memory.Entry{
			Scope: memFlags.scope, Kind: memFlags.kind, Source: memFlags.source, Date: memFlags.date,
			Supersedes: memFlags.supersedes, Private: memFlags.private, Body: text,
		})
		if err != nil {
			return err
		}
		return printMemoryEntry(cmd.OutOrStdout(), e, "Remembered")
	},
}

var memorySupersedeCmd = &cobra.Command{
	Use:   "supersede <old-id> <text...|->",
	Short: "Replace an entry with a new one; the old one drops out of search",
	Long: `Write a new entry that replaces <old-id>. The new entry keeps the old one's
scope and kind unless you pass --scope or --kind. The old entry stays on disk
(search --all shows it) so the history of a decision is never lost.`,
	Args:         cobra.MinimumNArgs(2),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		st, done := writeStore()
		defer done()
		old, err := st.Get(args[0])
		if err != nil {
			return err
		}
		if old.Deleted {
			return fmt.Errorf("%s was deleted", old.ID)
		}
		text, err := memoryText(cmd, args[1:])
		if err != nil {
			return err
		}
		scope, kind := memFlags.scope, memFlags.kind
		if scope == "" {
			scope = old.Scope
		}
		if kind == "" {
			kind = old.Kind
		}
		if teamMemFlags.team && !old.IsTeam() {
			return fmt.Errorf("%s is your own entry; share the new text with: promptconduit memory write --team \"<text>\"", old.ID)
		}
		if old.IsTeam() {
			// A team entry is replaced through the team: propose the new one.
			if teamMemFlags.org == "" {
				teamMemFlags.org = old.Team
			}
			return writeTeamEntry(cmd, memory.Entry{
				Scope: scope, Kind: kind, Source: memFlags.source, Date: memFlags.date,
				Supersedes: []string{old.ID}, Private: memFlags.private, Body: text,
			})
		}
		e, err := st.Write(memory.Entry{
			Scope: scope, Kind: kind, Source: memFlags.source, Date: memFlags.date,
			Supersedes: []string{old.ID}, Private: memFlags.private || old.Private, Body: text,
		})
		if err != nil {
			return err
		}
		return printMemoryEntry(cmd.OutOrStdout(), e, "Superseded "+old.ID+" with")
	},
}

var memorySearchCmd = &cobra.Command{
	Use:   "search <query...>",
	Short: "Find entries by keywords and meaning, best match first",
	Long: `Rank entries against the query two ways and merge the rankings
(reciprocal rank fusion): by keywords (BM25) and by meaning, with a small
local embedding model, so "who merges PRs" finds "Merge your own PRs once CI
is green" and also entries that say it in other words.

The model (about 30 MB) downloads on the first search and is cached in
~/.promptconduit/models/; after that search works offline. Without it
(offline, or 'memory embeddings off'), search ranks by keywords only.
--keyword forces keyword ranking. JSON output says which ranking ran.`,
	Args:         cobra.MinimumNArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		limit := memFlags.limit
		if limit == 0 {
			limit = 10
		}
		f := memoryFilter(limit)
		f.Keyword = memFlags.keyword
		st, done := searchStore(cmd.Context(), !f.Keyword, cmd.ErrOrStderr())
		defer done()
		hits, ranking, err := st.SearchRanked(strings.Join(args, " "), f)
		if err != nil {
			return err
		}
		if memFlags.json {
			return printMemoryJSON(cmd.OutOrStdout(), map[string]interface{}{"query": strings.Join(args, " "), "ranking": ranking, "results": nonNilHits(hits)})
		}
		if len(hits) == 0 {
			cmd.Println("No matching memory entries.")
			return nil
		}
		es := make([]memory.Entry, len(hits))
		for i, h := range hits {
			es[i] = h.Entry
		}
		return printMemoryTable(cmd.OutOrStdout(), es)
	},
}

var memoryListCmd = &cobra.Command{
	Use:          "list",
	Short:        "List entries, newest first",
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		es, err := memoryStore().List(memoryFilter(memFlags.limit))
		if err != nil {
			return err
		}
		if memFlags.json {
			if es == nil {
				es = []memory.Entry{}
			}
			return printMemoryJSON(cmd.OutOrStdout(), map[string]interface{}{"entries": es})
		}
		if len(es) == 0 {
			cmd.Println("No memory entries yet. Add one with: promptconduit memory write \"<text>\"")
			return nil
		}
		return printMemoryTable(cmd.OutOrStdout(), es)
	},
}

var memoryShowCmd = &cobra.Command{
	Use:          "show <id>",
	Short:        "Show one entry in full",
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		e, err := memoryStore().Get(args[0])
		if err != nil {
			return err
		}
		return printMemoryEntry(cmd.OutOrStdout(), e, "")
	},
}

var memoryDeleteCmd = &cobra.Command{
	Use:   "delete <id>",
	Short: "Forget an entry (its text is erased; a tombstone keeps the id)",
	Long: `Erase an entry's text. A small tombstone file keeps the id so the deletion
can be carried to other copies of the store later. Prefer 'supersede' when a
decision changed; use 'delete' for entries that were wrong or should not
have been written.`,
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		if teamMemFlags.team {
			return runTeamDelete(cmd, args[0], "")
		}
		e, err := memoryStore().Delete(args[0])
		if errors.Is(err, memory.ErrTeamEntry) {
			local, _ := memoryStore().Get(args[0])
			return runTeamDelete(cmd, args[0], local.Team)
		}
		if err != nil {
			return err
		}
		if memFlags.json {
			return printMemoryJSON(cmd.OutOrStdout(), e)
		}
		cmd.Printf("Deleted %s\n", e.ID)
		return nil
	},
}

func memoryFilter(limit int) memory.Filter {
	return memory.Filter{Scope: memFlags.scope, Kind: memFlags.kind, All: memFlags.all, Limit: limit}
}

func memoryText(cmd *cobra.Command, args []string) (string, error) {
	if len(args) == 1 && args[0] == "-" {
		b, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 64<<10))
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	return strings.Join(args, " "), nil
}

func nonNilHits(h []memory.Hit) []memory.Hit {
	if h == nil {
		return []memory.Hit{}
	}
	return h
}

func printMemoryJSON(w io.Writer, v interface{}) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func printMemoryEntry(w io.Writer, e memory.Entry, verb string) error {
	if memFlags.json {
		return printMemoryJSON(w, e)
	}
	if verb != "" {
		_, _ = fmt.Fprintf(w, "%s %s\n\n", verb, e.ID)
	}
	_, _ = fmt.Fprintf(w, "id:          %s\nscope:       %s\nkind:        %s\ndate:        %s\nupdated_at:  %s\n", e.ID, e.Scope, e.Kind, e.Date, e.UpdatedAt)
	if e.Source != "" {
		_, _ = fmt.Fprintf(w, "source:      %s\n", e.Source)
	}
	if len(e.Supersedes) > 0 {
		_, _ = fmt.Fprintf(w, "supersedes:  %s\n", strings.Join(e.Supersedes, ", "))
	}
	if e.SupersededBy != "" {
		_, _ = fmt.Fprintf(w, "superseded:  by %s\n", e.SupersededBy)
	}
	if e.Private {
		_, _ = fmt.Fprintln(w, "private:     true")
	}
	if e.Team != "" {
		_, _ = fmt.Fprintf(w, "team:        %s (approved by the team; changes go through the team)\n", e.Team)
	}
	if e.Deleted {
		_, _ = fmt.Fprintln(w, "deleted:     true")
		return nil
	}
	_, _ = fmt.Fprintf(w, "\n%s\n", e.Body)
	return nil
}

func printMemoryTable(w io.Writer, es []memory.Entry) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tDATE\tSCOPE\tKIND\tTEXT")
	for _, e := range es {
		text := strings.Join(strings.Fields(e.Body), " ")
		if len(text) > 80 {
			text = text[:77] + "..."
		}
		if e.SupersededBy != "" {
			text = "(superseded) " + text
		}
		kind := e.Kind
		if e.IsTeam() {
			kind = "team " + kind
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", e.ID, e.Date, e.Scope, kind, text)
	}
	return tw.Flush()
}

func init() {
	addMemoryWriteFlags(memoryWriteCmd, true)
	addMemoryWriteFlags(memorySupersedeCmd, false)
	addMemoryFilterFlags(memorySearchCmd)
	memorySearchCmd.Flags().BoolVar(&memFlags.keyword, "keyword", false, "Rank by keywords only (BM25), without the embedding model")
	addMemoryFilterFlags(memoryListCmd)
	addTeamTargetFlags(memoryWriteCmd, true)
	addTeamTargetFlags(memorySupersedeCmd, true)
	memoryDeleteCmd.Flags().BoolVar(&teamMemFlags.team, "team", false, "Delete a team entry, or withdraw your own pending team proposal (a team entry in your store is deleted through the team without it)")
	memoryDeleteCmd.Flags().StringVar(&teamMemFlags.org, "org", "", "Team id, slug or name with --team (default: your only team, or $PROMPTCONDUIT_ORG)")
	memoryShowCmd.Flags().BoolVar(&memFlags.json, "json", false, "Output JSON")
	memoryDeleteCmd.Flags().BoolVar(&memFlags.json, "json", false, "Output JSON")
	memoryCmd.AddCommand(memoryWriteCmd, memorySearchCmd, memoryListCmd, memoryShowCmd, memorySupersedeCmd, memoryDeleteCmd)
}

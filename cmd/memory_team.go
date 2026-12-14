package cmd

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/logger"
	"github.com/promptconduit/cli/internal/memory"
	"github.com/spf13/cobra"
)

// Team memory: entries shared by everyone on a PromptConduit team. Members
// propose (memory write --team, memory promote); owners and admins approve
// or reject (memory approve|reject --team, the web app's Team page, or the
// team_memory_* MCP tools). Approved entries arrive in the local store on
// `memory sync` and in the session-start context, marked as team.

var teamMemFlags struct {
	team    bool
	org     string
	approve bool
	note    string
	status  string
}

func addTeamTargetFlags(c *cobra.Command, withApprove bool) {
	c.Flags().BoolVar(&teamMemFlags.team, "team", false, "Act on your team's shared memory instead of your own")
	c.Flags().StringVar(&teamMemFlags.org, "org", "", "Team id, slug or name with --team (default: your only team, or $PROMPTCONDUIT_ORG)")
	if withApprove {
		c.Flags().BoolVar(&teamMemFlags.approve, "approve", false, "With --team: approve it at once (owners and admins)")
	}
}

// apiTeamRemote reads a team's approved entries from the API.
type apiTeamRemote struct{ c *client.Client }

func (r apiTeamRemote) PullTeam(teamID string, since int64) (memory.PullPage, error) {
	var p memory.PullPage
	err := decodeData(r.c.PullTeamMemory(teamID, since), &p)
	return p, err
}

// teamMemoryTarget signs in and picks the team a team-memory command acts on.
func teamMemoryTarget(want string) (*client.Client, *client.Config, teamOrgInfo, error) {
	c, cfg, err := memorySyncClient()
	if err != nil {
		return nil, nil, teamOrgInfo{}, err
	}
	org, err := resolveTeamOrgFor(c, want)
	if err != nil {
		return nil, nil, teamOrgInfo{}, err
	}
	return c, cfg, org, nil
}

// syncTeamMemory pulls every team's approved entries into st, and tombstones
// the entries of teams the user is no longer on. A team the API refuses (for
// example over its plan's member cap) is reported and skipped.
func syncTeamMemory(st *memory.Store, c *client.Client, cfg *client.Config) ([]memory.TeamSyncReport, error) {
	orgs, err := listTeamOrgs(c)
	if err != nil {
		return nil, err
	}
	reps := []memory.TeamSyncReport{}
	var ids []string
	for _, o := range orgs {
		ids = append(ids, o.ID)
		rep, err := st.SyncTeam(apiTeamRemote{c}, cfg.APIURL, o.ID)
		if err != nil {
			rep.Refused = append(rep.Refused, memory.Skipped{ID: o.Slug, Reason: "team pull failed: " + err.Error()})
		}
		if rep.Pulled > 0 || len(rep.Refused) > 0 {
			reps = append(reps, rep)
		}
	}
	if err := st.MarkTeamsSynced(); err != nil {
		logger.Debug("recording the team memory pull: %v", err)
	}
	if n, err := st.DropTeamsExcept(cfg.APIURL, ids); err != nil {
		return reps, err
	} else if n > 0 {
		reps = append(reps, memory.TeamSyncReport{Team: "(teams you left)", Removed: n, Refused: []memory.Skipped{}})
	}
	return reps, nil
}

// syncOneTeam pulls one team right after a change, so the change shows up
// locally without waiting for the next sync. Failures are only logged.
func syncOneTeam(c *client.Client, cfg *client.Config, org teamOrgInfo) {
	if _, err := memoryStore().SyncTeam(apiTeamRemote{c}, cfg.APIURL, org.ID); err != nil {
		logger.Debug("team memory pull after change failed: %v", err)
	}
}

type teamEntryReply struct {
	Entry map[string]interface{} `json:"entry"`
}

// proposeTeamEntry sends a proposal; approve adds it at once (owners/admins).
func proposeTeamEntry(c *client.Client, org teamOrgInfo, e memory.Entry, promotedFrom string, approve bool) (map[string]interface{}, error) {
	if e.Private {
		return nil, errors.New("private entries never leave this machine, so they can't be shared with a team")
	}
	body := map[string]interface{}{
		"body": strings.TrimSpace(e.Body), "kind": e.Kind, "scope": e.Scope, "date": e.Date,
		"source": e.Source, "supersedes": nonNilStrings(e.Supersedes), "approve": approve,
	}
	if promotedFrom != "" {
		body["promoted_from"] = promotedFrom
	}
	resp := c.ProposeTeamMemory(org.ID, body)
	if !resp.Success {
		return nil, teamAPIError("failed to propose to "+org.Name, resp)
	}
	var out teamEntryReply
	if err := decodeData(resp, &out); err != nil {
		return nil, err
	}
	return out.Entry, nil
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func printTeamEntryResult(w io.Writer, org teamOrgInfo, entry map[string]interface{}, verb string) error {
	if memFlags.json {
		return printMemoryJSON(w, map[string]interface{}{"organization": org.jsonRef(), "entry": entry})
	}
	id, _ := entry["id"].(string)
	status, _ := entry["status"].(string)
	_, _ = fmt.Fprintf(w, "%s %s in %s (%s).\n", verb, id, org.Name, status)
	switch status {
	case "pending":
		_, _ = fmt.Fprintln(w, "An owner or admin reviews it: promptconduit memory proposals --team")
	case "approved":
		_, _ = fmt.Fprintln(w, "Every member gets it on their next promptconduit memory sync.")
	}
	return nil
}

// ---- commands ----

var memoryPromoteCmd = &cobra.Command{
	Use:   "promote <id>",
	Short: "Propose one of your entries to your team's shared memory",
	Long: `Send a copy of a personal entry to your team as a proposal. An owner or admin
approves it (owners and admins can pass --approve to add it at once); then
every member's agents get it. Your entry stays as it is.

Private entries, entries matching your deny list and anything that looks like
a street address are never promoted.`,
	Args:         cobra.ExactArgs(1),
	SilenceUsage: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		st := memoryStore()
		e, err := st.Get(args[0])
		if err != nil {
			return err
		}
		if err := st.PromotionRefusal(e); err != nil {
			return err
		}
		c, cfg, org, err := teamMemoryTarget(teamMemFlags.org)
		if err != nil {
			return err
		}
		// Team supersedes may only name team entries; a personal history doesn't carry over.
		e.Supersedes = nil
		entry, err := proposeTeamEntry(c, org, e, e.ID, teamMemFlags.approve)
		if err != nil {
			return err
		}
		if teamMemFlags.approve {
			syncOneTeam(c, cfg, org)
		}
		return printTeamEntryResult(cmd.OutOrStdout(), org, entry, "Promoted "+e.ID+" as")
	},
}

// runTeamProposals lists a team's proposals (memory proposals --team).
func runTeamProposals(cmd *cobra.Command) error {
	c, _, org, err := teamMemoryTarget(teamMemFlags.org)
	if err != nil {
		return err
	}
	status := strings.ToLower(proposalFlags.status)
	switch status {
	case "pending", "approved", "rejected", "all":
	default:
		return fmt.Errorf("--status must be pending, approved, rejected or all, got %q", proposalFlags.status)
	}
	resp := c.ListTeamMemory(org.ID, status)
	if !resp.Success {
		return teamAPIError("failed to list team memory", resp)
	}
	if proposalFlags.json {
		return printMemoryJSON(cmd.OutOrStdout(), withOrg(resp.Data, org))
	}
	raw, _ := resp.Data["entries"].([]interface{})
	canReview, _ := resp.Data["canReview"].(bool)
	w := cmd.OutOrStdout()
	if len(raw) == 0 {
		if status == "pending" {
			_, _ = fmt.Fprintf(w, "No team memory proposals waiting in %s.\n", org.Name)
		} else {
			_, _ = fmt.Fprintf(w, "No team memory entries in %s.\n", org.Name)
		}
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "ID\tSTATUS\tSCOPE\tKIND\tBY\tTEXT")
	for _, r := range raw {
		m, _ := r.(map[string]interface{})
		by := ""
		if p, ok := m["proposed_by"].(map[string]interface{}); ok {
			by = jsonStr(p["name"])
		}
		text := strings.Join(strings.Fields(jsonStr(m["body"])), " ")
		if len(text) > 70 {
			text = text[:67] + "..."
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", jsonStr(m["id"]), jsonStr(m["status"]), jsonStr(m["scope"]), jsonStr(m["kind"]), by, text)
	}
	_ = tw.Flush()
	if status == "pending" && canReview {
		_, _ = fmt.Fprintln(w, "\nApprove with: promptconduit memory approve <id> --team   Reject with: promptconduit memory reject <id> --team --note \"why\"")
	}
	return nil
}

func runTeamApprove(cmd *cobra.Command, id string) error {
	c, cfg, org, err := teamMemoryTarget(teamMemFlags.org)
	if err != nil {
		return err
	}
	edits := map[string]interface{}{}
	if approveFlags.text != "" {
		edits["body"] = approveFlags.text
	}
	if approveFlags.scope != "" {
		edits["scope"] = approveFlags.scope
	}
	if approveFlags.kind != "" {
		edits["kind"] = approveFlags.kind
	}
	resp := c.ApproveTeamMemory(org.ID, strings.ToUpper(id), edits)
	if !resp.Success {
		return teamAPIError("failed to approve", resp)
	}
	var out teamEntryReply
	if err := decodeData(resp, &out); err != nil {
		return err
	}
	syncOneTeam(c, cfg, org)
	memFlags.json = approveFlags.json
	return printTeamEntryResult(cmd.OutOrStdout(), org, out.Entry, "Approved")
}

func runTeamReject(cmd *cobra.Command, id string) error {
	c, _, org, err := teamMemoryTarget(teamMemFlags.org)
	if err != nil {
		return err
	}
	resp := c.RejectTeamMemory(org.ID, strings.ToUpper(id), teamMemFlags.note)
	if !resp.Success {
		return teamAPIError("failed to reject", resp)
	}
	if proposalFlags.json {
		return printMemoryJSON(cmd.OutOrStdout(), withOrg(resp.Data, org))
	}
	cmd.Printf("Rejected %s in %s\n", strings.ToUpper(id), org.Name)
	return nil
}

// runTeamDelete deletes a team entry (owners/admins) or withdraws your own
// pending proposal, then pulls so the local copy turns into a tombstone.
func runTeamDelete(cmd *cobra.Command, id, teamID string) error {
	want := teamMemFlags.org
	if want == "" {
		want = teamID
	}
	c, cfg, org, err := teamMemoryTarget(want)
	if err != nil {
		return err
	}
	resp := c.DeleteTeamMemory(org.ID, strings.ToUpper(id))
	if !resp.Success {
		return teamAPIError("failed to delete", resp)
	}
	syncOneTeam(c, cfg, org)
	if memFlags.json {
		return printMemoryJSON(cmd.OutOrStdout(), withOrg(resp.Data, org))
	}
	cmd.Printf("Deleted %s from %s's memory. Members lose it on their next memory sync.\n", strings.ToUpper(id), org.Name)
	return nil
}

func init() {
	addTeamTargetFlags(memoryPromoteCmd, true)
	memoryPromoteCmd.Flags().BoolVar(&memFlags.json, "json", false, "Output JSON")
	memoryCmd.AddCommand(memoryPromoteCmd)
}

// writeTeamEntry proposes e to the team (memory write --team, and supersede
// of a team entry).
func writeTeamEntry(cmd *cobra.Command, e memory.Entry) error {
	if e.Private {
		return errors.New("--private and --team don't go together: private entries never leave this machine")
	}
	if memory.LooksLikeStreetAddress(e.Body + "\n" + e.Source) {
		return errors.New("refused: the text looks like it contains a street address")
	}
	c, cfg, org, err := teamMemoryTarget(teamMemFlags.org)
	if err != nil {
		return err
	}
	entry, err := proposeTeamEntry(c, org, e, "", teamMemFlags.approve)
	if err != nil {
		return err
	}
	if teamMemFlags.approve {
		syncOneTeam(c, cfg, org)
	}
	verb := "Proposed"
	if teamMemFlags.approve {
		verb = "Added"
	}
	return printTeamEntryResult(cmd.OutOrStdout(), org, entry, verb)
}

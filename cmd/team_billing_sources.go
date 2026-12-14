package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/mcp"
	"github.com/spf13/cobra"
)

// Billing sources: the real vendor bill next to PromptConduit's estimate.
// A team owner connects a vendor admin key (Anthropic today); the service
// imports billed spend daily, and team spend shows billed vs estimated with
// the variance. The key is sent once over HTTPS and never shown again.

var (
	billingSourceOff bool
	billingSourceYes bool
)

var teamBillingSourcesCmd = &cobra.Command{
	Use:   "billing-sources",
	Short: "Real vendor bills next to estimates (billed vs estimated, variance)",
	Long: `Show the vendor bills imported for the team and how they compare with
PromptConduit's estimate for the same models over the period.

Team owners connect an Anthropic Admin API key (sk-ant-admin…). It's checked,
stored encrypted, and used only to read the organization's cost report once a
day; the last 90 days are imported on connect. Pass - to read the key from
stdin and keep it out of your shell history.

Examples:
  promptconduit team billing-sources
  promptconduit team billing-sources --period 90d --json
  pbpaste | promptconduit team billing-sources anthropic -
  promptconduit team billing-sources anthropic --disconnect --yes`,
	Args: cobra.NoArgs,
	RunE: runTeamBillingSources,
}

var teamBillingSourcesAnthropicCmd = &cobra.Command{
	Use:   "anthropic [admin-key|-]",
	Short: "Connect an Anthropic Admin API key, or remove it with --disconnect (owners)",
	Long: `Connect an Anthropic Admin API key so the team's real Anthropic bill shows
next to the estimate. The key is test-read first, so a wrong key fails now.
Pass - to read the key from stdin. --disconnect --yes removes the key and the
bills imported with it.`,
	Args: cobra.MaximumNArgs(1),
	RunE: runTeamBillingSourcesAnthropic,
}

func init() {
	teamBillingSourcesCmd.PersistentFlags().StringVarP(&teamPeriod, "period", "p", "30d", "Time period (7d, 30d, 90d)")
	teamBillingSourcesAnthropicCmd.Flags().BoolVar(&billingSourceOff, "disconnect", false, "Remove the key and its imported bills")
	teamBillingSourcesAnthropicCmd.Flags().BoolVar(&billingSourceYes, "yes", false, "Confirm --disconnect")
	teamBillingSourcesCmd.AddCommand(teamBillingSourcesAnthropicCmd)
	teamCmd.AddCommand(teamBillingSourcesCmd)
	silenceUsage(teamBillingSourcesCmd)
}

func runTeamBillingSources(cmd *cobra.Command, args []string) error {
	period, err := checkPeriod(teamPeriod)
	if err != nil {
		return err
	}
	return teamRun(func(c *client.Client, org teamOrgInfo) error {
		resp := c.ListBillingSources(org.ID, period)
		if !resp.Success {
			return teamAPIError("failed to get billing sources", resp)
		}
		return outputBillingSources(org, resp.Data, "")
	})
}

func runTeamBillingSourcesAnthropic(cmd *cobra.Command, args []string) error {
	switch {
	case billingSourceOff && len(args) > 0:
		return fmt.Errorf("pass a key or --disconnect, not both")
	case !billingSourceOff && len(args) == 0:
		return fmt.Errorf("pass an Anthropic Admin API key (or - to read it from stdin), or --disconnect --yes")
	case billingSourceOff && !billingSourceYes:
		return fmt.Errorf("--disconnect deletes the key and the bills imported with it. Re-run with --yes to confirm")
	}
	return teamRun(func(c *client.Client, org teamOrgInfo) error {
		if billingSourceOff {
			resp := c.DisconnectBillingSource(org.ID, "anthropic")
			if !resp.Success {
				return teamAPIError("failed to disconnect Anthropic", resp)
			}
			return outputBillingSources(org, resp.Data, "Anthropic billing source disconnected.")
		}
		key, err := secretArg(args[0], os.Stdin, "key")
		if err != nil {
			return err
		}
		if !strings.HasPrefix(key, "sk-ant-admin") {
			return fmt.Errorf("that isn't an Anthropic Admin API key (they start with sk-ant-admin)")
		}
		resp := c.ConnectBillingSource(org.ID, "anthropic", key)
		if !resp.Success {
			return teamAPIError("failed to connect Anthropic", resp)
		}
		return outputBillingSources(org, resp.Data, "Anthropic connected; the last 90 days of bills are importing.")
	})
}

// secretArg returns arg, or reads it from stdin when arg is "-".
func secretArg(arg string, stdin io.Reader, what string) (string, error) {
	if arg != "-" {
		return strings.TrimSpace(arg), nil
	}
	b, err := io.ReadAll(io.LimitReader(stdin, 4096))
	if err != nil {
		return "", fmt.Errorf("failed to read the %s from stdin: %w", what, err)
	}
	if s := strings.TrimSpace(string(b)); s != "" {
		return s, nil
	}
	return "", fmt.Errorf("no %s on stdin", what)
}

func outputBillingSources(org teamOrgInfo, data map[string]interface{}, note string) error {
	if teamJSON {
		return outputJSON(withOrg(data, org))
	}
	if note != "" {
		fmt.Println(note)
	}
	return writeBillingSources(os.Stdout, org, data)
}

func writeBillingSources(out io.Writer, org teamOrgInfo, data map[string]interface{}) error {
	sources, _ := data["sources"].([]interface{})
	_, _ = fmt.Fprintf(out, "%s billing sources\n\n", org.Name)
	if len(sources) == 0 {
		if enabled, ok := data["enabled"].(bool); ok && !enabled {
			_, _ = fmt.Fprintln(out, "  Not available on this server yet.")
			return nil
		}
		_, _ = fmt.Fprintln(out, "  None connected. A team owner can run:")
		_, _ = fmt.Fprintln(out, "  promptconduit team billing-sources anthropic -   (paste the sk-ant-admin… key)")
		return nil
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, s := range sources {
		m, _ := s.(map[string]interface{})
		status := "imported " + orUnknown(trimDay(jsonStr(m["lastImportAt"])), "not yet")
		if jsonStr(m["status"]) == "error" {
			status = "last import failed: " + jsonStr(m["lastError"])
		}
		_, _ = fmt.Fprintf(w, "  %s\tkey …%s\t%s\n", jsonStr(m["vendor"]), jsonStr(m["keyHint"]), status)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "\nLast %s\n", jsonStr(data["period"]))
	writeBilledLines(out, data["billed"])
	return nil
}

// writeBilledLines prints billed vs estimated per vendor; nothing when none.
func writeBilledLines(out io.Writer, billed interface{}) {
	rows, _ := billed.([]interface{})
	for _, r := range rows {
		m, _ := r.(map[string]interface{})
		_, _ = fmt.Fprintf(out, "  Billed (%s)  %s · estimated %s · variance %s\n",
			jsonStr(m["vendor"]), fmtUSD(jsonNum(m["billedUsd"])), fmtUSD(jsonNum(m["estimatedUsd"])), fmtVariance(m["variancePct"]))
	}
}

func fmtVariance(v interface{}) string {
	f, ok := v.(float64)
	if !ok {
		return "n/a"
	}
	return fmt.Sprintf("%+.1f%%", f)
}

func trimDay(iso string) string {
	if len(iso) >= 16 {
		return strings.Replace(iso[:16], "T", " ", 1) + " UTC"
	}
	return iso
}

// ---- MCP ----

func billingSourceMCPTools() []*mcp.Tool {
	return []*mcp.Tool{
		{
			Name:  "team_billing_sources",
			Title: "Team vendor bills vs estimates",
			Description: "Real vendor bills imported for the team (Anthropic Admin API today): which sources are connected (last 4 characters of the key only), " +
				"when each last imported, and billed vs estimated USD per vendor for the period with variancePct. " +
				"An owner connects a key with `promptconduit team billing-sources anthropic -` or on the team page; never ask the user to paste a key into the chat.",
			InputSchema: objectSchema(schemaProps{"org": orgProp, "period": periodProp}),
			Annotations: readOnly("Team vendor bills vs estimates"),
			Handler:     toolTeamBillingSources,
		},
		{
			Name:  "team_disconnect_billing_source",
			Title: "Disconnect a vendor bill import",
			Description: "Remove a team's vendor admin key and the bills imported with it (owners). " +
				"Only call this after the user has explicitly agreed, and pass confirm: true.",
			InputSchema: objectSchema(schemaProps{
				"org":     orgProp,
				"vendor":  strProp("Vendor to disconnect.", "anthropic"),
				"confirm": confirmProp,
			}, "vendor", "confirm"),
			Annotations: teamWrite("Disconnect a vendor bill import", true, true),
			Handler:     toolTeamDisconnectBillingSource,
		},
	}
}

func toolTeamBillingSources(_ context.Context, raw json.RawMessage) (interface{}, error) {
	var a struct {
		Org    string `json:"org"`
		Period string `json:"period"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	period, err := checkPeriod(a.Period)
	if err != nil {
		return nil, err
	}
	return teamCall(a.Org, func(c *client.Client, o teamOrgInfo) (interface{}, error) {
		return teamData("failed to get billing sources", c.ListBillingSources(o.ID, period), o)
	})
}

func toolTeamDisconnectBillingSource(_ context.Context, raw json.RawMessage) (interface{}, error) {
	var a struct {
		Org     string `json:"org"`
		Vendor  string `json:"vendor"`
		Confirm bool   `json:"confirm"`
	}
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.Vendor != "anthropic" {
		return nil, fmt.Errorf("vendor must be anthropic")
	}
	if !a.Confirm {
		return nil, fmt.Errorf("disconnecting deletes the key and its imported bills; it needs confirm: true, after the user has agreed")
	}
	return teamCall(a.Org, func(c *client.Client, o teamOrgInfo) (interface{}, error) {
		return teamData("failed to disconnect billing source", c.DisconnectBillingSource(o.ID, a.Vendor), o)
	})
}

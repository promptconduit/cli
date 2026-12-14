package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Team (organization) endpoints. These are the same reads and writes the web
// dashboard's team page uses, authenticated with the CLI's API key, so an
// agent can run team spend governance without opening the dashboard.

func orgPath(orgID, suffix string) string {
	return "/v1/organizations/" + url.PathEscape(orgID) + suffix
}

// ListOrganizations returns the organizations the user belongs to.
func (c *Client) ListOrganizations() *APIResponse {
	return c.Get("/v1/organizations", nil)
}

// CreateOrganization creates a team with the caller as owner. attachHistory
// adds the owner's last 30 days of usage to the new team.
func (c *Client) CreateOrganization(name, slug string, attachHistory bool) *APIResponse {
	body := map[string]interface{}{"name": name, "attachHistory": attachHistory}
	if slug != "" {
		body["slug"] = slug
	}
	return c.jsonRequest("POST", "/v1/organizations", body)
}

// InviteMember creates an invite; the reply carries the invite URL to share.
func (c *Client) InviteMember(orgID, email, role string) *APIResponse {
	return c.jsonRequest("POST", orgPath(orgID, "/invites"), map[string]string{"email": email, "role": role})
}

// AcceptInvite joins the team an invite token belongs to.
func (c *Client) AcceptInvite(token string) *APIResponse {
	return c.jsonRequest("POST", "/v1/organizations/invites/"+url.PathEscape(token)+"/accept", map[string]string{})
}

// AttachHistory shares the caller's last 30 days of usage with a team.
func (c *Client) AttachHistory(orgID string) *APIResponse {
	return c.jsonRequest("POST", orgPath(orgID, "/attach-history"), map[string]string{})
}

// ListOrgMembers returns an organization's active members.
func (c *Client) ListOrgMembers(orgID string) *APIResponse {
	return c.Get(orgPath(orgID, "/members"), nil)
}

// GetTeamCost returns team spend totals and breakdowns for a period (7d|30d|90d).
func (c *Client) GetTeamCost(orgID, period string) *APIResponse {
	return c.Get(orgPath(orgID, "/analytics/cost"), map[string]string{"period": period})
}

// GetTeamSavings returns the team savings report for a period.
func (c *Client) GetTeamSavings(orgID, period string) *APIResponse {
	return c.Get(orgPath(orgID, "/analytics/savings"), map[string]string{"period": period})
}

// GetTeamSkillsImpact returns each member's sessions before vs after their
// approved skills, with the team's estimated monthly saving.
func (c *Client) GetTeamSkillsImpact(orgID string) *APIResponse {
	return c.Get(orgPath(orgID, "/skills/impact"), nil)
}

// ListBudgets returns the organization's monthly budgets with month-to-date spend.
func (c *Client) ListBudgets(orgID string) *APIResponse {
	return c.Get(orgPath(orgID, "/budgets"), nil)
}

// SetBudget creates or updates the monthly budget for a scope (org, repo, member).
// scopeValue is the repo name or member user id; empty for org. enforce,
// when not nil, turns blocking on or off (the hook stops agents at the cap);
// nil keeps the budget's current setting.
func (c *Client) SetBudget(orgID, scope, scopeValue string, monthlyUSD float64, enforce *bool) *APIResponse {
	body := map[string]interface{}{
		"scope":      scope,
		"scopeValue": scopeValue,
		"monthlyUsd": monthlyUSD,
	}
	if enforce != nil {
		body["enforce"] = *enforce
	}
	return c.jsonRequest("POST", orgPath(orgID, "/budgets"), body)
}

// DeleteBudget removes a budget by id.
func (c *Client) DeleteBudget(orgID, budgetID string) *APIResponse {
	return c.deleteRequest(orgPath(orgID, "/budgets/"+url.PathEscape(budgetID)))
}

// SetRepoClient tags a repo with a client; an empty client clears the tag.
func (c *Client) SetRepoClient(orgID, repoName, clientName string) *APIResponse {
	return c.jsonRequest("PUT", orgPath(orgID, "/repo-clients"), map[string]string{
		"repoName": repoName,
		"client":   clientName,
	})
}

// ExportTeamCost returns team spend as CSV, grouped by client|repo|member|pr|day.
// On failure the CSV is empty and the APIResponse carries the error (with the
// problem body parsed into Data, like every other call); it is nil on success.
func (c *Client) ExportTeamCost(orgID, period, by string) (string, *APIResponse) {
	return c.getText(orgPath(orgID, "/analytics/export"), url.Values{"period": {period}, "by": {by}})
}

// GetTeamSkillsBundle returns the team's skill bundle for one repo: the
// capped index plus one SKILL.md per skill, built from every member's
// approved skills for that repo (format: skills.ParseBundle). Errors come
// back the same way as ExportTeamCost's.
func (c *Client) GetTeamSkillsBundle(orgID, repoName string) (string, *APIResponse) {
	return c.getText(orgPath(orgID, "/skills/export"), url.Values{"repo": {repoName}})
}

// getText GETs a non-JSON body (CSV, markdown). On failure the text is empty
// and the APIResponse carries the error, with the problem body parsed into
// Data like every other call; it is nil on success.
func (c *Client) getText(path string, q url.Values) (string, *APIResponse) {
	fail := func(msg string) (string, *APIResponse) {
		return "", &APIResponse{Success: false, Error: msg}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(c.config.TimeoutSeconds)*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, "GET", c.config.APIURL+path+"?"+q.Encode(), nil)
	if err != nil {
		return fail(fmt.Sprintf("failed to create request: %v", err))
	}
	c.setHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fail(fmt.Sprintf("request failed: %v", err))
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fail(fmt.Sprintf("failed to read response: %v", err))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		res := &APIResponse{StatusCode: resp.StatusCode, Error: fmt.Sprintf("HTTP %d: %s", resp.StatusCode, string(body))}
		_ = json.Unmarshal(body, &res.Data)
		return "", res
	}
	return string(body), nil
}

// ---- billing ----
//
// The CLI never sees card details: checkout and portal return a hosted Stripe
// URL for the user to open in a browser.

// GetTeamBilling returns the team's plan, seats and subscription status.
func (c *Client) GetTeamBilling(orgID string) *APIResponse {
	return c.Get(orgPath(orgID, "/billing"), nil)
}

// CreateTeamCheckout starts a subscription for a paid tier and returns the
// hosted checkout URL. campaign holds optional utm_* attribution
// (utm_source, utm_medium, utm_campaign, utm_content) that the server copies
// into the payment metadata; empty values are left out.
func (c *Client) CreateTeamCheckout(orgID, tier string, campaign map[string]string) *APIResponse {
	body := map[string]string{"tier": tier}
	for k, v := range campaign {
		if v != "" {
			body[k] = v
		}
	}
	return c.jsonRequest("POST", orgPath(orgID, "/billing/checkout"), body)
}

// CreateTeamBillingPortal returns a hosted billing portal URL (change plan,
// update card, cancel).
func (c *Client) CreateTeamBillingPortal(orgID string) *APIResponse {
	return c.jsonRequest("POST", orgPath(orgID, "/billing/portal"), map[string]string{})
}

// ---- members ----

// UpdateMemberRole changes a member's role. memberID is the membership id
// from ListOrgMembers, not the user id.
func (c *Client) UpdateMemberRole(orgID, memberID, role string) *APIResponse {
	return c.jsonRequest("PATCH", orgPath(orgID, "/members/"+url.PathEscape(memberID)), map[string]string{"role": role})
}

// RemoveMember removes a member from the team (membership id).
func (c *Client) RemoveMember(orgID, memberID string) *APIResponse {
	return c.deleteRequest(orgPath(orgID, "/members/"+url.PathEscape(memberID)))
}

// ---- Slack budget alerts ----

// ConnectSlackAlerts saves a Slack incoming webhook for budget alerts. The API
// posts a test message first and rejects a webhook that doesn't work.
func (c *Client) ConnectSlackAlerts(orgID, webhookURL string) *APIResponse {
	return c.jsonRequest("PUT", orgPath(orgID, "/budget-alerts/slack"), map[string]string{"webhookUrl": webhookURL})
}

// ListBillingSources returns the team's connected vendor bills and billed vs
// estimated USD per vendor for a period (7d|30d|90d).
func (c *Client) ListBillingSources(orgID, period string) *APIResponse {
	return c.Get(orgPath(orgID, "/billing-sources"), map[string]string{"period": period})
}

// ConnectBillingSource stores a vendor admin key for the team (owners). The
// service test-reads it before storing it encrypted.
func (c *Client) ConnectBillingSource(orgID, vendor, apiKey string) *APIResponse {
	return c.jsonRequest("PUT", orgPath(orgID, "/billing-sources/"+url.PathEscape(vendor)), map[string]string{"apiKey": apiKey})
}

// DisconnectBillingSource removes a vendor admin key and its imported bills (owners).
func (c *Client) DisconnectBillingSource(orgID, vendor string) *APIResponse {
	return c.deleteRequest(orgPath(orgID, "/billing-sources/"+url.PathEscape(vendor)))
}

// DisconnectSlackAlerts stops posting budget alerts to Slack.
func (c *Client) DisconnectSlackAlerts(orgID string) *APIResponse {
	return c.deleteRequest(orgPath(orgID, "/budget-alerts/slack"))
}

// ---- personal cloud data ----

// GetMyCost returns your own synced spend for a period (7d|30d|90d).
func (c *Client) GetMyCost(period string) *APIResponse {
	return c.Get("/v1/me/analytics/cost", map[string]string{"period": period})
}

// GetMyTrends returns your agent coaching trends for a period (7d|30d|90d).
func (c *Client) GetMyTrends(period string) *APIResponse {
	return c.Get("/v1/me/trends", map[string]string{"period": period})
}

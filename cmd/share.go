package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/promptconduit/cli/internal/client"
	"github.com/promptconduit/cli/internal/share"
	"github.com/spf13/cobra"
)

// shareInput is what the command and the share_preview MCP tool both accept.
type shareInput struct {
	Dir      string   `json:"dir"`
	Title    string   `json:"title"`
	Name     string   `json:"name"`
	Repo     string   `json:"repo"`
	Note     string   `json:"note"`
	Since    string   `json:"since"`
	Sessions []string `json:"sessions"`
	Hide     []int    `json:"hide"`
	Redact   []string `json:"redact"`
	Outputs  bool     `json:"outputs"`
}

const defaultShareExpiry = "90d"

var (
	shareIn      shareInput
	shareExpires string
	sharePreview bool
	shareYes     bool
	shareOut     string
	shareJSON    bool
)

var shareCmd = &cobra.Command{
	Use:   "share",
	Short: "Share how you built a project: your prompts and tool calls, as one link",
	Long: `Turn the Claude Code and Cursor sessions of a project into one page with your
prompts, the replies and the tool calls. Made for take-home exercises that ask
for your prompt history, and for showing other engineers how you work.

Run it in the project. It builds the page on your machine, opens a preview, and
publishes only after you say yes. The preview is the page a reader gets.

Before the preview, secrets, email addresses and your account name are masked,
files that usually hold credentials are left out, and so is tool output unless
you pass --outputs. No filter catches everything: read the preview.

Links are unlisted and expire after 90 days. Take one down at any time with
'promptconduit share revoke'. With --out nothing is uploaded and no account is
needed.`,
	Example: `  promptconduit share                                  # preview, then publish
  promptconduit share --name "Ada Lovelace" --title "Chat app take-home"
  promptconduit share --hide 4,9 --redact "Acme Corp"  # leave prompts out, mask words
  promptconduit share --out PROMPTS.md                 # a file for your repo, no upload
  promptconduit share --preview --json                 # build a draft for an agent to publish
  promptconduit share list
  promptconduit share revoke https://promptconduit.dev/s/...`,
	Args: cobra.NoArgs,
	RunE: runShare,
}

var sharePublishCmd = &cobra.Command{
	Use:   "publish <draft-id>",
	Short: "Publish a draft made with --preview, exactly as previewed",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		silenceUsage(cmd)
		if !shareYes {
			_, doc, err := share.LoadDraft(args[0])
			if err != nil {
				return err
			}
			if !stdinIsTerminal() {
				return fmt.Errorf("nothing published: this needs a yes. Read the preview, then add --yes")
			}
			if !confirmDefaultNo(fmt.Sprintf("Publish %q? Anyone with the link can read it.", doc.Title)) {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "Nothing published.")
				return nil
			}
		}
		res, err := publishDraft(args[0], shareExpires)
		if err != nil {
			return err
		}
		return printPublished(cmd.OutOrStdout(), res, shareJSON)
	},
}

var shareListCmd = &cobra.Command{
	Use:   "list",
	Short: "List your live links",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		silenceUsage(cmd)
		data, err := listShares()
		if err != nil {
			return err
		}
		if shareJSON {
			return writeIndented(cmd.OutOrStdout(), data)
		}
		rows, _ := data["shares"].([]interface{})
		if len(rows) == 0 {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "No live links. Make one with: promptconduit share")
			return nil
		}
		tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "TITLE\tPROMPTS\tCREATED\tEXPIRES\tLINK")
		for _, r := range rows {
			m, _ := r.(map[string]interface{})
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", jsonStr(m["title"]), fmtCount(jsonNum(m["prompt_count"])),
				dayOf(m["created_at"], "-"), dayOf(m["expires_at"], "never"), jsonStr(m["url"]))
		}
		return tw.Flush()
	},
}

var shareRevokeCmd = &cobra.Command{
	Use:   "revoke <link|id>",
	Short: "Take a link down and delete what it showed",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		silenceUsage(cmd)
		id, err := revokeShare(args[0])
		if err != nil {
			return err
		}
		if shareJSON {
			return writeIndented(cmd.OutOrStdout(), map[string]interface{}{"id": id, "revoked": true})
		}
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Link taken down. The page and its content are deleted.")
		return nil
	},
}

func init() {
	f := shareCmd.Flags()
	f.StringVar(&shareIn.Dir, "dir", "", "project directory (default: the current repository)")
	f.StringVar(&shareIn.Title, "title", "", "page title (default: the directory name)")
	f.StringVar(&shareIn.Name, "name", "", "your name, shown on the page (default: none)")
	f.StringVar(&shareIn.Repo, "repo", "", `link to the code (default: the origin remote; "none" leaves it out)`)
	f.StringVar(&shareIn.Note, "note", "", "a short introduction for the reader")
	f.StringVar(&shareIn.Since, "since", "", "only sessions active since a date (2026-12-20) or age (48h, 7d)")
	f.StringSliceVar(&shareIn.Sessions, "session", nil, "only this session id, or its first characters (repeatable)")
	f.IntSliceVar(&shareIn.Hide, "hide", nil, "prompt numbers to leave out, as shown in the preview; the gap stays visible")
	f.StringArrayVar(&shareIn.Redact, "redact", nil, "also mask this word or phrase (repeatable)")
	f.BoolVar(&shareIn.Outputs, "outputs", false, "include what tools printed (shortened)")
	f.BoolVar(&sharePreview, "preview", false, "build and preview only; publish later with 'share publish'")
	f.StringVarP(&shareOut, "out", "o", "", "write a .md, .html or .json file instead of publishing")
	for _, c := range []*cobra.Command{shareCmd, sharePublishCmd} {
		c.Flags().BoolVarP(&shareYes, "yes", "y", false, "publish without asking")
		c.Flags().StringVar(&shareExpires, "expires", defaultShareExpiry, `how long the link works: days (30d) or "never"`)
	}
	for _, c := range []*cobra.Command{shareCmd, sharePublishCmd, shareListCmd, shareRevokeCmd} {
		c.Flags().BoolVar(&shareJSON, "json", false, "print JSON")
	}
	shareCmd.MarkFlagsMutuallyExclusive("preview", "yes", "out")
	shareCmd.AddCommand(sharePublishCmd, shareListCmd, shareRevokeCmd)
	rootCmd.AddCommand(shareCmd)
}

func runShare(cmd *cobra.Command, args []string) error {
	silenceUsage(cmd)
	out := cmd.OutOrStdout()
	if _, err := parseExpiry(shareExpires); err != nil {
		return err
	}
	doc, err := buildShare(shareIn, time.Now())
	if err != nil {
		return err
	}

	if shareOut != "" {
		if err := writeShareFile(shareOut, doc); err != nil {
			return err
		}
		if shareJSON {
			return writeIndented(out, map[string]interface{}{"path": shareOut, "stats": doc.Stats(), "redactions": doc.Redactions})
		}
		printShareSummary(out, doc)
		_, _ = fmt.Fprintf(out, "\nWrote %s. Read it before you send it.\n", shareOut)
		return nil
	}

	draft, err := share.SaveDraft(doc)
	if err != nil {
		return err
	}
	if sharePreview {
		if shareJSON {
			return writeIndented(out, draftJSON(doc, draft))
		}
		printShareSummary(out, doc)
		openPreview(cmd, draft)
		_, _ = fmt.Fprintf(out, "\nPublish it with: promptconduit share publish %s\n", draft.ID)
		return nil
	}

	if !shareYes {
		if !shareJSON {
			printShareSummary(out, doc)
		}
		if !stdinIsTerminal() {
			return fmt.Errorf("nothing published: this needs a yes. Look at %s, then run: promptconduit share publish %s", draft.HTMLPath, draft.ID)
		}
		openPreview(cmd, draft)
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "\nCheck the preview. Leave a prompt out with --hide <number>, mask a word with --redact.")
		if !confirmDefaultNo("Publish this page? Anyone with the link can read it.") {
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Nothing published. The draft stays on this machine: promptconduit share publish %s\n", draft.ID)
			return nil
		}
	}
	res, err := publishDraft(draft.ID, shareExpires)
	if err != nil {
		return err
	}
	return printPublished(out, res, shareJSON)
}

// buildShare fills in what the author didn't say and builds the document.
func buildShare(in shareInput, now time.Time) (*share.Doc, error) {
	dir := in.Dir
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		dir = wd
		if root := gitLine(wd, "rev-parse", "--show-toplevel"); root != "" {
			dir = filepath.FromSlash(root)
		}
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", dir)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	if holdsHome(dir, home) {
		return nil, fmt.Errorf("%s holds every project you have. Run this in the project to share, or pass --dir", dir)
	}
	since, err := parseShareSince(in.Since, now)
	if err != nil {
		return nil, err
	}
	repo := in.Repo
	switch repo {
	case "":
		repo = gitLine(dir, "remote", "get-url", "origin")
	case "none":
		repo = ""
	}
	doc, err := share.Build(share.Options{
		Home: home, Dir: dir, Title: in.Title, Author: in.Name, RepoURL: repo, Note: in.Note,
		Generator: "promptconduit " + Version, Since: since, Sessions: in.Sessions, Hide: in.Hide,
		Words: in.Redact, Outputs: in.Outputs, Now: now, Numbered: share.CheckNumbers(dir),
	})
	if err == share.ErrNoSessions {
		return nil, fmt.Errorf("%w (%s). Claude Code deletes transcripts after 30 days by default; pass --dir if you worked from another directory", err, prettyDir(dir))
	}
	return doc, err
}

// holdsHome reports whether dir is the home directory or above it, by any
// spelling.
func holdsHome(dir, home string) bool {
	for _, d := range []string{dir, realPath(dir)} {
		for _, h := range []string{home, realPath(home)} {
			if rel, err := filepath.Rel(d, h); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return true
			}
		}
	}
	return false
}

func realPath(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return p
}

func gitLine(dir string, args ...string) string {
	b, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func parseShareSince(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t, nil
	}
	if n, ok := parseDays(s); ok {
		return now.AddDate(0, 0, -n), nil
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return now.Add(-d), nil
	}
	return time.Time{}, usageError{fmt.Errorf("--since takes a date (2026-12-20) or an age (48h, 7d), not %q", s)}
}

func parseDays(s string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
	return n, err == nil && n > 0 && strings.HasSuffix(s, "d")
}

// parseExpiry returns the link's life in days; 0 means it never expires.
func parseExpiry(s string) (int, error) {
	if s == "never" {
		return 0, nil
	}
	if n, ok := parseDays(s); ok && n <= 365 {
		return n, nil
	}
	return 0, usageError{fmt.Errorf(`--expires takes 1d to 365d, or "never", not %q`, s)}
}

func writeShareFile(path string, doc *share.Doc) error {
	var data []byte
	var err error
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md", ".markdown":
		data = share.Markdown(doc)
	case ".html", ".htm":
		data, err = share.Render(doc)
	case ".json":
		data, err = json.MarshalIndent(doc, "", "  ")
	default:
		return usageError{fmt.Errorf("--out takes a .md, .html or .json file, not %q", path)}
	}
	if err != nil {
		return err
	}
	if old, err := os.ReadFile(path); err == nil && !isShareExport(old) {
		return fmt.Errorf("%s exists and wasn't made by this command. Pick another name, or remove it first", path)
	}
	return os.WriteFile(path, data, 0o644)
}

// isShareExport reports whether data is a file `share --out` wrote, by the mark
// each format carries. A file that only mentions PromptConduit doesn't count.
func isShareExport(data []byte) bool {
	if bytes.HasPrefix(data, []byte("<!DOCTYPE html>")) {
		return bytes.Contains(data, []byte(`data-brand="promptconduit"`))
	}
	var doc struct {
		Generator string `json:"generator"`
	}
	if json.Unmarshal(data, &doc) == nil {
		return strings.HasPrefix(doc.Generator, "promptconduit ")
	}
	return bytes.HasSuffix(data, []byte(share.MarkdownFooter))
}

var redactionNames = map[string]string{
	"private_key": "private key", "token": "access token", "url_credentials": "URL login",
	"secret_value": "secret value", "possible_secret": "possible secret", "email": "email address",
	"your_words": "of your words",
}

func printShareSummary(w io.Writer, doc *share.Doc) {
	s := doc.Stats()
	_, _ = fmt.Fprintf(w, "%s\n", doc.Title)
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	row := func(k, v string) { _, _ = fmt.Fprintf(tw, "  %s\t%s\n", k, v) }
	prompts := fmt.Sprintf("%s in %s", fmtPlural(float64(s.Prompts), "prompt"), fmtPlural(float64(s.Sessions), "session"))
	if s.HiddenPrompts > 0 {
		prompts += fmt.Sprintf(", %d hidden", s.HiddenPrompts)
	}
	if s.OutsidePrompts > 0 {
		prompts += fmt.Sprintf(" (%d typed in another folder)", s.OutsidePrompts)
	}
	row("Includes", prompts)
	if len(s.Folders) > 0 {
		row("Started in", strings.Join(s.Folders, ", "))
	}
	row("Work", fmt.Sprintf("%s, %s changed", fmtPlural(float64(s.ToolCalls), "tool call"), fmtPlural(float64(s.FilesChanged), "file")))
	if doc.Outputs {
		row("Tool output", "included, shortened")
	} else {
		row("Tool output", "left out (--outputs adds it)")
	}
	var masked []string
	for _, r := range doc.Redactions {
		name := redactionNames[r.Kind]
		if name == "" {
			name = r.Kind
		}
		switch {
		case r.Count == 1 || r.Kind == "your_words":
		case strings.HasSuffix(name, "s"):
			name += "es"
		default:
			name += "s"
		}
		masked = append(masked, fmt.Sprintf("%d %s", r.Count, name))
	}
	if len(masked) == 0 {
		masked = []string{"nothing found to mask"}
	}
	row("Masked", strings.Join(masked, ", "))
	if s.Withheld > 0 {
		row("Left out", fmt.Sprintf("content of %s on credential files or files outside the project", fmtPlural(float64(s.Withheld), "tool call")))
	}
	if doc.Author != "" {
		row("Name shown", doc.Author)
	}
	if doc.RepoURL != "" {
		row("Code link", doc.RepoURL)
	}
	_ = tw.Flush()
}

// openSharePreview is replaced in tests, which must not open a browser.
var openSharePreview = openBrowserURL

func openPreview(cmd *cobra.Command, d *share.Draft) {
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "\nPreview: %s\n", d.HTMLPath)
	if stdinIsTerminal() {
		_ = openSharePreview(d.HTMLPath)
	}
}

func draftJSON(doc *share.Doc, d *share.Draft) map[string]interface{} {
	return map[string]interface{}{
		"draft_id": d.ID, "preview_path": d.HTMLPath, "title": doc.Title, "repo_url": doc.RepoURL,
		"outputs": doc.Outputs, "stats": doc.Stats(), "redactions": doc.Redactions, "published": false,
	}
}

// publishDraft uploads a draft as it was previewed.
func publishDraft(id, expires string) (map[string]interface{}, error) {
	days, err := parseExpiry(expires)
	if err != nil {
		return nil, err
	}
	raw, _, err := share.LoadDraft(id)
	if err != nil {
		return nil, err
	}
	c, err := newShareClient()
	if err != nil {
		return nil, fmt.Errorf("%w\nThe draft is kept. Then run: promptconduit share publish %s", err, id)
	}
	resp := c.CreateShare(raw, days)
	if !resp.Success {
		return nil, teamAPIError("publish", resp)
	}
	return resp.Data, nil
}

func newShareClient() (*client.Client, error) {
	cfg := client.LoadConfig()
	if !cfg.IsConfigured() {
		return nil, fmt.Errorf("publishing a link needs a free account. Run: promptconduit login (or use --out for a file)")
	}
	if cfg.LocalOnly {
		return nil, fmt.Errorf("local-only mode is on, so nothing can be uploaded. Use --out for a file, or turn it off with: promptconduit config set --local-only=false")
	}
	return client.NewClient(cfg, Version), nil
}

func printPublished(w io.Writer, res map[string]interface{}, asJSON bool) error {
	if asJSON {
		return writeIndented(w, res)
	}
	url := jsonStr(res["url"])
	_, _ = fmt.Fprintf(w, "\n%s\n\n", url)
	if exp := dayOf(res["expires_at"], ""); exp != "" {
		_, _ = fmt.Fprintf(w, "Anyone with this link can read the page until %s.\n", exp)
	} else {
		_, _ = fmt.Fprintln(w, "Anyone with this link can read the page.")
	}
	_, _ = fmt.Fprintf(w, "Take it down with: promptconduit share revoke %s\n", jsonStr(res["id"]))
	return nil
}

func listShares() (map[string]interface{}, error) {
	c, err := newTeamClient()
	if err != nil {
		return nil, err
	}
	resp := c.ListShares()
	if !resp.Success {
		return nil, teamAPIError("list links", resp)
	}
	return resp.Data, nil
}

var reShareID = regexp.MustCompile(`^[A-Za-z0-9]{16,40}$`)

func revokeShare(arg string) (string, error) {
	id, _, _ := strings.Cut(strings.TrimSpace(arg), "#")
	id = strings.TrimRight(id, "/")
	id = id[strings.LastIndexByte(id, '/')+1:]
	if !reShareID.MatchString(id) {
		return "", fmt.Errorf("%q is not a share link or id. See: promptconduit share list", arg)
	}
	c, err := newTeamClient()
	if err != nil {
		return "", err
	}
	if resp := c.RevokeShare(id); !resp.Success {
		return "", teamAPIError("revoke", resp)
	}
	return id, nil
}

func dayOf(v interface{}, none string) string {
	t, err := time.Parse(time.RFC3339, jsonStr(v))
	if err != nil {
		return none
	}
	return t.Local().Format("2006-01-02")
}

func writeIndented(w io.Writer, v interface{}) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

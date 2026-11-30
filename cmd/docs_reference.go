package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// gen-docs writes the machine-readable reference that promptconduit.dev/docs
// renders: the command tree, MCP tools, environment variables and config
// keys. The files are committed under docs/reference/, and CI fails when they
// don't match the code (`promptconduit gen-docs --check`), so a release can't
// ship a command, flag, tool or variable the docs don't know about.
//
// Nothing machine- or build-specific goes in: no version, no home directory.

const docsReferenceDir = "docs/reference"

// docsReferenceSchema is bumped when the JSON shape changes incompatibly.
const docsReferenceSchema = 1

var (
	genDocsOut   string
	genDocsCheck bool
)

var genDocsCmd = &cobra.Command{
	Use:    "gen-docs",
	Short:  "Write the docs reference (docs/reference/*.json) from the code",
	Hidden: true,
	Args:   cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		files, err := docsReferenceFiles()
		if err != nil {
			return err
		}
		if genDocsCheck {
			stale := staleDocsReference(genDocsOut, files)
			if len(stale) > 0 {
				return fmt.Errorf("docs reference is out of date: %s\nRun `make docs` and commit %s", strings.Join(stale, ", "), genDocsOut)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "docs reference is up to date (%d files)\n", len(files))
			return nil
		}
		if err := os.MkdirAll(genDocsOut, 0o755); err != nil {
			return err
		}
		for _, name := range sortedKeys(files) {
			if err := os.WriteFile(filepath.Join(genDocsOut, name), files[name], 0o644); err != nil {
				return err
			}
		}
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "wrote %d files to %s\n", len(files), genDocsOut)
		return nil
	},
}

func init() {
	genDocsCmd.Flags().StringVar(&genDocsOut, "out", docsReferenceDir, "Directory to write to")
	genDocsCmd.Flags().BoolVar(&genDocsCheck, "check", false, "Fail if the files in --out differ from the code instead of writing them")
	rootCmd.AddCommand(genDocsCmd)
}

// staleDocsReference lists the files in dir that are missing or differ.
func staleDocsReference(dir string, files map[string][]byte) []string {
	var stale []string
	for _, name := range sortedKeys(files) {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || !bytes.Equal(got, files[name]) {
			stale = append(stale, name)
		}
	}
	return stale
}

func sortedKeys(m map[string][]byte) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// docsReferenceFiles renders every reference file.
func docsReferenceFiles() (map[string][]byte, error) {
	out := map[string][]byte{}
	for name, v := range map[string]interface{}{
		"cli.json":       buildCLIReference(),
		"mcp-tools.json": buildMCPReference(),
		"env-vars.json":  buildEnvReference(),
		"config.json":    buildConfigReference(),
	} {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(v); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out[name] = buf.Bytes()
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Commands
// ---------------------------------------------------------------------------

type docFlag struct {
	Name      string `json:"name"`
	Shorthand string `json:"shorthand,omitempty"`
	Type      string `json:"type"`
	Default   string `json:"default,omitempty"`
	Usage     string `json:"usage"`
}

type docCommand struct {
	// Path is the full invocation, e.g. "promptconduit config set".
	Path    string    `json:"path"`
	Usage   string    `json:"usage"`
	Short   string    `json:"short"`
	Long    string    `json:"long,omitempty"`
	Aliases []string  `json:"aliases,omitempty"`
	Example string    `json:"example,omitempty"`
	Flags   []docFlag `json:"flags,omitempty"`
	// InheritedFlags are persistent flags from a parent other than the root
	// (for example --org on every `team` command). Root flags are global.
	InheritedFlags []docFlag `json:"inherited_flags,omitempty"`
	Subcommands    []string  `json:"subcommands,omitempty"`
}

type docCLI struct {
	Schema      int          `json:"schema"`
	Binary      string       `json:"binary"`
	Short       string       `json:"short"`
	GlobalFlags []docFlag    `json:"global_flags"`
	Commands    []docCommand `json:"commands"`
}

func buildCLIReference() docCLI {
	// The help flag, --version and `completion` are added by cobra at
	// Execute time; add them now so the reference matches the real binary.
	saved := rootCmd.Version
	if rootCmd.Version == "" {
		rootCmd.Version = "dev"
	}
	rootCmd.InitDefaultHelpFlag()
	rootCmd.InitDefaultVersionFlag()
	rootCmd.InitDefaultCompletionCmd()
	rootCmd.Version = saved

	ref := docCLI{
		Schema: docsReferenceSchema,
		Binary: rootCmd.Name(),
		Short:  rootCmd.Short,
	}
	// Global = root persistent flags plus the root's own -h and -v.
	globals := collectFlags(rootCmd.PersistentFlags())
	for _, f := range collectFlags(rootCmd.LocalNonPersistentFlags()) {
		if f.Name == "help" || f.Name == "version" {
			globals = append(globals, f)
		}
	}
	sort.Slice(globals, func(i, j int) bool { return globals[i].Name < globals[j].Name })
	ref.GlobalFlags = globals

	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			if !documented(sub) {
				continue
			}
			ref.Commands = append(ref.Commands, describeCommand(sub))
			walk(sub)
		}
	}
	walk(rootCmd)
	sort.Slice(ref.Commands, func(i, j int) bool { return ref.Commands[i].Path < ref.Commands[j].Path })
	return ref
}

// documented reports whether a command belongs in the docs: visible, and not
// cobra's own help command.
func documented(c *cobra.Command) bool {
	return !c.Hidden && c.Name() != "help" && c.Deprecated == ""
}

func describeCommand(c *cobra.Command) docCommand {
	sub := []string{}
	for _, s := range c.Commands() {
		if documented(s) {
			sub = append(sub, s.Name())
		}
	}
	sort.Strings(sub)
	d := docCommand{
		Path:        c.CommandPath(),
		Usage:       c.UseLine(),
		Short:       c.Short,
		Long:        strings.TrimSpace(c.Long),
		Aliases:     c.Aliases,
		Example:     trimExample(c.Example),
		Subcommands: sub,
	}
	if len(d.Subcommands) == 0 {
		d.Subcommands = nil
	}
	// Local flags minus help (every command has -h; it's listed as global).
	for _, f := range collectFlags(c.LocalFlags()) {
		if f.Name != "help" {
			d.Flags = append(d.Flags, f)
		}
	}
	// Persistent flags from an intermediate parent (not the root).
	rootPersistent := rootCmd.PersistentFlags()
	for _, f := range collectFlags(c.InheritedFlags()) {
		if rootPersistent.Lookup(f.Name) == nil {
			d.InheritedFlags = append(d.InheritedFlags, f)
		}
	}
	return d
}

// trimExample removes the common two-space indent cobra examples use.
func trimExample(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimPrefix(l, "  ")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func collectFlags(fs *pflag.FlagSet) []docFlag {
	var out []docFlag
	fs.VisitAll(func(f *pflag.Flag) {
		if f.Hidden || f.Deprecated != "" {
			return
		}
		out = append(out, docFlag{
			Name:      f.Name,
			Shorthand: f.Shorthand,
			Type:      f.Value.Type(),
			Default:   docDefault(f),
			Usage:     f.Usage,
		})
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// docDefault is the flag default as the docs show it: empty for zero values,
// and with the home directory written as ~ so the file is the same on every
// machine.
func docDefault(f *pflag.Flag) string {
	v := f.DefValue
	switch f.Value.Type() {
	case "bool":
		if v == "false" {
			return ""
		}
	case "int", "int64", "float64", "duration":
		if v == "0" || v == "0s" {
			return ""
		}
	case "stringSlice", "stringArray":
		if v == "[]" {
			return ""
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(v, home) {
		v = "~" + strings.TrimPrefix(v, home)
	}
	return v
}

// ---------------------------------------------------------------------------
// MCP tools
// ---------------------------------------------------------------------------

type docMCPTool struct {
	Name        string                 `json:"name"`
	Title       string                 `json:"title,omitempty"`
	Description string                 `json:"description"`
	ReadOnly    bool                   `json:"read_only"`
	Destructive bool                   `json:"destructive"`
	Idempotent  bool                   `json:"idempotent"`
	OpenWorld   bool                   `json:"open_world"`
	InputSchema map[string]interface{} `json:"input_schema"`
}

type docMCPPromptArg struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type docMCPPrompt struct {
	Name        string            `json:"name"`
	Title       string            `json:"title,omitempty"`
	Description string            `json:"description,omitempty"`
	Arguments   []docMCPPromptArg `json:"arguments,omitempty"`
}

type docMCP struct {
	Schema       int            `json:"schema"`
	Server       string         `json:"server"`
	Instructions string         `json:"instructions"`
	Tools        []docMCPTool   `json:"tools"`
	Prompts      []docMCPPrompt `json:"prompts"`
}

func buildMCPReference() docMCP {
	ref := docMCP{Schema: docsReferenceSchema, Server: "promptconduit mcp", Instructions: mcpInstructions}
	for _, t := range buildMCPServer().Tools() {
		d := docMCPTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema}
		if a := t.Annotations; a != nil {
			d.Title = a.Title
			d.ReadOnly, d.Destructive, d.Idempotent, d.OpenWorld = a.ReadOnlyHint, a.DestructiveHint, a.IdempotentHint, a.OpenWorldHint
		}
		if t.Title != "" {
			d.Title = t.Title
		}
		ref.Tools = append(ref.Tools, d)
	}
	sort.Slice(ref.Tools, func(i, j int) bool { return ref.Tools[i].Name < ref.Tools[j].Name })
	for _, p := range mcpPrompts() {
		d := docMCPPrompt{Name: p.Name, Title: p.Title, Description: p.Description}
		for _, a := range p.Arguments {
			d.Arguments = append(d.Arguments, docMCPPromptArg{Name: a.Name, Description: a.Description})
		}
		ref.Prompts = append(ref.Prompts, d)
	}
	sort.Slice(ref.Prompts, func(i, j int) bool { return ref.Prompts[i].Name < ref.Prompts[j].Name })
	return ref
}

// ---------------------------------------------------------------------------
// Environment variables and config keys
// ---------------------------------------------------------------------------

type docEnvRef struct {
	Schema int         `json:"schema"`
	Vars   []docEnvVar `json:"vars"`
}

func buildEnvReference() docEnvRef {
	ref := docEnvRef{Schema: docsReferenceSchema}
	for _, v := range docEnvVars {
		if !v.Internal {
			ref.Vars = append(ref.Vars, v)
		}
	}
	return ref
}

type docConfigRef struct {
	Schema int            `json:"schema"`
	Path   string         `json:"path"`
	Keys   []docConfigKey `json:"keys"`
}

func buildConfigReference() docConfigRef {
	return docConfigRef{Schema: docsReferenceSchema, Path: "~/.config/promptconduit/config.json", Keys: docConfigKeys}
}

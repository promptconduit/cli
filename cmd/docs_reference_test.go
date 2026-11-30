package cmd

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/promptconduit/cli/internal/client"
	"github.com/spf13/pflag"
)

// The committed reference must match the code. When this fails, run
// `make docs` and commit docs/reference/. promptconduit.dev renders these
// files, so a stale copy means the published docs are wrong.
func TestDocsReferenceUpToDate(t *testing.T) {
	files, err := docsReferenceFiles()
	if err != nil {
		t.Fatal(err)
	}
	if stale := staleDocsReference(filepath.Join("..", docsReferenceDir), files); len(stale) > 0 {
		t.Fatalf("docs/reference is out of date (%s). Run `make docs` and commit the result.", strings.Join(stale, ", "))
	}
}

func TestDocsReferenceCoversEveryVisibleCommand(t *testing.T) {
	ref := buildCLIReference()
	have := map[string]bool{}
	for _, c := range ref.Commands {
		have[c.Path] = true
		if strings.TrimSpace(c.Short) == "" {
			t.Errorf("%s has no Short description; the docs would show an empty row", c.Path)
		}
		for _, f := range append(c.Flags, c.InheritedFlags...) {
			if strings.TrimSpace(f.Usage) == "" {
				t.Errorf("%s --%s has no usage text", c.Path, f.Name)
			}
		}
	}
	for _, name := range []string{"promptconduit config set", "promptconduit skills install", "promptconduit team spend", "promptconduit mcp tools", "promptconduit completion"} {
		if !have[name] {
			t.Errorf("reference is missing %q", name)
		}
	}
	if have["promptconduit gen-docs"] || have["promptconduit help"] {
		t.Error("hidden commands must not be documented")
	}
}

func TestDocsReferenceMCPToolsMatchServer(t *testing.T) {
	ref := buildMCPReference()
	tools := buildMCPServer().Tools()
	if len(ref.Tools) != len(tools) {
		t.Fatalf("reference has %d tools, server has %d", len(ref.Tools), len(tools))
	}
	for _, tool := range ref.Tools {
		if tool.Title == "" || tool.Description == "" {
			t.Errorf("MCP tool %s needs a title and a description for the docs", tool.Name)
		}
	}
}

// ---------------------------------------------------------------------------
// Environment variables
// ---------------------------------------------------------------------------

// envReaders are the calls whose first argument names an environment variable.
var envReaders = map[string]bool{"os.Getenv": true, "os.LookupEnv": true, "envTrue": true}

var envNameLit = regexp.MustCompile(`^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*$`)

// sourceEnvReads parses every non-test Go file in the module and returns the
// env var names it reads, each with one file:line, plus reads it couldn't
// resolve to a name.
func sourceEnvReads(t *testing.T) (reads map[string]string, unresolved []string) {
	t.Helper()
	root := ".."
	fset := token.NewFileSet()
	type parsed struct {
		pkg  string
		file *ast.File
	}
	var files []parsed
	consts := map[string]string{} // "pkg.Name" -> value
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			switch info.Name() {
			case ".git", "node_modules", "dist", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		files = append(files, parsed{f.Name.Name, f})
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if i < len(vs.Values) {
						if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							v, _ := strconv.Unquote(lit.Value)
							consts[f.Name.Name+"."+name.Name] = v
						}
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	reads = map[string]string{}
	add := func(name string, pos token.Pos) {
		if _, ok := reads[name]; !ok {
			reads[name] = fset.Position(pos).String()
		}
	}
	for _, p := range files {
		for _, decl := range p.file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			// envTrue's own body reads its parameter; its callers are checked.
			if fn.Name.Name == "envTrue" && fn.Recv == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				if !envReaders[callName(call.Fun)] {
					return true
				}
				switch a := call.Args[0].(type) {
				case *ast.BasicLit:
					v, _ := strconv.Unquote(a.Value)
					add(v, a.Pos())
					return true
				case *ast.Ident:
					if v, ok := consts[p.pkg+"."+a.Name]; ok {
						add(v, a.Pos())
						return true
					}
				case *ast.SelectorExpr:
					if x, ok := a.X.(*ast.Ident); ok {
						if v, ok := consts[x.Name+"."+a.Sel.Name]; ok {
							add(v, a.Pos())
							return true
						}
					}
				}
				// A variable (e.g. ranging over a list of names): take the
				// env-like string literals of the enclosing function.
				found := false
				ast.Inspect(fn.Body, func(m ast.Node) bool {
					if lit, ok := m.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						v, _ := strconv.Unquote(lit.Value)
						if envNameLit.MatchString(v) && strings.Contains(v, "_") {
							add(v, lit.Pos())
							found = true
						}
					}
					return true
				})
				if !found {
					unresolved = append(unresolved, fset.Position(call.Pos()).String())
				}
				return true
			})
		}
	}
	return reads, unresolved
}

func callName(fun ast.Expr) string {
	switch f := fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		if x, ok := f.X.(*ast.Ident); ok {
			return x.Name + "." + f.Sel.Name
		}
	}
	return ""
}

func TestEnvRegistryCoversSource(t *testing.T) {
	reads, unresolved := sourceEnvReads(t)
	for _, u := range unresolved {
		t.Errorf("%s reads an environment variable the docs scan can't name; read it via a const or a string literal", u)
	}
	registered := map[string]docEnvVar{}
	for _, v := range docEnvVars {
		if _, dup := registered[v.Name]; dup {
			t.Errorf("%s is listed twice in docEnvVars", v.Name)
		}
		registered[v.Name] = v
		if strings.TrimSpace(v.Description) == "" {
			t.Errorf("%s has no description", v.Name)
		}
		if v.Scope != "cli" && v.Scope != "installer" {
			t.Errorf("%s: scope must be cli or installer, got %q", v.Name, v.Scope)
		}
	}

	var missing []string
	for name, at := range reads {
		if _, ok := registered[name]; !ok {
			missing = append(missing, name+" (read at "+at+")")
		}
	}
	sort.Strings(missing)
	for _, m := range missing {
		t.Errorf("env var %s is not in docEnvVars (cmd/docs_registry.go); add it so the docs list it", m)
	}

	installer, err := os.ReadFile(filepath.Join("..", "scripts", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	installerVars := map[string]bool{}
	for _, m := range regexp.MustCompile(`\b(PROMPTCONDUIT_[A-Z_]+|PC_[A-Z_]+)\b`).FindAllString(string(installer), -1) {
		installerVars[m] = true
		if _, ok := registered[m]; !ok {
			t.Errorf("scripts/install.sh uses %s, which is not in docEnvVars", m)
		}
	}

	for _, v := range docEnvVars {
		switch v.Scope {
		case "cli":
			if _, ok := reads[v.Name]; !ok {
				t.Errorf("docEnvVars lists %s, but no code reads it; remove it or fix the read", v.Name)
			}
		case "installer":
			if !installerVars[v.Name] {
				t.Errorf("docEnvVars lists installer variable %s, but scripts/install.sh doesn't use it", v.Name)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Config keys
// ---------------------------------------------------------------------------

func jsonKeys(v interface{}) []string {
	var keys []string
	rt := reflect.TypeOf(v)
	for i := 0; i < rt.NumField(); i++ {
		tag := strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]
		if tag != "" && tag != "-" {
			keys = append(keys, tag)
		}
	}
	return keys
}

func TestConfigRegistryCoversStruct(t *testing.T) {
	registered := map[string]docConfigKey{}
	for _, k := range docConfigKeys {
		registered[k.Key] = k
		if strings.TrimSpace(k.Description) == "" {
			t.Errorf("config key %s has no description", k.Key)
		}
	}
	inStruct := map[string]bool{}
	for _, k := range append(jsonKeys(client.Config{}), jsonKeys(client.FileConfig{})...) {
		inStruct[k] = true
		if _, ok := registered[k]; !ok {
			t.Errorf("config.json key %q is not in docConfigKeys (cmd/docs_registry.go)", k)
		}
	}
	envs := map[string]bool{}
	for _, v := range docEnvVars {
		envs[v.Name] = true
	}
	for _, k := range docConfigKeys {
		if !inStruct[k.Key] {
			t.Errorf("docConfigKeys lists %q, which is not a config.json key", k.Key)
		}
		if k.Env != "" && !envs[k.Env] {
			t.Errorf("config key %s names env %s, which is not in docEnvVars", k.Key, k.Env)
		}
		for _, f := range strings.Split(k.SetFlag, " / ") {
			if f = strings.TrimPrefix(strings.TrimSpace(f), "--"); f != "" && configSetCmd.Flags().Lookup(f) == nil {
				t.Errorf("config key %s names `config set --%s`, which doesn't exist", k.Key, f)
			}
		}
	}
	// Every `config set` flag writes a documented key.
	configSetCmd.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
		if f.Name == "help" {
			return
		}
		for _, k := range docConfigKeys {
			for _, sf := range strings.Split(k.SetFlag, " / ") {
				if strings.TrimSpace(sf) == "--"+f.Name {
					return
				}
			}
		}
		t.Errorf("`config set --%s` is not mapped to a key in docConfigKeys", f.Name)
	})
}

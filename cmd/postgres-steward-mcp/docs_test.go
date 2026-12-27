package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
	"github.com/a-lafon/postgres-steward-mcp/internal/testmcp"
)

const repoRoot = "../.."

// readDoc returns the text of a file of the repository root.
func readDoc(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot, name))
	test.NoErr(t, err)
	return string(b)
}

// section returns the text under the "## <title>" heading, up to the next "## " heading.
func section(t *testing.T, doc, title string) string {
	t.Helper()
	_, rest, ok := strings.Cut(doc, "\n## "+title+"\n")
	if !ok {
		t.Fatalf("no section %q", title)
	}
	body, _, _ := strings.Cut(rest, "\n## ")
	return body
}

func TestDocsJSONSnippetsParse(t *testing.T) {
	fence := regexp.MustCompile("(?s)```json\n(.*?)```")
	for _, name := range []string{"README.md", "MIGRATION.md", "docs/claude-code.md", "docs/cursor.md", "docs/server-postgres-alternative.md"} {
		t.Run(name, func(t *testing.T) {
			blocks := fence.FindAllStringSubmatch(readDoc(t, name), -1)
			if len(blocks) == 0 {
				t.Fatal("no json block found")
			}
			for i, b := range blocks {
				if !json.Valid([]byte(b[1])) {
					t.Errorf("json block %d does not parse:\n%s", i+1, b[1])
				}
			}
		})
	}
}

// The documents give the number of attack statements CI plays.
func TestDocsCountTheAttackStatements(t *testing.T) {
	want := strconv.Itoa(strings.Count(readDoc(t, "testdata/safesql/attacks.sql"), "-- case: ")) + " attack statements"
	for _, name := range []string{"README.md", "THREAT-MODEL.md"} {
		if !strings.Contains(readDoc(t, name), want) {
			t.Errorf("%s does not say %q", name, want)
		}
	}
}

// registeredFlags returns the names of the flags declared on the flag set of config.Parse. The flag set is
// local to Parse, so the declarations are read from its source: fs.XxxVar(&dst, "name", ...) or fs.Func("name", ...).
// The name is the first literal that has the shape of one, as the value given to fs.Var can hold a text of its own.
func registeredFlags(t *testing.T) []string {
	t.Helper()
	declaration := regexp.MustCompile(`(?s)\bfs\.\w*(?:Var|Func)\(.*?("[a-z][a-z0-9-]*")`)
	var names []string
	for _, m := range declaration.FindAllStringSubmatch(readDoc(t, "internal/config/config.go"), -1) {
		name, err := strconv.Unquote(m[1])
		test.NoErr(t, err)
		names = append(names, name)
	}
	if len(names) < 21 { // their number today: a declaration that the pattern misses must not go unchecked
		t.Fatalf("found only %d flags in config.go: %v; the flag declarations changed shape", len(names), names)
	}
	return names
}

func TestREADMEDocumentsEveryFlag(t *testing.T) {
	flags := section(t, readDoc(t, "README.md"), "Flags")
	for _, name := range registeredFlags(t) {
		if !strings.Contains(flags, "`--"+name+"`") {
			t.Errorf("flag --%s is not in the README flags table", name)
		}
	}
}

// listedTools returns the tools the binary lists with every group enabled.
func listedTools(t *testing.T) []*mcp.Tool {
	t.Helper()
	tools := testmcp.New(t, registerTools, "--tools=all", testmcp.NoDB).Tools(t)
	if len(tools) == 0 {
		t.Fatal("no tool registered")
	}
	return tools
}

func TestREADMEDocumentsEveryTool(t *testing.T) {
	tools := section(t, readDoc(t, "README.md"), "Tools")
	llms := readDoc(t, "docs/llms.txt")
	for _, tool := range listedTools(t) {
		name := tool.Name
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(tools, "`"+name+"`") {
				t.Errorf("tool %s is not in the README tools section", name)
			}
			if !strings.Contains(llms, name) {
				t.Errorf("tool %s is not in docs/llms.txt", name)
			}
		})
	}
}

// Every Go directory must be in the map. The reverse is not checked: a map entry may name a package that another change
// adds.
func TestContributingMapsEveryPackage(t *testing.T) {
	pkgMap := section(t, readDoc(t, "CONTRIBUTING.md"), "Package map")
	root := os.DirFS(repoRoot)
	for _, top := range []string{"cmd", "internal"} {
		test.NoErr(t, fs.WalkDir(root, top, func(dir string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return err
			}
			if d.Name() == "testdata" {
				return fs.SkipDir
			}
			goFiles, err := fs.Glob(root, dir+"/*.go")
			if len(goFiles) > 0 && !strings.Contains(pkgMap, "| `"+dir+"` |") {
				t.Errorf("%s is not in the CONTRIBUTING.md package map", dir)
			}
			return err
		}))
	}
}

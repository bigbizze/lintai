package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/internal/testpack"
)

// Run the exact quickstart and optional helper against a real workspace.
func TestFirstRunDocumentation(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	quickstart := readFence(t, repo, "docs/install.md", `rule("arch.no-async")`)
	helper := readFence(t, repo, "docs/examples.md", "Decl permitted_opaque_leaf(Type).")
	workspace := t.TempDir()
	write := func(path, content string) {
		t.Helper()
		name := filepath.Join(workspace, path)
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("src/example.ts", "interface Secret<T> { value: T }\nexport async function f(value: Promise<Secret<string>>) { return value; }\nexport function g(value: Promise<string>) { return value; }\n")
	write("rules/quickstart.ts", quickstart+"\n")
	write("rules/optional-helper.ts", "import { dl, rule } from \"@lintai/sdk\";\n"+
		"export default rule(\"docs.optional-helper\").version(1).program(dl`\n"+helper+"\n"+
		"Decl violation(Fn).\nviolation(Fn) :- ts.fn_signature(Fn, Sig), ts.signature_param(Sig, 0, T), reaches_disallowed_incomplete(T).\n"+
		"`).report(\"violation\").message(() => \"incomplete type\");\n")
	output := runJSON(t, []string{"--json", "--workspace-root", testpack.Build(t, repo, workspace, "rules/*.ts")}, exitViolations)
	var items []diagnostics.Diagnostic
	if err := json.Unmarshal(output, &items); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, item := range items {
		if item.DiagnosticKind != diagnostics.KindArchitectureViolation {
			t.Fatalf("documented rule failed: %+v", item)
		}
		ids = append(ids, item.RuleID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"arch.no-async", "docs.optional-helper"}) {
		t.Fatalf("documented example diagnostics = %v", ids)
	}
}

// Run the documented rule fixture example with the real command. Each block
// that follows a line naming a file is that file of the example workspace.
func TestRuleFixtureDocumentation(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(repo, "docs/api.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(data), "\n### Rule fixture tests\n")
	section, _, _ = strings.Cut(section, "\n## ")
	_, example, ok := strings.Cut(section, "\n#### Example\n")
	if !ok {
		t.Fatal("docs/api.md: missing the rule fixture example")
	}
	workspace := t.TempDir()
	files := regexp.MustCompile("(?s)\n`([^`\n]+)`:\n\n```[a-z]*\n(.*?)\n```\n").FindAllStringSubmatch(example, -1)
	if len(files) != 7 {
		t.Fatalf("docs/api.md: found %d example files, want 7", len(files))
	}
	for _, file := range files {
		writeFiles(t, workspace, map[string]string{file[1]: file[2] + "\n"})
	}
	testpack.InstallSDK(t, repo, workspace)
	t.Chdir(workspace)
	code, stdout, stderr := execute(t, "test-rules", "--suite", "rule-tests/github-write/suite.json")
	if code != exitClean {
		t.Fatalf("exit %d\n%s%s", code, stdout, stderr)
	}
	if want := readFence(t, repo, "docs/api.md", `PASS "read-only"`) + "\n"; stdout != want {
		t.Fatalf("output:\n%s\nwant:\n%s", stdout, want)
	}
}

// readFence returns the body of the one fenced block in path that contains content.
func readFence(t *testing.T, repo, path, content string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repo, path))
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	if strings.Count(source, content) != 1 {
		t.Fatalf("%s: expected exactly one %q", path, content)
	}
	contentStart := strings.Index(source, content)
	openFence := strings.LastIndex(source[:contentStart], "```")
	if openFence < 0 {
		t.Fatalf("%s: missing opening fence for %q", path, content)
	}
	lineEnd := strings.Index(source[openFence:], "\n")
	if lineEnd < 0 {
		t.Fatalf("%s: missing opening fence line ending", path)
	}
	bodyStart := openFence + lineEnd + 1
	body := source[bodyStart:]
	body, _, ok := strings.Cut(body, "\n```\n")
	if !ok {
		t.Fatalf("%s: missing closing fence", path)
	}
	return body
}

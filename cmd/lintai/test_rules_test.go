package main

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// capabilityRule forbids calls to a member named write in the files that its
// glob option selects, and reports a call whose declaration is incomplete as
// indeterminate. It needs at least one call site in scope.
const capabilityRule = `export const config = {parse(v) { return {glob: v.glob || "src/shell/**"} }};
export default {id:"arch.write", versionValue:1, reportPredicates:["forbidden","indeterminate"], expectNonEmptyPredicates:["scoped"],
 programValue:({env}) => ({__lintaiKind:"fragment",text:` + "`" + `
Decl scoped(Site, File).
scoped(S, F) :- ts.site(S, F), lintai.glob(F, ${JSON.stringify(env.glob)}), ts.call_site(S).
Decl forbidden(Site, File).
forbidden(S, F) :- scoped(S, F), ts.call_declaration(S, D), ts.declaration_member(D, _, "write").
Decl indeterminate(Site, File, Reason).
indeterminate(S, F, R) :- scoped(S, F), ts.call_declaration_incomplete(S, R).
` + "`" + `}),
 messageFn:(row, ctx) => ctx.assertion_id};
`

// configuredFilesRule is capabilityRule with an option that lists files that
// the workspace must contain. It reports the pointer of each missing file as a
// configuration error.
const configuredFilesRule = `export const config = {parse(v) { return {files: v.files || []} }};
export default {id:"arch.write", versionValue:1, reportPredicates:["forbidden","unresolved"], reportConfigPredicates:["unresolved"],
 programValue:({env}) => ({__lintaiKind:"fragment",text:` + "`" + `
Decl forbidden(Site, File).
forbidden(S, F) :- ts.site(S, F), lintai.glob(F, "src/shell/**"), ts.call_site(S), ts.call_declaration(S, D), ts.declaration_member(D, _, "write").
Decl present(File).
present(F) :- ts.module_path(_, F).
Decl unresolved(Entry).
${env.files.map((file, index) => ` + "`" + `unresolved("/files/${index}") :- ts.module_path(_, _), !present(${JSON.stringify(file)}).` + "`" + `).join("\n")}
` + "`" + `}),
 messageFn:(row, ctx) => ctx.assertion_id};
`

const writeSuite = `{"entry":"lintai-rules/write.ts","rule_id":"arch.write","base":"base","cases":[
 {"name":"clean","analyze":["src/shell/reader.ts"],"expect":[]},
 {"name":"plant","overlay":"plants/write","analyze":["src/shell/new-adapter.ts"],"expect":[{"assertion_id":"forbidden","file":"src/shell/new-adapter.ts"}]}
]}
`

// ruleFixtureWorkspace writes an author workspace with the capability rule and
// a suite under tests/write: a typed capability interface, clean consumers and
// a plant that calls write from a new file in scope.
func ruleFixtureWorkspace(t *testing.T, toml string, extra map[string]string) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"lintai.toml":                                               toml,
		"lintai-rules/write.ts":                                     capabilityRule,
		"tests/write/suite.json":                                    writeSuite,
		"tests/write/base/tsconfig.json.fixture":                    `{"compilerOptions":{"strict":true,"module":"preserve","moduleResolution":"bundler","types":[]},"include":["src"]}` + "\n",
		"tests/write/base/src/capability.ts.fixture":                "export interface GitHub {\n\tread(): string;\n\twrite(body: string): void;\n}\n",
		"tests/write/base/src/shell/reader.ts.fixture":              "import type { GitHub } from \"../capability\";\nexport function show(gh: GitHub) { return gh.read(); }\n",
		"tests/write/base/src/shell/status.ts.fixture":              "import type { GitHub } from \"../capability\";\nexport function status(gh: GitHub) { return gh.read().length; }\n",
		"tests/write/plants/write/src/shell/new-adapter.ts.fixture": "import type { GitHub } from \"../capability\";\nexport function post(gh: GitHub) { gh.write(\"x\"); }\n",
	}
	maps.Copy(files, extra)
	writeFiles(t, root, files)
	return root
}

const writeEntries = "[rules]\nentries = [\"lintai-rules/write.ts\"]\n"

func testRules(t *testing.T, root, suite string) (int, string, string) {
	t.Helper()
	return execute(t, "test-rules", "--suite", filepath.Join(root, filepath.FromSlash(suite)), "--workspace-root", root)
}

func requireOutput(t *testing.T, stdout string, want ...string) {
	t.Helper()
	for _, line := range want {
		if !strings.Contains(stdout, line+"\n") {
			t.Errorf("output lacks %q:\n%s", line, stdout)
		}
	}
}

func TestTestRulesCapabilityPlant(t *testing.T) {
	t.Run("exact forbidden finding passes", func(t *testing.T) {
		root := ruleFixtureWorkspace(t, writeEntries, nil)
		code, stdout, stderr := testRules(t, root, "tests/write/suite.json")
		if code != exitClean {
			t.Fatalf("exit %d, want %d\n%s%s", code, exitClean, stdout, stderr)
		}
		requireOutput(t, stdout, `PASS "clean"`, `PASS "plant"`)
	})
	t.Run("scope narrowed to the old file list misses the plant", func(t *testing.T) {
		root := ruleFixtureWorkspace(t, writeEntries+"[rule.\"arch.write\"]\noptions = { glob = \"src/shell/{reader,status}.ts\" }\n", nil)
		code, stdout, stderr := testRules(t, root, "tests/write/suite.json")
		if code != exitViolations {
			t.Fatalf("exit %d, want %d\n%s%s", code, exitViolations, stdout, stderr)
		}
		requireOutput(t, stdout, `PASS "clean"`, `FAIL "plant"`, "  missing 1: arch.write/forbidden src/shell/new-adapter.ts")
	})
}

func TestTestRulesComparesExactFindings(t *testing.T) {
	t.Run("indeterminate in place of forbidden", func(t *testing.T) {
		root := ruleFixtureWorkspace(t, writeEntries, map[string]string{
			"tests/write/plants/write/src/shell/new-adapter.ts.fixture": "import type { GitHub } from \"../capability\";\nexport function post(gh: GitHub) { gh.write(); }\n",
		})
		code, stdout, stderr := testRules(t, root, "tests/write/suite.json")
		if code != exitViolations {
			t.Fatalf("exit %d, want %d\n%s%s", code, exitViolations, stdout, stderr)
		}
		requireOutput(t, stdout, `FAIL "plant"`,
			"  missing 1: arch.write/forbidden src/shell/new-adapter.ts",
			"  unexpected 1: arch.write/indeterminate src/shell/new-adapter.ts")
	})
	t.Run("duplicate warning finding", func(t *testing.T) {
		root := ruleFixtureWorkspace(t, writeEntries+"[rule.\"arch.write\"]\nseverity = \"warning\"\n", map[string]string{
			"tests/write/plants/write/src/shell/new-adapter.ts.fixture": "import type { GitHub } from \"../capability\";\nexport function post(gh: GitHub) { gh.write(\"a\"); gh.write(\"b\"); }\n",
		})
		code, stdout, stderr := testRules(t, root, "tests/write/suite.json")
		if code != exitViolations {
			t.Fatalf("exit %d, want %d\n%s%s", code, exitViolations, stdout, stderr)
		}
		requireOutput(t, stdout, `FAIL "plant"`, "  unexpected 1: arch.write/forbidden src/shell/new-adapter.ts")
		if strings.Contains(stdout, "missing") {
			t.Fatalf("the warning findings must count:\n%s", stdout)
		}
	})
	t.Run("premise error", func(t *testing.T) {
		root := ruleFixtureWorkspace(t, writeEntries, map[string]string{
			"tests/premise/suite.json": `{"entry":"lintai-rules/write.ts","rule_id":"arch.write","base":"base","cases":[
 {"name":"clean","analyze":["src/capability.ts"],"expect":[]},
 {"name":"positive","analyze":["src/capability.ts"],"expect":[{"assertion_id":"forbidden","file":"src/capability.ts"}]}
]}`,
			"tests/premise/base/tsconfig.json.fixture":     `{"compilerOptions":{"strict":true,"types":[]},"include":["src"]}`,
			"tests/premise/base/src/capability.ts.fixture": "export interface GitHub {\n\twrite(body: string): void;\n}\n",
		})
		code, stdout, stderr := testRules(t, root, "tests/premise/suite.json")
		if code != exitRuleError {
			t.Fatalf("exit %d, want %d\n%s%s", code, exitRuleError, stdout, stderr)
		}
		requireOutput(t, stdout, `ERROR "clean"`, `ERROR "positive"`)
		if !strings.Contains(stdout, "  error: rule arch.write failed in phase premise: ") {
			t.Fatalf("output lacks the premise error:\n%s", stdout)
		}
	})
	t.Run("configuration error names the option", func(t *testing.T) {
		root := ruleFixtureWorkspace(t, writeEntries+"[rule.\"arch.write\"]\noptions = { files = [\"src/capability.ts\", \"src/missing.ts\"] }\n", map[string]string{
			"lintai-rules/write.ts": configuredFilesRule,
		})
		code, stdout, stderr := testRules(t, root, "tests/write/suite.json")
		if code != exitRuleError {
			t.Fatalf("exit %d, want %d\n%s%s", code, exitRuleError, stdout, stderr)
		}
		requireOutput(t, stdout, `ERROR "clean"`, `ERROR "plant"`,
			"  error: rule arch.write/unresolved reported a configuration error: unresolved (option /files/1)")
	})
}

// Only the tested rule's policy is bound: a policy for another configured
// rule is neither an unknown-policy error nor a reason to run that rule.
func TestTestRulesBindsOnlyTheTestedPolicy(t *testing.T) {
	root := ruleFixtureWorkspace(t, "[rules]\nentries = [\"lintai-rules/write.ts\", \"lintai-rules/other.ts\"]\n[rule.\"arch.other\"]\nseverity = \"error\"\noptions = { label = \"other\" }\n", map[string]string{
		"lintai-rules/other.ts": `export default {id:"arch.other", versionValue:1, reportPredicates:["v"],
 programValue:{__lintaiKind:"fragment",text:"Decl v(M). v(M) :- ts.module_path(M, _)."}, messageFn:() => "module"};
`,
	})
	code, stdout, stderr := testRules(t, root, "tests/write/suite.json")
	if code != exitClean {
		t.Fatalf("exit %d, want %d\n%s%s", code, exitClean, stdout, stderr)
	}
}

func TestTestRulesRejectsInvalidProducerConfigBeforeAnyCase(t *testing.T) {
	root := ruleFixtureWorkspace(t, writeEntries+"[producers.ts]\nfiles = \"bogus\"\n", nil)
	code, stdout, stderr := testRules(t, root, "tests/write/suite.json")
	if code != exitUsage || stdout != "" || !strings.Contains(stderr, `invalid file scope "bogus"`) {
		t.Fatalf("exit %d, want %d with no case output\n%s%s", code, exitUsage, stdout, stderr)
	}
}

func TestTestRulesRejectsInvalidSourceTsconfigBeforeAnyCase(t *testing.T) {
	root := ruleFixtureWorkspace(t, writeEntries+"[producers.ts]\nsource_links = \"links.json\"\n", map[string]string{
		"tests/write/base/links.json.fixture": `{"version":1,"entries":[{"checkedEntry":"src/capability.ts","sourceEntry":"src/capability.ts","sourceTsconfig":"../outside/tsconfig.json"}]}`,
	})
	code, stdout, stderr := testRules(t, root, "tests/write/suite.json")
	if code != exitUsage || stdout != "" || !strings.Contains(stderr, `links.json sourceTsconfig "../outside/tsconfig.json"`) {
		t.Fatalf("exit %d, want %d with no case output\n%s%s", code, exitUsage, stdout, stderr)
	}
}

func TestTestRulesRejectsATemporaryDirectoryThatIsAFile(t *testing.T) {
	root := ruleFixtureWorkspace(t, writeEntries, nil)
	file := filepath.Join(t.TempDir(), "tmpdir")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", file)
	code, stdout, stderr := testRules(t, root, "tests/write/suite.json")
	if code != exitUsage || stdout != "" || !strings.Contains(stderr, "is not a directory") {
		t.Fatalf("exit %d, want %d with no case output\n%s%s", code, exitUsage, stdout, stderr)
	}
}

// analyze asserts what the production scope analyzes; it never adds a file.
func TestTestRulesAnalyzeAssertion(t *testing.T) {
	root := ruleFixtureWorkspace(t, writeEntries+"[workspace]\nexclude = [\"src/shell/reader.ts\"]\n", nil)
	code, stdout, stderr := testRules(t, root, "tests/write/suite.json")
	if code != exitViolations {
		t.Fatalf("exit %d, want %d\n%s%s", code, exitViolations, stdout, stderr)
	}
	requireOutput(t, stdout, `FAIL "clean"`, "  not analyzed: src/shell/reader.ts", `PASS "plant"`)
}

func TestTestRulesLeavesTheAuthorWorkspaceUnchanged(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.ts")
	if err := os.WriteFile(outside, []byte("export const outside = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := ruleFixtureWorkspace(t, writeEntries, map[string]string{
		"tsconfig.json":            `{"compilerOptions":{"strict":true,"types":[]},"include":["src"]}`,
		"src/capability.ts":        "export interface GitHub {\n\tread(): string;\n\twrite(body: string): void;\n}\n",
		"src/shell/reader.ts":      "import type { GitHub } from \"../capability\";\nexport function show(gh: GitHub) { return gh.read(); }\n",
		"src/shell/new-adapter.ts": "import type { GitHub } from \"../capability\";\nexport function post(gh: GitHub) { gh.write(\"unreviewed\"); }\n",
		"tests/write/suite.json": `{"entry":"lintai-rules/write.ts","rule_id":"arch.write","base":"base","cases":[
 {"name":"plant","overlay":"plants/write","analyze":["src/shell/new-adapter.ts"],"expect":[{"assertion_id":"forbidden","file":"src/shell/new-adapter.ts"}]},
 {"name":"after the plant","analyze":["src/shell/reader.ts"],"expect":[]}
]}`,
		"tests/write/failing.json": `{"entry":"lintai-rules/write.ts","rule_id":"arch.write","base":"base","cases":[
 {"name":"wrong","overlay":"plants/write","analyze":["src/shell/reader.ts"],"expect":[{"assertion_id":"forbidden","file":"src/shell/reader.ts"}]}
]}`,
		"tests/link/suite.json":                 strings.ReplaceAll(writeSuite, `"plants/write"`, `"plant"`),
		"tests/link/base/tsconfig.json.fixture": "{}",
		"tests/link/plant/keep.ts.fixture":      "export {};\n",
	})
	if err := os.Symlink(outside, filepath.Join(root, "tests/link/base/outside.ts.fixture")); err != nil {
		t.Fatal(err)
	}
	// The production workspace has a published pack and sidecar, a recorded
	// suppression of the planted finding and an approval lock.
	if code, _, stderr := execute(t, "check", "--workspace-root", root, "--suppress-all"); code != exitClean {
		t.Fatalf("suppress-all exit %d: %s", code, stderr)
	}
	if code, _, stderr := execute(t, "lock", "--workspace-root", root); code != exitClean {
		t.Fatalf("lock exit %d: %s", code, stderr)
	}
	before := snapshotTree(t, root)
	for _, name := range []string{".lintai/rules.json", ".lintai/rules.inputs.json", "lintai-suppressions.json", "lintai-rules.lock.json"} {
		if _, ok := before[name]; !ok {
			t.Fatalf("setup did not write %s", name)
		}
	}

	code, stdout, stderr := testRules(t, root, "tests/write/suite.json")
	if code != exitClean {
		t.Fatalf("exit %d, want %d\n%s%s", code, exitClean, stdout, stderr)
	}
	requireTreeUnchanged(t, root, before)

	code, stdout, stderr = testRules(t, root, "tests/write/failing.json")
	if code != exitViolations {
		t.Fatalf("failing suite: exit %d, want %d\n%s%s", code, exitViolations, stdout, stderr)
	}
	requireTreeUnchanged(t, root, before)

	code, stdout, stderr = testRules(t, root, "tests/link/suite.json")
	if code != exitUsage || !strings.Contains(stderr, "outside.ts.fixture is a symbolic link") {
		t.Fatalf("out-of-root link: exit %d\n%s%s", code, stdout, stderr)
	}
	requireTreeUnchanged(t, root, before)
	if data, err := os.ReadFile(outside); err != nil || string(data) != "export const outside = 1;\n" {
		t.Fatalf("link target changed: %q %v", data, err)
	}
}

type treeFile struct {
	mode fs.FileMode
	data string
}

func snapshotTree(t *testing.T, root string) map[string]treeFile {
	t.Helper()
	files := make(map[string]treeFile)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		item := treeFile{mode: info.Mode()}
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			item.data = string(data)
		}
		files[filepath.ToSlash(name)] = item
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func requireTreeUnchanged(t *testing.T, root string, before map[string]treeFile) {
	t.Helper()
	after := snapshotTree(t, root)
	if !maps.Equal(before, after) {
		for name := range maps.Keys(after) {
			if before[name] != after[name] {
				t.Errorf("%s changed", name)
			}
		}
		for name := range maps.Keys(before) {
			if _, ok := after[name]; !ok {
				t.Errorf("%s was removed", name)
			}
		}
		t.FailNow()
	}
}

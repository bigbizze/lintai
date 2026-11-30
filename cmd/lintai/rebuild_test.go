package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/engine"
	"github.com/bigbizze/lintai/internal/rulepack"
	"github.com/bigbizze/lintai/internal/testpack"
	"github.com/bigbizze/lintai/internal/workspace"
	"github.com/bigbizze/lintai/observe"
	"github.com/bigbizze/lintai/server"
)

// A rule in the pure ABI with no dependency, so that a workspace builds it
// itself. It reports src/a.ts with the label of settings.json and a suffix.
func ruleSource(id, suffix string) string {
	return fmt.Sprintf(`import settings from "./settings.json";
export default {id:%q, versionValue:1, reportPredicates:["v"],
 programValue:{__lintaiKind:"fragment",text:'Decl v(M). v(M) :- ts.module_path(M, "src/a.ts").'},
 messageFn:()=>settings.label + %q};
`, id, suffix)
}

// rebuildWorkspace configures one rule and never builds it.
func rebuildWorkspace(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"lintai.toml":                "[rules]\nentries = ['lintai-rules/rule.ts']\n",
		"lintai-rules/rule.ts":       ruleSource("sample", ":a"),
		"lintai-rules/settings.json": `{"label":"one"}`,
		"src/a.ts":                   "export const a = 1;\n",
	})
	return root
}

func read(t *testing.T, root, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// execute runs the command line and returns the exit code, standard output and
// the message printed on standard error.
func execute(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := exitCode(run(context.Background(), args, &stdout), &stderr)
	return code, stdout.String(), stderr.String()
}

func labels(items []diagnostics.Diagnostic) []string {
	messages := make([]string, 0, len(items))
	for _, item := range items {
		messages = append(messages, item.Message)
	}
	return messages
}

func checkLabels(t *testing.T, root string, want int, extra ...string) []string {
	t.Helper()
	code, items := runCode(t, append([]string{"check", "--workspace-root", root, "--json"}, extra...))
	if code != want {
		t.Fatalf("exit %d, want %d: %+v", code, want, items)
	}
	return labels(items)
}

func serveLabels(t *testing.T, session *serveSession) []string {
	t.Helper()
	result, err := session.RefreshAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var messages []string
	for _, group := range result.Files {
		messages = append(messages, labels(group.Diagnostics)...)
	}
	return messages
}

// dotLintai maps each file of .lintai to its metadata.
func dotLintai(t *testing.T, root string) map[string]os.FileInfo {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, ".lintai"))
	if os.IsNotExist(err) {
		return map[string]os.FileInfo{}
	}
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]os.FileInfo{}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = info
	}
	return files
}

func requireNoWrites(t *testing.T, before, after map[string]os.FileInfo) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf(".lintai changed: %d files, then %d", len(before), len(after))
	}
	for name, info := range before {
		if next, ok := after[name]; !ok || !os.SameFile(info, next) || !info.ModTime().Equal(next.ModTime()) {
			t.Fatalf("%s was written", name)
		}
	}
}

// Behaviours 1 and 7: an edit takes effect on the next check with no build
// command, with no Node on PATH.
func TestCheckRebuildsEditedRules(t *testing.T) {
	t.Setenv("PATH", "")
	root := rebuildWorkspace(t)
	if got := checkLabels(t, root, exitViolations); !slices.Equal(got, []string{"one:a"}) {
		t.Fatalf("first run on a fresh checkout: %q", got)
	}
	writeFiles(t, root, map[string]string{"lintai-rules/rule.ts": ruleSource("sample", ":b")})
	if got := checkLabels(t, root, exitViolations); !slices.Equal(got, []string{"one:b"}) {
		t.Fatalf("after a rule edit: %q", got)
	}
	writeFiles(t, root, map[string]string{"lintai-rules/settings.json": `{"label":"two"}`})
	if got := checkLabels(t, root, exitViolations); !slices.Equal(got, []string{"two:b"}) {
		t.Fatalf("after an edit of an imported JSON file: %q", got)
	}
}

// The case that rebuilding before the pack is loaded would miss: the session
// has a published result, and only a rule source changes.
func TestServeRebuildsEditedRules(t *testing.T) {
	t.Setenv("PATH", "")
	for _, prebuilt := range []bool{false, true} {
		name := "fresh checkout"
		if prebuilt {
			name = "pack built before the first request"
		}
		t.Run(name, func(t *testing.T) {
			root := rebuildWorkspace(t)
			if prebuilt {
				if code, _, stderr := execute(t, "build-rules", "--workspace-root", root); code != exitClean {
					t.Fatalf("build-rules: %s", stderr)
				}
			}
			session, err := bindServeSession(server.InitializeParams{WorkspaceRoot: root, RuleWorkers: 1})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			if got := serveLabels(t, session); !slices.Equal(got, []string{"one:a"}) {
				t.Fatalf("first request: %q", got)
			}
			writeFiles(t, root, map[string]string{"lintai-rules/rule.ts": ruleSource("sample", ":b")})
			if got := serveLabels(t, session); !slices.Equal(got, []string{"one:b"}) {
				t.Fatalf("after a rule edit: %q", got)
			}
			writeFiles(t, root, map[string]string{"lintai-rules/settings.json": `{"label":"two"}`})
			file, err := session.RefreshFile(context.Background(), "src/a.ts")
			if err != nil || len(file.Files) != 1 || !slices.Equal(labels(file.Files[0].Diagnostics), []string{"two:b"}) {
				t.Fatalf("after an edit of an imported JSON file: %+v %v", file, err)
			}
		})
	}
}

// An edit that does not change the bundle keeps the pack bytes, and the next
// request does not rebuild again.
func TestEditThatLeavesTheBundleUnchangedKeepsThePack(t *testing.T) {
	root := rebuildWorkspace(t)
	session, err := bindServeSession(server.InitializeParams{WorkspaceRoot: root, RuleWorkers: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	before := serveLabels(t, session)
	pack := read(t, root, rulepack.Path)
	writeFiles(t, root, map[string]string{"lintai-rules/rule.ts": ruleSource("sample", ":a") + "// a note that the bundler drops\n"})
	if got := serveLabels(t, session); !slices.Equal(got, before) {
		t.Fatalf("findings changed: %q", got)
	}
	if !bytes.Equal(pack, read(t, root, rulepack.Path)) {
		t.Fatal("the pack bytes changed")
	}
	after := dotLintai(t, root)
	serveLabels(t, session)
	requireNoWrites(t, after, dotLintai(t, root))
}

// A rule that does not compile stops the command. The previous pack stays, and
// no finding of the previous pack is printed.
func TestCheckStopsWhenTheRuleDoesNotCompile(t *testing.T) {
	root := rebuildWorkspace(t)
	checkLabels(t, root, exitViolations)
	pack, record := read(t, root, rulepack.Path), read(t, root, rulepack.InputsPath)
	writeFiles(t, root, map[string]string{"lintai-rules/rule.ts": "export default (;"})
	code, stdout, stderr := execute(t, "check", "--workspace-root", root, "--json")
	if code != exitRuleError || stdout != "" || !strings.Contains(stderr, "lintai-rules/rule.ts") || !strings.Contains(stderr, "cannot rebuild the rule pack") {
		t.Fatalf("exit %d\nstdout: %q\nstderr: %s", code, stdout, stderr)
	}
	if !bytes.Equal(pack, read(t, root, rulepack.Path)) || !bytes.Equal(record, read(t, root, rulepack.InputsPath)) {
		t.Fatal("a failed rebuild changed the pack or the record")
	}
	if code, stdout, _ := execute(t, "rules", "--workspace-root", root, "--json"); code != exitRuleError || stdout != "" {
		t.Fatalf("rules after a failed rebuild: exit %d, stdout %q", code, stdout)
	}

	session, err := bindServeSession(server.InitializeParams{WorkspaceRoot: root, RuleWorkers: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if _, err := session.RefreshAll(context.Background()); err == nil || !strings.Contains(err.Error(), "lintai-rules/rule.ts") {
		t.Fatalf("serve must return the build error: %v", err)
	}
	writeFiles(t, root, map[string]string{"lintai-rules/rule.ts": ruleSource("sample", ":fixed")})
	if got := serveLabels(t, session); !slices.Equal(got, []string{"one:fixed"}) {
		t.Fatalf("recovery: %q", got)
	}
}

// A workspace with a prebuilt pack and no configured entries keeps working as
// in 0.10.0: nothing is read, validated, rebuilt or written, and every rule has
// the default severity.
func TestPrebuiltPackWithoutConfiguration(t *testing.T) {
	t.Setenv("PATH", "")
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"lintai-rules/rule.ts":       ruleSource("sample", ":a"),
		"lintai-rules/settings.json": `{"label":"one"}`,
		"src/a.ts":                   "export const a = 1;\n",
	})
	testpack.Build(t, repo, root, "lintai-rules/rule.ts")
	before := dotLintai(t, root)
	if len(before) != 1 {
		t.Fatalf("fixture pack: %v", before)
	}
	if got := checkLabels(t, root, exitViolations); !slices.Equal(got, []string{"one:a"}) {
		t.Fatalf("check: %q", got)
	}
	session, err := bindServeSession(server.InitializeParams{WorkspaceRoot: root, RuleWorkers: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if got := serveLabels(t, session); !slices.Equal(got, []string{"one:a"}) {
		t.Fatalf("serve: %q", got)
	}
	code, stdout, stderr := execute(t, "rules", "--workspace-root", root, "--json")
	if code != exitClean {
		t.Fatalf("rules: exit %d: %s", code, stderr)
	}
	var list struct {
		Rules []struct{ ID, Severity string } `json:"rules"`
	}
	if err := json.Unmarshal([]byte(stdout), &list); err != nil || len(list.Rules) != 1 || list.Rules[0].ID != "sample" || list.Rules[0].Severity != "error" {
		t.Fatalf("rules: %s (%v)", stdout, err)
	}
	requireNoWrites(t, before, dotLintai(t, root))
	// A configuration without a [rules] table is the same.
	writeFiles(t, root, map[string]string{"lintai.toml": "[rule.sample]\nseverity = 'warning'\n"})
	if got := checkLabels(t, root, exitClean); !slices.Equal(got, []string{"one:a"}) {
		t.Fatalf("check with policy only: %q", got)
	}
	requireNoWrites(t, before, dotLintai(t, root))
}

func TestWithoutEntriesAndWithoutAPackCheckExplainsTheConfiguration(t *testing.T) {
	for name, config := range map[string]string{"no lintai.toml": "", "no [rules] table": "[workspace]\nexclude = ['x/**']\n"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeFiles(t, root, map[string]string{"src/a.ts": "export const a = 1;\n"})
			if config != "" {
				writeFiles(t, root, map[string]string{"lintai.toml": config})
			}
			for _, args := range [][]string{{"check", "--json"}, {"rules", "--json"}} {
				code, stdout, stderr := execute(t, append(args, "--workspace-root", root)...)
				if code != exitUsage || stdout != "" || !strings.Contains(stderr, "configure [rules].entries") {
					t.Fatalf("%v: exit %d, stdout %q, stderr %q", args, code, stdout, stderr)
				}
			}
			if _, err := os.Stat(filepath.Join(root, ".lintai")); err == nil {
				t.Fatal("a failed run created .lintai")
			}
		})
	}
}

func TestEmptyEntriesBuildAnEmptyPack(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{"lintai.toml": "[rules]\nentries = []\n", "src/a.ts": "export const a = 1;\n"})
	code, stdout, stderr := execute(t, "check", "--workspace-root", root, "--json")
	if code != exitClean || strings.TrimSpace(stdout) != "[]" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if pack, err := rulepack.Decode(read(t, root, rulepack.Path)); err != nil || len(pack.Entries) != 0 {
		t.Fatalf("pack: %v %+v", err, pack)
	}
	if record := read(t, root, rulepack.InputsPath); !bytes.Contains(record, []byte(`"entries": []`)) || !bytes.Contains(record, []byte(`"inputs": []`)) {
		t.Fatalf("an empty pack must record empty lists: %s", record)
	}
	before := dotLintai(t, root)
	if code, _, stderr := execute(t, "check", "--workspace-root", root, "--json"); code != exitClean {
		t.Fatalf("second check: exit %d: %s", code, stderr)
	}
	requireNoWrites(t, before, dotLintai(t, root))
	code, stdout, _ = execute(t, "rules", "--workspace-root", root, "--json")
	var list struct {
		Rules  []any `json:"rules"`
		Errors []any `json:"errors"`
	}
	if err := json.Unmarshal([]byte(stdout), &list); code != exitClean || err != nil || list.Rules == nil || list.Errors == nil || len(list.Rules)+len(list.Errors) != 0 {
		t.Fatalf("rules: exit %d, %s (%v)", code, stdout, err)
	}
}

// --config selects the entries, and the pack is rebuilt for them.
func TestCheckConfigFlagRebuildsThePackForThatFile(t *testing.T) {
	root := rebuildWorkspace(t)
	other := filepath.Join(root, "other.toml")
	writeFiles(t, root, map[string]string{
		"other.toml":            "[rules]\nentries = ['lintai-rules/other.ts']\n",
		"lintai-rules/other.ts": ruleSource("other", ":o"),
	})
	if got := checkLabels(t, root, exitViolations); !slices.Equal(got, []string{"one:a"}) {
		t.Fatalf("default configuration: %q", got)
	}
	if got := checkLabels(t, root, exitViolations, "--config", other); !slices.Equal(got, []string{"one:o"}) {
		t.Fatalf("--config: %q", got)
	}
	pack, err := rulepack.Decode(read(t, root, rulepack.Path))
	if err != nil || len(pack.Entries) != 1 || pack.Entries[0].Entry != "lintai-rules/other.ts" {
		t.Fatalf("pack after --config: %v %+v", err, pack)
	}
	// serve, rules and build-rules use the workspace-root configuration, so the
	// next request rebuilds for those entries again.
	if got := checkLabels(t, root, exitViolations); !slices.Equal(got, []string{"one:a"}) {
		t.Fatalf("default configuration again: %q", got)
	}
}

func TestConcurrentConfigurationPackBinding(t *testing.T) {
	ctx := context.Background()

	// Reproduce the controlled interleaving: a check ensures the alternate
	// configuration, then an editor listing publishes the empty root pack.
	for _, warm := range []bool{false, true} {
		name := "rebuild"
		if warm {
			name = "current pack"
		}
		t.Run("check/"+name, func(t *testing.T) {
			root := rebuildWorkspace(t)
			writeFiles(t, root, map[string]string{
				"lintai.toml": "[rules]\nentries = []\n",
				"other.toml":  "[rules]\nentries = ['lintai-rules/rule.ts']\n",
			})
			other := filepath.Join(root, "other.toml")
			if got := checkLabels(t, root, exitViolations, "--config", other); !slices.Equal(got, []string{"one:a"}) {
				t.Fatalf("control: %v", got)
			}
			if !warm {
				if err := runRules(ctx, []string{"--workspace-root", root, "--json"}, io.Discard); err != nil {
					t.Fatal(err)
				}
			}
			flags := flag.NewFlagSet("interleaved check", flag.ContinueOnError)
			project := newProjectFlags(flags)
			if err := flags.Parse([]string{"--workspace-root", root, "--config", other}); err != nil {
				t.Fatal(err)
			}
			project.beforeOpen = func(physical string, config workspace.WorkspaceConfig) (string, error) {
				digest, err := ensureRulePack(ctx, physical, config.Entries, observe.Full)
				if err != nil {
					return "", err
				}
				return digest, runRules(ctx, []string{"--workspace-root", root, "--json"}, io.Discard)
			}
			runner, _, err := project.open(engine.Config{})
			if err != nil {
				t.Fatal(err)
			}
			defer runner.Close()
			result, err := runner.Check(rulepack.WithExpectedDigest(ctx, project.packDigest))
			if !errors.Is(err, rulepack.ErrPackChanged) || result.RulesLoaded != 0 || len(result.Diagnostics) != 0 {
				t.Fatalf("interleaved check: result=%+v, error=%v", result, err)
			}
			if got := exitCode(packConsumptionError(err), io.Discard); got != exitRuleError {
				t.Fatalf("replacement exit code: %d", got)
			}
			if got := checkLabels(t, root, exitViolations, "--config", other); !slices.Equal(got, []string{"one:a"}) {
				t.Fatalf("retry: %v", got)
			}
		})
	}

	t.Run("listing and lock", func(t *testing.T) {
		root := rebuildWorkspace(t)
		entries := []string{"lintai-rules/rule.ts"}
		digest, err := ensureRulePack(ctx, root, entries, observe.Full)
		if err != nil {
			t.Fatal(err)
		}
		reason, lockDigest, err := rulepack.StaleDigest(ctx, root, entries)
		if err != nil || reason != "" || digest != lockDigest {
			t.Fatalf("lock validation: reason=%q digest=%q error=%v", reason, lockDigest, err)
		}
		if _, err := rulepack.EnsureDigest(ctx, root, []string{}, observe.Full); err != nil {
			t.Fatal(err)
		}
		if list, err := engine.ListRules(rulepack.WithExpectedDigest(ctx, digest), root); !errors.Is(err, rulepack.ErrPackChanged) {
			t.Fatalf("interleaved listing: %+v, %v", list, err)
		}
		session, err := openSession(engine.Config{WorkspaceRoot: root})
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		if _, err := session.ApproveRules(rulepack.WithExpectedDigest(ctx, lockDigest), ""); !errors.Is(err, rulepack.ErrPackChanged) {
			t.Fatalf("interleaved lock: %v", err)
		}
		if _, err := os.Stat(filepath.Join(root, engine.DefaultRulesLockFile)); !os.IsNotExist(err) {
			t.Fatalf("lock was written: %v", err)
		}
	})

	t.Run("serve cached result", func(t *testing.T) {
		root := rebuildWorkspace(t)
		session, err := bindServeSession(server.InitializeParams{WorkspaceRoot: root, RuleWorkers: 1})
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()
		if err := session.configure(ctx); err != nil {
			t.Fatal(err)
		}
		// Seed a reusable publication of another configuration's pack, as an
		// unbound engine load could have done before this correction.
		if _, err := rulepack.EnsureDigest(ctx, root, []string{}, observe.Full); err != nil {
			t.Fatal(err)
		}
		if result, err := session.session.RefreshAll(ctx); err != nil || result.RulesLoaded != 0 {
			t.Fatalf("initial cached result: %+v, %v", result, err)
		}
		oldPack := read(t, root, rulepack.Path)
		digest, err := session.ensureRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		// A different writer restores the pack for the cached result after the
		// new pack was ensured, before the engine checks its cached result.
		if err := os.WriteFile(filepath.Join(root, rulepack.Path), oldPack, 0o644); err != nil {
			t.Fatal(err)
		}
		if result, err := session.session.RefreshFile(rulepack.WithExpectedDigest(ctx, digest), "src/a.ts"); !errors.Is(err, rulepack.ErrPackChanged) {
			t.Fatalf("interleaved serve: %+v, %v", result, err)
		}
		if got := serveLabels(t, session); !slices.Equal(got, []string{"one:a"}) {
			t.Fatalf("serve retry: %v", got)
		}
	})
}

// Behaviour 6: with a rules lock nothing is rebuilt, and a pack that does not
// match the lock is rejected before any rule code runs.
func TestLockedModeNeverRebuilds(t *testing.T) {
	root := rebuildWorkspace(t)
	const lockName = "reviewed.lock.json"
	if code, _, stderr := execute(t, "build-rules", "--workspace-root", root); code != exitClean {
		t.Fatalf("build-rules: exit %d: %s", code, stderr)
	}
	if code, _, stderr := execute(t, "lock", "--workspace-root", root, "--lock-file", lockName); code != exitClean {
		t.Fatalf("lock: exit %d: %s", code, stderr)
	}
	lock := []string{"--rules-lock", lockName}
	if got := checkLabels(t, root, exitViolations, lock...); !slices.Equal(got, []string{"one:a"}) {
		t.Fatalf("approved pack: %q", got)
	}

	// The rule is edited, so the record is stale. Nothing may write.
	writeFiles(t, root, map[string]string{"lintai-rules/rule.ts": ruleSource("sample", ":edited")})
	before := dotLintai(t, root)
	if got := checkLabels(t, root, exitViolations, lock...); !slices.Equal(got, []string{"one:a"}) {
		t.Fatalf("locked check used the edited rule: %q", got)
	}
	session, err := bindServeSession(server.InitializeParams{WorkspaceRoot: root, RuleWorkers: 1, RulesLock: lockName})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if got := serveLabels(t, session); !slices.Equal(got, []string{"one:a"}) {
		t.Fatalf("locked serve used the edited rule: %q", got)
	}
	code, stdout, stderr := execute(t, append([]string{"rules", "--workspace-root", root, "--json"}, lock...)...)
	var listing ruleListing
	if err := json.Unmarshal([]byte(stdout), &listing); code != exitClean || err != nil || len(listing.Rules) != 1 || listing.Rules[0].ID != "sample" || len(listing.Errors) != 0 {
		t.Fatalf("locked rules: exit %d, stdout %q, stderr %q, decode %v", code, stdout, stderr, err)
	}
	requireNoWrites(t, before, dotLintai(t, root))
	approvedPack := read(t, root, rulepack.Path)

	// An explicit build changes the pack. The lock now rejects it, and no
	// finding of either pack is reported.
	if code, _, stderr := execute(t, "build-rules", "--workspace-root", root); code != exitClean {
		t.Fatalf("build-rules: %s", stderr)
	}
	code, items := runCode(t, append([]string{"check", "--workspace-root", root, "--json"}, lock...))
	if code != exitRuleError || len(items) != 1 || items[0].Phase != "integrity" || !strings.Contains(items[0].Message, "pack digest") {
		t.Fatalf("mismatched pack: exit %d, %+v", code, items)
	}
	// Even a byte-only change is rejected. A throwing entry must not be
	// inspected before the digest mismatch is reported.
	pack, err := rulepack.Decode(approvedPack)
	if err != nil {
		t.Fatal(err)
	}
	pack.Entries[0].Code = `throw new Error("unapproved rule initialized");`
	poisoned, err := json.Marshal(pack)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"byte-only change", append(bytes.Clone(approvedPack), ' ')},
		{"unapproved entry", poisoned},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFiles(t, root, map[string]string{rulepack.Path: string(tc.data)})
			code, stdout, stderr := execute(t, append([]string{"rules", "--workspace-root", root, "--json"}, lock...)...)
			if code != exitRuleError || stdout != "" || !strings.Contains(stderr, "rule pack digest changed") || !strings.Contains(stderr, lockName) {
				t.Fatalf("locked rules: exit %d, stdout %q, stderr %q", code, stdout, stderr)
			}
		})
	}
	// A deleted pack is reported, not rebuilt.
	if err := os.Remove(filepath.Join(root, rulepack.Path)); err != nil {
		t.Fatal(err)
	}
	code, items = runCode(t, append([]string{"check", "--workspace-root", root, "--json"}, lock...))
	if code != exitRuleError || len(items) != 1 || items[0].Phase != "integrity" {
		t.Fatalf("missing pack: exit %d, %+v", code, items)
	}
	if _, err := os.Stat(filepath.Join(root, rulepack.Path)); err == nil {
		t.Fatal("a locked check rebuilt the pack")
	}
}

// The lock must not approve a pack that no longer matches its rules or the
// entries that it was built for.
func TestLockRefusesAStalePack(t *testing.T) {
	root := rebuildWorkspace(t)
	if code, _, stderr := execute(t, "build-rules", "--workspace-root", root); code != exitClean {
		t.Fatalf("build-rules: %s", stderr)
	}
	refused := func(reason string) {
		t.Helper()
		code, _, stderr := execute(t, "lock", "--workspace-root", root)
		if code != exitUsage || !strings.Contains(stderr, "lintai build-rules") || !strings.Contains(stderr, reason) {
			t.Fatalf("exit %d: %s", code, stderr)
		}
		if _, err := os.Stat(filepath.Join(root, engine.DefaultRulesLockFile)); err == nil {
			t.Fatal("a stale pack was approved")
		}
	}
	// A configuration without [rules].entries does not hide the inputs record.
	config := read(t, root, "lintai.toml")
	writeFiles(t, root, map[string]string{"lintai.toml": "[rules]\n"})
	refused("[rules].entries")
	writeFiles(t, root, map[string]string{"lintai.toml": string(config)})
	writeFiles(t, root, map[string]string{"lintai-rules/rule.ts": ruleSource("sample", ":edited")})
	refused("lintai-rules/rule.ts")
	// Without an inputs record there is nothing to judge by: the pack on disk is
	// approved, as before.
	if err := os.Remove(filepath.Join(root, rulepack.InputsPath)); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := execute(t, "lock", "--workspace-root", root); code != exitClean {
		t.Fatalf("lock without a record: exit %d: %s", code, stderr)
	}
	// After the rebuild the lock is accepted too.
	if code, _, stderr := execute(t, "build-rules", "--workspace-root", root); code != exitClean {
		t.Fatalf("build-rules: %s", stderr)
	}
	if code, _, stderr := execute(t, "lock", "--workspace-root", root); code != exitClean {
		t.Fatalf("lock after build-rules: exit %d: %s", code, stderr)
	}
}

// lintai rules reports the severity of lintai.toml, which the host plugins use
// to configure each rule.
func TestRulesReportTheConfiguredSeverity(t *testing.T) {
	root := t.TempDir()
	rules := map[string]string{"lintai.toml": "[rules]\nentries = ['lintai-rules/a.ts', 'lintai-rules/b.ts', 'lintai-rules/c.ts', 'lintai-rules/d.ts']\n" +
		"[rule.\"r.warn\"]\nseverity = 'warning'\n[rule.\"r.off\"]\nseverity = 'off'\n[rule.\"r.options\"]\noptions = {limit = 3}\n",
		"lintai-rules/settings.json": `{"label":"one"}`, "src/a.ts": "export const a = 1;\n"}
	for file, id := range map[string]string{"a": "r.warn", "b": "r.off", "c": "r.plain", "d": "r.options"} {
		rules["lintai-rules/"+file+".ts"] = ruleSource(id, ":"+file)
	}
	writeFiles(t, root, rules)
	severities := func() map[string]string {
		t.Helper()
		code, stdout, stderr := execute(t, "rules", "--json", "--workspace-root", root)
		var list struct {
			Rules []struct{ ID, Path, Severity string } `json:"rules"`
		}
		if err := json.Unmarshal([]byte(stdout), &list); code != exitClean || err != nil {
			t.Fatalf("exit %d: %s %s (%v)", code, stdout, stderr, err)
		}
		got := map[string]string{}
		for _, item := range list.Rules {
			got[item.ID] = item.Severity
		}
		return got
	}
	want := map[string]string{"r.warn": "warning", "r.off": "off", "r.plain": "error", "r.options": "error"}
	if got := severities(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("severities: %v, want %v", got, want)
	}
	// A rule set to off is still listed, so a host configuration can name it.
	// Editing the severity is a configuration change, not a rule change.
	writeFiles(t, root, map[string]string{"lintai.toml": strings.Replace(string(read(t, root, "lintai.toml")), "'off'", "'warning'", 1)})
	want["r.off"] = "warning"
	if got := severities(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("after a configuration edit: %v, want %v", got, want)
	}

	// Unlocked, the listing first rebuilds an out-of-date pack.
	writeFiles(t, root, map[string]string{"lintai-rules/c.ts": ruleSource("r.renamed", ":c")})
	if got := severities(); got["r.renamed"] != "error" || got["r.plain"] != "" {
		t.Fatalf("the unlocked listing did not rebuild: %v", got)
	}
}

// In a workspace that cannot be written, a current pack works and a stale pack
// fails with the path.
func TestReadOnlyWorkspace(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("file permissions do not bind root")
	}
	readOnly := func(path string) {
		t.Helper()
		if err := os.Chmod(path, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(path, 0o755) })
	}
	physical := func(path string) string {
		t.Helper()
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		return resolved
	}
	root := rebuildWorkspace(t)
	checkLabels(t, root, exitViolations)
	pack := read(t, root, rulepack.Path)
	readOnly(filepath.Join(root, ".lintai"))
	if got := checkLabels(t, root, exitViolations); !slices.Equal(got, []string{"one:a"}) {
		t.Fatalf("current pack: %q", got)
	}
	writeFiles(t, root, map[string]string{"lintai-rules/rule.ts": ruleSource("sample", ":edited")})
	code, stdout, stderr := execute(t, "check", "--workspace-root", root, "--json")
	if code != exitRuleError || stdout != "" || !strings.Contains(stderr, filepath.Join(physical(root), rulepack.Path)) {
		t.Fatalf("stale pack: exit %d\nstdout: %q\nstderr: %s", code, stdout, stderr)
	}
	if !bytes.Equal(pack, read(t, root, rulepack.Path)) {
		t.Fatal("the previous pack changed")
	}

	// With no pack and a root that cannot be written, there is no place for one.
	fresh := rebuildWorkspace(t)
	readOnly(fresh)
	code, stdout, stderr = execute(t, "check", "--workspace-root", fresh, "--json")
	if code != exitRuleError || stdout != "" || !strings.Contains(stderr, filepath.Join(physical(fresh), rulepack.Path)) {
		t.Fatalf("missing pack: exit %d\nstdout: %q\nstderr: %s", code, stdout, stderr)
	}
}

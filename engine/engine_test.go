package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"codeberg.org/TauCeti/mangle-go/ast"
	"github.com/bigbizze/lintai/backend/typescript"
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/facts"
	"github.com/bigbizze/lintai/internal/testpack"
	"github.com/bigbizze/lintai/internal/workspace"
	"github.com/bigbizze/lintai/observe"
	"github.com/bigbizze/lintai/runtime"
)

func TestRuleErrorPhases(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	ruleRoot := t.TempDir()
	cases := []struct {
		name    string
		phase   string
		message string
		source  string
	}{
		{
			name:    "program-throws",
			phase:   "program",
			message: "cannot interpolate",
			source: `export default rule("t.program-throws").version(1)
	.program(() => dl` + "`" + `Decl v(F). v(F) :- ts.module(F), lintai.glob(F, ${[1] as never}).` + "`" + `)
	.report("v").message(() => "x");`,
		},
		{
			name:    "parse",
			phase:   "program_parse",
			message: "",
			source: `export default rule("t.parse").version(1)
	.program(dl` + "`" + `Decl v(F). v(F) :- ts.module(F)` + "`" + `)
	.report("v").message(() => "x");`,
		},
		{
			name:    "redefine-prelude",
			phase:   "program_analysis",
			message: "calls_reach",
			source: `export default rule("t.redefine").version(1)
	.program(dl` + "`" + `Decl v(F). v(F) :- ts.module(F). ts.calls_reach(A, B) :- ts.fn(A, _, _), ts.fn(B, _, _).` + "`" + `)
	.report("v").message(() => "x");`,
		},
		{
			name:    "fact-limit",
			phase:   "evaluation",
			message: "fact size limit",
			source: `export default rule("t.limit").version(1)
	.program(dl` + "`" + `Decl v(A, B, C). v(A, B, C) :- ts.module(A), ts.module(B), ts.module(C).` + "`" + `)
	.report("v").message(() => "x");`,
		},
		{
			name:    "premise",
			phase:   "premise",
			message: "nothing",
			source: `export default rule("t.premise").version(1)
	.program(dl` + "`" + `Decl nothing(F). nothing(F) :- ts.module(F), lintai.glob(F, "no/such/dir/**"). Decl v(F). v(F) :- ts.module(F).` + "`" + `)
	.report("v").expectNonEmpty("nothing").message(() => "x");`,
		},
		{
			name:    "anchor-without-location",
			phase:   "report",
			message: "no eligible producer-owned location",
			source: `export default rule("t.report").version(1)
	.program(dl` + "`" + `Decl v(F). v("not-an-entity") :- ts.module(_).` + "`" + `)
	.report("v").message(() => "x");`,
		},
		{
			name:    "config-entry-not-string",
			phase:   "report",
			message: "is not an option pointer string",
			source: `export default rule("t.config-name").version(1)
	.program(dl` + "`" + `Decl v(F). v(F) :- ts.module(F). Decl problem(Entry). problem(/writes) :- ts.module(_).` + "`" + `)
	.report("v").reportConfig("problem").message(() => "x");`,
		},
		{
			name:    "config-entry-not-pointer",
			phase:   "report",
			message: "is not a valid option pointer",
			source: `export default rule("t.config-pointer").version(1)
	.program(dl` + "`" + `Decl v(F). v(F) :- ts.module(F). Decl problem(Entry). problem("writes/0") :- ts.module(_).` + "`" + `)
	.report("v").reportConfig("problem").message(() => "x");`,
		},
		{
			name:    "message-throws",
			phase:   "message",
			message: "message exploded",
			source: `export default rule("t.message").version(1)
	.program(dl` + "`" + `Decl v(F). v(F) :- ts.module(F).` + "`" + `)
	.report("v").message(() => { throw new Error("message exploded"); });`,
		},
	}
	rulePaths := make([]string, 0, len(cases)+1)
	for _, item := range cases {
		rulePaths = append(rulePaths, writeTestFile(t, ruleRoot, item.name+".ts", `import { dl, rule } from "@lintai/sdk";
`+item.source+"\n"))
	}
	rulePaths = append(rulePaths, filepath.Join(repoRoot, "testdata/fixtures/rules/pure-no-effects.ts"))

	result, err := openTestSession(t, Config{
		WorkspaceRoot: testpack.Build(t, repoRoot, filepath.Join(repoRoot, "testdata/fixtures/workspace"), rulePaths...),
		FactLimit:     200,
	}, typescript.New()).Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	items := result.Diagnostics

	byRule := make(map[string][]diagnostics.Diagnostic)
	for _, item := range items {
		byRule[item.RuleID] = append(byRule[item.RuleID], item)
	}
	ruleIDs := map[string]string{
		"program-throws":           "t.program-throws",
		"parse":                    "t.parse",
		"redefine-prelude":         "t.redefine",
		"fact-limit":               "t.limit",
		"premise":                  "t.premise",
		"anchor-without-location":  "t.report",
		"message-throws":           "t.message",
		"config-entry-not-string":  "t.config-name",
		"config-entry-not-pointer": "t.config-pointer",
	}
	for _, item := range cases {
		got := byRule[ruleIDs[item.name]]
		if len(got) != 1 {
			t.Fatalf("%s: expected only one error diagnostic, got %+v (all: %+v)", item.name, got, items)
		}
		if got[0].DiagnosticKind != diagnostics.KindRuleExecutionError || got[0].Phase != item.phase {
			t.Fatalf("%s: expected phase %s, got %+v", item.name, item.phase, got[0])
		}
		if !strings.Contains(got[0].Message, item.message) {
			t.Fatalf("%s: expected message to contain %q, got %q", item.name, item.message, got[0].Message)
		}
	}
	if len(byRule["arch.pure-no-effects"]) != 2 {
		t.Fatalf("expected the unaffected rule to still report its violations, got %+v", byRule["arch.pure-no-effects"])
	}
}

func TestWorkspacePackReportsLocatedFinding(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspaceRoot := t.TempDir()
	writeTestFile(t, workspaceRoot, "src/bad.ts", "export async function bad() {\n\treturn 1;\n}\n")
	writeTestFile(t, workspaceRoot, "lintai-rules/no-async.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("arch.no-async").version(1)
	.program(dl`+"`"+`Decl v(Fn). v(Fn) :- ts.fn_async(Fn).`+"`"+`)
	.report("v").message(() => "no async");
`)
	result, err := openTestSession(t, Config{
		WorkspaceRoot: testpack.Build(t, repoRoot, workspaceRoot, "lintai-rules/*.ts"),
	}, typescript.New()).Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	items := result.Diagnostics
	if len(items) != 1 || items[0].RuleID != "arch.no-async" || items[0].SourceLocation.File != "src/bad.ts" {
		t.Fatalf("expected one arch.no-async violation in src/bad.ts, got %+v", items)
	}
}

func writeTestFile(t *testing.T, root, relativePath, contents string) string {
	t.Helper()

	path := filepath.Join(root, filepath.FromSlash(relativePath))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDeclaredWriterCapabilityPolicy(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	fixture := filepath.Join(repoRoot, "testdata", "call-provenance")
	// writer-policy.ts uses the SDK helpers and writer-policy-manual.ts is the hand-written rule.
	// Both run on every variant and must report the same rule, assertion, file, range and message.
	// Two reasons are worded differently by the helpers. A second owner entry that does not exist
	// is also an intended difference: only the helpers report it.
	renamedReasons := strings.NewReplacer(
		"missing or unsupported owner", "missing or unsupported declaration",
		"owner incomplete", "declaration incomplete",
	)
	unchanged := func(message string) string { return message }
	for _, test := range []struct {
		name               string
		missingExport      bool
		noWrites           bool
		wrappedIndex       bool
		reusedSignature    bool
		aliasedOwner       bool
		missingSecondEntry bool
		interfaceOwner     bool
	}{
		{name: "selected export alias"},
		{name: "wrapped static index", wrappedIndex: true},
		{name: "missing export alias", missingExport: true},
		{name: "no forbidden writes", noWrites: true},
		{name: "property reuses another member", reusedSignature: true},
		{name: "export is not an interface or class", aliasedOwner: true},
		{name: "second owner entry does not exist", missingSecondEntry: true},
		{name: "interface owner", interfaceOwner: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			check := func(ruleFile string, reword func(string) string) (brief, full []string) {
				root := t.TempDir()
				for _, file := range []string{"contracts.ts", "calls.ts", "tsconfig.json"} {
					contents, err := os.ReadFile(filepath.Join(fixture, file))
					if err != nil {
						t.Fatal(err)
					}
					source := string(contents)
					if test.interfaceOwner && file == "contracts.ts" {
						source = strings.Replace(source, "export class Writer {\n\twrite(): void {}", "export interface Writer {\n\twrite(): void;", 1)
					}
					if test.interfaceOwner && file == "calls.ts" {
						source = strings.Replace(source, ", type TextWriter, Writer,", ", type TextWriter,", 1)
						source = strings.Replace(source, "Writer.prototype.write()", "undefined", 1)
					}
					if test.reusedSignature && file == "contracts.ts" {
						source = "interface Base { write(): void }\n" + strings.Replace(source, "export class Writer {\n\twrite(): void {}", "export class Writer {\n\twrite: Base[\"write\"] = () => {};", 1)
					}
					if test.wrappedIndex && file == "calls.ts" {
						source = strings.Replace(source, "shared.write()", `shared[(("write" as const) satisfies string)]()`, 1)
					}
					if test.missingExport && file == "contracts.ts" {
						source = strings.Replace(source, "export type { Writer as PublicWriter };", "", 1)
					}
					if test.aliasedOwner && file == "contracts.ts" {
						source = strings.Replace(source, "export type { Writer as PublicWriter };", "export type PublicWriter = Writer;", 1)
					}
					if test.noWrites && file == "calls.ts" {
						source = strings.ReplaceAll(source, "store.write()", "store.read()")
						source = strings.ReplaceAll(source, "Writer.prototype.write()", "Writer.prototype.toString()")
					}
					writeTestFile(t, root, file, source)
				}
				rulePath := filepath.Join(fixture, ruleFile)
				if test.missingSecondEntry {
					contents, err := os.ReadFile(rulePath)
					if err != nil {
						t.Fatal(err)
					}
					// The helper rule gives the second row the label of the first, so it also proves
					// that each row is checked on its own when rows share an entry.
					owners, replacement := `owner_entry: [["PublicWriter", "contracts.ts", "PublicWriter"]],`,
						`owner_entry: [["PublicWriter", "contracts.ts", "PublicWriter"], ["PublicWriter", "contracts.ts", "MissingWriter"]],`
					if ruleFile == "writer-policy-manual.ts" {
						owners, replacement = `owner_entry: [["contracts.ts", "PublicWriter"]],`,
							`owner_entry: [["contracts.ts", "PublicWriter"], ["contracts.ts", "MissingWriter"]],`
					}
					if strings.Count(string(contents), owners) != 1 {
						t.Fatalf("%s: expected exactly one %s", ruleFile, owners)
					}
					rulePath = writeTestFile(t, t.TempDir(), ruleFile, strings.Replace(string(contents), owners, replacement, 1))
				}
				result, err := openTestSession(t, Config{WorkspaceRoot: testpack.Build(t, repoRoot, root, rulePath)}, typescript.New(typescript.Options{Files: typescript.FileScopeWalk})).Check(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				for _, item := range result.Diagnostics {
					if item.RuleID != "arch.no-writer-write" || item.DiagnosticKind != diagnostics.KindArchitectureViolation ||
						item.Severity != diagnostics.SeverityError || item.SourceLocation == nil || item.SourceLocation.File != "calls.ts" {
						t.Fatalf("%s: unexpected diagnostic: %+v", ruleFile, item)
					}
					location, message := item.SourceLocation, reword(item.Message)
					brief = append(brief, fmt.Sprintf("%s:%d:%s", item.AssertionID, location.StartLine, message))
					full = append(full, fmt.Sprintf("%s %s %s:%d:%d-%d:%d %s", item.RuleID, item.AssertionID, location.File, location.StartLine, location.StartColumn, location.EndLine, location.EndColumn, message))
				}
				slices.Sort(brief)
				slices.Sort(full)
				return brief, full
			}
			signatureIssues := []string{
				"indeterminate:14:Cannot establish Writer.write policy: unsupported",
				"indeterminate:15:Cannot establish Writer.write policy: synthetic",
				"indeterminate:16:Cannot establish Writer.write policy: unresolved",
			}
			forbiddenWrites := []string{
				"forbidden:7:Forbidden member: Writer.write",
				"forbidden:9:Forbidden member: Writer.write",
				"forbidden:24:Forbidden member: Writer.write",
			}
			want := slices.Clone(signatureIssues)
			switch {
			case test.missingExport || test.missingSecondEntry:
				want = append(want, "indeterminate:1:Cannot establish Writer.write policy: missing export")
			case test.aliasedOwner:
				want = append(want, "indeterminate:1:Cannot establish Writer.write policy: missing or unsupported declaration")
			case test.reusedSignature:
				want = append(want,
					"indeterminate:7:Cannot establish Writer.write policy: unsupported",
					"indeterminate:9:Cannot establish Writer.write policy: unsupported",
					"indeterminate:24:Cannot establish Writer.write policy: unsupported")
			case test.interfaceOwner:
				want = append(want, forbiddenWrites[:2]...)
			case !test.noWrites:
				want = append(want, forbiddenWrites...)
			}
			slices.Sort(want)
			helperBrief, helperFull := check("writer-policy.ts", unchanged)
			if !slices.Equal(helperBrief, want) {
				t.Fatalf("policy diagnostics = %q, want %q", helperBrief, want)
			}
			if test.name == "selected export alias" {
				fieldFinding := "arch.no-writer-write forbidden calls.ts:24:11-24:35 Forbidden member: Writer.write"
				if !slices.Contains(helperFull, fieldFinding) {
					t.Fatalf("instance field call is missing its located violation %q: %q", fieldFinding, helperFull)
				}
			}
			manualBrief, manualFull := check("writer-policy-manual.ts", renamedReasons.Replace)
			if test.missingSecondEntry {
				// One flag stands for all entries in the hand-written rule, so a missing entry goes
				// unnoticed while another entry resolves.
				wantManual := append(slices.Clone(signatureIssues), forbiddenWrites...)
				slices.Sort(wantManual)
				if !slices.Equal(manualBrief, wantManual) {
					t.Fatalf("hand-written policy diagnostics = %q, want %q", manualBrief, wantManual)
				}
				return
			}
			if !slices.Equal(helperFull, manualFull) {
				t.Fatalf("helper rule and hand-written rule differ:\nhelpers: %q\nhand-written: %q", helperFull, manualFull)
			}
		})
	}
}

func TestDlStringsRoundTripThroughMangle(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	tricky, err := json.Marshal("q\"s'b\\n\nt\tc\x01d\x7fé😀`${x}")
	if err != nil {
		t.Fatal(err)
	}
	rulePath := writeTestFile(t, t.TempDir(), "round-trip.ts", `import { dl, rule } from "@lintai/sdk";
const tricky = `+string(tricky)+`;
export default rule("t.round-trip").version(1)
	.program(dl`+"`"+`Decl v(M, S, N, K). v(M, ${tricky}, ${-12}, ${dl.name("a/b_c")}) :- ts.module_path(M, F), F = "src/pure/math.ts".`+"`"+`)
	.report("v")
		.message((row) => JSON.stringify([row.S === tricky, row.N, row.K]));
`)
	result, err := openTestSession(t, Config{
		WorkspaceRoot: testpack.Build(t, repoRoot, filepath.Join(repoRoot, "testdata/fixtures/workspace"), rulePath),
	}, typescript.New(typescript.Options{Files: typescript.FileScopeWalk})).Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	items := result.Diagnostics
	if len(items) != 1 || items[0].Message != `[true,-12,"/a/b_c"]` {
		t.Fatalf("expected the values to round-trip, got %+v", items)
	}
}

// !lintai.glob(P, X) holds when P does not match X, a clause can end with a name
// constant (Layer != /core.), and with verbatimModuleSyntax an
// import { type X } is a runtime import. Before this, the first was an
// error, the second did not parse, and the third was not a runtime import.
func TestNegatedGlobAndTrailingNameConstant(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspaceRoot := t.TempDir()
	writeTestFile(t, workspaceRoot, "tsconfig.json", `{"compilerOptions": {"module": "preserve", "moduleResolution": "bundler", "verbatimModuleSyntax": true}}`)
	writeTestFile(t, workspaceRoot, "src/core/a.ts", "export type A = number;\n")
	writeTestFile(t, workspaceRoot, "src/ui/b.ts", "import { type A } from \"../core/a\";\nexport const b: A = 1;\n")
	writeTestFile(t, workspaceRoot, "lintai-rules/runtime.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("t.runtime").version(1)
	.program(dl`+"`"+`Decl r(Imp). r(Imp) :- ts.import_edge(Imp, F, _, _), lintai.glob(F, "src/**"), ts.import_runtime(Imp).`+"`"+`)
	.report("r").message(() => "runtime");
`)
	writeTestFile(t, workspaceRoot, "lintai-rules/outside.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("t.outside").version(1)
	.program(dl`+"`"+`Decl layer(M, L). layer(M, /ui) :- ts.module_path(M, F), lintai.glob(F, "src/ui/**"). layer(M, /core) :- ts.module_path(M, F), lintai.glob(F, "src/core/**").
Decl v(M). v(M) :- ts.module_path(M, F), !lintai.glob(F, "src/core/**"), layer(M, L), L != /core.
# a comment with /core. in it
Decl w(M). w(M) :- ts.module_path(M, F), F = "src/a/b.c", layer(M, /ui.x).`+"`"+`)
	.report("v").message(() => "outside");
`)
	result, err := openTestSession(t, Config{
		WorkspaceRoot: testpack.Build(t, repoRoot, workspaceRoot, "lintai-rules/*.ts"),
	}, typescript.New()).Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	items := result.Diagnostics
	byRule := map[string][]string{}
	for _, item := range items {
		if item.SourceLocation == nil {
			t.Fatalf("rule execution failed: %+v", item)
		}
		byRule[item.RuleID] = append(byRule[item.RuleID], item.SourceLocation.File)
	}
	if got := byRule["t.outside"]; len(got) != 1 || got[0] != "src/ui/b.ts" {
		t.Fatalf("expected one t.outside violation in src/ui/b.ts, got %+v", items)
	}
	if got := byRule["t.runtime"]; len(got) != 1 || got[0] != "src/ui/b.ts" {
		t.Fatalf("expected the retained type import to be a runtime import, got %+v", items)
	}
}

// A rule with severity off is not evaluated, so it reports nothing even when
// its program fails. A warning rule's violations are warnings, but its
// execution errors are errors.
func TestRuleSeverity(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspaceRoot := t.TempDir()
	writeTestFile(t, workspaceRoot, "src/a.ts", "export async function a() {\n\treturn 1;\n}\n")
	writeTestFile(t, workspaceRoot, "lintai-rules/rules.ts", `import { dl, rule } from "@lintai/sdk";
export const soft = rule("t.soft").version(1)
	.program(dl`+"`"+`Decl v(Fn). v(Fn) :- ts.fn_async(Fn).`+"`"+`)
	.report("v").message(() => "soft");
`)
	writeTestFile(t, workspaceRoot, "lintai-rules/broken-off.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("t.broken-off").version(1)
	.program(dl`+"`"+`Decl v(F). v(F) :- ts.module(F)`+"`"+`)
	.report("v").message(() => "x");
`)
	writeTestFile(t, workspaceRoot, "lintai-rules/broken-warning.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("t.broken-warning").version(1)
	.program(dl`+"`"+`Decl v(F). v(F) :- ts.module(F)`+"`"+`)
	.report("v").message(() => "x");
`)
	writeTestFile(t, workspaceRoot, "lintai-rules/soft.ts", `export { soft as default } from "./rules";
`)
	result, err := openTestSession(t, Config{
		WorkspaceRoot: testpack.Build(t, repoRoot, workspaceRoot, "lintai-rules/broken-*.ts", "lintai-rules/soft.ts"),
		Rule: map[string]RulePolicy{
			"t.soft":           {Severity: "warning"},
			"t.broken-off":     {Severity: "off"},
			"t.broken-warning": {Severity: "warning"},
			"t.missing":        {Severity: "off"},
		},
	}, typescript.New()).Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	items := result.Diagnostics
	got := make([]string, 0, len(items))
	for _, item := range items {
		got = append(got, item.RuleID+" "+string(item.DiagnosticKind)+" "+string(item.Severity)+" "+item.Phase)
	}
	sort.Strings(got)
	want := []string{
		"t.broken-warning rule_execution_error error program_parse",
		"t.missing rule_execution_error error config",
		"t.soft architecture_violation warning ",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Rules check types through structural facts. The example rule from
// docs/examples.md reports an exported async action that does not return
// Promise<ActionResult<T>>, and type_contains finds a named type nested in
// a signature.
func TestStructuralTypeRules(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspaceRoot := t.TempDir()
	writeTestFile(t, workspaceRoot, "tsconfig.json", `{"compilerOptions": {"strict": true, "module": "preserve", "moduleResolution": "bundler"}}`)
	writeTestFile(t, workspaceRoot, "src/core/result.ts", "export type ActionResult<T> = { ok: true; value: T } | { ok: false; error: string };\n")
	writeTestFile(t, workspaceRoot, "src/legacy/types.ts", "export type ActionResult<T> = { done: T };\n")
	writeTestFile(t, workspaceRoot, "src/infra/db.ts", "export class Db { query(): number { return 1; } }\n")
	const actionSource = `import type { ActionResult } from "../core/result";
import type { ActionResult as Legacy } from "../legacy/types";
export async function save(): Promise<ActionResult<number>> { return { ok: true, value: 1 }; }
export async function legacy(): Promise<Legacy<number>> { return { done: 1 }; }
export const wrongDirect = async () => 1;
export const wrongWrapped = (async () => 2);
export const wrongChecked = (async () => 3) satisfies () => Promise<number>;
export default (async () => 4);
`
	writeTestFile(t, workspaceRoot, "src/actions/save.ts", actionSource)
	writeTestFile(t, workspaceRoot, "src/domain/user.ts", `import type { Db } from "../infra/db";
export interface Hidden { forbidden: Db }
export function hidden(value: Hidden): void {}
export function load(input: { db: Db[] }): number { return input.db.length; }
export function sync(): number { return 1; }
export const plain = (): number => 1;
export function maybe(): Promise<number> | undefined { return undefined; }
export function constrained<T extends Db>(x: T): void {}
export function picked<K extends keyof Db>(k: K): Db[K] { return null as never; }
`)
	actionRule, err := os.ReadFile(filepath.Join(repoRoot, "testdata/npm-smoke/lintai-rules/actions-return-action-result.ts"))
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, workspaceRoot, "lintai-rules/actions.ts", string(actionRule))
	writeTestFile(t, workspaceRoot, "lintai-rules/domain.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("arch.domain-signatures").version(1)
	.program(dl`+"`"+`
		Decl violation(Fn, Name).
		Decl signature_type(Fn, T).
		Decl mentions_infra(Fn).
		signature_type(Fn, T) :- ts.fn_signature(Fn, Sig), ts.signature_param(Sig, _, T).
		signature_type(Fn, T) :- ts.fn_signature(Fn, Sig), ts.signature_returns(Sig, T).
		mentions_infra(Fn) :- signature_type(Fn, T), ts.type_named(T, Origin, _), lintai.glob(Origin, "src/infra/**").
		mentions_infra(Fn) :- signature_type(Fn, T), ts.type_contains(T, Inner), ts.type_named(Inner, Origin, _), lintai.glob(Origin, "src/infra/**").
		violation(Fn, Name) :- ts.fn(Fn, File, Name), ts.fn_exported(Fn), lintai.glob(File, "src/domain/**"), mentions_infra(Fn).
	`+"`"+`)
	.report("violation")
	.message((row) => row.Name);
`)
	writeTestFile(t, workspaceRoot, "lintai-rules/domain-strict.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("arch.domain-signatures-strict").version(1)
	.program(dl`+"`"+`
		Decl violation(Fn, Name).
		Decl signature_type(Fn, T).
		signature_type(Fn, T) :- ts.fn_signature(Fn, Sig), ts.signature_param(Sig, _, T).
		signature_type(Fn, T) :- ts.fn_signature(Fn, Sig), ts.signature_returns(Sig, T).
		violation(Fn, Name) :- ts.fn(Fn, File, Name), ts.fn_exported(Fn), lintai.glob(File, "src/domain/**"), signature_type(Fn, T), ts.type_reaches_incomplete(T).
	`+"`"+`)
	.report("violation")
	.message((row) => row.Name);
`)
	writeTestFile(t, workspaceRoot, "lintai-rules/awaited.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("t.awaited").version(1)
	.program(dl`+"`"+`
		Decl v(Fn, Name, Text).
		v(Fn, Name, Text) :- ts.fn(Fn, _, Name), ts.fn_signature(Fn, Sig), ts.signature_returns_awaited(Sig, T), ts.type_display(T, Text).
	`+"`"+`)
	.report("v")
	.message((row) => `+"`${row.Name}:${row.Text}`"+`);
`)
	result, err := openTestSession(t, Config{
		WorkspaceRoot: testpack.Build(t, repoRoot, workspaceRoot, "lintai-rules/*.ts"),
	}, typescript.New()).Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	items := result.Diagnostics
	byRule := map[string][]string{}
	for _, item := range items {
		byRule[item.RuleID] = append(byRule[item.RuleID], item.Message)
	}
	for _, messages := range byRule {
		sort.Strings(messages)
	}
	wrappedName := fmt.Sprintf("<anonymous@%d>", strings.Index(actionSource, "async () => 2"))
	checkedName := fmt.Sprintf("<anonymous@%d>", strings.Index(actionSource, "async () => 3"))
	defaultName := fmt.Sprintf("<anonymous@%d>", strings.Index(actionSource, "async () => 4"))
	wantActions := []string{
		"legacy must return Promise<ActionResult<T>>, but returns Promise<ActionResult<number>>", "wrongDirect must return Promise<ActionResult<T>>, but returns Promise<number>",
		wrappedName + " must return Promise<ActionResult<T>>, but returns Promise<number>", checkedName + " must return Promise<ActionResult<T>>, but returns Promise<number>", defaultName + " must return Promise<ActionResult<T>>, but returns Promise<number>",
	}
	sort.Strings(wantActions)
	if got := byRule["arch.actions-return-action-result"]; !slices.Equal(got, wantActions) {
		t.Fatalf("actions rule: got %v, want %v", got, wantActions)
	}
	// type_contains sees the Db in the properties of the workspace
	// interface Hidden, but not in a type parameter constraint or an
	// indexed access type. The strict rule also catches the omitted methods
	// of Db and ordinary Promise/Array library interfaces.
	if got := byRule["arch.domain-signatures"]; strings.Join(got, ",") != "hidden,load" {
		t.Fatalf("domain rule: %+v", items)
	}
	if got := byRule["arch.domain-signatures-strict"]; strings.Join(got, ",") != "constrained,hidden,load,maybe,picked" {
		t.Fatalf("strict domain rule: %v", got)
	}
	// fn_returns_awaited unwraps one lib Promise, not a union that has one.
	want := []string{"Db.query:number", "constrained:void", "hidden:void", "legacy:ActionResult<number>", "load:number", "maybe:Promise<number> | undefined", "picked:Db[K]", "plain:number", "save:ActionResult<number>", "sync:number", "wrongDirect:number", wrappedName + ":number", checkedName + ":number", defaultName + ":number"}
	sort.Strings(want)
	if got := byRule["t.awaited"]; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("fn_returns_awaited: got %v, want %v", got, want)
	}
}

// type_reaches_unknown_contents ignores only omitted methods. A strict rule
// reports a positive match first and "cannot tell" only without one.
func TestTypeReachesUnknownContents(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeTestFile(t, root, "tsconfig.json", `{"files":[],"references":[{"path":"./strict"},{"path":"./loose"}]}`)
	writeTestFile(t, root, "strict/tsconfig.json", `{"compilerOptions":{"strict":true},"include":["**/*.ts","../src/**/*.ts","../shared/**/*.ts"]}`)
	writeTestFile(t, root, "loose/tsconfig.json", `{"compilerOptions":{"strict":false},"include":["**/*.ts","../shared/**/*.ts"]}`)
	writeTestFile(t, root, "shared/r.ts", "export type R = { a: string | undefined };\n")
	writeTestFile(t, root, "loose/use.ts", `import type { R } from "../shared/r";
export function looseUse(x: R): void {}
`)
	writeTestFile(t, root, "node_modules/reqpkg/package.json", `{"name":"reqpkg","version":"1.0.0","types":"index.d.ts"}`)
	writeTestFile(t, root, "node_modules/reqpkg/index.d.ts", "export interface Base {}\nexport interface Request extends Base {}\n")
	writeTestFile(t, root, "src/legacy.d.ts", "export interface Legacy { name: string }\n")
	writeTestFile(t, root, "src/model.ts", `export interface Approved { readonly approved: true }
export interface SubmitRequest { approval: Approved }
export interface Envelope<T> { approval: Approved; payload: T }
export class Runner { run(): void {} }
export class Hidden { #approval: Approved = { approved: true }; }
export interface App { name: string }
declare global { interface Window { app: App } }
declare module "reqpkg" { interface Base { approval: Approved } }
`)
	writeTestFile(t, root, "src/use.ts", `import type { Request } from "reqpkg";
import type { R } from "../shared/r";
import type { Legacy } from "./legacy";
import type { Approved, SubmitRequest, Envelope, Runner, Hidden } from "./model";
export function envelope(x: Envelope<string>): void {}
export function legacy(x: Legacy): void {}
export function window(x: Window): void {}
export function conflicted(x: R): void {}
export function hidden(x: Hidden): void {}
export function external(x: Request): void {}
export function request(x: SubmitRequest): void {}
export function list(x: Approved[]): void {}
export function promise(x: Promise<Approved>): void {}
export function runner(x: Runner): void {}
`)
	writeTestFile(t, root, "lintai-rules/unknown.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("t.unknown").version(1)
	.program(dl`+"`"+`
		Decl param(Fn, Name, T).
		param(Fn, Name, T) :- ts.fn(Fn, File, Name), lintai.glob(File, "src/**"), ts.fn_signature(Fn, Sig), ts.signature_param(Sig, 0, T).
		Decl approved(T).
		approved(T) :- ts.type_named(T, _, "Approved").
		Decl holds(Fn, Name).
		holds(Fn, Name) :- param(Fn, Name, T), ts.type_contains(T, A), approved(A).
		Decl unknown(Fn, Name).
		unknown(Fn, Name) :- param(Fn, Name, T), ts.type_reaches_unknown_contents(T).
		Decl cannot_tell(Fn, Name).
		cannot_tell(Fn, Name) :- unknown(Fn, Name), !holds(Fn, Name).
	`+"`"+`)
	.report("holds", "unknown", "cannot_tell")
	.message((row) => row.Name);
`)
	result, err := openTestSession(t, Config{
		WorkspaceRoot: testpack.Build(t, repoRoot, root, "lintai-rules/*.ts"),
	}, typescript.New()).Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, item := range result.Diagnostics {
		if item.RuleID != "t.unknown" {
			t.Fatalf("unexpected diagnostic: %+v", item)
		}
		got[item.AssertionID] = append(got[item.AssertionID], item.Message)
	}
	for assertion, want := range map[string]string{
		"holds":       "list,promise,request",
		"unknown":     "conflicted,envelope,external,hidden,legacy,list,promise,window",
		"cannot_tell": "conflicted,envelope,external,hidden,legacy,window",
	} {
		sort.Strings(got[assertion])
		if strings.Join(got[assertion], ",") != want {
			t.Errorf("%s: got %v, want %s", assertion, got[assertion], want)
		}
	}
}

func TestActionReturnRuleUsesOwnerSignature(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name       string
		rootConfig string
		groups     []string
		want       []string
	}{
		{
			name:       "loose",
			rootConfig: `{"compilerOptions":{"strict":false},"files":["src/actions/save.ts","src/core/result.ts"],"references":[{"path":"./loose"}]}`,
			groups:     []string{"loose"},
			want:       []string{"wrong must return Promise<ActionResult<T>>, but returns Promise<number>"},
		},
		{
			name:       "strict",
			rootConfig: `{"compilerOptions":{"strict":true},"files":["src/actions/save.ts","src/core/result.ts"],"references":[{"path":"./strict"}]}`,
			groups:     []string{"strict"},
			want: []string{
				"mixed must return Promise<ActionResult<T>>, but returns Promise<ActionResult<number> | undefined>",
				"wrong must return Promise<ActionResult<T>>, but returns Promise<number>",
			},
		},
		{
			name:       "both",
			rootConfig: `{"compilerOptions":{"strict":false},"files":["src/actions/save.ts","src/core/result.ts"],"references":[{"path":"./loose"},{"path":"./strict"}]}`,
			groups:     []string{"loose", "strict"},
			want: []string{
				"wrong must return Promise<ActionResult<T>>, but returns Promise<number>",
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			writeTestFile(t, root, "tsconfig.json", test.rootConfig)
			writeTestFile(t, root, "src/core/result.ts", `export type ActionResult<T> = { ok: true; value: T } | { ok: false; error: string };`)
			writeTestFile(t, root, "src/actions/save.ts", `import type { ActionResult } from "../core/result";
export async function approved(): Promise<ActionResult<number>> { return { ok: true, value: 1 }; }
export async function wrong(): Promise<number> { return 1; }
export async function mixed(): Promise<ActionResult<number> | undefined> { return undefined; }
export async function ambiguous(value: string | undefined): Promise<ActionResult<number>> { return { ok: true, value: value?.length ?? 0 }; }
`)
			for _, group := range test.groups {
				strict := "false"
				if group == "strict" {
					strict = "true"
				}
				writeTestFile(t, root, group+"/tsconfig.json", `{"compilerOptions":{"strict":`+strict+`},"include":["**/*.ts","../src/**/*.ts"]}`)
				writeTestFile(t, root, group+"/use.ts", `export { mixed } from "../src/actions/save";`)
			}
			rulePath := filepath.Join(repoRoot, "testdata/npm-smoke/lintai-rules/actions-return-action-result.ts")
			result, err := openTestSession(t, Config{
				WorkspaceRoot: testpack.Build(t, repoRoot, root, rulePath),
			}, typescript.New()).Check(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			items := result.Diagnostics
			got := make([]string, 0, len(items))
			for _, item := range items {
				if item.RuleID != "arch.actions-return-action-result" || item.SourceLocation == nil || item.SourceLocation.File != "src/actions/save.ts" {
					t.Fatalf("unexpected diagnostic: %+v", item)
				}
				got = append(got, item.Message)
			}
			sort.Strings(got)
			if strings.Join(got, "\n") != strings.Join(test.want, "\n") {
				t.Fatalf("diagnostics got %q, want %q", got, test.want)
			}
		})
	}
}

func TestStrictRulesTreatUncertainCalleesAsIndeterminate(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeTestFile(t, root, "src/pure/values.ts", `let callback = (() => 0);
export function replace() { callback = () => Date.now(); }
export function invoke() { return callback(); }
export function escapeMutable() { return [1].map(callback); }
export function applyMutable() { return callback.call(undefined); }
export function inferred(callback = Date.now) { return callback(); }
export function named(flag: boolean) { return (flag ? function first() { return 0; } : function second() { return 1; })(); }
export function unnamed(flag: boolean) { return (flag ? () => 0 : () => 1)(); }
export function literal() { return ((() => 0))(); }
const stable = (() => 0);
export function bound() { return (stable as () => number)(); }
`)
	writeTestFile(t, root, "lintai-rules/strict.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("test.strict").version(1)
  .program(dl`+"`"+`
    Decl selected(Fn, Name).
    selected(Fn, Name) :- ts.fn(Fn, _, Name), ts.fn_exported(Fn), Name != "replace".
    Decl ambient(Fn, Name).
    ambient(Fn, Name) :- selected(Fn, Name), ts.owner_reaches_ambient_strict(Fn, _).
    Decl indeterminate(Fn, Name).
    indeterminate(Fn, Name) :- selected(Fn, Name), ts.owner_reaches_unresolved(Fn).
    indeterminate(Fn, Name) :- selected(Fn, Name), ts.site_owner(Site, Fn), ts.fn_value_escape_unknown(Site).
  `+"`"+`)
  .report("ambient", "indeterminate").message((row, ctx) => `+"`${row.Name}:${ctx.assertion_id}`"+`);
`)
	result, err := openTestSession(t, Config{WorkspaceRoot: testpack.Build(t, repoRoot, root, "lintai-rules/*.ts")}, typescript.New()).Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	items := result.Diagnostics
	var got []string
	for _, item := range items {
		if item.RuleID != "test.strict" {
			t.Fatalf("unexpected diagnostic: %+v", item)
		}
		got = append(got, item.Message)
	}
	sort.Strings(got)
	want := []string{"applyMutable:indeterminate", "escapeMutable:indeterminate", "inferred:ambient", "inferred:indeterminate", "invoke:indeterminate", "named:indeterminate", "unnamed:indeterminate"}
	if !slices.Equal(got, want) {
		t.Fatalf("strict rule outcomes = %v, want %v", got, want)
	}
}

// A callback parameter makes its function conditional. Each call site that
// binds the argument discharges the condition for that caller only.
func TestCallbackObligationsBindPerCaller(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeTestFile(t, root, "src/callbacks.ts", `function apply(f: () => number) { return f(); }
function pure() { return 1; }
function clock() { return Date.now(); }
let letBound = () => 1;
let flag = false;
export function caller() { return apply(pure); }
export function clockCaller() { return apply(clock); }
export function dateCaller() { return apply(Date.now); }
export function letCaller() { return apply(letBound); }
export function retry(fn: () => number) { return apply(fn); }
export function retryClean() { return retry(pure); }
export function retryUnknown() { return retry(letBound); }
export function apply2(f: (x: number) => number) { return [1].map(x => f(x)); }
export function nestedClean() { return apply2(x => x); }
export function make(f: () => void) { return { run() { f(); } }; }
export function viaMake() { make(() => {}).run(); }
export function viaOther(other: ReturnType<typeof make>) { other.run(); }
function higher(g: (f: () => number) => number) { return g(pure); }
export function mapApply() { return [pure].map(apply); }
export function timerApply() { setTimeout(apply); }
export function callApply() { return apply.call(null, pure); }
export function passApply() { return higher(apply); }
export function selfish(f: () => number) { setTimeout(selfish); return f(); }
function recur(f: () => number): number { if (flag) recur(f); return f(); }
export function recurClean() { return recur(pure); }
function both(f: () => number, g?: () => number) { return f() + (g ? g() : 0); }
export function bothAbsent() { return both(pure); }
export function bothUnknown() { return both(pure, letBound); }
export function external(xs: number[]) { xs.forEach(letBound); }
`)
	writeTestFile(t, root, "lintai-rules/callbacks.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("test.callbacks").version(1)
  .program(dl`+"`"+`
    Decl unbound(Fn, Name).
    unbound(Fn, Name) :- ts.fn(Fn, _, Name), ts.owner_reaches_unbound_call(Fn).
    Decl obligation(Fn, Name).
    obligation(Fn, Name) :- ts.fn(Fn, _, Name), ts.owner_has_param_obligation(Fn).
    Decl unresolved(Fn, Name).
    unresolved(Fn, Name) :- ts.fn(Fn, _, Name), ts.owner_reaches_unresolved(Fn).
    Decl ambient(Fn, Name).
    ambient(Fn, Name) :- ts.fn(Fn, _, Name), ts.owner_reaches_ambient_strict(Fn, _).
  `+"`"+`)
  .report("unbound", "obligation", "unresolved", "ambient").message((row, ctx) => `+"`${row.Name}:${ctx.assertion_id}`"+`);
`)
	result, err := openTestSession(t, Config{WorkspaceRoot: testpack.Build(t, repoRoot, root, "lintai-rules/*.ts")}, typescript.New()).Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, item := range result.Diagnostics {
		if item.RuleID != "test.callbacks" {
			t.Fatalf("unexpected diagnostic: %+v", item)
		}
		if !strings.HasPrefix(item.Message, "<anonymous@") {
			got = append(got, item.Message)
		}
	}
	sort.Strings(got)
	want := []string{
		"apply2:obligation", "apply2:unresolved", "apply:obligation", "apply:unresolved",
		"both:obligation", "both:unresolved", "bothAbsent:unresolved", "bothUnknown:unbound", "bothUnknown:unresolved",
		"callApply:unbound", "callApply:unresolved", "caller:unresolved",
		"clock:ambient", "clockCaller:ambient", "clockCaller:unresolved",
		"dateCaller:ambient", "dateCaller:unbound", "dateCaller:unresolved", "external:unbound",
		"higher:obligation", "higher:unresolved", "letCaller:unbound", "letCaller:unresolved",
		"make.run:unbound", "make.run:unresolved", "make:unbound", "make:unresolved",
		"mapApply:unbound", "mapApply:unresolved", "nestedClean:unresolved", "passApply:unbound", "passApply:unresolved",
		"recur:obligation", "recur:unresolved", "recurClean:unresolved",
		"retry:obligation", "retry:unresolved", "retryClean:unresolved", "retryUnknown:unbound", "retryUnknown:unresolved",
		"selfish:ambient", "selfish:obligation", "selfish:unbound", "selfish:unresolved",
		"timerApply:ambient", "timerApply:unbound", "timerApply:unresolved",
		"viaMake:unbound", "viaMake:unresolved", "viaOther:unbound", "viaOther:unresolved",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("callback outcomes:\ngot  %q\nwant %q", got, want)
	}
}

func TestExportedInfrastructureTypePolicyFindsKnexWithoutFlaggingContracts(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspaceRoot := t.TempDir()
	writeTestFile(t, workspaceRoot, "tsconfig.json", `{"compilerOptions":{"strict":true,"module":"preserve","moduleResolution":"bundler"},"include":["src/**/*.ts"]}`)
	writeTestFile(t, workspaceRoot, "node_modules/knex/package.json", `{"name":"knex","types":"index.d.ts"}`)
	writeTestFile(t, workspaceRoot, "node_modules/knex/index.d.ts", `export interface Knex { query(sql: string): Promise<unknown> }`)
	writeTestFile(t, workspaceRoot, "node_modules/@echo/grpc/package.json", `{"name":"@echo/grpc","types":"index.d.ts"}`)
	writeTestFile(t, workspaceRoot, "node_modules/@echo/grpc/index.d.ts", `export type EchoMessage = { eventVersionId: number; traceId: string }`)
	writeTestFile(t, workspaceRoot, "src/common/validation.ts", `import type { Knex } from "knex";
export type ValidationContext = { db: Knex; actorId: string };
`)
	writeTestFile(t, workspaceRoot, "src/common/left.ts", `export type { ValidationContext } from "./validation";`)
	writeTestFile(t, workspaceRoot, "src/common/right.ts", `export type { ValidationContext } from "./validation";`)
	writeTestFile(t, workspaceRoot, "src/common/event.ts", `export type EventDTO = { eventVersionId: number };`)
	writeTestFile(t, workspaceRoot, "src/common/rpc.ts", `import type { EchoMessage } from "@echo/grpc";
export type EventMessage = { payload: EchoMessage };
`)
	writeTestFile(t, workspaceRoot, "src/common/index.ts", `export type { ValidationContext } from "./left";
export type { ValidationContext as ContextThroughRight } from "./right";
export type { EventDTO } from "./event";
export type { EventMessage } from "./rpc";
`)
	rule := `import { dl, rule } from "@lintai/sdk";
export default rule("arch.public-api-infrastructure-types").version(1)
	.program(dl` + "`" + `
		Decl api_root(Export, File, Name, Type).
		api_root(E, F, N, T) :- ts.module_path(M, F), ts.module_export(E, M, N, /type), lintai.glob(F, "src/common/index.ts"), ts.export_target(E, D), ts.declaration_type(D, /type, T).
		Decl reaches_knex(Type).
		reaches_knex(T) :- ts.type_named(T, "knex", _), ts.type_origin_kind(T, /package).
		reaches_knex(T) :- ts.type_child(T, Child), reaches_knex(Child).
		Decl violation(Export, Name).
		violation(Export, Name) :- api_root(Export, _, Name, Type), reaches_knex(Type).
	` + "`" + `)
	.report("violation")
	.message((row) => row.Name);
`
	writeTestFile(t, workspaceRoot, "lintai-rules/public-api.ts", rule)
	result, err := openTestSession(t, Config{
		WorkspaceRoot: testpack.Build(t, repoRoot, workspaceRoot, "lintai-rules/*.ts"),
	}, typescript.New()).Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	items := result.Diagnostics
	var got []string
	for _, item := range items {
		if item.RuleID != "arch.public-api-infrastructure-types" {
			t.Fatalf("unexpected diagnostic: %+v", item)
		}
		got = append(got, item.Message)
	}
	sort.Strings(got)
	want := []string{"ContextThroughRight", "ValidationContext"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("public API policy findings: got %v, want %v", got, want)
	}
}

// Exercise the published facts and the prelude on the same ownership boundaries.
func TestSuspensionOwnershipAndReferencePolicy(t *testing.T) {
	const source = `function known() {}
export function total(input = (known(), import.meta.env)) {
  function nestedAlone() {} function nested() {} const later = nested;
  [1].map(async () => {
    known();
    unknown();
    const saved = known;
    Date.now();
    import.meta.env;
    await unknown();
  });
}
class Absent {
  call = known();
  missing = unknown();
  clock = Date.now();
  meta = import.meta.env;
  value = () => known();
}
class Present {
  field = known();
  constructor(x: number); constructor(x?: number) {}
}
async function make() {
  class Missing { field = await unknown(); }
}
Date.now();
export function values() { const saved = () => known(); return function returned() { known(); }; }
export function choose(flag: boolean) {
  (flag ? () => 0 : () => Date.now())();
  (((() => known()) as () => void)!)();
  const bound = ((() => known()) satisfies () => void);
  (bound as () => void)();
}
`
	root := t.TempDir()
	writeTestFile(t, root, "src/scorecard/total.ts", source)
	writeTestFile(t, root, "src/scorecard/only-unsupported.ts", `class Only { value = await unknown(); }`)
	session := openTestSession(t, Config{}, typescript.New(typescript.Options{Files: typescript.FileScopeWalk}))
	defer session.Close()
	catalog := session.catalog
	requested := map[string]map[facts.Predicate]struct{}{"ts": {}}
	for _, relation := range catalog.entries[0].description.BaseRelations {
		requested["ts"][relation.Predicate] = struct{}{}
	}
	assembled, err := catalog.collect(context.Background(), root, requested, nil, observe.Full)
	if err != nil {
		t.Fatal(err)
	}
	var snapshotFacts []testFact
	for predicate := range requested["ts"] {
		sym := ast.PredicateSym{Symbol: predicate.Name, Arity: predicate.Arity}
		err := assembled.base.GetFacts(ast.NewQuery(sym), func(atom ast.Atom) error {
			values := make([]facts.Value, len(atom.Args))
			for index, arg := range atom.Args {
				value, err := factValue(arg.(ast.Constant))
				if err != nil {
					return err
				}
				values[index] = value
			}
			snapshotFacts = append(snapshotFacts, testFact{Relation: strings.TrimPrefix(predicate.Name, "ts."), Values: values})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	lines := map[string]int{}
	for _, fact := range snapshotFacts {
		if fact.Relation == "location" && fact.Values[1].String == "src/scorecard/total.ts" {
			lines[fact.Values[0].String] = int(fact.Values[2].Number)
		}
	}
	find := func(relation string, line int) []testFact {
		var result []testFact
		for _, fact := range snapshotFacts {
			if fact.Relation == relation && lines[fact.Values[0].String] == line {
				result = append(result, fact)
			}
		}
		return result
	}
	fnIDs := make(map[string]string)
	for _, fact := range snapshotFacts {
		if fact.Relation == "fn" {
			fnIDs[fact.Values[2].String] = fact.Values[0].String
		}
	}
	owner := func(site string) string {
		for _, fact := range snapshotFacts {
			if fact.Relation == "site_owner" && fact.Values[0].String == site {
				return fact.Values[1].String
			}
		}
		return ""
	}
	unsupported := func(site string) string {
		for _, fact := range snapshotFacts {
			if fact.Relation == "site_attribution_unsupported" && fact.Values[0].String == site {
				return fact.Values[1].String
			}
		}
		return ""
	}
	callback := fnIDs[fmt.Sprintf("<anonymous@%d>", strings.Index(source, "async () =>"))]
	scorecard := fnIDs["total"]
	known := fnIDs["known"]
	constructor := fnIDs["Present.constructor"]
	for _, check := range []struct {
		relation   string
		line       int
		fn, reason string
	}{
		{"call_edge", 2, scorecard, ""}, {"meta_access", 2, scorecard, ""}, {"fn_ref", 3, scorecard, ""}, {"fn_ref", 4, scorecard, ""},
		{"call_edge", 5, callback, ""}, {"call_unresolved", 6, callback, ""},
		{"fn_ref", 7, callback, ""}, {"external_call", 8, callback, ""},
		{"ambient_use", 8, callback, ""}, {"global_ref", 8, callback, ""},
		{"meta_access", 9, callback, ""}, {"call_unresolved", 10, callback, ""},
		{"call_edge", 14, "", "instance_construction"}, {"call_unresolved", 15, "", "instance_construction"},
		{"external_call", 16, "", "instance_construction"}, {"ambient_use", 16, "", "instance_construction"},
		{"global_ref", 16, "", "instance_construction"}, {"meta_access", 17, "", "instance_construction"},
		{"fn_ref", 18, "", "instance_construction"}, {"call_edge", 21, constructor, ""},
	} {
		rows := find(check.relation, check.line)
		if len(rows) != 1 {
			t.Errorf("%s line %d: got %v", check.relation, check.line, rows)
			continue
		}
		site := rows[0].Values[0].String
		if got := owner(site); got != check.fn {
			t.Errorf("%s line %d owner = %q, want %q", check.relation, check.line, got, check.fn)
		}
		if got := unsupported(site); got != check.reason {
			t.Errorf("%s line %d unsupported = %q, want %q", check.relation, check.line, got, check.reason)
		}

	}
	if rows := find("call_edge", 5); len(rows) == 1 && rows[0].Values[1].String != known {
		t.Errorf("wrong callback target: %v", rows)
	}
	if rows := find("fn_ref", 7); len(rows) == 1 && rows[0].Values[1].String != known {
		t.Errorf("wrong referenced function: %v", rows)
	}
	if rows := find("fn_ref", 3); len(rows) == 1 && rows[0].Values[1].String != fnIDs["total.nested"] {
		t.Errorf("wrong nested function reference: %v", rows)
	}
	var valueTargets []string
	for _, row := range find("fn_ref", 28) {
		if got := owner(row.Values[0].String); got != fnIDs["values"] {
			t.Errorf("function value owner = %q: %v", got, row)
		}
		valueTargets = append(valueTargets, row.Values[1].String)
	}
	slices.Sort(valueTargets)
	if want := []string{fnIDs["values.saved"], fnIDs["values.returned"]}; !slices.Equal(valueTargets, slices.Sorted(slices.Values(want))) {
		t.Errorf("assigned and returned references = %v, want %v", valueTargets, want)
	}
	if rows := find("suspension_site", 10); len(rows) != 1 {
		t.Errorf("callback suspension: %v", rows)
	} else {
		site := rows[0].Values[0].String
		found := false
		for _, fact := range snapshotFacts {
			if fact.Relation == "site_owner" && fact.Values[0].String == site && fact.Values[1].String == callback {
				found = true
			}
		}
		if !found || !strings.HasPrefix(site, "ts:site:") {
			t.Errorf("callback suspension owner or ID: %v", rows)
		}
	}
	if rows := find("suspension_site", 25); len(rows) != 1 {
		t.Errorf("unsupported suspension: %v", rows)
	} else if reason := unsupported(rows[0].Values[0].String); reason != "instance_construction" {
		t.Errorf("unsupported suspension reason = %q", reason)
	}
	if rows := find("ambient_use", 27); len(rows) != 1 || owner(rows[0].Values[0].String) != "ts:module:src/scorecard/total.ts" || unsupported(rows[0].Values[0].String) != "" {
		t.Errorf("module ambient use: %v", rows)
	}
	choose := fnIDs["choose"]
	for _, check := range []struct {
		line             int
		relation, target string
	}{
		{30, "call_unresolved", ""},
		{31, "call_edge", fnIDs[fmt.Sprintf("<anonymous@%d>", strings.Index(source, "() => known()) as"))]},
		{33, "call_edge", fnIDs[fmt.Sprintf("<anonymous@%d>", strings.Index(source, "() => known()) satisfies"))]},
	} {
		var outcomes []testFact
		for _, relation := range []string{"call_edge", "external_call", "call_unresolved"} {
			for _, row := range find(relation, check.line) {
				if owner(row.Values[0].String) == choose {
					outcomes = append(outcomes, row)
				}
			}
		}
		if len(outcomes) != 1 || outcomes[0].Relation != check.relation || check.target != "" && outcomes[0].Values[1].String != check.target {
			t.Errorf("choose line %d outcomes: %v", check.line, outcomes)
		}
	}
	if rows := find("fn_ref", 30); len(rows) != 2 {
		t.Errorf("conditional function values: %v", rows)
	}
	if rows := find("fn_ref", 31); len(rows) != 0 {
		t.Errorf("direct IIFE was also treated as a function value: %v", rows)
	}
	for _, fact := range snapshotFacts {
		if fact.Relation == "fn_ref" && fact.Values[1].String == fnIDs["total.nestedAlone"] {
			t.Errorf("declaration created a reference: %v", fact)
		}
		if fact.Relation == "call_edge" && owner(fact.Values[0].String) == scorecard && fact.Values[1].String == callback {
			t.Errorf("containment created a call: %v", fact)
		}
		if fact.Relation == "fn_awaits" && fact.Values[0].String != callback {
			t.Errorf("await attributed to wrong function: %v", fact)
		}
		if fact.Relation == "suspension_at_module" {
			t.Errorf("callback suspension attributed to module: %v", fact)
		}
	}
	output := runtime.ProgramOutput{Text: `
Decl direct(Fn).
direct(Fn) :- ts.fn_suspends(Fn).
direct(Fn) :- ts.site_owner(Site, Fn), ts.call_edge(Site, To), !ts.site_attribution_unknown(Site), direct(To).
Decl with_refs(Fn).
with_refs(Fn) :- ts.fn_suspends(Fn).
with_refs(Fn) :- ts.site_owner(Site, Fn), ts.call_edge(Site, To), !ts.site_attribution_unknown(Site), with_refs(To).
with_refs(Fn) :- ts.site_owner(Site, Fn), ts.fn_ref(Site, To), !ts.site_attribution_unknown(Site), with_refs(To).
Decl selected(Fn).
selected(Fn) :- ts.fn(Fn, File, _), ts.fn_exported(Fn), lintai.glob(File, "src/scorecard/**").
Decl call_only(Fn).
call_only(Fn) :- selected(Fn), direct(Fn).
Decl follow_refs(Fn).
follow_refs(Fn) :- selected(Fn), with_refs(Fn).
Decl module_seen(File).
module_seen(Module) :- ts.module_path(Module, File), ts.module_has_suspension(File).
Decl bad_owner(Site).
bad_owner(Site) :- ts.site_attribution_unsupported(Site, _), ts.site_owner(Site, _).
Decl uncertain(Fn).
uncertain(Fn) :- ts.fn(Fn, _, "choose"), ts.owner_has_unresolved_call(Fn).
`}
	violations, perr := evaluateProgram(assembled.base, catalog.sources, catalog.schemaDecls, assembled.anchors, assembled.reportable, assembled.namespaces, output, []string{"call_only", "follow_refs", "module_seen", "bad_owner", "uncertain"}, nil, evalOptions{})
	if perr != nil {
		t.Fatal(perr)
	}
	var got []string
	for _, item := range violations {
		got = append(got, item.predicate+":"+item.anchor)
	}
	slices.Sort(got)
	want := []string{"follow_refs:" + scorecard, "module_seen:ts:module:src/scorecard/only-unsupported.ts", "module_seen:ts:module:src/scorecard/total.ts", "uncertain:" + choose}
	if !slices.Equal(got, want) {
		t.Fatalf("policy rows = %v, want %v", got, want)
	}
}

// configuredRuleSource reports a violation for each catalog item named in its
// items option and a configuration finding for each name that is no item.
func configuredRuleSource() string {
	return `import { dl, optionPointer, rule } from "@lintai/sdk";
export default rule("fixture.configured").version(1)
	.facts(({ env }) => ({ item_option: (env.items as string[]).map((code, index) => [optionPointer("items", index), code]) }))
	.program(dl` + "`" + `Decl item_option(Entry, Code) descr [extensional()].
		Decl violation(Entity, Code). violation(Entity, Code) :- catalog.usable(Entity, Code), item_option(_, Code).
		Decl known(Code). known(Code) :- catalog.usable(_, Code).
		Decl problem(Entry, Code). problem(Entry, Code) :- item_option(Entry, Code), !known(Code).` + "`" + `)
	.report("violation").reportConfig("problem")
	.message((row, ctx) => ctx.assertion_id === "problem" ? "unknown item " + row.Code : "item " + row.Code);
`
}

func TestRuleConfigurationFindings(t *testing.T) {
	repo, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeTestFile(t, root, "lintai-rules/configured.ts", configuredRuleSource())
	options := parallelFixtureOptions(t, repo, root)
	const contents = "[rule.\"fixture.configured\"]\nseverity = %q\n\n[rule.\"fixture.configured\".options]\nitems = [\n  \"a\",\n  \"zzz\",\n]\n"
	for _, tc := range []struct {
		name, severity string
		located        bool
	}{
		{"located", "error", true},
		{"warning rule", "warning", true},
		{"no locations", "error", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config, err := workspace.LoadWorkspaceConfig(writeTestFile(t, root, "lintai.toml", fmt.Sprintf(contents, tc.severity)), false)
			if err != nil {
				t.Fatal(err)
			}
			run := options
			run.Rule, run.Explain = config.Rule, true
			if tc.located {
				run.ConfigLocations = config.Locations
			}
			session := openTestSession(t, run, newParallelFixtureProducer())
			result, err := session.Check(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			var findings, violations []diagnostics.Diagnostic
			for _, item := range result.Diagnostics {
				switch item.DiagnosticKind {
				case diagnostics.KindRuleConfigurationError:
					findings = append(findings, item)
				case diagnostics.KindArchitectureViolation:
					violations = append(violations, item)
				default:
					t.Fatalf("unexpected diagnostic: %+v", item)
				}
			}
			if len(violations) != 1 || violations[0].Message != "item a" || violations[0].Severity != diagnostics.Severity(tc.severity) {
				t.Fatalf("violations of the rule: %+v", violations)
			}
			var wantLocation *diagnostics.SourceLocation
			if tc.located {
				wantLocation = &diagnostics.SourceLocation{File: "lintai.toml", StartLine: 7, StartColumn: 3, EndLine: 7, EndColumn: 8}
			}
			if len(findings) != 1 {
				t.Fatalf("configuration findings: %+v", findings)
			}
			finding := findings[0]
			if finding.AssertionID != "problem" || finding.Message != "unknown item zzz" || finding.Severity != diagnostics.SeverityError ||
				finding.EntityIdentity != nil || finding.ConfigEntry == nil || finding.ConfigEntry.Pointer != "/items/1" ||
				!reflect.DeepEqual(finding.SourceLocation, wantLocation) || len(finding.Explanation) == 0 || finding.Phase != "" {
				t.Fatalf("configuration finding: %+v", finding)
			}
			if !tc.located {
				return
			}
			published, err := session.RefreshAll(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(published.WorkspaceProblems) != 1 || published.WorkspaceProblems[0].DiagnosticKind != diagnostics.KindRuleConfigurationError {
				t.Fatalf("workspace problems: %+v", published.WorkspaceProblems)
			}
			for _, group := range published.Files {
				for _, item := range group.Diagnostics {
					if item.DiagnosticKind == diagnostics.KindRuleConfigurationError {
						t.Fatalf("configuration finding in the group of %s", group.File)
					}
				}
			}
		})
	}
}

func TestLocatedRuleErrors(t *testing.T) {
	repo, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	program := "Decl violation(Entity, Code). violation(Entity, Code) :- catalog.usable(Entity, Code)."
	writeTestFile(t, root, "lintai-rules/broken.ts", `throw "initialization failed"; export default {};`)
	writeTestFile(t, root, "lintai-rules/dup-a.ts", parallelRuleSource("fixture.dup", program, "(row) => row.Code"))
	writeTestFile(t, root, "lintai-rules/dup-b.ts", parallelRuleSource("fixture.dup", program, "(row) => row.Code"))
	writeTestFile(t, root, "lintai-rules/zod.ts", `import { z } from "zod";
export const config = z.object({ writes: z.array(z.object({ file: z.string(), name: z.string() })), mode: z.string() });
`+parallelRuleSource("fixture.zod", program, "(row) => row.Code"))
	options := parallelFixtureOptions(t, repo, root)
	config, err := workspace.LoadWorkspaceConfig(writeTestFile(t, root, "lintai.toml", `[rules]
entries = [
  "lintai-rules/broken.ts",
  "lintai-rules/dup-a.ts",
  "lintai-rules/dup-b.ts",
  "lintai-rules/zod.ts",
]

[rule."fixture.zod".options]
writes = [{ file = "x" }]

[rule."fixture.unknown".options]
x = 1
`), false)
	if err != nil {
		t.Fatal(err)
	}
	options.Rule, options.ConfigLocations = config.Rule, config.Locations
	result, err := openTestSession(t, options, newParallelFixtureProducer()).Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, item := range result.Diagnostics {
		if item.DiagnosticKind != diagnostics.KindRuleExecutionError {
			continue
		}
		entry := "-"
		if item.ConfigEntry != nil {
			entry = fmt.Sprintf("%q", item.ConfigEntry.Pointer)
		}
		location := item.SourceLocation
		if location == nil {
			t.Fatalf("rule error without a location: %+v", item)
		}
		message, _, _ := strings.Cut(item.Message, ":")
		got = append(got, fmt.Sprintf("%s %s %s:%d:%d-%d:%d %s %s", item.RuleID, item.Phase, location.File, location.StartLine, location.StartColumn, location.EndLine, location.EndColumn, entry, message))
	}
	want := []string{
		`lintai-rules/broken.ts load lintai.toml:3:3-3:27 - lintai-rules/broken.ts`,
		`fixture.dup config lintai.toml:4:3-4:26 - rule id "fixture.dup" is used by more than one rule file (lintai-rules/dup-a.ts, lintai-rules/dup-b.ts); each rule needs its own id`,
		`fixture.dup config lintai.toml:5:3-5:26 - rule id "fixture.dup" is used by more than one rule file (lintai-rules/dup-a.ts, lintai-rules/dup-b.ts); each rule needs its own id`,
		`fixture.zod config lintai.toml:9:1-9:29 "/mode" option /mode`,
		`fixture.zod config lintai.toml:10:11-10:25 "/writes/0/name" option /writes/0/name`,
		`fixture.unknown config lintai.toml:12:1-12:33 - policy is configured for rule "fixture.unknown", but no loaded rule has this id`,
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("located rule errors:\n got %q\nwant %q", got, want)
	}
}

package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"codeberg.org/TauCeti/mangle-go/factstore"
	"github.com/bigbizze/lintai/backend/typescript"
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/facts"
	"github.com/bigbizze/lintai/internal/rulepack"
	"github.com/bigbizze/lintai/internal/testpack"
	"github.com/bigbizze/lintai/runtime"
)

// sdkHelperProgramText builds a rule module with the SDK, as the CLI does, and returns the text
// that its program() produces.
func sdkHelperProgramText(t *testing.T, source string) string {
	t.Helper()
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	workspace := testpack.Build(t, repoRoot, root, writeTestFile(t, root, "rule.ts", source))
	data, err := os.ReadFile(filepath.Join(workspace, rulepack.Path))
	if err != nil {
		t.Fatal(err)
	}
	pack, err := rulepack.Decode(data)
	if err != nil || len(pack.Entries) != 1 {
		t.Fatalf("decode pack: %v (%d entries)", err, len(pack.Entries))
	}
	inspection, err := runtime.Inspect(t.Context(), pack.Entries[0].Code)
	if err != nil {
		t.Fatal(err)
	}
	defer inspection.Rule.Close()
	if err := inspection.Rule.Configure(nil); err != nil {
		t.Fatal(err)
	}
	output, err := inspection.Rule.Program()
	if err != nil {
		t.Fatal(err)
	}
	return output.Text
}

// The SDK helpers name their internal predicates <output>__<suffix>, so Mangle has to accept a
// double underscore in a predicate name, also in a negated premise.
func TestMangleAcceptsDoubleUnderscoreInPredicateNames(t *testing.T) {
	catalog, declarations := typeScriptCatalogForTest(t)
	program := runtime.ProgramOutput{
		Text: `Decl seed(X) descr [extensional()].
Decl out__x(X).
out__x(X) :- seed(X).
Decl none__y(X).
none__y(X) :- seed(X), X = "absent".
Decl out(X).
out(X) :- out__x(X), !none__y(X).`,
		Facts: map[string][][]any{"seed": {{"a"}}},
	}
	// expectNonEmpty fails the evaluation when out has no rows.
	_, perr := evaluateProgram(factstore.NewMultiIndexedArrayInMemoryStore(), catalog, declarations, nil, nil, []string{"ts"}, program, nil, []string{"out"}, evalOptions{})
	if perr != nil {
		t.Fatalf("a predicate name that contains __ failed in phase %s: %v", perr.phase, perr)
	}
}

// Current producer fixtures cover the known reasons. These two cases need supplied facts:
// a reason not yet in the schema and a site with no declaration evidence at all.
func TestCallDeclarationIssuesPropagateReasonsAndFallback(t *testing.T) {
	program := sdkHelperProgramText(t, `import { dl, rule } from "@lintai/sdk";
import { callDeclarationIssues } from "@lintai/sdk/ts";
export default rule("t.call-declaration-issues").version(1)
	.program(dl`+"`"+`
		Decl selected(Site, File) descr [extensional()].
		${callDeclarationIssues({ sites: "selected", issue: "call_issue" })}
		Decl future_ok().
		future_ok() :- call_issue("ts:future", "scope.ts", "future/detail"), !call_issue("ts:future", "scope.ts", "missing declaration").
		Decl fallback_ok().
		fallback_ok() :- call_issue("ts:missing", "scope.ts", "missing declaration").
	`+"`"+`)
	.report("call_issue").message(() => "x");
`)
	// The store bypasses schema validation to model a future producer reason.
	base, err := testStore([]testFact{{"ts.call_declaration_incomplete", []facts.Value{facts.String("ts:future"), facts.Name("future/detail")}}})
	if err != nil {
		t.Fatal(err)
	}
	catalog, declarations := typeScriptCatalogForTest(t)
	output := runtime.ProgramOutput{Text: program, Facts: map[string][][]any{"selected": {{"ts:future", "scope.ts"}, {"ts:missing", "scope.ts"}}}}
	_, perr := evaluateProgram(base, catalog, declarations, nil, nil, []string{"ts"}, output, nil, []string{"future_ok", "fallback_ok"}, evalOptions{})
	if perr != nil {
		t.Fatalf("evaluate helper in phase %s: %v", perr.phase, perr)
	}
}

// Two helper calls with the same output name define one predicate twice. Nothing in the SDK
// can see both calls, so the engine reports the duplicate Decl when it analyses the program.
func TestHelperCallsWithTheSameOutputNameAreReported(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeTestFile(t, root, "calls.ts", "export function f() {}\nf();\n")
	rulePath := writeTestFile(t, t.TempDir(), "duplicate.ts", `import { dl, rule } from "@lintai/sdk";
import { scopedCallSites } from "@lintai/sdk/ts";
export default rule("t.duplicate-output").version(1)
	.facts(() => ({ scope: [["calls.ts"]] }))
	.program(dl`+"`"+`
		Decl scope(File) descr [extensional()].
		${scopedCallSites({ scope: "scope", out: "selected" })}
		${scopedCallSites({ scope: "scope", out: "selected" })}
		Decl reported(Site).
		reported(S) :- selected(S, _).
	`+"`"+`)
	.report("reported").message(() => "x");
`)
	result, err := openTestSession(t, Config{WorkspaceRoot: testpack.Build(t, repoRoot, root, rulePath)}, typescript.New(typescript.Options{Files: typescript.FileScopeWalk})).Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Diagnostics) != 1 {
		t.Fatalf("expected one rule error, got %+v", result.Diagnostics)
	}
	item := result.Diagnostics[0]
	if item.RuleID != "t.duplicate-output" || item.DiagnosticKind != diagnostics.KindRuleExecutionError ||
		item.Phase != "program_analysis" || !strings.Contains(item.Message, "selected") || !strings.Contains(item.Message, "declared more than once") {
		t.Fatalf("expected a program_analysis error about the duplicate Decl of selected, got %+v", item)
	}
}

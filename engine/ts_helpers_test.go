package engine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"codeberg.org/TauCeti/mangle-go/parse"
	"github.com/bigbizze/lintai/backend/typescript"
	"github.com/bigbizze/lintai/diagnostics"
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

// uncoveredCallDeclarationReasons returns each reason that no clause of the call_issue predicate
// selects with ts.call_declaration_incomplete(_, /reason).
func uncoveredCallDeclarationReasons(t *testing.T, program string, reasons []string) []string {
	t.Helper()
	unit, err := parse.Unit(strings.NewReader(splitConstantTerminators(program)))
	if err != nil {
		t.Fatal(err)
	}
	covered := map[string]bool{}
	for _, clause := range unit.Clauses {
		if clause.Head.Predicate.Symbol != "call_issue" || clause.Head.Predicate.Arity != 3 {
			continue
		}
		for _, premise := range clause.Premises {
			atom, ok := premise.(ast.Atom)
			if !ok || atom.Predicate.Symbol != "ts.call_declaration_incomplete" || len(atom.Args) != 2 {
				continue
			}
			if name, ok := atom.Args[1].(ast.Constant); ok && name.Type == ast.NameType {
				covered[strings.TrimPrefix(name.Symbol, "/")] = true
			}
		}
	}
	var missing []string
	for _, reason := range reasons {
		if !covered[reason] {
			missing = append(missing, reason)
		}
	}
	return missing
}

// callDeclarationIssues must fail closed on every reason that the schema allows. When a reason
// is added to call_declaration_incomplete in backend/typescript/schema.mg, a call with that
// reason would otherwise pass the policy unnoticed.
func TestCallDeclarationIssuesCoverEverySchemaReason(t *testing.T) {
	description, err := typescript.New().Describe()
	if err != nil {
		t.Fatal(err)
	}
	var reasons []string
	for _, relation := range description.BaseRelations {
		if relation.Predicate.Name != "ts.call_declaration_incomplete" {
			continue
		}
		for _, argument := range relation.Arguments {
			if argument.Name == "Reason" {
				reasons = argument.AllowedNames
			}
		}
	}
	if len(reasons) == 0 {
		t.Fatal("backend/typescript/schema.mg lists no allowed Reason names for call_declaration_incomplete")
	}
	program := sdkHelperProgramText(t, `import { dl, rule } from "@lintai/sdk";
import { callDeclarationIssues } from "@lintai/sdk/ts";
export default rule("t.call-declaration-issues").version(1)
	.program(dl`+"`"+`
		Decl call_site(Site, File) descr [extensional()].
		${callDeclarationIssues({ sites: "call_site", issue: "call_issue" })}
	`+"`"+`)
	.report("call_issue").message(() => "x");
`)
	if missing := uncoveredCallDeclarationReasons(t, program, reasons); len(missing) > 0 {
		t.Fatalf("callDeclarationIssues does not select these reasons of call_declaration_incomplete: %q (schema: %q)", missing, reasons)
	}

	// The check has to notice a gap in either direction.
	gap := strings.Replace(program, "ts.call_declaration_incomplete(S, /synthetic)", "ts.call_declaration_incomplete(S, /unsupported)", 1)
	if gap == program {
		t.Fatal("the generated program has no clause for the synthetic reason")
	}
	if missing := uncoveredCallDeclarationReasons(t, gap, reasons); !slices.Equal(missing, []string{"synthetic"}) {
		t.Fatalf("a program without the synthetic clause: uncovered reasons = %q, want [synthetic]", missing)
	}
	if missing := uncoveredCallDeclarationReasons(t, program, append(slices.Clone(reasons), "added_to_the_schema")); !slices.Equal(missing, []string{"added_to_the_schema"}) {
		t.Fatalf("a new schema reason: uncovered reasons = %q, want [added_to_the_schema]", missing)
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

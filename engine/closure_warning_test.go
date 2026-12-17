package engine

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbizze/lintai/backend/typescript"
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/internal/testpack"
)

func runClosureRule(t *testing.T, tsSource, ruleSource string) Result {
	t.Helper()
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeTestFile(t, root, "src/app.ts", tsSource)
	rulePath := writeTestFile(t, t.TempDir(), "rule.ts", ruleSource)
	session := openTestSession(t, Config{
		WorkspaceRoot: testpack.Build(t, repoRoot, root, rulePath),
	}, typescript.New(typescript.Options{Files: typescript.FileScopeWalk}))
	result, err := session.Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func assertClosureWarning(t *testing.T, warnings []string, ruleID, predicate string) {
	t.Helper()
	for _, warning := range warnings {
		if strings.Contains(warning, ruleID) &&
			strings.Contains(warning, predicate) &&
			strings.Contains(warning, "docs/rule-design.md") {
			return
		}
	}
	t.Fatalf("expected warning naming rule %q, predicate %q, and docs/rule-design.md; got %v", ruleID, predicate, warnings)
}

func TestAllPairsClosureWarningRightLinear(t *testing.T) {
	result := runClosureRule(t,
		`export function bad() {}
export function helper() { bad(); }
export function entry() { helper(); }
`,
		`import { dl, rule } from "@lintai/sdk";
export default rule("test.right-linear-closure").version(1).program(dl`+"`"+`
	Decl call_reach(A, B).
	call_reach(A, B) :- ts.calls(A, B).
	call_reach(A, C) :- ts.calls(A, B), call_reach(B, C).

	Decl target(Fn).
	target(Fn) :- ts.fn(Fn, _, "bad").

	Decl violation(Fn).
	violation(Fn) :- call_reach(Fn, Target), target(Target).
`+"`"+`).report("violation").message(() => "reaches bad");
`,
	)
	assertClosureWarning(t, result.Warnings, "test.right-linear-closure", "call_reach")
	for _, item := range result.Diagnostics {
		if item.DiagnosticKind != diagnostics.KindArchitectureViolation {
			t.Fatalf("closure warning must never produce a non-violation diagnostic: %+v", item)
		}
	}
	if len(result.Diagnostics) != 2 {
		t.Fatalf("expected 2 violations (entry and helper), got %+v", result.Diagnostics)
	}
}

func TestAllPairsClosureWarningLeftLinear(t *testing.T) {
	result := runClosureRule(t,
		`export function bad() {}
export function helper() { bad(); }
export function entry() { helper(); }
`,
		`import { dl, rule } from "@lintai/sdk";
export default rule("test.left-linear-closure").version(1).program(dl`+"`"+`
	Decl call_reach(A, B).
	call_reach(A, B) :- ts.calls(A, B).
	call_reach(A, C) :- call_reach(A, B), ts.calls(B, C).

	Decl root(Fn).
	root(Fn) :- ts.fn(Fn, _, "entry").

	Decl violation(Fn, Callee).
	violation(Fn, Callee) :- root(Fn), call_reach(Fn, Callee).
`+"`"+`).report("violation").message(() => "entry reaches callee");
`,
	)
	assertClosureWarning(t, result.Warnings, "test.left-linear-closure", "call_reach")
	if len(result.Diagnostics) != 2 || result.Diagnostics[0].DiagnosticKind != diagnostics.KindArchitectureViolation {
		t.Fatalf("expected 2 violations (helper and bad) and no error diagnostics, got %+v", result.Diagnostics)
	}
}

func TestAllPairsClosureWarningWithEdgeGuardAndPreludeClosure(t *testing.T) {
	result := runClosureRule(t,
		`export interface Box { value: any; }
export function f(x: Box) { return x; }
`,
		`import { dl, rule } from "@lintai/sdk";
export default rule("test.guarded-and-prelude-closure").version(1).program(dl`+"`"+`
	Decl hidden_prop(T, N).
	hidden_prop(T, N) :- ts.type_prop_visibility(T, N, _).

	Decl public_prop_contains(T, Inner).
	public_prop_contains(T, C) :- ts.type_prop(T, N, C), !hidden_prop(T, N).
	public_prop_contains(T, D) :- ts.type_prop(T, N, C), !hidden_prop(T, N), public_prop_contains(C, D).

	Decl sig_type(Fn, T).
	sig_type(Fn, T) :- ts.fn_signature(Fn, Sig), ts.signature_param(Sig, _, T).

	Decl via_custom(Fn).
	via_custom(Fn) :- sig_type(Fn, T), public_prop_contains(T, Inner), ts.type_kind(Inner, /any).

	Decl via_prelude(Fn).
	via_prelude(Fn) :- sig_type(Fn, T), ts.type_contains(T, Inner), ts.type_kind(Inner, /any).
`+"`"+`).report("via_custom", "via_prelude").message(() => "contains any");
`,
	)
	assertClosureWarning(t, result.Warnings, "test.guarded-and-prelude-closure", "public_prop_contains")
	assertClosureWarning(t, result.Warnings, "test.guarded-and-prelude-closure", "ts.type_contains")
}

func TestNoAllPairsClosureWarningForPropagationRules(t *testing.T) {
	cases := []struct {
		name       string
		ruleSource string
	}{
		{
			name: "unary target propagation",
			ruleSource: `import { dl, rule } from "@lintai/sdk";
export default rule("test.unary-propagation").version(1).program(dl` + "`" + `
	Decl reaches_any(T).
	reaches_any(T) :- ts.type_kind(T, /any).
	reaches_any(T) :- ts.type_child(T, C), reaches_any(C).

	Decl violation(Fn).
	violation(Fn) :- ts.fn_signature(Fn, Sig), ts.signature_param(Sig, _, T), reaches_any(T).
` + "`" + `).report("violation").message(() => "reaches any");
`,
		},
		{
			name: "binary reason-carrying propagation",
			ruleSource: `import { dl, rule } from "@lintai/sdk";
export default rule("test.reason-propagation").version(1).program(dl` + "`" + `
	Decl seed(T, Reason).
	seed(T, "any") :- ts.type_kind(T, /any).

	Decl reaches_reason(T, Reason).
	reaches_reason(T, R) :- seed(T, R).
	reaches_reason(T, R) :- ts.type_child(T, C), reaches_reason(C, R).

	Decl violation(Fn, Reason).
	violation(Fn, R) :- ts.fn_signature(Fn, Sig), ts.signature_param(Sig, _, T), reaches_reason(T, R).
` + "`" + `).report("violation").message((row) => String(row.Reason));
`,
		},
		{
			name: "root-seeded recursion",
			ruleSource: `import { dl, rule } from "@lintai/sdk";
export default rule("test.root-seeded").version(1).program(dl` + "`" + `
	Decl entry(Fn).
	entry(Fn) :- ts.fn(Fn, _, "f").

	Decl from_entry(Root, Callee).
	from_entry(R, B) :- entry(R), ts.calls(R, B).
	from_entry(R, C) :- from_entry(R, B), ts.calls(B, C).

	Decl violation(Fn).
	violation(Fn) :- from_entry(Fn, _).
` + "`" + `).report("violation").message(() => "entry reaches call");
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := runClosureRule(t, `export function f(x: any) { return x; }`, tc.ruleSource)
			if len(result.Warnings) != 0 {
				t.Fatalf("expected no warnings for %s, got %v", tc.name, result.Warnings)
			}
		})
	}
}

func TestNoAllPairsClosureWarningWhenUseNeedsBothSides(t *testing.T) {
	tsSource := `export function a() { b(); }
export function b() { a(); }
`
	cases := []struct {
		name       string
		ruleSource string
	}{
		{
			name: "cycle check alongside one-sided use",
			ruleSource: `import { dl, rule } from "@lintai/sdk";
export default rule("test.cycle-use").version(1).program(dl` + "`" + `
	Decl reach(A, B).
	reach(A, B) :- ts.calls(A, B).
	reach(A, C) :- ts.calls(A, B), reach(B, C).

	Decl target(Fn).
	target(Fn) :- ts.fn(Fn, _, "b").

	Decl one_sided(Fn).
	one_sided(Fn) :- reach(Fn, T), target(T).

	Decl cycle(A, B).
	cycle(A, B) :- reach(A, B), reach(B, A), A != B.
` + "`" + `).report("one_sided", "cycle").message(() => "finding");
`,
		},
		{
			name: "self reachability",
			ruleSource: `import { dl, rule } from "@lintai/sdk";
export default rule("test.self-reach").version(1).program(dl` + "`" + `
	Decl reach(A, B).
	reach(A, B) :- ts.calls(A, B).
	reach(A, C) :- ts.calls(A, B), reach(B, C).

	Decl self_cycle(Fn).
	self_cycle(Fn) :- reach(Fn, Fn).
` + "`" + `).report("self_cycle").message(() => "self cycle");
`,
		},
		{
			name: "exports both unrestricted ends",
			ruleSource: `import { dl, rule } from "@lintai/sdk";
export default rule("test.all-pairs-export").version(1).program(dl` + "`" + `
	Decl reach(A, B).
	reach(A, B) :- ts.calls(A, B).
	reach(A, C) :- ts.calls(A, B), reach(B, C).

	Decl pair(A, B).
	pair(A, B) :- reach(A, B).
` + "`" + `).report("pair").message(() => "pair");
`,
		},
		{
			name: "ends coupled by another relation",
			ruleSource: `import { dl, rule } from "@lintai/sdk";
export default rule("test.coupled-ends").version(1).program(dl` + "`" + `
	Decl reach(A, B).
	reach(A, B) :- ts.calls(A, B).
	reach(A, C) :- ts.calls(A, B), reach(B, C).

	Decl same_file_reach(A).
	same_file_reach(A) :- reach(A, B), ts.fn(A, File, _), ts.fn(B, File, _).
` + "`" + `).report("same_file_reach").message(() => "same file");
`,
		},
		{
			name: "closure directly reported",
			ruleSource: `import { dl, rule } from "@lintai/sdk";
export default rule("test.direct-report").version(1).program(dl` + "`" + `
	Decl reach(A, B).
	reach(A, B) :- ts.calls(A, B).
	reach(A, C) :- ts.calls(A, B), reach(B, C).
` + "`" + `).report("reach").message(() => "reach");
`,
		},
		{
			name: "closure in expectNonEmpty",
			ruleSource: `import { dl, rule } from "@lintai/sdk";
export default rule("test.expect-non-empty").version(1).program(dl` + "`" + `
	Decl reach(A, B).
	reach(A, B) :- ts.calls(A, B).
	reach(A, C) :- ts.calls(A, B), reach(B, C).

	Decl target(Fn).
	target(Fn) :- ts.fn(Fn, _, "b").

	Decl violation(Fn).
	violation(Fn) :- reach(Fn, T), target(T).
` + "`" + `).report("violation").expectNonEmpty("reach").message(() => "reaches b");
`,
		},
		{
			name: "negation over two variables",
			ruleSource: `import { dl, rule } from "@lintai/sdk";
export default rule("test.negated-pair").version(1).program(dl` + "`" + `
	Decl reach(A, B).
	reach(A, B) :- ts.calls(A, B).
	reach(A, C) :- ts.calls(A, B), reach(B, C).

	Decl missing(A, B).
	missing(A, B) :- ts.fn(A, _, _), ts.fn(B, _, _), !reach(A, B).
` + "`" + `).report("missing").message(() => "unreachable");
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := runClosureRule(t, tsSource, tc.ruleSource)
			if len(result.Warnings) != 0 {
				t.Fatalf("expected no warnings for %s, got %v", tc.name, result.Warnings)
			}
		})
	}
}

func TestAllPairsClosureWarningDeliveryAcrossSessionReuse(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	// No violations exist in this workspace, so diagnostics must remain empty
	// (unchanged clean exit status) while result.Warnings delivers the warning.
	writeTestFile(t, root, "src/app.ts", "export function clean() {}\n")
	rulePath := writeTestFile(t, t.TempDir(), "rule.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("test.clean-with-warning").version(1).program(dl`+"`"+`
	Decl reach(A, B).
	reach(A, B) :- ts.calls(A, B).
	reach(A, C) :- ts.calls(A, B), reach(B, C).

	Decl target(Fn).
	target(Fn) :- ts.fn(Fn, _, "missing").

	Decl violation(Fn).
	violation(Fn) :- reach(Fn, T), target(T).
`+"`"+`).report("violation").message(() => "unreachable");
`)
	session := openTestSession(t, Config{
		WorkspaceRoot: testpack.Build(t, repoRoot, root, rulePath),
	}, typescript.New(typescript.Options{Files: typescript.FileScopeWalk}))

	first, err := session.Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Diagnostics) != 0 {
		t.Fatalf("expected zero diagnostics on clean workspace, got %+v", first.Diagnostics)
	}
	assertClosureWarning(t, first.Warnings, "test.clean-with-warning", "reach")
	if len(session.ruleEntries) != 1 {
		t.Fatalf("expected 1 retained rule entry, got %d", len(session.ruleEntries))
	}
	var firstPlan *rulePlan
	for _, entry := range session.ruleEntries {
		firstPlan = entry.plan
	}
	if firstPlan == nil {
		t.Fatal("expected retained rulePlan after first check")
	}

	// A second check reuses the cached rulePlan (no re-analysis) and still delivers Warnings.
	second, err := session.Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range session.ruleEntries {
		if entry.plan != firstPlan {
			t.Fatal("expected second check to reuse the retained rulePlan without re-preparing")
		}
	}
	if len(second.Diagnostics) != 0 {
		t.Fatalf("expected zero diagnostics on second check, got %+v", second.Diagnostics)
	}
	assertClosureWarning(t, second.Warnings, "test.clean-with-warning", "reach")

	filesResult, err := session.RefreshAll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(filesResult.WorkspaceProblems) != 0 {
		t.Fatalf("warning must not appear in WorkspaceProblems: %+v", filesResult.WorkspaceProblems)
	}
	assertClosureWarning(t, filesResult.Warnings, "test.clean-with-warning", "reach")
}

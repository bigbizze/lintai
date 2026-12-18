package engine

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bigbizze/lintai/backend/typescript"
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/internal/testpack"
	"github.com/bigbizze/lintai/runtime"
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

func TestAnalyzeAllPairsClosures(t *testing.T) {
	catalog, declarations := typeScriptCatalogForTest(t)

	const reachDef = `
		Decl reach(A, B).
		reach(A, B) :- ts.calls(A, B).
		reach(A, C) :- ts.calls(A, B), reach(B, C).
	`

	cases := []struct {
		name           string
		program        string
		report         []string
		expectNonEmpty []string
		want           []string
	}{
		{
			name: "right-linear closure with one-sided target filter",
			program: reachDef + `
				Decl target(Fn).
				target(Fn) :- ts.fn(Fn, _, "bad").
				Decl violation(Fn).
				violation(Fn) :- reach(Fn, Target), target(Target).
			`,
			report: []string{"violation"},
			want:   []string{"reach"},
		},
		{
			name: "left-linear closure with one-sided root filter",
			program: `
				Decl call_reach(A, B).
				call_reach(A, B) :- ts.calls(A, B).
				call_reach(A, C) :- call_reach(A, B), ts.calls(B, C).
				Decl root(Fn).
				root(Fn) :- ts.fn(Fn, _, "entry").
				Decl violation(Fn, Callee).
				violation(Fn, Callee) :- root(Fn), call_reach(Fn, Callee).
			`,
			report: []string{"violation"},
			want:   []string{"call_reach"},
		},
		{
			name: "edge guard and prelude closure",
			program: `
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
			`,
			report: []string{"via_custom", "via_prelude"},
			want:   []string{"public_prop_contains", "ts.type_contains"},
		},
		{
			name: "wildcard in signature type-contains shape",
			program: `
				Decl violation(Fn).
				violation(Fn) :-
					ts.fn_signature(Fn, Sig),
					ts.signature_param(Sig, _, T),
					ts.type_contains(T, Inner),
					ts.type_named(Inner, _, "DbClient").
			`,
			report: []string{"violation"},
			want:   []string{"ts.type_contains"},
		},
		{
			name: "wildcard in call-reach ambient-use shape",
			program: `
				Decl violation(Fn).
				violation(Fn) :-
					ts.fn(Fn, File, _),
					lintai.glob(File, "src/shell/**"),
					ts.calls_reach(Fn, Callee),
					ts.site_owner(Site, Callee),
					ts.ambient_use(Site, _, /env).
			`,
			report: []string{"violation"},
			want:   []string{"ts.calls_reach"},
		},
		{
			name: "wildcard in closure argument and filter",
			program: `
				Decl violation(Fn).
				violation(Fn) :- ts.fn(Fn, _, "entry"), ts.calls_reach(Fn, _).
			`,
			report: []string{"violation"},
			want:   []string{"ts.calls_reach"},
		},
		{
			name: "double wildcard is not self reachability",
			program: reachDef + `
				Decl any_fn(Fn).
				any_fn(Fn) :- ts.fn(Fn, _, _), reach(_, _).
			`,
			report: []string{"any_fn"},
			want:   []string{"reach"},
		},
		{
			name: "wildcard in edge does not hide node filter",
			program: `
				Decl scoped_contains(T, Inner).
				scoped_contains(T, C) :- ts.type_named(T, _, "OnlyThis"), ts.type_arg(T, _, C).
				scoped_contains(T, D) :- ts.type_named(T, _, "OnlyThis"), ts.type_arg(T, _, C), scoped_contains(C, D).
				Decl violation(T).
				violation(T) :- scoped_contains(T, Inner), ts.type_kind(Inner, /any).
			`,
			report: []string{"violation"},
		},
		{
			name: "irreflexive all-pairs closure warns",
			program: `
				Decl strict_reach(A, B).
				strict_reach(A, B) :- ts.calls(A, B), A != B.
				strict_reach(A, C) :- ts.calls(A, B), strict_reach(B, C), A != C.
				Decl target(Fn).
				target(Fn) :- ts.fn(Fn, _, "bad").
				Decl violation(Fn).
				violation(Fn) :- strict_reach(Fn, T), target(T).
			`,
			report: []string{"violation"},
			want:   []string{"strict_reach"},
		},
		{
			name: "unary target propagation",
			program: `
				Decl reaches_any(T).
				reaches_any(T) :- ts.type_kind(T, /any).
				reaches_any(T) :- ts.type_child(T, C), reaches_any(C).
				Decl violation(Fn).
				violation(Fn) :- ts.fn_signature(Fn, Sig), ts.signature_param(Sig, _, T), reaches_any(T).
			`,
			report: []string{"violation"},
		},
		{
			name: "binary reason-carrying propagation",
			program: `
				Decl seed(T, Reason).
				seed(T, "any") :- ts.type_kind(T, /any).
				Decl reaches_reason(T, Reason).
				reaches_reason(T, R) :- seed(T, R).
				reaches_reason(T, R) :- ts.type_child(T, C), reaches_reason(C, R).
				Decl violation(Fn, Reason).
				violation(Fn, R) :- ts.fn_signature(Fn, Sig), ts.signature_param(Sig, _, T), reaches_reason(T, R).
			`,
			report: []string{"violation"},
		},
		{
			name: "root-seeded recursion",
			program: `
				Decl entry(Fn).
				entry(Fn) :- ts.fn(Fn, _, "f").
				Decl from_entry(Root, Callee).
				from_entry(R, B) :- entry(R), ts.calls(R, B).
				from_entry(R, C) :- from_entry(R, B), ts.calls(B, C).
				Decl violation(Fn).
				violation(Fn) :- from_entry(Fn, _).
			`,
			report: []string{"violation"},
		},
		{
			name: "cycle check alongside one-sided use",
			program: reachDef + `
				Decl target(Fn).
				target(Fn) :- ts.fn(Fn, _, "b").
				Decl one_sided(Fn).
				one_sided(Fn) :- reach(Fn, T), target(T).
				Decl cycle(A, B).
				cycle(A, B) :- reach(A, B), reach(B, A), A != B.
			`,
			report: []string{"one_sided", "cycle"},
		},
		{
			name: "self reachability",
			program: reachDef + `
				Decl self_cycle(Fn).
				self_cycle(Fn) :- reach(Fn, Fn).
			`,
			report: []string{"self_cycle"},
		},
		{
			name: "self reachability via equality",
			program: reachDef + `
				Decl self_cycle(A).
				self_cycle(A) :- reach(A, B), A = B.
			`,
			report: []string{"self_cycle"},
		},
		{
			name: "exports both unrestricted ends",
			program: reachDef + `
				Decl pair(A, B).
				pair(A, B) :- reach(A, B).
			`,
			report: []string{"pair"},
		},
		{
			name: "ends coupled by another relation",
			program: reachDef + `
				Decl same_file_reach(A).
				same_file_reach(A) :- reach(A, B), ts.fn(A, File, _), ts.fn(B, File, _).
			`,
			report: []string{"same_file_reach"},
		},
		{
			name:    "closure directly reported",
			program: reachDef,
			report:  []string{"reach"},
		},
		{
			name: "closure in expectNonEmpty",
			program: reachDef + `
				Decl target(Fn).
				target(Fn) :- ts.fn(Fn, _, "b").
				Decl violation(Fn).
				violation(Fn) :- reach(Fn, T), target(T).
			`,
			report:         []string{"violation"},
			expectNonEmpty: []string{"reach"},
		},
		{
			name: "negation over two variables",
			program: reachDef + `
				Decl missing(A, B).
				missing(A, B) :- ts.fn(A, _, _), ts.fn(B, _, _), !reach(A, B).
			`,
			report: []string{"missing"},
		},
		{
			name: "negated use with ApplyFn via Eq",
			program: reachDef + `
				Decl missing(A, B).
				missing(A, B) :- ts.module(A), ts.module(B), T = fn:string:concat(B, ""), !reach(A, T).
			`,
			report: []string{"missing"},
		},
		{
			name: "negated use with direct ApplyFn",
			program: reachDef + `
				Decl missing(A, B).
				missing(A, B) :- ts.module(A), ts.module(B), !reach(A, fn:string:concat(B, "")).
			`,
			report: []string{"missing"},
		},
		{
			name: "negated use with constant via Eq",
			program: reachDef + `
				Decl missing(A).
				missing(A) :- ts.module(A), T = "root", !reach(A, T).
			`,
			report: []string{"missing"},
			want:   []string{"reach"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, perr := prepareProgram(
				catalog,
				declarations,
				[]string{"ts"},
				runtime.ProgramOutput{Text: tc.program},
				tc.report,
				nil,
				tc.expectNonEmpty,
				nil,
			)
			if perr != nil {
				t.Fatalf("prepareProgram failed in phase %s: %v", perr.phase, perr)
			}
			if !slices.Equal(plan.allPairsClosures, tc.want) {
				t.Fatalf("allPairsClosures = %v, want %v", plan.allPairsClosures, tc.want)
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
	writeTestFile(t, root, "src/app.ts", "export function clean() {}\n")
	rulePath := writeTestFile(t, t.TempDir(), "rule.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("test.clean-with-warning").version(1).program(dl`+"`"+`
	Decl reach(A, B).
	reach(A, B) :- ts.calls(A, B).
	reach(A, C) :- ts.calls(A, B), reach(B, C).

	Decl target(Fn).
	target(Fn) :- ts.fn(Fn, _, "bad").

	Decl violation(Fn).
	violation(Fn) :- reach(Fn, T), target(T).
`+"`"+`).report("violation").message(() => "reaches bad");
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

	writeTestFile(t, root, "src/app.ts", `export function bad() {}
export function helper() { bad(); }
export function entry() { helper(); }
`)
	violating, err := session.Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range session.ruleEntries {
		if entry.plan != firstPlan {
			t.Fatal("expected check after source edit to reuse the retained rulePlan")
		}
	}
	assertClosureWarning(t, violating.Warnings, "test.clean-with-warning", "reach")
	for _, item := range violating.Diagnostics {
		if item.DiagnosticKind != diagnostics.KindArchitectureViolation {
			t.Fatalf("closure warning must never produce a non-violation diagnostic: %+v", item)
		}
	}
	if len(violating.Diagnostics) != 2 {
		t.Fatalf("expected 2 violations (entry and helper), got %+v", violating.Diagnostics)
	}
}

func TestClosureWarningIndependentOfSharing(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}

	const tsSource = `export function bad() {}
export function otherBad() {}
export function helper() { bad(); }
export function entry() { helper(); otherBad(); }
`

	const ruleOneSource = `import { dl, rule } from "@lintai/sdk";
export default rule("test.calls-reach-one").version(1).program(dl` + "`" + `
	Decl target(Fn).
	target(Fn) :- ts.fn(Fn, _, "bad").

	Decl violation(Fn).
	violation(Fn) :- ts.calls_reach(Fn, Target), target(Target).
` + "`" + `).report("violation").message(() => "reaches bad");
`

	const ruleTwoSource = `import { dl, rule } from "@lintai/sdk";
export default rule("test.calls-reach-two").version(1).program(dl` + "`" + `
	Decl target(Fn).
	target(Fn) :- ts.fn(Fn, _, "otherBad").

	Decl violation(Fn).
	violation(Fn) :- ts.calls_reach(Fn, Target), target(Target).
` + "`" + `).report("violation").message(() => "reaches otherBad");
`

	ruleDir := t.TempDir()
	ruleOnePath := writeTestFile(t, ruleDir, "one.ts", ruleOneSource)
	ruleTwoPath := writeTestFile(t, ruleDir, "two.ts", ruleTwoSource)

	singleWorkspace := t.TempDir()
	writeTestFile(t, singleWorkspace, "src/app.ts", tsSource)
	singleSession := openTestSession(t, Config{
		WorkspaceRoot: testpack.Build(t, repoRoot, singleWorkspace, ruleOnePath),
	}, typescript.New(typescript.Options{Files: typescript.FileScopeWalk}))

	var singleReport *TimingReport
	singleResult, err := singleSession.Check(WithTimingSink(t.Context(), func(r TimingReport) {
		singleReport = &r
	}))
	if err != nil {
		t.Fatal(err)
	}
	if singleReport == nil {
		t.Fatal("expected timing report for single-rule session")
	}
	if len(singleReport.Shared) != 0 {
		t.Fatalf("expected no shared entries for single rule, got %+v", singleReport.Shared)
	}
	if len(singleResult.Warnings) != 1 {
		t.Fatalf("expected 1 warning in single-rule session, got %v", singleResult.Warnings)
	}
	assertClosureWarning(t, singleResult.Warnings, "test.calls-reach-one", "ts.calls_reach")

	sharedWorkspace := t.TempDir()
	writeTestFile(t, sharedWorkspace, "src/app.ts", tsSource)
	sharedSession := openTestSession(t, Config{
		WorkspaceRoot: testpack.Build(t, repoRoot, sharedWorkspace, ruleOnePath, ruleTwoPath),
	}, typescript.New(typescript.Options{Files: typescript.FileScopeWalk}))

	var sharedReport *TimingReport
	sharedResult, err := sharedSession.Check(WithTimingSink(t.Context(), func(r TimingReport) {
		sharedReport = &r
	}))
	if err != nil {
		t.Fatal(err)
	}
	if sharedReport == nil {
		t.Fatal("expected timing report for two-rule session")
	}
	foundShared := false
	wantConsumers := []string{"test.calls-reach-one", "test.calls-reach-two"}
	for _, entry := range sharedReport.Shared {
		if entry.ID == "ts.calls_reach/2" {
			foundShared = true
			if entry.Rows == 0 {
				t.Fatalf("expected non-zero shared rows for ts.calls_reach/2, got %+v", entry)
			}
			if !slices.Equal(entry.Consumers, wantConsumers) {
				t.Fatalf("shared ts.calls_reach/2 consumers = %v, want %v", entry.Consumers, wantConsumers)
			}
		}
	}
	if !foundShared {
		t.Fatalf("expected shared timing entry for ts.calls_reach/2, got %+v", sharedReport.Shared)
	}

	if len(sharedResult.Warnings) != 2 {
		t.Fatalf("expected 2 warnings in two-rule session, got %v", sharedResult.Warnings)
	}
	assertClosureWarning(t, sharedResult.Warnings, "test.calls-reach-one", "ts.calls_reach")
	assertClosureWarning(t, sharedResult.Warnings, "test.calls-reach-two", "ts.calls_reach")

	var firstRuleWarningInShared string
	for _, warning := range sharedResult.Warnings {
		if strings.Contains(warning, "test.calls-reach-one") {
			firstRuleWarningInShared = warning
			break
		}
	}
	if firstRuleWarningInShared != singleResult.Warnings[0] {
		t.Fatalf("warning for test.calls-reach-one changed under sharing:\nshared: %q\nsingle: %q", firstRuleWarningInShared, singleResult.Warnings[0])
	}
}

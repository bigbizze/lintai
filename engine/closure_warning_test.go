package engine

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bigbizze/lintai/backend/typescript"
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/internal/testpack"
	"github.com/bigbizze/lintai/runtime"
)

func runClosureRules(t *testing.T, tsSource string, ruleSources ...string) (Result, TimingReport) {
	t.Helper()
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeTestFile(t, root, "src/app.ts", tsSource)
	ruleDir := t.TempDir()
	rulePaths := make([]string, len(ruleSources))
	for i, src := range ruleSources {
		rulePaths[i] = writeTestFile(t, ruleDir, fmt.Sprintf("rule%d.ts", i), src)
	}
	session := openTestSession(t, Config{
		WorkspaceRoot: testpack.Build(t, repoRoot, root, rulePaths...),
	}, typescript.New(typescript.Options{Files: typescript.FileScopeWalk}))
	var report *TimingReport
	result, err := session.Check(WithTimingSink(t.Context(), func(r TimingReport) {
		report = &r
	}))
	if err != nil {
		t.Fatal(err)
	}
	if report == nil {
		t.Fatal("expected timing report from session.Check")
	}
	return result, *report
}

func runClosureRule(t *testing.T, tsSource, ruleSource string) Result {
	t.Helper()
	result, _ := runClosureRules(t, tsSource, ruleSource)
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
	const tsSource = `export function bad() {}
export function otherBad() {}
export function helper() { bad(); }
export function entry() { helper(); otherBad(); }
`

	callsReachRule := func(id, target string) string {
		return fmt.Sprintf(`import { dl, rule } from "@lintai/sdk";
export default rule(%q).version(1).program(dl`+"`"+`
	Decl target(Fn).
	target(Fn) :- ts.fn(Fn, _, %q).

	Decl violation(Fn).
	violation(Fn) :- ts.calls_reach(Fn, Target), target(Target).
`+"`"+`).report("violation").message(() => "reaches %s");
`, id, target, target)
	}

	ruleOne := callsReachRule("test.calls-reach-one", "bad")
	ruleTwo := callsReachRule("test.calls-reach-two", "otherBad")

	singleResult, singleReport := runClosureRules(t, tsSource, ruleOne)
	if len(singleReport.Shared) != 0 {
		t.Fatalf("expected no shared entries for single rule, got %+v", singleReport.Shared)
	}
	if len(singleResult.Warnings) != 1 {
		t.Fatalf("expected 1 warning in single-rule session, got %v", singleResult.Warnings)
	}
	assertClosureWarning(t, singleResult.Warnings, "test.calls-reach-one", "ts.calls_reach")

	sharedResult, sharedReport := runClosureRules(t, tsSource, ruleOne, ruleTwo)
	idx := slices.IndexFunc(sharedReport.Shared, func(entry SharedTiming) bool {
		return entry.ID == "ts.calls_reach/2"
	})
	if idx < 0 {
		t.Fatalf("expected shared timing entry for ts.calls_reach/2, got %+v", sharedReport.Shared)
	}
	entry := sharedReport.Shared[idx]
	if entry.Rows == 0 {
		t.Fatalf("expected non-zero shared rows for ts.calls_reach/2, got %+v", entry)
	}
	wantConsumers := []string{"test.calls-reach-one", "test.calls-reach-two"}
	if !slices.Equal(entry.Consumers, wantConsumers) {
		t.Fatalf("shared ts.calls_reach/2 consumers = %v, want %v", entry.Consumers, wantConsumers)
	}

	if len(sharedResult.Warnings) != 2 {
		t.Fatalf("expected 2 warnings in two-rule session, got %v", sharedResult.Warnings)
	}
	assertClosureWarning(t, sharedResult.Warnings, "test.calls-reach-two", "ts.calls_reach")
	if !slices.Contains(sharedResult.Warnings, singleResult.Warnings[0]) {
		t.Fatalf("warning for test.calls-reach-one changed under sharing:\nshared: %v\nsingle: %q", sharedResult.Warnings, singleResult.Warnings[0])
	}
}

func collectViolationMessages(t *testing.T, result Result) []string {
	t.Helper()
	got := make([]string, 0, len(result.Diagnostics))
	for _, item := range result.Diagnostics {
		if item.DiagnosticKind != diagnostics.KindArchitectureViolation {
			t.Fatalf("unexpected non-violation diagnostic: %+v", item)
		}
		got = append(got, item.Message)
	}
	slices.Sort(got)
	return got
}

func TestClosureWarningSingleFunctionFixture(t *testing.T) {
	const oneFnSource = "export function only() {}\n"

	result := runClosureRule(t, oneFnSource, `import { dl, rule } from "@lintai/sdk";
export default rule("test.single-fn-warning").version(1).program(dl`+"`"+`
	Decl target(Fn).
	target(Fn) :- ts.fn(Fn, _, "only").

	Decl violation(Fn).
	violation(Fn) :- ts.calls_reach(Fn, Target), target(Target).
`+"`"+`).report("violation").message(() => "reaches only");
`)
	if len(result.Diagnostics) != 0 {
		t.Fatalf("expected zero diagnostics on 1-function fixture, got %+v", result.Diagnostics)
	}
	assertClosureWarning(t, result.Warnings, "test.single-fn-warning", "ts.calls_reach")
}

func TestClosureWarningReachesFromNoFalseWarning(t *testing.T) {
	const tsSource = `export function cycA() { cycB(); }
export function cycB() { cycA(); }
export function selfLoop() { selfLoop(); }
export function isolated() {}
export function leaf() {}
export function shared() { leaf(); }
export function rootOne() { shared(); }
export function rootTwo() { shared(); }
`

	t.Run("keepRoot true strict 1+ step with one-sided use emits no warning", func(t *testing.T) {
		result := runClosureRule(t, tsSource, `import { dl, reachesFrom, rule } from "@lintai/sdk";
export default rule("test.reaches-from-keep-root-strict").version(1).program(dl`+"`"+`
	Decl entry(Fn).
	entry(Fn) :- ts.fn(Fn, _, "rootOne").
	entry(Fn) :- ts.fn(Fn, _, "isolated").
	${reachesFrom({ root: "entry", edge: "ts.calls", out: "from_entry" })}
	Decl violation(Fn).
	violation(Fn) :- from_entry(Fn, Callee), ts.fn(Callee, _, "leaf").
`+"`"+`).report("violation").message(() => "reaches leaf");
`)
		if len(result.Warnings) != 0 {
			t.Fatalf("reachesFrom with keepRoot: true must not emit a closure warning, got %v", result.Warnings)
		}
		if len(result.Diagnostics) != 1 {
			t.Fatalf("expected 1 violation for rootOne, got %+v", result.Diagnostics)
		}
	})

	t.Run("keepRoot true includeRoot true with one-sided projection emits no warning", func(t *testing.T) {
		result := runClosureRule(t, tsSource, `import { dl, reachesFrom, rule } from "@lintai/sdk";
export default rule("test.reaches-from-keep-root-inclusive").version(1).program(dl`+"`"+`
	Decl entry(Fn).
	entry(Fn) :- ts.fn(Fn, _, "isolated").
	entry(Fn) :- ts.fn(Fn, _, "rootOne").
	${reachesFrom({ root: "entry", edge: "ts.calls", out: "from_entry", includeRoot: true, keepRoot: true })}
	Decl violation(Fn, Name).
	violation(Fn, Name) :- from_entry(_, Fn), ts.fn(Fn, _, Name).
`+"`"+`).report("violation").message((row) => String(row.Name));
`)
		if len(result.Warnings) != 0 {
			t.Fatalf("reachesFrom with keepRoot: true, includeRoot: true must not emit a closure warning, got %v", result.Warnings)
		}
		got := collectViolationMessages(t, result)
		want := []string{"isolated", "leaf", "rootOne", "shared"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("keepRoot true strict 1+ step covers cycles, self-loops, isolated, and multiple roots", func(t *testing.T) {
		result := runClosureRule(t, tsSource, `import { dl, reachesFrom, rule } from "@lintai/sdk";
export default rule("test.reaches-from-graph").version(1).program(dl`+"`"+`
	Decl entry(Fn).
	entry(Fn) :- ts.fn(Fn, _, "cycA").
	entry(Fn) :- ts.fn(Fn, _, "selfLoop").
	entry(Fn) :- ts.fn(Fn, _, "isolated").
	entry(Fn) :- ts.fn(Fn, _, "rootOne").
	entry(Fn) :- ts.fn(Fn, _, "rootTwo").
	${reachesFrom({ root: "entry", edge: "ts.calls", out: "from_entry" })}
	Decl violation(Fn, RootName, NodeName).
	violation(R, RootName, NodeName) :-
		from_entry(R, N),
		ts.fn(R, _, RootName),
		ts.fn(N, _, NodeName).
`+"`"+`).report("violation").message((row) => `+"`${row.RootName}->${row.NodeName}`"+`);
`)
		if len(result.Warnings) != 0 {
			t.Fatalf("expected no warnings, got %v", result.Warnings)
		}
		got := collectViolationMessages(t, result)
		want := []string{
			"cycA->cycA",
			"cycA->cycB",
			"rootOne->leaf",
			"rootOne->shared",
			"rootTwo->leaf",
			"rootTwo->shared",
			"selfLoop->selfLoop",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("keepRoot false with carry preserves strict 1+ step cycle reachability", func(t *testing.T) {
		result := runClosureRule(t, tsSource, `import { dl, reachesFrom, rule } from "@lintai/sdk";
export default rule("test.reaches-from-drop-root-carry").version(1).program(dl`+"`"+`
	Decl entry(Fn, Tag).
	entry(Fn, "cyc") :- ts.fn(Fn, _, "cycA").
	entry(Fn, "self") :- ts.fn(Fn, _, "selfLoop").
	entry(Fn, "iso") :- ts.fn(Fn, _, "isolated").
	entry(Fn, "r1") :- ts.fn(Fn, _, "rootOne").
	entry(Fn, "r2") :- ts.fn(Fn, _, "rootTwo").
	${reachesFrom({ root: "entry", edge: "ts.calls", out: "reachable", keepRoot: false, carry: ["Tag"] })}
	Decl violation(Fn, Name, Tag).
	violation(N, Name, Tag) :- reachable(N, Tag), ts.fn(N, _, Name).
`+"`"+`).report("violation").message((row) => `+"`${row.Tag}:${row.Name}`"+`);
`)
		if len(result.Warnings) != 0 {
			t.Fatalf("expected no warnings, got %v", result.Warnings)
		}
		got := collectViolationMessages(t, result)
		want := []string{
			"cyc:cycA",
			"cyc:cycB",
			"r1:leaf",
			"r1:shared",
			"r2:leaf",
			"r2:shared",
			"self:selfLoop",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
}

func TestClosureWarningReachesTargetAndTypeReaches(t *testing.T) {
	const callGraphSource = `export function cycA() { cycB(); }
export function cycB() { cycA(); }
export function selfLoop() { selfLoop(); }
export function isolated() {}
export function leaf() {}
export function shared() { leaf(); }
export function rootOne() { shared(); }
export function rootTwo() { shared(); }
`

	t.Run("reachesTarget strict 1+ step covers cycles, self-loops, isolated seeds, and chains", func(t *testing.T) {
		result := runClosureRule(t, callGraphSource, `import { dl, reachesTarget, rule } from "@lintai/sdk";
export default rule("test.reaches-target-strict").version(1).program(dl`+"`"+`
	Decl seed(Fn).
	seed(Fn) :- ts.fn(Fn, _, "cycA").
	seed(Fn) :- ts.fn(Fn, _, "selfLoop").
	seed(Fn) :- ts.fn(Fn, _, "isolated").
	seed(Fn) :- ts.fn(Fn, _, "leaf").
	${reachesTarget({ seed: "seed", edge: "ts.calls", out: "calls_seed", includeSeed: false })}
	Decl violation(Fn, Name).
	violation(Fn, Name) :- calls_seed(Fn), ts.fn(Fn, _, Name).
`+"`"+`).report("violation").message((row) => String(row.Name));
`)
		if len(result.Warnings) != 0 {
			t.Fatalf("expected no warnings, got %v", result.Warnings)
		}
		got := collectViolationMessages(t, result)
		want := []string{"cycA", "cycB", "rootOne", "rootTwo", "selfLoop", "shared"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("reachesTarget inclusive with carry and isolated seed", func(t *testing.T) {
		result := runClosureRule(t, callGraphSource, `import { dl, reachesTarget, rule } from "@lintai/sdk";
export default rule("test.reaches-target-inclusive-carry").version(1).program(dl`+"`"+`
	Decl seed(Fn, Reason).
	seed(Fn, "iso") :- ts.fn(Fn, _, "isolated").
	seed(Fn, "leaf") :- ts.fn(Fn, _, "leaf").
	${reachesTarget({ seed: "seed", edge: "ts.calls", out: "reaches_seed", carry: ["Reason"] })}
	Decl violation(Fn, Name, Reason).
	violation(Fn, Name, R) :- reaches_seed(Fn, R), ts.fn(Fn, _, Name).
`+"`"+`).report("violation").message((row) => `+"`${row.Name}:${row.Reason}`"+`);
`)
		if len(result.Warnings) != 0 {
			t.Fatalf("expected no warnings, got %v", result.Warnings)
		}
		got := collectViolationMessages(t, result)
		want := []string{"isolated:iso", "leaf:leaf", "rootOne:leaf", "rootTwo:leaf", "shared:leaf"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("reachesTarget accepts qualified ts.type_child edge", func(t *testing.T) {
		result := runClosureRule(t, `export interface Inner { leak: any; }
export interface Outer { inner: Inner; }
export interface Clean { ok: string; }
export function dirtyFn(x: Outer) { return x; }
export function cleanFn(x: Clean) { return x; }
`, `import { dl, reachesTarget, rule } from "@lintai/sdk";
export default rule("test.reaches-target-type-child").version(1).program(dl`+"`"+`
	Decl is_any(Type).
	is_any(T) :- ts.type_kind(T, /any).
	${reachesTarget({ seed: "is_any", edge: "ts.type_child", out: "reaches_any" })}
	Decl violation(Fn, Name).
	violation(Fn, Name) :-
		ts.fn(Fn, _, Name),
		ts.fn_signature(Fn, Sig),
		ts.signature_param(Sig, _, T),
		reaches_any(T).
`+"`"+`).report("violation").message((row) => String(row.Name));
`)
		if len(result.Warnings) != 0 {
			t.Fatalf("expected no warnings, got %v", result.Warnings)
		}
		got := collectViolationMessages(t, result)
		want := []string{"dirtyFn"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("typeReaches public vs hidden properties keeps dual-path public children visible", func(t *testing.T) {
		const visibilitySource = `export class PrivateOnly {
	private secret: any;
	public ok: string = "";
}
export class ProtectedOnly {
	protected internal: any;
	public ok: string = "";
}
export class HiddenAndPublicProp {
	private secret: any;
	public exposed: any;
}
export class HiddenAndTypeArg<T> {
	private secret: T;
	constructor(x: T) { this.secret = x; }
}
export function privateOnlyFn(x: PrivateOnly) { return x; }
export function protectedOnlyFn(x: ProtectedOnly) { return x; }
export function hiddenAndPublicPropFn(x: HiddenAndPublicProp) { return x; }
export function hiddenAndTypeArgFn(x: HiddenAndTypeArg<any>) { return x; }
`
		publicResult := runClosureRule(t, visibilitySource, `import { dl, rule } from "@lintai/sdk";
import { typeReaches } from "@lintai/sdk/ts";
export default rule("test.type-reaches-dual-path-public").version(1).program(dl`+"`"+`
	Decl is_any(Type).
	is_any(T) :- ts.type_kind(T, /any).
	${typeReaches({ seed: "is_any", out: "reaches_any" })}
	Decl violation(Fn, Name).
	violation(Fn, Name) :-
		ts.fn(Fn, _, Name),
		ts.fn_signature(Fn, Sig),
		ts.signature_param(Sig, _, T),
		reaches_any(T).
`+"`"+`).report("violation").message((row) => String(row.Name));
`)
		if len(publicResult.Warnings) != 0 {
			t.Fatalf("expected no warnings, got %v", publicResult.Warnings)
		}
		gotPublic := collectViolationMessages(t, publicResult)
		wantPublic := []string{"hiddenAndPublicPropFn", "hiddenAndTypeArgFn"}
		if !slices.Equal(gotPublic, wantPublic) {
			t.Fatalf("public mode got %v, want %v", gotPublic, wantPublic)
		}

		allResult := runClosureRule(t, visibilitySource, `import { dl, rule } from "@lintai/sdk";
import { typeReaches } from "@lintai/sdk/ts";
export default rule("test.type-reaches-dual-path-all").version(1).program(dl`+"`"+`
	Decl is_any(Type).
	is_any(T) :- ts.type_kind(T, /any).
	${typeReaches({ seed: "is_any", out: "reaches_any", properties: "all" })}
	Decl violation(Fn, Name).
	violation(Fn, Name) :-
		ts.fn(Fn, _, Name),
		ts.fn_signature(Fn, Sig),
		ts.signature_param(Sig, _, T),
		reaches_any(T).
`+"`"+`).report("violation").message((row) => String(row.Name));
`)
		if len(allResult.Warnings) != 0 {
			t.Fatalf("expected no warnings, got %v", allResult.Warnings)
		}
		gotAll := collectViolationMessages(t, allResult)
		wantAll := []string{"hiddenAndPublicPropFn", "hiddenAndTypeArgFn", "privateOnlyFn", "protectedOnlyFn"}
		if !slices.Equal(gotAll, wantAll) {
			t.Fatalf("all mode got %v, want %v", gotAll, wantAll)
		}
	})
}

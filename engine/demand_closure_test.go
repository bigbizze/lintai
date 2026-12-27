package engine

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"codeberg.org/TauCeti/mangle-go/ast"
	"github.com/bigbizze/lintai/backend/typescript"
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/internal/testpack"
	"github.com/bigbizze/lintai/runtime"
)

func TestDemandClosureEligibility(t *testing.T) {
	catalog, declarations := typeScriptCatalogForTest(t)
	graph := buildCatalogGraph(catalog, declarations)

	const rightRecReach = `
		Decl reach(A, B).
		reach(A, B) :- ts.calls(A, B).
		reach(A, C) :- ts.calls(A, B), reach(B, C).
	`
	const leftRecReach = `
		Decl reach(A, B).
		reach(A, B) :- ts.calls(A, B).
		reach(A, C) :- reach(A, B), ts.calls(B, C).
	`

	cases := []struct {
		name           string
		program        string
		report         []string
		expectNonEmpty []string
		wantRewritten  []string
	}{
		{
			name: "forward left-recursive closure",
			program: leftRecReach + `
				Decl root(Fn).
				root(Fn) :- ts.fn(Fn, _, "entry").
				Decl violation(Fn, Callee).
				violation(Fn, Callee) :- root(Fn), reach(Fn, Callee).
			`,
			report:        []string{"violation"},
			wantRewritten: []string{"reach"},
		},
		{
			name: "forward right-recursive closure flips direction",
			program: rightRecReach + `
				Decl root(Fn).
				root(Fn) :- ts.fn(Fn, _, "entry").
				Decl violation(Fn, Callee).
				violation(Fn, Callee) :- root(Fn), reach(Fn, Callee).
			`,
			report:        []string{"violation"},
			wantRewritten: []string{"reach"},
		},
		{
			name: "backward right-recursive closure",
			program: rightRecReach + `
				Decl sink(Fn).
				sink(Fn) :- ts.fn(Fn, _, "bad").
				Decl violation(Fn).
				violation(Fn) :- reach(Fn, T), sink(T).
			`,
			report:        []string{"violation"},
			wantRewritten: []string{"reach"},
		},
		{
			name: "backward left-recursive closure flips direction",
			program: leftRecReach + `
				Decl sink(Fn).
				sink(Fn) :- ts.fn(Fn, _, "bad").
				Decl violation(Fn).
				violation(Fn) :- reach(Fn, T), sink(T).
			`,
			report:        []string{"violation"},
			wantRewritten: []string{"reach"},
		},
		{
			name: "negated use with both sides bound",
			program: rightRecReach + `
				Decl root(Fn).
				root(Fn) :- ts.fn(Fn, _, "entry").
				Decl target(Fn).
				target(Fn) :- ts.fn(Fn, _, "bad").
				Decl violation(Fn, T).
				violation(Fn, T) :- root(Fn), target(T), !reach(Fn, T).
			`,
			report:        []string{"violation"},
			wantRewritten: []string{"reach"},
		},
		{
			name: "negated use with constant via Eq",
			program: rightRecReach + `
				Decl violation(A).
				violation(A) :- ts.module(A), T = "root", !reach(A, T).
			`,
			report:        []string{"violation"},
			wantRewritten: []string{"reach"},
		},
		{
			name: "guarded edge closure",
			program: `
				Decl hidden_prop(T, N).
				hidden_prop(T, N) :- ts.type_prop_visibility(T, N, _).
				Decl public_prop_contains(T, Inner).
				public_prop_contains(T, C) :- ts.type_prop(T, N, C), !hidden_prop(T, N).
				public_prop_contains(T, D) :- ts.type_prop(T, N, C), !hidden_prop(T, N), public_prop_contains(C, D).
				Decl sig_type(Fn, T).
				sig_type(Fn, T) :- ts.fn_signature(Fn, Sig), ts.signature_param(Sig, _, T).
				Decl violation(Fn).
				violation(Fn) :- sig_type(Fn, T), public_prop_contains(T, Inner), ts.type_kind(Inner, /any).
			`,
			report:        []string{"violation"},
			wantRewritten: []string{"public_prop_contains"},
		},
		{
			name: "multi-edge union closure",
			program: `
				Decl edge_a(A, B).
				edge_a(A, B) :- ts.calls(A, B).
				Decl edge_b(A, B).
				edge_b(A, B) :- ts.calls(B, A).
				Decl reach(A, B).
				reach(A, B) :- edge_a(A, B).
				reach(A, B) :- edge_b(A, B).
				reach(A, C) :- edge_a(A, B), reach(B, C).
				reach(A, C) :- edge_b(A, B), reach(B, C).
				Decl root(Fn).
				root(Fn) :- ts.fn(Fn, _, "entry").
				Decl violation(Fn, Other).
				violation(Fn, Other) :- root(Fn), reach(Fn, Other).
			`,
			report:        []string{"violation"},
			wantRewritten: []string{"reach"},
		},
		{
			name: "rule-local rewritten alongside shared catalog closure",
			program: rightRecReach + `
				Decl root(Fn).
				root(Fn) :- ts.fn(Fn, _, "entry").
				Decl via_local(Fn, Callee).
				via_local(Fn, Callee) :- root(Fn), reach(Fn, Callee).
				Decl via_catalog(Fn, Callee).
				via_catalog(Fn, Callee) :- root(Fn), ts.calls_reach(Fn, Callee).
			`,
			report:        []string{"via_local", "via_catalog"},
			wantRewritten: []string{"reach"},
		},
		{
			name: "ineligible: shared catalog closure ts.calls_reach",
			program: `
				Decl target(Fn).
				target(Fn) :- ts.fn(Fn, _, "bad").
				Decl violation(Fn).
				violation(Fn) :- ts.calls_reach(Fn, T), target(T).
			`,
			report: []string{"violation"},
		},
		{
			name: "ineligible: shared catalog closure ts.type_contains",
			program: `
				Decl violation(Fn).
				violation(Fn) :-
					ts.fn_signature(Fn, Sig),
					ts.signature_param(Sig, _, T),
					ts.type_contains(T, Inner),
					ts.type_kind(Inner, /any).
			`,
			report: []string{"violation"},
		},
		{
			name: "ineligible: two-sided conflicting uses",
			program: rightRecReach + `
				Decl root(Fn).
				root(Fn) :- ts.fn(Fn, _, "entry").
				Decl sink(Fn).
				sink(Fn) :- ts.fn(Fn, _, "bad").
				Decl fwd(Fn, Callee).
				fwd(Fn, Callee) :- root(Fn), reach(Fn, Callee).
				Decl bwd(Fn, T).
				bwd(Fn, T) :- reach(Fn, T), sink(T).
			`,
			report: []string{"fwd", "bwd"},
		},
		{
			name: "ineligible: unrestricted use",
			program: rightRecReach + `
				Decl pair(A, B).
				pair(A, B) :- reach(A, B).
			`,
			report: []string{"pair"},
		},
		{
			name: "ineligible: double wildcard use",
			program: rightRecReach + `
				Decl violation(Fn).
				violation(Fn) :- ts.fn(Fn, _, _), reach(_, _).
			`,
			report: []string{"violation"},
		},
		{
			name: "ineligible: unbound self reachability",
			program: rightRecReach + `
				Decl self_cycle(Fn).
				self_cycle(Fn) :- reach(Fn, Fn).
			`,
			report: []string{"self_cycle"},
		},
		{
			name:    "ineligible: directly reported",
			program: rightRecReach,
			report:  []string{"reach"},
		},
		{
			name: "ineligible: in expectNonEmpty",
			program: rightRecReach + `
				Decl root(Fn).
				root(Fn) :- ts.fn(Fn, _, "entry").
				Decl violation(Fn).
				violation(Fn) :- root(Fn), reach(Fn, _).
			`,
			report:         []string{"violation"},
			expectNonEmpty: []string{"reach"},
		},
		{
			name: "ineligible: has InitialFacts",
			program: rightRecReach + `
				reach("a", "b").
				Decl root(Fn).
				root(Fn) :- ts.fn(Fn, _, "entry").
				Decl violation(Fn).
				violation(Fn) :- root(Fn), reach(Fn, _).
			`,
			report: []string{"violation"},
		},
		{
			name: "ineligible: pair inequality A != B",
			program: `
				Decl strict_reach(A, B).
				strict_reach(A, B) :- ts.calls(A, B), A != B.
				strict_reach(A, C) :- ts.calls(A, B), strict_reach(B, C), A != C.
				Decl root(Fn).
				root(Fn) :- ts.fn(Fn, _, "entry").
				Decl violation(Fn).
				violation(Fn) :- root(Fn), strict_reach(Fn, _).
			`,
			report: []string{"violation"},
		},
		{
			name: "ineligible: binding premise depends directly on closure",
			program: rightRecReach + `
				Decl mid(X).
				mid(X) :- reach(_, X).
				Decl violation(X, Y).
				violation(X, Y) :- mid(X), reach(X, Y).
			`,
			report: []string{"violation"},
		},
		{
			name: "ineligible: binding premise depends transitively on closure",
			program: rightRecReach + `
				Decl step1(X).
				step1(X) :- reach(_, X).
				Decl step2(X).
				step2(X) :- step1(X).
				Decl violation(X, Y).
				violation(X, Y) :- step2(X), reach(X, Y).
			`,
			report: []string{"violation"},
		},
		{
			name: "ineligible: clause uses closure twice",
			program: rightRecReach + `
				Decl root(Fn).
				root(Fn) :- ts.fn(Fn, _, "entry").
				Decl cycle(A, B).
				cycle(A, B) :- root(A), reach(A, B), reach(B, A).
			`,
			report: []string{"cycle"},
		},
		{
			name: "ineligible: clause with Transform",
			program: rightRecReach + `
				Decl root(Fn).
				root(Fn) :- ts.fn(Fn, _, "entry").
				Decl counts(Fn, N).
				counts(Fn, N) :- root(Fn), reach(Fn, Callee) |> do fn:group_by(Fn), let N = fn:count().
			`,
			report: []string{"counts"},
		},
		{
			name: "ineligible: non-alpha-equivalent edge-local variables",
			program: `
				Decl p(A, N, B).
				p(A, N, B) :- ts.type_prop(A, N, B).
				Decl q(A, N).
				q(A, N) :- ts.type_prop_visibility(A, N, _).
				Decl bad_reach(A, B).
				bad_reach(A, B) :- p(A, N, B), q(A, N).
				bad_reach(A, C) :- p(A, N1, B), q(A, N2), bad_reach(B, C).
				Decl root(T).
				root(T) :- ts.type_kind(T, /object).
				Decl violation(T, Inner).
				violation(T, Inner) :- root(T), bad_reach(T, Inner).
			`,
			report: []string{"violation"},
		},
		{
			name: "ineligible: mixed-direction multi-edge closure",
			program: `
				Decl e1(A, B).
				e1(A, B) :- ts.calls(A, B).
				Decl e2(A, B).
				e2(A, B) :- ts.calls(B, A).
				Decl reach(A, B).
				reach(A, B) :- e1(A, B).
				reach(A, B) :- e2(A, B).
				reach(A, C) :- reach(A, B), e1(B, C).
				reach(A, C) :- e2(A, B), reach(B, C).
				Decl root(Fn).
				root(Fn) :- ts.fn(Fn, _, "entry").
				Decl violation(Fn, Other).
				violation(Fn, Other) :- root(Fn), reach(Fn, Other).
			`,
			report: []string{"violation"},
		},
		{
			name: "ineligible: already root-seeded recursion",
			program: `
				Decl entry(Fn).
				entry(Fn) :- ts.fn(Fn, _, "entry").
				Decl from_entry(Root, Callee).
				from_entry(R, B) :- entry(R), ts.calls(R, B).
				from_entry(R, C) :- from_entry(R, B), ts.calls(B, C).
				Decl violation(Fn).
				violation(Fn) :- from_entry(Fn, _).
			`,
			report: []string{"violation"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, perr := prepareProgram(
				catalog,
				declarations,
				graph,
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
			var got []string
			if plan.demand != nil {
				got = plan.demand.rewritten
			}
			if !slices.Equal(got, tc.wantRewritten) {
				t.Fatalf("demand.rewritten = %v, want %v", got, tc.wantRewritten)
			}
		})
	}
}

func TestMintDemandSeedPredicateAvoidsCollisions(t *testing.T) {
	used := map[string]struct{}{
		"__demand_seed_reach":   {},
		"__demand_seed_reach_2": {},
	}
	got := mintDemandSeedPredicate(ast.PredicateSym{Symbol: "reach", Arity: 2}, used)
	if got.Symbol != "__demand_seed_reach_3" || got.Arity != 1 {
		t.Fatalf("minted = %v, want __demand_seed_reach_3/1", got)
	}
	gotSanitized := mintDemandSeedPredicate(ast.PredicateSym{Symbol: "a.b-c", Arity: 2}, used)
	if gotSanitized.Symbol != "__demand_seed_a_b_c" || gotSanitized.Arity != 1 {
		t.Fatalf("sanitized minted = %v, want __demand_seed_a_b_c/1", gotSanitized)
	}
}

func TestDemandClosureRewrittenDirectionShape(t *testing.T) {
	catalog, declarations := typeScriptCatalogForTest(t)
	graph := buildCatalogGraph(catalog, declarations)

	t.Run("forward flips right-recursive to left-recursive", func(t *testing.T) {
		program := `
			Decl reach(A, B).
			reach(A, B) :- ts.calls(A, B).
			reach(A, C) :- ts.calls(A, B), reach(B, C).
			Decl root(Fn).
			root(Fn) :- ts.fn(Fn, _, "entry").
			Decl violation(Fn, Callee).
			violation(Fn, Callee) :- root(Fn), reach(Fn, Callee).
		`
		plan, perr := prepareProgram(catalog, declarations, graph, []string{"ts"}, runtime.ProgramOutput{Text: program}, []string{"violation"}, nil, nil, nil)
		if perr != nil {
			t.Fatal(perr)
		}
		if plan.demand == nil || !slices.Equal(plan.demand.rewritten, []string{"reach"}) {
			t.Fatalf("expected reach rewrite, got %+v", plan.demand)
		}
		reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}
		clauses := clausesForHead(plan.demand.info.Rules, reachSym)
		if len(clauses) != 2 {
			t.Fatalf("expected 2 rewritten reach clauses, got %d: %v", len(clauses), clauses)
		}
		var sawBase, sawLeftRec bool
		for _, c := range clauses {
			first, ok := c.Premises[0].(ast.Atom)
			if !ok {
				t.Fatalf("unexpected first premise: %v", c)
			}
			if strings.HasPrefix(first.Predicate.Symbol, "__demand_seed_") && first.Args[0].Equals(c.Head.Args[0]) {
				sawBase = true
			}
			if first.Predicate == reachSym && first.Args[0].Equals(c.Head.Args[0]) && !first.Args[1].Equals(c.Head.Args[1]) {
				sawLeftRec = true
			}
		}
		if !sawBase || !sawLeftRec {
			t.Fatalf("expected forward base + left-recursive clauses, got %v", clauses)
		}
	})

	t.Run("backward flips left-recursive to right-recursive", func(t *testing.T) {
		program := `
			Decl reach(A, B).
			reach(A, B) :- ts.calls(A, B).
			reach(A, C) :- reach(A, B), ts.calls(B, C).
			Decl sink(Fn).
			sink(Fn) :- ts.fn(Fn, _, "bad").
			Decl violation(Fn, T).
			violation(Fn, T) :- reach(Fn, T), sink(T).
		`
		plan, perr := prepareProgram(catalog, declarations, graph, []string{"ts"}, runtime.ProgramOutput{Text: program}, []string{"violation"}, nil, nil, nil)
		if perr != nil {
			t.Fatal(perr)
		}
		if plan.demand == nil || !slices.Equal(plan.demand.rewritten, []string{"reach"}) {
			t.Fatalf("expected reach rewrite, got %+v", plan.demand)
		}
		reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}
		clauses := clausesForHead(plan.demand.info.Rules, reachSym)
		if len(clauses) != 2 {
			t.Fatalf("expected 2 rewritten reach clauses, got %d: %v", len(clauses), clauses)
		}
		var sawBase, sawRightRec bool
		for _, c := range clauses {
			first, ok := c.Premises[0].(ast.Atom)
			if !ok {
				t.Fatalf("unexpected first premise: %v", c)
			}
			if strings.HasPrefix(first.Predicate.Symbol, "__demand_seed_") && first.Args[0].Equals(c.Head.Args[1]) {
				sawBase = true
			}
			if first.Predicate == reachSym && first.Args[1].Equals(c.Head.Args[1]) && !first.Args[0].Equals(c.Head.Args[0]) {
				sawRightRec = true
			}
		}
		if !sawBase || !sawRightRec {
			t.Fatalf("expected backward base + right-recursive clauses, got %v", clauses)
		}
	})
}

func runDemandParitySession(t *testing.T, tsSource, ruleSource string, disableDemand, disableShared bool) (Result, TimingReport, *rulePlan) {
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
	session.hooks.disableDemandRewrite = disableDemand
	session.hooks.disableSharedPrelude = disableShared

	var report *TimingReport
	res, err := session.Check(WithTimingSink(t.Context(), func(r TimingReport) {
		report = &r
	}))
	if err != nil {
		t.Fatal(err)
	}
	if report == nil {
		t.Fatal("expected timing report")
	}
	var retained *rulePlan
	for _, entry := range session.ruleEntries {
		retained = entry.plan
	}
	return res, *report, retained
}

func TestDemandClosureSemanticParity(t *testing.T) {
	const tsSource = `export function cycA() { cycB(); }
export function cycB() { cycA(); }
export function selfLoop() { selfLoop(); }
export function isolated() {}
export function leaf() {}
export function diamondLeft() { leaf(); }
export function diamondRight() { leaf(); }
export function diamondTop() { diamondLeft(); diamondRight(); }
export function entryA() { diamondTop(); }
export function entryB() { cycA(); }
export function extraUnrelated1() { extraUnrelated2(); }
export function extraUnrelated2() { extraUnrelated3(); }
export function extraUnrelated3() {}
`

	cases := []struct {
		name          string
		rule          string
		wantRewritten []string
		wantNonEmpty  bool
	}{
		{
			name: "forward right-recursive with cycles and diamond",
			rule: `import { dl, rule } from "@lintai/sdk";
export default rule("demand.fwd-right").version(1).program(dl` + "`" + `
	Decl reach(A, B).
	reach(A, B) :- ts.calls(A, B).
	reach(A, C) :- ts.calls(A, B), reach(B, C).

	Decl root(Fn).
	root(Fn) :- ts.fn(Fn, _, "entryA").
	root(Fn) :- ts.fn(Fn, _, "entryB").
	root(Fn) :- ts.fn(Fn, _, "selfLoop").
	root(Fn) :- ts.fn(Fn, _, "isolated").

	Decl violation(Fn, RootName, CalleeName).
	violation(Fn, RName, CName) :-
		root(Fn),
		reach(Fn, Callee),
		ts.fn(Fn, _, RName),
		ts.fn(Callee, _, CName).
` + "`" + `).report("violation").message((row) => ` + "`${row.RootName}->${row.CalleeName}`" + `);
`,
			wantRewritten: []string{"reach"},
			wantNonEmpty:  true,
		},
		{
			name: "backward left-recursive with cycles and diamond",
			rule: `import { dl, rule } from "@lintai/sdk";
export default rule("demand.bwd-left").version(1).program(dl` + "`" + `
	Decl reach(A, B).
	reach(A, B) :- ts.calls(A, B).
	reach(A, C) :- reach(A, B), ts.calls(B, C).

	Decl sink(Fn).
	sink(Fn) :- ts.fn(Fn, _, "leaf").
	sink(Fn) :- ts.fn(Fn, _, "cycB").
	sink(Fn) :- ts.fn(Fn, _, "selfLoop").
	sink(Fn) :- ts.fn(Fn, _, "isolated").

	Decl violation(Fn, CallerName, SinkName).
	violation(Fn, CName, SName) :-
		reach(Fn, Sink),
		sink(Sink),
		ts.fn(Fn, _, CName),
		ts.fn(Sink, _, SName).
` + "`" + `).report("violation").message((row) => ` + "`${row.CallerName}->${row.SinkName}`" + `);
`,
			wantRewritten: []string{"reach"},
			wantNonEmpty:  true,
		},
		{
			name: "negated use soundness under demand rewrite",
			rule: `import { dl, rule } from "@lintai/sdk";
export default rule("demand.negated").version(1).program(dl` + "`" + `
	Decl reach(A, B).
	reach(A, B) :- ts.calls(A, B).
	reach(A, C) :- ts.calls(A, B), reach(B, C).

	Decl root(Fn).
	root(Fn) :- ts.fn(Fn, _, "entryA").
	root(Fn) :- ts.fn(Fn, _, "entryB").
	root(Fn) :- ts.fn(Fn, _, "isolated").

	Decl target(Fn).
	target(Fn) :- ts.fn(Fn, _, "leaf").
	target(Fn) :- ts.fn(Fn, _, "cycA").
	target(Fn) :- ts.fn(Fn, _, "extraUnrelated3").

	Decl violation(Fn, RName, TName).
	violation(Fn, RName, TName) :-
		root(Fn),
		target(T),
		!reach(Fn, T),
		ts.fn(Fn, _, RName),
		ts.fn(T, _, TName).
` + "`" + `).report("violation").message((row) => ` + "`${row.RName}!->${row.TName}`" + `);
`,
			wantRewritten: []string{"reach"},
			wantNonEmpty:  true,
		},
		{
			name: "carried columns and multi-clause uses including positive and negated",
			rule: `import { dl, rule } from "@lintai/sdk";
export default rule("demand.carried-multi").version(1).program(dl` + "`" + `
	Decl reach(A, B).
	reach(A, B) :- ts.calls(A, B).
	reach(A, C) :- ts.calls(A, B), reach(B, C).

	Decl tagged_root(Fn, Tag).
	tagged_root(Fn, "a") :- ts.fn(Fn, _, "entryA").
	tagged_root(Fn, "b") :- ts.fn(Fn, _, "entryB").

	Decl leaf_fn(Fn).
	leaf_fn(Fn) :- ts.fn(Fn, _, "leaf").

	Decl violation(Fn, Tag, Kind, TargetName).
	violation(Fn, Tag, "reaches", CName) :-
		tagged_root(Fn, Tag),
		reach(Fn, Callee),
		ts.fn(Callee, _, CName).
	violation(Fn, "self", "reaches", CName) :-
		ts.fn(Fn, File, "selfLoop"),
		lintai.glob(File, "src/**"),
		reach(Fn, Callee),
		ts.fn(Callee, _, CName).
	violation(Fn, Tag, "misses", LName) :-
		tagged_root(Fn, Tag),
		leaf_fn(L),
		!reach(Fn, L),
		ts.fn(L, _, LName).
` + "`" + `).report("violation").message((row) => ` + "`${row.Tag}:${row.Kind}:${row.TargetName}`" + `);
`,
			wantRewritten: []string{"reach"},
			wantNonEmpty:  true,
		},
		{
			name: "coexistence with shared catalog ts.calls_reach",
			rule: `import { dl, rule } from "@lintai/sdk";
export default rule("demand.with-shared-catalog").version(1).program(dl` + "`" + `
	Decl local_reach(A, B).
	local_reach(A, B) :- ts.calls(A, B).
	local_reach(A, C) :- ts.calls(A, B), local_reach(B, C).

	Decl root(Fn).
	root(Fn) :- ts.fn(Fn, _, "entryA").

	Decl violation(Fn, Kind, CalleeName).
	violation(Fn, "local", CName) :-
		root(Fn),
		local_reach(Fn, Callee),
		ts.fn(Callee, _, CName).
	violation(Fn, "shared", CName) :-
		root(Fn),
		ts.calls_reach(Fn, Callee),
		ts.fn(Callee, _, CName).
` + "`" + `).report("violation").message((row) => ` + "`${row.Kind}:${row.CalleeName}`" + `);
`,
			wantRewritten: []string{"local_reach"},
			wantNonEmpty:  true,
		},
		{
			name: "multi-edge union and chained rule-local closures",
			rule: `import { dl, rule } from "@lintai/sdk";
export default rule("demand.chained-and-multi-edge").version(1).program(dl` + "`" + `
	Decl fwd_edge(A, B).
	fwd_edge(A, B) :- ts.calls(A, B).
	Decl rev_edge(A, B).
	rev_edge(A, B) :- ts.calls(B, A).

	Decl first_reach(A, B).
	first_reach(A, B) :- fwd_edge(A, B).
	first_reach(A, C) :- fwd_edge(A, B), first_reach(B, C).

	Decl second_reach(A, B).
	second_reach(A, B) :- fwd_edge(A, B).
	second_reach(A, B) :- rev_edge(A, B).
	second_reach(A, C) :- fwd_edge(A, B), second_reach(B, C).
	second_reach(A, C) :- rev_edge(A, B), second_reach(B, C).

	Decl root(Fn).
	root(Fn) :- ts.fn(Fn, _, "entryA").

	Decl mid(Fn).
	mid(B) :- root(A), first_reach(A, B).

	Decl violation(Fn, Name).
	violation(Fn, Name) :-
		mid(M),
		second_reach(M, Fn),
		ts.fn(Fn, _, Name).
` + "`" + `).report("violation").message((row) => String(row.Name));
`,
			wantRewritten: []string{"first_reach", "second_reach"},
			wantNonEmpty:  true,
		},
		{
			name: "constant seed positive and negated over facts()",
			rule: `import { dl, rule } from "@lintai/sdk";
export default rule("demand.const-seed").version(1).program(dl` + "`" + `
	Decl edge(A, B) descr [extensional()].
	Decl node(X) descr [extensional()].

	Decl reach_pos(A, B).
	reach_pos(A, B) :- edge(A, B).
	reach_pos(A, C) :- edge(A, B), reach_pos(B, C).

	Decl reach_neg(A, B).
	reach_neg(A, B) :- edge(A, B).
	reach_neg(A, C) :- edge(A, B), reach_neg(B, C).

	Decl violation(Fn, Kind, Node).
	violation(Fn, "pos", B) :-
		ts.fn(Fn, _, "entryA"),
		reach_pos("a", B).
	violation(Fn, "neg", A) :-
		ts.fn(Fn, _, "entryA"),
		node(A),
		T = "d",
		!reach_neg(A, T).
` + "`" + `).facts(() => ({
	edge: [["a", "b"], ["b", "c"], ["c", "b"], ["x", "d"], ["y", "z"]],
	node: [["a"], ["x"], ["y"], ["d"]],
})).report("violation").message((row) => ` + "`${row.Kind}:${row.Node}`" + `);
`,
			wantRewritten: []string{"reach_neg", "reach_pos"},
			wantNonEmpty:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, disableShared := range []bool{false, true} {
				rewrittenRes, rewrittenTiming, plan := runDemandParitySession(t, tsSource, tc.rule, false, disableShared)
				baselineRes, _, _ := runDemandParitySession(t, tsSource, tc.rule, true, disableShared)

				if plan == nil || plan.demand == nil {
					t.Fatalf("disableShared=%v: expected non-nil demand plan (diagnostics=%+v)", disableShared, rewrittenRes.Diagnostics)
				}
				if !slices.Equal(plan.demand.rewritten, tc.wantRewritten) {
					t.Fatalf("disableShared=%v: rewritten = %v, want %v", disableShared, plan.demand.rewritten, tc.wantRewritten)
				}

				got := collectViolationMessages(t, rewrittenRes)
				want := collectViolationMessages(t, baselineRes)
				if tc.wantNonEmpty && len(want) == 0 {
					t.Fatalf("expected non-empty violations for test case %q", tc.name)
				}
				if !slices.Equal(got, want) {
					t.Fatalf("disableShared=%v: parity mismatch\ngot:  %v\nwant: %v", disableShared, got, want)
				}
				if !slices.Equal(rewrittenRes.Warnings, baselineRes.Warnings) {
					t.Fatalf("disableShared=%v: warnings mismatch\ngot:  %v\nwant: %v", disableShared, rewrittenRes.Warnings, baselineRes.Warnings)
				}
				assertNoDemandSeedInTimings(t, rewrittenTiming)

				if !disableShared && strings.Contains(tc.rule, "ts.calls_reach") {
					idx := slices.IndexFunc(rewrittenTiming.Shared, func(entry SharedTiming) bool {
						return entry.ID == "ts.calls_reach/2"
					})
					if idx < 0 || rewrittenTiming.Shared[idx].Rows == 0 {
						t.Fatalf("expected shared catalog ts.calls_reach/2 timing entry intact, got %+v", rewrittenTiming.Shared)
					}
				}
			}
		})
	}
}

func TestDemandClosureFactCountAndLimit(t *testing.T) {
	// Build a TypeScript call graph with a 50-node chain (n0 -> n1 -> ... -> n49,
	// yielding 50*49/2 = 1225 all-pairs reach facts) plus a separate 4-node chain
	// (seedRoot -> s1 -> s2 -> seedSink, yielding 6 pairs total, and only 3 pairs
	// forward from seedRoot or 3 pairs backward from seedSink).
	var src strings.Builder
	const chainLen = 50
	for i := chainLen - 1; i >= 0; i-- {
		if i == chainLen-1 {
			fmt.Fprintf(&src, "export function n%d() {}\n", i)
		} else {
			fmt.Fprintf(&src, "export function n%d() { n%d(); }\n", i, i+1)
		}
	}
	src.WriteString("export function seedSink() {}\n")
	src.WriteString("export function s2() { seedSink(); }\n")
	src.WriteString("export function s1() { s2(); }\n")
	src.WriteString("export function seedRoot() { s1(); }\n")

	cases := []struct {
		name     string
		rule     string
		wantMsgs []string
		wantRows int
	}{
		{
			name: "forward seeded derives O(reachable) instead of O(N^2)",
			rule: `import { dl, rule } from "@lintai/sdk";
export default rule("demand.perf-forward").version(1).program(dl` + "`" + `
	Decl reach(A, B).
	reach(A, B) :- ts.calls(A, B).
	reach(A, C) :- ts.calls(A, B), reach(B, C).

	Decl root(Fn).
	root(Fn) :- ts.fn(Fn, _, "seedRoot").

	Decl violation(Fn, CalleeName).
	violation(Fn, Name) :- root(Fn), reach(Fn, Callee), ts.fn(Callee, _, Name).
` + "`" + `).report("violation").message((row) => String(row.CalleeName));
`,
			wantMsgs: []string{"s1", "s2", "seedSink"},
			wantRows: 3,
		},
		{
			name: "backward seeded derives O(reachable) instead of O(N^2)",
			rule: `import { dl, rule } from "@lintai/sdk";
export default rule("demand.perf-backward").version(1).program(dl` + "`" + `
	Decl reach(A, B).
	reach(A, B) :- ts.calls(A, B).
	reach(A, C) :- reach(A, B), ts.calls(B, C).

	Decl sink(Fn).
	sink(Fn) :- ts.fn(Fn, _, "seedSink").

	Decl violation(Fn, CallerName).
	violation(Fn, Name) :- reach(Fn, T), sink(T), ts.fn(Fn, _, Name).
` + "`" + `).report("violation").message((row) => String(row.CallerName));
`,
			wantMsgs: []string{"s1", "s2", "seedRoot"},
			wantRows: 3,
		},
	}

	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}

	findPredRows := func(report TimingReport, name string) (int, bool) {
		for _, r := range report.Rules {
			for _, s := range r.Strata {
				for _, p := range s.Predicates {
					if p.Name == name {
						return p.Rows, true
					}
				}
			}
		}
		return 0, false
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeTestFile(t, root, "src/graph.ts", src.String())
			rulePath := writeTestFile(t, t.TempDir(), "rule.ts", tc.rule)
			packRoot := testpack.Build(t, repoRoot, root, rulePath)

			// 1. Tight FactLimit: demand-rewritten succeeds, unrewritten exceeds limit.
			const tightLimit = 200
			demandSession := openTestSession(t, Config{
				WorkspaceRoot: packRoot,
				FactLimit:     tightLimit,
			}, typescript.New(typescript.Options{Files: typescript.FileScopeWalk}))
			var demandTiming *TimingReport
			demandRes, err := demandSession.Check(WithTimingSink(t.Context(), func(r TimingReport) {
				demandTiming = &r
			}))
			if err != nil {
				t.Fatal(err)
			}
			gotMsgs := collectViolationMessages(t, demandRes)
			if !slices.Equal(gotMsgs, tc.wantMsgs) {
				t.Fatalf("demand violations = %v, want %v", gotMsgs, tc.wantMsgs)
			}
			if demandTiming == nil {
				t.Fatal("expected timing report for demand run")
			}
			assertNoDemandSeedInTimings(t, *demandTiming)
			demandRows, ok := findPredRows(*demandTiming, "reach")
			if !ok {
				t.Fatalf("expected reach predicate in timings, got %+v", demandTiming.Rules)
			}
			if demandRows != tc.wantRows {
				t.Fatalf("demand reach/2 rows = %d, want %d", demandRows, tc.wantRows)
			}

			unrewrittenLimited := openTestSession(t, Config{
				WorkspaceRoot: packRoot,
				FactLimit:     tightLimit,
			}, typescript.New(typescript.Options{Files: typescript.FileScopeWalk}))
			unrewrittenLimited.hooks.disableDemandRewrite = true
			limitedRes, err := unrewrittenLimited.Check(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			sawLimitErr := false
			for _, item := range limitedRes.Diagnostics {
				if item.DiagnosticKind == diagnostics.KindRuleExecutionError && strings.Contains(item.Message, "fact size limit reached") {
					sawLimitErr = true
				}
			}
			if !sawLimitErr {
				t.Fatalf("expected unrewritten evaluation to fail under FactLimit=%d, got diagnostics %+v", tightLimit, limitedRes.Diagnostics)
			}

			// 2. Without tight limit, confirm unrewritten derives O(N^2) facts (> 1200).
			unrewrittenFull := openTestSession(t, Config{
				WorkspaceRoot: packRoot,
			}, typescript.New(typescript.Options{Files: typescript.FileScopeWalk}))
			unrewrittenFull.hooks.disableDemandRewrite = true
			var fullTiming *TimingReport
			fullRes, err := unrewrittenFull.Check(WithTimingSink(t.Context(), func(r TimingReport) {
				fullTiming = &r
			}))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(collectViolationMessages(t, fullRes), tc.wantMsgs) {
				t.Fatalf("unrewritten full violations = %v, want %v", collectViolationMessages(t, fullRes), tc.wantMsgs)
			}
			fullRows, ok := findPredRows(*fullTiming, "reach")
			if !ok {
				t.Fatalf("expected reach predicate in unrewritten timings, got %+v", fullTiming.Rules)
			}
			const minQuadraticRows = chainLen * (chainLen - 1) / 2
			if fullRows < minQuadraticRows {
				t.Fatalf("expected unrewritten reach/2 rows >= %d, got %d", minQuadraticRows, fullRows)
			}
		})
	}
}

func TestDemandClosureExplainCleanProofs(t *testing.T) {
	const tsSource = `export function leaf() {}
export function mid() { leaf(); }
export function entry() { mid(); }
`
	const ruleSource = `import { dl, rule } from "@lintai/sdk";
export default rule("demand.explain").version(1).program(dl` + "`" + `
	Decl reach(A, B).
	reach(A, B) :- ts.calls(A, B).
	reach(A, C) :- ts.calls(A, B), reach(B, C).

	Decl root(Fn).
	root(Fn) :- ts.fn(Fn, _, "entry").

	Decl violation(Fn, CalleeName).
	violation(Fn, Name) :-
		root(Fn),
		reach(Fn, Callee),
		ts.calls_reach(Fn, Callee),
		ts.fn(Callee, _, Name).
` + "`" + `).report("violation").message((row) => String(row.CalleeName));
`

	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeTestFile(t, root, "src/app.ts", tsSource)
	rulePath := writeTestFile(t, t.TempDir(), "rule.ts", ruleSource)
	packRoot := testpack.Build(t, repoRoot, root, rulePath)

	normalSession := openTestSession(t, Config{
		WorkspaceRoot: packRoot,
		Explain:       false,
	}, typescript.New(typescript.Options{Files: typescript.FileScopeWalk}))
	normalRes, err := normalSession.Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	explainSession := openTestSession(t, Config{
		WorkspaceRoot: packRoot,
		Explain:       true,
	}, typescript.New(typescript.Options{Files: typescript.FileScopeWalk}))
	explainRes, err := explainSession.Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	var retained *rulePlan
	for _, entry := range explainSession.ruleEntries {
		retained = entry.plan
	}
	if retained == nil || retained.demand == nil || !slices.Equal(retained.demand.rewritten, []string{"reach"}) {
		t.Fatalf("expected demand-rewritten plan for explain rule, got %+v", retained)
	}

	normalMsgs := collectViolationMessages(t, normalRes)
	explainMsgs := collectViolationMessages(t, explainRes)
	if !slices.Equal(explainMsgs, []string{"leaf", "mid"}) {
		t.Fatalf("explain violations = %v, want [leaf mid]", explainMsgs)
	}
	if !slices.Equal(normalMsgs, explainMsgs) {
		t.Fatalf("normal vs explain violations mismatch: %v vs %v", normalMsgs, explainMsgs)
	}

	for _, diag := range explainRes.Diagnostics {
		if len(diag.Explanation) == 0 {
			t.Fatalf("expected non-empty explanation for %+v", diag)
		}
		var sawReach, sawRoot, sawCalls bool
		for _, line := range diag.Explanation {
			if strings.Contains(line, "__demand_seed_") {
				t.Fatalf("explanation leaked synthetic demand seed predicate: %v", diag.Explanation)
			}
			if strings.HasPrefix(line, "reach(") {
				sawReach = true
			}
			if strings.HasPrefix(line, "root(") {
				sawRoot = true
			}
			if strings.HasPrefix(line, "ts.calls(") {
				sawCalls = true
			}
		}
		if !sawReach || !sawRoot || !sawCalls {
			t.Fatalf("expected clean user predicates (reach, root, ts.calls) in explanation, got %v", diag.Explanation)
		}
	}
}

func assertNoDemandSeedInTimings(t *testing.T, report TimingReport) {
	t.Helper()
	for _, ruleTiming := range report.Rules {
		for _, stratum := range ruleTiming.Strata {
			if len(stratum.Predicates) == 0 {
				t.Fatalf("rule %s emitted empty timing stratum: %+v", ruleTiming.ID, stratum)
			}
			for _, pred := range stratum.Predicates {
				if strings.HasPrefix(pred.Name, "__demand_seed_") {
					t.Fatalf("rule %s leaked synthetic demand seed predicate in timings: %+v", ruleTiming.ID, pred)
				}
			}
		}
	}
}

func runNormalAndExplainSessions(t *testing.T, tsSource, ruleSource string) (normalRes, explainRes Result, normalTiming TimingReport, plan *rulePlan) {
	t.Helper()
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeTestFile(t, root, "src/app.ts", tsSource)
	rulePath := writeTestFile(t, t.TempDir(), "rule.ts", ruleSource)
	packRoot := testpack.Build(t, repoRoot, root, rulePath)

	normalSession := openTestSession(t, Config{
		WorkspaceRoot: packRoot,
		Explain:       false,
	}, typescript.New(typescript.Options{Files: typescript.FileScopeWalk}))
	var timing *TimingReport
	normalRes, err = normalSession.Check(WithTimingSink(t.Context(), func(r TimingReport) {
		timing = &r
	}))
	if err != nil {
		t.Fatal(err)
	}
	if timing == nil {
		t.Fatal("expected timing report")
	}
	for _, entry := range normalSession.ruleEntries {
		plan = entry.plan
	}

	explainSession := openTestSession(t, Config{
		WorkspaceRoot: packRoot,
		Explain:       true,
	}, typescript.New(typescript.Options{Files: typescript.FileScopeWalk}))
	explainRes, err = explainSession.Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return normalRes, explainRes, *timing, plan
}

func TestDemandClosureMixedDirectionMultiEdge(t *testing.T) {
	const tsSource = "export function entry() {}\n"

	cases := []struct {
		name     string
		rule     string
		wantMsgs []string
	}{
		{
			name: "positive use",
			rule: `import { dl, rule } from "@lintai/sdk";
export default rule("demand.mixed-dir-pos").version(1).program(dl` + "`" + `
	Decl e1(A, B) descr [extensional()].
	Decl e2(A, B) descr [extensional()].
	Decl start(X) descr [extensional()].

	Decl reach(A, B).
	reach(A, B) :- e1(A, B).
	reach(A, B) :- e2(A, B).
	reach(A, C) :- reach(A, B), e1(B, C).
	reach(A, C) :- e2(A, B), reach(B, C).

	Decl violation(Fn, A, B).
	violation(Fn, A, B) :-
		ts.fn(Fn, _, "entry"),
		start(A),
		reach(A, B).
` + "`" + `).facts(() => ({
	e1: [["a", "b"], ["y", "z"]],
	e2: [["b", "c"], ["x", "y"]],
	start: [["a"], ["x"]],
})).report("violation").message((row) => ` + "`${row.A}->${row.B}`" + `);
`,
			wantMsgs: []string{"a->b", "x->y", "x->z"},
		},
		{
			name: "negated use",
			rule: `import { dl, rule } from "@lintai/sdk";
export default rule("demand.mixed-dir-neg").version(1).program(dl` + "`" + `
	Decl e1(A, B) descr [extensional()].
	Decl e2(A, B) descr [extensional()].
	Decl node(X) descr [extensional()].

	Decl reach(A, B).
	reach(A, B) :- e1(A, B).
	reach(A, B) :- e2(A, B).
	reach(A, C) :- reach(A, B), e1(B, C).
	reach(A, C) :- e2(A, B), reach(B, C).

	Decl violation(Fn, B).
	violation(Fn, B) :-
		ts.fn(Fn, _, "entry"),
		node(B),
		!reach("a", B).
` + "`" + `).facts(() => ({
	e1: [["a", "b"], ["y", "z"]],
	e2: [["b", "c"], ["x", "y"]],
	node: [["a"], ["b"], ["c"], ["x"], ["y"], ["z"]],
})).report("violation").message((row) => String(row.B));
`,
			wantMsgs: []string{"a", "c", "x", "y", "z"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			normalRes, explainRes, _, plan := runNormalAndExplainSessions(t, tsSource, tc.rule)
			if plan == nil {
				t.Fatal("expected retained rule plan")
			}
			if plan.demand != nil {
				t.Fatalf("expected mixed-direction closure not to be rewritten, got %v", plan.demand.rewritten)
			}
			gotNormal := collectViolationMessages(t, normalRes)
			gotExplain := collectViolationMessages(t, explainRes)
			if !slices.Equal(gotNormal, tc.wantMsgs) {
				t.Fatalf("normal violations = %v, want %v", gotNormal, tc.wantMsgs)
			}
			if !slices.Equal(gotNormal, gotExplain) {
				t.Fatalf("normal vs explain mismatch: %v vs %v", gotNormal, gotExplain)
			}
		})
	}
}

func TestDemandClosureSeedExtractionSoundness(t *testing.T) {
	const tsSource = "export function entry() {}\n"

	cases := []struct {
		name          string
		rule          string
		wantRewritten []string
		wantMsgs      []string
	}{
		{
			name: "ApplyFn in Eq guarded by Ineq",
			rule: `import { dl, rule } from "@lintai/sdk";
export default rule("demand.sound-applyfn-eq").version(1).program(dl` + "`" + `
	Decl pair(X, Y) descr [extensional()].
	Decl edge(A, B) descr [extensional()].

	Decl reach(A, B).
	reach(A, B) :- edge(A, B).
	reach(A, C) :- edge(A, B), reach(B, C).

	Decl violation(Fn, A, B).
	violation(Fn, A, B) :-
		ts.fn(Fn, _, "entry"),
		pair(X, Y),
		Y != 0,
		A = fn:div(X, Y),
		reach(A, B).
` + "`" + `).facts(() => ({
	pair: [[10, 2], [10, 0]],
	edge: [[5, 6], [6, 7]],
})).report("violation").message((row) => ` + "`${row.A}->${row.B}`" + `);
`,
			wantRewritten: nil,
			wantMsgs:      []string{"5->6", "5->7"},
		},
		{
			name: "external lintai.glob not hoisted into seed",
			rule: `import { dl, rule } from "@lintai/sdk";
export default rule("demand.sound-glob").version(1).program(dl` + "`" + `
	Decl item(A, Pat) descr [extensional()].
	Decl edge(A, B) descr [extensional()].

	Decl reach(A, B).
	reach(A, B) :- edge(A, B).
	reach(A, C) :- edge(A, B), reach(B, C).

	Decl violation(Fn, A, B).
	violation(Fn, A, B) :-
		ts.fn(Fn, _, "entry"),
		item(A, Pat),
		reach(A, B),
		lintai.glob(A, Pat).
` + "`" + `).facts(() => ({
	item: [["unrelated", "[invalid"], ["src/a.ts", "src/*.ts"], ["other/x.ts", "src/*.ts"]],
	edge: [["src/a.ts", "src/b.ts"], ["other/x.ts", "other/y.ts"]],
})).report("violation").message((row) => ` + "`${row.A}->${row.B}`" + `);
`,
			wantRewritten: []string{"reach"},
			wantMsgs:      []string{"src/a.ts->src/b.ts"},
		},
		{
			name: "builtin comparison not hoisted into seed",
			rule: `import { dl, rule } from "@lintai/sdk";
export default rule("demand.sound-builtin-gt").version(1).program(dl` + "`" + `
	Decl item(A, Val) descr [extensional()].
	Decl edge(A, B) descr [extensional()].

	Decl reach(A, B).
	reach(A, B) :- edge(A, B).
	reach(A, C) :- edge(A, B), reach(B, C).

	Decl violation(Fn, A, B).
	violation(Fn, A, B) :-
		ts.fn(Fn, _, "entry"),
		item(A, Val),
		reach(A, B),
		Val > 0.
` + "`" + `).facts(() => ({
	item: [["bad", "not-a-number"], ["good", 5], ["zero", 0]],
	edge: [["good", "target"], ["zero", "target"]],
})).report("violation").message((row) => ` + "`${row.A}->${row.B}`" + `);
`,
			wantRewritten: []string{"reach"},
			wantMsgs:      []string{"good->target"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			normalRes, explainRes, normalTiming, plan := runNormalAndExplainSessions(t, tsSource, tc.rule)
			if plan == nil {
				t.Fatal("expected retained rule plan")
			}
			var gotRewritten []string
			if plan.demand != nil {
				gotRewritten = plan.demand.rewritten
			}
			if !slices.Equal(gotRewritten, tc.wantRewritten) {
				t.Fatalf("demand.rewritten = %v, want %v", gotRewritten, tc.wantRewritten)
			}
			assertNoDemandSeedInTimings(t, normalTiming)

			gotNormal := collectViolationMessages(t, normalRes)
			gotExplain := collectViolationMessages(t, explainRes)
			if !slices.Equal(gotNormal, tc.wantMsgs) {
				t.Fatalf("normal violations = %v, want %v", gotNormal, tc.wantMsgs)
			}
			if !slices.Equal(gotNormal, gotExplain) {
				t.Fatalf("normal vs explain mismatch: %v vs %v", gotNormal, gotExplain)
			}
		})
	}
}

func TestDemandClosureFactLimitFallback(t *testing.T) {
	const tsSource = "export function entry() {}\n"

	var seedRows strings.Builder
	for i := range 60 {
		if i > 0 {
			seedRows.WriteString(", ")
		}
		fmt.Fprintf(&seedRows, `["s%d"]`, i)
	}

	ruleSource := fmt.Sprintf(`import { dl, rule } from "@lintai/sdk";
export default rule("demand.fact-limit-fallback").version(1).program(dl`+"`"+`
	Decl seed(X) descr [extensional()].
	Decl edge(A, B) descr [extensional()].

	Decl reach(A, B).
	reach(A, B) :- edge(A, B).
	reach(A, C) :- edge(A, B), reach(B, C).

	Decl violation(Fn, A, B).
	violation(Fn, A, B) :-
		ts.fn(Fn, _, "entry"),
		reach(A, B),
		seed(A).
`+"`"+`).facts(() => ({
	seed: [%s],
	edge: [],
})).report("violation").message((row) => `+"`${row.A}->${row.B}`"+`);
`, seedRows.String())

	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	writeTestFile(t, root, "src/app.ts", tsSource)
	rulePath := writeTestFile(t, t.TempDir(), "rule.ts", ruleSource)
	packRoot := testpack.Build(t, repoRoot, root, rulePath)

	session := openTestSession(t, Config{
		WorkspaceRoot: packRoot,
		FactLimit:     30,
	}, typescript.New(typescript.Options{Files: typescript.FileScopeWalk}))

	var timing *TimingReport
	res, err := session.Check(WithTimingSink(t.Context(), func(r TimingReport) {
		timing = &r
	}))
	if err != nil {
		t.Fatal(err)
	}
	var retained *rulePlan
	for _, entry := range session.ruleEntries {
		retained = entry.plan
	}
	if retained == nil || retained.demand == nil || !slices.Equal(retained.demand.rewritten, []string{"reach"}) {
		t.Fatalf("expected demand-rewritten plan for fallback test, got %+v", retained)
	}
	if len(res.Diagnostics) != 0 {
		t.Fatalf("expected 0 diagnostics after fact-limit fallback, got %+v", res.Diagnostics)
	}
	if timing == nil {
		t.Fatal("expected timing report")
	}
	assertNoDemandSeedInTimings(t, *timing)
	if len(timing.Rules) != 1 || timing.Rules[0].FallbackUS == nil {
		t.Fatalf("expected fallback timing recorded, got %+v", timing.Rules)
	}
}

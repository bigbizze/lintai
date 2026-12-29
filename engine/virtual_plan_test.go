package engine

import (
	"reflect"
	"testing"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/parse"
	"github.com/bigbizze/lintai/backend"
	"github.com/bigbizze/lintai/backend/typescript"
)

func buildTestCatalogGraphFromSource(t *testing.T, namespace, declsSrc, preludeSrc string) *catalogGraph {
	t.Helper()
	declUnit, err := namespacedUnit(declsSrc, namespace)
	if err != nil {
		t.Fatalf("parse decls: %v", err)
	}
	preludeUnit, err := namespacedUnit(preludeSrc, namespace)
	if err != nil {
		t.Fatalf("parse prelude: %v", err)
	}
	schemaDecls := make(map[ast.PredicateSym]ast.Decl)
	for _, unit := range []parse.SourceUnit{declUnit, preludeUnit} {
		for _, decl := range unit.Decls {
			if isPackageDecl(decl) {
				continue
			}
			pred := decl.DeclaredAtom.Predicate
			key := ast.PredicateSym{Symbol: namespace + "." + pred.Symbol, Arity: pred.Arity}
			copied := decl
			copied.DeclaredAtom.Predicate = key
			schemaDecls[key] = copied
		}
	}
	return buildCatalogGraph([]parse.SourceUnit{declUnit, preludeUnit}, schemaDecls)
}

func TestRecognizeVirtualClosures(t *testing.T) {
	sym := func(name string) ast.PredicateSym { return ast.PredicateSym{Symbol: name, Arity: 2} }
	demoReach := sym("demo.reach")
	demoEdge := sym("demo.edge")
	demoCalls := sym("demo.calls")
	demoRefs := sym("demo.refs")

	baseDecls := `
		Decl edge(A, B) descr [extensional()].
		Decl other_edge(A, B) descr [extensional()].
		Decl site_owner(S, O) descr [extensional()].
		Decl call_edge(S, C) descr [extensional()].
		Decl fn_ref(S, T) descr [extensional()].
		Decl flag(A) descr [extensional()].
	`

	cases := []struct {
		name        string
		prelude     string
		specs       []virtualClosureSpec
		wantPresent bool
		wantDir     virtualClosureOrientation
	}{
		{
			name: "right_recursive_base_edge",
			prelude: `
				Decl reach(A, B).
				reach(A, B) :- edge(A, B).
				reach(A, C) :- edge(A, B), reach(B, C).
			`,
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoEdge}}},
			wantPresent: true,
			wantDir:     virtualRightRecursive,
		},
		{
			name: "left_recursive_catalog_unit_edge",
			prelude: `
				Decl calls(Owner, Callee).
				calls(O, C) :- site_owner(S, O), call_edge(S, C).
				Decl reach(Owner, Callee).
				reach(A, B) :- calls(A, B).
				reach(A, C) :- reach(A, B), calls(B, C).
			`,
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoCalls}}},
			wantPresent: true,
			wantDir:     virtualLeftRecursive,
		},
		{
			name: "renamed_variables_and_swapped_clause_and_premise_order",
			prelude: `
				Decl reach(Src, Dst).
				reach(X, Z) :- reach(Y, Z), edge(X, Y).
				reach(P, Q) :- edge(P, Q).
			`,
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoEdge}}},
			wantPresent: true,
			wantDir:     virtualRightRecursive,
		},
		{
			name: "four_clause_union_form",
			prelude: `
				Decl calls(O, C).
				calls(O, C) :- site_owner(S, O), call_edge(S, C).
				Decl refs(O, T).
				refs(O, T) :- site_owner(S, O), fn_ref(S, T).
				Decl reach(O, T).
				reach(A, C) :- refs(A, B), reach(B, C).
				reach(A, B) :- calls(A, B).
				reach(A, C) :- calls(A, B), reach(B, C).
				reach(A, B) :- refs(A, B).
			`,
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoCalls, demoRefs}}},
			wantPresent: true,
			wantDir:     virtualRightRecursive,
		},
		{
			name: "reject_wrong_edge_predicate",
			prelude: `
				Decl reach(A, B).
				reach(A, B) :- other_edge(A, B).
				reach(A, C) :- other_edge(A, B), reach(B, C).
			`,
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoEdge}}},
			wantPresent: false,
		},
		{
			name: "reject_reversed_edge_orientation",
			prelude: `
				Decl reach(A, B).
				reach(A, B) :- edge(B, A).
				reach(A, C) :- edge(B, A), reach(B, C).
			`,
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoEdge}}},
			wantPresent: false,
		},
		{
			name: "reject_mixed_recursion_directions_in_union",
			prelude: `
				Decl calls(O, C).
				calls(O, C) :- site_owner(S, O), call_edge(S, C).
				Decl refs(O, T).
				refs(O, T) :- site_owner(S, O), fn_ref(S, T).
				Decl reach(O, T).
				reach(A, B) :- calls(A, B).
				reach(A, B) :- refs(A, B).
				reach(A, C) :- calls(A, B), reach(B, C).
				reach(A, C) :- reach(A, B), refs(B, C).
			`,
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoCalls, demoRefs}}},
			wantPresent: false,
		},
		{
			name: "reject_repeated_variable_in_head",
			prelude: `
				Decl reach(A, B).
				reach(A, A) :- edge(A, A).
				reach(A, C) :- edge(A, B), reach(B, C).
			`,
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoEdge}}},
			wantPresent: false,
		},
		{
			name: "reject_extra_premise",
			prelude: `
				Decl reach(A, B).
				reach(A, B) :- edge(A, B), flag(A).
				reach(A, C) :- edge(A, B), reach(B, C).
			`,
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoEdge}}},
			wantPresent: false,
		},
		{
			name: "reject_multi_predicate_scc_unit",
			prelude: `
				Decl reach(A, B).
				Decl peer(A, B).
				reach(A, B) :- edge(A, B).
				reach(A, C) :- edge(A, B), peer(B, C).
				peer(A, B) :- reach(A, B).
			`,
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoEdge}}},
			wantPresent: false,
		},
		{
			name: "reject_depended_on_by_another_catalog_unit",
			prelude: `
				Decl reach(A, B).
				reach(A, B) :- edge(A, B).
				reach(A, C) :- edge(A, B), reach(B, C).
				Decl wrapper(A, B).
				wrapper(A, B) :- reach(A, B), flag(A).
			`,
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoEdge}}},
			wantPresent: false,
		},
		{
			name: "reject_uncompleted_non_catalog_edge",
			prelude: `
				Decl edge_t(A, B).
				edge_t(A, C) :- edge(A, B) |> let C = fn:plus(B, 0).
				Decl reach(A, B).
				reach(A, B) :- edge_t(A, B).
				reach(A, C) :- edge_t(A, B), reach(B, C).
			`,
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{sym("demo.edge_t")}}},
			wantPresent: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			graph := buildTestCatalogGraphFromSource(t, "demo", baseDecls, tc.prelude)
			defs := recognizeVirtualClosures(graph, tc.specs)
			checkSym := tc.specs[0].symbol
			dir, gotPresent := defs[checkSym]
			if gotPresent != tc.wantPresent {
				t.Fatalf("recognized[%s] = %v (defs=%v), want %v", checkSym, gotPresent, defs, tc.wantPresent)
			}
			if !tc.wantPresent {
				return
			}
			if dir != tc.wantDir {
				t.Fatalf("orientation = %v, want %v", dir, tc.wantDir)
			}
		})
	}
}

func TestVirtualClosuresUseProducerNamespace(t *testing.T) {
	bound, err := bindProducers([]backend.Producer{
		typescript.New(typescript.Options{Namespace: "ts"}),
		typescript.New(typescript.Options{Namespace: "app"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, namespace := range []string{"ts", "app"} {
		for _, name := range []string{"imports_reach", "calls_reach", "calls_or_refs_reach", "type_contains"} {
			sym := ast.PredicateSym{Symbol: namespace + "." + name, Arity: 2}
			if _, ok := bound.graph.virtualClosures[sym]; !ok {
				t.Errorf("%s is not eligible for virtual evaluation", sym)
			}
		}
	}
}

func TestVirtualRequiredOrderFixtures(t *testing.T) {
	reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}
	eligible := map[ast.PredicateSym]virtualClosureOrientation{
		reachSym: virtualRightRecursive,
	}

	commonPreamble := `
		Decl edge(A, B) descr [extensional()].
		Decl reach(A, B).
		reach(A, B) :- edge(A, B).
		reach(A, C) :- edge(A, B), reach(B, C).
		Decl sink(B) descr [extensional()].
		Decl root(A) descr [extensional()].
		Decl other(X) descr [extensional()].
		Decl owner(S, B) descr [extensional()].
		Decl use(S) descr [extensional()].
		Decl exported(A) descr [extensional()].
		Decl raw_derived(A) descr [extensional()].
		Decl derived(A).
		derived(A) :- raw_derived(A).
		Decl lintai.glob(Path, Pattern) descr [external(), mode('+', '+')].
	`

	cases := []struct {
		name        string
		ruleSrc     string
		headName    string
		counts      map[ast.PredicateSym]int
		wantVirtual bool
		wantOrder   []string
	}{
		{
			name:        "01_reach_then_sink",
			ruleSrc:     `Decl out(A, B). out(A, B) :- reach(A, B), sink(B).`,
			headName:    "out",
			counts:      map[ast.PredicateSym]int{{Symbol: "sink", Arity: 1}: 2},
			wantVirtual: true,
			wantOrder:   []string{"sink(B)", "reach(A,B)"},
		},
		{
			name:        "02_sink_then_reach",
			ruleSrc:     `Decl out(A, B). out(A, B) :- sink(B), reach(A, B).`,
			headName:    "out",
			counts:      map[ast.PredicateSym]int{{Symbol: "sink", Arity: 1}: 2},
			wantVirtual: true,
			wantOrder:   []string{"sink(B)", "reach(A,B)"},
		},
		{
			name:        "03_derived_then_reach",
			ruleSrc:     `Decl out(A, B). out(A, B) :- derived(A), reach(A, B).`,
			headName:    "out",
			counts:      map[ast.PredicateSym]int{},
			wantVirtual: true,
			wantOrder:   []string{"derived(A)", "reach(A,B)"},
		},
		{
			name:        "04_reach_then_derived",
			ruleSrc:     `Decl out(A, B). out(A, B) :- reach(A, B), derived(A).`,
			headName:    "out",
			counts:      map[ast.PredicateSym]int{},
			wantVirtual: true,
			wantOrder:   []string{"derived(A)", "reach(A,B)"},
		},
		{
			name:     "05_reach_other_sink",
			ruleSrc:  `Decl out(A, B, X). out(A, B, X) :- reach(A, B), other(X), sink(B).`,
			headName: "out",
			counts: map[ast.PredicateSym]int{
				{Symbol: "other", Arity: 1}: 1,
				{Symbol: "sink", Arity: 1}:  2,
			},
			wantVirtual: true,
			wantOrder:   []string{"sink(B)", "reach(A,B)", "other(X)"},
		},
		{
			name:     "06_reach_owner_use_two_hop_binder",
			ruleSrc:  `Decl out(A, B, S). out(A, B, S) :- reach(A, B), owner(S, B), use(S).`,
			headName: "out",
			counts: map[ast.PredicateSym]int{
				{Symbol: "owner", Arity: 2}: 50000,
				{Symbol: "use", Arity: 1}:   2,
			},
			wantVirtual: true,
			wantOrder:   []string{"use(S)", "owner(S,B)", "reach(A,B)"},
		},
		{
			name:     "07_root_reach_exported_filter_before_graph",
			ruleSrc:  `Decl out(A, B). out(A, B) :- root(A), reach(A, B), exported(A).`,
			headName: "out",
			counts: map[ast.PredicateSym]int{
				{Symbol: "root", Arity: 1}:     2,
				{Symbol: "exported", Arity: 1}: 500,
			},
			wantVirtual: true,
			wantOrder:   []string{"root(A)", "exported(A)", "reach(A,B)"},
		},
		{
			name:        "08_root_reach_then_reverse_membership",
			ruleSrc:     `Decl out(A, B). out(A, B) :- root(A), reach(A, B), reach(B, A).`,
			headName:    "out",
			counts:      map[ast.PredicateSym]int{{Symbol: "root", Arity: 1}: 1},
			wantVirtual: true,
			wantOrder:   []string{"root(A)", "reach(A,B)", "reach(B,A)"},
		},
		{
			name:        "09_constant_endpoint",
			ruleSrc:     `Decl out(B). out(B) :- reach("a", B).`,
			headName:    "out",
			counts:      map[ast.PredicateSym]int{},
			wantVirtual: true,
			wantOrder:   []string{`reach("a",B)`},
		},
		{
			name:     "far_end_binder_before_first_lookup",
			ruleSrc:  `Decl out(A, C). out(A, C) :- root(A), reach(A, B), reach(B, C), sink(C).`,
			headName: "out",
			counts: map[ast.PredicateSym]int{
				{Symbol: "root", Arity: 1}: 1,
				{Symbol: "sink", Arity: 1}: 2,
			},
			wantVirtual: true,
			wantOrder:   []string{"root(A)", "sink(C)", "reach(A,B)", "reach(B,C)"},
		},
		{
			name:     "far_end_binder_with_second_lookup_written_first",
			ruleSrc:  `Decl out(A, C). out(A, C) :- root(A), reach(B, C), reach(A, B), sink(C).`,
			headName: "out",
			counts: map[ast.PredicateSym]int{
				{Symbol: "root", Arity: 1}: 1,
				{Symbol: "sink", Arity: 1}: 2,
			},
			wantVirtual: true,
			wantOrder:   []string{"root(A)", "sink(C)", "reach(A,B)", "reach(B,C)"},
		},
		{
			name:     "far_end_binder_with_constant_root_and_far_end_filter",
			ruleSrc:  `Decl out(C). out(C) :- reach("a", B), reach(B, C), sink(C), other(C).`,
			headName: "out",
			counts: map[ast.PredicateSym]int{
				{Symbol: "sink", Arity: 1}:  2,
				{Symbol: "other", Arity: 1}: 5000,
			},
			wantVirtual: true,
			wantOrder:   []string{"sink(C)", "other(C)", `reach("a",B)`, "reach(B,C)"},
		},
		{
			name:     "far_end_binder_then_membership_check_before_first_search",
			ruleSrc:  `Decl out(A, C). out(A, C) :- root(A), reach(A, B), reach(B, C), sink(C), reach(C, "k").`,
			headName: "out",
			counts: map[ast.PredicateSym]int{
				{Symbol: "root", Arity: 1}: 1,
				{Symbol: "sink", Arity: 1}: 2,
			},
			wantVirtual: true,
			wantOrder:   []string{"root(A)", "sink(C)", `reach(C,"k")`, "reach(A,B)", "reach(B,C)"},
		},
		{
			name:     "large_far_end_binder_stays_last",
			ruleSrc:  `Decl out(A, C). out(A, C) :- root(A), sink(C), reach(A, B), reach(B, C).`,
			headName: "out",
			counts: map[ast.PredicateSym]int{
				{Symbol: "root", Arity: 1}: 1,
				{Symbol: "sink", Arity: 1}: 5000,
			},
			wantVirtual: true,
			wantOrder:   []string{"root(A)", "reach(A,B)", "reach(B,C)", "sink(C)"},
		},
		{
			name:        "unknown_far_end_binder_stays_last",
			ruleSrc:     `Decl out(A, C). out(A, C) :- root(A), derived(C), reach(A, B), reach(B, C).`,
			headName:    "out",
			counts:      map[ast.PredicateSym]int{{Symbol: "root", Arity: 1}: 1},
			wantVirtual: true,
			wantOrder:   []string{"root(A)", "reach(A,B)", "reach(B,C)", "derived(C)"},
		},
		{
			name:     "near_end_filter_does_not_move",
			ruleSrc:  `Decl out(A, B). out(A, B) :- root(A), reach(A, B), sink(B).`,
			headName: "out",
			counts: map[ast.PredicateSym]int{
				{Symbol: "root", Arity: 1}: 1,
				{Symbol: "sink", Arity: 1}: 2,
			},
			wantVirtual: true,
			wantOrder:   []string{"root(A)", "reach(A,B)", "sink(B)"},
		},
		{
			name:        "10_no_endpoint_binder_materialized",
			ruleSrc:     `Decl out(A, B, X). out(A, B, X) :- reach(A, B), other(X).`,
			headName:    "out",
			counts:      map[ast.PredicateSym]int{{Symbol: "other", Arity: 1}: 1},
			wantVirtual: false,
			wantOrder:   []string{"reach(A,B)", "other(X)"},
		},
		{
			name:        "11_barrier_blocks_sink_materialized",
			ruleSrc:     `Decl out(A, B). out(A, B) :- reach(A, B), lintai.glob(A, "*"), sink(B).`,
			headName:    "out",
			counts:      map[ast.PredicateSym]int{{Symbol: "sink", Arity: 1}: 2},
			wantVirtual: false,
			wantOrder:   []string{"reach(A,B)", `lintai.glob(A,"*")`, "sink(B)"},
		},
		{
			name: "12_recursive_clause_reach_before_seen_materialized",
			ruleSrc: `
				Decl seen(A).
				seen(A) :- root(A).
				seen(B) :- reach(A, B), seen(A).
			`,
			headName:    "seen",
			counts:      map[ast.PredicateSym]int{},
			wantVirtual: false,
			wantOrder:   []string{"reach(A,B)", "seen(A)"},
		},
		{
			name: "13_recursive_clause_seen_before_reach_virtual",
			ruleSrc: `
				Decl seen(A).
				seen(A) :- root(A).
				seen(B) :- seen(A), reach(A, B).
			`,
			headName:    "seen",
			counts:      map[ast.PredicateSym]int{},
			wantVirtual: true,
			wantOrder:   []string{"seen(A)", "reach(A,B)"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info, _, predToStratum := analyzeSnippet(t, commonPreamble+tc.ruleSrc)
			selected := selectVirtualClosures(info, predToStratum, nil, nil, eligible)
			_, gotVirtual := selected[reachSym]
			if gotVirtual != tc.wantVirtual {
				t.Fatalf("selected[%s] = %v, want %v", reachSym, gotVirtual, tc.wantVirtual)
			}

			planned := planJoinOrder(info, predToStratum, tc.counts, selected)
			var target ast.Clause
			found := false
			for _, c := range planned.info.Rules {
				if c.Head.Predicate.Symbol == tc.headName && clauseReferencesAny(c, map[ast.PredicateSym]struct{}{reachSym: {}}) {
					target = c
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("clause for %q referencing reach not found", tc.headName)
			}

			gotOrder := clausePremiseStrings(target)
			if !reflect.DeepEqual(gotOrder, tc.wantOrder) {
				t.Fatalf("order = %v, want %v", gotOrder, tc.wantOrder)
			}
		})
	}
}

func TestPlanMembershipSearch(t *testing.T) {
	reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}
	counts := map[ast.PredicateSym]int{
		{Symbol: "root", Arity: 1}: 2,
		{Symbol: "node", Arity: 1}: 100,
		{Symbol: "pair", Arity: 2}: 5,
		{Symbol: "kind", Arity: 2}: 200,
		{Symbol: "none", Arity: 1}: 0,
	}
	cases := []struct {
		name string
		rule string
		want membershipSearch
	}{
		{"negated_fewer_source_rows", `out(B) :- node(B), root(A), !reach(A, B).`, membershipFromSource},
		{"negated_fewer_target_rows", `out(A) :- node(A), root(B), !reach(A, B).`, membershipFromTarget},
		{"return_path_searches_from_first_endpoint", `out(B) :- root(A), reach(A, B), reach(B, A).`, membershipFromTarget},
		{"unknown_count_uses_earlier_premise", `out(B) :- derived(A), node(B), !reach(A, B).`, membershipFromSource},
		{"constant_target_beats_known_source", `out(A) :- root(A), reach(A, "x").`, membershipFromTarget},
		{"constant_filter_reduces_estimate", `out(A) :- node(A), kind(B, "x"), !reach(A, B).`, membershipFromTarget},
		{"bound_variable_reduces_estimate", `out(A) :- root(S), kind(S, B), node(A), !reach(A, B).`, membershipFromTarget},
		{"expression_is_bound_with_its_variables", `out(A) :- root(A), derived(B), reach(A, fn:string:concat(B, "x")).`, membershipFromSource},
		{"equality_with_constant", `out(B) :- node(B), A = "r", !reach(A, B).`, membershipFromSource},
		{"equality_keeps_estimate_of_other_side", `out(B) :- node(B), root(A), X = A, !reach(X, B).`, membershipFromSource},
		{"both_from_one_premise_uses_degree", `out(A) :- pair(A, B), reach(A, B).`, membershipByDegree},
		{"use_without_preference_does_not_vote", `
			out(A) :- pair(A, B), reach(A, B).
			out(B) :- root(A), node(B), !reach(A, B).
		`, membershipFromSource},
		{"use_after_empty_relation_does_not_vote", `
			out(B) :- root(A), node(B), !reach(A, B).
			out(A) :- none(S), root(B), node(A), !reach(A, B).
		`, membershipFromSource},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info, _, _ := analyzeSnippet(t, `
				Decl root(A) descr [extensional()].
				Decl node(A) descr [extensional()].
				Decl none(A) descr [extensional()].
				Decl pair(A, B) descr [extensional()].
				Decl kind(A, K) descr [extensional()].
				Decl reach(A, B) descr [extensional()].
				Decl derived(A).
				derived(A) :- root(A).
				Decl out(A).
			`+tc.rule)
			got := planMembershipSearch(info, map[ast.PredicateSym]struct{}{reachSym: {}}, counts).search[reachSym]
			if got != tc.want {
				t.Fatalf("membership search = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestSelectVirtualClosures(t *testing.T) {
	reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}
	reach2Sym := ast.PredicateSym{Symbol: "reach2", Arity: 2}
	reach3Sym := ast.PredicateSym{Symbol: "reach3", Arity: 2}

	eligibleSingle := map[ast.PredicateSym]virtualClosureOrientation{
		reachSym: virtualRightRecursive,
	}
	eligiblePair := map[ast.PredicateSym]virtualClosureOrientation{
		reachSym:  virtualRightRecursive,
		reach2Sym: virtualRightRecursive,
	}
	eligibleTriple := map[ast.PredicateSym]virtualClosureOrientation{
		reachSym:  virtualRightRecursive,
		reach2Sym: virtualRightRecursive,
		reach3Sym: virtualRightRecursive,
	}

	preamble := `
		Decl edge(A, B) descr [extensional()].
		Decl edge2(A, B) descr [extensional()].
		Decl edge3(A, B) descr [extensional()].
		Decl reach(A, B).
		reach(A, B) :- edge(A, B).
		reach(A, C) :- edge(A, B), reach(B, C).
		Decl reach2(A, B).
		reach2(A, B) :- edge2(A, B).
		reach2(A, C) :- edge2(A, B), reach2(B, C).
		Decl reach3(A, B).
		reach3(A, B) :- edge3(A, B).
		reach3(A, C) :- edge3(A, B), reach3(B, C).
		Decl root(A) descr [extensional()].
		Decl sink(B) descr [extensional()].
		Decl other(C) descr [extensional()].
		Decl box(P) descr [extensional()].
		Decl bad(Z) descr [extensional()].
		Decl weight(B, W) descr [extensional()].
		Decl lintai.glob(Path, Pattern) descr [external(), mode('+', '+')].
	`

	cases := []struct {
		name       string
		ruleSrc    string
		report     []string
		expect     []string
		eligible   map[ast.PredicateSym]virtualClosureOrientation
		wantResult []ast.PredicateSym
	}{
		{
			name:       "constant_target_endpoint",
			ruleSrc:    `Decl out(A). out(A) :- reach(A, "b").`,
			eligible:   eligibleSingle,
			wantResult: []ast.PredicateSym{reachSym},
		},
		{
			name:       "wildcard_unbound",
			ruleSrc:    `Decl out(A). out(A) :- reach(A, _).`,
			eligible:   eligibleSingle,
			wantResult: nil,
		},
		{
			name:       "wildcard_other_endpoint_bound",
			ruleSrc:    `Decl out(A). out(A) :- root(A), reach(A, _).`,
			eligible:   eligibleSingle,
			wantResult: []ast.PredicateSym{reachSym},
		},
		{
			name:       "repeated_unbound_variable",
			ruleSrc:    `Decl out(A). out(A) :- reach(A, A).`,
			eligible:   eligibleSingle,
			wantResult: nil,
		},
		{
			name:       "repeated_bound_variable",
			ruleSrc:    `Decl out(A). out(A) :- root(A), reach(A, A).`,
			eligible:   eligibleSingle,
			wantResult: []ast.PredicateSym{reachSym},
		},
		{
			name:       "negated_reach_bound",
			ruleSrc:    `Decl out(A, B). out(A, B) :- root(A), sink(B), !reach(A, B).`,
			eligible:   eligibleSingle,
			wantResult: []ast.PredicateSym{reachSym},
		},
		{
			name:       "negation_supplies_no_binding",
			ruleSrc:    `Decl out(A, B). out(A, B) :- !sink(A), reach(A, B).`,
			eligible:   eligibleSingle,
			wantResult: nil,
		},
		{
			name:       "two_mutually_unbound_same_closure",
			ruleSrc:    `Decl out(A, C). out(A, C) :- reach(A, B), reach(B, C).`,
			eligible:   eligibleSingle,
			wantResult: nil,
		},
		{
			name:       "mutually_unbound_pair_with_filter_keeps_bound_third_closure",
			ruleSrc:    `Decl out(A, B, C, D, E). out(A, B, C, D, E) :- reach(A, B), reach2(B, C), !other(C), reach3(D, E), root(D).`,
			eligible:   eligibleTriple,
			wantResult: []ast.PredicateSym{reach3Sym},
		},
		{
			name:       "bound_graph_atom_binds_next_graph_atom",
			ruleSrc:    `Decl out(A, C). out(A, C) :- root(A), reach(A, B), reach2(B, C).`,
			eligible:   eligiblePair,
			wantResult: []ast.PredicateSym{reachSym, reach2Sym},
		},
		{
			name:       "binding_kept_across_barrier",
			ruleSrc:    `Decl out(A, B). out(A, B) :- root(A), lintai.glob(A, "*"), reach(A, B).`,
			eligible:   eligibleSingle,
			wantResult: []ast.PredicateSym{reachSym},
		},
		{
			name:       "trailing_filter_after_compound_barrier_keeps_earlier_segment_virtual",
			ruleSrc:    `Decl out(A, B, Z). out(A, B, Z) :- reach(A, B), root(A), box(fn:pair(Z, 1)), !bad(Z).`,
			eligible:   eligibleSingle,
			wantResult: []ast.PredicateSym{reachSym},
		},
		{
			name:       "transform_row_local_bound_prefix",
			ruleSrc:    `Decl out(A, C). out(A, C) :- root(A), reach(A, B) |> let C = fn:plus(B, 1).`,
			eligible:   eligibleSingle,
			wantResult: []ast.PredicateSym{reachSym},
		},
		{
			name:       "transform_row_local_unbound_prefix",
			ruleSrc:    `Decl out(A, C). out(A, C) :- reach(A, B), root(A) |> let C = fn:plus(B, 1).`,
			eligible:   eligibleSingle,
			wantResult: nil,
		},
		{
			name:       "fn_collect_downstream_direct",
			ruleSrc:    `Decl out(A, L). out(A, L) :- root(A), reach(A, B) |> do fn:group_by(A), let L = fn:collect(B).`,
			eligible:   eligibleSingle,
			wantResult: nil,
		},
		{
			name: "fn_collect_downstream_indirect",
			ruleSrc: `
				Decl mid(A, B).
				mid(A, B) :- root(A), reach(A, B).
				Decl out(A, L).
				out(A, L) :- mid(A, B) |> do fn:group_by(A), let L = fn:collect(B).
			`,
			eligible:   eligibleSingle,
			wantResult: nil,
		},
		{
			name:       "fn_float_sum_downstream_rejected",
			ruleSrc:    `Decl out(A, S). out(A, S) :- root(A), reach(A, B), weight(B, W) |> do fn:group_by(A), let S = fn:float:sum(W).`,
			eligible:   eligibleSingle,
			wantResult: nil,
		},
		{
			name:       "fn_count_downstream_allowed",
			ruleSrc:    `Decl out(A, N). out(A, N) :- root(A), reach(A, B) |> do fn:group_by(A), let N = fn:count().`,
			eligible:   eligibleSingle,
			wantResult: []ast.PredicateSym{reachSym},
		},
		{
			name:       "fn_sum_int_downstream_allowed",
			ruleSrc:    `Decl out(A, S). out(A, S) :- root(A), reach(A, B), weight(B, W) |> do fn:group_by(A), let S = fn:sum(W).`,
			eligible:   eligibleSingle,
			wantResult: []ast.PredicateSym{reachSym},
		},
		{
			name:       "directly_reported_closure_rejected",
			ruleSrc:    `Decl out(A, B). out(A, B) :- root(A), reach(A, B).`,
			report:     []string{"reach"},
			eligible:   eligibleSingle,
			wantResult: nil,
		},
		{
			name:       "expect_non_empty_only_eligible",
			ruleSrc:    ``,
			expect:     []string{"reach"},
			eligible:   eligibleSingle,
			wantResult: []ast.PredicateSym{reachSym},
		},
		{
			name:       "unused_closure_omitted",
			ruleSrc:    `Decl out(A). out(A) :- root(A).`,
			eligible:   eligibleSingle,
			wantResult: nil,
		},
		{
			name: "mixed_selective_and_unbound_clauses_demotes_symbol",
			ruleSrc: `
				Decl a(A, B).
				a(A, B) :- root(A), reach(A, B).
				Decl b(A, B).
				b(A, B) :- reach(A, B).
			`,
			eligible:   eligibleSingle,
			wantResult: nil,
		},
		{
			name: "solo_pruning_demotes_unbound_closure_so_materialized_closure_binds_other",
			ruleSrc: `
				Decl a(A, B).
				a(A, B) :- reach(A, B).
				Decl b(A, C).
				b(A, C) :- reach(A, B), reach2(B, C).
			`,
			eligible:   eligiblePair,
			wantResult: []ast.PredicateSym{reach2Sym},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info, _, predToStratum := analyzeSnippet(t, preamble+tc.ruleSrc)
			var reportDecls []ast.Decl
			for _, name := range tc.report {
				sym, ok := findSym(info.Decls, name)
				if !ok {
					t.Fatalf("report predicate %q not declared", name)
				}
				reportDecls = append(reportDecls, *info.Decls[sym])
			}
			var expectSyms []ast.PredicateSym
			for _, name := range tc.expect {
				sym, ok := findSym(info.Decls, name)
				if !ok {
					t.Fatalf("expect predicate %q not declared", name)
				}
				expectSyms = append(expectSyms, sym)
			}

			got := selectVirtualClosures(info, predToStratum, reportDecls, expectSyms, tc.eligible)
			want := make(map[ast.PredicateSym]struct{}, len(tc.wantResult))
			for _, s := range tc.wantResult {
				want[s] = struct{}{}
			}
			if len(got) != len(want) {
				t.Fatalf("selected = %v, want %v", got, want)
			}
			for s := range want {
				if _, ok := got[s]; !ok {
					t.Fatalf("selected = %v, missing %s", got, s)
				}
			}
		})
	}
}

package engine

import (
	"reflect"
	"strings"
	"testing"

	mangleanalysis "codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/parse"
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

func buildSingleUnitGraphFromSnippet(t *testing.T, src string, closureSym ast.PredicateSym, baseEdges []ast.PredicateSym) *catalogGraph {
	t.Helper()
	info, strata, predToStratum := analyzeSnippet(t, src)
	baseDeps := make(map[ast.PredicateSym]struct{}, len(baseEdges))
	for _, e := range baseEdges {
		baseDeps[e] = struct{}{}
	}
	unitID := formatUnitID([]ast.PredicateSym{closureSym})
	unit := &catalogSCCUnit{
		id:            unitID,
		preds:         []ast.PredicateSym{closureSym},
		predSet:       map[ast.PredicateSym]struct{}{closureSym: {}},
		info:          info,
		strata:        strata,
		predToStratum: predToStratum,
		recursive:     true,
		baseDeps:      baseDeps,
	}
	return &catalogGraph{
		units:      map[string]*catalogSCCUnit{unitID: unit},
		predToUnit: map[ast.PredicateSym]*catalogSCCUnit{closureSym: unit},
	}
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
		buildGraph  func(t *testing.T) *catalogGraph
		specs       []virtualClosureSpec
		wantPresent bool
		wantSym     ast.PredicateSym
		wantEdges   []ast.PredicateSym
		wantDir     virtualClosureOrientation
	}{
		{
			name: "right_recursive_base_edge",
			buildGraph: func(t *testing.T) *catalogGraph {
				return buildTestCatalogGraphFromSource(t, "demo", baseDecls, `
					Decl reach(A, B).
					reach(A, B) :- edge(A, B).
					reach(A, C) :- edge(A, B), reach(B, C).
				`)
			},
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoEdge}}},
			wantPresent: true,
			wantSym:     demoReach,
			wantEdges:   []ast.PredicateSym{demoEdge},
			wantDir:     virtualRightRecursive,
		},
		{
			name: "left_recursive_catalog_unit_edge",
			buildGraph: func(t *testing.T) *catalogGraph {
				return buildTestCatalogGraphFromSource(t, "demo", baseDecls, `
					Decl calls(Owner, Callee).
					calls(O, C) :- site_owner(S, O), call_edge(S, C).
					Decl reach(Owner, Callee).
					reach(A, B) :- calls(A, B).
					reach(A, C) :- reach(A, B), calls(B, C).
				`)
			},
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoCalls}}},
			wantPresent: true,
			wantSym:     demoReach,
			wantEdges:   []ast.PredicateSym{demoCalls},
			wantDir:     virtualLeftRecursive,
		},
		{
			name: "renamed_variables_and_swapped_clause_and_premise_order",
			buildGraph: func(t *testing.T) *catalogGraph {
				return buildTestCatalogGraphFromSource(t, "demo", baseDecls, `
					Decl reach(Src, Dst).
					reach(X, Z) :- reach(Y, Z), edge(X, Y).
					reach(P, Q) :- edge(P, Q).
				`)
			},
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoEdge}}},
			wantPresent: true,
			wantSym:     demoReach,
			wantEdges:   []ast.PredicateSym{demoEdge},
			wantDir:     virtualRightRecursive,
		},
		{
			name: "four_clause_union_form",
			buildGraph: func(t *testing.T) *catalogGraph {
				return buildTestCatalogGraphFromSource(t, "demo", baseDecls, `
					Decl calls(O, C).
					calls(O, C) :- site_owner(S, O), call_edge(S, C).
					Decl refs(O, T).
					refs(O, T) :- site_owner(S, O), fn_ref(S, T).
					Decl reach(O, T).
					reach(A, C) :- refs(A, B), reach(B, C).
					reach(A, B) :- calls(A, B).
					reach(A, C) :- calls(A, B), reach(B, C).
					reach(A, B) :- refs(A, B).
				`)
			},
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoCalls, demoRefs}}},
			wantPresent: true,
			wantSym:     demoReach,
			wantEdges:   []ast.PredicateSym{demoCalls, demoRefs},
			wantDir:     virtualRightRecursive,
		},
		{
			name: "reject_wrong_name_not_in_spec",
			buildGraph: func(t *testing.T) *catalogGraph {
				return buildTestCatalogGraphFromSource(t, "demo", baseDecls, `
					Decl reach(A, B).
					reach(A, B) :- edge(A, B).
					reach(A, C) :- edge(A, B), reach(B, C).
				`)
			},
			specs:       []virtualClosureSpec{{symbol: sym("demo.other_reach"), edges: []ast.PredicateSym{demoEdge}}},
			wantPresent: false,
		},
		{
			name: "reject_wrong_edge_predicate",
			buildGraph: func(t *testing.T) *catalogGraph {
				return buildTestCatalogGraphFromSource(t, "demo", baseDecls, `
					Decl reach(A, B).
					reach(A, B) :- other_edge(A, B).
					reach(A, C) :- other_edge(A, B), reach(B, C).
				`)
			},
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoEdge}}},
			wantPresent: false,
		},
		{
			name: "reject_reversed_edge_orientation",
			buildGraph: func(t *testing.T) *catalogGraph {
				return buildTestCatalogGraphFromSource(t, "demo", baseDecls, `
					Decl reach(A, B).
					reach(A, B) :- edge(B, A).
					reach(A, C) :- edge(B, A), reach(B, C).
				`)
			},
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoEdge}}},
			wantPresent: false,
		},
		{
			name: "reject_mixed_recursion_directions_in_union",
			buildGraph: func(t *testing.T) *catalogGraph {
				return buildTestCatalogGraphFromSource(t, "demo", baseDecls, `
					Decl calls(O, C).
					calls(O, C) :- site_owner(S, O), call_edge(S, C).
					Decl refs(O, T).
					refs(O, T) :- site_owner(S, O), fn_ref(S, T).
					Decl reach(O, T).
					reach(A, B) :- calls(A, B).
					reach(A, B) :- refs(A, B).
					reach(A, C) :- calls(A, B), reach(B, C).
					reach(A, C) :- reach(A, B), refs(B, C).
				`)
			},
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoCalls, demoRefs}}},
			wantPresent: false,
		},
		{
			name: "reject_repeated_variable_in_head",
			buildGraph: func(t *testing.T) *catalogGraph {
				return buildTestCatalogGraphFromSource(t, "demo", baseDecls, `
					Decl reach(A, B).
					reach(A, A) :- edge(A, A).
					reach(A, C) :- edge(A, B), reach(B, C).
				`)
			},
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoEdge}}},
			wantPresent: false,
		},
		{
			name: "reject_extra_premise",
			buildGraph: func(t *testing.T) *catalogGraph {
				return buildTestCatalogGraphFromSource(t, "demo", baseDecls, `
					Decl reach(A, B).
					reach(A, B) :- edge(A, B), flag(A).
					reach(A, C) :- edge(A, B), reach(B, C).
				`)
			},
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoEdge}}},
			wantPresent: false,
		},
		{
			name: "reject_transform_in_clause",
			buildGraph: func(t *testing.T) *catalogGraph {
				return buildSingleUnitGraphFromSnippet(t, `
					Decl edge(A, B) descr [extensional()].
					Decl reach(A, B).
					reach(A, C) :- edge(A, B) |> let C = fn:plus(B, 0).
					reach(A, C) :- edge(A, B), reach(B, C).
				`, sym("reach"), []ast.PredicateSym{sym("edge")})
			},
			specs:       []virtualClosureSpec{{symbol: sym("reach"), edges: []ast.PredicateSym{sym("edge")}}},
			wantPresent: false,
		},
		{
			name: "reject_temporal_and_head_time",
			buildGraph: func(t *testing.T) *catalogGraph {
				return buildSingleUnitGraphFromSnippet(t, `
					Decl edge(A, B) temporal descr [extensional()].
					Decl reach(A, B) temporal.
					reach(A, B)@[T] :- edge(A, B)@[T].
					reach(A, C)@[T] :- edge(A, B)@[T], reach(B, C)@[T].
				`, sym("reach"), []ast.PredicateSym{sym("edge")})
			},
			specs:       []virtualClosureSpec{{symbol: sym("reach"), edges: []ast.PredicateSym{sym("edge")}}},
			wantPresent: false,
		},
		{
			name: "reject_special_lintai_predicate",
			buildGraph: func(t *testing.T) *catalogGraph {
				return buildSingleUnitGraphFromSnippet(t, `
					Decl edge(A, B) descr [extensional()].
					Decl lintai.reach(A, B).
					lintai.reach(A, B) :- edge(A, B).
					lintai.reach(A, C) :- edge(A, B), lintai.reach(B, C).
				`, sym("lintai.reach"), []ast.PredicateSym{sym("edge")})
			},
			specs:       []virtualClosureSpec{{symbol: sym("lintai.reach"), edges: []ast.PredicateSym{sym("edge")}}},
			wantPresent: false,
		},
		{
			name: "reject_multi_predicate_scc_unit",
			buildGraph: func(t *testing.T) *catalogGraph {
				return buildTestCatalogGraphFromSource(t, "demo", baseDecls, `
					Decl reach(A, B).
					Decl peer(A, B).
					reach(A, B) :- edge(A, B).
					reach(A, C) :- edge(A, B), peer(B, C).
					peer(A, B) :- reach(A, B).
				`)
			},
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoEdge}}},
			wantPresent: false,
		},
		{
			name: "reject_initial_facts",
			buildGraph: func(t *testing.T) *catalogGraph {
				return buildSingleUnitGraphFromSnippet(t, `
					Decl edge(A, B) descr [extensional()].
					Decl reach(A, B).
					reach("a", "b").
					reach(A, B) :- edge(A, B).
					reach(A, C) :- edge(A, B), reach(B, C).
				`, sym("reach"), []ast.PredicateSym{sym("edge")})
			},
			specs:       []virtualClosureSpec{{symbol: sym("reach"), edges: []ast.PredicateSym{sym("edge")}}},
			wantPresent: false,
		},
		{
			name: "reject_non_plain_moded_decl",
			buildGraph: func(t *testing.T) *catalogGraph {
				return buildSingleUnitGraphFromSnippet(t, `
					Decl edge(A, B) descr [extensional()].
					Decl reach(A, B) descr [mode('+', '-')].
					reach(A, B) :- edge(A, B).
					reach(A, C) :- edge(A, B), reach(B, C).
				`, sym("reach"), []ast.PredicateSym{sym("edge")})
			},
			specs:       []virtualClosureSpec{{symbol: sym("reach"), edges: []ast.PredicateSym{sym("edge")}}},
			wantPresent: false,
		},
		{
			name: "reject_depended_on_by_another_catalog_unit",
			buildGraph: func(t *testing.T) *catalogGraph {
				return buildTestCatalogGraphFromSource(t, "demo", baseDecls, `
					Decl reach(A, B).
					reach(A, B) :- edge(A, B).
					reach(A, C) :- edge(A, B), reach(B, C).
					Decl wrapper(A, B).
					wrapper(A, B) :- reach(A, B), flag(A).
				`)
			},
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{demoEdge}}},
			wantPresent: false,
		},
		{
			name: "reject_uncompleted_non_catalog_edge",
			buildGraph: func(t *testing.T) *catalogGraph {
				// edge_t uses a transform so buildCatalogGraph excludes it; reach then has no completed catalog edge.
				return buildTestCatalogGraphFromSource(t, "demo", baseDecls, `
					Decl edge_t(A, B).
					edge_t(A, C) :- edge(A, B) |> let C = fn:plus(B, 0).
					Decl reach(A, B).
					reach(A, B) :- edge_t(A, B).
					reach(A, C) :- edge_t(A, B), reach(B, C).
				`)
			},
			specs:       []virtualClosureSpec{{symbol: demoReach, edges: []ast.PredicateSym{sym("demo.edge_t")}}},
			wantPresent: false,
		},
		{
			name: "reject_edge_that_is_another_virtual_closure",
			buildGraph: func(t *testing.T) *catalogGraph {
				// Synthetic graph with two independent-looking closures where outer's edge is inner
				// without unitDeps wired, exercising the post-pass virtual-edge guard directly.
				g1 := buildSingleUnitGraphFromSnippet(t, `
					Decl edge(A, B) descr [extensional()].
					Decl inner(A, B).
					inner(A, B) :- edge(A, B).
					inner(A, C) :- edge(A, B), inner(B, C).
				`, sym("inner"), []ast.PredicateSym{sym("edge")})
				g2 := buildSingleUnitGraphFromSnippet(t, `
					Decl inner(A, B).
					Decl outer(A, B).
					outer(A, B) :- inner(A, B).
					outer(A, C) :- inner(A, B), outer(B, C).
				`, sym("outer"), nil)
				innerUnit := g1.predToUnit[sym("inner")]
				outerUnit := g2.predToUnit[sym("outer")]
				outerUnit.unitDeps = []string{innerUnit.id}
				// Omit outerUnit from graph.units so dependedOn does not prune inner,
				// then verify outer cannot be recognized with virtual edge inner.
				return &catalogGraph{
					units: map[string]*catalogSCCUnit{
						innerUnit.id: innerUnit,
					},
					predToUnit: map[ast.PredicateSym]*catalogSCCUnit{
						sym("inner"): innerUnit,
						sym("outer"): outerUnit,
					},
				}
			},
			specs: []virtualClosureSpec{
				{symbol: sym("inner"), edges: []ast.PredicateSym{sym("edge")}},
				{symbol: sym("outer"), edges: []ast.PredicateSym{sym("inner")}},
			},
			wantPresent: false,
			wantSym:     sym("outer"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			graph := tc.buildGraph(t)
			defs := recognizeVirtualClosures(graph, tc.specs)
			checkSym := tc.wantSym
			if checkSym.Symbol == "" && len(tc.specs) > 0 {
				checkSym = tc.specs[0].symbol
			}
			def, gotPresent := defs[checkSym]
			if gotPresent != tc.wantPresent {
				t.Fatalf("recognized[%s] = %v (defs=%v), want %v", checkSym, gotPresent, defs, tc.wantPresent)
			}
			if !tc.wantPresent {
				return
			}
			if def.symbol != tc.wantSym {
				t.Fatalf("symbol = %s, want %s", def.symbol, tc.wantSym)
			}
			if !reflect.DeepEqual(def.edges, tc.wantEdges) {
				t.Fatalf("edges = %v, want %v", def.edges, tc.wantEdges)
			}
			if def.orientation != tc.wantDir {
				t.Fatalf("orientation = %v, want %v", def.orientation, tc.wantDir)
			}
		})
	}
}

func TestRecognizeVirtualClosuresRealTypeScriptCatalog(t *testing.T) {
	catalog, schemaDecls := typeScriptCatalogForTest(t)
	graph := buildCatalogGraph(catalog, schemaDecls)

	defs := recognizeVirtualClosures(graph, prototypeVirtualClosures)
	callsReach := ast.PredicateSym{Symbol: "ts.calls_reach", Arity: 2}
	calls := ast.PredicateSym{Symbol: "ts.calls", Arity: 2}

	if len(defs) != 1 {
		t.Fatalf("prototype recognized %d closures (%v), want 1", len(defs), defs)
	}
	def, ok := defs[callsReach]
	if !ok {
		t.Fatalf("expected %s to be recognized in TypeScript catalog", callsReach)
	}
	if !reflect.DeepEqual(def.edges, []ast.PredicateSym{calls}) {
		t.Fatalf("edges = %v, want [%s]", def.edges, calls)
	}
	if def.orientation != virtualRightRecursive {
		t.Fatalf("orientation = %v, want virtualRightRecursive", def.orientation)
	}

	stage1Specs := []virtualClosureSpec{
		{
			symbol: ast.PredicateSym{Symbol: "ts.imports_reach", Arity: 2},
			edges:  []ast.PredicateSym{{Symbol: "ts.module_imports", Arity: 2}},
		},
		{
			symbol: callsReach,
			edges:  []ast.PredicateSym{calls},
		},
		{
			symbol: ast.PredicateSym{Symbol: "ts.calls_or_refs_reach", Arity: 2},
			edges: []ast.PredicateSym{
				calls,
				{Symbol: "ts.references", Arity: 2},
			},
		},
		{
			symbol: ast.PredicateSym{Symbol: "ts.type_contains", Arity: 2},
			edges:  []ast.PredicateSym{{Symbol: "ts.type_child", Arity: 2}},
		},
	}
	stage1Defs := recognizeVirtualClosures(graph, stage1Specs)
	if len(stage1Defs) != len(stage1Specs) {
		t.Fatalf("stage 1 recognized %d closures (%v), want %d", len(stage1Defs), stage1Defs, len(stage1Specs))
	}
	for _, spec := range stage1Specs {
		got, exists := stage1Defs[spec.symbol]
		if !exists {
			t.Fatalf("stage 1 closure %s not recognized", spec.symbol)
		}
		if !reflect.DeepEqual(got.edges, spec.edges) || got.orientation != virtualRightRecursive {
			t.Fatalf("stage 1 closure %s = %+v, want edges=%v right-recursive", spec.symbol, got, spec.edges)
		}
	}
}

func assertNoUnboundVirtualLookups(t *testing.T, clause ast.Clause, info *mangleanalysis.ProgramInfo, virtualSet map[ast.PredicateSym]struct{}) {
	t.Helper()
	bound := make(map[ast.Variable]struct{})
	for i, premise := range clause.Premises {
		switch p := premise.(type) {
		case ast.Atom:
			if _, isVirt := virtualSet[p.Predicate]; isVirt {
				if !isVirtualLookupBound(p, bound) {
					t.Fatalf("premise %d (%s) is unbound with bound=%v in planned clause %s", i, p, bound, clause)
				}
				addAtomBoundVars(p, bound)
			} else if isOrdinaryRelationalAtom(p, info) {
				addAtomBoundVars(p, bound)
			} else {
				advanceBoundThroughBarrier(p, info, bound)
			}
		case ast.NegAtom:
			if _, isVirt := virtualSet[p.Atom.Predicate]; isVirt {
				if !isVirtualLookupBound(p.Atom, bound) {
					t.Fatalf("negated premise %d (%s) is unbound with bound=%v in planned clause %s", i, p, bound, clause)
				}
			}
		case ast.Eq:
			advanceBoundThroughBarrier(p, info, bound)
		}
	}
}

func TestVirtualRequiredOrderFixtures(t *testing.T) {
	reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}
	edgeSym := ast.PredicateSym{Symbol: "edge", Arity: 2}
	eligible := map[ast.PredicateSym]virtualClosureDef{
		reachSym: {
			symbol:      reachSym,
			edges:       []ast.PredicateSym{edgeSym},
			orientation: virtualRightRecursive,
		},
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
		wantLookups []virtualLookupKind // optional check on reach lookups in execution order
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
			wantLookups: []virtualLookupKind{virtualLookupForward, virtualLookupMembership},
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
			info, strata, predToStratum := analyzeSnippet(t, commonPreamble+tc.ruleSrc)
			selected := selectVirtualClosures(info, strata, predToStratum, nil, nil, eligible)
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

			if gotVirtual {
				assertNoUnboundVirtualLookups(t, target, planned.info, selected)
			}

			if len(tc.wantLookups) > 0 {
				bound := make(map[ast.Variable]struct{})
				var gotLookups []virtualLookupKind
				for _, p := range target.Premises {
					if atom, ok := p.(ast.Atom); ok {
						if atom.Predicate == reachSym {
							gotLookups = append(gotLookups, classifyVirtualLookup(atom, bound))
						}
						addAtomBoundVars(atom, bound)
					}
				}
				if !reflect.DeepEqual(gotLookups, tc.wantLookups) {
					t.Fatalf("reach lookup kinds = %v, want %v", gotLookups, tc.wantLookups)
				}
			}
		})
	}
}

func TestSelectVirtualClosures(t *testing.T) {
	reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}
	reach2Sym := ast.PredicateSym{Symbol: "reach2", Arity: 2}
	edgeSym := ast.PredicateSym{Symbol: "edge", Arity: 2}
	edge2Sym := ast.PredicateSym{Symbol: "edge2", Arity: 2}

	eligibleSingle := map[ast.PredicateSym]virtualClosureDef{
		reachSym: {symbol: reachSym, edges: []ast.PredicateSym{edgeSym}, orientation: virtualRightRecursive},
	}
	eligiblePair := map[ast.PredicateSym]virtualClosureDef{
		reachSym:  {symbol: reachSym, edges: []ast.PredicateSym{edgeSym}, orientation: virtualRightRecursive},
		reach2Sym: {symbol: reach2Sym, edges: []ast.PredicateSym{edge2Sym}, orientation: virtualRightRecursive},
	}

	preamble := `
		Decl edge(A, B) descr [extensional()].
		Decl edge2(A, B) descr [extensional()].
		Decl reach(A, B).
		reach(A, B) :- edge(A, B).
		reach(A, C) :- edge(A, B), reach(B, C).
		Decl reach2(A, B).
		reach2(A, B) :- edge2(A, B).
		reach2(A, C) :- edge2(A, B), reach2(B, C).
		Decl root(A) descr [extensional()].
		Decl sink(B) descr [extensional()].
		Decl weight(B, W) descr [extensional()].
		Decl lintai.glob(Path, Pattern) descr [external(), mode('+', '+')].
	`

	cases := []struct {
		name       string
		ruleSrc    string
		report     []string
		expect     []string
		eligible   map[ast.PredicateSym]virtualClosureDef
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
			name:       "two_mutually_unbound_distinct_closures",
			ruleSrc:    `Decl out(A, C). out(A, C) :- reach(A, B), reach2(B, C).`,
			eligible:   eligiblePair,
			wantResult: nil,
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
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info, strata, predToStratum := analyzeSnippet(t, preamble+tc.ruleSrc)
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

			got := selectVirtualClosures(info, strata, predToStratum, reportDecls, expectSyms, tc.eligible)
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

			// Verify every clause referencing a selected closure has no unbound lookup after join ordering.
			if len(got) > 0 {
				planned := planJoinOrder(info, predToStratum, nil, got)
				for _, clause := range planned.info.Rules {
					if _, isOwn := got[clause.Head.Predicate]; isOwn {
						continue
					}
					if !clauseReferencesAny(clause, got) {
						continue
					}
					assertNoUnboundVirtualLookups(t, clause, planned.info, got)
				}
			}
		})
	}
}

func TestSelectVirtualClosuresUnusedClosureOmitted(t *testing.T) {
	reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}
	edgeSym := ast.PredicateSym{Symbol: "edge", Arity: 2}
	eligible := map[ast.PredicateSym]virtualClosureDef{
		reachSym: {symbol: reachSym, edges: []ast.PredicateSym{edgeSym}, orientation: virtualRightRecursive},
	}
	info, strata, predToStratum := analyzeSnippet(t, strings.TrimSpace(`
		Decl edge(A, B) descr [extensional()].
		Decl reach(A, B).
		reach(A, B) :- edge(A, B).
		reach(A, C) :- edge(A, B), reach(B, C).
		Decl root(A) descr [extensional()].
		Decl out(A).
		out(A) :- root(A).
	`))
	got := selectVirtualClosures(info, strata, predToStratum, nil, nil, eligible)
	if len(got) != 0 {
		t.Fatalf("expected unused closure to be omitted, got %v", got)
	}
}

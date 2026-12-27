package engine

import (
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"codeberg.org/TauCeti/mangle-go/parse"
	"github.com/bigbizze/lintai/backend"
	"github.com/bigbizze/lintai/facts"
	"github.com/bigbizze/lintai/runtime"
)

type spyReadStore struct {
	factstore.ReadOnlyFactStore
	getCalls      atomic.Int64
	containsCalls atomic.Int64
	estimateCalls atomic.Int64
	listCalls     atomic.Int64
}

func (s *spyReadStore) GetFacts(query ast.Atom, cb func(ast.Atom) error) error {
	s.getCalls.Add(1)
	return s.ReadOnlyFactStore.GetFacts(query, cb)
}

func (s *spyReadStore) Contains(atom ast.Atom) bool {
	s.containsCalls.Add(1)
	return s.ReadOnlyFactStore.Contains(atom)
}

func (s *spyReadStore) EstimateFactCount() int {
	s.estimateCalls.Add(1)
	return s.ReadOnlyFactStore.EstimateFactCount()
}

func (s *spyReadStore) ListPredicates() []ast.PredicateSym {
	s.listCalls.Add(1)
	return s.ReadOnlyFactStore.ListPredicates()
}

func TestPrepareProgramRejectsFunDepsAndMergePredicates(t *testing.T) {
	catalog, schemaDecls := typeScriptCatalogForTest(t)

	cases := []struct {
		name string
		text string
	}{
		{
			name: "fundep_only",
			text: `
				Decl best(K, V) descr [fundep([K], [V])].
				best(M, F) :- ts.module_path(M, F).
				Decl violation(M, F).
				violation(M, F) :- best(M, F).
			`,
		},
		{
			name: "fundep_and_merge",
			text: `
				Decl pick(A, B, Out).
				pick(A, B, A) :- ts.module_path(_, A), ts.module_path(_, B).
				Decl best(K, V) descr [fundep([K], [V]), merge([V], "pick")].
				best(M, F) :- ts.module_path(M, F).
				Decl violation(M, F).
				violation(M, F) :- best(M, F).
			`,
		},
		{
			name: "merge_only",
			text: `
				Decl pick(A, B, Out).
				pick(A, B, A) :- ts.module_path(_, A), ts.module_path(_, B).
				Decl best(K, V) descr [merge([V], "pick")].
				best(M, F) :- ts.module_path(M, F).
				Decl violation(M, F).
				violation(M, F) :- best(M, F).
			`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, perr := prepareProgram(catalog, schemaDecls, nil, []string{"ts"}, runtime.ProgramOutput{Text: tc.text}, []string{"violation"}, nil, nil, nil)
			if perr == nil {
				t.Fatalf("expected program_analysis error for %s, got nil", tc.name)
			}
			if perr.phase != "program_analysis" {
				t.Fatalf("phase = %q, want program_analysis (err=%v)", perr.phase, perr)
			}
			if !strings.Contains(perr.Error(), "fundep") && !strings.Contains(perr.Error(), "merge") {
				t.Fatalf("error = %q, want mention of fundep/merge", perr.Error())
			}
		})
	}

	t.Run("namespaced_prelude_fundep_reports_qualified_name", func(t *testing.T) {
		unit, err := parse.Unit(strings.NewReader(`
Package demo!
Decl item(K, V) descr [extensional()].
Decl best(K, V) descr [fundep([K], [V])].
best(K, V) :- item(K, V).
`))
		if err != nil {
			t.Fatal(err)
		}
		decls := make(map[ast.PredicateSym]ast.Decl)
		for _, decl := range unit.Decls {
			if isPackageDecl(decl) {
				continue
			}
			key := ast.PredicateSym{Symbol: "demo." + decl.DeclaredAtom.Predicate.Symbol, Arity: decl.DeclaredAtom.Predicate.Arity}
			cp := decl
			cp.DeclaredAtom.Predicate = key
			decls[key] = cp
		}
		_, perr := prepareProgram([]parse.SourceUnit{unit}, decls, nil, []string{"demo"}, runtime.ProgramOutput{Text: `
			Decl violation(K, V).
			violation(K, V) :- demo.best(K, V).
		`}, []string{"violation"}, nil, nil, nil)
		if perr == nil {
			t.Fatal("expected program_analysis error for namespaced fundep, got nil")
		}
		if perr.phase != "program_analysis" || !strings.Contains(perr.Error(), "demo.best") {
			t.Fatalf("got (%s, %q), want program_analysis mentioning demo.best", perr.phase, perr.Error())
		}
	})
}

func TestRoutedFactStoreExclusiveOwnershipAndNoRemove(t *testing.T) {
	baseRaw := factstore.NewMultiIndexedArrayInMemoryStore()
	baseRaw.Add(ast.NewAtom("base_a", ast.String("x")))
	baseRaw.Add(ast.NewAtom("hidden_base", ast.String("secret")))

	sharedRaw := factstore.NewMultiIndexedArrayInMemoryStore()
	sharedRaw.Add(ast.NewAtom("shared_p", ast.String("s1")))
	sharedRaw.Add(ast.NewAtom("shared_p", ast.String("s2")))

	baseSpy := &spyReadStore{ReadOnlyFactStore: baseRaw}
	sharedSpy := &spyReadStore{ReadOnlyFactStore: sharedRaw}
	writable := factstore.NewMultiIndexedArrayInMemoryStore()

	baseSym := ast.PredicateSym{Symbol: "base_a", Arity: 1}
	emptyBaseSym := ast.PredicateSym{Symbol: "base_empty", Arity: 1}
	sharedSym := ast.PredicateSym{Symbol: "shared_p", Arity: 1}
	hiddenSym := ast.PredicateSym{Symbol: "hidden_base", Arity: 1}
	privSym := ast.PredicateSym{Symbol: "priv", Arity: 1}

	reads, err := newRoutedReadSet(baseSpy, map[ast.PredicateSym]struct{}{
		baseSym:      {},
		emptyBaseSym: {},
	}, map[ast.PredicateSym]int{
		baseSym:      1,
		emptyBaseSym: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reads.addOne(sharedSym, nil, nil); err == nil {
		t.Fatal("expected nil store registration to fail")
	}
	if _, err := reads.addOne(sharedSym, sharedSpy, map[ast.PredicateSym]int{sharedSym: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := reads.addOne(sharedSym, baseSpy, nil); err == nil {
		t.Fatal("expected duplicate ownership registration to fail")
	}

	// Setup used known counts so neither read store should have been queried yet.
	if baseSpy.getCalls.Load() != 0 || sharedSpy.getCalls.Load() != 0 {
		t.Fatalf("expected 0 setup scans when counts are known, got base=%d shared=%d",
			baseSpy.getCalls.Load(), sharedSpy.getCalls.Load())
	}

	store := reads.store(writable)

	if _, hasRemove := any(store).(factstore.FactStoreWithRemove); hasRemove {
		t.Fatal("RoutedFactStore must not implement factstore.FactStoreWithRemove")
	}

	// Add on read-only predicates returns false and does not write to writable.
	if store.Add(ast.NewAtom("base_a", ast.String("injected"))) {
		t.Fatal("Add on routed base predicate returned true, want false")
	}
	if store.Add(ast.NewAtom("base_empty", ast.String("injected"))) {
		t.Fatal("Add on known-empty routed predicate returned true, want false")
	}
	if store.Add(ast.NewAtom("shared_p", ast.String("injected"))) {
		t.Fatal("Add on routed shared predicate returned true, want false")
	}
	if writable.EstimateFactCount() != 0 {
		t.Fatalf("writable count = %d after rejected routed Adds, want 0", writable.EstimateFactCount())
	}
	if store.Contains(ast.NewAtom("base_a", ast.String("injected"))) {
		t.Fatal("Contains saw rejected write to base_a")
	}

	// Add on writable predicate succeeds and does not touch read-only stores.
	if !store.Add(ast.NewAtom("priv", ast.String("p1"))) {
		t.Fatal("Add on writable predicate returned false, want true")
	}
	if store.Add(ast.NewAtom("priv", ast.String("p1"))) {
		t.Fatal("duplicate Add on writable predicate returned true, want false")
	}

	// Unrouted hidden_base in baseRaw is invisible through RoutedFactStore.
	if store.Contains(ast.NewAtom("hidden_base", ast.String("secret"))) {
		t.Fatal("unrouted base predicate leaked through RoutedFactStore")
	}
	var hiddenRows []ast.Atom
	if err := store.GetFacts(ast.NewQuery(hiddenSym), func(a ast.Atom) error {
		hiddenRows = append(hiddenRows, a)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(hiddenRows) != 0 {
		t.Fatalf("expected 0 rows for unrouted hidden_base, got %v", hiddenRows)
	}

	// Queries route to exactly one store.
	baseSpy.getCalls.Store(0)
	sharedSpy.getCalls.Store(0)
	baseSpy.containsCalls.Store(0)
	sharedSpy.containsCalls.Store(0)

	var sharedRows []ast.Atom
	if err := store.GetFacts(ast.NewQuery(sharedSym), func(a ast.Atom) error {
		sharedRows = append(sharedRows, a)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(sharedRows) != 2 {
		t.Fatalf("got %d shared rows, want 2", len(sharedRows))
	}
	if sharedSpy.getCalls.Load() != 1 || baseSpy.getCalls.Load() != 0 {
		t.Fatalf("shared query calls: shared=%d base=%d, want 1 and 0", sharedSpy.getCalls.Load(), baseSpy.getCalls.Load())
	}

	if !store.Contains(ast.NewAtom("base_a", ast.String("x"))) {
		t.Fatal("expected Contains(base_a(\"x\")) to be true")
	}
	if baseSpy.containsCalls.Load() != 1 || sharedSpy.containsCalls.Load() != 0 {
		t.Fatalf("base contains calls: base=%d shared=%d, want 1 and 0", baseSpy.containsCalls.Load(), sharedSpy.containsCalls.Load())
	}

	var privRows []ast.Atom
	if err := store.GetFacts(ast.NewQuery(privSym), func(a ast.Atom) error {
		privRows = append(privRows, a)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(privRows) != 1 || baseSpy.getCalls.Load() != 0 || sharedSpy.getCalls.Load() != 1 {
		t.Fatalf("priv query touched read stores: priv=%d base=%d shared=%d", len(privRows), baseSpy.getCalls.Load(), sharedSpy.getCalls.Load())
	}

	// EstimateFactCount is O(1) and does not touch read-only stores.
	if got := store.EstimateFactCount(); got != 4 {
		t.Fatalf("EstimateFactCount = %d, want 4 (1 base + 2 shared + 1 priv)", got)
	}
	if baseSpy.estimateCalls.Load() != 0 || sharedSpy.estimateCalls.Load() != 0 {
		t.Fatalf("EstimateFactCount called read stores: base=%d shared=%d", baseSpy.estimateCalls.Load(), sharedSpy.estimateCalls.Load())
	}

	// ListPredicates includes known-empty base predicates and deduplicates.
	gotPreds := store.ListPredicates()
	wantPreds := []ast.PredicateSym{baseSym, emptyBaseSym, privSym, sharedSym}
	if !reflect.DeepEqual(gotPreds, wantPreds) {
		t.Fatalf("ListPredicates = %v, want %v", gotPreds, wantPreds)
	}
	if baseSpy.listCalls.Load() != 0 || sharedSpy.listCalls.Load() != 0 {
		t.Fatalf("ListPredicates called read stores: base=%d shared=%d", baseSpy.listCalls.Load(), sharedSpy.listCalls.Load())
	}
}

func TestRoutedFactStoreMergeSkipsRoutedPredicates(t *testing.T) {
	baseRaw := factstore.NewMultiIndexedArrayInMemoryStore()
	baseRaw.Add(ast.NewAtom("base_a", ast.String("b1")))
	baseSym := ast.PredicateSym{Symbol: "base_a", Arity: 1}
	emptySym := ast.PredicateSym{Symbol: "base_empty", Arity: 1}

	reads, err := newRoutedReadSet(baseRaw, map[ast.PredicateSym]struct{}{
		baseSym:  {},
		emptySym: {},
	}, map[ast.PredicateSym]int{
		baseSym:  1,
		emptySym: 0,
	})
	if err != nil {
		t.Fatal(err)
	}

	rawWritable := factstore.NewMultiIndexedArrayInMemoryStore()
	store := reads.store(rawWritable)
	store.counts = make(map[ast.PredicateSym]int)

	other := factstore.NewMultiIndexedArrayInMemoryStore()
	other.Add(ast.NewAtom("base_a", ast.String("override")))
	other.Add(ast.NewAtom("base_empty", ast.String("override")))
	other.Add(ast.NewAtom("derived_x", ast.String("d1")))
	other.Add(ast.NewAtom("derived_x", ast.String("d2")))
	other.Add(ast.NewAtom("derived_x"+ast.InternalPredicateSuffix, ast.String("tmp1")))

	store.Merge(other)

	if store.Contains(ast.NewAtom("base_a", ast.String("override"))) {
		t.Fatal("Merge wrote routed base_a into writable")
	}
	if store.Contains(ast.NewAtom("base_empty", ast.String("override"))) {
		t.Fatal("Merge wrote routed base_empty into writable")
	}
	if rawWritable.Contains(ast.NewAtom("base_a", ast.String("override"))) || rawWritable.Contains(ast.NewAtom("base_empty", ast.String("override"))) {
		t.Fatal("Merge leaked routed predicate into underlying writable store")
	}
	if !store.Contains(ast.NewAtom("derived_x", ast.String("d1"))) || !store.Contains(ast.NewAtom("derived_x", ast.String("d2"))) {
		t.Fatal("Merge did not forward non-routed derived_x rows")
	}
	wantCounts := map[ast.PredicateSym]int{{Symbol: "derived_x", Arity: 1}: 2}
	if !reflect.DeepEqual(store.counts, wantCounts) {
		t.Fatalf("counts = %v, want %v without routed or internal predicates", store.counts, wantCounts)
	}
	// 1 base_a + 2 derived_x + 1 __tmp = 4
	if got := store.EstimateFactCount(); got != 4 {
		t.Fatalf("EstimateFactCount = %d, want 4", got)
	}
}

func TestRoutedFactStorePlanningRejectsWritesToRoutedPredicates(t *testing.T) {
	basePrelude := "Package demo!\nDecl call_edge(From, To) descr [extensional()].\n"
	cases := []struct {
		name    string
		prelude string
		output  runtime.ProgramOutput
		wantSub string
	}{
		{
			name:    "base_rule_head",
			prelude: basePrelude + "call_edge(B, A) :- call_edge(A, B).\n",
			output: runtime.ProgramOutput{Text: `
				Decl violation(A, B).
				violation(A, B) :- demo.call_edge(A, B).
			`},
			wantSub: "targets read-only base predicate",
		},
		{
			name:    "base_initial_fact",
			prelude: basePrelude + "call_edge(\"demo:a\", \"demo:b\").\n",
			output: runtime.ProgramOutput{Text: `
				Decl violation(A, B).
				violation(A, B) :- demo.call_edge(A, B).
			`},
			wantSub: "targets read-only base predicate",
		},
		{
			name:    "facts_rule_head",
			prelude: basePrelude,
			output: runtime.ProgramOutput{
				Text: `
					Decl blocked(A) descr [extensional()].
					blocked(A) :- demo.call_edge(A, _).
					Decl violation(A).
					violation(A) :- blocked(A).
				`,
				Facts: map[string][][]any{"blocked": {{"x"}}},
			},
			wantSub: "extensional predicate blocked cannot have clauses",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			unit, err := parse.Unit(strings.NewReader(tc.prelude))
			if err != nil {
				t.Fatalf("parse prelude: %v", err)
			}
			schemaDecls := make(map[ast.PredicateSym]ast.Decl)
			for _, decl := range unit.Decls {
				if isPackageDecl(decl) {
					continue
				}
				key := ast.PredicateSym{Symbol: "demo." + decl.DeclaredAtom.Predicate.Symbol, Arity: decl.DeclaredAtom.Predicate.Arity}
				cp := decl
				cp.DeclaredAtom.Predicate = key
				schemaDecls[key] = cp
			}
			_, perr := prepareProgram([]parse.SourceUnit{unit}, schemaDecls, nil, []string{"demo"}, tc.output, []string{"violation"}, nil, nil, nil)
			if perr == nil {
				t.Fatalf("expected program_analysis error for %s, got nil", tc.name)
			}
			if perr.phase != "program_analysis" {
				t.Fatalf("phase = %q, want program_analysis (err=%v)", perr.phase, perr)
			}
			if !strings.Contains(perr.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want %q", perr.Error(), tc.wantSub)
			}
		})
	}
}

func collectAtomStrings(t *testing.T, store factstore.ReadOnlyFactStore, sym ast.PredicateSym) []string {
	t.Helper()
	var rows []string
	if err := store.GetFacts(ast.NewQuery(sym), func(a ast.Atom) error {
		rows = append(rows, a.String())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(rows)
	return rows
}

func TestRoutedFactStoreDifferentialParityWithMergedStoreRace(t *testing.T) {
	prod := newCustomCatalogProducer(t, "demo", `
		Decl fn(Fn, File, Name) descr [extensional(), arg_role(Fn, "entity"), arg_report_support(Fn, "required")].
		Decl call_edge(From, To) descr [extensional()].
		Decl unused_empty(Fn) descr [extensional()].
	`, `
		Decl calls_reach(A, B).
		calls_reach(A, B) :- call_edge(A, B).
		calls_reach(A, C) :- calls_reach(A, B), call_edge(B, C).
	`, nil, nil)
	cat, err := bindProducers([]backend.Producer{prod})
	if err != nil {
		t.Fatal(err)
	}

	ruleText := `
		Decl blocked_name(Name) descr [extensional()].
		Decl empty_rule_fact(Name) descr [extensional()].
		Decl seed_chain(A, B).
		seed_chain("fn:a", "fn:b").
		seed_chain(A, C) :- seed_chain(A, B), demo.call_edge(B, C).
		Decl reach_count(Caller, N).
		reach_count(Caller, N) :- demo.calls_reach(Caller, _), demo.fn(Caller, _, _) |> do fn:group_by(Caller), let N = fn:count().
		Decl violation(Fn, File, N).
		violation(Fn, File, N) :-
			demo.fn(Fn, File, Name),
			lintai.glob(File, "src/**"),
			!lintai.glob(File, "src/ignored/**"),
			!demo.unused_empty(Fn),
			!empty_rule_fact(Name),
			blocked_name(TargetName),
			demo.fn(Target, _, TargetName),
			demo.calls_reach(Fn, Target),
			seed_chain(Fn, Target),
			reach_count(Fn, N).
	`
	output := runtime.ProgramOutput{
		Text: ruleText,
		Facts: map[string][][]any{
			"blocked_name":    {{"sink"}},
			"empty_rule_fact": {},
		},
	}

	plan, perr := prepareProgram(cat.sources, cat.schemaDecls, cat.graph, cat.namespaces, output, []string{"violation"}, nil, []string{"demo.calls_reach"}, nil)
	if perr != nil {
		t.Fatalf("prepareProgram failed (%s): %v", perr.phase, perr)
	}

	baseStore := factstore.NewMultiIndexedArrayInMemoryStore()
	baseStore.Add(ast.NewAtom("demo.fn", ast.String("fn:a"), ast.String("src/app.ts"), ast.String("entry")))
	baseStore.Add(ast.NewAtom("demo.fn", ast.String("fn:b"), ast.String("src/mid.ts"), ast.String("mid")))
	baseStore.Add(ast.NewAtom("demo.fn", ast.String("fn:c"), ast.String("src/sink.ts"), ast.String("sink")))
	baseStore.Add(ast.NewAtom("demo.fn", ast.String("fn:skip"), ast.String("src/ignored/skip.ts"), ast.String("skip")))
	baseStore.Add(ast.NewAtom("demo.call_edge", ast.String("fn:a"), ast.String("fn:b")))
	baseStore.Add(ast.NewAtom("demo.call_edge", ast.String("fn:b"), ast.String("fn:c")))
	baseStore.Add(ast.NewAtom("demo.call_edge", ast.String("fn:skip"), ast.String("fn:c")))

	factCounts := map[ast.PredicateSym]int{
		{Symbol: "demo.fn", Arity: 3}:           4,
		{Symbol: "demo.call_edge", Arity: 2}:    3,
		{Symbol: "demo.unused_empty", Arity: 1}: 0,
	}

	sharedStore := factstore.NewMultiIndexedArrayInMemoryStore()
	sharedStore.Add(ast.NewAtom("demo.calls_reach", ast.String("fn:a"), ast.String("fn:b")))
	sharedStore.Add(ast.NewAtom("demo.calls_reach", ast.String("fn:b"), ast.String("fn:c")))
	sharedStore.Add(ast.NewAtom("demo.calls_reach", ast.String("fn:a"), ast.String("fn:c")))
	sharedStore.Add(ast.NewAtom("demo.calls_reach", ast.String("fn:skip"), ast.String("fn:c")))
	callsReachSym := ast.PredicateSym{Symbol: "demo.calls_reach", Arity: 2}
	sharedInput := consumerSharedInput{
		store:      sharedStore,
		predicates: map[ast.PredicateSym]struct{}{callsReachSym: {}},
		counts:     map[ast.PredicateSym]int{callsReachSym: 4},
	}

	anchors := map[string]facts.AnchorSupport{
		"fn:a": {},
	}
	reportable := map[facts.Predicate]map[string]struct{}{
		{Name: "demo.fn", Arity: 3}: {"fn:a": {}},
	}

	evalParity := func(withShared, useRouted bool) (factstore.FactStore, *factstore.MultiIndexedArrayInMemoryStore, map[ast.PredicateSym][]string) {
		t.Helper()
		physInfo := plan.info
		physStrata := plan.strata
		physPredToStratum := plan.predToStratum
		if withShared {
			if plan.private == nil {
				t.Fatal("expected static privateRulePlan")
			}
			physInfo = plan.private.info
			physStrata = plan.private.strata
			physPredToStratum = plan.private.predToStratum
		}

		derived := factstore.NewMultiIndexedArrayInMemoryStore()
		var store factstore.FactStore
		if useRouted {
			reads, err := newRoutedReadSet(baseStore, plan.basePredicates, factCounts)
			if err != nil {
				t.Fatal(err)
			}
			for pred := range plan.ruleFactCounts {
				if _, err := reads.addOne(pred, plan.ruleFacts, plan.ruleFactCounts); err != nil {
					t.Fatal(err)
				}
			}
			if withShared {
				if _, err := reads.addOne(callsReachSym, sharedStore, sharedInput.counts); err != nil {
					t.Fatal(err)
				}
			}
			store = reads.store(derived)
		} else {
			readViews := []factstore.ReadOnlyFactStore{baseStore, plan.ruleFacts}
			if withShared {
				readViews = append(readViews, sharedStore)
			}
			store = factstore.NewMergedStore(readViews, derived)
		}
		for _, fact := range plan.info.InitialFacts {
			store.Add(fact)
		}
		if _, err := runEvaluation(physInfo, physStrata, physPredToStratum, store, 0, nil); err != nil {
			t.Fatalf("eval (shared=%v, routed=%v): %v", withShared, useRouted, err)
		}
		all := make(map[ast.PredicateSym][]string)
		for _, sym := range store.ListPredicates() {
			all[sym] = collectAtomStrings(t, store, sym)
		}
		return store, derived, all
	}

	for _, withShared := range []bool{false, true} {
		refStore, _, refRows := evalParity(withShared, false)
		routedStore, routedWritable, routedRows := evalParity(withShared, true)

		hasTmp := false
		for _, sym := range routedWritable.ListPredicates() {
			if sym.IsInternalPredicate() {
				hasTmp = true
				break
			}
		}
		if !hasTmp {
			t.Fatalf("expected evaluation to create __tmp predicate (shared=%v), got %v", withShared, routedWritable.ListPredicates())
		}

		if routedStore.EstimateFactCount() != refStore.EstimateFactCount() {
			t.Fatalf("EstimateFactCount (shared=%v): routed=%d ref=%d",
				withShared, routedStore.EstimateFactCount(), refStore.EstimateFactCount())
		}

		// Routed ListPredicates includes known-empty routed predicates in addition to every predicate in refStore.
		for _, emptySym := range []ast.PredicateSym{
			{Symbol: "demo.unused_empty", Arity: 1},
			{Symbol: "empty_rule_fact", Arity: 1},
		} {
			if rows, ok := routedRows[emptySym]; !ok || len(rows) != 0 {
				t.Fatalf("%s rows = %v (present=%v), want present and empty", emptySym, rows, ok)
			}
			delete(routedRows, emptySym)
		}
		if !reflect.DeepEqual(routedRows, refRows) {
			t.Fatalf("rows mismatch (shared=%v):\nrouted=%+v\nref=%+v", withShared, routedRows, refRows)
		}
	}

	// Verify overlapping shared inputs route each predicate to a single store (no diamond double-enumeration).
	secondSharedStore := factstore.NewMultiIndexedArrayInMemoryStore()
	secondSharedStore.Add(ast.NewAtom("demo.calls_reach", ast.String("fn:a"), ast.String("fn:b")))
	secondSharedStore.Add(ast.NewAtom("demo.calls_reach", ast.String("fn:b"), ast.String("fn:c")))
	secondSharedStore.Add(ast.NewAtom("demo.calls_reach", ast.String("fn:a"), ast.String("fn:c")))
	secondSharedStore.Add(ast.NewAtom("demo.calls_reach", ast.String("fn:skip"), ast.String("fn:c")))
	secondSpy := &spyReadStore{ReadOnlyFactStore: secondSharedStore}
	duplicateShared := consumerSharedInput{
		store:      secondSpy,
		predicates: map[ast.PredicateSym]struct{}{callsReachSym: {}},
		counts:     map[ast.PredicateSym]int{callsReachSym: 4},
	}
	violations, perr := plan.evaluate(baseStore, factCounts, anchors, reportable, evalOptions{
		shared: map[string]consumerSharedInput{"demo.calls_reach/2": sharedInput, "demo.calls_reach_dup/2": duplicateShared},
	})
	if perr != nil {
		t.Fatalf("evaluate with overlapping shared inputs failed: %v", perr)
	}
	if len(violations) != 1 {
		t.Fatalf("got %d violations with overlapping shared inputs, want 1", len(violations))
	}
	if secondSpy.getCalls.Load() != 0 || secondSpy.containsCalls.Load() != 0 {
		t.Fatalf("duplicate shared store was queried (get=%d contains=%d), want 0",
			secondSpy.getCalls.Load(), secondSpy.containsCalls.Load())
	}

	// Concurrent evaluation under -race sharing baseStore and sharedStore across goroutines,
	// exercising both timing and explain paths as well as shared vs unshared.
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			opts := evalOptions{
				explain: true,
			}
			var timing RuleTiming
			if id%2 == 0 {
				opts.timing = &timing
			}
			if id%3 != 0 {
				opts.shared = map[string]consumerSharedInput{"demo.calls_reach/2": sharedInput}
			}
			violations, perr := plan.evaluate(baseStore, factCounts, anchors, reportable, opts)
			if perr != nil {
				errs <- perr
				return
			}
			if len(violations) != 1 || violations[0].anchor != "fn:a" || len(violations[0].explanation) == 0 {
				errs <- failPhase("test", "unexpected violations for worker %d: %+v", id, violations)
				return
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestRoutedFactStoreVirtualRegistrationOverlayAndEstimate(t *testing.T) {
	baseRaw := factstore.NewMultiIndexedArrayInMemoryStore()
	baseRaw.Add(ast.NewAtom("base_a", ast.String("b1")))
	baseRaw.Add(ast.NewAtom("unknown_mat", ast.String("u1")))
	baseSym := ast.PredicateSym{Symbol: "base_a", Arity: 1}
	unknownMatSym := ast.PredicateSym{Symbol: "unknown_mat", Arity: 1}
	missingSym := ast.PredicateSym{Symbol: "never_registered", Arity: 1}
	virtualSym := ast.PredicateSym{Symbol: "calls_reach", Arity: 2}
	reservedSym := ast.PredicateSym{Symbol: "imports_reach", Arity: 2}

	edgeRaw := buildEdgeStore("edge", strEdges(
		[2]string{"a", "b"},
		[2]string{"b", "c"},
	))
	graph, err := buildVirtualGraph(nil, []virtualEdgeSource{
		{store: edgeRaw, pred: ast.PredicateSym{Symbol: "edge", Arity: 2}},
	})
	if err != nil {
		t.Fatal(err)
	}

	virtualSpy := &spyReadStore{
		ReadOnlyFactStore: newVirtualGraphView(virtualGraphViewConfig{
			pred:  virtualSym,
			graph: graph,
		}),
	}
	unknownSpy := &spyReadStore{ReadOnlyFactStore: baseRaw}

	reads, err := newRoutedReadSet(baseRaw, map[ast.PredicateSym]struct{}{baseSym: {}}, map[ast.PredicateSym]int{baseSym: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := reads.addMaterializedUnknown(unknownMatSym, unknownSpy); err != nil {
		t.Fatal(err)
	}
	if err := reads.addVirtual(virtualSym, nil); err == nil {
		t.Fatal("expected nil virtual store registration to fail")
	}
	if err := reads.addVirtual(virtualSym, virtualSpy); err != nil {
		t.Fatal(err)
	}
	if err := reads.reserveVirtual(reservedSym); err != nil {
		t.Fatal(err)
	}
	if err := reads.addVirtual(baseSym, virtualSpy); err == nil {
		t.Fatal("expected duplicate virtual registration on base predicate to fail")
	}

	// Virtual and unknown-count registration must never scan the underlying stores.
	if virtualSpy.getCalls.Load() != 0 || virtualSpy.containsCalls.Load() != 0 || virtualSpy.listCalls.Load() != 0 || virtualSpy.estimateCalls.Load() != 0 {
		t.Fatalf("virtual registration touched store: get=%d contains=%d list=%d est=%d",
			virtualSpy.getCalls.Load(), virtualSpy.containsCalls.Load(), virtualSpy.listCalls.Load(), virtualSpy.estimateCalls.Load())
	}
	if unknownSpy.getCalls.Load() != 0 {
		t.Fatalf("unknown-count materialized registration scanned store: get=%d", unknownSpy.getCalls.Load())
	}

	// Distinguish known materialized counts, missing materialized counts, and virtual relations.
	if reads.relationKind(baseSym) != routedRelationKnownCount {
		t.Fatalf("baseSym kind = %v, want known count", reads.relationKind(baseSym))
	}
	if reads.relationKind(unknownMatSym) != routedRelationMissingCount {
		t.Fatalf("unknownMatSym kind = %v, want missing count", reads.relationKind(unknownMatSym))
	}
	if reads.relationKind(missingSym) != routedRelationMissing {
		t.Fatalf("missingSym kind = %v, want missing", reads.relationKind(missingSym))
	}
	if !reads.isVirtual(virtualSym) || !reads.isVirtual(reservedSym) || reads.isVirtual(baseSym) {
		t.Fatalf("isVirtual mismatch: virtual=%v reserved=%v base=%v",
			reads.isVirtual(virtualSym), reads.isVirtual(reservedSym), reads.isVirtual(baseSym))
	}
	if n, ok := reads.knownRowCount(baseSym); !ok || n != 1 {
		t.Fatalf("knownRowCount(baseSym) = (%d, %v), want (1, true)", n, ok)
	}
	if _, ok := reads.knownRowCount(virtualSym); ok {
		t.Fatal("virtual predicate must not report a known materialized row count")
	}
	if _, ok := reads.knownRowCount(unknownMatSym); ok {
		t.Fatal("unknown-count materialized predicate must not report a known row count")
	}
	if got := reads.knownCounts(); !reflect.DeepEqual(got, map[ast.PredicateSym]int{baseSym: 1}) {
		t.Fatalf("knownCounts = %v, want only base_a=1", got)
	}

	// Private per-attempt overlays leave shared reads.readOnly unmutated.
	writable1 := factstore.NewMultiIndexedArrayInMemoryStore()
	budget1 := newVirtualAttemptBudget(10, 0, writable1, 0)
	view1 := newVirtualGraphView(virtualGraphViewConfig{pred: reservedSym, graph: graph, budget: budget1})
	overrideView1 := newVirtualGraphView(virtualGraphViewConfig{pred: virtualSym, graph: graph, budget: budget1})

	store1, err := reads.storeWithVirtualOverlay(writable1, map[ast.PredicateSym]factstore.ReadOnlyFactStore{
		reservedSym: view1,
		virtualSym:  overrideView1,
	}, budget1)
	if err != nil {
		t.Fatal(err)
	}

	// Shadowing a materialized predicate in the overlay must fail.
	if err := store1.bindVirtual(baseSym, view1); err == nil {
		t.Fatal("expected binding virtual overlay over materialized predicate to fail")
	}
	// Shared reads.readOnly must still point to the original virtualSpy and nil reserved store.
	if reads.readOnly[virtualSym].store != virtualSpy || reads.readOnly[reservedSym].store != nil {
		t.Fatal("per-attempt overlay mutated shared reads.readOnly map")
	}

	// Add and Merge skip virtual predicates without scanning them.
	if store1.Add(ast.NewAtom("imports_reach", ast.String("x"), ast.String("y"))) {
		t.Fatal("Add on virtual overlay predicate returned true, want false")
	}
	other := factstore.NewMultiIndexedArrayInMemoryStore()
	other.Add(ast.NewAtom("imports_reach", ast.String("x"), ast.String("y")))
	other.Add(ast.NewAtom("priv", ast.String("p1")))
	store1.Merge(other)
	if writable1.Contains(ast.NewAtom("imports_reach", ast.String("x"), ast.String("y"))) {
		t.Fatal("Merge leaked virtual predicate into writable")
	}
	if !store1.Contains(ast.NewAtom("priv", ast.String("p1"))) {
		t.Fatal("Merge did not copy non-routed predicate")
	}

	// ListPredicates deduplicates across readOnly, virtualOverlay, and writable in sorted order
	// without querying any virtual or read-only store.
	wantPreds := []ast.PredicateSym{
		baseSym,
		virtualSym,
		reservedSym,
		{Symbol: "priv", Arity: 1},
		unknownMatSym,
	}
	slices.SortFunc(wantPreds, comparePredicateSym)
	if got := store1.ListPredicates(); !reflect.DeepEqual(got, wantPreds) {
		t.Fatalf("ListPredicates = %v, want %v", got, wantPreds)
	}
	if virtualSpy.getCalls.Load() != 0 || virtualSpy.listCalls.Load() != 0 {
		t.Fatalf("ListPredicates/Merge scanned virtualSpy: get=%d list=%d",
			virtualSpy.getCalls.Load(), virtualSpy.listCalls.Load())
	}

	// hasVirtualNonEmpty answers without traversing.
	if nonEmpty, isVirt := store1.hasVirtualNonEmpty(reservedSym); !isVirt || !nonEmpty {
		t.Fatalf("hasVirtualNonEmpty(reservedSym) = (%v, %v), want (true, true)", nonEmpty, isVirt)
	}
	if view1.Counters().Traversals != 0 || budget1.MemoPairs() != 0 {
		t.Fatalf("hasVirtualNonEmpty traversed graph: counters=%+v M=%d", view1.Counters(), budget1.MemoPairs())
	}

	// EstimateFactCount starts at readOnlyTotal(1) + writable(1) + M(0) = 2.
	if got := store1.EstimateFactCount(); got != 2 {
		t.Fatalf("EstimateFactCount before queries = %d, want 2", got)
	}
	// Querying through store1 updates M and is reflected immediately in EstimateFactCount.
	if !store1.Contains(ast.NewAtom("imports_reach", ast.String("a"), ast.String("c"))) {
		t.Fatal("expected Contains(imports_reach(a, c)) to be true")
	}
	// Right-recursive membership for (a, c) runs reverse from c -> discovers (b, c) and (a, c) => M=2.
	if got := store1.EstimateFactCount(); got != 4 {
		t.Fatalf("EstimateFactCount after membership = %d, want 4 (1 base + 1 priv + 2 memo)", got)
	}
	// Original virtualSpy was bypassed by store1's private overlay.
	if virtualSpy.getCalls.Load() != 0 || virtualSpy.containsCalls.Load() != 0 {
		t.Fatalf("store1 touched shared virtualSpy instead of private overlay")
	}

	// Clone for retry/explain shares readOnly without sharing overlay or budget.
	writable2 := factstore.NewMultiIndexedArrayInMemoryStore()
	budget2 := newVirtualAttemptBudget(1, 0, writable2, 0)
	view2 := newVirtualGraphView(virtualGraphViewConfig{
		pred:         reservedSym,
		graph:        graph,
		budget:       budget2,
		abortOnError: true,
	})
	store2, err := store1.cloneWithVirtualOverlay(writable2, map[ast.PredicateSym]factstore.ReadOnlyFactStore{
		reservedSym: view2,
	}, budget2)
	if err != nil {
		t.Fatal(err)
	}
	if store2.EstimateFactCount() != 1 {
		t.Fatalf("cloned store2 EstimateFactCount = %d, want 1 (1 base + 0 writable + 0 memo)", store2.EstimateFactCount())
	}
	// Abort panic propagates through RoutedFactStore.Contains.
	var panicked any
	func() {
		defer func() { panicked = recover() }()
		_ = store2.Contains(ast.NewAtom("imports_reach", ast.String("a"), ast.String("c")))
	}()
	if abort, ok := panicked.(virtualAbortPanic); !ok || !isFactLimitError(abort.err) {
		t.Fatalf("RoutedFactStore.Contains recovered = %#v, want virtualAbortPanic with fact limit error", panicked)
	}

	// Concurrent goroutines sharing reads + graph with isolated private overlays under -race.
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			w := factstore.NewMultiIndexedArrayInMemoryStore()
			b := newVirtualAttemptBudget(100, 0, w, 0)
			v := newVirtualGraphView(virtualGraphViewConfig{pred: reservedSym, graph: graph, budget: b})
			s, err := reads.storeWithVirtualOverlay(w, map[ast.PredicateSym]factstore.ReadOnlyFactStore{
				reservedSym: v,
			}, b)
			if err != nil {
				errs <- err
				return
			}
			if !s.Contains(ast.NewAtom("imports_reach", ast.String("a"), ast.String("c"))) {
				errs <- failPhase("test", "worker %d missed imports_reach(a, c)", id)
				return
			}
			var count int
			if err := s.GetFacts(ast.NewAtom("imports_reach", ast.String("a"), ast.Variable{Symbol: "X"}), func(ast.Atom) error {
				count++
				return nil
			}); err != nil {
				errs <- err
				return
			}
			if count != 2 {
				errs <- failPhase("test", "worker %d got %d rows, want 2", id, count)
				return
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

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
				pick(A, _, A).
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
				pick(A, _, A).
				Decl best(K, V) descr [merge([V], "pick")].
				best(M, F) :- ts.module_path(M, F).
				Decl violation(M, F).
				violation(M, F) :- best(M, F).
			`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, perr := prepareProgram(catalog, schemaDecls, []string{"ts"}, runtime.ProgramOutput{Text: tc.text}, []string{"violation"}, nil, nil, nil)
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

	reads := newRoutedReadSet()
	counts, err := reads.add(baseSpy, map[ast.PredicateSym]struct{}{
		baseSym:      {},
		emptyBaseSym: {},
	}, map[ast.PredicateSym]int{
		baseSym:      1,
		emptyBaseSym: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if counts[baseSym] != 1 || counts[emptyBaseSym] != 0 {
		t.Fatalf("unexpected base counts: %+v", counts)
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

	reads := newRoutedReadSet()
	if _, err := reads.add(baseRaw, map[ast.PredicateSym]struct{}{
		baseSym:  {},
		emptySym: {},
	}, map[ast.PredicateSym]int{
		baseSym:  1,
		emptySym: 0,
	}); err != nil {
		t.Fatal(err)
	}

	rawWritable := factstore.NewMultiIndexedArrayInMemoryStore()
	counter := &countingFactStore{
		MultiIndexedArrayInMemoryStore: rawWritable,
		counts:                         make(map[ast.PredicateSym]int),
	}
	store := reads.store(counter)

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
	if got := counter.counts[ast.PredicateSym{Symbol: "derived_x", Arity: 1}]; got != 2 {
		t.Fatalf("countingFactStore derived_x count = %d, want 2", got)
	}
	if _, leaked := counter.counts[baseSym]; leaked {
		t.Fatal("countingFactStore recorded routed predicate during Merge")
	}
	// 1 base_a + 2 derived_x + 1 __tmp = 4
	if got := store.EstimateFactCount(); got != 4 {
		t.Fatalf("EstimateFactCount = %d, want 4", got)
	}
}

func TestRoutedFactStorePlanningRejectsWritesToRoutedPredicates(t *testing.T) {
	info, strata, predToStratum := analyzeSnippet(t, `
		Decl src(A) descr [extensional()].
		Decl derived(A).
		derived(A) :- src(A).
	`)
	srcSym := ast.PredicateSym{Symbol: "src", Arity: 1}
	derivedSym := ast.PredicateSym{Symbol: "derived", Arity: 1}

	baseStore := factstore.NewMultiIndexedArrayInMemoryStore()
	baseStore.Add(ast.NewAtom("src", ast.String("x")))

	reads := newRoutedReadSet()
	if _, err := reads.add(baseStore, map[ast.PredicateSym]struct{}{
		srcSym:     {},
		derivedSym: {},
	}, map[ast.PredicateSym]int{
		srcSym:     1,
		derivedSym: 0,
	}); err != nil {
		t.Fatal(err)
	}
	if err := reads.validateProgram(info); err == nil {
		t.Fatal("expected validateProgram to reject clause head targeting read-only predicate derived/1")
	}

	// rulePlan.evaluate also rejects a plan whose physical clause writes to a routed base predicate.
	plan := &rulePlan{
		info:          info,
		strata:        strata,
		predToStratum: predToStratum,
		ruleFacts:     factstore.NewMultiIndexedArrayInMemoryStore(),
		basePredicates: map[ast.PredicateSym]struct{}{
			srcSym:     {},
			derivedSym: {},
		},
	}
	_, perr := plan.evaluate(baseStore, map[ast.PredicateSym]int{srcSym: 1, derivedSym: 0}, nil, nil, evalOptions{})
	if perr == nil {
		t.Fatal("expected rulePlan.evaluate to reject clause targeting routed predicate")
	}
	if perr.phase != "program_analysis" {
		t.Fatalf("phase = %q, want program_analysis (err=%v)", perr.phase, perr)
	}
}

func TestRoutedFactStoreEstimateFactCountParityIncludingTmp(t *testing.T) {
	info, strata, predToStratum := analyzeSnippet(t, `
		Decl item(E, Code) descr [extensional()].
		Decl active(Code).
		active("a").
		active("b").
		Decl grouped(Code, N).
		grouped(Code, N) :- item(E, Code), active(Code) |> do fn:group_by(Code), let N = fn:count().
		Decl out(E, Code, N).
		out(E, Code, N) :- item(E, Code), grouped(Code, N).
	`)
	itemSym := ast.PredicateSym{Symbol: "item", Arity: 2}
	baseStore := factstore.NewMultiIndexedArrayInMemoryStore()
	baseStore.Add(ast.NewAtom("item", ast.String("e1"), ast.String("a")))
	baseStore.Add(ast.NewAtom("item", ast.String("e2"), ast.String("a")))
	baseStore.Add(ast.NewAtom("item", ast.String("e3"), ast.String("b")))
	baseStore.Add(ast.NewAtom("item", ast.String("e4"), ast.String("c")))

	baseCounts := map[ast.PredicateSym]int{itemSym: 4}

	// Evaluate with RoutedFactStore.
	routedWritable := factstore.NewMultiIndexedArrayInMemoryStore()
	reads := newRoutedReadSet()
	if _, err := reads.add(baseStore, map[ast.PredicateSym]struct{}{itemSym: {}}, baseCounts); err != nil {
		t.Fatal(err)
	}
	for _, f := range info.InitialFacts {
		routedWritable.Add(f)
	}
	routedStore := reads.store(routedWritable)
	if _, err := runEvaluation(info, strata, predToStratum, routedStore, 0, nil); err != nil {
		t.Fatal(err)
	}

	// Evaluate with MergedStore.
	mergedWritable := factstore.NewMultiIndexedArrayInMemoryStore()
	for _, f := range info.InitialFacts {
		mergedWritable.Add(f)
	}
	mergedStore := factstore.NewMergedStore([]factstore.ReadOnlyFactStore{baseStore}, mergedWritable)
	if _, err := runEvaluation(info, strata, predToStratum, mergedStore, 0, nil); err != nil {
		t.Fatal(err)
	}

	hasTmp := false
	for _, sym := range routedWritable.ListPredicates() {
		if sym.IsInternalPredicate() {
			hasTmp = true
			break
		}
	}
	if !hasTmp {
		t.Fatalf("expected evaluation to create __tmp predicate, got %v", routedWritable.ListPredicates())
	}

	if routedStore.EstimateFactCount() != mergedStore.EstimateFactCount() {
		t.Fatalf("EstimateFactCount mismatch: routed=%d merged=%d",
			routedStore.EstimateFactCount(), mergedStore.EstimateFactCount())
	}
	if routedStore.EstimateFactCount() != 4+routedWritable.EstimateFactCount() {
		t.Fatalf("routed EstimateFactCount = %d, want %d", routedStore.EstimateFactCount(), 4+routedWritable.EstimateFactCount())
	}
}

func TestRoutedFactStorePreloadedRecursiveInitialFacts(t *testing.T) {
	info, strata, predToStratum := analyzeSnippet(t, `
		Decl edge(A, B) descr [extensional()].
		Decl reach(A, B).
		reach("n0", "n1").
		reach(A, C) :- reach(A, B), edge(B, C).
		Decl shared_seed(X).
		shared_seed("from_initial").
		Decl out(A, B).
		out(A, B) :- reach(A, B), shared_seed("from_shared").
	`)
	edgeSym := ast.PredicateSym{Symbol: "edge", Arity: 2}
	sharedSeedSym := ast.PredicateSym{Symbol: "shared_seed", Arity: 1}
	outSym := ast.PredicateSym{Symbol: "out", Arity: 2}

	baseStore := factstore.NewMultiIndexedArrayInMemoryStore()
	baseStore.Add(ast.NewAtom("edge", ast.String("n1"), ast.String("n2")))
	baseStore.Add(ast.NewAtom("edge", ast.String("n2"), ast.String("n3")))

	sharedStore := factstore.NewMultiIndexedArrayInMemoryStore()
	sharedStore.Add(ast.NewAtom("shared_seed", ast.String("from_shared")))

	reads := newRoutedReadSet()
	if _, err := reads.addOne(edgeSym, baseStore, map[ast.PredicateSym]int{edgeSym: 2}); err != nil {
		t.Fatal(err)
	}
	if _, err := reads.addOne(sharedSeedSym, sharedStore, map[ast.PredicateSym]int{sharedSeedSym: 1}); err != nil {
		t.Fatal(err)
	}

	writable := factstore.NewMultiIndexedArrayInMemoryStore()
	for _, fact := range info.InitialFacts {
		if _, routed := reads.readOnly[fact.Predicate]; !routed {
			writable.Add(fact)
		}
	}
	// Routed shared_seed initial fact must not have been preloaded into writable.
	if writable.Contains(ast.NewAtom("shared_seed", ast.String("from_initial"))) {
		t.Fatal("routed shared_seed initial fact was preloaded into writable")
	}
	// Rule-local recursive seed reach("n0", "n1") must be preloaded.
	if !writable.Contains(ast.NewAtom("reach", ast.String("n0"), ast.String("n1"))) {
		t.Fatal("recursive seed reach(\"n0\", \"n1\") was not preloaded into writable")
	}

	store := reads.store(writable)
	if _, err := runEvaluation(info, strata, predToStratum, store, 0, nil); err != nil {
		t.Fatal(err)
	}

	got := collectAtomStrings(t, store, outSym)
	want := []string{
		`out("n0","n1")`,
		`out("n0","n2")`,
		`out("n0","n3")`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("out = %v, want %v", got, want)
	}
	if store.Contains(ast.NewAtom("shared_seed", ast.String("from_initial"))) {
		t.Fatal("routed shared_seed leaked initial fact during evaluation")
	}
	if writable.Contains(ast.NewAtom("shared_seed", ast.String("from_initial"))) {
		t.Fatal("Mangle evaluation wrote routed shared_seed into writable")
	}
}

type referenceRestrictedStore struct {
	base  factstore.ReadOnlyFactStore
	allow map[ast.PredicateSym]struct{}
	list  []ast.PredicateSym
	count int
}

func newReferenceRestrictedStore(base factstore.ReadOnlyFactStore, allowed map[ast.PredicateSym]struct{}) referenceRestrictedStore {
	list := make([]ast.PredicateSym, 0, len(allowed))
	count := 0
	for sym := range allowed {
		list = append(list, sym)
		_ = base.GetFacts(ast.NewQuery(sym), func(ast.Atom) error {
			count++
			return nil
		})
	}
	slices.SortFunc(list, comparePredicateSym)
	return referenceRestrictedStore{base: base, allow: allowed, list: list, count: count}
}

func (r referenceRestrictedStore) GetFacts(query ast.Atom, cb func(ast.Atom) error) error {
	if _, ok := r.allow[query.Predicate]; !ok {
		return nil
	}
	return r.base.GetFacts(query, cb)
}

func (r referenceRestrictedStore) Contains(atom ast.Atom) bool {
	if _, ok := r.allow[atom.Predicate]; !ok {
		return false
	}
	return r.base.Contains(atom)
}

func (r referenceRestrictedStore) ListPredicates() []ast.PredicateSym {
	return slices.Clone(r.list)
}

func (r referenceRestrictedStore) EstimateFactCount() int {
	return r.count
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
	declUnit, err := parse.Unit(strings.NewReader(`
Package demo!
Decl fn(Fn, File, Name) descr [extensional()].
Decl call_edge(From, To) descr [extensional()].
Decl unused_empty(Fn) descr [extensional()].
Decl hidden_base(Fn) descr [extensional()].
`))
	if err != nil {
		t.Fatal(err)
	}
	preludeUnit, err := parse.Unit(strings.NewReader(`
Package demo!
Decl calls_reach(A, B).
calls_reach(A, B) :- call_edge(A, B).
calls_reach(A, C) :- calls_reach(A, B), call_edge(B, C).
`))
	if err != nil {
		t.Fatal(err)
	}
	engineUnit, err := engineSchemaUnit()
	if err != nil {
		t.Fatal(err)
	}

	catalog := []parse.SourceUnit{declUnit, preludeUnit, engineUnit}
	schemaDecls := make(map[ast.PredicateSym]ast.Decl)
	for _, u := range []parse.SourceUnit{declUnit, preludeUnit} {
		for _, d := range u.Decls {
			if isPackageDecl(d) {
				continue
			}
			key := ast.PredicateSym{Symbol: "demo." + d.DeclaredAtom.Predicate.Symbol, Arity: d.DeclaredAtom.Predicate.Arity}
			copied := d
			copied.DeclaredAtom.Predicate = key
			schemaDecls[key] = copied
		}
	}
	for _, d := range engineUnit.Decls {
		if isPackageDecl(d) {
			continue
		}
		key := ast.PredicateSym{Symbol: "lintai." + d.DeclaredAtom.Predicate.Symbol, Arity: d.DeclaredAtom.Predicate.Arity}
		copied := d
		copied.DeclaredAtom.Predicate = key
		schemaDecls[key] = copied
	}

	ruleText := `
		Decl blocked_name(Name) descr [extensional()].
		Decl empty_rule_fact(Name) descr [extensional()].
		Decl seed_chain(A, B).
		seed_chain("fn:a", "fn:b").
		seed_chain(A, C) :- seed_chain(A, B), demo.call_edge(B, C).
		Decl reach_count(Caller, N).
		reach_count(Caller, N) :- demo.calls_reach(Caller, _) |> do fn:group_by(Caller), let N = fn:count().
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

	plan, perr := prepareProgram(catalog, schemaDecls, []string{"demo"}, output, []string{"violation"}, nil, []string{"demo.calls_reach"}, nil)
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
	baseStore.Add(ast.NewAtom("demo.hidden_base", ast.String("fn:a")))

	factCounts := map[ast.PredicateSym]int{
		{Symbol: "demo.fn", Arity: 3}:           4,
		{Symbol: "demo.call_edge", Arity: 2}:    3,
		{Symbol: "demo.unused_empty", Arity: 1}: 0,
		{Symbol: "demo.hidden_base", Arity: 1}:  1,
	}

	sharedStore := factstore.NewMultiIndexedArrayInMemoryStore()
	sharedStore.Add(ast.NewAtom("demo.calls_reach", ast.String("fn:a"), ast.String("fn:b")))
	sharedStore.Add(ast.NewAtom("demo.calls_reach", ast.String("fn:b"), ast.String("fn:c")))
	sharedStore.Add(ast.NewAtom("demo.calls_reach", ast.String("fn:a"), ast.String("fn:c")))
	sharedStore.Add(ast.NewAtom("demo.calls_reach", ast.String("fn:skip"), ast.String("fn:c")))
	callsReachSym := ast.PredicateSym{Symbol: "demo.calls_reach", Arity: 2}
	sharedInput := consumerSharedInput{
		id:         "demo.calls_reach/2",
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

	// Reference evaluation using Mangle's MergedStore directly.
	evalReference := func(withShared bool, limit int) (factstore.FactStore, map[ast.PredicateSym][]string, error) {
		physInfo := plan.info
		physStrata := plan.strata
		physPredToStratum := plan.predToStratum
		evalLimit := limit
		readViews := []factstore.ReadOnlyFactStore{
			newReferenceRestrictedStore(baseStore, plan.basePredicates),
			plan.ruleFacts,
		}
		if withShared {
			pruned, ok := pruneConsumerPlan(plan, []consumerSharedInput{sharedInput}, DefaultFactLimit, false)
			if !ok {
				t.Fatal("pruneConsumerPlan failed")
			}
			physInfo = pruned.info
			physStrata = pruned.strata
			physPredToStratum = pruned.predToStratum
			readViews = append(readViews, newReferenceRestrictedStore(sharedStore, map[ast.PredicateSym]struct{}{callsReachSym: {}}))
			if limit > 0 {
				evalLimit = limit - 4
			}
		}
		derived := factstore.NewMultiIndexedArrayInMemoryStore()
		for _, f := range plan.info.InitialFacts {
			derived.Add(f)
		}
		merged := factstore.NewMergedStore(readViews, derived)
		_, err := runEvaluation(physInfo, physStrata, physPredToStratum, merged, evalLimit, nil)
		if err != nil {
			return merged, nil, err
		}
		all := make(map[ast.PredicateSym][]string)
		for _, sym := range merged.ListPredicates() {
			all[sym] = collectAtomStrings(t, merged, sym)
		}
		return merged, all, nil
	}

	evalRouted := func(withShared bool, limit int) (*RoutedFactStore, map[ast.PredicateSym][]string, error) {
		physInfo := plan.info
		physStrata := plan.strata
		physPredToStratum := plan.predToStratum
		evalLimit := limit
		reads := newRoutedReadSet()
		if _, err := reads.add(baseStore, plan.basePredicates, factCounts); err != nil {
			t.Fatal(err)
		}
		if err := addRuleFactsToReadSet(&reads, plan.ruleFacts, plan.ruleFactCounts); err != nil {
			t.Fatal(err)
		}
		if withShared {
			pruned, ok := pruneConsumerPlan(plan, []consumerSharedInput{sharedInput}, DefaultFactLimit, false)
			if !ok {
				t.Fatal("pruneConsumerPlan failed")
			}
			for sym, st := range pruned.sharedStores {
				if _, err := reads.addOne(sym, st, pruned.sharedCounts); err != nil {
					t.Fatal(err)
				}
			}
			physInfo = pruned.info
			physStrata = pruned.strata
			physPredToStratum = pruned.predToStratum
			if limit > 0 {
				evalLimit = limit - 4
			}
		}
		if err := reads.validateProgram(physInfo); err != nil {
			t.Fatal(err)
		}
		derived := factstore.NewMultiIndexedArrayInMemoryStore()
		for _, f := range plan.info.InitialFacts {
			if _, routed := reads.readOnly[f.Predicate]; !routed {
				derived.Add(f)
			}
		}
		routed := reads.store(derived)
		_, err := runEvaluation(physInfo, physStrata, physPredToStratum, routed, evalLimit, nil)
		if err != nil {
			return routed, nil, err
		}
		all := make(map[ast.PredicateSym][]string)
		for _, sym := range routed.ListPredicates() {
			all[sym] = collectAtomStrings(t, routed, sym)
		}
		return routed, all, nil
	}

	// Verify exact fact-limit parity across every limit threshold from 1 to created+1.
	for _, withShared := range []bool{false, true} {
		refStore, refRows, err := evalReference(withShared, 0)
		if err != nil {
			t.Fatalf("reference eval (shared=%v): %v", withShared, err)
		}
		routedStore, routedRows, err := evalRouted(withShared, 0)
		if err != nil {
			t.Fatalf("routed eval (shared=%v): %v", withShared, err)
		}

		if routedStore.EstimateFactCount() != refStore.EstimateFactCount() {
			t.Fatalf("EstimateFactCount (shared=%v): routed=%d ref=%d",
				withShared, routedStore.EstimateFactCount(), refStore.EstimateFactCount())
		}

		// Routed ListPredicates includes empty_rule_fact/1 in addition to every predicate in refStore.
		emptyRuleFactSym := ast.PredicateSym{Symbol: "empty_rule_fact", Arity: 1}
		if len(routedRows[emptyRuleFactSym]) != 0 {
			t.Fatalf("empty_rule_fact had rows: %v", routedRows[emptyRuleFactSym])
		}
		delete(routedRows, emptyRuleFactSym)
		if !reflect.DeepEqual(routedRows, refRows) {
			t.Fatalf("rows mismatch (shared=%v):\nrouted=%+v\nref=%+v", withShared, routedRows, refRows)
		}

		baseAndInitial := 4 + 3 + 1 + 1 // base(7) + ruleFacts(1) + initial(1)
		offset := 0
		if withShared {
			baseAndInitial += 4
			offset = 4
		}
		created := refStore.EstimateFactCount() - baseAndInitial
		sawFail := false
		sawPass := false
		for target := 1; target <= created+1; target++ {
			limit := offset + target
			_, _, refErr := evalReference(withShared, limit)
			_, _, routedErr := evalRouted(withShared, limit)
			if (refErr != nil) != (routedErr != nil) {
				t.Fatalf("limit=%d parity mismatch (shared=%v): refErr=%v routedErr=%v", limit, withShared, refErr, routedErr)
			}
			if refErr != nil {
				sawFail = true
			} else {
				sawPass = true
			}
		}
		if !sawFail || !sawPass {
			t.Fatalf("expected both limit failure and pass across sweep (shared=%v): sawFail=%v sawPass=%v", withShared, sawFail, sawPass)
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
		id:         "demo.calls_reach_dup/2",
		store:      secondSpy,
		predicates: map[ast.PredicateSym]struct{}{callsReachSym: {}},
		counts:     map[ast.PredicateSym]int{callsReachSym: 4},
	}
	violations, perr := plan.evaluate(baseStore, factCounts, anchors, reportable, evalOptions{
		shared: []consumerSharedInput{sharedInput, duplicateShared},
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
				opts.shared = []consumerSharedInput{sharedInput}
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

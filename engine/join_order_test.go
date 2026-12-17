package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	mangleanalysis "codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"codeberg.org/TauCeti/mangle-go/parse"
	"github.com/bigbizze/lintai/backend"
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/facts"
	"github.com/bigbizze/lintai/internal/testpack"
	"github.com/bigbizze/lintai/observe"
	"github.com/bigbizze/lintai/runtime"
)

// countingReadStore wraps a ReadOnlyFactStore to count GetFacts calls, yielded
// rows, and the exact query sequence Mangle executes.
type countingReadStore struct {
	factstore.ReadOnlyFactStore
	mu          sync.Mutex
	lookups     int
	yieldedRows int
	queries     []recordedQuery
	byPredicate map[string]int
}

type recordedQuery struct {
	predicate  string
	boundMask  []bool
	boundArgs  []string
	yieldCount int
}

func newCountingReadStore(inner factstore.ReadOnlyFactStore) *countingReadStore {
	return &countingReadStore{
		ReadOnlyFactStore: inner,
		byPredicate:       make(map[string]int),
	}
}

func (s *countingReadStore) GetFacts(query ast.Atom, cb func(ast.Atom) error) error {
	mask := make([]bool, len(query.Args))
	bound := make([]string, len(query.Args))
	for i, arg := range query.Args {
		if _, isVar := arg.(ast.Variable); !isVar {
			mask[i] = true
			bound[i] = arg.String()
		}
	}
	yielded := 0
	err := s.ReadOnlyFactStore.GetFacts(query, func(atom ast.Atom) error {
		yielded++
		return cb(atom)
	})
	s.mu.Lock()
	s.lookups++
	s.yieldedRows += yielded
	s.byPredicate[query.Predicate.Symbol]++
	s.queries = append(s.queries, recordedQuery{
		predicate:  query.Predicate.Symbol,
		boundMask:  mask,
		boundArgs:  bound,
		yieldCount: yielded,
	})
	s.mu.Unlock()
	return err
}

func analyzeSnippet(t *testing.T, src string) (*mangleanalysis.ProgramInfo, []mangleanalysis.Nodeset, map[ast.PredicateSym]int) {
	t.Helper()
	unit, err := parse.Unit(strings.NewReader(splitConstantTerminators(src)))
	if err != nil {
		t.Fatalf("parse snippet: %v", err)
	}
	info, err := mangleanalysis.AnalyzeOneUnit(unit, nil)
	if err != nil {
		t.Fatalf("analyze snippet: %v", err)
	}
	strata, predToStratum, err := mangleanalysis.Stratify(mangleanalysis.Program{
		EdbPredicates: info.EdbPredicates,
		IdbPredicates: info.IdbPredicates,
		Rules:         info.Rules,
	})
	if err != nil {
		t.Fatalf("stratify snippet: %v", err)
	}
	return info, strata, predToStratum
}

func clausePremiseStrings(clause ast.Clause) []string {
	out := make([]string, len(clause.Premises))
	for i, p := range clause.Premises {
		out[i] = p.String()
	}
	return out
}

func findRuleClause(t *testing.T, info *mangleanalysis.ProgramInfo, head string) ast.Clause {
	t.Helper()
	for _, c := range info.Rules {
		if c.Head.Predicate.Symbol == head {
			return c
		}
	}
	t.Fatalf("clause for %q not found", head)
	return ast.Clause{}
}

// TestJoinOrderCycleWorkAvoidsCartesianAndPreservesTwoCycle verifies that the
// cycle query source(A), source(B), A != B, reach(A, B), reach(B, A) does not
// enumerate all source pairs on a growing sparse graph, keeps both directed
// findings of a 2-cycle, excludes self-pairs, and verifies the actual premise
// order executed by Mangle.
func TestJoinOrderCycleWorkAvoidsCartesianAndPreservesTwoCycle(t *testing.T) {
	runCycleSize := func(n int, reachIsEDB bool, disableReorder bool) (lookups int, pairs [][2]string, queries []recordedQuery, strategy string) {
		var prog string
		if reachIsEDB {
			prog = `
				Decl source(Node) descr [extensional()].
				Decl reach(From, To) descr [extensional()].
				Decl cycle(A, B).
				cycle(A, B) :- source(A), source(B), A != B, reach(A, B), reach(B, A).
			`
		} else {
			prog = `
				Decl source(Node) descr [extensional()].
				Decl edge(From, To) descr [extensional()].
				Decl reach(From, To).
				reach(A, B) :- edge(A, B).
				reach(A, C) :- edge(A, B), reach(B, C).
				Decl cycle(A, B).
				cycle(A, B) :- source(A), source(B), A != B, reach(A, B), reach(B, A).
			`
		}
		info, strata, predToStratum := analyzeSnippet(t, prog)

		rawBase := factstore.NewMultiIndexedArrayInMemoryStore()
		counts := map[ast.PredicateSym]int{}
		sourceSym := ast.PredicateSym{Symbol: "source", Arity: 1}
		for i := range n {
			rawBase.Add(ast.NewAtom("source", ast.String(fmt.Sprintf("n%d", i))))
		}
		counts[sourceSym] = n

		relName := "edge"
		if reachIsEDB {
			relName = "reach"
		}
		relSym := ast.PredicateSym{Symbol: relName, Arity: 2}
		// One 2-cycle (n0 <-> n1), one self-loop (n2 -> n2), and a short sparse chain.
		relRows := [][2]string{
			{"n0", "n1"},
			{"n1", "n0"},
			{"n2", "n2"},
			{"n3", "n4"},
			{"n4", "n5"},
		}
		for _, pair := range relRows {
			rawBase.Add(ast.NewAtom(relName, ast.String(pair[0]), ast.String(pair[1])))
		}
		counts[relSym] = len(relRows)

		evalInfo := info
		strategy = TimingStrategyOriginal
		if !disableReorder {
			planned := planJoinOrder(info, predToStratum, counts)
			if !planned.changed {
				t.Fatalf("expected cycle clause to be reordered (n=%d reachIsEDB=%v)", n, reachIsEDB)
			}
			evalInfo = planned.info
			if planned.reorderedStrata[predToStratum[ast.PredicateSym{Symbol: "cycle", Arity: 2}]] {
				strategy = TimingStrategyReordered
			}
		}

		wrappedBase := newCountingReadStore(rawBase)
		derived := factstore.NewMultiIndexedArrayInMemoryStore()
		store := factstore.NewMergedStore([]factstore.ReadOnlyFactStore{wrappedBase}, derived)
		if _, err := runEvaluation(evalInfo, strata, predToStratum, store, 0, nil); err != nil {
			t.Fatalf("eval cycle (n=%d reachIsEDB=%v disable=%v): %v", n, reachIsEDB, disableReorder, err)
		}

		_ = store.GetFacts(ast.NewQuery(ast.PredicateSym{Symbol: "cycle", Arity: 2}), func(atom ast.Atom) error {
			a, _ := atom.Args[0].(ast.Constant).StringValue()
			b, _ := atom.Args[1].(ast.Constant).StringValue()
			pairs = append(pairs, [2]string{a, b})
			return nil
		})
		slices.SortFunc(pairs, func(a, b [2]string) int {
			if a[0] != b[0] {
				return strings.Compare(a[0], b[0])
			}
			return strings.Compare(a[1], b[1])
		})
		return wrappedBase.lookups, pairs, wrappedBase.queries, strategy
	}

	wantPairs := [][2]string{{"n0", "n1"}, {"n1", "n0"}}

	// 1. Derived reach (IDB): original enumerates N^2 source pairs; reordered does O(N) lookups.
	var optSourceLookups25, optSourceLookups75 int
	for _, n := range []int{25, 75} {
		origLookups, origPairs, origQueries, _ := runCycleSize(n, false, true)
		optLookups, optPairs, optQueries, strategy := runCycleSize(n, false, false)
		if strategy != TimingStrategyReordered {
			t.Fatalf("n=%d: strategy = %q, want %q", n, strategy, TimingStrategyReordered)
		}
		if !reflect.DeepEqual(optPairs, wantPairs) || !reflect.DeepEqual(origPairs, wantPairs) {
			t.Fatalf("n=%d: pairs orig=%v opt=%v want=%v", n, origPairs, optPairs, wantPairs)
		}
		// Count source lookups and yielded source rows specifically.
		countSource := func(qs []recordedQuery) (calls, unindexedScans, yielded int) {
			for _, q := range qs {
				if q.predicate != "source" {
					continue
				}
				calls++
				if !q.boundMask[0] {
					unindexedScans++
				}
				yielded += q.yieldCount
			}
			return calls, unindexedScans, yielded
		}
		origSrcCalls, origUnindexed, origSrcYielded := countSource(origQueries)
		optSrcCalls, optUnindexed, optSrcYielded := countSource(optQueries)
		if n == 25 {
			optSourceLookups25 = optSrcCalls
		} else {
			optSourceLookups75 = optSrcCalls
		}
		// Original scans source(A) once and source(B) N times -> N*N+N yielded rows.
		if origUnindexed != n+1 || origSrcYielded != n*n+n {
			t.Fatalf("n=%d: unexpected original source work: calls=%d unindexed=%d yielded=%d",
				n, origSrcCalls, origUnindexed, origSrcYielded)
		}
		// Reordered scans source(A) once and probes source(B) only for reachable pairs.
		if optUnindexed != 1 {
			t.Fatalf("n=%d: expected exactly 1 unindexed source scan, got %d", n, optUnindexed)
		}
		if optSrcYielded >= n*2 {
			t.Fatalf("n=%d: reordered source yielded = %d, expected O(N) far below N^2 (orig=%d)", n, optSrcYielded, origSrcYielded)
		}
		if origLookups <= optLookups*10 {
			t.Fatalf("n=%d: expected reordered total base lookups (%d) far below original (%d)", n, optLookups, origLookups)
		}
	}
	if optSourceLookups25 != optSourceLookups75 {
		t.Fatalf("reordered source lookup count grew with unrelated nodes: N=25 -> %d, N=75 -> %d",
			optSourceLookups25, optSourceLookups75)
	}

	// 2. Base reach (EDB, sparse): starts at reach(A, B), never scans all N sources.
	optLookups25, optPairs25, optQueries25, _ := runCycleSize(25, true, false)
	optLookups100, optPairs100, _, _ := runCycleSize(100, true, false)
	if !reflect.DeepEqual(optPairs25, wantPairs) || !reflect.DeepEqual(optPairs100, wantPairs) {
		t.Fatalf("EDB reach pairs mismatch: 25=%v 100=%v want=%v", optPairs25, optPairs100, wantPairs)
	}
	if optLookups25 != optLookups100 {
		t.Fatalf("sparse EDB reach lookups grew with N: N=25 -> %d, N=100 -> %d", optLookups25, optLookups100)
	}
	if len(optQueries25) == 0 || optQueries25[0].predicate != "reach" {
		t.Fatalf("expected Mangle to query reach first for sparse EDB cycle, got %+v", optQueries25)
	}
}

// TestJoinOrderAmbientUseUnrelatedSitesDoNotMultiplyWork verifies that adding
// unrelated sites does not increase ambient join lookups or candidate rows, and
// that Source != /allowed runs before looking up site(Site, File).
func TestJoinOrderAmbientUseUnrelatedSitesDoNotMultiplyWork(t *testing.T) {
	for _, tc := range []struct {
		name   string
		clause string
	}{
		{
			name:   "site_first",
			clause: `violation(Site, Shell, Source) :- site(Site, File), reach(Shell, File), ambient_use(Site, Source, _), Source != /allowed.`,
		},
		{
			name:   "reach_first",
			clause: `violation(Site, Shell, Source) :- reach(Shell, File), site(Site, File), ambient_use(Site, Source, _), Source != /allowed.`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prog := fmt.Sprintf(`
				Decl edge(From, To) descr [extensional()].
				Decl site(Site, File) descr [extensional()].
				Decl ambient_use(Site, Source, Kind) descr [extensional()].
				Decl reach(Shell, File).
				reach(A, B) :- edge(A, B).
				reach(A, C) :- edge(A, B), reach(B, C).
				Decl violation(Site, Shell, Source).
				%s
			`, tc.clause)
			info, strata, predToStratum := analyzeSnippet(t, prog)

			measure := func(unrelatedSites int, disableReorder bool) (siteLookups int, siteYielded int, violations int, queriedAllowedSite bool) {
				rawBase := factstore.NewMultiIndexedArrayInMemoryStore()
				// 10 shells each reaching 10 files => 100 reachable (Shell, File) pairs.
				edgeCount := 0
				for s := range 10 {
					shell := fmt.Sprintf("shell%d.ts", s)
					for f := range 10 {
						file := fmt.Sprintf("mod%d.ts", f)
						rawBase.Add(ast.NewAtom("edge", ast.String(shell), ast.String(file)))
						edgeCount++
					}
				}
				siteCount := 0
				// 2 disallowed ambient uses + 1 allowed ambient use.
				rawBase.Add(ast.NewAtom("site", ast.String("amb_clock"), ast.String("mod0.ts")))
				rawBase.Add(ast.NewAtom("site", ast.String("amb_env"), ast.String("mod1.ts")))
				rawBase.Add(ast.NewAtom("site", ast.String("amb_ok"), ast.String("mod2.ts")))
				siteCount += 3
				for i := range unrelatedSites {
					file := fmt.Sprintf("mod%d.ts", i%10)
					rawBase.Add(ast.NewAtom("site", ast.String(fmt.Sprintf("unrelated_%d", i)), ast.String(file)))
					siteCount++
				}
				clock, _ := ast.Name("/clock")
				env, _ := ast.Name("/env")
				allowed, _ := ast.Name("/allowed")
				read, _ := ast.Name("/read")
				rawBase.Add(ast.NewAtom("ambient_use", ast.String("amb_clock"), clock, read))
				rawBase.Add(ast.NewAtom("ambient_use", ast.String("amb_env"), env, read))
				rawBase.Add(ast.NewAtom("ambient_use", ast.String("amb_ok"), allowed, read))

				counts := map[ast.PredicateSym]int{
					{Symbol: "edge", Arity: 2}:        edgeCount,
					{Symbol: "site", Arity: 2}:        siteCount,
					{Symbol: "ambient_use", Arity: 3}: 3,
				}
				evalInfo := info
				if !disableReorder {
					planned := planJoinOrder(info, predToStratum, counts)
					if !planned.changed {
						t.Fatalf("expected ambient clause %s to be reordered", tc.name)
					}
					evalInfo = planned.info
				}
				wrappedBase := newCountingReadStore(rawBase)
				derived := factstore.NewMultiIndexedArrayInMemoryStore()
				store := factstore.NewMergedStore([]factstore.ReadOnlyFactStore{wrappedBase}, derived)
				if _, err := runEvaluation(evalInfo, strata, predToStratum, store, 0, nil); err != nil {
					t.Fatalf("eval ambient: %v", err)
				}
				_ = store.GetFacts(ast.NewQuery(ast.PredicateSym{Symbol: "violation", Arity: 3}), func(ast.Atom) error {
					violations++
					return nil
				})
				for _, q := range wrappedBase.queries {
					if q.predicate == "site" {
						siteLookups++
						siteYielded += q.yieldCount
						if len(q.boundArgs) > 0 && q.boundArgs[0] == `"amb_ok"` {
							queriedAllowedSite = true
						}
					}
				}
				return siteLookups, siteYielded, violations, queriedAllowedSite
			}

			optLookupsSmall, optYieldSmall, vSmall, queriedAllowedSmall := measure(20, false)
			optLookupsLarge, optYieldLarge, vLarge, queriedAllowedLarge := measure(400, false)
			_, origYieldLarge, vOrig, _ := measure(400, true)

			// 2 disallowed ambient sites * 10 shells reaching each file = 20 violations.
			if vSmall != 20 || vLarge != 20 || vOrig != 20 {
				t.Fatalf("violations mismatch: small=%d large=%d orig=%d want=20", vSmall, vLarge, vOrig)
			}
			if optLookupsSmall != optLookupsLarge || optYieldSmall != optYieldLarge {
				t.Fatalf("ambient join work grew with unrelated sites: small=(%d lookups, %d rows) large=(%d lookups, %d rows)",
					optLookupsSmall, optYieldSmall, optLookupsLarge, optYieldLarge)
			}
			if optLookupsLarge != 2 {
				t.Fatalf("expected exactly 2 indexed site lookups (filtered out /allowed), got %d", optLookupsLarge)
			}
			if queriedAllowedSmall || queriedAllowedLarge {
				t.Fatalf("Source != /allowed was not applied before site(Site, File) lookup")
			}
			if origYieldLarge <= optYieldLarge*50 {
				t.Fatalf("expected original yielded site rows (%d) to be much larger than reordered (%d)", origYieldLarge, optYieldLarge)
			}
		})
	}
}

// TestJoinOrderNegAtomAndIneqReplacement verifies that NegAtom and Ineq are
// placed immediately after the positive atoms that bind all their variables,
// and that wildcards, repeated variables, unknown costs, ties, and recursive
// clauses are handled according to the contract.
func TestJoinOrderNegAtomAndIneqReplacement(t *testing.T) {
	t.Run("negatom_and_ineq_placed_immediately_after_binders", func(t *testing.T) {
		info, _, predToStratum := analyzeSnippet(t, `
			Decl big(A, B) descr [extensional()].
			Decl small(B, C) descr [extensional()].
			Decl skip_c(C) descr [extensional()].
			Decl skip_pair(A, C) descr [extensional()].
			Decl out(A, B, C).
			out(A, B, C) :- big(A, B), small(B, C), !skip_c(C), B != C, !skip_pair(A, C).
		`)
		counts := map[ast.PredicateSym]int{
			{Symbol: "big", Arity: 2}:       1000,
			{Symbol: "small", Arity: 2}:     5,
			{Symbol: "skip_c", Arity: 1}:    2,
			{Symbol: "skip_pair", Arity: 2}: 2,
		}
		planned := planJoinOrder(info, predToStratum, counts)
		if !planned.changed {
			t.Fatal("expected clause to be reordered")
		}
		got := clausePremiseStrings(findRuleClause(t, planned.info, "out"))
		want := []string{
			"small(B,C)",
			"!skip_c(C)",
			"B != C",
			"big(A,B)",
			"!skip_pair(A,C)",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("reordered premises = %v, want %v", got, want)
		}
	})

	t.Run("wildcards_do_not_create_false_connectivity_and_repeated_vars_preserved", func(t *testing.T) {
		info, strata, predToStratum := analyzeSnippet(t, `
			Decl a(X, Y) descr [extensional()].
			Decl b(Z, W) descr [extensional()].
			Decl link(X, W) descr [extensional()].
			Decl diag(X, Y) descr [extensional()].
			Decl out(X, W).
			out(X, W) :- a(X, _), b(_, W), link(X, W), diag(X, X).
		`)
		counts := map[ast.PredicateSym]int{
			{Symbol: "a", Arity: 2}:    10,
			{Symbol: "b", Arity: 2}:    50,
			{Symbol: "link", Arity: 2}: 100,
			{Symbol: "diag", Arity: 2}: 100,
		}
		planned := planJoinOrder(info, predToStratum, counts)
		if !planned.changed {
			t.Fatal("expected clause to be reordered")
		}
		got := clausePremiseStrings(findRuleClause(t, planned.info, "out"))
		// After a(X, _), b(_, W) is NOT connected via _. diag(X, X) has all args bound (Tier 1),
		// then link(X, W) binds W (Tier 2), then b(_, W) is connected on W (Tier 2).
		want := []string{
			"a(X,_)",
			"diag(X,X)",
			"link(X,W)",
			"b(_,W)",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("premises = %v, want %v", got, want)
		}

		// Execute and verify repeated-var diag(X, X) and wildcards produce identical facts.
		raw := factstore.NewMultiIndexedArrayInMemoryStore()
		raw.Add(ast.NewAtom("a", ast.String("x1"), ast.String("u1")))
		raw.Add(ast.NewAtom("a", ast.String("x2"), ast.String("u2")))
		raw.Add(ast.NewAtom("b", ast.String("v1"), ast.String("w1")))
		raw.Add(ast.NewAtom("link", ast.String("x1"), ast.String("w1")))
		raw.Add(ast.NewAtom("link", ast.String("x2"), ast.String("w1")))
		raw.Add(ast.NewAtom("diag", ast.String("x1"), ast.String("x1")))
		raw.Add(ast.NewAtom("diag", ast.String("x2"), ast.String("x3")))

		derived := factstore.NewMultiIndexedArrayInMemoryStore()
		store := factstore.NewMergedStore([]factstore.ReadOnlyFactStore{raw}, derived)
		if _, err := runEvaluation(planned.info, strata, predToStratum, store, 0, nil); err != nil {
			t.Fatal(err)
		}
		var rows []string
		_ = store.GetFacts(ast.NewQuery(ast.PredicateSym{Symbol: "out", Arity: 2}), func(a ast.Atom) error {
			rows = append(rows, a.String())
			return nil
		})
		if !reflect.DeepEqual(rows, []string{`out("x1","w1")`}) {
			t.Fatalf("got rows %v, want [out(\"x1\",\"w1\")]", rows)
		}
	})

	t.Run("unknown_costs_and_ties_retain_original_order", func(t *testing.T) {
		info, _, predToStratum := analyzeSnippet(t, `
			Decl base(X, Y) descr [extensional()].
			Decl p(X, Y).
			Decl q(Y, Z).
			p(X, Y) :- base(X, Y).
			q(Y, Z) :- base(Y, Z).
			Decl out(X, Z).
			out(X, Z) :- p(X, Y), q(Y, Z).
		`)
		// Only base has a known count; p and q are IDBs with unknown counts.
		counts := map[ast.PredicateSym]int{{Symbol: "base", Arity: 2}: 100}
		planned := planJoinOrder(info, predToStratum, counts)
		if planned.changed {
			t.Fatalf("expected unknown-cost connected clause to keep original order, got %v",
				clausePremiseStrings(findRuleClause(t, planned.info, "out")))
		}

		// Tied base counts keep original position.
		infoTie, _, predToStratumTie := analyzeSnippet(t, `
			Decl a(X, Y) descr [extensional()].
			Decl b(Y, Z) descr [extensional()].
			Decl out(X, Z).
			out(X, Z) :- a(X, Y), b(Y, Z).
		`)
		plannedTie := planJoinOrder(infoTie, predToStratumTie, map[ast.PredicateSym]int{
			{Symbol: "a", Arity: 2}: 50,
			{Symbol: "b", Arity: 2}: 50,
		})
		if plannedTie.changed {
			t.Fatalf("expected equal-cost tie to keep original order, got %v",
				clausePremiseStrings(findRuleClause(t, plannedTie.info, "out")))
		}
	})

	t.Run("first_bound_column_index_preference", func(t *testing.T) {
		info, _, predToStratum := analyzeSnippet(t, `
			Decl seed(X) descr [extensional()].
			Decl const_first(Z, Tag, X) descr [extensional()].
			Decl var_first(X, Tag, Z) descr [extensional()].
			Decl out(X, Z).
			out(X, Z) :- seed(X), const_first(Z, /tag, X), var_first(X, /tag, Z).
		`)
		counts := map[ast.PredicateSym]int{
			{Symbol: "seed", Arity: 1}:        2,
			{Symbol: "const_first", Arity: 3}: 100,
			{Symbol: "var_first", Arity: 3}:   100,
		}
		planned := planJoinOrder(info, predToStratum, counts)
		if !planned.changed {
			t.Fatal("expected var_first to be preferred over const_first on equal counts")
		}
		got := clausePremiseStrings(findRuleClause(t, planned.info, "out"))
		want := []string{
			"seed(X)",
			"var_first(X,/tag,Z)",
			"const_first(Z,/tag,X)",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("premises = %v, want %v", got, want)
		}
	})

	t.Run("recursive_clauses_are_not_reordered", func(t *testing.T) {
		info, _, predToStratum := analyzeSnippet(t, `
			Decl big_edge(A, B) descr [extensional()].
			Decl small_tag(B) descr [extensional()].
			Decl reach(A, B).
			reach(A, B) :- big_edge(A, B).
			reach(A, C) :- big_edge(A, B), reach(B, C), small_tag(C).
		`)
		counts := map[ast.PredicateSym]int{
			{Symbol: "big_edge", Arity: 2}:  1000,
			{Symbol: "small_tag", Arity: 1}: 2,
		}
		planned := planJoinOrder(info, predToStratum, counts)
		if planned.changed {
			t.Fatalf("expected recursive clause not to be reordered")
		}
	})

	t.Run("per_analysis_planning_does_not_retain_counts_or_mutate_plan", func(t *testing.T) {
		info, _, predToStratum := analyzeSnippet(t, `
			Decl a(X, Y) descr [extensional()].
			Decl b(Y, Z) descr [extensional()].
			Decl out(X, Z).
			out(X, Z) :- a(X, Y), b(Y, Z).
		`)
		origOrder := clausePremiseStrings(findRuleClause(t, info, "out"))

		p1 := planJoinOrder(info, predToStratum, map[ast.PredicateSym]int{
			{Symbol: "a", Arity: 2}: 1000,
			{Symbol: "b", Arity: 2}: 5,
		})
		if !p1.changed {
			t.Fatal("expected reorder when b << a")
		}
		if got := clausePremiseStrings(findRuleClause(t, p1.info, "out")); !reflect.DeepEqual(got, []string{"b(Y,Z)", "a(X,Y)"}) {
			t.Fatalf("p1 order = %v, want [b(Y,Z) a(X,Y)]", got)
		}

		p2 := planJoinOrder(info, predToStratum, map[ast.PredicateSym]int{
			{Symbol: "a", Arity: 2}: 5,
			{Symbol: "b", Arity: 2}: 1000,
		})
		if p2.changed {
			t.Fatalf("expected original order when a << b, got %v", clausePremiseStrings(findRuleClause(t, p2.info, "out")))
		}
		if after := clausePremiseStrings(findRuleClause(t, info, "out")); !reflect.DeepEqual(after, origOrder) {
			t.Fatalf("plan info was mutated: got %v, want %v", after, origOrder)
		}
	})
}

// TestJoinOrderBarrierPreservation verifies that binding equalities, functions,
// external predicates (globs), builtins, and transforms stay in their original
// evaluation context and atoms never move across them.
func TestJoinOrderBarrierPreservation(t *testing.T) {
	t.Run("segments_reorder_without_crossing_eq_builtin_or_fn", func(t *testing.T) {
		info, _, predToStratum := analyzeSnippet(t, `
			Decl big1(A, B) descr [extensional()].
			Decl small1(A, B) descr [extensional()].
			Decl big2(C, D) descr [extensional()].
			Decl small2(C, D) descr [extensional()].
			Decl out(A, D).
			out(A, D) :- big1(A, B), small1(A, B), C = fn:plus(B, 1), C > 0, big2(C, D), small2(C, D), D != 99.
		`)
		counts := map[ast.PredicateSym]int{
			{Symbol: "big1", Arity: 2}:   500,
			{Symbol: "small1", Arity: 2}: 3,
			{Symbol: "big2", Arity: 2}:   500,
			{Symbol: "small2", Arity: 2}: 3,
		}
		planned := planJoinOrder(info, predToStratum, counts)
		if !planned.changed {
			t.Fatal("expected segments around barriers to reorder")
		}
		got := clausePremiseStrings(findRuleClause(t, planned.info, "out"))
		want := []string{
			"small1(A,B)",
			"big1(A,B)",
			"C = fn:plus(B,1)",
			":gt(C,0)",
			"small2(C,D)",
			"D != 99",
			"big2(C,D)",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("premises = %v, want %v", got, want)
		}
	})

	t.Run("transform_clause_stays_untouched", func(t *testing.T) {
		info, _, predToStratum := analyzeSnippet(t, `
			Decl big(A, B) descr [extensional()].
			Decl small(B) descr [extensional()].
			Decl agg(B, N).
			agg(B, N) :- big(A, B), small(B) |> do fn:group_by(B), let N = fn:count().
		`)
		counts := map[ast.PredicateSym]int{
			{Symbol: "big", Arity: 2}:   500,
			{Symbol: "small", Arity: 1}: 2,
		}
		planned := planJoinOrder(info, predToStratum, counts)
		if planned.changed {
			t.Fatalf("expected transform clause not to be reordered, got %v",
				clausePremiseStrings(findRuleClause(t, planned.info, "agg")))
		}
	})

	t.Run("empty_relation_does_not_cross_external_glob_barrier", func(t *testing.T) {
		catalog, schemaDecls := typeScriptCatalogForTest(t)
		items := []testFact{
			{Relation: "module", Values: []facts.Value{facts.String("src/a.ts")}},
			{Relation: "location", Values: []facts.Value{facts.String("src/a.ts"), facts.String("src/a.ts"), facts.Number(1), facts.Number(1), facts.Number(1), facts.Number(2)}},
		}
		items, anchors, reportable := qualifyTestFacts(t, items)
		base, err := testStore(items)
		if err != nil {
			t.Fatal(err)
		}
		// ts.ambient_use has 0 rows; if it crossed lintai.glob(M, "["), the invalid
		// glob pattern error would be suppressed.
		output := runtime.ProgramOutput{Text: `
			Decl v(M).
			v(M) :- ts.module(M), lintai.glob(M, "["), ts.ambient_use(_, _, _).
		`}
		var timing RuleTiming
		_, perr := evaluateProgram(base, catalog, schemaDecls, anchors, reportable, []string{"ts"}, output, []string{"v"}, nil, evalOptions{timing: &timing})
		if perr == nil || perr.phase != "evaluation" {
			t.Fatalf("expected glob evaluation error, got %v", perr)
		}
		// Non-limit error must NOT trigger fallback.
		if timing.FallbackUS != nil {
			t.Fatalf("non-limit error triggered fallback: fallback_us=%d", *timing.FallbackUS)
		}
	})
}

// TestJoinOrderDifferentialParity checks full output parity (diagnostics,
// explanations, suppressions, coverage, fact revision) between the reordered
// evaluator and the internal reference path with 1 and multiple workers on both
// clean and planted inputs.
func TestJoinOrderDifferentialParity(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}

	makeWorkspace := func(t *testing.T, planted bool) (string, *timingFixtureProducer) {
		t.Helper()
		workspace := t.TempDir()
		// Rule 1: cycle rule (reordered).
		writeTestFile(t, workspace, "lintai-rules/cycles.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("parity.cycles").version(1)
	.program(dl`+"`"+`
		Decl reach(A, B).
		reach(A, B) :- graph.edge(A, B).
		reach(A, C) :- graph.edge(A, B), reach(B, C).
		Decl cycle(A, B).
		cycle(A, B) :- graph.node(A, _), graph.node(B, _), A != B, reach(A, B), reach(B, A).
	`+"`"+`)
	.report("cycle")
	.message((row) => `+"`${row.A} <-> ${row.B}`"+`);
`)
		// Rule 2: ambient-like rule with negation, inequality, and glob barrier (reordered).
		writeTestFile(t, workspace, "lintai-rules/selective.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("parity.selective").version(1)
	.facts(() => ({ wanted: [["g1"]], banned: [["n3"]] }))
	.program(dl`+"`"+`
		Decl wanted(Group) descr [extensional()].
		Decl banned(Node) descr [extensional()].
		Decl hit(Node, Group).
		hit(Node, Group) :- graph.node(Node, Group), graph.edge(Node, Next), wanted(Group), Next != Node, !banned(Next), lintai.glob(Node, "n*").
	`+"`"+`)
	.report("hit")
	.message((row) => `+"`${row.Node}:${row.Group}`"+`);
`)
		// Rule 3: suppression-capable rule.
		writeTestFile(t, workspace, "lintai-rules/suppressed.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("parity.suppressed").version(1)
	.facts(() => ({ target: [["g2"]] }))
	.program(dl`+"`"+`
		Decl target(Group) descr [extensional()].
		Decl flagged(Node, Group).
		flagged(Node, Group) :- graph.node(Node, Group), target(Group).
	`+"`"+`)
	.report("flagged")
	.suppression("flagged", { by: ["Group"] })
	.message((row) => `+"`flagged ${row.Node}`"+`);
`)

		prod := newTimingFixtureProducer()
		if planted {
			prod.nodes = [][2]string{
				{"n1", "g1"},
				{"n2", "g1"},
				{"n3", "g2"},
				{"n4", "g1"},
				{"n5", "g2"},
				{"n6", "g3"},
			}
			prod.edges = [][2]string{
				{"n1", "n2"},
				{"n2", "n1"}, // 2-cycle
				{"n4", "n4"}, // self-loop (must be excluded by A != B)
				{"n1", "n3"}, // filtered by !banned(n3)
				{"n5", "n6"},
			}
		} else {
			prod.nodes = [][2]string{
				{"n1", "g3"},
				{"n2", "g3"},
				{"n3", "g3"},
			}
			prod.edges = [][2]string{
				{"n1", "n2"},
				{"n2", "n3"},
			}
		}
		root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
		return root, prod
	}

	for _, tc := range []struct {
		name    string
		planted bool
	}{
		{name: "clean", planted: false},
		{name: "planted", planted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, prod := makeWorkspace(t, tc.planted)
			if tc.planted {
				seedSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1}, prod)
				if _, err := seedSession.UpdateSuppressions(context.Background(), SuppressionUpdate{Rules: []string{"parity.suppressed"}}); err != nil {
					t.Fatalf("seed suppressions: %v", err)
				}
			}
			for _, workers := range []int{1, 4} {
				refSession := openTestSession(t, Config{
					WorkspaceRoot: root,
					RuleWorkers:   workers,
					Explain:       true,
				}, prod)
				refSession.hooks.disableJoinReorder = true

				optSession := openTestSession(t, Config{
					WorkspaceRoot: root,
					RuleWorkers:   workers,
					Explain:       true,
				}, prod)

				refRes, err := refSession.Check(context.Background())
				if err != nil {
					t.Fatalf("workers=%d ref check: %v", workers, err)
				}
				_, refRun, err := refSession.analyze(context.Background())
				if err != nil {
					t.Fatalf("workers=%d ref analyze: %v", workers, err)
				}
				var optTimings *TimingReport
				optRes, err := optSession.Check(WithTimingSink(context.Background(), func(r TimingReport) {
					optTimings = &r
				}))
				if err != nil {
					t.Fatalf("workers=%d opt check: %v", workers, err)
				}
				_, optRun, err := optSession.analyze(context.Background())
				if err != nil {
					t.Fatalf("workers=%d opt analyze: %v", workers, err)
				}

				if !reflect.DeepEqual(optRes.Diagnostics, refRes.Diagnostics) {
					t.Fatalf("workers=%d diagnostics mismatch:\nopt: %+v\nref: %+v", workers, optRes.Diagnostics, refRes.Diagnostics)
				}
				if !reflect.DeepEqual(optRes.Suppressed, refRes.Suppressed) {
					t.Fatalf("workers=%d suppressed mismatch", workers)
				}
				if !reflect.DeepEqual(optRes.UnusedSuppressions, refRes.UnusedSuppressions) {
					t.Fatalf("workers=%d unused suppressions mismatch", workers)
				}
				if optRes.FactRevision != refRes.FactRevision || optRes.RulesLoaded != refRes.RulesLoaded {
					t.Fatalf("workers=%d metadata mismatch: opt=(%s,%d) ref=(%s,%d)",
						workers, optRes.FactRevision, optRes.RulesLoaded, refRes.FactRevision, refRes.RulesLoaded)
				}
				if !reflect.DeepEqual(optRes.AnalyzedFiles, refRes.AnalyzedFiles) || !reflect.DeepEqual(optRes.Warnings, refRes.Warnings) {
					t.Fatalf("workers=%d files/warnings mismatch", workers)
				}
				if !reflect.DeepEqual(optRun.coverage, refRun.coverage) {
					t.Fatalf("workers=%d coverage mismatch:\nopt: %+v\nref: %+v", workers, optRun.coverage, refRun.coverage)
				}
				if tc.planted {
					if len(optRes.Diagnostics) == 0 {
						t.Fatalf("workers=%d expected planted violations", workers)
					}
					if len(optRes.Suppressed) == 0 {
						t.Fatalf("workers=%d expected planted suppressions", workers)
					}
					for _, d := range optRes.Diagnostics {
						if len(d.Explanation) == 0 {
							t.Fatalf("workers=%d missing explanation on %+v", workers, d)
						}
					}
					// Confirm at least one stratum was actually reordered.
					sawReordered := false
					if optTimings != nil {
						for _, r := range optTimings.Rules {
							for _, s := range r.Strata {
								if s.Strategy == TimingStrategyReordered {
									sawReordered = true
								}
							}
						}
					}
					if !sawReordered {
						t.Fatalf("workers=%d expected at least one reordered stratum in timings: %+v", workers, optTimings)
					}
				}
			}
		})
	}
}

// limitSkewProducer supplies 3 base relations designed to exercise both fact
// limit outcomes: (1) original exceeds while reordered passes, and (2)
// reordered exceeds due to key skew and falls back once to original.
type limitSkewProducer struct {
	description facts.ProducerDescription
	small       [][2]string // (K, X)
	medium      [][2]string // (K, Y)
	filter      [][2]string // (X, Z)
}

func newLimitSkewProducer() *limitSkewProducer {
	description := facts.ProducerDescription{
		Namespace: "skew", ImplementationID: "fixture.skew",
		ImplementationStamp: "skew-v1", ContractVersion: "skew-contract/1",
		EffectiveConfiguration: map[string]any{},
		Schema: facts.Schema{
			Declarations: strings.Join([]string{
				`Decl small(K, X) descr [extensional(), arg(K, "k"), arg(X, "x")].`,
				`Decl medium(K, Y) descr [extensional(), arg(K, "k"), arg(Y, "y")].`,
				`Decl filter(X, Z) descr [extensional(), arg(X, "x"), arg(Z, "z")].`,
			}, "\n"),
		},
		BaseRelations: []facts.RelationDescription{
			{
				Predicate: facts.Predicate{Name: "skew.small", Arity: 2},
				Arguments: []facts.ArgumentDescription{
					{Name: "K", Representations: []facts.ValueKind{facts.StringKind}, Role: facts.EntityRole, ReportSupport: facts.ReportRequired},
					{Name: "X", Representations: []facts.ValueKind{facts.StringKind}, Role: facts.EntityRole, ReportSupport: facts.ReportRequired},
				},
			},
			{
				Predicate: facts.Predicate{Name: "skew.medium", Arity: 2},
				Arguments: []facts.ArgumentDescription{
					{Name: "K", Representations: []facts.ValueKind{facts.StringKind}, Role: facts.EntityRole, ReportSupport: facts.ReportRequired},
					{Name: "Y", Representations: []facts.ValueKind{facts.StringKind}, Role: facts.ValueRole, ReportSupport: facts.ReportNone},
				},
			},
			{
				Predicate: facts.Predicate{Name: "skew.filter", Arity: 2},
				Arguments: []facts.ArgumentDescription{
					{Name: "X", Representations: []facts.ValueKind{facts.StringKind}, Role: facts.EntityRole, ReportSupport: facts.ReportRequired},
					{Name: "Z", Representations: []facts.ValueKind{facts.StringKind}, Role: facts.ValueRole, ReportSupport: facts.ReportNone},
				},
			},
		},
	}
	small := make([][2]string, 0, 10)
	for i := range 10 {
		small = append(small, [2]string{"hot", fmt.Sprintf("x%d", i)})
	}
	medium := make([][2]string, 0, 12)
	for i := range 5 {
		medium = append(medium, [2]string{"hot", fmt.Sprintf("y%d", i)})
	}
	for i := range 7 {
		medium = append(medium, [2]string{fmt.Sprintf("cold%d", i), "y0"})
	}
	filter := make([][2]string, 0, 15)
	filter = append(filter, [2]string{"x0", "z0"})
	for i := 1; i < 15; i++ {
		filter = append(filter, [2]string{fmt.Sprintf("unrelated%d", i), fmt.Sprintf("z%d", i)})
	}
	return &limitSkewProducer{
		description: description,
		small:       small,
		medium:      medium,
		filter:      filter,
	}
}

func (p *limitSkewProducer) Describe() (facts.ProducerDescription, error) { return p.description, nil }
func (p *limitSkewProducer) Prepare(_ context.Context, req backend.CollectionRequest, _ observe.Mode) (backend.Generation, error) {
	return limitSkewGeneration{producer: p}, nil
}
func (p *limitSkewProducer) Close() error { return nil }

type limitSkewGeneration struct {
	producer *limitSkewProducer
}

func (g limitSkewGeneration) Metadata() backend.GenerationMetadata {
	return backend.GenerationMetadata{
		InputRevision: "skew-rev-1",
		AnalyzedFiles: []string{"skew/data.txt"},
	}
}

func (g limitSkewGeneration) Emit(_ context.Context, builder *facts.Builder) error {
	smallRel, err := builder.Relation("small", 2)
	if err != nil {
		return err
	}
	mediumRel, err := builder.Relation("medium", 2)
	if err != nil {
		return err
	}
	filterRel, err := builder.Relation("filter", 2)
	if err != nil {
		return err
	}
	anchored := map[string]bool{}
	addAnchor := func(id string, line int) {
		if anchored[id] {
			return
		}
		anchored[id] = true
		builder.Anchor(id, facts.AnchorSupport{
			Location: diagnostics.SourceLocation{
				File: "skew/data.txt", StartLine: line, StartColumn: 1, EndLine: line, EndColumn: 4,
			},
			Description: id,
		})
	}
	line := 1
	for _, r := range g.producer.small {
		addAnchor(r[0], line)
		addAnchor(r[1], line)
		line++
		builder.Add(smallRel, facts.String(r[0]), facts.String(r[1]))
	}
	for _, r := range g.producer.medium {
		addAnchor(r[0], line)
		line++
		builder.Add(mediumRel, facts.String(r[0]), facts.String(r[1]))
	}
	for _, r := range g.producer.filter {
		addAnchor(r[0], line)
		line++
		builder.Add(filterRel, facts.String(r[0]), facts.String(r[1]))
	}
	return nil
}

// TestJoinOrderFactLimitPassesAndFallsBackOnce verifies:
//  1. A cycle rule whose original order exceeds factLimit completes under the
//     reordered plan with strategy="reordered" and no fallback.
//  2. A skewed join whose reordered plan exceeds factLimit discards the partial
//     store, falls back once to the original plan, reports both attempts in
//     timings (evaluation_us >= fallback_us, final strata strategy="original"),
//     and invokes message callbacks only once per final finding.
//  3. When both reordered and original plans exceed factLimit, fallback runs
//     once and surfaces the original plan's error with empty strata.
func TestJoinOrderFactLimitPassesAndFallsBackOnce(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("original_exceeds_reordered_passes", func(t *testing.T) {
		workspace := t.TempDir()
		writeTimingRule(t, workspace, "lintai-rules/cycle.ts", "limit.cycle", `
			Decl cycle(A, B).
			cycle(A, B) :- graph.node(A, _), graph.node(B, _), A != B, graph.edge(A, B), graph.edge(B, A).
		`, "cycle")
		prod := newTimingFixtureProducer()
		prod.nodes = make([][2]string, 20)
		for i := range 20 {
			prod.nodes[i] = [2]string{fmt.Sprintf("n%d", i), "g1"}
		}
		prod.edges = [][2]string{{"n0", "n1"}, {"n1", "n0"}}
		root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

		// Original order forms 20*20=400 pairs (> 50); reordered starts at edge (2 rows).
		refSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 50}, prod)
		refSession.hooks.disableJoinReorder = true
		refRes, err := refSession.Check(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(refRes.Diagnostics) != 1 || refRes.Diagnostics[0].Phase != "evaluation" {
			t.Fatalf("expected original plan to fail fact limit, got %+v", refRes.Diagnostics)
		}

		optSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 50}, prod)
		var report *TimingReport
		optRes, err := optSession.Check(WithTimingSink(context.Background(), func(r TimingReport) {
			report = &r
		}))
		if err != nil {
			t.Fatal(err)
		}
		if len(optRes.Diagnostics) != 2 {
			t.Fatalf("expected 2 directed cycle findings, got %+v", optRes.Diagnostics)
		}
		if report == nil || len(report.Rules) != 1 {
			t.Fatalf("unexpected timing report: %+v", report)
		}
		rt := report.Rules[0]
		if rt.Status != TimingStatusCompleted || rt.FallbackUS != nil {
			t.Fatalf("expected completed without fallback, got %+v", rt)
		}
		if len(rt.Strata) != 1 || rt.Strata[0].Strategy != TimingStrategyReordered {
			t.Fatalf("expected reordered stratum strategy, got %+v", rt.Strata)
		}
	})

	t.Run("reordered_exceeds_falls_back_once_and_passes", func(t *testing.T) {
		workspace := t.TempDir()
		// Message callback counts invocations via a counter inside JS to verify
		// callbacks are never repeated after fallback.
		writeTestFile(t, workspace, "lintai-rules/skew.ts", `import { dl, rule } from "@lintai/sdk";
let calls = 0;
export default rule("limit.skew").version(1)
	.program(dl`+"`"+`
		Decl hit(K, X, Y, Z).
		hit(K, X, Y, Z) :- skew.filter(X, Z), skew.small(K, X), skew.medium(K, Y).
	`+"`"+`)
	.report("hit")
	.message((row) => {
		calls += 1;
		return `+"`${row.K}:${row.X}:${row.Y}:${calls}`"+`;
	});
`)
		prod := newLimitSkewProducer()
		root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

		// FactLimit=25: reordered small(10)*medium(5)=50 > 25 triggers fallback;
		// original filter(15)->small(1)->medium(5) stays <= 15 and passes with 5 rows.
		session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 25}, prod)
		var report *TimingReport
		res, err := session.Check(WithTimingSink(context.Background(), func(r TimingReport) {
			report = &r
		}))
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Diagnostics) != 5 {
			t.Fatalf("expected 5 findings after fallback, got %d: %+v", len(res.Diagnostics), res.Diagnostics)
		}
		for i, d := range res.Diagnostics {
			wantSuffix := fmt.Sprintf(":%d", i+1)
			if !strings.HasSuffix(d.Message, wantSuffix) {
				t.Fatalf("finding %d message %q suggests repeated message callback (want suffix %q)", i, d.Message, wantSuffix)
			}
		}
		if report == nil || len(report.Rules) != 1 {
			t.Fatalf("unexpected timing report: %+v", report)
		}
		rt := report.Rules[0]
		if rt.Status != TimingStatusCompleted {
			t.Fatalf("status = %q, want completed", rt.Status)
		}
		if rt.EvaluationUS == nil || rt.FallbackUS == nil {
			t.Fatalf("expected both evaluation_us and fallback_us to be set: %+v", rt)
		}
		if *rt.EvaluationUS < *rt.FallbackUS {
			t.Fatalf("evaluation_us (%d) must include fallback_us (%d)", *rt.EvaluationUS, *rt.FallbackUS)
		}
		if len(rt.Strata) != 1 || rt.Strata[0].Strategy != TimingStrategyOriginal {
			t.Fatalf("expected final attempt strata with strategy=original, got %+v", rt.Strata)
		}
		raw, err := json.Marshal(rt)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"fallback_us":`) {
			t.Fatalf("expected fallback_us in JSON: %s", raw)
		}
	})

	t.Run("reordered_and_original_both_exceed_reports_original_error", func(t *testing.T) {
		workspace := t.TempDir()
		writeTestFile(t, workspace, "lintai-rules/skew_fail.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("limit.skew-fail").version(1)
	.program(dl`+"`"+`
		Decl hit(K, X, Y, Z).
		hit(K, X, Y, Z) :- skew.filter(X, Z), skew.small(K, X), skew.medium(K, Y).
	`+"`"+`)
	.report("hit")
	.message(() => "hit");
`)
		prod := newLimitSkewProducer()
		root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

		// FactLimit=5: both reordered (50) and original (15) exceed limit.
		session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 5}, prod)
		var report *TimingReport
		res, err := session.Check(WithTimingSink(context.Background(), func(r TimingReport) {
			report = &r
		}))
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Diagnostics) != 1 || res.Diagnostics[0].Phase != "evaluation" {
			t.Fatalf("expected evaluation error diagnostic, got %+v", res.Diagnostics)
		}
		if report == nil || len(report.Rules) != 1 {
			t.Fatalf("unexpected timing report: %+v", report)
		}
		rt := report.Rules[0]
		if rt.Status != TimingStatusFailed || rt.FallbackUS == nil || len(rt.Strata) != 0 {
			t.Fatalf("expected failed rule with fallback_us and empty strata, got %+v", rt)
		}
	})
}

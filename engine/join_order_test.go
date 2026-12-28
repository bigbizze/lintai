package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	mangleanalysis "codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"codeberg.org/TauCeti/mangle-go/parse"
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/facts"
	"github.com/bigbizze/lintai/runtime"
)

// countingReadStore wraps a ReadOnlyFactStore to count GetFacts calls and the
// exact query sequence Mangle executes.
type countingReadStore struct {
	factstore.ReadOnlyFactStore
	lookups int
	queries []recordedQuery
}

type recordedQuery struct {
	predicate  string
	boundMask  []bool
	boundArgs  []string
	yieldCount int
}

func newCountingReadStore(inner factstore.ReadOnlyFactStore) *countingReadStore {
	return &countingReadStore{ReadOnlyFactStore: inner}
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
	s.lookups++
	s.queries = append(s.queries, recordedQuery{
		predicate:  query.Predicate.Symbol,
		boundMask:  mask,
		boundArgs:  bound,
		yieldCount: yielded,
	})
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
			planned := planJoinOrder(info, predToStratum, counts, nil)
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
					planned := planJoinOrder(info, predToStratum, counts, nil)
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

			optLookupsSmall, optYieldSmall, vSmall, queriedAllowedSmall := measure(40, false)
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
		planned := planJoinOrder(info, predToStratum, counts, nil)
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
		planned := planJoinOrder(info, predToStratum, counts, nil)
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
		planned := planJoinOrder(info, predToStratum, counts, nil)
		if planned.changed {
			t.Fatalf("expected unknown-cost connected clause to keep original order, got %v",
				clausePremiseStrings(findRuleClause(t, planned.info, "out")))
		}

		// Two unsized atoms of different arity keep original order.
		infoDiffArity, _, predToStratumDiffArity := analyzeSnippet(t, `
			Decl raw3(X, File, Layer) descr [extensional()].
			Decl raw1(X) descr [extensional()].
			Decl wide(X, File, Layer).
			Decl narrow(X).
			wide(X, File, Layer) :- raw3(X, File, Layer).
			narrow(X) :- raw1(X).
			Decl out(X, File, Layer).
			out(X, File, Layer) :- wide(X, File, Layer), narrow(X).
		`)
		plannedDiffArity := planJoinOrder(infoDiffArity, predToStratumDiffArity, map[ast.PredicateSym]int{}, nil)
		if plannedDiffArity.changed {
			t.Fatalf("expected unsized atoms of different arity to keep original order, got %v",
				clausePremiseStrings(findRuleClause(t, plannedDiffArity.info, "out")))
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
		}, nil)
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
		planned := planJoinOrder(info, predToStratum, counts, nil)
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
		planned := planJoinOrder(info, predToStratum, counts, nil)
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
		}, nil)
		if !p1.changed {
			t.Fatal("expected reorder when b << a")
		}
		if got := clausePremiseStrings(findRuleClause(t, p1.info, "out")); !reflect.DeepEqual(got, []string{"b(Y,Z)", "a(X,Y)"}) {
			t.Fatalf("p1 order = %v, want [b(Y,Z) a(X,Y)]", got)
		}

		p2 := planJoinOrder(info, predToStratum, map[ast.PredicateSym]int{
			{Symbol: "a", Arity: 2}: 5,
			{Symbol: "b", Arity: 2}: 1000,
		}, nil)
		if p2.changed {
			t.Fatalf("expected original order when a << b, got %v", clausePremiseStrings(findRuleClause(t, p2.info, "out")))
		}
		if after := clausePremiseStrings(findRuleClause(t, info, "out")); !reflect.DeepEqual(after, origOrder) {
			t.Fatalf("plan info was mutated: got %v, want %v", after, origOrder)
		}
	})
}

func TestJoinOrderRequiredOrders(t *testing.T) {
	scopeChainProg := `
		Decl seed_scope(F, File) descr [extensional()].
		Decl seed_flagged(T) descr [extensional()].
		Decl link(F, S) descr [extensional()].
		Decl param(S, T) descr [extensional()].
		Decl scope(F, File).
		Decl flagged(T).
		scope(F, File) :- seed_scope(F, File).
		flagged(T) :- seed_flagged(T).
		Decl out(F).
		out(F) :- scope(F, File), link(F, S), param(S, T), flagged(T).
	`
	ambientReachFirstProg := `
		Decl edge(A, B) descr [extensional()].
		Decl site(Site, File) descr [extensional()].
		Decl use(Site, Source, Kind) descr [extensional()].
		Decl reach(Shell, File).
		reach(A, B) :- edge(A, B).
		reach(A, C) :- edge(A, B), reach(B, C).
		Decl out(Site, Shell, Source).
		out(Site, Shell, Source) :- reach(Shell, File), site(Site, File), use(Site, Source, _).
	`

	cases := []struct {
		name        string
		prog        string
		counts      map[ast.PredicateSym]int
		wantOrder   []string
		wantChanged bool
	}{
		{
			name: "unsized_first_growing_sized_chain_unchanged",
			prog: scopeChainProg,
			counts: map[ast.PredicateSym]int{
				{Symbol: "link", Arity: 2}:  9000,
				{Symbol: "param", Arity: 2}: 14000,
			},
			wantOrder:   []string{"scope(F,File)", "link(F,S)", "param(S,T)", "flagged(T)"},
			wantChanged: false,
		},
		{
			name: "unsized_first_below_tenfold_ratio_unchanged",
			prog: scopeChainProg,
			counts: map[ast.PredicateSym]int{
				{Symbol: "link", Arity: 2}:  9000,
				{Symbol: "param", Arity: 2}: 5000,
			},
			wantOrder:   []string{"scope(F,File)", "link(F,S)", "param(S,T)", "flagged(T)"},
			wantChanged: false,
		},
		{
			name: "unsized_first_at_tenfold_ratio_reordered",
			prog: scopeChainProg,
			counts: map[ast.PredicateSym]int{
				{Symbol: "link", Arity: 2}:  9000,
				{Symbol: "param", Arity: 2}: 900,
			},
			wantOrder:   []string{"param(S,T)", "flagged(T)", "link(F,S)", "scope(F,File)"},
			wantChanged: true,
		},
		{
			name: "unsized_different_arities_unchanged",
			prog: `
				Decl raw3(X, File, Layer) descr [extensional()].
				Decl raw1(X) descr [extensional()].
				Decl wide(X, File, Layer).
				Decl narrow(X).
				wide(X, File, Layer) :- raw3(X, File, Layer).
				narrow(X) :- raw1(X).
				Decl out(X, File, Layer).
				out(X, File, Layer) :- wide(X, File, Layer), narrow(X).
			`,
			counts:      map[ast.PredicateSym]int{},
			wantOrder:   []string{"wide(X,File,Layer)", "narrow(X)"},
			wantChanged: false,
		},
		{
			name: "ambient_reach_first_below_tenfold_unchanged",
			prog: ambientReachFirstProg,
			counts: map[ast.PredicateSym]int{
				{Symbol: "site", Arity: 2}: 23,
				{Symbol: "use", Arity: 3}:  3,
			},
			wantOrder:   []string{"reach(Shell,File)", "site(Site,File)", "use(Site,Source,_)"},
			wantChanged: false,
		},
		{
			name: "unsized_cycle_avoids_cartesian",
			prog: `
				Decl raw_src(A) descr [extensional()].
				Decl edge(A, B) descr [extensional()].
				Decl source(A).
				Decl reach(A, B).
				source(A) :- raw_src(A).
				reach(A, B) :- edge(A, B).
				reach(A, C) :- edge(A, B), reach(B, C).
				Decl out(A, B).
				out(A, B) :- source(A), source(B), reach(A, B), reach(B, A).
			`,
			counts:      map[ast.PredicateSym]int{},
			wantOrder:   []string{"source(A)", "reach(A,B)", "reach(B,A)", "source(B)"},
			wantChanged: true,
		},
		{
			name: "empty_sized_moves_before_unsized_first",
			prog: `
				Decl raw3(X, File, Layer) descr [extensional()].
				Decl empty(X) descr [extensional()].
				Decl wide(X, File, Layer).
				wide(X, File, Layer) :- raw3(X, File, Layer).
				Decl out(X, File, Layer).
				out(X, File, Layer) :- wide(X, File, Layer), empty(X).
			`,
			counts: map[ast.PredicateSym]int{
				{Symbol: "empty", Arity: 1}: 0,
			},
			wantOrder:   []string{"empty(X)", "wide(X,File,Layer)"},
			wantChanged: true,
		},
		{
			name: "derived_then_const_bound_base_unchanged",
			prog: `
				Decl raw_contains(T, Inner) descr [extensional()].
				Decl kind(Inner, Kind) descr [extensional()].
				Decl contains(T, Inner).
				contains(T, Inner) :- raw_contains(T, Inner).
				Decl out(T, Inner).
				out(T, Inner) :- contains(T, Inner), kind(Inner, /any).
			`,
			counts: map[ast.PredicateSym]int{
				{Symbol: "kind", Arity: 2}: 60000,
			},
			wantOrder:   []string{"contains(T,Inner)", "kind(Inner,/any)"},
			wantChanged: false,
		},
		{
			name: "closure_then_tiny_unchanged",
			prog: `
				Decl edge(A, B) descr [extensional()].
				Decl tiny(B) descr [extensional()].
				Decl closure(A, B).
				closure(A, B) :- edge(A, B).
				closure(A, C) :- edge(A, B), closure(B, C).
				Decl out(A, B).
				out(A, B) :- closure(A, B), tiny(B).
			`,
			counts: map[ast.PredicateSym]int{
				{Symbol: "tiny", Arity: 1}: 5,
			},
			wantOrder:   []string{"closure(A,B)", "tiny(B)"},
			wantChanged: false,
		},
		{
			name: "sized_prelude_cycle_checks_reverse_reach_before_unsized_source",
			prog: `
				Decl raw_src(A) descr [extensional()].
				Decl imports_reach(A, B) descr [extensional()].
				Decl source(A).
				source(A) :- raw_src(A).
				Decl out(A, B).
				out(A, B) :- source(A), source(B), A != B, imports_reach(A, B), imports_reach(B, A).
			`,
			counts: map[ast.PredicateSym]int{
				{Symbol: "imports_reach", Arity: 2}: 5000,
			},
			wantOrder:   []string{"source(A)", "imports_reach(A,B)", "A != B", "imports_reach(B,A)", "source(B)"},
			wantChanged: true,
		},
		{
			name: "sized_prelude_large_contains_reorders_after_const_bound_kind",
			prog: `
				Decl type_contains(T, Inner) descr [extensional()].
				Decl type_kind(Inner, Kind) descr [extensional()].
				Decl out(T, Inner).
				out(T, Inner) :- type_contains(T, Inner), type_kind(Inner, /any).
			`,
			counts: map[ast.PredicateSym]int{
				{Symbol: "type_contains", Arity: 2}: 50000,
				{Symbol: "type_kind", Arity: 2}:     60000,
			},
			wantOrder:   []string{"type_kind(Inner,/any)", "type_contains(T,Inner)"},
			wantChanged: true,
		},
		{
			name: "sized_prelude_tiny_contains_stays_before_const_bound_kind",
			prog: `
				Decl type_contains(T, Inner) descr [extensional()].
				Decl type_kind(Inner, Kind) descr [extensional()].
				Decl out(T, Inner).
				out(T, Inner) :- type_contains(T, Inner), type_kind(Inner, /any).
			`,
			counts: map[ast.PredicateSym]int{
				{Symbol: "type_contains", Arity: 2}: 100,
				{Symbol: "type_kind", Arity: 2}:     60000,
			},
			wantOrder:   []string{"type_contains(T,Inner)", "type_kind(Inner,/any)"},
			wantChanged: false,
		},
		{
			name: "sized_prelude_site_in_fn_reorders_after_smaller_base",
			prog: `
				Decl site_in_fn(Site, Fn) descr [extensional()].
				Decl ambient_use(Site, Source, Kind) descr [extensional()].
				Decl out(Site, Fn, Source).
				out(Site, Fn, Source) :- site_in_fn(Site, Fn), ambient_use(Site, Source, _).
			`,
			counts: map[ast.PredicateSym]int{
				{Symbol: "site_in_fn", Arity: 2}:  4000,
				{Symbol: "ambient_use", Arity: 3}: 12,
			},
			wantOrder:   []string{"ambient_use(Site,Source,_)", "site_in_fn(Site,Fn)"},
			wantChanged: true,
		},
		{
			name: "sized_prelude_module_imports_reorders_after_smaller_facts",
			prog: `
				Decl module_imports(From, To) descr [extensional()].
				Decl banned(To) descr [extensional()].
				Decl out(From, To).
				out(From, To) :- module_imports(From, To), banned(To).
			`,
			counts: map[ast.PredicateSym]int{
				{Symbol: "module_imports", Arity: 2}: 1200,
				{Symbol: "banned", Arity: 1}:         3,
			},
			wantOrder:   []string{"banned(To)", "module_imports(From,To)"},
			wantChanged: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info, _, predToStratum := analyzeSnippet(t, tc.prog)
			planned := planJoinOrder(info, predToStratum, tc.counts, nil)
			if planned.changed != tc.wantChanged {
				t.Fatalf("changed = %v, want %v (premises = %v)",
					planned.changed, tc.wantChanged, clausePremiseStrings(findRuleClause(t, planned.info, "out")))
			}
			got := clausePremiseStrings(findRuleClause(t, planned.info, "out"))
			if !reflect.DeepEqual(got, tc.wantOrder) {
				t.Fatalf("premises = %v, want %v", got, tc.wantOrder)
			}
		})
	}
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
		planned := planJoinOrder(info, predToStratum, counts, nil)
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
		planned := planJoinOrder(info, predToStratum, counts, nil)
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

func newCatalogFixtureProducer(items [][2]string) *parallelFixtureProducer {
	prod := newParallelFixtureProducer()
	prod.rows = make([][]facts.Value, len(items))
	prod.anchors = make(map[string]facts.AnchorSupport, len(items))
	for i, item := range items {
		prod.rows[i] = []facts.Value{facts.String(item[0]), facts.String(item[1])}
		prod.anchors[item[0]] = facts.AnchorSupport{
			Location: diagnostics.SourceLocation{
				File: "catalog/items.sql", StartLine: i + 1, StartColumn: 1, EndLine: i + 1, EndColumn: 5,
			},
			Description: "catalog item " + item[0],
		}
	}
	return prod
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

	makeWorkspace := func(t *testing.T, planted bool) (string, *parallelFixtureProducer) {
		t.Helper()
		workspace := t.TempDir()
		edgesJS := `[["catalog:n1", "catalog:n2"], ["catalog:n2", "catalog:n3"]]`
		items := [][2]string{
			{"n1", "g3"},
			{"n2", "g3"},
			{"n3", "g3"},
		}
		if planted {
			edgesJS = `[["catalog:n1", "catalog:n2"], ["catalog:n2", "catalog:n1"], ["catalog:n4", "catalog:n4"], ["catalog:n1", "catalog:n3"], ["catalog:n5", "catalog:n6"]]`
			items = [][2]string{
				{"n1", "g1"},
				{"n2", "g1"},
				{"n3", "g2"},
				{"n4", "g1"},
				{"n5", "g2"},
				{"n6", "g3"},
			}
		}
		writeTestFile(t, workspace, "lintai-rules/cycles.ts", fmt.Sprintf(`import { dl, rule } from "@lintai/sdk";
export default rule("parity.cycles").version(1)
	.facts(() => ({ edge: %s }))
	.program(dl`+"`"+`
		Decl edge(From, To) descr [extensional()].
		Decl reach(A, B).
		reach(A, B) :- edge(A, B).
		reach(A, C) :- edge(A, B), reach(B, C).
		Decl cycle(A, B).
		cycle(A, B) :- catalog.item(A, _), catalog.item(B, _), A != B, reach(A, B), reach(B, A).
	`+"`"+`)
	.report("cycle")
	.message((row) => `+"`${row.A} <-> ${row.B}`"+`);
`, edgesJS))
		writeTestFile(t, workspace, "lintai-rules/selective.ts", fmt.Sprintf(`import { dl, rule } from "@lintai/sdk";
export default rule("parity.selective").version(1)
	.facts(() => ({ edge: %s, wanted: [["g1"]], banned: [["catalog:n3"]] }))
	.program(dl`+"`"+`
		Decl edge(From, To) descr [extensional()].
		Decl wanted(Group) descr [extensional()].
		Decl banned(Node) descr [extensional()].
		Decl hit(Node, Group).
		hit(Node, Group) :- catalog.item(Node, Group), edge(Node, Next), wanted(Group), Next != Node, !banned(Next), lintai.glob(Node, "catalog:n*").
	`+"`"+`)
	.report("hit")
	.message((row) => `+"`${row.Node}:${row.Group}`"+`);
`, edgesJS))
		writeTestFile(t, workspace, "lintai-rules/suppressed.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("parity.suppressed").version(1)
	.facts(() => ({ target: [["g2"]] }))
	.program(dl`+"`"+`
		Decl target(Group) descr [extensional()].
		Decl flagged(Node, Group).
		flagged(Node, Group) :- catalog.item(Node, Group), target(Group).
	`+"`"+`)
	.report("flagged")
	.suppression("flagged", { by: ["Group"] })
	.message((row) => `+"`flagged ${row.Node}`"+`);
`)

		return parallelFixtureOptions(t, repoRoot, workspace).WorkspaceRoot, newCatalogFixtureProducer(items)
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
		writeTestFile(t, workspace, "lintai-rules/cycle.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("limit.cycle").version(1)
	.facts(() => ({ edge: [["catalog:n0", "catalog:n1"], ["catalog:n1", "catalog:n0"]] }))
	.program(dl`+"`"+`
		Decl edge(From, To) descr [extensional()].
		Decl cycle(A, B).
		cycle(A, B) :- catalog.item(A, _), catalog.item(B, _), A != B, edge(A, B), edge(B, A).
	`+"`"+`)
	.report("cycle")
	.message(() => "hit");
`)
		items := make([][2]string, 20)
		for i := range 20 {
			items[i] = [2]string{fmt.Sprintf("n%d", i), "g1"}
		}
		prod := newCatalogFixtureProducer(items)
		root := parallelFixtureOptions(t, repoRoot, workspace).WorkspaceRoot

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

	skewWorkspace := t.TempDir()
	// Message callback counts invocations via a counter inside JS to verify
	// callbacks are never repeated after fallback.
	writeTestFile(t, skewWorkspace, "lintai-rules/skew.ts", skewRetryRuleSource("limit.skew", "catalog:x0", "catalog.item"))
	skewItems := make([][2]string, 10)
	for i := range 10 {
		skewItems[i] = [2]string{fmt.Sprintf("x%d", i), "hot"}
	}
	skewRoot := parallelFixtureOptions(t, repoRoot, skewWorkspace).WorkspaceRoot

	t.Run("reordered_exceeds_falls_back_once_and_passes", func(t *testing.T) {
		// FactLimit=25: reordered catalog.item(10)*medium(5)=50 > 25 triggers fallback;
		// original filt(15)->catalog.item(1)->medium(5) stays <= 15 and passes with 5 rows.
		session := openTestSession(t, Config{WorkspaceRoot: skewRoot, RuleWorkers: 1, FactLimit: 25}, newCatalogFixtureProducer(skewItems))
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

	t.Run("cancelled_check_does_not_retry", func(t *testing.T) {
		session := openTestSession(t, Config{WorkspaceRoot: skewRoot, RuleWorkers: 1, FactLimit: 25}, newCatalogFixtureProducer(skewItems))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		session.hooks.beforeEvaluation = cancel
		var report *TimingReport
		_, err := session.Check(WithTimingSink(ctx, func(r TimingReport) {
			report = &r
		}))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if report == nil || len(report.Rules) != 1 {
			t.Fatalf("unexpected timing report: %+v", report)
		}
		if rt := report.Rules[0]; rt.EvaluationUS == nil || rt.FallbackUS != nil {
			t.Fatalf("expected one evaluation and no retry after cancellation, got %+v", rt)
		}
	})

	t.Run("reordered_and_original_both_exceed_reports_original_error", func(t *testing.T) {
		// FactLimit=5: both reordered (50) and original (15) exceed limit.
		session := openTestSession(t, Config{WorkspaceRoot: skewRoot, RuleWorkers: 1, FactLimit: 5}, newCatalogFixtureProducer(skewItems))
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

func TestJoinOrderVirtualTieBreaks(t *testing.T) {
	virtualReach := map[ast.PredicateSym]struct{}{
		{Symbol: "reach", Arity: 2}: {},
	}
	cases := []struct {
		name      string
		prog      string
		counts    map[ast.PredicateSym]int
		wantOrder []string
	}{
		{
			name: "membership_before_one_bound_traversal",
			prog: `
				Decl edge(A, B) descr [extensional()].
				Decl pair(A, B) descr [extensional()].
				Decl reach(A, B).
				reach(A, B) :- edge(A, B).
				reach(A, C) :- edge(A, B), reach(B, C).
				Decl out(A, B, C).
				out(A, B, C) :- pair(A, B), reach(A, C), reach(B, A).
			`,
			counts:    map[ast.PredicateSym]int{{Symbol: "pair", Arity: 2}: 5},
			wantOrder: []string{"pair(A,B)", "reach(B,A)", "reach(A,C)"},
		},
		{
			name: "ordinary_filter_before_virtual_membership",
			prog: `
				Decl edge(A, B) descr [extensional()].
				Decl pair(A, B) descr [extensional()].
				Decl exported(A) descr [extensional()].
				Decl reach(A, B).
				reach(A, B) :- edge(A, B).
				reach(A, C) :- edge(A, B), reach(B, C).
				Decl out(A, B).
				out(A, B) :- pair(A, B), reach(A, B), exported(A).
			`,
			counts: map[ast.PredicateSym]int{
				{Symbol: "pair", Arity: 2}:     5,
				{Symbol: "exported", Arity: 1}: 500,
			},
			wantOrder: []string{"pair(A,B)", "exported(A)", "reach(A,B)"},
		},
		{
			name: "ordinary_indexed_lookup_before_virtual_traversal_at_equal_connectivity",
			prog: `
				Decl edge(A, B) descr [extensional()].
				Decl root(A) descr [extensional()].
				Decl tag(A, K) descr [extensional()].
				Decl reach(A, B).
				reach(A, B) :- edge(A, B).
				reach(A, C) :- edge(A, B), reach(B, C).
				Decl out(A, B, K).
				out(A, B, K) :- root(A), reach(A, B), tag(A, K).
			`,
			counts: map[ast.PredicateSym]int{
				{Symbol: "root", Arity: 1}: 2,
				{Symbol: "tag", Arity: 2}:  500,
			},
			wantOrder: []string{"root(A)", "tag(A,K)", "reach(A,B)"},
		},
		{
			name: "stable_written_order_tie_for_equal_virtual_traversals",
			prog: `
				Decl edge(A, B) descr [extensional()].
				Decl root(A) descr [extensional()].
				Decl reach(A, B).
				reach(A, B) :- edge(A, B).
				reach(A, C) :- edge(A, B), reach(B, C).
				Decl out(A, B, C).
				out(A, B, C) :- root(A), reach(B, A), reach(A, C).
			`,
			counts:    map[ast.PredicateSym]int{{Symbol: "root", Arity: 1}: 1},
			wantOrder: []string{"root(A)", "reach(B,A)", "reach(A,C)"},
		},
		{
			name: "unconnected_ground_virtual_membership_after_ordinary_ground_filter",
			prog: `
				Decl edge(A, B) descr [extensional()].
				Decl root(A) descr [extensional()].
				Decl exported(A) descr [extensional()].
				Decl reach(A, B).
				reach(A, B) :- edge(A, B).
				reach(A, C) :- edge(A, B), reach(B, C).
				Decl out(A).
				out(A) :- root(A), reach("a", "b"), exported("a").
			`,
			counts: map[ast.PredicateSym]int{
				{Symbol: "root", Arity: 1}:     2,
				{Symbol: "exported", Arity: 1}: 500,
			},
			wantOrder: []string{`exported("a")`, `reach("a","b")`, "root(A)"},
		},
		{
			name: "ground_filters_before_unconnected_scan_written_last",
			prog: `
				Decl edge(A, B) descr [extensional()].
				Decl root(A) descr [extensional()].
				Decl exported(A) descr [extensional()].
				Decl reach(A, B).
				reach(A, B) :- edge(A, B).
				reach(A, C) :- edge(A, B), reach(B, C).
				Decl out(A).
				out(A) :- reach("a", "b"), exported("a"), root(A).
			`,
			counts: map[ast.PredicateSym]int{
				{Symbol: "root", Arity: 1}:     2,
				{Symbol: "exported", Arity: 1}: 500,
			},
			wantOrder: []string{`exported("a")`, `reach("a","b")`, "root(A)"},
		},
		{
			name: "ordinary_ground_filter_before_constant_virtual_traversal",
			prog: `
				Decl edge(A, B) descr [extensional()].
				Decl root(A) descr [extensional()].
				Decl exported(A) descr [extensional()].
				Decl reach(A, B).
				reach(A, B) :- edge(A, B).
				reach(A, C) :- edge(A, B), reach(B, C).
				Decl out(A, B).
				out(A, B) :- root(A), reach("a", B), exported("a").
			`,
			counts: map[ast.PredicateSym]int{
				{Symbol: "root", Arity: 1}:     2,
				{Symbol: "exported", Arity: 1}: 500,
			},
			wantOrder: []string{`exported("a")`, "root(A)", `reach("a",B)`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			info, _, predToStratum := analyzeSnippet(t, tc.prog)
			planned := planJoinOrder(info, predToStratum, tc.counts, virtualReach)
			got := clausePremiseStrings(findRuleClause(t, planned.info, "out"))
			if !reflect.DeepEqual(got, tc.wantOrder) {
				t.Fatalf("premises = %v, want %v", got, tc.wantOrder)
			}
		})
	}
}

func TestCollectKnownEDBCountsOmitsVirtual(t *testing.T) {
	knownSym := ast.PredicateSym{Symbol: "known_edb", Arity: 1}
	absentSym := ast.PredicateSym{Symbol: "absent_edb", Arity: 1}
	absentEmptySym := ast.PredicateSym{Symbol: "absent_empty", Arity: 1}
	virtualSym := ast.PredicateSym{Symbol: "virt_reach", Arity: 2}

	backing := factstore.NewMultiIndexedArrayInMemoryStore()
	var reads routedReadSet
	if _, err := reads.addOne(knownSym, backing, map[ast.PredicateSym]int{knownSym: 3}); err != nil {
		t.Fatal(err)
	}
	if err := reads.reserveVirtual(virtualSym); err != nil {
		t.Fatal(err)
	}

	info := &mangleanalysis.ProgramInfo{
		EdbPredicates: map[ast.PredicateSym]struct{}{
			knownSym:       {},
			absentSym:      {},
			absentEmptySym: {},
			virtualSym:     {},
		},
		Decls: map[ast.PredicateSym]*ast.Decl{},
		InitialFacts: []ast.Atom{
			ast.NewAtom("known_edb", ast.String("k_init")),
			ast.NewAtom("absent_edb", ast.String("a_init")),
			ast.NewAtom("virt_reach", ast.String("x"), ast.String("y")),
		},
	}

	got := collectKnownEDBCounts(info, reads)
	want := map[ast.PredicateSym]int{
		knownSym:       4,
		absentSym:      1,
		absentEmptySym: 0,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("collectKnownEDBCounts = %v, want %v", got, want)
	}
}

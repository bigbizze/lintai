package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"sync"
	"testing"

	mangleanalysis "codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
)

func buildEdgeStore(pred string, edges [][2]ast.BaseTerm) *factstore.MultiIndexedArrayInMemoryStore {
	s := factstore.NewMultiIndexedArrayInMemoryStore()
	for _, e := range edges {
		s.Add(ast.NewAtom(pred, e[0], e[1]))
	}
	return s
}

func strEdges(pairs ...[2]string) [][2]ast.BaseTerm {
	out := make([][2]ast.BaseTerm, len(pairs))
	for i, p := range pairs {
		out[i] = [2]ast.BaseTerm{ast.String(p[0]), ast.String(p[1])}
	}
	return out
}

func collectQueryStrings(t *testing.T, store factstore.ReadOnlyFactStore, query ast.Atom) []string {
	t.Helper()
	rows := make([]string, 0)
	if err := store.GetFacts(query, func(a ast.Atom) error {
		rows = append(rows, a.String())
		return nil
	}); err != nil {
		t.Fatalf("GetFacts(%v): %v", query, err)
	}
	return rows
}

// referenceClosure computes the exact transitive closure using a materialized
// map over Mangle BaseTerm equality so virtual answers can be checked against it.
func referenceClosure(pred ast.PredicateSym, edges [][2]ast.BaseTerm) []ast.Atom {
	type node struct {
		term ast.BaseTerm
	}
	var nodes []node
	intern := func(t ast.BaseTerm) int {
		for i, n := range nodes {
			if n.term.Equals(t) {
				return i
			}
		}
		nodes = append(nodes, node{term: t})
		return len(nodes) - 1
	}
	adj := make(map[int]map[int]bool)
	for _, e := range edges {
		u := intern(e[0])
		v := intern(e[1])
		if adj[u] == nil {
			adj[u] = make(map[int]bool)
		}
		adj[u][v] = true
	}
	n := len(nodes)
	reach := make([][]bool, n)
	for i := range reach {
		reach[i] = make([]bool, n)
		for j := range adj[i] {
			reach[i][j] = true
		}
	}
	for k := 0; k < n; k++ {
		for i := 0; i < n; i++ {
			if !reach[i][k] {
				continue
			}
			for j := 0; j < n; j++ {
				if reach[k][j] {
					reach[i][j] = true
				}
			}
		}
	}
	var atoms []ast.Atom
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			if reach[i][j] {
				atoms = append(atoms, ast.Atom{
					Predicate: pred,
					Args:      []ast.BaseTerm{nodes[i].term, nodes[j].term},
				})
			}
		}
	}
	return atoms
}

func TestVirtualGraphShapesAndLookupPatterns(t *testing.T) {
	reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}
	edgeSym := ast.PredicateSym{Symbol: "edge", Arity: 2}
	altSym := ast.PredicateSym{Symbol: "alt", Arity: 2}

	denseEdges := make([][2]ast.BaseTerm, 0, 25)
	for i := 0; i < 5; i++ {
		for j := 0; j < 5; j++ {
			denseEdges = append(denseEdges, [2]ast.BaseTerm{
				ast.String(fmt.Sprintf("n%d", i)),
				ast.String(fmt.Sprintf("n%d", j)),
			})
		}
	}

	cases := []struct {
		name      string
		primary   [][2]ast.BaseTerm
		secondary [][2]ast.BaseTerm
		wantEdges int
		probeSrc  ast.BaseTerm
		probeDst  ast.BaseTerm
	}{
		{
			name:      "empty",
			wantEdges: 0,
			probeSrc:  ast.String("a"),
			probeDst:  ast.String("b"),
		},
		{
			name:      "cyclic_and_self_loop_and_disconnected",
			primary:   strEdges([2]string{"a", "b"}, [2]string{"b", "c"}, [2]string{"c", "a"}, [2]string{"d", "d"}, [2]string{"e", "f"}),
			wantEdges: 5,
			probeSrc:  ast.String("a"),
			probeDst:  ast.String("c"),
		},
		{
			name:      "union_with_duplicates",
			primary:   strEdges([2]string{"a", "b"}, [2]string{"b", "c"}, [2]string{"a", "b"}),
			secondary: strEdges([2]string{"b", "c"}, [2]string{"c", "d"}, [2]string{"d", "b"}),
			wantEdges: 4,
			probeSrc:  ast.String("a"),
			probeDst:  ast.String("d"),
		},
		{
			name:      "dense_clique",
			primary:   denseEdges,
			wantEdges: 25,
			probeSrc:  ast.String("n0"),
			probeDst:  ast.String("n4"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sources := []virtualEdgeSource{
				{store: buildEdgeStore("edge", tc.primary), pred: edgeSym},
			}
			allEdges := append([][2]ast.BaseTerm(nil), tc.primary...)
			if len(tc.secondary) > 0 {
				sources = append(sources, virtualEdgeSource{store: buildEdgeStore("alt", tc.secondary), pred: altSym})
				allEdges = append(allEdges, tc.secondary...)
			}

			g, err := buildVirtualGraph(context.Background(), sources)
			if err != nil {
				t.Fatalf("buildVirtualGraph: %v", err)
			}
			if g.edgeCount != tc.wantEdges {
				t.Fatalf("edgeCount = %d, want %d", g.edgeCount, tc.wantEdges)
			}
			if g.hasAnyEdge() != (tc.wantEdges > 0) {
				t.Fatalf("hasAnyEdge = %v, want %v", g.hasAnyEdge(), tc.wantEdges > 0)
			}

			ref := referenceClosure(reachSym, allEdges)
			refAll := make([]string, 0, len(ref))
			refSelf := make([]string, 0)
			refFwd := make([]string, 0)
			refRev := make([]string, 0)
			refSet := make(map[string]bool, len(ref))
			for _, a := range ref {
				s := a.String()
				refAll = append(refAll, s)
				refSet[s] = true
				if a.Args[0].Equals(a.Args[1]) {
					refSelf = append(refSelf, s)
				}
				if a.Args[0].Equals(tc.probeSrc) {
					refFwd = append(refFwd, s)
				}
				if a.Args[1].Equals(tc.probeDst) {
					refRev = append(refRev, s)
				}
			}
			slices.Sort(refAll)
			slices.Sort(refSelf)
			slices.Sort(refFwd)
			slices.Sort(refRev)

			view := newVirtualGraphView(virtualGraphViewConfig{
				ctx:         context.Background(),
				pred:        reachSym,
				graph:       g,
				orientation: virtualRightRecursive,
			})

			// 1. Unbound with distinct variables and wildcards.
			gotUnbound := collectQueryStrings(t, view, ast.Atom{
				Predicate: reachSym,
				Args:      []ast.BaseTerm{ast.Variable{Symbol: "X"}, ast.Variable{Symbol: "Y"}},
			})
			gotWildcards := collectQueryStrings(t, view, ast.Atom{
				Predicate: reachSym,
				Args:      []ast.BaseTerm{ast.Variable{Symbol: "_"}, ast.Variable{Symbol: "_"}},
			})
			if !reflect.DeepEqual(gotUnbound, gotWildcards) {
				t.Fatalf("unbound ordering differed between X,Y and _,_: %v vs %v", gotUnbound, gotWildcards)
			}
			sortedUnbound := slices.Clone(gotUnbound)
			slices.Sort(sortedUnbound)
			if !reflect.DeepEqual(sortedUnbound, refAll) {
				t.Fatalf("unbound = %v, want %v", sortedUnbound, refAll)
			}

			// 2. Repeated variable reach(X, X).
			freshSelfView := newVirtualGraphView(virtualGraphViewConfig{
				ctx:         context.Background(),
				pred:        reachSym,
				graph:       g,
				orientation: virtualRightRecursive,
			})
			gotSelf := collectQueryStrings(t, freshSelfView, ast.Atom{
				Predicate: reachSym,
				Args:      []ast.BaseTerm{ast.Variable{Symbol: "X"}, ast.Variable{Symbol: "X"}},
			})
			slices.Sort(gotSelf)
			if !reflect.DeepEqual(gotSelf, refSelf) {
				t.Fatalf("reach(X,X) = %v, want %v", gotSelf, refSelf)
			}

			// 3. Source-bound (forward) including wildcard target and repeat cache hit.
			fwdView := newVirtualGraphView(virtualGraphViewConfig{
				ctx:         context.Background(),
				pred:        reachSym,
				graph:       g,
				orientation: virtualRightRecursive,
			})
			gotFwd1 := collectQueryStrings(t, fwdView, ast.Atom{
				Predicate: reachSym,
				Args:      []ast.BaseTerm{tc.probeSrc, ast.Variable{Symbol: "_"}},
			})
			traversalsAfter1 := fwdView.Counters().Traversals
			gotFwd2 := collectQueryStrings(t, fwdView, ast.Atom{
				Predicate: reachSym,
				Args:      []ast.BaseTerm{tc.probeSrc, ast.Variable{Symbol: "T"}},
			})
			if !reflect.DeepEqual(gotFwd1, gotFwd2) {
				t.Fatalf("cached forward order differed: %v vs %v", gotFwd1, gotFwd2)
			}
			if fwdView.Counters().Traversals != traversalsAfter1 {
				t.Fatalf("repeat forward lookup re-traversed: before=%d after=%d", traversalsAfter1, fwdView.Counters().Traversals)
			}
			if tc.wantEdges > 0 && fwdView.Counters().CacheHits == 0 {
				t.Fatalf("expected cache hit on repeat forward lookup")
			}
			slices.Sort(gotFwd1)
			if !reflect.DeepEqual(gotFwd1, refFwd) {
				t.Fatalf("forward(%v) = %v, want %v", tc.probeSrc, gotFwd1, refFwd)
			}

			// 4. Target-bound (reverse) including repeat cache hit.
			revView := newVirtualGraphView(virtualGraphViewConfig{
				ctx:         context.Background(),
				pred:        reachSym,
				graph:       g,
				orientation: virtualRightRecursive,
			})
			gotRev1 := collectQueryStrings(t, revView, ast.Atom{
				Predicate: reachSym,
				Args:      []ast.BaseTerm{ast.Variable{Symbol: "_"}, tc.probeDst},
			})
			revTraversals := revView.Counters().Traversals
			gotRev2 := collectQueryStrings(t, revView, ast.Atom{
				Predicate: reachSym,
				Args:      []ast.BaseTerm{ast.Variable{Symbol: "S"}, tc.probeDst},
			})
			if !reflect.DeepEqual(gotRev1, gotRev2) {
				t.Fatalf("cached reverse order differed: %v vs %v", gotRev1, gotRev2)
			}
			if revView.Counters().Traversals != revTraversals {
				t.Fatalf("repeat reverse lookup re-traversed: before=%d after=%d", revTraversals, revView.Counters().Traversals)
			}
			slices.Sort(gotRev1)
			if !reflect.DeepEqual(gotRev1, refRev) {
				t.Fatalf("reverse(%v) = %v, want %v", tc.probeDst, gotRev1, refRev)
			}

			// 5. Both-bound (membership) via both Contains and GetFacts.
			memView := newVirtualGraphView(virtualGraphViewConfig{
				ctx:         context.Background(),
				pred:        reachSym,
				graph:       g,
				orientation: virtualRightRecursive,
			})
			probeAtom := ast.Atom{Predicate: reachSym, Args: []ast.BaseTerm{tc.probeSrc, tc.probeDst}}
			wantHit := refSet[probeAtom.String()]
			if got := memView.Contains(probeAtom); got != wantHit {
				t.Fatalf("Contains(%v) = %v, want %v", probeAtom, got, wantHit)
			}
			gotMem := collectQueryStrings(t, memView, probeAtom)
			if (len(gotMem) == 1) != wantHit {
				t.Fatalf("GetFacts(%v) = %v, want hit=%v", probeAtom, gotMem, wantHit)
			}
		})
	}
}

func TestVirtualGraphCompositeTermsAndHashCollisions(t *testing.T) {
	edgeSym := ast.PredicateSym{Symbol: "edge", Arity: 2}
	reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}

	makeList := func(s string, n int64) ast.Constant {
		return ast.List([]ast.Constant{ast.String(s), ast.Number(n)})
	}
	makeStruct := func(label, val string) ast.Constant {
		k, err := ast.Name("/" + label)
		if err != nil {
			t.Fatal(err)
		}
		v := ast.String(val)
		return *ast.Struct(map[*ast.Constant]*ast.Constant{&k: &v})
	}
	// Separately allocated equal composite values across edges and queries,
	// plus Number(0) vs Float64(0.0) which share Hash() == 0.
	edges := [][2]ast.BaseTerm{
		{makeList("a", 1), makeStruct("k", "v")},
		{makeStruct("k", "v"), makeList("end", 2)},
		{ast.Number(0), ast.String("int_zero")},
		{ast.Float64(0.0), ast.String("float_zero")},
	}
	g, err := buildVirtualGraph(context.Background(), []virtualEdgeSource{
		{store: buildEdgeStore("edge", edges), pred: edgeSym},
	})
	if err != nil {
		t.Fatal(err)
	}
	if g.edgeCount != 4 {
		t.Fatalf("edgeCount = %d, want 4", g.edgeCount)
	}

	view := newVirtualGraphView(virtualGraphViewConfig{
		ctx:         context.Background(),
		pred:        reachSym,
		graph:       g,
		orientation: virtualRightRecursive,
	})

	// Freshly allocated equal composite query terms must match interned vertices.
	if !view.Contains(ast.Atom{Predicate: reachSym, Args: []ast.BaseTerm{makeList("a", 1), makeList("end", 2)}}) {
		t.Fatal("expected composite list -> struct -> list reachability")
	}
	// Hash collision between Number(0) and Float64(0.0) must keep them distinct.
	if !view.Contains(ast.Atom{Predicate: reachSym, Args: []ast.BaseTerm{ast.Number(0), ast.String("int_zero")}}) {
		t.Fatal("expected Number(0) -> int_zero")
	}
	if view.Contains(ast.Atom{Predicate: reachSym, Args: []ast.BaseTerm{ast.Number(0), ast.String("float_zero")}}) {
		t.Fatal("Number(0) incorrectly collided with Float64(0.0)")
	}
	if !view.Contains(ast.Atom{Predicate: reachSym, Args: []ast.BaseTerm{ast.Float64(0.0), ast.String("float_zero")}}) {
		t.Fatal("expected Float64(0.0) -> float_zero")
	}

	// Independent build with reversed source insertion order yields identical deterministic output.
	reversed := slices.Clone(edges)
	slices.Reverse(reversed)
	g2, err := buildVirtualGraph(context.Background(), []virtualEdgeSource{
		{store: buildEdgeStore("edge", reversed), pred: edgeSym},
	})
	if err != nil {
		t.Fatal(err)
	}
	v1 := newVirtualGraphView(virtualGraphViewConfig{pred: reachSym, graph: g})
	v2 := newVirtualGraphView(virtualGraphViewConfig{pred: reachSym, graph: g2})
	rows1 := collectQueryStrings(t, v1, ast.NewQuery(reachSym))
	rows2 := collectQueryStrings(t, v2, ast.NewQuery(reachSym))
	if !reflect.DeepEqual(rows1, rows2) {
		t.Fatalf("non-deterministic enumeration across insertion orders:\n%v\nvs\n%v", rows1, rows2)
	}
}

func TestVirtualGraphMembershipTieBreakAndDirectHit(t *testing.T) {
	edgeSym := ast.PredicateSym{Symbol: "edge", Arity: 2}
	reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}

	// Chain x -> a -> b -> c -> d.
	// inDegree(a) == 1 and outDegree(b) == 1 (degree tie for reach(b, a)).
	g, err := buildVirtualGraph(context.Background(), []virtualEdgeSource{
		{store: buildEdgeStore("edge", strEdges(
			[2]string{"x", "a"},
			[2]string{"a", "b"},
			[2]string{"b", "c"},
			[2]string{"c", "d"},
		)), pred: edgeSym},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Right recursion breaks ties in favor of reverse from "a", caching reverseComplete["a"]
	// so reach("c", "a") and reach("d", "a") become immediate cache hits with 0 extra traversals.
	rightView := newVirtualGraphView(virtualGraphViewConfig{
		pred:        reachSym,
		graph:       g,
		orientation: virtualRightRecursive,
	})
	if rightView.Contains(ast.NewAtom("reach", ast.String("b"), ast.String("a"))) {
		t.Fatal("reach(b, a) should be false")
	}
	if rightView.Counters().Traversals != 1 || rightView.Counters().MemoPairs != 1 {
		t.Fatalf("right tie-break after reach(b,a): got traversals=%d memo=%d, want 1, 1",
			rightView.Counters().Traversals, rightView.Counters().MemoPairs)
	}
	if rightView.Contains(ast.NewAtom("reach", ast.String("c"), ast.String("a"))) {
		t.Fatal("reach(c, a) should be false")
	}
	if rightView.Counters().Traversals != 1 || rightView.Counters().CacheHits != 1 {
		t.Fatalf("right reach(c,a) should hit reverse cache: %+v", rightView.Counters())
	}

	// Left recursion breaks ties in favor of forward from "b" (discovers c, d),
	// so reach("c", "a") must traverse again instead of hitting reverseComplete["a"].
	leftView := newVirtualGraphView(virtualGraphViewConfig{
		pred:        reachSym,
		graph:       g,
		orientation: virtualLeftRecursive,
	})
	if leftView.Contains(ast.NewAtom("reach", ast.String("b"), ast.String("a"))) {
		t.Fatal("reach(b, a) should be false")
	}
	if leftView.Counters().Traversals != 1 || leftView.Counters().MemoPairs != 2 {
		t.Fatalf("left tie-break after reach(b,a): got traversals=%d memo=%d, want 1, 2",
			leftView.Counters().Traversals, leftView.Counters().MemoPairs)
	}
	if leftView.Contains(ast.NewAtom("reach", ast.String("c"), ast.String("a"))) {
		t.Fatal("reach(c, a) should be false")
	}
	if leftView.Counters().Traversals != 2 || leftView.Counters().CacheHits != 0 {
		t.Fatalf("left reach(c,a) should traverse forward from c: %+v", leftView.Counters())
	}

	// Direct adjacency hit accounts for the pair once without marking forwardComplete.
	directView := newVirtualGraphView(virtualGraphViewConfig{
		pred:        reachSym,
		graph:       g,
		orientation: virtualRightRecursive,
	})
	if !directView.Contains(ast.NewAtom("reach", ast.String("a"), ast.String("b"))) {
		t.Fatal("expected direct hit for reach(a, b)")
	}
	if directView.Counters().Traversals != 0 || directView.Counters().MemoPairs != 1 {
		t.Fatalf("direct hit counters = %+v, want traversals=0 memo=1", directView.Counters())
	}
	// Repeat direct check hits pairs without double charging.
	if !directView.Contains(ast.NewAtom("reach", ast.String("a"), ast.String("b"))) {
		t.Fatal("expected repeat direct hit for reach(a, b)")
	}
	if directView.Counters().MemoPairs != 1 || directView.Counters().CacheHits != 1 {
		t.Fatalf("repeat direct hit counters = %+v, want memo=1 cache_hits=1", directView.Counters())
	}
	// Subsequent forward lookup from "a" still traverses to find c and d, charging 3 total pairs (b, c, d).
	gotFwd := collectQueryStrings(t, directView, ast.NewAtom("reach", ast.String("a"), ast.Variable{Symbol: "T"}))
	if len(gotFwd) != 3 || directView.Counters().MemoPairs != 3 || directView.Counters().Traversals != 1 {
		t.Fatalf("forward after direct hit: len=%d counters=%+v, want len=3 memo=3 traversals=1", len(gotFwd), directView.Counters())
	}

	// Missing outgoing source or incoming target rejects immediately without caching or traversing.
	if directView.Contains(ast.NewAtom("reach", ast.String("d"), ast.String("a"))) {
		t.Fatal("d has no outgoing edges")
	}
	if directView.Contains(ast.NewAtom("reach", ast.String("a"), ast.String("x"))) {
		t.Fatal("x has no incoming edges")
	}
	if directView.Contains(ast.NewAtom("reach", ast.String("missing"), ast.String("a"))) {
		t.Fatal("missing vertex should not match")
	}
	if directView.Counters().Traversals != 1 {
		t.Fatalf("absent/zero-degree membership triggered traversal: %+v", directView.Counters())
	}
}

func TestVirtualGraphCallbackStopAndNestedReads(t *testing.T) {
	edgeSym := ast.PredicateSym{Symbol: "edge", Arity: 2}
	reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}

	g, err := buildVirtualGraph(context.Background(), []virtualEdgeSource{
		{store: buildEdgeStore("edge", strEdges(
			[2]string{"a", "b"},
			[2]string{"b", "c"},
			[2]string{"c", "d"},
			[2]string{"d", "e"},
		)), pred: edgeSym},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Early callback stop with abortOnError=true and tight L=1 must return the callback error
	// immediately without panicking, without hitting L=1, and without marking forwardComplete.
	stopErr := errors.New("early stop")
	budget := newVirtualAttemptBudget(1, 0, nil, 0)
	view := newVirtualGraphView(virtualGraphViewConfig{
		pred:         reachSym,
		graph:        g,
		budget:       budget,
		abortOnError: true,
	})
	seen := 0
	err = view.GetFacts(ast.NewAtom("reach", ast.String("a"), ast.Variable{Symbol: "X"}), func(a ast.Atom) error {
		seen++
		return stopErr
	})
	if !errors.Is(err, stopErr) {
		t.Fatalf("GetFacts err = %v, want %v", err, stopErr)
	}
	if seen != 1 || budget.MemoPairs() != 1 {
		t.Fatalf("seen=%d memo=%d, want 1, 1", seen, budget.MemoPairs())
	}
	// Incomplete search must NOT be cached as complete.
	if _, cached := view.forwardComplete[0]; cached {
		t.Fatal("interrupted search was cached as complete")
	}

	// Nested reads from inside a callback on the same view (both uncached and cached).
	nestedView := newVirtualGraphView(virtualGraphViewConfig{
		pred:  reachSym,
		graph: g,
	})
	var outerRows []string
	var nestedSameRootCount int
	var nestedOtherRootCount int
	err = nestedView.GetFacts(ast.NewAtom("reach", ast.String("a"), ast.Variable{Symbol: "X"}), func(a ast.Atom) error {
		outerRows = append(outerRows, a.String())
		if len(outerRows) == 1 {
			sameRows := collectQueryStrings(t, nestedView, ast.NewAtom("reach", ast.String("a"), ast.Variable{Symbol: "Y"}))
			nestedSameRootCount = len(sameRows)
			otherRows := collectQueryStrings(t, nestedView, ast.NewAtom("reach", ast.String("b"), ast.Variable{Symbol: "Z"}))
			nestedOtherRootCount = len(otherRows)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("nested GetFacts: %v", err)
	}
	if len(outerRows) != 4 || nestedSameRootCount != 4 || nestedOtherRootCount != 3 {
		t.Fatalf("nested counts: outer=%d same=%d other=%d, want 4, 4, 3",
			len(outerRows), nestedSameRootCount, nestedOtherRootCount)
	}
	// Total distinct pairs across a->{b,c,d,e} (4) and b->{c,d,e} (3) = 7, no double counting.
	if nestedView.Counters().MemoPairs != 7 {
		t.Fatalf("MemoPairs = %d, want 7", nestedView.Counters().MemoPairs)
	}
}

func TestVirtualGraphBudgetLimitsOverflowAndAbortModes(t *testing.T) {
	edgeSym := ast.PredicateSym{Symbol: "edge", Arity: 2}
	reach1 := ast.PredicateSym{Symbol: "reach1", Arity: 2}
	reach2 := ast.PredicateSym{Symbol: "reach2", Arity: 2}

	g, err := buildVirtualGraph(context.Background(), []virtualEdgeSource{
		{store: buildEdgeStore("edge", strEdges(
			[2]string{"a", "b"},
			[2]string{"b", "c"},
			[2]string{"c", "d"},
			[2]string{"d", "e"},
		)), pred: edgeSym},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Boundaries L-1, L, L+1 with C=10, D=2 (live writable), L=15 => room for M=3.
	writable := factstore.NewMultiIndexedArrayInMemoryStore()
	writable.Add(ast.NewAtom("preloaded", ast.String("p0")))
	budget := newVirtualAttemptBudget(15, 10, writable, writable.EstimateFactCount())
	writable.Add(ast.NewAtom("derived", ast.String("d1")))
	writable.Add(ast.NewAtom("derived", ast.String("d2")))

	v1 := newVirtualGraphView(virtualGraphViewConfig{
		pred:         reach1,
		graph:        g,
		budget:       budget,
		abortOnError: false,
	})
	v2 := newVirtualGraphView(virtualGraphViewConfig{
		pred:         reach2,
		graph:        g,
		budget:       budget,
		abortOnError: false,
	})

	// Discover 2 pairs in v1 (b->c, b->d... wait: from c -> {d, e} = 2 pairs => C+D+M = 14 = L-1).
	rows := collectQueryStrings(t, v1, ast.NewAtom("reach1", ast.String("c"), ast.Variable{Symbol: "X"}))
	if len(rows) != 2 || budget.MemoPairs() != 2 {
		t.Fatalf("L-1 step: rows=%d M=%d, want 2, 2", len(rows), budget.MemoPairs())
	}
	if err := budget.CheckFinal(); err != nil {
		t.Fatalf("CheckFinal at L-1: %v", err)
	}

	// Discover 1 pair in v2 (d -> e => C+D+M = 15 = L, equality passes).
	rows2 := collectQueryStrings(t, v2, ast.NewAtom("reach2", ast.String("d"), ast.Variable{Symbol: "X"}))
	if len(rows2) != 1 || budget.MemoPairs() != 3 {
		t.Fatalf("L step: rows=%d M=%d, want 1, 3", len(rows2), budget.MemoPairs())
	}
	if err := budget.CheckFinal(); err != nil {
		t.Fatalf("CheckFinal at L: %v", err)
	}

	// Next distinct pair hits L+1=16: stops BEFORE retaining excess pair.
	err = v1.GetFacts(ast.NewAtom("reach1", ast.String("a"), ast.Variable{Symbol: "X"}), func(ast.Atom) error {
		return nil
	})
	if !isFactLimitError(err) {
		t.Fatalf("L+1 err = %v, want fact size limit error", err)
	}
	if budget.MemoPairs() != 3 || v1.Counters().MemoPairs != 2 {
		t.Fatalf("excess pair retained: budget M=%d v1 M=%d, want 3, 2", budget.MemoPairs(), v1.Counters().MemoPairs)
	}

	// Reverse/forward deduplication: reverse from "e" discovers (d,e), (c,e) already in v1,
	// plus (b,e) and (a,e) new.
	dedupBudget := newVirtualAttemptBudget(10, 0, nil, 0)
	dedupView := newVirtualGraphView(virtualGraphViewConfig{
		pred:   reach1,
		graph:  g,
		budget: dedupBudget,
	})
	_ = collectQueryStrings(t, dedupView, ast.NewAtom("reach1", ast.String("c"), ast.Variable{Symbol: "X"})) // (c,d), (c,e) => M=2
	_ = collectQueryStrings(t, dedupView, ast.NewAtom("reach1", ast.Variable{Symbol: "X"}, ast.String("e"))) // (d,e), (c,e)[dup], (b,e), (a,e) => +3 => M=5
	if dedupBudget.MemoPairs() != 5 || dedupView.Counters().MemoPairs != 5 {
		t.Fatalf("reverse/forward dedup: budget=%d view=%d, want 5", dedupBudget.MemoPairs(), dedupView.Counters().MemoPairs)
	}
	// Completion markers stay separate per direction: reverseComplete["d"] is still absent
	// even though (c,d) was discovered by forward("c").
	dID, _ := g.lookup(ast.String("d"))
	if _, ok := dedupView.reverseComplete[dID]; ok {
		t.Fatal("forward search from c incorrectly marked reverseComplete for d")
	}

	// Oversized single lookup (a reaches 4 nodes, L=2) stops before retaining 3rd pair.
	singleBudget := newVirtualAttemptBudget(2, 0, nil, 0)
	singleView := newVirtualGraphView(virtualGraphViewConfig{
		pred:         reach1,
		graph:        g,
		budget:       singleBudget,
		abortOnError: false,
	})
	emitted := 0
	err = singleView.GetFacts(ast.NewAtom("reach1", ast.String("a"), ast.Variable{Symbol: "X"}), func(ast.Atom) error {
		emitted++
		return nil
	})
	if !isFactLimitError(err) {
		t.Fatalf("oversized lookup err = %v, want fact limit error", err)
	}
	if emitted != 2 || singleBudget.MemoPairs() != 2 || singleView.Counters().MemoPairs != 2 {
		t.Fatalf("oversized lookup retained excess: emitted=%d budget=%d view=%d, want 2",
			emitted, singleBudget.MemoPairs(), singleView.Counters().MemoPairs)
	}

	// Failed membership across many sources charges M and aborts via virtualAbortPanic in abort mode.
	var manyEdges [][2]ast.BaseTerm
	manyEdges = append(manyEdges, [2]ast.BaseTerm{ast.String("pre"), ast.String("target")})
	for i := 0; i < 6; i++ {
		manyEdges = append(manyEdges, [2]ast.BaseTerm{
			ast.String(fmt.Sprintf("s%d", i)),
			ast.String(fmt.Sprintf("m%d", i)),
		})
	}
	manyGraph, err := buildVirtualGraph(context.Background(), []virtualEdgeSource{
		{store: buildEdgeStore("edge", manyEdges), pred: edgeSym},
	})
	if err != nil {
		t.Fatal(err)
	}
	abortBudget := newVirtualAttemptBudget(3, 0, nil, 0)
	abortView := newVirtualGraphView(virtualGraphViewConfig{
		pred:         reach1,
		graph:        manyGraph,
		orientation:  virtualLeftRecursive, // tie breaks forward from s_i
		budget:       abortBudget,
		abortOnError: true,
	})
	var panicked any
	func() {
		defer func() { panicked = recover() }()
		for i := 0; i < 6; i++ {
			if abortView.Contains(ast.NewAtom("reach1", ast.String(fmt.Sprintf("s%d", i)), ast.String("target"))) {
				t.Fatalf("unexpected hit for s%d", i)
			}
		}
	}()
	abort, ok := panicked.(virtualAbortPanic)
	if !ok || !isFactLimitError(abort.err) {
		t.Fatalf("recovered = %#v, want virtualAbortPanic with fact limit error", panicked)
	}
	if abortBudget.MemoPairs() != 3 {
		t.Fatalf("failed membership retained excess pair: M=%d, want 3", abortBudget.MemoPairs())
	}

	// Overflow-safe arithmetic checks.
	overflowBudget := newVirtualAttemptBudget(100, 0, nil, 0)
	if err := overflowBudget.Preflight(math.MaxInt - 50); err == nil {
		t.Fatal("expected Preflight to reject baseEstimate + L overflow")
	}
	if err := overflowBudget.Preflight(math.MaxInt - 100); err == nil {
		t.Fatal("expected Preflight to reject baseEstimate + L == math.MaxInt")
	}
	priorTooBig := newVirtualAttemptBudget(10, 11, nil, 0)
	if err := priorTooBig.Preflight(100); !isFactLimitError(err) {
		t.Fatalf("expected Preflight to reject C > L, got %v", err)
	}
	if err := checkBudgetTotal(math.MaxInt-1, 5, 0, math.MaxInt); !isFactLimitError(err) {
		t.Fatalf("expected checkBudgetTotal to reject C+D overflow, got %v", err)
	}
	if err := checkBudgetTotal(math.MaxInt-1, 0, 5, math.MaxInt); !isFactLimitError(err) {
		t.Fatalf("expected checkBudgetTotal to reject C+D+M overflow, got %v", err)
	}
}

type cancellingEdgeStore struct {
	factstore.ReadOnlyFactStore
	cancelAfter int
	cancel      context.CancelFunc
}

func (s *cancellingEdgeStore) GetFacts(query ast.Atom, fn func(ast.Atom) error) error {
	seen := 0
	return s.ReadOnlyFactStore.GetFacts(query, func(a ast.Atom) error {
		seen++
		if seen == s.cancelAfter {
			s.cancel()
		}
		return fn(a)
	})
}

func TestVirtualGraphContextCancellation(t *testing.T) {
	edgeSym := ast.PredicateSym{Symbol: "edge", Arity: 2}
	reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}

	raw := buildEdgeStore("edge", strEdges(
		[2]string{"a", "b"},
		[2]string{"b", "c"},
		[2]string{"c", "d"},
		[2]string{"d", "e"},
	))

	// Cancel during graph construction.
	buildCtx, cancelBuild := context.WithCancel(context.Background())
	_, err := buildVirtualGraph(buildCtx, []virtualEdgeSource{
		{store: &cancellingEdgeStore{ReadOnlyFactStore: raw, cancelAfter: 2, cancel: cancelBuild}, pred: edgeSym},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("buildVirtualGraph err = %v, want context.Canceled", err)
	}

	g, err := buildVirtualGraph(context.Background(), []virtualEdgeSource{
		{store: raw, pred: edgeSym},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Cancel mid-traversal in ordinary error mode.
	travCtx, cancelTrav := context.WithCancel(context.Background())
	view := newVirtualGraphView(virtualGraphViewConfig{
		ctx:          travCtx,
		pred:         reachSym,
		graph:        g,
		abortOnError: false,
	})
	err = view.GetFacts(ast.NewAtom("reach", ast.String("a"), ast.Variable{Symbol: "X"}), func(ast.Atom) error {
		cancelTrav()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("traversal cancel err = %v, want context.Canceled", err)
	}
	aID, _ := g.lookup(ast.String("a"))
	if _, cached := view.forwardComplete[aID]; cached {
		t.Fatal("cancelled traversal was cached as complete")
	}

	// Pre-cancelled context in abort mode panics with virtualAbortPanic{context.Canceled}.
	abortView := newVirtualGraphView(virtualGraphViewConfig{
		ctx:          travCtx,
		pred:         reachSym,
		graph:        g,
		abortOnError: true,
	})
	var panicked any
	func() {
		defer func() { panicked = recover() }()
		_ = abortView.Contains(ast.NewAtom("reach", ast.String("a"), ast.String("b")))
	}()
	abort, ok := panicked.(virtualAbortPanic)
	if !ok || !errors.Is(abort.err, context.Canceled) {
		t.Fatalf("recovered = %#v, want virtualAbortPanic{context.Canceled}", panicked)
	}
}

func TestVirtualGraphConcurrentReadersRace(t *testing.T) {
	edgeSym := ast.PredicateSym{Symbol: "edge", Arity: 2}
	reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}

	edges := strEdges(
		[2]string{"a", "b"}, [2]string{"b", "c"}, [2]string{"c", "d"},
		[2]string{"d", "b"}, [2]string{"a", "e"}, [2]string{"e", "f"},
	)
	g, err := buildVirtualGraph(context.Background(), []virtualEdgeSource{
		{store: buildEdgeStore("edge", edges), pred: edgeSym},
	})
	if err != nil {
		t.Fatal(err)
	}

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			orientation := virtualRightRecursive
			if id%2 == 1 {
				orientation = virtualLeftRecursive
			}
			view := newVirtualGraphView(virtualGraphViewConfig{
				ctx:         context.Background(),
				pred:        reachSym,
				graph:       g,
				orientation: orientation,
			})
			if !view.Contains(ast.NewAtom("reach", ast.String("a"), ast.String("d"))) {
				errs <- fmt.Errorf("worker %d: expected reach(a, d)", id)
				return
			}
			if view.Contains(ast.NewAtom("reach", ast.String("f"), ast.String("a"))) {
				errs <- fmt.Errorf("worker %d: unexpected reach(f, a)", id)
				return
			}
			var fwdCount int
			if err := view.GetFacts(ast.NewAtom("reach", ast.String("a"), ast.Variable{Symbol: "X"}), func(ast.Atom) error {
				fwdCount++
				return nil
			}); err != nil {
				errs <- err
				return
			}
			if fwdCount != 5 {
				errs <- fmt.Errorf("worker %d: forward(a) = %d, want 5", id, fwdCount)
				return
			}
			var revCount int
			if err := view.GetFacts(ast.NewAtom("reach", ast.Variable{Symbol: "X"}, ast.String("d")), func(ast.Atom) error {
				revCount++
				return nil
			}); err != nil {
				errs <- err
				return
			}
			if revCount != 4 {
				errs <- fmt.Errorf("worker %d: reverse(d) = %d, want 4", id, revCount)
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

type panickingReadOnlyStore struct {
	factstore.ReadOnlyFactStore
	panicVal any
}

func (s panickingReadOnlyStore) GetFacts(ast.Atom, func(ast.Atom) error) error {
	panic(s.panicVal)
}

func TestVirtualGraphProofViewOrderPreferenceAndBudget(t *testing.T) {
	edgeSym := ast.PredicateSym{Symbol: "edge", Arity: 2}
	reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}

	// Include terms that exercise whole-atom comparator ordering (/a vs /a%20b,
	// where % < , and % < )) and identical printed forms ([0] vs [0.0]).
	nameA, err := ast.Name("/a")
	if err != nil {
		t.Fatal(err)
	}
	nameAPct, err := ast.Name("/a%20b")
	if err != nil {
		t.Fatal(err)
	}
	listInt := ast.List([]ast.Constant{ast.Number(0)})
	listFloat := ast.List([]ast.Constant{ast.Float64(0.0)})

	orderEdges := [][2]ast.BaseTerm{
		{nameA, nameA},
		{nameA, nameAPct},
		{nameAPct, nameA},
		{listInt, ast.Number(1)},
		{listFloat, ast.Number(0)},
		{listInt, listInt},
		{listFloat, listFloat},
	}
	orderGraph, err := buildVirtualGraph(context.Background(), []virtualEdgeSource{
		{store: buildEdgeStore("edge", orderEdges), pred: edgeSym},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Build a materialized reference store wrapped in explanationFactStore.
	refStore := factstore.NewMultiIndexedArrayInMemoryStore()
	for _, atom := range referenceClosure(reachSym, orderEdges) {
		refStore.Add(atom)
	}
	refExplain := explanationFactStore{ReadOnlyFactStore: refStore}

	proofView := newVirtualGraphView(virtualGraphViewConfig{
		pred:         reachSym,
		graph:        orderGraph,
		orientation:  virtualRightRecursive,
		budget:       newVirtualAttemptBudget(100, 0, nil, 0),
		proofMode:    true,
		abortOnError: true,
	})
	proofExplain := explanationFactStore{ReadOnlyFactStore: proofView}

	queries := []ast.Atom{
		ast.NewAtom("reach", ast.Variable{Symbol: "X"}, ast.Variable{Symbol: "Y"}),
		ast.NewAtom("reach", ast.Variable{Symbol: "X"}, ast.Variable{Symbol: "X"}),
		ast.NewAtom("reach", nameA, ast.Variable{Symbol: "Y"}),
		ast.NewAtom("reach", ast.Variable{Symbol: "X"}, nameA),
	}
	for _, q := range queries {
		var want, got []ast.Atom
		sameVar := isSameNamedVar(q.Args[0], q.Args[1])
		if err := refExplain.GetFacts(q, func(a ast.Atom) error {
			if sameVar && !a.Args[0].Equals(a.Args[1]) {
				return nil
			}
			want = append(want, a)
			return nil
		}); err != nil {
			t.Fatalf("ref GetFacts(%v): %v", q, err)
		}
		if err := proofExplain.GetFacts(q, func(a ast.Atom) error { got = append(got, a); return nil }); err != nil {
			t.Fatalf("proof GetFacts(%v): %v", q, err)
		}
		if len(got) != len(want) {
			t.Fatalf("query %v: len=%d, want %d", q, len(got), len(want))
		}
		for i := range want {
			if !got[i].Equals(want[i]) {
				t.Fatalf("query %v row %d: got %v (%#v), want %v (%#v)", q, i, got[i], got[i].Args, want[i], want[i].Args)
			}
		}
	}

	// Proof membership prefers reverse for right recursion even when outDeg(src) < inDeg(dst).
	skewEdges := strEdges(
		[2]string{"src", "dead"},
		[2]string{"p1", "dst"},
		[2]string{"p2", "dst"},
		[2]string{"p3", "dst"},
		[2]string{"p4", "dst"},
	)
	skewGraph, err := buildVirtualGraph(context.Background(), []virtualEdgeSource{
		{store: buildEdgeStore("edge", skewEdges), pred: edgeSym},
	})
	if err != nil {
		t.Fatal(err)
	}
	rightProof := newVirtualGraphView(virtualGraphViewConfig{
		pred:        reachSym,
		graph:       skewGraph,
		orientation: virtualRightRecursive,
		budget:      newVirtualAttemptBudget(100, 0, nil, 0),
		proofMode:   true,
	})
	if rightProof.Contains(ast.NewAtom("reach", ast.String("src"), ast.String("dst"))) {
		t.Fatal("unexpected reach(src, dst)")
	}
	// Reverse from dst discovers 4 pairs (p1..p4 -> dst), not 1 (src -> dead).
	if rightProof.Counters().MemoPairs != 4 || rightProof.Counters().Traversals != 1 {
		t.Fatalf("right proof membership counters = %+v, want memo=4 traversals=1", rightProof.Counters())
	}

	// Proof budget bounds memo pairs + buffered rows together, aborts from Contains
	// with virtualAbortPanic, and never reports absence on an incomplete search.
	tightBudget := newVirtualAttemptBudget(2, 0, nil, 0)
	tightView := newVirtualGraphView(virtualGraphViewConfig{
		pred:         reachSym,
		graph:        skewGraph,
		orientation:  virtualRightRecursive,
		budget:       tightBudget,
		proofMode:    true,
		abortOnError: true,
	})
	var panicked any
	func() {
		defer func() { panicked = recover() }()
		_ = tightView.Contains(ast.NewAtom("reach", ast.String("src"), ast.String("dst")))
	}()
	abort, ok := panicked.(virtualAbortPanic)
	if !ok || !isFactLimitError(abort.err) {
		t.Fatalf("Contains recovered = %#v, want virtualAbortPanic with fact limit error", panicked)
	}
	if tightBudget.MemoPairs() != 2 || tightBudget.BufferedRows() != 0 {
		t.Fatalf("budget after abort: memo=%d buf=%d, want 2, 0", tightBudget.MemoPairs(), tightBudget.BufferedRows())
	}

	// Tie-group buffering counts buffered rows together with memo pairs and releases on abort.
	tieBudget := newVirtualAttemptBudget(3, 0, nil, 0)
	tieView := newVirtualGraphView(virtualGraphViewConfig{
		pred:         reachSym,
		graph:        orderGraph,
		orientation:  virtualRightRecursive,
		budget:       tieBudget,
		proofMode:    true,
		abortOnError: true,
	})
	panicked = nil
	func() {
		defer func() { panicked = recover() }()
		_ = tieView.GetFacts(ast.NewAtom("reach", ast.Variable{Symbol: "X"}, ast.Variable{Symbol: "Y"}), func(ast.Atom) error {
			return nil
		})
	}()
	abort, ok = panicked.(virtualAbortPanic)
	if !ok || !isFactLimitError(abort.err) {
		t.Fatalf("tie-group recovered = %#v, want virtualAbortPanic with fact limit error", panicked)
	}
	if tieBudget.BufferedRows() != 0 {
		t.Fatalf("buffered rows leaked after panic: %d", tieBudget.BufferedRows())
	}

	// Cancellation mid-proof returns context.Canceled and does not produce a partial proof.
	chainEdges := strEdges([2]string{"a", "b"}, [2]string{"b", "c"}, [2]string{"c", "d"})
	chainRaw := buildEdgeStore("edge", chainEdges)
	chainGraph, err := buildVirtualGraph(context.Background(), []virtualEdgeSource{
		{store: chainRaw, pred: edgeSym},
	})
	if err != nil {
		t.Fatal(err)
	}
	cancelCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var reads routedReadSet
	if err := reads.addMaterializedUnknown(edgeSym, &cancellingEdgeStore{
		ReadOnlyFactStore: chainRaw,
		cancelAfter:       1,
		cancel:            cancel,
	}); err != nil {
		t.Fatal(err)
	}
	if err := reads.reserveVirtual(reachSym); err != nil {
		t.Fatal(err)
	}
	cancelView := newVirtualGraphView(virtualGraphViewConfig{
		ctx:          cancelCtx,
		pred:         reachSym,
		graph:        chainGraph,
		orientation:  virtualRightRecursive,
		budget:       newVirtualAttemptBudget(100, 0, nil, 0),
		proofMode:    true,
		abortOnError: true,
	})
	cancelStore, err := reads.storeWithVirtualOverlay(factstore.NewMultiIndexedArrayInMemoryStore(), map[ast.PredicateSym]factstore.ReadOnlyFactStore{
		reachSym: cancelView,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	info, _, _ := analyzeSnippet(t, `
		Decl edge(A, B) descr [extensional()].
		Decl reach(A, B).
		reach(A, B) :- edge(A, B).
		reach(A, C) :- edge(A, B), reach(B, C).
	`)
	lines, partial, err := explainGoal(cancelCtx, info, cancelStore, ast.NewAtom("reach", ast.String("a"), ast.String("d")))
	if !errors.Is(err, context.Canceled) || partial || lines != nil {
		t.Fatalf("mid-proof cancel = (%v, %v, %v), want (nil, false, context.Canceled)", lines, partial, err)
	}

	// Unrelated panics are not swallowed by explainGoal.
	panicked = nil
	func() {
		defer func() { panicked = recover() }()
		panicInfo := &mangleanalysis.ProgramInfo{
			Rules: []ast.Clause{
				{
					Head:     ast.NewAtom("goal", ast.Variable{Symbol: "X"}),
					Premises: []ast.Term{ast.NewAtom("edge", ast.Variable{Symbol: "X"}, ast.Variable{Symbol: "Y"})},
				},
			},
		}
		_, _, _ = explainGoal(context.Background(), panicInfo, panickingReadOnlyStore{panicVal: "unrelated boom"}, ast.NewAtom("goal", ast.String("a")))
	}()
	if panicked != "unrelated boom" {
		t.Fatalf("explainGoal swallowed unrelated panic: got %#v, want %q", panicked, "unrelated boom")
	}
}

package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
)

var errVirtualStop = errors.New("virtual stop")

const partialGraphProofBudgetMarker = "[partial: graph proof budget exceeded]"

var errProofBudgetExceeded = errors.New("graph proof budget exceeded")

// virtualAbortPanic aborts synchronous evaluation immediately when a virtual
// lookup hits the fact limit, context cancellation, or an internal error,
// because Mangle v0.7.0 ignores GetFacts errors in positive premises.
type virtualAbortPanic struct {
	err error
}

func (p virtualAbortPanic) Error() string {
	if p.err == nil {
		return "virtual graph abort"
	}
	return p.err.Error()
}

// virtualProofAbortPanic aborts provenance proof search immediately when a
// virtual proof lookup hits the proof budget, context cancellation, or an
// internal error, including from boolean Contains.
type virtualProofAbortPanic struct {
	err error
}

func (p virtualProofAbortPanic) Error() string {
	if p.err == nil {
		return "virtual graph proof abort"
	}
	return p.err.Error()
}

type virtualClosureOrientation uint8

const (
	virtualRightRecursive virtualClosureOrientation = iota
	virtualLeftRecursive
)

type virtualEdgeSource struct {
	store factstore.ReadOnlyFactStore
	pred  ast.PredicateSym
}

type rawEdge struct {
	src uint32
	dst uint32
}

// virtualGraph is an immutable forward/reverse adjacency index built once per
// run and closure from one or more completed binary edge stores. It is safe
// for concurrent read-only use without locking.
type virtualGraph struct {
	terms         []ast.BaseTerm
	index         map[uint64][]uint32
	fwdOffsets    []uint32
	fwdTargets    []uint32
	revOffsets    []uint32
	revSources    []uint32
	sources       []uint32
	edgeCount     int
	buildDuration time.Duration
}

func buildVirtualGraph(ctx context.Context, sources []virtualEdgeSource) (*virtualGraph, error) {
	start := time.Now()
	var done <-chan struct{}
	if ctx != nil {
		done = ctx.Done()
	}
	if err := checkContextDone(ctx, done); err != nil {
		return nil, err
	}
	for _, src := range sources {
		if src.store == nil {
			return nil, fmt.Errorf("virtual graph edge source %s requires a non-nil store", src.pred)
		}
		if src.pred.Arity != 2 {
			return nil, fmt.Errorf("virtual graph edge predicate %s must be binary, got arity %d", src.pred, src.pred.Arity)
		}
	}

	var tempTerms []ast.BaseTerm
	tempIndex := make(map[uint64][]uint32)
	var rawEdges []rawEdge

	intern := func(term ast.BaseTerm) (uint32, error) {
		h := term.Hash()
		for _, id := range tempIndex[h] {
			if tempTerms[id].Equals(term) {
				return id, nil
			}
		}
		if len(tempTerms) >= math.MaxUint32 {
			return 0, fmt.Errorf("virtual graph vertex count exceeds uint32 capacity")
		}
		id := uint32(len(tempTerms))
		tempTerms = append(tempTerms, term)
		tempIndex[h] = append(tempIndex[h], id)
		return id, nil
	}

	for _, src := range sources {
		if err := checkContextDone(ctx, done); err != nil {
			return nil, err
		}
		err := src.store.GetFacts(ast.NewQuery(src.pred), func(atom ast.Atom) error {
			if err := checkContextDone(ctx, done); err != nil {
				return err
			}
			if len(atom.Args) != 2 {
				return fmt.Errorf("virtual graph edge fact %s has %d args, want 2", atom, len(atom.Args))
			}
			srcID, err := intern(atom.Args[0])
			if err != nil {
				return err
			}
			dstID, err := intern(atom.Args[1])
			if err != nil {
				return err
			}
			rawEdges = append(rawEdges, rawEdge{src: srcID, dst: dstID})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	if err := checkContextDone(ctx, done); err != nil {
		return nil, err
	}

	vertexCount := len(tempTerms)
	if vertexCount == 0 || len(rawEdges) == 0 {
		return &virtualGraph{
			buildDuration: time.Since(start),
		}, nil
	}

	order := make([]uint32, vertexCount)
	for i := range order {
		order[i] = uint32(i)
	}
	slices.SortFunc(order, func(a, b uint32) int {
		return compareBaseTerms(tempTerms[a], tempTerms[b])
	})

	if err := checkContextDone(ctx, done); err != nil {
		return nil, err
	}

	terms := make([]ast.BaseTerm, vertexCount)
	oldToNew := make([]uint32, vertexCount)
	index := make(map[uint64][]uint32, len(tempIndex))
	for newID, oldID := range order {
		term := tempTerms[oldID]
		id := uint32(newID)
		terms[id] = term
		oldToNew[oldID] = id
		h := term.Hash()
		index[h] = append(index[h], id)
	}

	for i := range rawEdges {
		if i&4095 == 0 {
			if err := checkContextDone(ctx, done); err != nil {
				return nil, err
			}
		}
		rawEdges[i].src = oldToNew[rawEdges[i].src]
		rawEdges[i].dst = oldToNew[rawEdges[i].dst]
	}

	slices.SortFunc(rawEdges, func(a, b rawEdge) int {
		if c := cmp.Compare(a.src, b.src); c != 0 {
			return c
		}
		return cmp.Compare(a.dst, b.dst)
	})
	rawEdges = slices.Compact(rawEdges)

	if err := checkContextDone(ctx, done); err != nil {
		return nil, err
	}

	if len(rawEdges) > math.MaxUint32 {
		return nil, fmt.Errorf("virtual graph edge count %d exceeds uint32 capacity", len(rawEdges))
	}

	fwdOffsets := make([]uint32, vertexCount+1)
	fwdTargets := make([]uint32, len(rawEdges))
	revCounts := make([]uint32, vertexCount)
	for i, e := range rawEdges {
		if i&4095 == 0 {
			if err := checkContextDone(ctx, done); err != nil {
				return nil, err
			}
		}
		fwdOffsets[e.src+1]++
		fwdTargets[i] = e.dst
		revCounts[e.dst]++
	}
	var sourceVertices []uint32
	for v := 0; v < vertexCount; v++ {
		if fwdOffsets[v+1] > 0 {
			sourceVertices = append(sourceVertices, uint32(v))
		}
		fwdOffsets[v+1] += fwdOffsets[v]
	}

	revOffsets := make([]uint32, vertexCount+1)
	for v := 0; v < vertexCount; v++ {
		revOffsets[v+1] = revOffsets[v] + revCounts[v]
	}
	revCursor := slices.Clone(revOffsets[:vertexCount])
	revSources := make([]uint32, len(rawEdges))
	for i, e := range rawEdges {
		if i&4095 == 0 {
			if err := checkContextDone(ctx, done); err != nil {
				return nil, err
			}
		}
		pos := revCursor[e.dst]
		revSources[pos] = e.src
		revCursor[e.dst] = pos + 1
	}

	return &virtualGraph{
		terms:         terms,
		index:         index,
		fwdOffsets:    fwdOffsets,
		fwdTargets:    fwdTargets,
		revOffsets:    revOffsets,
		revSources:    revSources,
		sources:       sourceVertices,
		edgeCount:     len(rawEdges),
		buildDuration: time.Since(start),
	}, nil
}

func (g *virtualGraph) hasAnyEdge() bool {
	return g != nil && g.edgeCount > 0
}

func (g *virtualGraph) lookup(term ast.BaseTerm) (uint32, bool) {
	if g == nil || len(g.index) == 0 {
		return 0, false
	}
	for _, id := range g.index[term.Hash()] {
		if g.terms[id].Equals(term) {
			return id, true
		}
	}
	return 0, false
}

func (g *virtualGraph) fwdNeighbors(u uint32) []uint32 {
	return g.fwdTargets[g.fwdOffsets[u]:g.fwdOffsets[u+1]]
}

func (g *virtualGraph) revNeighbors(v uint32) []uint32 {
	return g.revSources[g.revOffsets[v]:g.revOffsets[v+1]]
}

func (g *virtualGraph) outDegree(u uint32) int {
	return int(g.fwdOffsets[u+1] - g.fwdOffsets[u])
}

func (g *virtualGraph) inDegree(v uint32) int {
	return int(g.revOffsets[v+1] - g.revOffsets[v])
}

func (g *virtualGraph) hasDirectEdge(src, dst uint32) (bool, int) {
	fwd := g.fwdNeighbors(src)
	rev := g.revNeighbors(dst)
	if len(fwd) <= len(rev) {
		return binarySearchUint32(fwd, dst)
	}
	return binarySearchUint32(rev, src)
}

func binarySearchUint32(sorted []uint32, target uint32) (bool, int) {
	lo, hi := 0, len(sorted)
	probes := 0
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		probes++
		val := sorted[mid]
		if val == target {
			return true, probes
		}
		if val < target {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return false, probes
}

func compareBaseTerms(a, b ast.BaseTerm) int {
	if a.Equals(b) {
		return 0
	}
	if order := strings.Compare(a.String(), b.String()); order != 0 {
		return order
	}
	if left, ok := a.(ast.Constant); ok {
		if right, ok := b.(ast.Constant); ok {
			if order := compareExplanationConstants(left, right); order != 0 {
				return order
			}
		}
	}
	return cmp.Compare(a.Hash(), b.Hash())
}

func checkContextDone(ctx context.Context, done <-chan struct{}) error {
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return ctx.Err()
	default:
		return nil
	}
}

func addIntChecked(a, b int) (int, bool) {
	if b > 0 && a > math.MaxInt-b {
		return 0, false
	}
	if b < 0 && a < math.MinInt-b {
		return 0, false
	}
	return a + b, true
}

func saturatingAddInt(a, b int) int {
	sum, ok := addIntChecked(a, b)
	if !ok {
		if b > 0 {
			return math.MaxInt
		}
		return math.MinInt
	}
	return sum
}

func checkBudgetTotal(priorRows, derivedRows, memoPairs, limit int) error {
	cd, ok := addIntChecked(priorRows, derivedRows)
	if !ok {
		return fmt.Errorf("fact size limit reached: total exceeds %d", limit)
	}
	total, ok := addIntChecked(cd, memoPairs)
	if !ok {
		return fmt.Errorf("fact size limit reached: total exceeds %d", limit)
	}
	if total > limit {
		return fmt.Errorf("fact size limit reached %d > %d", total, limit)
	}
	return nil
}

// virtualAttemptBudget tracks the shared per-attempt memoized pair count M
// across all virtual closures in one evaluation attempt and enforces
// C + D + M <= L with overflow-safe arithmetic.
type virtualAttemptBudget struct {
	limit               int
	priorRows           int
	initialWritableRows int
	writable            factstore.FactStore
	memoPairs           int
}

func newVirtualAttemptBudget(limit, priorRows int, writable factstore.FactStore, initialWritableRows int) *virtualAttemptBudget {
	return &virtualAttemptBudget{
		limit:               limit,
		priorRows:           priorRows,
		initialWritableRows: initialWritableRows,
		writable:            writable,
	}
}

func (b *virtualAttemptBudget) MemoPairs() int {
	if b == nil {
		return 0
	}
	return b.memoPairs
}

func (b *virtualAttemptBudget) DerivedRows() int {
	if b == nil || b.writable == nil {
		return 0
	}
	d := b.writable.EstimateFactCount() - b.initialWritableRows
	if d < 0 {
		return 0
	}
	return d
}

// Preflight verifies C <= L and that Mangle's initial EstimateFactCount() + L
// stays strictly below math.MaxInt so Mangle's strict > check remains active.
func (b *virtualAttemptBudget) Preflight(baseEstimate int) error {
	if b == nil {
		return nil
	}
	if b.priorRows > b.limit {
		return fmt.Errorf("fact size limit reached %d > %d", b.priorRows, b.limit)
	}
	if sum, ok := addIntChecked(baseEstimate, b.limit); !ok || sum == math.MaxInt {
		return fmt.Errorf("fact size limit overflow: initial estimate %d + limit %d exceeds int range", baseEstimate, b.limit)
	}
	return nil
}

func (b *virtualAttemptBudget) CheckFinal() error {
	if b == nil {
		return nil
	}
	return checkBudgetTotal(b.priorRows, b.DerivedRows(), b.memoPairs, b.limit)
}

func (b *virtualAttemptBudget) tryCharge() error {
	if b == nil {
		return nil
	}
	nextM, ok := addIntChecked(b.memoPairs, 1)
	if !ok {
		return fmt.Errorf("fact size limit reached: memo count exceeds %d", b.limit)
	}
	if err := checkBudgetTotal(b.priorRows, b.DerivedRows(), nextM, b.limit); err != nil {
		return err
	}
	b.memoPairs = nextM
	return nil
}

type virtualProofBudget struct {
	limit        int
	memoPairs    int
	bufferedRows int
}

func newVirtualProofBudget(limit int) *virtualProofBudget {
	return &virtualProofBudget{limit: limit}
}

func (b *virtualProofBudget) MemoPairs() int {
	if b == nil {
		return 0
	}
	return b.memoPairs
}

func (b *virtualProofBudget) BufferedRows() int {
	if b == nil {
		return 0
	}
	return b.bufferedRows
}

func (b *virtualProofBudget) tryChargeMemo() error {
	if b == nil {
		return nil
	}
	nextMemo, ok := addIntChecked(b.memoPairs, 1)
	if !ok {
		return errProofBudgetExceeded
	}
	total, ok := addIntChecked(nextMemo, b.bufferedRows)
	if !ok || total > b.limit {
		return errProofBudgetExceeded
	}
	b.memoPairs = nextMemo
	return nil
}

func (b *virtualProofBudget) tryReserveBuffered(n int) error {
	if b == nil || n <= 0 {
		return nil
	}
	nextBuf, ok := addIntChecked(b.bufferedRows, n)
	if !ok {
		return errProofBudgetExceeded
	}
	total, ok := addIntChecked(b.memoPairs, nextBuf)
	if !ok || total > b.limit {
		return errProofBudgetExceeded
	}
	b.bufferedRows = nextBuf
	return nil
}

func (b *virtualProofBudget) releaseBuffered(n int) {
	if b == nil || n <= 0 {
		return
	}
	b.bufferedRows -= n
	if b.bufferedRows < 0 {
		b.bufferedRows = 0
	}
}

type virtualGraphCounters struct {
	Membership     int64
	Forward        int64
	Reverse        int64
	Unbound        int64
	MemoPairs      int64
	Traversals     int64
	EdgesInspected int64
	CacheHits      int64
}

type virtualGraphViewConfig struct {
	ctx          context.Context
	pred         ast.PredicateSym
	graph        *virtualGraph
	orientation  virtualClosureOrientation
	budget       *virtualAttemptBudget
	proofBudget  *virtualProofBudget
	proofMode    bool
	abortOnError bool
}

// virtualGraphView is a per-attempt or per-rule proof, single-goroutine
// memoized ReadOnlyFactStore over an immutable virtualGraph.
type virtualGraphView struct {
	ctx          context.Context
	done         <-chan struct{}
	pred         ast.PredicateSym
	graph        *virtualGraph
	orientation  virtualClosureOrientation
	budget       *virtualAttemptBudget
	proofBudget  *virtualProofBudget
	proofMode    bool
	abortOnError bool

	pairs           map[uint64]struct{}
	forwardComplete map[uint32][]uint32
	reverseComplete map[uint32][]uint32
	proofSources    []uint32
	bitsetPool      [][]uint64
	counters        virtualGraphCounters
}

var _ factstore.ReadOnlyFactStore = (*virtualGraphView)(nil)

func newVirtualGraphView(cfg virtualGraphViewConfig) *virtualGraphView {
	var done <-chan struct{}
	if cfg.ctx != nil {
		done = cfg.ctx.Done()
	}
	return &virtualGraphView{
		ctx:          cfg.ctx,
		done:         done,
		pred:         cfg.pred,
		graph:        cfg.graph,
		orientation:  cfg.orientation,
		budget:       cfg.budget,
		proofBudget:  cfg.proofBudget,
		proofMode:    cfg.proofMode,
		abortOnError: cfg.abortOnError,
	}
}

func (v *virtualGraphView) isExplanationOrdered(pred ast.PredicateSym) bool {
	return v.proofMode && pred == v.pred
}

func (v *virtualGraphView) Counters() virtualGraphCounters {
	return v.counters
}

func (v *virtualGraphView) hasAnyEdge() bool {
	return v.graph.hasAnyEdge()
}

func (v *virtualGraphView) ListPredicates() []ast.PredicateSym {
	return []ast.PredicateSym{v.pred}
}

func (v *virtualGraphView) EstimateFactCount() int {
	return int(v.counters.MemoPairs)
}

func (v *virtualGraphView) Contains(a ast.Atom) bool {
	found := false
	_ = v.GetFacts(a, func(ast.Atom) error {
		found = true
		return errVirtualStop
	})
	return found
}

func (v *virtualGraphView) GetFacts(query ast.Atom, cb func(ast.Atom) error) error {
	if query.Predicate != v.pred {
		return nil
	}
	if err := checkContextDone(v.ctx, v.done); err != nil {
		return v.fail(err)
	}
	if len(query.Args) != 2 {
		return v.fail(fmt.Errorf("virtual predicate %s expects 2 arguments, got %d", v.pred, len(query.Args)))
	}
	if cb == nil {
		return v.fail(fmt.Errorf("virtual predicate %s requires a non-nil callback", v.pred))
	}

	srcBound := isBoundQueryTerm(query.Args[0])
	dstBound := isBoundQueryTerm(query.Args[1])

	switch {
	case srcBound && dstBound:
		return v.lookupMembership(query.Args[0], query.Args[1], cb)
	case srcBound:
		return v.lookupForward(query.Args[0], cb)
	case dstBound:
		return v.lookupReverse(query.Args[1], cb)
	default:
		sameVar := isSameNamedVar(query.Args[0], query.Args[1])
		return v.lookupUnbound(sameVar, cb)
	}
}

func isBoundQueryTerm(term ast.BaseTerm) bool {
	_, isVar := term.(ast.Variable)
	return !isVar
}

func isSameNamedVar(a, b ast.BaseTerm) bool {
	va, okA := a.(ast.Variable)
	if !okA || va.Symbol == "_" {
		return false
	}
	vb, okB := b.(ast.Variable)
	return okB && va.Symbol == vb.Symbol
}

func packPair(src, dst uint32) uint64 {
	return uint64(src)<<32 | uint64(dst)
}

func (v *virtualGraphView) fail(err error) error {
	if v.abortOnError {
		if v.proofMode {
			panic(virtualProofAbortPanic{err: err})
		}
		panic(virtualAbortPanic{err: err})
	}
	return err
}

func (v *virtualGraphView) makeAtom(srcID, dstID uint32) ast.Atom {
	return ast.Atom{
		Predicate: v.pred,
		Args:      []ast.BaseTerm{v.graph.terms[srcID], v.graph.terms[dstID]},
	}
}

func (v *virtualGraphView) hasPair(srcID, dstID uint32) bool {
	_, ok := v.pairs[packPair(srcID, dstID)]
	return ok
}

func (v *virtualGraphView) recordPair(srcID, dstID uint32) error {
	key := packPair(srcID, dstID)
	if _, exists := v.pairs[key]; exists {
		return nil
	}
	if v.proofMode {
		if err := v.proofBudget.tryChargeMemo(); err != nil {
			if ctxErr := checkContextDone(v.ctx, v.done); ctxErr != nil {
				return ctxErr
			}
			return err
		}
	} else {
		if err := v.budget.tryCharge(); err != nil {
			if ctxErr := checkContextDone(v.ctx, v.done); ctxErr != nil {
				return ctxErr
			}
			return err
		}
	}
	if v.pairs == nil {
		v.pairs = make(map[uint64]struct{})
	}
	v.pairs[key] = struct{}{}
	v.counters.MemoPairs++
	return nil
}

func (v *virtualGraphView) lookupMembership(srcTerm, dstTerm ast.BaseTerm, cb func(ast.Atom) error) error {
	v.counters.Membership++
	if !v.graph.hasAnyEdge() {
		return nil
	}
	srcID, okSrc := v.graph.lookup(srcTerm)
	if !okSrc || v.graph.outDegree(srcID) == 0 {
		return nil
	}
	dstID, okDst := v.graph.lookup(dstTerm)
	if !okDst || v.graph.inDegree(dstID) == 0 {
		return nil
	}
	return v.checkMembership(srcID, dstID, cb)
}

func (v *virtualGraphView) checkMembership(srcID, dstID uint32, cb func(ast.Atom) error) error {
	if _, ok := v.forwardComplete[srcID]; ok {
		v.counters.CacheHits++
		if v.hasPair(srcID, dstID) {
			return cb(v.makeAtom(srcID, dstID))
		}
		return nil
	}
	if _, ok := v.reverseComplete[dstID]; ok {
		v.counters.CacheHits++
		if v.hasPair(srcID, dstID) {
			return cb(v.makeAtom(srcID, dstID))
		}
		return nil
	}
	if v.hasPair(srcID, dstID) {
		v.counters.CacheHits++
		return cb(v.makeAtom(srcID, dstID))
	}

	direct, probes := v.graph.hasDirectEdge(srcID, dstID)
	v.counters.EdgesInspected += int64(probes)
	if direct {
		if err := v.recordPair(srcID, dstID); err != nil {
			return v.fail(err)
		}
		return cb(v.makeAtom(srcID, dstID))
	}

	var useReverse bool
	if v.proofMode {
		useReverse = v.orientation == virtualRightRecursive
	} else {
		outDeg := v.graph.outDegree(srcID)
		inDeg := v.graph.inDegree(dstID)
		useReverse = inDeg < outDeg || (inDeg == outDeg && v.orientation == virtualRightRecursive)
	}
	rootID := srcID
	if useReverse {
		rootID = dstID
	}
	if _, internalErr := v.traverse(rootID, useReverse, false, nil); internalErr != nil {
		return v.fail(internalErr)
	}
	if v.hasPair(srcID, dstID) {
		return cb(v.makeAtom(srcID, dstID))
	}
	return nil
}

func (v *virtualGraphView) lookupForward(srcTerm ast.BaseTerm, cb func(ast.Atom) error) error {
	v.counters.Forward++
	if !v.graph.hasAnyEdge() {
		return nil
	}
	srcID, ok := v.graph.lookup(srcTerm)
	if !ok || v.graph.outDegree(srcID) == 0 {
		return nil
	}
	return v.scanFrom(srcID, false, cb)
}

func (v *virtualGraphView) lookupReverse(dstTerm ast.BaseTerm, cb func(ast.Atom) error) error {
	v.counters.Reverse++
	if !v.graph.hasAnyEdge() {
		return nil
	}
	dstID, ok := v.graph.lookup(dstTerm)
	if !ok || v.graph.inDegree(dstID) == 0 {
		return nil
	}
	return v.scanFrom(dstID, true, cb)
}

func (v *virtualGraphView) lookupUnbound(sameVar bool, cb func(ast.Atom) error) error {
	v.counters.Unbound++
	if !v.graph.hasAnyEdge() {
		return nil
	}
	if v.proofMode {
		return v.lookupUnboundProof(sameVar, cb)
	}
	for _, srcID := range v.graph.sources {
		if err := checkContextDone(v.ctx, v.done); err != nil {
			return v.fail(err)
		}
		if sameVar {
			if v.graph.inDegree(srcID) == 0 {
				continue
			}
			if err := v.checkMembership(srcID, srcID, cb); err != nil {
				return err
			}
			continue
		}
		if err := v.scanFrom(srcID, false, cb); err != nil {
			return err
		}
	}
	return nil
}

func (v *virtualGraphView) ensureProofSources() []uint32 {
	if v.proofSources != nil {
		return v.proofSources
	}
	sorted := slices.Clone(v.graph.sources)
	slices.SortFunc(sorted, func(a, b uint32) int {
		ka := v.graph.terms[a].String() + ","
		kb := v.graph.terms[b].String() + ","
		if c := strings.Compare(ka, kb); c != 0 {
			return c
		}
		return compareBaseTerms(v.graph.terms[a], v.graph.terms[b])
	})
	v.proofSources = sorted
	return sorted
}

func (v *virtualGraphView) lookupUnboundProof(sameVar bool, cb func(ast.Atom) error) error {
	sorted := v.ensureProofSources()
	for start := 0; start < len(sorted); {
		if err := checkContextDone(v.ctx, v.done); err != nil {
			return v.fail(err)
		}
		prefix := v.graph.terms[sorted[start]].String() + ","
		end := start + 1
		for end < len(sorted) && strings.HasPrefix(v.graph.terms[sorted[end]].String()+",", prefix) {
			end++
		}
		if end == start+1 {
			srcID := sorted[start]
			if sameVar {
				if v.graph.inDegree(srcID) > 0 {
					if err := v.checkMembership(srcID, srcID, cb); err != nil {
						return err
					}
				}
			} else {
				if err := v.scanFrom(srcID, false, cb); err != nil {
					return err
				}
			}
		} else {
			if err := v.streamUnboundProofGroup(sorted[start:end], sameVar, cb); err != nil {
				return err
			}
		}
		start = end
	}
	return nil
}

func (v *virtualGraphView) streamUnboundProofGroup(group []uint32, sameVar bool, cb func(ast.Atom) error) error {
	var buf []ast.Atom
	reserved := 0
	defer func() {
		v.proofBudget.releaseBuffered(reserved)
	}()
	collect := func(atom ast.Atom) error {
		if err := checkContextDone(v.ctx, v.done); err != nil {
			return v.fail(err)
		}
		if err := v.proofBudget.tryReserveBuffered(1); err != nil {
			return v.fail(err)
		}
		reserved++
		buf = append(buf, atom)
		return nil
	}
	for _, srcID := range group {
		if err := checkContextDone(v.ctx, v.done); err != nil {
			return v.fail(err)
		}
		if sameVar {
			if v.graph.inDegree(srcID) == 0 {
				continue
			}
			if err := v.checkMembership(srcID, srcID, collect); err != nil {
				return err
			}
			continue
		}
		if err := v.scanFrom(srcID, false, collect); err != nil {
			return err
		}
	}
	slices.SortFunc(buf, compareExplanationAtoms)
	for _, atom := range buf {
		if err := checkContextDone(v.ctx, v.done); err != nil {
			return v.fail(err)
		}
		if err := cb(atom); err != nil {
			return err
		}
	}
	return nil
}

func (v *virtualGraphView) scanFrom(rootID uint32, reverse bool, cb func(ast.Atom) error) error {
	cache := v.forwardComplete
	if reverse {
		cache = v.reverseComplete
	}
	if cached, ok := cache[rootID]; ok {
		v.counters.CacheHits++
		return v.streamCached(rootID, reverse, cached, cb)
	}
	if v.proofMode {
		if _, internalErr := v.traverse(rootID, reverse, false, nil); internalErr != nil {
			return v.fail(internalErr)
		}
		if reverse {
			return v.streamCached(rootID, true, v.reverseComplete[rootID], cb)
		}
		return v.streamCached(rootID, false, v.forwardComplete[rootID], cb)
	}
	cbErr, internalErr := v.traverse(rootID, reverse, true, cb)
	if internalErr != nil {
		return v.fail(internalErr)
	}
	return cbErr
}

func (v *virtualGraphView) streamCached(rootID uint32, reverse bool, cached []uint32, cb func(ast.Atom) error) error {
	for _, otherID := range cached {
		if err := checkContextDone(v.ctx, v.done); err != nil {
			return v.fail(err)
		}
		srcID, dstID := rootID, otherID
		if reverse {
			srcID, dstID = otherID, rootID
		}
		if err := cb(v.makeAtom(srcID, dstID)); err != nil {
			return err
		}
	}
	return nil
}

func (v *virtualGraphView) acquireBitset() []uint64 {
	if n := len(v.bitsetPool); n > 0 {
		bs := v.bitsetPool[n-1]
		v.bitsetPool = v.bitsetPool[:n-1]
		return bs
	}
	return make([]uint64, (len(v.graph.terms)+63)/64)
}

func (v *virtualGraphView) traverse(rootID uint32, reverse bool, emit bool, cb func(ast.Atom) error) (cbErr error, internalErr error) {
	v.counters.Traversals++
	visited := v.acquireBitset()
	var found []uint32
	defer func() {
		for _, id := range found {
			visited[id>>6] &^= uint64(1) << (id & 63)
		}
		v.bitsetPool = append(v.bitsetPool, visited)
	}()

	queue := []uint32{rootID}
	for head := 0; head < len(queue); head++ {
		if err := checkContextDone(v.ctx, v.done); err != nil {
			return nil, err
		}
		curr := queue[head]
		neighbors := v.graph.fwdNeighbors(curr)
		if reverse {
			neighbors = v.graph.revNeighbors(curr)
		}
		for i, next := range neighbors {
			if i&4095 == 0 {
				if err := checkContextDone(v.ctx, v.done); err != nil {
					return nil, err
				}
			}
			v.counters.EdgesInspected++
			word := next >> 6
			mask := uint64(1) << (next & 63)
			if visited[word]&mask != 0 {
				continue
			}
			visited[word] |= mask
			found = append(found, next)
			srcID, dstID := rootID, next
			if reverse {
				srcID, dstID = next, rootID
			}
			if err := v.recordPair(srcID, dstID); err != nil {
				return nil, err
			}
			if next != rootID {
				queue = append(queue, next)
			}
			if emit {
				if err := cb(v.makeAtom(srcID, dstID)); err != nil {
					return err, nil
				}
			}
		}
	}

	if v.proofMode && len(found) > 1 {
		slices.SortFunc(found, func(a, b uint32) int {
			if reverse {
				return compareExplanationAtoms(v.makeAtom(a, rootID), v.makeAtom(b, rootID))
			}
			return compareExplanationAtoms(v.makeAtom(rootID, a), v.makeAtom(rootID, b))
		})
	}

	cache := &v.forwardComplete
	if reverse {
		cache = &v.reverseComplete
	}
	if *cache == nil {
		*cache = make(map[uint32][]uint32)
	}
	if _, already := (*cache)[rootID]; !already {
		(*cache)[rootID] = found
	}
	return nil, nil
}

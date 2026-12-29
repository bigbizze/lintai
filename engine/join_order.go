package engine

import (
	"math"
	"slices"

	mangleanalysis "codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/builtin"
)

type joinPlan struct {
	info            *mangleanalysis.ProgramInfo
	changed         bool
	reorderedStrata map[int]bool
}

// planJoinOrder builds a per-analysis execution copy of info with reordered
// nonrecursive clauses based on current EDB row counts, variable connectivity,
// and optional virtual closure symbols. The input info is never mutated.
func planJoinOrder(info *mangleanalysis.ProgramInfo, predToStratum map[ast.PredicateSym]int, knownCounts map[ast.PredicateSym]int, virtualPreds map[ast.PredicateSym]struct{}) joinPlan {
	if info == nil || len(info.Rules) == 0 {
		return joinPlan{info: info}
	}
	plannedRules := make([]ast.Clause, len(info.Rules))
	changed := false
	var reorderedStrata map[int]bool

	for i, clause := range info.Rules {
		rewritten, clauseChanged := reorderClause(clause, info, predToStratum, knownCounts, virtualPreds)
		plannedRules[i] = rewritten
		if clauseChanged {
			changed = true
			if stratum, ok := predToStratum[clause.Head.Predicate]; ok {
				if reorderedStrata == nil {
					reorderedStrata = make(map[int]bool)
				}
				reorderedStrata[stratum] = true
			}
		}
	}
	if !changed {
		return joinPlan{info: info}
	}
	copied := *info
	copied.Rules = plannedRules
	return joinPlan{
		info:            &copied,
		changed:         true,
		reorderedStrata: reorderedStrata,
	}
}

// collectKnownEDBCounts returns exact row counts for all non-external EDB
// predicates visible to an evaluation, combining routed read-only store counts
// with inline initial facts.
func collectKnownEDBCounts(info *mangleanalysis.ProgramInfo, reads routedReadSet) map[ast.PredicateSym]int {
	counts := make(map[ast.PredicateSym]int, len(info.EdbPredicates))
	for pred := range info.EdbPredicates {
		if isExternalPredicate(info, pred) {
			continue
		}
		rel, ok := reads.readOnly[pred]
		if ok && rel.store == nil {
			continue
		}
		counts[pred] = rel.rows
	}
	for _, fact := range info.InitialFacts {
		if _, ok := counts[fact.Predicate]; ok {
			counts[fact.Predicate]++
		}
	}
	return counts
}

func isExternalPredicate(info *mangleanalysis.ProgramInfo, pred ast.PredicateSym) bool {
	decl := info.Decls[pred]
	return decl != nil && decl.IsExternal()
}

type premiseKind int

const (
	premiseBarrier premiseKind = iota
	premisePositive
	premiseFilter
)

func classifyPremise(term ast.Term, info *mangleanalysis.ProgramInfo) premiseKind {
	switch p := term.(type) {
	case ast.Atom:
		if isOrdinaryRelationalAtom(p, info) {
			return premisePositive
		}
		return premiseBarrier
	case ast.NegAtom:
		if isOrdinaryRelationalAtom(p.Atom, info) {
			return premiseFilter
		}
		return premiseBarrier
	case ast.Ineq:
		if isPlainBaseTerm(p.Left) && isPlainBaseTerm(p.Right) {
			return premiseFilter
		}
		return premiseBarrier
	default:
		return premiseBarrier
	}
}

func isOrdinaryRelationalAtom(atom ast.Atom, info *mangleanalysis.ProgramInfo) bool {
	if atom.Predicate.IsBuiltin() {
		return false
	}
	if info != nil {
		if decl := info.Decls[atom.Predicate]; decl != nil {
			if decl.IsExternal() || decl.DeferredPredicate() || decl.IsTemporal() || len(decl.Modes()) > 0 {
				return false
			}
		}
	}
	for _, arg := range atom.Args {
		if !isPlainBaseTerm(arg) {
			return false
		}
	}
	return true
}

func isPlainBaseTerm(term ast.BaseTerm) bool {
	switch term.(type) {
	case ast.Constant, ast.Variable:
		return true
	default:
		return false
	}
}

func isRecursiveClause(clause ast.Clause, predToStratum map[ast.PredicateSym]int) bool {
	headStratum, ok := predToStratum[clause.Head.Predicate]
	if !ok {
		return true
	}
	for _, premise := range clause.Premises {
		if atom, isAtom := premise.(ast.Atom); isAtom {
			if s, exists := predToStratum[atom.Predicate]; exists && s == headStratum {
				return true
			}
		}
	}
	return false
}

func reorderClause(clause ast.Clause, info *mangleanalysis.ProgramInfo, predToStratum map[ast.PredicateSym]int, knownCounts map[ast.PredicateSym]int, virtualPreds map[ast.PredicateSym]struct{}) (ast.Clause, bool) {
	if len(clause.Premises) <= 1 {
		return clause, false
	}
	if clause.HeadTime != nil || clause.Transform != nil {
		return clause, false
	}
	if decl := info.Decls[clause.Head.Predicate]; decl != nil {
		if decl.DeferredPredicate() || decl.IsTemporal() || len(decl.Modes()) > 0 {
			return clause, false
		}
	}
	if isRecursiveClause(clause, predToStratum) {
		return clause, false
	}

	out := make([]ast.Term, 0, len(clause.Premises))
	bound := make(map[ast.Variable]struct{})
	segStart := 0

	for i := 0; i <= len(clause.Premises); i++ {
		atEnd := i == len(clause.Premises)
		if !atEnd && classifyPremise(clause.Premises[i], info) != premiseBarrier {
			continue
		}
		if i > segStart {
			seg := clause.Premises[segStart:i]
			reorderedSeg, ok := reorderSegment(seg, bound, knownCounts, virtualPreds)
			if !ok {
				return clause, false
			}
			out = append(out, reorderedSeg...)
			for _, p := range reorderedSeg {
				if atom, isAtom := p.(ast.Atom); isAtom {
					addAtomBoundVars(atom, bound)
				}
			}
		}
		if atEnd {
			break
		}
		barrier := clause.Premises[i]
		out = append(out, barrier)
		if !advanceBoundThroughBarrier(barrier, info, bound) {
			out = append(out, clause.Premises[i+1:]...)
			break
		}
		segStart = i + 1
	}

	if premisesEqual(clause.Premises, out) {
		return clause, false
	}
	rewritten := clause
	rewritten.Premises = out
	return rewritten, true
}

func premisesEqual(a, b []ast.Term) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].Equals(b[i]) {
			return false
		}
	}
	return true
}

func addAtomBoundVars(atom ast.Atom, bound map[ast.Variable]struct{}) {
	for _, arg := range atom.Args {
		if v, ok := arg.(ast.Variable); ok && v.Symbol != "_" {
			bound[v] = struct{}{}
		}
	}
}

func advanceBoundThroughBarrier(barrier ast.Term, info *mangleanalysis.ProgramInfo, bound map[ast.Variable]struct{}) bool {
	switch p := barrier.(type) {
	case ast.Eq:
		lVar, lIsVar := nonWildcardVar(p.Left)
		rVar, rIsVar := nonWildcardVar(p.Right)
		_, lIsConst := p.Left.(ast.Constant)
		_, rIsConst := p.Right.(ast.Constant)
		_, lIsApply := p.Left.(ast.ApplyFn)
		_, rIsApply := p.Right.(ast.ApplyFn)
		switch {
		case lIsVar && (rIsConst || rIsApply):
			bound[lVar] = struct{}{}
		case rIsVar && (lIsConst || lIsApply):
			bound[rVar] = struct{}{}
		case lIsVar && rIsVar:
			_, lBound := bound[lVar]
			_, rBound := bound[rVar]
			if !lBound && !rBound {
				// Aliasing two unbound variables creates a union-find equivalence
				// class whose binding order depends on later premises.
				return false
			}
			bound[lVar] = struct{}{}
			bound[rVar] = struct{}{}
		}
		return true
	case ast.Atom:
		if p.Predicate.IsBuiltin() {
			mode, ok := builtin.Predicates[p.Predicate]
			return ok && isInputOnlyMode(mode)
		}
		if info != nil {
			if decl := info.Decls[p.Predicate]; decl != nil {
				if decl.DeferredPredicate() || decl.IsTemporal() {
					return false
				}
				if modes := decl.Modes(); len(modes) > 0 {
					for _, m := range modes {
						if !isInputOnlyMode(m) {
							return false
						}
					}
					return true
				}
			}
		}
		addAtomBoundVars(p, bound)
		return true
	case ast.NegAtom, ast.Ineq:
		return true
	default:
		return false
	}
}

func nonWildcardVar(term ast.BaseTerm) (ast.Variable, bool) {
	v, ok := term.(ast.Variable)
	return v, ok && v.Symbol != "_"
}

func isInputOnlyMode(mode ast.Mode) bool {
	for _, argMode := range mode {
		if argMode != ast.ArgModeInput {
			return false
		}
	}
	return true
}

type posCandidate struct {
	atom      ast.Atom
	origIdx   int
	posIdx    int
	hasCount  bool
	count     int
	isVirtual bool
}

type filterItem struct {
	term    ast.Term
	reqVars []ast.Variable
}

func reorderSegment(segment []ast.Term, initialBound map[ast.Variable]struct{}, knownCounts map[ast.PredicateSym]int, virtualPreds map[ast.PredicateSym]struct{}) ([]ast.Term, bool) {
	var positives []posCandidate
	var filters []filterItem

	for idx, term := range segment {
		switch p := term.(type) {
		case ast.Atom:
			_, isVirtual := virtualPreds[p.Predicate]
			count, hasCount := knownCounts[p.Predicate]
			positives = append(positives, posCandidate{
				atom:      p,
				origIdx:   idx,
				posIdx:    len(positives),
				hasCount:  hasCount,
				count:     count,
				isVirtual: isVirtual,
			})
		case ast.NegAtom:
			filters = append(filters, filterItem{
				term:    p,
				reqVars: termNonWildcardVars(p.Atom),
			})
		case ast.Ineq:
			filters = append(filters, filterItem{
				term:    p,
				reqVars: termNonWildcardVars(p),
			})
		}
	}

	if len(positives) == 0 {
		return segment, true
	}

	orderedPos := orderPositives(positives, initialBound)

	out := make([]ast.Term, 0, len(segment))
	bound := make(map[ast.Variable]struct{}, len(initialBound)+len(positives)*2)
	for v := range initialBound {
		bound[v] = struct{}{}
	}
	placed := make([]bool, len(filters))
	emitReady := func() {
		for i, f := range filters {
			if placed[i] {
				continue
			}
			if allVarsBound(f.reqVars, bound) {
				out = append(out, f.term)
				placed[i] = true
			}
		}
	}

	emitReady()
	for _, pos := range orderedPos {
		out = append(out, pos.atom)
		addAtomBoundVars(pos.atom, bound)
		emitReady()
	}
	for _, ok := range placed {
		if !ok {
			return nil, false
		}
	}
	return out, true
}

func termNonWildcardVars(term ast.Term) []ast.Variable {
	raw := make(map[ast.Variable]bool)
	ast.AddVars(term, raw)
	delete(raw, ast.Variable{Symbol: "_"})
	vars := make([]ast.Variable, 0, len(raw))
	for v := range raw {
		vars = append(vars, v)
	}
	return vars
}

func allVarsBound(vars []ast.Variable, bound map[ast.Variable]struct{}) bool {
	for _, v := range vars {
		if _, ok := bound[v]; !ok {
			return false
		}
	}
	return true
}

const startOverrideRatio = 10

func orderPositives(positives []posCandidate, initialBound map[ast.Variable]struct{}) []posCandidate {
	if len(positives) <= 1 {
		return positives
	}
	ordered := runGreedyOrder(positives, initialBound, -1)
	if len(initialBound) == 0 && !positives[0].hasCount && len(positives[0].atom.Args) > 0 && ordered[0].posIdx == 0 {
		// positives[0] has an unknown (derived) row count. Retain it as the start
		// unless starting there joins through a larger known EDB before reaching
		// a known EDB with at most one tenth its estimated cost (for example,
		// reach -> site -> ambient_use).
		maxEDBCost := int64(-1)
		var bestOverride stepMetrics
		hasOverride := false
		for _, c := range ordered {
			if !c.hasCount {
				continue
			}
			m := measureStep(c.posIdx, c, nil)
			if maxEDBCost >= 0 && m.estCost*startOverrideRatio <= maxEDBCost {
				if !hasOverride || compareStepMetrics(m, bestOverride) < 0 {
					bestOverride = m
					hasOverride = true
				}
			}
			if m.estCost > maxEDBCost {
				maxEDBCost = m.estCost
			}
		}
		if hasOverride {
			return runGreedyOrder(positives, nil, bestOverride.idx)
		}
	}
	return ordered
}

func runGreedyOrder(positives []posCandidate, initialBound map[ast.Variable]struct{}, forcedFirst int) []posCandidate {
	n := len(positives)
	used := make([]bool, n)
	ordered := make([]posCandidate, 0, n)
	bound := make(map[ast.Variable]struct{}, len(initialBound)+n*2)
	for v := range initialBound {
		bound[v] = struct{}{}
	}

	if forcedFirst >= 0 && forcedFirst < n {
		used[forcedFirst] = true
		ordered = append(ordered, positives[forcedFirst])
		addAtomBoundVars(positives[forcedFirst].atom, bound)
	}

	nextLookup := -1
	for len(ordered) < n {
		var next int
		next, nextLookup = pickNextCandidate(positives, used, bound, nextLookup)
		used[next] = true
		ordered = append(ordered, positives[next])
		addAtomBoundVars(positives[next].atom, bound)
	}
	return ordered
}

type stepMetrics struct {
	idx             int
	origIdx         int
	tier            int
	isVirtual       bool
	hasCount        bool
	estCost         int64
	boundArgCount   int
	unboundPosCount int
	firstBoundIsVar bool
}

// pickNextCandidate returns the next atom to join. After a far-end binder, it also
// returns the graph lookup that must run before any other lookup. The caller
// passes that index back as nextLookup until the lookup is placed. It is -1 when
// no lookup is reserved.
func pickNextCandidate(positives []posCandidate, used []bool, bound map[ast.Variable]struct{}, nextLookup int) (int, int) {
	mustWait := func(i int) bool {
		return nextLookup >= 0 && i != nextLookup && positives[i].isVirtual
	}
	metrics := make([]stepMetrics, len(positives))
	minTier := math.MaxInt
	firstUnusedIdx := -1
	hasVirtual := slices.ContainsFunc(positives, func(c posCandidate) bool { return c.isVirtual })
	for i, c := range positives {
		if used[i] || mustWait(i) {
			continue
		}
		if firstUnusedIdx < 0 {
			firstUnusedIdx = i
		}
		m := measureStep(i, c, bound)
		// A constant-only check runs at most once when it comes first, so it must
		// not wait behind a graph search or an unrelated scan.
		if hasVirtual && m.tier == 3 && m.unboundPosCount == 0 {
			m.tier = 1
		}
		metrics[i] = m
		if m.tier < minTier {
			minTier = m.tier
		}
	}

	var compMask []bool
	restrictToComp := false
	if minTier == 3 && firstUnusedIdx >= 0 && metrics[firstUnusedIdx].tier == 4 {
		compMask = unusedConnectedComponent(positives, used, firstUnusedIdx)
		for i, inComp := range compMask {
			if inComp && !used[i] && metrics[i].tier == 3 {
				restrictToComp = true
				break
			}
		}
	}

	hasBest := false
	var best stepMetrics
	for i := range positives {
		if used[i] || mustWait(i) || metrics[i].tier != minTier {
			continue
		}
		if restrictToComp && !compMask[i] {
			continue
		}
		m := metrics[i]
		if !hasBest {
			best = m
			hasBest = true
			continue
		}
		if shouldReplaceBestVirtual(m, best, minTier, restrictToComp) {
			best = m
		}
	}
	if binder, found := farEndBinder(positives, used, metrics, bound, best); found {
		return binder, best.idx
	}
	if best.idx == nextLookup {
		nextLookup = -1
	}
	return best.idx, nextLookup
}

// maxFarEndBinderRows bounds the rows that one binder multiplies and the number of
// extra graph searches. It does not bound their size: each search can visit every
// vertex that reaches the far endpoint, or that it reaches.
const maxFarEndBinderRows = 10

// farEndBinder looks for an atom to place before the first graph lookup. In
// root(A), reach(A,B), reach(B,C), sink(C) the second lookup starts one search
// per B. With sink(C) first, it is a membership check that needs one search per
// C. The atom must have a small known count, because it multiplies the rows that
// reach the lookups.
func farEndBinder(positives []posCandidate, used []bool, metrics []stepMetrics, bound map[ast.Variable]struct{}, first stepMetrics) (int, bool) {
	if !first.isVirtual || first.boundArgCount != 1 || first.unboundPosCount != 1 {
		return 0, false
	}
	middle := make(map[ast.Variable]struct{}, 1)
	for _, arg := range positives[first.idx].atom.Args {
		if variable, ok := nonWildcardVar(arg); ok && !isEndpointBound(variable, bound) {
			middle[variable] = struct{}{}
		}
	}
	farEnds := make(map[ast.Variable]struct{})
	for i, c := range positives {
		if !c.isVirtual {
			continue
		}
		if used[i] {
			return 0, false
		}
		if i != first.idx && atomSharesAnyVar(c.atom, middle) {
			addAtomBoundVars(c.atom, farEnds)
		}
	}
	for variable := range middle {
		delete(farEnds, variable)
	}

	var binder stepMetrics
	found := false
	for i, c := range positives {
		if used[i] || c.isVirtual || metrics[i].tier != 3 || !atomSharesAnyVar(c.atom, farEnds) || atomSharesAnyVar(c.atom, middle) {
			continue
		}
		m := metrics[i]
		if !m.hasCount || m.estCost > maxFarEndBinderRows*rowCostScale {
			continue
		}
		if !found || compareStepMetrics(m, binder) < 0 {
			binder = m
			found = true
		}
	}
	return binder.idx, found
}

func shouldReplaceBestVirtual(m, best stepMetrics, tier int, restrictToComp bool) bool {
	if tier == 1 || tier == 2 || (tier == 3 && restrictToComp) {
		if m.isVirtual != best.isVirtual {
			return !m.isVirtual
		}
	}
	return (m.hasCount == best.hasCount || tier == 1) && (tier != 3 || best.hasCount) && compareStepMetrics(m, best) < 0
}

func unusedConnectedComponent(positives []posCandidate, used []bool, startIdx int) []bool {
	inComp := make([]bool, len(positives))
	inComp[startIdx] = true
	compVars := make(map[ast.Variable]struct{}, len(positives[startIdx].atom.Args))
	addAtomBoundVars(positives[startIdx].atom, compVars)

	for changed := true; changed; {
		changed = false
		for i, c := range positives {
			if used[i] || inComp[i] {
				continue
			}
			if !atomSharesAnyVar(c.atom, compVars) {
				continue
			}
			inComp[i] = true
			addAtomBoundVars(c.atom, compVars)
			changed = true
		}
	}
	return inComp
}

func atomSharesAnyVar(atom ast.Atom, vars map[ast.Variable]struct{}) bool {
	for _, arg := range atom.Args {
		if v, ok := nonWildcardVar(arg); ok {
			if _, exists := vars[v]; exists {
				return true
			}
		}
	}
	return false
}

func measureStep(idx int, c posCandidate, bound map[ast.Variable]struct{}) stepMetrics {
	arity := len(c.atom.Args)
	boundVarArgs := 0
	constArgs := 0
	firstBoundPos := -1
	firstBoundIsVar := false

	for pos, arg := range c.atom.Args {
		switch typed := arg.(type) {
		case ast.Constant:
			constArgs++
			if firstBoundPos < 0 {
				firstBoundPos = pos
				firstBoundIsVar = false
			}
		case ast.Variable:
			if typed.Symbol != "_" {
				if _, ok := bound[typed]; ok {
					boundVarArgs++
					if firstBoundPos < 0 {
						firstBoundPos = pos
						firstBoundIsVar = true
					}
				}
			}
		}
	}

	boundArgs := constArgs + boundVarArgs
	unboundPos := arity - boundArgs
	connected := boundVarArgs > 0

	// MultiIndexedArrayInMemoryStore.GetFacts probes the hash index on the first
	// bound position when boundArgs > 0 (or constants map when arity == 0).
	tier := 3
	switch {
	case c.isVirtual && (boundArgs == 0 || arity != 2):
		tier = 4
	case c.hasCount && c.count == 0:
		tier = 0
	case (connected || arity == 0) && unboundPos == 0:
		tier = 1
	case connected:
		tier = 2
	}

	var estCost int64
	if c.hasCount {
		estCost = estimateScaledCost(c.count, boundArgs)
	}

	return stepMetrics{
		idx:             idx,
		origIdx:         c.origIdx,
		tier:            tier,
		isVirtual:       c.isVirtual,
		hasCount:        c.hasCount,
		estCost:         estCost,
		boundArgCount:   boundArgs,
		unboundPosCount: unboundPos,
		firstBoundIsVar: firstBoundIsVar,
	}
}

func compareStepMetrics(a, b stepMetrics) int {
	if a.tier == 1 && b.tier == 1 {
		if a.boundArgCount != b.boundArgCount {
			if a.boundArgCount > b.boundArgCount {
				return -1
			}
			return 1
		}
		if a.hasCount != b.hasCount {
			if a.hasCount {
				return -1
			}
			return 1
		}
	}
	if a.hasCount && b.hasCount && a.estCost != b.estCost {
		if a.estCost < b.estCost {
			return -1
		}
		return 1
	}
	if a.boundArgCount != b.boundArgCount {
		if a.boundArgCount > b.boundArgCount {
			return -1
		}
		return 1
	}
	if a.unboundPosCount != b.unboundPosCount {
		if a.unboundPosCount < b.unboundPosCount {
			return -1
		}
		return 1
	}
	if a.firstBoundIsVar != b.firstBoundIsVar {
		if a.firstBoundIsVar {
			return -1
		}
		return 1
	}
	if a.origIdx < b.origIdx {
		return -1
	}
	if a.origIdx > b.origIdx {
		return 1
	}
	return 0
}

const rowCostScale = 1000

// estimateScaledCost computes an integer selectivity score (scaled by rowCostScale)
// from a base relation's row count and number of bound argument positions.
func estimateScaledCost(count int, boundArgs int) int64 {
	if count <= 0 {
		return 0
	}
	score := int64(count) * rowCostScale
	for range boundArgs {
		score = (score + 9) / 10
		if score < 1 {
			score = 1
			break
		}
	}
	return score
}

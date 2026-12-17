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
// nonrecursive clauses based on current EDB row counts and variable
// connectivity. The input info is never mutated.
func planJoinOrder(info *mangleanalysis.ProgramInfo, predToStratum map[ast.PredicateSym]int, knownCounts map[ast.PredicateSym]int) joinPlan {
	if info == nil || len(info.Rules) == 0 {
		return joinPlan{info: info}
	}
	plannedRules := make([]ast.Clause, len(info.Rules))
	changed := false
	var reorderedStrata map[int]bool

	for i, clause := range info.Rules {
		rewritten, clauseChanged := reorderClause(clause, info, predToStratum, knownCounts)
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
// predicates visible to this rule evaluation, using precomputed base counts
// without mutating any retained plan state.
func collectKnownEDBCounts(plan *rulePlan, baseCounts map[ast.PredicateSym]int) map[ast.PredicateSym]int {
	counts := make(map[ast.PredicateSym]int, len(plan.info.EdbPredicates))
	for pred, count := range baseCounts {
		if _, isIDB := plan.info.IdbPredicates[pred]; isIDB {
			continue
		}
		if isExternalPredicate(plan.info, pred) {
			continue
		}
		counts[pred] = count
	}
	if plan.ruleFacts != nil {
		for _, pred := range plan.ruleFacts.ListPredicates() {
			if _, isIDB := plan.info.IdbPredicates[pred]; isIDB {
				continue
			}
			if isExternalPredicate(plan.info, pred) {
				continue
			}
			n := 0
			_ = plan.ruleFacts.GetFacts(ast.NewQuery(pred), func(ast.Atom) error {
				n++
				return nil
			})
			counts[pred] += n
		}
	}
	if len(plan.info.InitialFacts) > 0 {
		initFacts := make(map[ast.PredicateSym]map[string]struct{})
		for _, fact := range plan.info.InitialFacts {
			pred := fact.Predicate
			if _, isIDB := plan.info.IdbPredicates[pred]; isIDB {
				continue
			}
			if isExternalPredicate(plan.info, pred) {
				continue
			}
			if initFacts[pred] == nil {
				initFacts[pred] = make(map[string]struct{})
			}
			initFacts[pred][fact.String()] = struct{}{}
		}
		for pred, atoms := range initFacts {
			counts[pred] += len(atoms)
		}
	}
	for pred := range plan.info.EdbPredicates {
		if _, exists := counts[pred]; exists {
			continue
		}
		if isExternalPredicate(plan.info, pred) {
			continue
		}
		counts[pred] = 0
	}
	return counts
}

func isExternalPredicate(info *mangleanalysis.ProgramInfo, pred ast.PredicateSym) bool {
	if info == nil {
		return false
	}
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
			if decl.IsExternal() || decl.DeferredPredicate() || decl.IsTemporal() || decl.IsMaybeTemporal() || len(decl.Modes()) > 0 {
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
		switch p := premise.(type) {
		case ast.Atom:
			if s, exists := predToStratum[p.Predicate]; exists && s == headStratum {
				return true
			}
		case ast.NegAtom:
			if s, exists := predToStratum[p.Atom.Predicate]; exists && s == headStratum {
				return true
			}
		case ast.TemporalAtom:
			if s, exists := predToStratum[p.Atom.Predicate]; exists && s == headStratum {
				return true
			}
		case ast.TemporalLiteral:
			if atom, isAtom := p.Literal.(ast.Atom); isAtom {
				if s, exists := predToStratum[atom.Predicate]; exists && s == headStratum {
					return true
				}
			}
		}
	}
	return false
}

func reorderClause(clause ast.Clause, info *mangleanalysis.ProgramInfo, predToStratum map[ast.PredicateSym]int, knownCounts map[ast.PredicateSym]int) (ast.Clause, bool) {
	if len(clause.Premises) <= 1 {
		return clause, false
	}
	if clause.HeadTime != nil || clause.Transform != nil {
		return clause, false
	}
	if decl := info.Decls[clause.Head.Predicate]; decl != nil {
		if decl.DeferredPredicate() || decl.IsTemporal() || decl.IsMaybeTemporal() || len(decl.Modes()) > 0 {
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
			reorderedSeg, ok := reorderSegment(seg, bound, knownCounts)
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
			if !ok {
				return false
			}
			addModeBoundVars(p, mode, bound)
			return true
		}
		if info != nil {
			if decl := info.Decls[p.Predicate]; decl != nil && len(decl.Modes()) > 0 {
				addModeBoundVars(p, mergeDeclModes(decl.Modes()), bound)
				return true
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

func addModeBoundVars(atom ast.Atom, mode ast.Mode, bound map[ast.Variable]struct{}) {
	for i, argMode := range mode {
		if i >= len(atom.Args) {
			break
		}
		if argMode&(ast.ArgModeOutput|ast.ArgModeInputOutput) == 0 {
			continue
		}
		if v, ok := nonWildcardVar(atom.Args[i]); ok {
			bound[v] = struct{}{}
		}
	}
}

func mergeDeclModes(modes []ast.Mode) ast.Mode {
	if len(modes) == 0 {
		return nil
	}
	merged := slices.Clone(modes[0])
	for _, m := range modes[1:] {
		for i := range merged {
			if i < len(m) && merged[i] != m[i] {
				merged[i] = ast.ArgModeInputOutput
			}
		}
	}
	return merged
}

type posCandidate struct {
	atom       ast.Atom
	origIdx    int
	hasCount   bool
	count      int
	constCount int
	estStart   int64
}

type filterItem struct {
	term    ast.Term
	reqVars []ast.Variable
}

func reorderSegment(segment []ast.Term, initialBound map[ast.Variable]struct{}, knownCounts map[ast.PredicateSym]int) ([]ast.Term, bool) {
	var positives []posCandidate
	var filters []filterItem

	for idx, term := range segment {
		switch p := term.(type) {
		case ast.Atom:
			count, hasCount := knownCounts[p.Predicate]
			constCount := 0
			for _, arg := range p.Args {
				if _, ok := arg.(ast.Constant); ok {
					constCount++
				}
			}
			var estStart int64
			if hasCount {
				estStart = estimateScaledCost(count, constCount, hasRepeatedVars(p, nil))
			}
			positives = append(positives, posCandidate{
				atom:       p,
				origIdx:    idx,
				hasCount:   hasCount,
				count:      count,
				constCount: constCount,
				estStart:   estStart,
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

func orderPositives(positives []posCandidate, initialBound map[ast.Variable]struct{}) []posCandidate {
	if len(positives) <= 1 {
		return positives
	}
	startIdx := -1
	if len(initialBound) == 0 {
		startIdx = pickStartCandidate(positives)
	}
	return runGreedyOrder(positives, initialBound, startIdx)
}

func pickStartCandidate(positives []posCandidate) int {
	// Tier 0: provably empty EDB short-circuits immediately.
	for i, c := range positives {
		if c.hasCount && c.count == 0 {
			return i
		}
	}
	// Tier 1: nullary predicate checks at most one fact in O(1).
	for i, c := range positives {
		if len(c.atom.Args) == 0 {
			return i
		}
	}

	if positives[0].hasCount {
		return bestKnownStart(positives)
	}

	// positives[0] has an unknown (derived) row count. Retain it as the start
	// unless starting there forces joining through a larger known EDB before
	// reaching a strictly smaller known EDB (for example, reach -> site -> ambient_use).
	sim := runGreedyOrder(positives, nil, 0)
	maxEDBCost := int64(-1)
	bestOverride := -1
	for _, c := range sim {
		if !c.hasCount {
			continue
		}
		if maxEDBCost >= 0 && c.estStart < maxEDBCost {
			idx := findByOrigIdx(positives, c.origIdx)
			if bestOverride < 0 || compareStartKnown(positives[idx], positives[bestOverride]) < 0 {
				bestOverride = idx
			}
		}
		if c.estStart > maxEDBCost {
			maxEDBCost = c.estStart
		}
	}
	if bestOverride >= 0 {
		return bestOverride
	}
	return 0
}

func bestKnownStart(positives []posCandidate) int {
	best := -1
	for i, c := range positives {
		if !c.hasCount {
			continue
		}
		if best < 0 || compareStartKnown(c, positives[best]) < 0 {
			best = i
		}
	}
	if best < 0 {
		return 0
	}
	return best
}

func compareStartKnown(a, b posCandidate) int {
	if a.estStart != b.estStart {
		if a.estStart < b.estStart {
			return -1
		}
		return 1
	}
	if a.constCount != b.constCount {
		if a.constCount > b.constCount {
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

func findByOrigIdx(positives []posCandidate, origIdx int) int {
	for i, c := range positives {
		if c.origIdx == origIdx {
			return i
		}
	}
	return 0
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

	for len(ordered) < n {
		next := pickNextCandidate(positives, used, bound)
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
	hasCount        bool
	estCost         int64
	boundArgCount   int
	unboundPosCount int
	firstBoundIsVar bool
}

func pickNextCandidate(positives []posCandidate, used []bool, bound map[ast.Variable]struct{}) int {
	bestTier := math.MaxInt
	var tierCandidates []stepMetrics

	for i, c := range positives {
		if used[i] {
			continue
		}
		m := measureStep(i, c, bound)
		if m.tier < bestTier {
			bestTier = m.tier
			tierCandidates = tierCandidates[:0]
			tierCandidates = append(tierCandidates, m)
		} else if m.tier == bestTier {
			tierCandidates = append(tierCandidates, m)
		}
	}

	if len(tierCandidates) == 1 {
		return tierCandidates[0].idx
	}

	// tierCandidates is already in ascending origIdx order.
	// If the earliest candidate in this tier has a known count, unknown IDBs do
	// not override known EDBs; if the earliest candidate is unknown, known EDBs
	// do not override unknown IDBs (empty EDBs are already separated into tier 0).
	preferKnown := tierCandidates[0].hasCount

	best := tierCandidates[0]
	for _, m := range tierCandidates[1:] {
		if compareStepMetrics(m, best, preferKnown) < 0 {
			best = m
		}
	}
	return best.idx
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
	tier := 4
	switch {
	case c.hasCount && c.count == 0:
		tier = 0
	case (connected || arity == 0) && unboundPos == 0:
		tier = 1
	case connected:
		tier = 2
	case constArgs > 0:
		tier = 3
	default:
		tier = 4
	}

	var estCost int64
	if c.hasCount {
		estCost = estimateScaledCost(c.count, boundArgs, hasRepeatedVars(c.atom, bound))
	}

	return stepMetrics{
		idx:             idx,
		origIdx:         c.origIdx,
		tier:            tier,
		hasCount:        c.hasCount,
		estCost:         estCost,
		boundArgCount:   boundArgs,
		unboundPosCount: unboundPos,
		firstBoundIsVar: firstBoundIsVar,
	}
}

func compareStepMetrics(a, b stepMetrics, preferKnown bool) int {
	if a.hasCount != b.hasCount {
		if preferKnown {
			if a.hasCount {
				return -1
			}
			return 1
		}
		if !a.hasCount {
			return -1
		}
		return 1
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

// estimateScaledCost computes an integer selectivity score (scaled by 1000)
// from a base relation's row count, number of bound argument positions, and
// whether the atom constrains repeated unbound variables.
func estimateScaledCost(count int, boundArgs int, repeatedUnbound bool) int64 {
	if count <= 0 {
		return 0
	}
	const maxCount = 1_000_000_000_000
	c := int64(count)
	if c > maxCount {
		c = maxCount
	}
	score := c * 1000
	for range boundArgs {
		score = (score + 9) / 10
		if score < 1 {
			score = 1
			break
		}
	}
	if repeatedUnbound && score > 1 {
		score = (score + 1) / 2
	}
	return score
}

func hasRepeatedVars(atom ast.Atom, bound map[ast.Variable]struct{}) bool {
	var seen map[ast.Variable]struct{}
	for _, arg := range atom.Args {
		v, ok := nonWildcardVar(arg)
		if !ok {
			continue
		}
		if _, alreadyBound := bound[v]; alreadyBound {
			continue
		}
		if seen == nil {
			seen = make(map[ast.Variable]struct{}, len(atom.Args))
		}
		if _, dup := seen[v]; dup {
			return true
		}
		seen[v] = struct{}{}
	}
	return false
}

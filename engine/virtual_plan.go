package engine

import (
	"slices"
	"strings"

	mangleanalysis "codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/builtin"
	"codeberg.org/TauCeti/mangle-go/symbols"
)

type virtualClosureSpec struct {
	symbol ast.PredicateSym
	edges  []ast.PredicateSym
}

type virtualClosureDef struct {
	symbol      ast.PredicateSym
	unitID      string
	edges       []ast.PredicateSym
	orientation virtualClosureOrientation
}

var prototypeVirtualClosures = []virtualClosureSpec{
	{
		symbol: ast.PredicateSym{Symbol: "ts.calls_reach", Arity: 2},
		edges:  []ast.PredicateSym{{Symbol: "ts.calls", Arity: 2}},
	},
}

type virtualLookupKind uint8

const (
	virtualLookupUnbound virtualLookupKind = iota
	virtualLookupForward
	virtualLookupReverse
	virtualLookupMembership
)

func classifyVirtualLookup(atom ast.Atom, bound map[ast.Variable]struct{}) virtualLookupKind {
	if len(atom.Args) != 2 {
		return virtualLookupUnbound
	}
	srcBound := isEndpointBound(atom.Args[0], bound)
	dstBound := isEndpointBound(atom.Args[1], bound)
	switch {
	case srcBound && dstBound:
		return virtualLookupMembership
	case srcBound:
		return virtualLookupForward
	case dstBound:
		return virtualLookupReverse
	default:
		return virtualLookupUnbound
	}
}

func isVirtualLookupBound(atom ast.Atom, bound map[ast.Variable]struct{}) bool {
	return classifyVirtualLookup(atom, bound) != virtualLookupUnbound
}

func isEndpointBound(term ast.BaseTerm, bound map[ast.Variable]struct{}) bool {
	switch typed := term.(type) {
	case ast.Constant:
		return true
	case ast.Variable:
		if typed.Symbol == "_" {
			return false
		}
		_, ok := bound[typed]
		return ok
	default:
		return false
	}
}

// orderIndependentReducers lists every Mangle v0.7.0 reducer proven invariant
// under input row permutation for all accepted value types:
//   - fn:count returns len(rows).
//   - fn:sum/max/min, fn:duration:sum/max/min, fn:time:max/min reduce strictly
//     typed int64 values via modular addition or int64 min/max (commutative and
//     associative).
//
// Collection reducers (fn:collect, fn:collect_distinct, fn:collect_to_map,
// fn:pick_any), floating-point reducers (fn:float:sum, fn:float:max,
// fn:float:min, fn:avg), fn:count_distinct, and all unknown reducers are
// excluded.
var orderIndependentReducers = map[string]struct{}{
	symbols.Count.Symbol:       {},
	symbols.Sum.Symbol:         {},
	symbols.Max.Symbol:         {},
	symbols.Min.Symbol:         {},
	symbols.DurationSum.Symbol: {},
	symbols.DurationMax.Symbol: {},
	symbols.DurationMin.Symbol: {},
	symbols.TimeMax.Symbol:     {},
	symbols.TimeMin.Symbol:     {},
}

func recognizeVirtualClosures(graph *catalogGraph, specs []virtualClosureSpec) map[ast.PredicateSym]virtualClosureDef {
	if graph == nil || len(graph.units) == 0 || len(specs) == 0 {
		return nil
	}

	dependedOn := collectCatalogDependedUnits(graph)
	defs := make(map[ast.PredicateSym]virtualClosureDef)
	seenSpec := make(map[ast.PredicateSym]struct{}, len(specs))

	for _, spec := range specs {
		if _, dup := seenSpec[spec.symbol]; dup {
			continue
		}
		seenSpec[spec.symbol] = struct{}{}

		def, ok := recognizeOneVirtualClosure(graph, dependedOn, spec)
		if !ok {
			continue
		}
		defs[spec.symbol] = def
	}

	// Ensure no recognized closure uses another recognized virtual closure as an edge.
	for changed := true; changed; {
		changed = false
		for sym, def := range defs {
			for _, edge := range def.edges {
				if _, isVirtualEdge := defs[edge]; isVirtualEdge {
					delete(defs, sym)
					changed = true
					break
				}
			}
		}
	}

	if len(defs) == 0 {
		return nil
	}
	return defs
}

func collectCatalogDependedUnits(graph *catalogGraph) map[string]struct{} {
	dependedOn := make(map[string]struct{})
	for _, u := range graph.units {
		if u == nil {
			continue
		}
		for _, depID := range u.unitDeps {
			if depID != u.id {
				dependedOn[depID] = struct{}{}
			}
		}
		if u.info == nil {
			continue
		}
		for _, clause := range u.info.Rules {
			for _, premise := range clause.Premises {
				pred, ok := premisePredicate(premise)
				if !ok {
					continue
				}
				if target, exists := graph.predToUnit[pred]; exists && target != nil && target.id != u.id {
					dependedOn[target.id] = struct{}{}
				}
			}
		}
	}
	return dependedOn
}

func isPlainClosureDecl(decl *ast.Decl, extensional bool) bool {
	if !isPlainSharedDecl(decl, extensional) {
		return false
	}
	if decl.IsSynthetic() {
		return false
	}
	if _, reflects := decl.Reflects(); reflects {
		return false
	}
	return true
}

func isEligibleClosureSym(sym ast.PredicateSym) bool {
	return sym.Arity == 2 &&
		!sym.IsBuiltin() &&
		!sym.IsInternalPredicate() &&
		!strings.HasPrefix(sym.Symbol, "lintai.")
}

func recognizeOneVirtualClosure(
	graph *catalogGraph,
	dependedOn map[string]struct{},
	spec virtualClosureSpec,
) (virtualClosureDef, bool) {
	sym := spec.symbol
	if !isEligibleClosureSym(sym) || len(spec.edges) == 0 {
		return virtualClosureDef{}, false
	}

	edgeSet := make(map[ast.PredicateSym]struct{}, len(spec.edges))
	for _, edge := range spec.edges {
		if !isEligibleClosureSym(edge) || edge == sym {
			return virtualClosureDef{}, false
		}
		if _, dup := edgeSet[edge]; dup {
			return virtualClosureDef{}, false
		}
		edgeSet[edge] = struct{}{}
	}

	unit := graph.predToUnit[sym]
	if unit == nil || unit.info == nil {
		return virtualClosureDef{}, false
	}
	if _, hasDep := dependedOn[unit.id]; hasDep {
		return virtualClosureDef{}, false
	}
	if len(unit.preds) != 1 || unit.preds[0] != sym || len(unit.predSet) != 1 {
		return virtualClosureDef{}, false
	}
	if len(unit.strata) != 1 || len(unit.strata[0]) != 1 || !unit.recursive {
		return virtualClosureDef{}, false
	}
	if len(unit.info.InitialFacts) > 0 {
		return virtualClosureDef{}, false
	}
	if !isPlainClosureDecl(unit.info.Decls[sym], false) {
		return virtualClosureDef{}, false
	}
	if len(unit.info.EdbPredicates) != len(edgeSet) {
		return virtualClosureDef{}, false
	}

	for _, edge := range spec.edges {
		if _, isEDB := unit.info.EdbPredicates[edge]; !isEDB {
			return virtualClosureDef{}, false
		}
		_, isBase := unit.baseDeps[edge]
		edgeUnit, isUnit := graph.predToUnit[edge]
		if isBase == isUnit {
			return virtualClosureDef{}, false
		}
		if isBase {
			if !isPlainClosureDecl(unit.info.Decls[edge], true) {
				return virtualClosureDef{}, false
			}
		} else {
			if edgeUnit == nil || edgeUnit == unit || !slices.Contains(unit.unitDeps, edgeUnit.id) {
				return virtualClosureDef{}, false
			}
			if !isPlainClosureDecl(unit.info.Decls[edge], false) {
				return virtualClosureDef{}, false
			}
		}
	}

	if len(unit.info.Rules) != 2*len(spec.edges) {
		return virtualClosureDef{}, false
	}

	baseSeen := make(map[ast.PredicateSym]bool, len(spec.edges))
	recSeen := make(map[ast.PredicateSym]bool, len(spec.edges))
	hasDir := false
	var dir virtualClosureOrientation

	for _, clause := range unit.info.Rules {
		if clause.Head.Predicate != sym || clause.Transform != nil || clause.HeadTime != nil || len(clause.Head.Args) != 2 {
			return virtualClosureDef{}, false
		}
		h0, ok0 := nonWildcardVar(clause.Head.Args[0])
		h1, ok1 := nonWildcardVar(clause.Head.Args[1])
		if !ok0 || !ok1 || h0 == h1 {
			return virtualClosureDef{}, false
		}

		switch len(clause.Premises) {
		case 1:
			edgeAtom, ok := clause.Premises[0].(ast.Atom)
			if !ok || len(edgeAtom.Args) != 2 {
				return virtualClosureDef{}, false
			}
			if _, expected := edgeSet[edgeAtom.Predicate]; !expected {
				return virtualClosureDef{}, false
			}
			e0, okE0 := nonWildcardVar(edgeAtom.Args[0])
			e1, okE1 := nonWildcardVar(edgeAtom.Args[1])
			if !okE0 || !okE1 || e0 != h0 || e1 != h1 {
				return virtualClosureDef{}, false
			}
			if baseSeen[edgeAtom.Predicate] {
				return virtualClosureDef{}, false
			}
			baseSeen[edgeAtom.Predicate] = true

		case 2:
			p0, okP0 := clause.Premises[0].(ast.Atom)
			p1, okP1 := clause.Premises[1].(ast.Atom)
			if !okP0 || !okP1 || len(p0.Args) != 2 || len(p1.Args) != 2 {
				return virtualClosureDef{}, false
			}
			var recAtom, edgeAtom ast.Atom
			switch {
			case p0.Predicate == sym && hasPredicate(edgeSet, p1.Predicate):
				recAtom, edgeAtom = p0, p1
			case p1.Predicate == sym && hasPredicate(edgeSet, p0.Predicate):
				recAtom, edgeAtom = p1, p0
			default:
				return virtualClosureDef{}, false
			}

			r0, okR0 := nonWildcardVar(recAtom.Args[0])
			r1, okR1 := nonWildcardVar(recAtom.Args[1])
			e0, okE0 := nonWildcardVar(edgeAtom.Args[0])
			e1, okE1 := nonWildcardVar(edgeAtom.Args[1])
			if !okR0 || !okR1 || !okE0 || !okE1 {
				return virtualClosureDef{}, false
			}

			var clauseDir virtualClosureOrientation
			switch {
			case e0 == h0 && e1 == r0 && r1 == h1 && e1 != h0 && e1 != h1:
				clauseDir = virtualRightRecursive
			case r0 == h0 && r1 == e0 && e1 == h1 && r1 != h0 && r1 != h1:
				clauseDir = virtualLeftRecursive
			default:
				return virtualClosureDef{}, false
			}
			if !hasDir {
				dir = clauseDir
				hasDir = true
			} else if dir != clauseDir {
				return virtualClosureDef{}, false
			}
			if recSeen[edgeAtom.Predicate] {
				return virtualClosureDef{}, false
			}
			recSeen[edgeAtom.Predicate] = true

		default:
			return virtualClosureDef{}, false
		}
	}

	if !hasDir || len(baseSeen) != len(edgeSet) || len(recSeen) != len(edgeSet) {
		return virtualClosureDef{}, false
	}

	return virtualClosureDef{
		symbol:      sym,
		unitID:      unit.id,
		edges:       slices.Clone(spec.edges),
		orientation: dir,
	}, true
}

func hasPredicate(set map[ast.PredicateSym]struct{}, sym ast.PredicateSym) bool {
	_, ok := set[sym]
	return ok
}

func selectVirtualClosures(
	info *mangleanalysis.ProgramInfo,
	strata []mangleanalysis.Nodeset,
	predToStratum map[ast.PredicateSym]int,
	reportDecls []ast.Decl,
	expectSyms []ast.PredicateSym,
	eligible map[ast.PredicateSym]virtualClosureDef,
) map[ast.PredicateSym]struct{} {
	if info == nil || len(eligible) == 0 {
		return nil
	}

	reported := make(map[ast.PredicateSym]struct{}, len(reportDecls))
	for _, decl := range reportDecls {
		reported[decl.DeclaredAtom.Predicate] = struct{}{}
	}
	expected := make(map[ast.PredicateSym]struct{}, len(expectSyms))
	for _, sym := range expectSyms {
		expected[sym] = struct{}{}
	}
	initialFactPreds := make(map[ast.PredicateSym]struct{}, len(info.InitialFacts))
	for _, fact := range info.InitialFacts {
		initialFactPreds[fact.Predicate] = struct{}{}
	}

	referenced := make(map[ast.PredicateSym]struct{})
	for _, clause := range info.Rules {
		for _, premise := range clause.Premises {
			pred, ok := premisePredicate(premise)
			if !ok || pred == clause.Head.Predicate {
				continue
			}
			if _, isEligible := eligible[pred]; isEligible {
				referenced[pred] = struct{}{}
			}
		}
	}

	candidates := make(map[ast.PredicateSym]struct{})
	for sym := range eligible {
		if _, isReported := reported[sym]; isReported {
			continue
		}
		if _, hasInit := initialFactPreds[sym]; hasInit {
			continue
		}
		_, isExpected := expected[sym]
		_, isReferenced := referenced[sym]
		if !isExpected && !isReferenced {
			continue
		}
		if _, isIDB := info.IdbPredicates[sym]; isIDB {
			stratumIdx, ok := predToStratum[sym]
			if !ok || stratumIdx < 0 || stratumIdx >= len(strata) || len(strata[stratumIdx]) != 1 {
				continue
			}
		}
		if hasDownstreamOrderSensitiveReduction(sym, info.Rules) {
			continue
		}
		candidates[sym] = struct{}{}
	}
	if len(candidates) == 0 {
		return nil
	}

	// Prune closures that fail even when all other closures are materialized.
	for sym := range candidates {
		solo := map[ast.PredicateSym]struct{}{sym: {}}
		failed := findFailingVirtualClosures(info, predToStratum, solo)
		if _, bad := failed[sym]; bad {
			delete(candidates, sym)
		}
	}

	// Joint fixed-point pruning ensures mutually unbound graph atoms cannot
	// justify each other and removes all failing closures simultaneously for
	// deterministic, map-order-independent results.
	for len(candidates) > 0 {
		failed := findFailingVirtualClosures(info, predToStratum, candidates)
		if len(failed) == 0 {
			break
		}
		for sym := range failed {
			delete(candidates, sym)
		}
	}

	if len(candidates) == 0 {
		return nil
	}
	return candidates
}

func hasDownstreamOrderSensitiveReduction(closure ast.PredicateSym, rules []ast.Clause) bool {
	depends := map[ast.PredicateSym]struct{}{closure: {}}
	for changed := true; changed; {
		changed = false
		for _, clause := range rules {
			if clause.Head.Predicate == closure {
				continue
			}
			if !clauseReferencesAny(clause, depends) {
				continue
			}
			if clauseHasOrderSensitiveReduction(clause) {
				return true
			}
			if _, seen := depends[clause.Head.Predicate]; !seen {
				depends[clause.Head.Predicate] = struct{}{}
				changed = true
			}
		}
	}
	return false
}

func clauseReferencesAny(clause ast.Clause, preds map[ast.PredicateSym]struct{}) bool {
	for _, premise := range clause.Premises {
		pred, ok := premisePredicate(premise)
		if !ok {
			continue
		}
		if _, hit := preds[pred]; hit {
			return true
		}
	}
	return false
}

func clauseHasOrderSensitiveReduction(clause ast.Clause) bool {
	for tr := clause.Transform; tr != nil; tr = tr.Next {
		if len(tr.Statements) == 0 {
			continue
		}
		if tr.IsLetTransform() {
			for _, stmt := range tr.Statements {
				if applyFnHasOrderSensitiveReducer(stmt.Fn, false) {
					return true
				}
			}
			continue
		}
		if tr.Statements[0].Fn.Function.Symbol != symbols.GroupBy.Symbol {
			return true
		}
		for _, stmt := range tr.Statements[1:] {
			if applyFnHasOrderSensitiveReducer(stmt.Fn, true) {
				return true
			}
		}
	}
	return false
}

func applyFnHasOrderSensitiveReducer(fn ast.ApplyFn, allowOrderIndependentReducers bool) bool {
	if builtin.IsReducerFunction(fn.Function) {
		if !allowOrderIndependentReducers {
			return true
		}
		if _, safe := orderIndependentReducers[fn.Function.Symbol]; !safe {
			return true
		}
	} else if !builtin.IsBuiltinFunction(fn.Function) {
		return true
	}
	for _, arg := range fn.Args {
		if nested, ok := arg.(ast.ApplyFn); ok {
			if applyFnHasOrderSensitiveReducer(nested, false) {
				return true
			}
		}
	}
	return false
}

func findFailingVirtualClosures(
	info *mangleanalysis.ProgramInfo,
	predToStratum map[ast.PredicateSym]int,
	virtualSet map[ast.PredicateSym]struct{},
) map[ast.PredicateSym]struct{} {
	failed := make(map[ast.PredicateSym]struct{})
	for _, clause := range info.Rules {
		if _, isOwnDef := virtualSet[clause.Head.Predicate]; isOwnDef {
			continue
		}
		if !clauseReferencesAny(clause, virtualSet) {
			continue
		}
		checkClauseVirtualBinding(clause, info, predToStratum, virtualSet, failed)
	}
	return failed
}

func checkClauseVirtualBinding(
	clause ast.Clause,
	info *mangleanalysis.ProgramInfo,
	predToStratum map[ast.PredicateSym]int,
	virtualSet map[ast.PredicateSym]struct{},
	failed map[ast.PredicateSym]struct{},
) {
	if len(clause.Premises) <= 1 || isFixedOrderClause(clause, info, predToStratum) {
		checkPremisesWrittenOrder(clause.Premises, info, make(map[ast.Variable]struct{}), virtualSet, failed)
		return
	}

	localFailed := make(map[ast.PredicateSym]struct{})
	bound := make(map[ast.Variable]struct{})
	segStart := 0

	for i := 0; i <= len(clause.Premises); i++ {
		atEnd := i == len(clause.Premises)
		if !atEnd && classifyPremise(clause.Premises[i], info) != premiseBarrier {
			continue
		}
		if i > segStart {
			seg := clause.Premises[segStart:i]
			nextBound, filtersOK := checkSegmentVirtualBinding(seg, bound, virtualSet, localFailed)
			if !filtersOK {
				// reorderSegment returns ok=false and reorderClause falls back
				// to written order for the whole clause.
				checkPremisesWrittenOrder(clause.Premises, info, make(map[ast.Variable]struct{}), virtualSet, failed)
				return
			}
			bound = nextBound
		}
		if atEnd {
			break
		}
		barrier := clause.Premises[i]
		switch p := barrier.(type) {
		case ast.Atom:
			if _, isVirt := virtualSet[p.Predicate]; isVirt && !isVirtualLookupBound(p, bound) {
				localFailed[p.Predicate] = struct{}{}
			}
		case ast.NegAtom:
			if _, isVirt := virtualSet[p.Atom.Predicate]; isVirt && !isVirtualLookupBound(p.Atom, bound) {
				localFailed[p.Atom.Predicate] = struct{}{}
			}
		}
		if !advanceBoundThroughBarrier(barrier, info, bound) {
			checkPremisesWrittenOrder(clause.Premises[i+1:], info, bound, virtualSet, localFailed)
			break
		}
		segStart = i + 1
	}

	for sym := range localFailed {
		failed[sym] = struct{}{}
	}
}

func checkSegmentVirtualBinding(
	segment []ast.Term,
	initialBound map[ast.Variable]struct{},
	virtualSet map[ast.PredicateSym]struct{},
	failed map[ast.PredicateSym]struct{},
) (map[ast.Variable]struct{}, bool) {
	segBound := make(map[ast.Variable]struct{}, len(initialBound)+len(segment)*2)
	for v := range initialBound {
		segBound[v] = struct{}{}
	}

	var virtualPos []ast.Atom
	var filters []filterItem
	var virtualNegs []ast.Atom

	for _, term := range segment {
		switch p := term.(type) {
		case ast.Atom:
			if _, isVirt := virtualSet[p.Predicate]; isVirt {
				virtualPos = append(virtualPos, p)
			} else {
				addAtomBoundVars(p, segBound)
			}
		case ast.NegAtom:
			filters = append(filters, filterItem{
				term:    p,
				reqVars: termNonWildcardVars(p.Atom),
			})
			if _, isVirt := virtualSet[p.Atom.Predicate]; isVirt {
				virtualNegs = append(virtualNegs, p.Atom)
			}
		case ast.Ineq:
			filters = append(filters, filterItem{
				term:    p,
				reqVars: termNonWildcardVars(p),
			})
		}
	}

	visited := make([]bool, len(virtualPos))
	for progress := true; progress; {
		progress = false
		for i, atom := range virtualPos {
			if visited[i] {
				continue
			}
			if isVirtualLookupBound(atom, segBound) {
				visited[i] = true
				addAtomBoundVars(atom, segBound)
				progress = true
			}
		}
	}

	for _, f := range filters {
		if !allVarsBound(f.reqVars, segBound) {
			return nil, false
		}
	}

	for i, atom := range virtualPos {
		if !visited[i] {
			failed[atom.Predicate] = struct{}{}
		}
	}
	for _, negAtom := range virtualNegs {
		if !isVirtualLookupBound(negAtom, segBound) {
			failed[negAtom.Predicate] = struct{}{}
		}
	}

	return segBound, true
}

func checkPremisesWrittenOrder(
	premises []ast.Term,
	info *mangleanalysis.ProgramInfo,
	initialBound map[ast.Variable]struct{},
	virtualSet map[ast.PredicateSym]struct{},
	failed map[ast.PredicateSym]struct{},
) {
	bound := make(map[ast.Variable]struct{}, len(initialBound)+len(premises)*2)
	for v := range initialBound {
		bound[v] = struct{}{}
	}

	for _, premise := range premises {
		switch p := premise.(type) {
		case ast.Atom:
			if _, isVirt := virtualSet[p.Predicate]; isVirt {
				if !isVirtualLookupBound(p, bound) {
					failed[p.Predicate] = struct{}{}
					continue
				}
				addAtomBoundVars(p, bound)
				continue
			}
			if isOrdinaryRelationalAtom(p, info) {
				addAtomBoundVars(p, bound)
				continue
			}
			advanceBoundThroughBarrier(p, info, bound)
		case ast.NegAtom:
			if _, isVirt := virtualSet[p.Atom.Predicate]; isVirt {
				if !isVirtualLookupBound(p.Atom, bound) {
					failed[p.Atom.Predicate] = struct{}{}
				}
			}
		case ast.Eq:
			advanceBoundThroughBarrier(p, info, bound)
		}
	}
}

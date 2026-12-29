package engine

import (
	"cmp"
	"errors"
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

// catalogVirtualClosures maps each closure to its edges. The names have no
// producer namespace, because the namespace is configurable.
var catalogVirtualClosures = map[string][]string{
	"imports_reach":       {"module_imports"},
	"calls_reach":         {"calls"},
	"calls_or_refs_reach": {"calls", "references"},
	"type_contains":       {"type_child"},
}

func virtualClosureSpecs(graph *catalogGraph) []virtualClosureSpec {
	var specs []virtualClosureSpec
	for pred := range graph.predToUnit {
		namespace, name, _ := strings.Cut(pred.Symbol, ".")
		edges, known := catalogVirtualClosures[name]
		if !known || pred.Arity != 2 {
			continue
		}
		spec := virtualClosureSpec{symbol: pred}
		for _, edge := range edges {
			spec.edges = append(spec.edges, ast.PredicateSym{Symbol: qualifyPredicate(namespace, edge), Arity: 2})
		}
		specs = append(specs, spec)
	}
	return specs
}

func isVirtualLookupBound(atom ast.Atom, bound map[ast.Variable]struct{}) bool {
	return len(atom.Args) == 2 && (isEndpointBound(atom.Args[0], bound) || isEndpointBound(atom.Args[1], bound))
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

// orderIndependentReducers lists Mangle v0.7.0 reducers whose success or
// failure and all valid results do not depend on input row order (fn:count and
// the strictly typed int64 sum/min/max reducers). The text of a mixed-type
// error can still vary by row order, as it already does under ordinary
// evaluation.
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

func recognizeVirtualClosures(graph *catalogGraph, specs []virtualClosureSpec) map[ast.PredicateSym]virtualClosureOrientation {
	dependedOn := make(map[string]struct{})
	for _, u := range graph.units {
		for _, depID := range u.unitDeps {
			dependedOn[depID] = struct{}{}
		}
	}

	orientations := make(map[ast.PredicateSym]virtualClosureOrientation)
	for _, spec := range specs {
		dir, ok := recognizeOneVirtualClosure(graph, dependedOn, spec)
		if !ok {
			continue
		}
		orientations[spec.symbol] = dir
	}

	if len(orientations) == 0 {
		return nil
	}
	return orientations
}

func recognizeOneVirtualClosure(
	graph *catalogGraph,
	dependedOn map[string]struct{},
	spec virtualClosureSpec,
) (virtualClosureOrientation, bool) {
	sym := spec.symbol
	edgeSet := make(map[ast.PredicateSym]struct{}, len(spec.edges))
	for _, edge := range spec.edges {
		edgeSet[edge] = struct{}{}
	}

	unit := graph.predToUnit[sym]
	if unit == nil {
		return 0, false
	}
	if _, hasDep := dependedOn[unit.id]; hasDep {
		return 0, false
	}
	if len(unit.preds) != 1 || unit.preds[0] != sym || !unit.recursive {
		return 0, false
	}
	if len(unit.info.EdbPredicates) != len(edgeSet) {
		return 0, false
	}
	for _, edge := range spec.edges {
		if _, isEDB := unit.info.EdbPredicates[edge]; !isEDB {
			return 0, false
		}
	}

	if len(unit.info.Rules) != 2*len(spec.edges) {
		return 0, false
	}

	baseSeen := make(map[ast.PredicateSym]bool, len(spec.edges))
	recSeen := make(map[ast.PredicateSym]bool, len(spec.edges))
	hasDir := false
	var dir virtualClosureOrientation

	for _, clause := range unit.info.Rules {
		if len(clause.Head.Args) != 2 {
			return 0, false
		}
		h0, ok0 := nonWildcardVar(clause.Head.Args[0])
		h1, ok1 := nonWildcardVar(clause.Head.Args[1])
		if !ok0 || !ok1 || h0 == h1 {
			return 0, false
		}

		switch len(clause.Premises) {
		case 1:
			edgeAtom, ok := clause.Premises[0].(ast.Atom)
			if !ok {
				return 0, false
			}
			if _, expected := edgeSet[edgeAtom.Predicate]; !expected {
				return 0, false
			}
			e0, okE0 := nonWildcardVar(edgeAtom.Args[0])
			e1, okE1 := nonWildcardVar(edgeAtom.Args[1])
			if !okE0 || !okE1 || e0 != h0 || e1 != h1 {
				return 0, false
			}
			if baseSeen[edgeAtom.Predicate] {
				return 0, false
			}
			baseSeen[edgeAtom.Predicate] = true

		case 2:
			p0, okP0 := clause.Premises[0].(ast.Atom)
			p1, okP1 := clause.Premises[1].(ast.Atom)
			if !okP0 || !okP1 {
				return 0, false
			}
			var recAtom, edgeAtom ast.Atom
			_, p0Edge := edgeSet[p0.Predicate]
			_, p1Edge := edgeSet[p1.Predicate]
			switch {
			case p0.Predicate == sym && p1Edge:
				recAtom, edgeAtom = p0, p1
			case p1.Predicate == sym && p0Edge:
				recAtom, edgeAtom = p1, p0
			default:
				return 0, false
			}

			r0, okR0 := nonWildcardVar(recAtom.Args[0])
			r1, okR1 := nonWildcardVar(recAtom.Args[1])
			e0, okE0 := nonWildcardVar(edgeAtom.Args[0])
			e1, okE1 := nonWildcardVar(edgeAtom.Args[1])
			if !okR0 || !okR1 || !okE0 || !okE1 {
				return 0, false
			}

			var clauseDir virtualClosureOrientation
			switch {
			case e0 == h0 && e1 == r0 && r1 == h1 && e1 != h0 && e1 != h1:
				clauseDir = virtualRightRecursive
			case r0 == h0 && r1 == e0 && e1 == h1 && r1 != h0 && r1 != h1:
				clauseDir = virtualLeftRecursive
			default:
				return 0, false
			}
			if !hasDir {
				dir = clauseDir
				hasDir = true
			} else if dir != clauseDir {
				return 0, false
			}
			if recSeen[edgeAtom.Predicate] {
				return 0, false
			}
			recSeen[edgeAtom.Predicate] = true

		default:
			return 0, false
		}
	}

	return dir, true
}

func selectVirtualClosures(
	info *mangleanalysis.ProgramInfo,
	predToStratum map[ast.PredicateSym]int,
	reportDecls []ast.Decl,
	expectSyms []ast.PredicateSym,
	eligible map[ast.PredicateSym]virtualClosureOrientation,
) map[ast.PredicateSym]struct{} {
	reported := make(map[ast.PredicateSym]struct{}, len(reportDecls))
	for _, decl := range reportDecls {
		reported[decl.DeclaredAtom.Predicate] = struct{}{}
	}
	expected := make(map[ast.PredicateSym]struct{}, len(expectSyms))
	for _, sym := range expectSyms {
		expected[sym] = struct{}{}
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
		_, isExpected := expected[sym]
		_, isReferenced := referenced[sym]
		if !isExpected && !isReferenced {
			continue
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
		rewritten, _ := reorderClause(clause, info, predToStratum, nil, virtualSet)
		checkPremisesWrittenOrder(rewritten.Premises, info, virtualSet, failed)
	}
	return failed
}

func checkPremisesWrittenOrder(
	premises []ast.Term,
	info *mangleanalysis.ProgramInfo,
	virtualSet map[ast.PredicateSym]struct{},
	failed map[ast.PredicateSym]struct{},
) {
	bound := make(map[ast.Variable]struct{}, len(premises)*2)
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

// endpointBinding records the first premise that binds an endpoint and, when it
// is known, the estimated number of rows of that premise after its constant and
// already bound arguments filter it.
type endpointBinding struct {
	premise int
	rows    int64
	known   bool
}

// membershipAlias names a closure whose membership lookups search from a fixed
// endpoint. Rule authors cannot write these names, because # starts a comment.
type membershipAlias struct {
	closure ast.PredicateSym
	search  membershipSearch
}

func (a membershipAlias) symbol() ast.PredicateSym {
	suffix := "#from_source"
	if a.search == membershipFromTarget {
		suffix = "#from_target"
	}
	return ast.PredicateSym{Symbol: a.closure.Symbol + suffix, Arity: a.closure.Arity}
}

// membershipPlan is the program to evaluate and the search endpoint of each
// closure. A closure whose uses prefer different endpoints has no entry in
// search. The program reads it through one alias per preferred endpoint.
type membershipPlan struct {
	info    *mangleanalysis.ProgramInfo
	search  map[ast.PredicateSym]membershipSearch
	aliases []membershipAlias
}

// withoutAliases restores the names from the rule in an evaluation error,
// because Mangle prints the clause that exceeded the fact limit.
func (p membershipPlan) withoutAliases(err error) error {
	if err == nil {
		return nil
	}
	message := err.Error()
	for _, alias := range p.aliases {
		message = strings.ReplaceAll(message, alias.symbol().Symbol, alias.closure.Symbol)
	}
	if message == err.Error() {
		return err
	}
	return errors.New(message)
}

type membershipUse struct {
	rule    int
	premise int
	alias   membershipAlias
}

// planMembershipSearch chooses the endpoint that membership lookups search from.
// One search from the endpoint with fewer distinct values can answer every row
// of a rule, while a choice made per lookup can start one search per row. The
// input info is never mutated.
func planMembershipSearch(
	info *mangleanalysis.ProgramInfo,
	virtualPreds map[ast.PredicateSym]struct{},
	knownCounts map[ast.PredicateSym]int,
) membershipPlan {
	uses := collectMembershipUses(info, virtualPreds, knownCounts)
	plan := membershipPlan{info: info, search: make(map[ast.PredicateSym]membershipSearch, len(virtualPreds))}
	conflicting := make(map[ast.PredicateSym]struct{})
	for _, use := range uses {
		if previous, seen := plan.search[use.alias.closure]; seen && previous != use.alias.search {
			conflicting[use.alias.closure] = struct{}{}
		}
		plan.search[use.alias.closure] = use.alias.search
	}
	if len(conflicting) == 0 {
		return plan
	}

	copied := *info
	copied.Rules = slices.Clone(info.Rules)
	plan.info = &copied
	rewrittenRule := -1
	for _, use := range uses {
		if _, conflicts := conflicting[use.alias.closure]; !conflicts {
			continue
		}
		delete(plan.search, use.alias.closure)
		if !slices.Contains(plan.aliases, use.alias) {
			plan.aliases = append(plan.aliases, use.alias)
		}
		clause := &copied.Rules[use.rule]
		if use.rule != rewrittenRule {
			clause.Premises = slices.Clone(clause.Premises)
			rewrittenRule = use.rule
		}
		switch premise := clause.Premises[use.premise].(type) {
		case ast.Atom:
			premise.Predicate = use.alias.symbol()
			clause.Premises[use.premise] = premise
		case ast.NegAtom:
			premise.Atom.Predicate = use.alias.symbol()
			clause.Premises[use.premise] = premise
		}
	}
	return plan
}

// collectMembershipUses lists the membership lookups that prefer an endpoint,
// in rule and premise order.
func collectMembershipUses(
	info *mangleanalysis.ProgramInfo,
	virtualPreds map[ast.PredicateSym]struct{},
	knownCounts map[ast.PredicateSym]int,
) []membershipUse {
	var uses []membershipUse
	for ruleIdx, clause := range info.Rules {
		if !clauseReferencesAny(clause, virtualPreds) {
			continue
		}
		bound := make(map[ast.Variable]struct{})
		bindings := make(map[ast.Variable]endpointBinding)
		for idx, premise := range clause.Premises {
			atom, positive := premise.(ast.Atom)
			if negated, ok := premise.(ast.NegAtom); ok {
				atom = negated.Atom
			}
			if _, isVirtual := virtualPreds[atom.Predicate]; isVirtual {
				if choice := chooseMembershipSearch(atom, bindings); choice != membershipByDegree {
					uses = append(uses, membershipUse{
						rule:    ruleIdx,
						premise: idx,
						alias:   membershipAlias{closure: atom.Predicate, search: choice},
					})
				}
			}
			count, known := knownCounts[atom.Predicate]
			if positive && known && count == 0 {
				// Evaluation never reaches the premises after an empty relation.
				break
			}
			boundArgs := 0
			for _, arg := range atom.Args {
				if isEndpointBound(arg, bound) {
					boundArgs++
				}
			}
			binding := endpointBinding{premise: idx, rows: estimateScaledCost(count, boundArgs), known: known}
			if equality, ok := premise.(ast.Eq); ok {
				if left, leftBound := bindingOf(equality.Left, bindings); leftBound {
					binding = left
				} else if right, rightBound := bindingOf(equality.Right, bindings); rightBound {
					binding = right
				}
			}
			if positive && isOrdinaryRelationalAtom(atom, info) {
				addAtomBoundVars(atom, bound)
			} else {
				advanceBoundThroughBarrier(premise, info, bound)
			}
			for variable := range bound {
				if _, seen := bindings[variable]; !seen {
					bindings[variable] = binding
				}
			}
		}
	}
	return uses
}

func chooseMembershipSearch(atom ast.Atom, bindings map[ast.Variable]endpointBinding) membershipSearch {
	source, sourceBound := bindingOf(atom.Args[0], bindings)
	target, targetBound := bindingOf(atom.Args[1], bindings)
	if !sourceBound || !targetBound {
		return membershipByDegree
	}
	order := cmp.Compare(source.premise, target.premise)
	if source.known && target.known && source.rows != target.rows {
		order = cmp.Compare(source.rows, target.rows)
	}
	switch {
	case order < 0:
		return membershipFromSource
	case order > 0:
		return membershipFromTarget
	default:
		return membershipByDegree
	}
}

// bindingOf ranks a constant before every variable: it has one value and is
// bound before the first premise. An expression is bound with the last of its
// variables, and its number of values is unknown.
func bindingOf(term ast.BaseTerm, bindings map[ast.Variable]endpointBinding) (endpointBinding, bool) {
	if variable, ok := term.(ast.Variable); ok {
		binding, found := bindings[variable]
		return binding, found
	}
	binding := endpointBinding{premise: -1, known: true}
	for _, variable := range termNonWildcardVars(term) {
		operand, found := bindings[variable]
		if !found {
			return endpointBinding{}, false
		}
		binding.premise = max(binding.premise, operand.premise)
		binding.known = false
	}
	return binding, true
}

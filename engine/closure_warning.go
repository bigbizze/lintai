package engine

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	mangleanalysis "codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
)

func formatAllPairsClosureWarning(ruleID, predicate string) string {
	return fmt.Sprintf(
		"warning: rule %s computes unrestricted binary closure %s even though every use filters or projects one side; prefer root-seeded or target-propagated recursion (see docs/rule-design.md)",
		ruleID,
		predicate,
	)
}

func collectClosureWarnings(jobs []*ruleRecord) []string {
	type entry struct {
		ruleID    string
		predicate string
	}
	var entries []entry
	for _, rule := range jobs {
		if rule.plan == nil || len(rule.plan.allPairsClosures) == 0 {
			continue
		}
		for _, predicate := range rule.plan.allPairsClosures {
			entries = append(entries, entry{ruleID: rule.metadata.ID, predicate: predicate})
		}
	}
	if len(entries) == 0 {
		return nil
	}
	slices.SortFunc(entries, func(a, b entry) int {
		if order := strings.Compare(a.ruleID, b.ruleID); order != 0 {
			return order
		}
		return strings.Compare(a.predicate, b.predicate)
	})
	warnings := make([]string, len(entries))
	for i, item := range entries {
		warnings[i] = formatAllPairsClosureWarning(item.ruleID, item.predicate)
	}
	return warnings
}

// analyzeAllPairsClosures returns the sorted predicate names of binary IDB
// closures in info that compute an unrestricted transitive closure while every
// external use filters only one side or projects out an unrestricted side.
func analyzeAllPairsClosures(
	info *mangleanalysis.ProgramInfo,
	strata []mangleanalysis.Nodeset,
	predToStratum map[ast.PredicateSym]int,
	reportDecls []ast.Decl,
	expectSyms []ast.PredicateSym,
) []string {
	if info == nil {
		return nil
	}
	hasInitialFact := make(map[ast.PredicateSym]struct{}, len(info.InitialFacts))
	for _, fact := range info.InitialFacts {
		hasInitialFact[fact.Predicate] = struct{}{}
	}
	clausesByHead := make(map[ast.PredicateSym][]ast.Clause)
	for _, clause := range info.Rules {
		clausesByHead[clause.Head.Predicate] = append(clausesByHead[clause.Head.Predicate], clause)
	}
	reportedPreds := make(map[ast.PredicateSym]struct{}, len(reportDecls))
	for _, decl := range reportDecls {
		reportedPreds[decl.DeclaredAtom.Predicate] = struct{}{}
	}
	expectPreds := make(map[ast.PredicateSym]struct{}, len(expectSyms))
	for _, sym := range expectSyms {
		expectPreds[sym] = struct{}{}
	}

	var warned []string
	for pred := range info.IdbPredicates {
		if pred.Arity != 2 {
			continue
		}
		if _, hasFact := hasInitialFact[pred]; hasFact {
			continue
		}
		stratumIdx, ok := predToStratum[pred]
		if !ok || stratumIdx < 0 || stratumIdx >= len(strata) || len(strata[stratumIdx]) != 1 {
			continue
		}
		if !isUnrestrictedBinaryClosure(pred, clausesByHead[pred]) {
			continue
		}
		if !hasOnlyOneSidedExternalUses(pred, info.Rules, reportedPreds, expectPreds) {
			continue
		}
		warned = append(warned, pred.Symbol)
	}
	sort.Strings(warned)
	return warned
}

type closureEdgeSpec struct {
	premises   []ast.Term
	u, v       ast.Variable
	coarse     string
	localCount int
}

type parsedBinaryClosure struct {
	base     []closureEdgeSpec
	leftRec  []closureEdgeSpec
	rightRec []closureEdgeSpec
}

func isUnrestrictedBinaryClosure(pred ast.PredicateSym, clauses []ast.Clause) bool {
	parsed, ok := parseBinaryClosureClauses(pred, clauses, true)
	if !ok || len(parsed.base) == 0 {
		return false
	}
	baseSigs := make(map[string]struct{}, len(parsed.base))
	for _, spec := range parsed.base {
		baseSigs[spec.coarse] = struct{}{}
	}
	recSigs := make(map[string]struct{}, len(parsed.leftRec)+len(parsed.rightRec))
	for _, spec := range parsed.leftRec {
		recSigs[spec.coarse] = struct{}{}
	}
	for _, spec := range parsed.rightRec {
		recSigs[spec.coarse] = struct{}{}
	}
	if len(baseSigs) != len(recSigs) {
		return false
	}
	for sig := range baseSigs {
		if _, ok := recSigs[sig]; !ok {
			return false
		}
	}
	return true
}

func parseBinaryClosureClauses(pred ast.PredicateSym, clauses []ast.Clause, allowPairIneq bool) (parsedBinaryClosure, bool) {
	var parsed parsedBinaryClosure

	for _, clause := range clauses {
		if clause.Transform != nil || clause.HeadTime != nil || len(clause.Head.Args) != 2 {
			return parsedBinaryClosure{}, false
		}
		headA, okA := clause.Head.Args[0].(ast.Variable)
		headB, okB := clause.Head.Args[1].(ast.Variable)
		if !okA || !okB || isWildcard(headA) || isWildcard(headB) || headA == headB {
			return parsedBinaryClosure{}, false
		}

		recIdx := -1
		recCount := 0
		for i, premise := range clause.Premises {
			switch typed := premise.(type) {
			case ast.Atom:
				if typed.Predicate == pred {
					recIdx = i
					recCount++
				}
			case ast.NegAtom:
				if typed.Atom.Predicate == pred {
					return parsedBinaryClosure{}, false
				}
			case ast.TemporalAtom, ast.TemporalLiteral:
				return parsedBinaryClosure{}, false
			}
		}

		switch recCount {
		case 0:
			spec, ok := extractBinaryClosureEdgeSpec(clause.Premises, -1, headA, headB, headA, headB, allowPairIneq)
			if !ok {
				return parsedBinaryClosure{}, false
			}
			parsed.base = append(parsed.base, spec)
		case 1:
			recAtom := clause.Premises[recIdx].(ast.Atom)
			if len(recAtom.Args) != 2 {
				return parsedBinaryClosure{}, false
			}
			rec0, ok0 := recAtom.Args[0].(ast.Variable)
			rec1, ok1 := recAtom.Args[1].(ast.Variable)
			if !ok0 || !ok1 || isWildcard(rec0) || isWildcard(rec1) || rec0 == rec1 {
				return parsedBinaryClosure{}, false
			}
			var edgeU, edgeV ast.Variable
			var isLeftRec bool
			switch {
			case rec1 == headB && rec0 != headA && rec0 != headB:
				edgeU, edgeV = headA, rec0
			case rec0 == headA && rec1 != headA && rec1 != headB:
				edgeU, edgeV = rec1, headB
				isLeftRec = true
			default:
				return parsedBinaryClosure{}, false
			}
			spec, ok := extractBinaryClosureEdgeSpec(clause.Premises, recIdx, edgeU, edgeV, headA, headB, allowPairIneq)
			if !ok {
				return parsedBinaryClosure{}, false
			}
			if isLeftRec {
				parsed.leftRec = append(parsed.leftRec, spec)
			} else {
				parsed.rightRec = append(parsed.rightRec, spec)
			}
		default:
			return parsedBinaryClosure{}, false
		}
	}

	return parsed, true
}

func extractBinaryClosureEdgeSpec(
	premises []ast.Term,
	recIdx int,
	u, v ast.Variable,
	headA, headB ast.Variable,
	allowPairIneq bool,
) (closureEdgeSpec, bool) {
	var carried ast.Variable
	hasCarried := false
	if recIdx >= 0 {
		hasCarried = true
		if u == headA {
			carried = headB
		} else {
			carried = headA
		}
	}

	edgePremises := make([]ast.Term, 0, len(premises))
	primaryEdge := make([]bool, 0, len(premises))
	primaryCount := 0
	knownEdgeLocal := make(map[ast.Variable]bool)

	for i, premise := range premises {
		if i == recIdx {
			continue
		}
		if isPairIneq(premise, headA, headB) {
			if allowPairIneq {
				continue
			}
			return closureEdgeSpec{}, false
		}
		if hasCarried && termVars(premise)[carried] {
			return closureEdgeSpec{}, false
		}
		isPrimary := false
		if atom, ok := premise.(ast.Atom); ok && atom.Predicate != globSym && atom.Predicate != notGlobSym && !atom.Predicate.IsBuiltin() {
			if atomHasDirectVars(atom, u, v) {
				isPrimary = true
				primaryCount++
				for variable := range termVars(atom) {
					if variable != u && variable != v {
						knownEdgeLocal[variable] = true
					}
				}
			}
		}
		edgePremises = append(edgePremises, premise)
		primaryEdge = append(primaryEdge, isPrimary)
	}
	if primaryCount == 0 {
		return closureEdgeSpec{}, false
	}

	expandConnectedVars(edgePremises, -1, knownEdgeLocal, u, v)

	localSet := make(map[ast.Variable]struct{})
	for i, premise := range edgePremises {
		for variable := range termVars(premise) {
			if variable != u && variable != v {
				localSet[variable] = struct{}{}
			}
		}
		if primaryEdge[i] {
			continue
		}
		switch typed := premise.(type) {
		case ast.Eq:
			vars := termVars(typed)
			if vars[u] || vars[v] {
				return closureEdgeSpec{}, false
			}
		case ast.Atom:
			vars := termVars(typed)
			hasU, hasV := vars[u], vars[v]
			if (hasU || hasV) && !mapIntersects(vars, knownEdgeLocal) && !(hasU && hasV) {
				return closureEdgeSpec{}, false
			}
		case ast.NegAtom, ast.Ineq:
		default:
			return closureEdgeSpec{}, false
		}
	}

	return closureEdgeSpec{
		premises:   edgePremises,
		u:          u,
		v:          v,
		coarse:     canonicalizeEdgePremises(edgePremises, u, v),
		localCount: len(localSet),
	}, true
}

func isPairIneq(premise ast.Term, a, b ast.Variable) bool {
	ineq, ok := premise.(ast.Ineq)
	if !ok {
		return false
	}
	left, okL := ineq.Left.(ast.Variable)
	right, okR := ineq.Right.(ast.Variable)
	if !okL || !okR {
		return false
	}
	return (left == a && right == b) || (left == b && right == a)
}

func atomHasDirectVars(atom ast.Atom, u, v ast.Variable) bool {
	foundU, foundV := false, false
	for _, arg := range atom.Args {
		variable, ok := arg.(ast.Variable)
		if !ok {
			continue
		}
		if variable == u {
			foundU = true
		}
		if variable == v {
			foundV = true
		}
	}
	return foundU && foundV
}

type edgeSubst struct {
	u, v ast.Variable
}

func (s edgeSubst) Get(v ast.Variable) ast.BaseTerm {
	switch v {
	case s.u:
		return ast.Variable{Symbol: "#0"}
	case s.v:
		return ast.Variable{Symbol: "#1"}
	default:
		return ast.Variable{Symbol: "_"}
	}
}

func canonicalizeEdgePremises(premises []ast.Term, u, v ast.Variable) string {
	subst := edgeSubst{u: u, v: v}
	rendered := make([]string, len(premises))
	for i, premise := range premises {
		rendered[i] = premise.ApplySubst(subst).String()
	}
	sort.Strings(rendered)
	return strings.Join(rendered, ", ")
}

func hasOnlyOneSidedExternalUses(
	pred ast.PredicateSym,
	rules []ast.Clause,
	reportedPreds, expectPreds map[ast.PredicateSym]struct{},
) bool {
	if _, reported := reportedPreds[pred]; reported {
		return false
	}
	if _, expected := expectPreds[pred]; expected {
		return false
	}

	externalUses := 0
	for _, clause := range rules {
		if clause.Head.Predicate == pred {
			continue
		}
		type useRef struct {
			index int
			atom  ast.Atom
			neg   bool
		}
		var uses []useRef
		for i, premise := range clause.Premises {
			switch typed := premise.(type) {
			case ast.Atom:
				if typed.Predicate == pred {
					uses = append(uses, useRef{index: i, atom: typed})
				}
			case ast.NegAtom:
				if typed.Atom.Predicate == pred {
					uses = append(uses, useRef{index: i, atom: typed.Atom, neg: true})
				}
			}
		}
		if len(uses) == 0 {
			continue
		}
		externalUses += len(uses)
		if len(uses) > 1 {
			return false
		}

		use := uses[0]
		if len(use.atom.Args) != 2 {
			return false
		}
		arg0, arg1 := use.atom.Args[0], use.atom.Args[1]
		var0, isVar0 := arg0.(ast.Variable)
		var1, isVar1 := arg1.(ast.Variable)
		named0 := isVar0 && !isWildcard(var0)
		named1 := isVar1 && !isWildcard(var1)

		var class0, class1 map[ast.Variable]bool
		var hasConst0, hasConst1 bool
		if named0 {
			class0, _, hasConst0 = eqClass(var0, clause.Premises, use.index)
		}
		if named1 {
			class1, _, hasConst1 = eqClass(var1, clause.Premises, use.index)
		}

		if use.neg {
			_, isConst0 := arg0.(ast.Constant)
			_, isConst1 := arg1.(ast.Constant)
			if !(isConst0 || hasConst0) && !(isConst1 || hasConst1) {
				return false
			}
			continue
		}

		if named0 && named1 {
			if var0 == var1 {
				return false
			}
			connected := map[ast.Variable]bool{var0: true}
			expandConnectedVars(clause.Premises, use.index, connected)
			if connected[var1] {
				return false
			}
		}

		restricted0 := isArgRestricted(arg0, class0, clause.Premises, use.index)
		restricted1 := isArgRestricted(arg1, class1, clause.Premises, use.index)

		exported0, exported1 := true, true
		if clause.Transform == nil {
			headVars := termVars(clause.Head)
			exported0 = mapIntersects(class0, headVars)
			exported1 = mapIntersects(class1, headVars)
		}

		oneSidedFilter := restricted0 != restricted1
		projectedOut := !exported0 || !exported1
		if !oneSidedFilter && !projectedOut {
			return false
		}
	}

	return externalUses > 0
}

func eqClass(start ast.Variable, premises []ast.Term, skipIdx int) (map[ast.Variable]bool, ast.Constant, bool) {
	if isWildcard(start) {
		return nil, ast.Constant{}, false
	}
	class := map[ast.Variable]bool{start: true}
	var constVal ast.Constant
	hasConst := false
	for changed := true; changed; {
		changed = false
		for i, premise := range premises {
			if i == skipIdx {
				continue
			}
			eq, ok := premise.(ast.Eq)
			if !ok {
				continue
			}
			left, okL := eq.Left.(ast.Variable)
			right, okR := eq.Right.(ast.Variable)
			switch {
			case okL && okR && !isWildcard(left) && !isWildcard(right):
				if class[left] && !class[right] {
					class[right] = true
					changed = true
				} else if class[right] && !class[left] {
					class[left] = true
					changed = true
				}
			case okL && class[left]:
				if c, isConst := eq.Right.(ast.Constant); isConst && !hasConst {
					constVal = c
					hasConst = true
				}
			case okR && class[right]:
				if c, isConst := eq.Left.(ast.Constant); isConst && !hasConst {
					constVal = c
					hasConst = true
				}
			}
		}
	}
	return class, constVal, hasConst
}

func expandConnectedVars(premises []ast.Term, skipIdx int, seen map[ast.Variable]bool, exclude ...ast.Variable) {
	for changed := true; changed; {
		changed = false
		for i, premise := range premises {
			if i == skipIdx {
				continue
			}
			vars := termVars(premise)
			if !mapIntersects(vars, seen) {
				continue
			}
			for v := range vars {
				if seen[v] || slices.Contains(exclude, v) {
					continue
				}
				seen[v] = true
				changed = true
			}
		}
	}
}

func isArgRestricted(arg ast.BaseTerm, class map[ast.Variable]bool, premises []ast.Term, skipIdx int) bool {
	variable, ok := arg.(ast.Variable)
	if !ok {
		return true
	}
	if isWildcard(variable) {
		return false
	}
	for i, premise := range premises {
		if i == skipIdx {
			continue
		}
		switch typed := premise.(type) {
		case ast.Atom, ast.NegAtom:
			if mapIntersects(termVars(typed), class) {
				return true
			}
		case ast.Eq:
			if v, ok := typed.Left.(ast.Variable); ok && class[v] {
				if _, isVar := typed.Right.(ast.Variable); !isVar {
					return true
				}
			}
			if v, ok := typed.Right.(ast.Variable); ok && class[v] {
				if _, isVar := typed.Left.(ast.Variable); !isVar {
					return true
				}
			}
		}
	}
	return false
}

func isWildcard(v ast.Variable) bool {
	return v.Symbol == "_"
}

func termVars(term ast.Term) map[ast.Variable]bool {
	vars := make(map[ast.Variable]bool)
	ast.AddVars(term, vars)
	delete(vars, ast.Variable{Symbol: "_"})
	return vars
}

func mapIntersects(a, b map[ast.Variable]bool) bool {
	for v := range a {
		if b[v] {
			return true
		}
	}
	return false
}

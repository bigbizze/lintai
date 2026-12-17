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

func isUnrestrictedBinaryClosure(pred ast.PredicateSym, clauses []ast.Clause) bool {
	baseSigs := make(map[string]struct{})
	recSigs := make(map[string]struct{})

	for _, clause := range clauses {
		if clause.Transform != nil || clause.HeadTime != nil || len(clause.Head.Args) != 2 {
			return false
		}
		headA, okA := clause.Head.Args[0].(ast.Variable)
		headB, okB := clause.Head.Args[1].(ast.Variable)
		if !okA || !okB || headA == headB {
			return false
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
					return false
				}
			}
		}

		switch recCount {
		case 0:
			sig, ok := extractUnrestrictedEdgeSignature(clause.Premises, -1, headA, headB, headA, headB)
			if !ok {
				return false
			}
			baseSigs[sig] = struct{}{}
		case 1:
			recAtom := clause.Premises[recIdx].(ast.Atom)
			if len(recAtom.Args) != 2 {
				return false
			}
			rec0, ok0 := recAtom.Args[0].(ast.Variable)
			rec1, ok1 := recAtom.Args[1].(ast.Variable)
			if !ok0 || !ok1 || rec0 == rec1 {
				return false
			}
			var edgeU, edgeV ast.Variable
			switch {
			case rec1 == headB && rec0 != headA && rec0 != headB:
				// Right-linear: R(A, C) :- Edge(A, B), R(B, C).
				edgeU, edgeV = headA, rec0
			case rec0 == headA && rec1 != headA && rec1 != headB:
				// Left-linear: R(A, C) :- R(A, B), Edge(B, C).
				edgeU, edgeV = rec1, headB
			default:
				return false
			}
			sig, ok := extractUnrestrictedEdgeSignature(clause.Premises, recIdx, edgeU, edgeV, headA, headB)
			if !ok {
				return false
			}
			recSigs[sig] = struct{}{}
		default:
			return false
		}
	}

	if len(baseSigs) == 0 || len(baseSigs) != len(recSigs) {
		return false
	}
	for sig := range baseSigs {
		if _, ok := recSigs[sig]; !ok {
			return false
		}
	}
	return true
}

func extractUnrestrictedEdgeSignature(
	premises []ast.Term,
	recIdx int,
	u, v ast.Variable,
	headA, headB ast.Variable,
) (string, bool) {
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
	knownEdgeLocal := make(map[ast.Variable]struct{})

	for i, premise := range premises {
		if i == recIdx {
			continue
		}
		if hasCarried {
			if isPairIneq(premise, headA, headB) {
				continue
			}
			if premiseMentionsVar(premise, carried) {
				return "", false
			}
		}
		isPrimary := false
		if atom, ok := premise.(ast.Atom); ok && atom.Predicate != globSym && atom.Predicate != notGlobSym {
			if atomHasDirectVars(atom, u, v) {
				isPrimary = true
				primaryCount++
				for variable := range termVars(atom) {
					if variable != u && variable != v {
						knownEdgeLocal[variable] = struct{}{}
					}
				}
			}
		}
		edgePremises = append(edgePremises, premise)
		primaryEdge = append(primaryEdge, isPrimary)
	}
	if primaryCount == 0 {
		return "", false
	}

	// Propagate edge-local variables through non-endpoint guard premises so a
	// chain guarding an edge identifier (e.g. import_edge(S, A, B, _), site(S, F),
	// glob(F, ...)) is recognized as an edge guard rather than a node filter.
	for changed := true; changed; {
		changed = false
		for i, premise := range edgePremises {
			if primaryEdge[i] {
				continue
			}
			vars := termVars(premise)
			hasLocal := false
			for variable := range vars {
				if _, ok := knownEdgeLocal[variable]; ok {
					hasLocal = true
					break
				}
			}
			if !hasLocal {
				continue
			}
			for variable := range vars {
				if variable == u || variable == v {
					continue
				}
				if _, exists := knownEdgeLocal[variable]; !exists {
					knownEdgeLocal[variable] = struct{}{}
					changed = true
				}
			}
		}
	}

	// Reject any premise that restricts the start or end node set itself.
	for i, premise := range edgePremises {
		if primaryEdge[i] {
			continue
		}
		switch typed := premise.(type) {
		case ast.Eq:
			leftVars := termVars(typed.Left)
			rightVars := termVars(typed.Right)
			if _, ok := leftVars[u]; ok {
				return "", false
			}
			if _, ok := leftVars[v]; ok {
				return "", false
			}
			if _, ok := rightVars[u]; ok {
				return "", false
			}
			if _, ok := rightVars[v]; ok {
				return "", false
			}
		case ast.Atom:
			vars := termVars(typed)
			_, hasU := vars[u]
			_, hasV := vars[v]
			hasLocal := false
			for variable := range vars {
				if _, ok := knownEdgeLocal[variable]; ok {
					hasLocal = true
					break
				}
			}
			if (hasU || hasV) && !hasLocal && !(hasU && hasV) {
				return "", false
			}
		case ast.NegAtom, ast.Ineq:
			// Negated and inequality guards stay in the canonical signature; if
			// one appears only in the base clause it fails the base/rec match.
		default:
			return "", false
		}
	}

	return canonicalizeEdgePremises(edgePremises, u, v), true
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

func canonicalizeEdgePremises(premises []ast.Term, u, v ast.Variable) string {
	occurrences := make(map[ast.Variable]int)
	for _, premise := range premises {
		countTermVars(premise, occurrences)
	}

	// First pass: sort premises with shared local variables normalized to "$"
	// so variable numbering does not depend on premise order in source.
	type skeleton struct {
		key     string
		premise ast.Term
	}
	items := make([]skeleton, len(premises))
	for i, premise := range premises {
		items[i] = skeleton{
			key: renderCanonicalTerm(premise, func(variable ast.Variable) string {
				switch {
				case variable == u:
					return "#0"
				case variable == v:
					return "#1"
				case occurrences[variable] <= 1:
					return "_"
				default:
					return "$"
				}
			}),
			premise: premise,
		}
	}
	slices.SortFunc(items, func(a, b skeleton) int {
		return strings.Compare(a.key, b.key)
	})

	localIDs := make(map[ast.Variable]string)
	nextLocal := 0
	varName := func(variable ast.Variable) string {
		switch {
		case variable == u:
			return "#0"
		case variable == v:
			return "#1"
		case occurrences[variable] <= 1:
			return "_"
		}
		if name, ok := localIDs[variable]; ok {
			return name
		}
		name := fmt.Sprintf("$%d", nextLocal)
		nextLocal++
		localIDs[variable] = name
		return name
	}

	rendered := make([]string, len(items))
	for i, item := range items {
		rendered[i] = renderCanonicalTerm(item.premise, varName)
	}
	sort.Strings(rendered)
	return strings.Join(rendered, ", ")
}

func renderCanonicalTerm(term ast.Term, varName func(ast.Variable) string) string {
	switch typed := term.(type) {
	case ast.Variable:
		return varName(typed)
	case ast.Constant:
		return typed.String()
	case ast.ApplyFn:
		args := make([]string, len(typed.Args))
		for i, arg := range typed.Args {
			args[i] = renderCanonicalTerm(arg, varName)
		}
		return typed.Function.Symbol + "(" + strings.Join(args, ",") + ")"
	case ast.Atom:
		args := make([]string, len(typed.Args))
		for i, arg := range typed.Args {
			args[i] = renderCanonicalTerm(arg, varName)
		}
		return typed.Predicate.Symbol + "(" + strings.Join(args, ",") + ")"
	case ast.NegAtom:
		return "!" + renderCanonicalTerm(typed.Atom, varName)
	case ast.Eq:
		left := renderCanonicalTerm(typed.Left, varName)
		right := renderCanonicalTerm(typed.Right, varName)
		if right < left {
			left, right = right, left
		}
		return left + "=" + right
	case ast.Ineq:
		left := renderCanonicalTerm(typed.Left, varName)
		right := renderCanonicalTerm(typed.Right, varName)
		if right < left {
			left, right = right, left
		}
		return left + "!=" + right
	default:
		return term.String()
	}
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
			// Multiple occurrences in one clause (such as cycle detection
			// R(A, B), R(B, A)) need the all-pairs relation.
			return false
		}

		use := uses[0]
		if len(use.atom.Args) != 2 {
			return false
		}
		arg0, arg1 := use.atom.Args[0], use.atom.Args[1]
		var0, isVar0 := arg0.(ast.Variable)
		var1, isVar1 := arg1.(ast.Variable)

		eqClasses := buildEqClasses(clause.Premises, use.index)

		if use.neg {
			// A negated binary closure !R(X, Y) with two variable arguments
			// tests exact pairs unless at least one side is fixed to a constant.
			const0 := !isVar0 || eqClasses.hasConstant(var0)
			const1 := !isVar1 || eqClasses.hasConstant(var1)
			if !const0 && !const1 {
				return false
			}
			continue
		}

		if isVar0 && isVar1 && (var0 == var1 || eqClasses.same(var0, var1)) {
			// Self-reachability R(A, A) needs pairs across all nodes.
			return false
		}

		if isVar0 && isVar1 && varsCoupledInOtherPremises(clause.Premises, use.index, var0, var1) {
			return false
		}

		restricted0 := isArgRestricted(arg0, clause.Premises, use.index, eqClasses)
		restricted1 := isArgRestricted(arg1, clause.Premises, use.index, eqClasses)

		exported0, exported1 := true, true
		if clause.Transform == nil {
			headVars := termVars(clause.Head)
			exported0 = isVar0 && eqClasses.intersects(var0, headVars)
			exported1 = isVar1 && eqClasses.intersects(var1, headVars)
		}

		oneSidedFilter := restricted0 != restricted1
		projectedOut := !exported0 || !exported1
		if !oneSidedFilter && !projectedOut {
			return false
		}
	}

	return externalUses > 0
}

type varEqClasses struct {
	parent      map[ast.Variable]ast.Variable
	hasNonVar   map[ast.Variable]bool
	membersById map[ast.Variable][]ast.Variable
}

func buildEqClasses(premises []ast.Term, skipIdx int) varEqClasses {
	classes := varEqClasses{
		parent:      make(map[ast.Variable]ast.Variable),
		hasNonVar:   make(map[ast.Variable]bool),
		membersById: make(map[ast.Variable][]ast.Variable),
	}
	var find func(ast.Variable) ast.Variable
	find = func(v ast.Variable) ast.Variable {
		p, ok := classes.parent[v]
		if !ok {
			classes.parent[v] = v
			return v
		}
		if p != v {
			p = find(p)
			classes.parent[v] = p
		}
		return p
	}
	union := func(a, b ast.Variable) {
		ra, rb := find(a), find(b)
		if ra != rb {
			classes.parent[rb] = ra
		}
	}
	var nonVarVars []ast.Variable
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
		case okL && okR:
			union(left, right)
		case okL:
			find(left)
			nonVarVars = append(nonVarVars, left)
		case okR:
			find(right)
			nonVarVars = append(nonVarVars, right)
		}
	}
	for v := range classes.parent {
		root := find(v)
		classes.membersById[root] = append(classes.membersById[root], v)
	}
	for _, v := range nonVarVars {
		classes.hasNonVar[find(v)] = true
	}
	return classes
}

func (c varEqClasses) root(v ast.Variable) ast.Variable {
	p, ok := c.parent[v]
	if !ok {
		return v
	}
	for p != v {
		v = p
		p = c.parent[v]
	}
	return v
}

func (c varEqClasses) same(a, b ast.Variable) bool {
	return c.root(a) == c.root(b)
}

func (c varEqClasses) hasConstant(v ast.Variable) bool {
	return c.hasNonVar[c.root(v)]
}

func (c varEqClasses) members(v ast.Variable) []ast.Variable {
	root := c.root(v)
	if list, ok := c.membersById[root]; ok {
		return list
	}
	return []ast.Variable{v}
}

func (c varEqClasses) intersects(v ast.Variable, set map[ast.Variable]struct{}) bool {
	for _, member := range c.members(v) {
		if _, ok := set[member]; ok {
			return true
		}
	}
	return false
}

func isArgRestricted(arg ast.BaseTerm, premises []ast.Term, skipIdx int, eqClasses varEqClasses) bool {
	variable, ok := arg.(ast.Variable)
	if !ok {
		return true
	}
	if eqClasses.hasConstant(variable) {
		return true
	}
	members := eqClasses.members(variable)
	memberSet := make(map[ast.Variable]struct{}, len(members))
	for _, m := range members {
		memberSet[m] = struct{}{}
	}
	for i, premise := range premises {
		if i == skipIdx {
			continue
		}
		switch typed := premise.(type) {
		case ast.Atom, ast.NegAtom:
			for v := range termVars(typed) {
				if _, hit := memberSet[v]; hit {
					return true
				}
			}
		}
	}
	return false
}

func varsCoupledInOtherPremises(premises []ast.Term, skipIdx int, start, target ast.Variable) bool {
	adj := make(map[ast.Variable]map[ast.Variable]struct{})
	for i, premise := range premises {
		if i == skipIdx {
			continue
		}
		vars := termVars(premise)
		if len(vars) < 2 {
			continue
		}
		list := make([]ast.Variable, 0, len(vars))
		for v := range vars {
			list = append(list, v)
		}
		for a := 0; a < len(list); a++ {
			if adj[list[a]] == nil {
				adj[list[a]] = make(map[ast.Variable]struct{})
			}
			for b := a + 1; b < len(list); b++ {
				if adj[list[b]] == nil {
					adj[list[b]] = make(map[ast.Variable]struct{})
				}
				adj[list[a]][list[b]] = struct{}{}
				adj[list[b]][list[a]] = struct{}{}
			}
		}
	}
	if len(adj[start]) == 0 {
		return false
	}
	visited := map[ast.Variable]struct{}{start: {}}
	queue := []ast.Variable{start}
	for len(queue) > 0 {
		curr := queue[0]
		queue = queue[1:]
		for next := range adj[curr] {
			if next == target {
				return true
			}
			if _, seen := visited[next]; !seen {
				visited[next] = struct{}{}
				queue = append(queue, next)
			}
		}
	}
	return false
}

func premiseMentionsVar(premise ast.Term, target ast.Variable) bool {
	_, ok := termVars(premise)[target]
	return ok
}

func termVars(term ast.Term) map[ast.Variable]struct{} {
	vars := make(map[ast.Variable]struct{})
	addTermVars(term, vars)
	return vars
}

func addTermVars(term ast.Term, out map[ast.Variable]struct{}) {
	switch typed := term.(type) {
	case ast.Variable:
		out[typed] = struct{}{}
	case ast.ApplyFn:
		for _, arg := range typed.Args {
			addTermVars(arg, out)
		}
	case ast.Atom:
		for _, arg := range typed.Args {
			addTermVars(arg, out)
		}
	case ast.NegAtom:
		addTermVars(typed.Atom, out)
	case ast.Eq:
		addTermVars(typed.Left, out)
		addTermVars(typed.Right, out)
	case ast.Ineq:
		addTermVars(typed.Left, out)
		addTermVars(typed.Right, out)
	}
}

func countTermVars(term ast.Term, out map[ast.Variable]int) {
	switch typed := term.(type) {
	case ast.Variable:
		out[typed]++
	case ast.ApplyFn:
		for _, arg := range typed.Args {
			countTermVars(arg, out)
		}
	case ast.Atom:
		for _, arg := range typed.Args {
			countTermVars(arg, out)
		}
	case ast.NegAtom:
		countTermVars(typed.Atom, out)
	case ast.Eq:
		countTermVars(typed.Left, out)
		countTermVars(typed.Right, out)
	case ast.Ineq:
		countTermVars(typed.Left, out)
		countTermVars(typed.Right, out)
	}
}

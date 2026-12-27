package engine

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	mangleanalysis "codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/parse"
)

type demandDirection uint8

const (
	demandForward demandDirection = iota + 1
	demandBackward
)

type demandRulePlan struct {
	info          *mangleanalysis.ProgramInfo
	strata        []mangleanalysis.Nodeset
	predToStratum map[ast.PredicateSym]int
	private       *privateRulePlan
	rewritten     []string
}

type demandSeedSpec struct {
	isConst  bool
	constVal ast.Constant
	headVar  ast.Variable
	premises []ast.Term
}

type demandClosureRewrite struct {
	pred      ast.PredicateSym
	seedPred  ast.PredicateSym
	direction demandDirection
	edges     []closureEdgeSpec
	seeds     []demandSeedSpec
}

const maxAlphaEquivLocalVars = 8

// buildDemandRulePlan rewrites eligible rule-local unrestricted one-sided
// binary linear closures into demand-seeded closures. It returns nil if no
// closures are eligible or if re-analysis fails.
func buildDemandRulePlan(
	catalogView []parse.SourceUnit,
	unit parse.SourceUnit,
	info *mangleanalysis.ProgramInfo,
	strata []mangleanalysis.Nodeset,
	predToStratum map[ast.PredicateSym]int,
	schemaDecls map[ast.PredicateSym]ast.Decl,
	graph *catalogGraph,
	reportDecls []ast.Decl,
	expectSyms []ast.PredicateSym,
	logicalPrivate *privateRulePlan,
) *demandRulePlan {
	if info == nil || len(info.IdbPredicates) == 0 {
		return nil
	}

	hasInitialFact := make(map[ast.PredicateSym]struct{}, len(info.InitialFacts))
	for _, fact := range info.InitialFacts {
		hasInitialFact[fact.Predicate] = struct{}{}
	}
	reportedPreds := make(map[ast.PredicateSym]struct{}, len(reportDecls))
	for _, decl := range reportDecls {
		reportedPreds[decl.DeclaredAtom.Predicate] = struct{}{}
	}
	expectPreds := make(map[ast.PredicateSym]struct{}, len(expectSyms))
	for _, sym := range expectSyms {
		expectPreds[sym] = struct{}{}
	}

	usedPreds := collectAllKnownPredicates(info, schemaDecls)

	candidates := make([]ast.PredicateSym, 0, len(info.IdbPredicates))
	for pred := range info.IdbPredicates {
		if pred.Arity != 2 || pred.IsInternalPredicate() || strings.Contains(pred.Symbol, ".") {
			continue
		}
		if _, isCatalog := schemaDecls[pred]; isCatalog {
			continue
		}
		if graph != nil && graph.predToUnit[pred] != nil {
			continue
		}
		if _, hasFact := hasInitialFact[pred]; hasFact {
			continue
		}
		if _, reported := reportedPreds[pred]; reported {
			continue
		}
		if _, expected := expectPreds[pred]; expected {
			continue
		}
		if decl := info.Decls[pred]; decl != nil && !isPlainSharedDecl(decl, false) {
			continue
		}
		stratumIdx, ok := predToStratum[pred]
		if !ok || stratumIdx < 0 || stratumIdx >= len(strata) || len(strata[stratumIdx]) != 1 {
			continue
		}
		candidates = append(candidates, pred)
	}
	if len(candidates) == 0 {
		return nil
	}
	slices.SortFunc(candidates, comparePredicateSym)

	workingRules := slices.Clone(info.Rules)
	predDeps := buildPredDepGraph(workingRules)

	var rewrites []demandClosureRewrite
	rewrittenSet := make(map[ast.PredicateSym]struct{})
	rewrittenNames := make([]string, 0)

	for _, pred := range candidates {
		predClauses := clausesForHead(workingRules, pred)
		edges, ok := extractDemandClosureEdges(pred, predClauses)
		if !ok {
			continue
		}
		dir, seeds, ok := analyzeDemandForClosure(pred, workingRules, info, predDeps)
		if !ok {
			continue
		}
		seedPred := mintDemandSeedPredicate(pred, usedPreds)
		rw := demandClosureRewrite{
			pred:      pred,
			seedPred:  seedPred,
			direction: dir,
			edges:     edges,
			seeds:     seeds,
		}
		rewrites = append(rewrites, rw)
		rewrittenSet[pred] = struct{}{}
		rewrittenNames = append(rewrittenNames, pred.Symbol)

		workingRules = applyRewriteToRules(workingRules, rw)
		predDeps = buildPredDepGraph(workingRules)
	}

	if len(rewrites) == 0 {
		return nil
	}

	demandUnit := parse.SourceUnit{
		Decls:   slices.Clone(unit.Decls),
		Clauses: make([]ast.Clause, 0, len(unit.Clauses)+len(rewrites)*4),
	}
	for _, clause := range unit.Clauses {
		if _, replaced := rewrittenSet[clause.Head.Predicate]; replaced {
			continue
		}
		demandUnit.Clauses = append(demandUnit.Clauses, clause)
	}
	for _, rw := range rewrites {
		demandUnit.Decls = append(demandUnit.Decls, ast.NewSyntheticDeclFromSym(rw.seedPred))
		demandUnit.Clauses = append(demandUnit.Clauses, buildSeedClauses(rw)...)
		demandUnit.Clauses = append(demandUnit.Clauses, buildRewrittenClosureClauses(rw)...)
	}

	demandProgram := append(slices.Clone(catalogView), demandUnit)
	demandInfo, err := mangleanalysis.Analyze(demandProgram, nil)
	if err != nil {
		return nil
	}
	demandStrata, demandPredToStratum, err := mangleanalysis.Stratify(mangleanalysis.Program{
		EdbPredicates: demandInfo.EdbPredicates,
		IdbPredicates: demandInfo.IdbPredicates,
		Rules:         demandInfo.Rules,
	})
	if err != nil {
		return nil
	}
	demandPrivate, perr := buildPrivateRulePlan(demandInfo, demandStrata, expectSyms, graph)
	if perr != nil {
		return nil
	}
	if !privatePlansMatchSharedUnits(logicalPrivate, demandPrivate) {
		return nil
	}

	sort.Strings(rewrittenNames)
	return &demandRulePlan{
		info:          demandInfo,
		strata:        demandStrata,
		predToStratum: demandPredToStratum,
		private:       demandPrivate,
		rewritten:     rewrittenNames,
	}
}

func privatePlansMatchSharedUnits(logical, demand *privateRulePlan) bool {
	if (logical == nil) != (demand == nil) {
		return false
	}
	if logical == nil {
		return true
	}
	return slices.Equal(logical.directUnitIDs, demand.directUnitIDs) &&
		slices.Equal(logical.transitiveUnitIDs, demand.transitiveUnitIDs)
}

func collectAllKnownPredicates(info *mangleanalysis.ProgramInfo, schemaDecls map[ast.PredicateSym]ast.Decl) map[string]struct{} {
	used := make(map[string]struct{}, len(info.Decls)+len(schemaDecls))
	for sym := range info.Decls {
		used[sym.Symbol] = struct{}{}
	}
	for sym := range info.EdbPredicates {
		used[sym.Symbol] = struct{}{}
	}
	for sym := range info.IdbPredicates {
		used[sym.Symbol] = struct{}{}
	}
	for sym := range schemaDecls {
		used[sym.Symbol] = struct{}{}
	}
	return used
}

func mintDemandSeedPredicate(pred ast.PredicateSym, usedSymbols map[string]struct{}) ast.PredicateSym {
	var b strings.Builder
	b.WriteString("__demand_seed_")
	for i := 0; i < len(pred.Symbol); i++ {
		c := pred.Symbol[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	base := b.String()
	symbol := base + ast.InternalPredicateSuffix
	for suffix := 2; ; suffix++ {
		if _, exists := usedSymbols[symbol]; !exists {
			break
		}
		symbol = fmt.Sprintf("%s_%d%s", base, suffix, ast.InternalPredicateSuffix)
	}
	usedSymbols[symbol] = struct{}{}
	return ast.PredicateSym{Symbol: symbol, Arity: 1}
}

func clausesForHead(rules []ast.Clause, head ast.PredicateSym) []ast.Clause {
	var out []ast.Clause
	for _, clause := range rules {
		if clause.Head.Predicate == head {
			out = append(out, clause)
		}
	}
	return out
}

func buildPredDepGraph(rules []ast.Clause) map[ast.PredicateSym]map[ast.PredicateSym]struct{} {
	deps := make(map[ast.PredicateSym]map[ast.PredicateSym]struct{})
	for _, clause := range rules {
		head := clause.Head.Predicate
		if deps[head] == nil {
			deps[head] = make(map[ast.PredicateSym]struct{})
		}
		for _, premise := range clause.Premises {
			if pred, ok := premisePredicate(premise); ok {
				deps[head][pred] = struct{}{}
			}
		}
	}
	return deps
}

func dependsOnPred(deps map[ast.PredicateSym]map[ast.PredicateSym]struct{}, from, target ast.PredicateSym) bool {
	if from == target {
		return true
	}
	visited := map[ast.PredicateSym]struct{}{from: {}}
	stack := []ast.PredicateSym{from}
	for len(stack) > 0 {
		curr := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for next := range deps[curr] {
			if next == target {
				return true
			}
			if _, seen := visited[next]; !seen {
				visited[next] = struct{}{}
				stack = append(stack, next)
			}
		}
	}
	return false
}

func extractDemandClosureEdges(pred ast.PredicateSym, clauses []ast.Clause) ([]closureEdgeSpec, bool) {
	parsed, ok := parseBinaryClosureClauses(pred, clauses, false)
	if !ok || len(parsed.base) == 0 || (len(parsed.leftRec) == 0 && len(parsed.rightRec) == 0) {
		return nil, false
	}

	uniqueBase := make([]closureEdgeSpec, 0, len(parsed.base))
	for _, b := range parsed.base {
		if b.localCount > maxAlphaEquivLocalVars {
			return nil, false
		}
		if !slices.ContainsFunc(uniqueBase, func(existing closureEdgeSpec) bool {
			return edgesAlphaEquivalent(b, existing)
		}) {
			uniqueBase = append(uniqueBase, b)
		}
	}

	subsetMatched := func(need, pool []closureEdgeSpec) bool {
		for _, item := range need {
			if !slices.ContainsFunc(pool, func(cand closureEdgeSpec) bool {
				return edgesAlphaEquivalent(item, cand)
			}) {
				return false
			}
		}
		return true
	}
	if !subsetMatched(uniqueBase, parsed.leftRec) && !subsetMatched(uniqueBase, parsed.rightRec) {
		return nil, false
	}
	if !subsetMatched(parsed.leftRec, uniqueBase) || !subsetMatched(parsed.rightRec, uniqueBase) {
		return nil, false
	}

	return uniqueBase, true
}

func edgesAlphaEquivalent(a, b closureEdgeSpec) bool {
	if a.coarse != b.coarse || len(a.premises) != len(b.premises) || a.localCount != b.localCount {
		return false
	}
	fwd := map[ast.Variable]ast.Variable{a.u: b.u, a.v: b.v}
	rev := map[ast.Variable]ast.Variable{b.u: a.u, b.v: a.v}
	used := make([]bool, len(b.premises))
	return matchPremiseLists(a.premises, b.premises, 0, used, fwd, rev)
}

func matchPremiseLists(a, b []ast.Term, idx int, used []bool, fwd, rev map[ast.Variable]ast.Variable) bool {
	if idx == len(a) {
		return true
	}
	ta := a[idx]
	for j, tb := range b {
		if used[j] {
			continue
		}
		var aL, aR, bL, bR ast.BaseTerm
		symmetric := false
		switch pa := ta.(type) {
		case ast.Eq:
			pb, ok := tb.(ast.Eq)
			if !ok {
				continue
			}
			aL, aR, bL, bR, symmetric = pa.Left, pa.Right, pb.Left, pb.Right, true
		case ast.Ineq:
			pb, ok := tb.(ast.Ineq)
			if !ok {
				continue
			}
			aL, aR, bL, bR, symmetric = pa.Left, pa.Right, pb.Left, pb.Right, true
		}
		if symmetric {
			for _, swapped := range []bool{false, true} {
				fCopy := maps.Clone(fwd)
				rCopy := maps.Clone(rev)
				var matched bool
				if !swapped {
					matched = matchBaseTerm(aL, bL, fCopy, rCopy) && matchBaseTerm(aR, bR, fCopy, rCopy)
				} else {
					matched = matchBaseTerm(aL, bR, fCopy, rCopy) && matchBaseTerm(aR, bL, fCopy, rCopy)
				}
				if matched {
					used[j] = true
					if matchPremiseLists(a, b, idx+1, used, fCopy, rCopy) {
						return true
					}
					used[j] = false
				}
			}
			continue
		}
		fCopy := maps.Clone(fwd)
		rCopy := maps.Clone(rev)
		if matchNonSymmetricTerm(ta, tb, fCopy, rCopy) {
			used[j] = true
			if matchPremiseLists(a, b, idx+1, used, fCopy, rCopy) {
				return true
			}
			used[j] = false
		}
	}
	return false
}

func matchNonSymmetricTerm(a, b ast.Term, fwd, rev map[ast.Variable]ast.Variable) bool {
	switch pa := a.(type) {
	case ast.Atom:
		pb, ok := b.(ast.Atom)
		if !ok || pa.Predicate != pb.Predicate || len(pa.Args) != len(pb.Args) {
			return false
		}
		for i := range pa.Args {
			if !matchBaseTerm(pa.Args[i], pb.Args[i], fwd, rev) {
				return false
			}
		}
		return true
	case ast.NegAtom:
		pb, ok := b.(ast.NegAtom)
		if !ok {
			return false
		}
		return matchNonSymmetricTerm(pa.Atom, pb.Atom, fwd, rev)
	default:
		return false
	}
}

func matchBaseTerm(a, b ast.BaseTerm, fwd, rev map[ast.Variable]ast.Variable) bool {
	switch ba := a.(type) {
	case ast.Variable:
		bb, ok := b.(ast.Variable)
		if !ok {
			return false
		}
		if isWildcard(ba) || isWildcard(bb) {
			return isWildcard(ba) && isWildcard(bb)
		}
		if mapped, exists := fwd[ba]; exists {
			return mapped == bb
		}
		if _, used := rev[bb]; used {
			return false
		}
		fwd[ba] = bb
		rev[bb] = ba
		return true
	case ast.Constant:
		bb, ok := b.(ast.Constant)
		return ok && ba.Equals(bb)
	case ast.ApplyFn:
		bb, ok := b.(ast.ApplyFn)
		if !ok || ba.Function != bb.Function || len(ba.Args) != len(bb.Args) {
			return false
		}
		for i := range ba.Args {
			if !matchBaseTerm(ba.Args[i], bb.Args[i], fwd, rev) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

type externalClosureUse struct {
	clause ast.Clause
	index  int
	atom   ast.Atom
}

func analyzeDemandForClosure(
	pred ast.PredicateSym,
	rules []ast.Clause,
	info *mangleanalysis.ProgramInfo,
	predDeps map[ast.PredicateSym]map[ast.PredicateSym]struct{},
) (demandDirection, []demandSeedSpec, bool) {
	var uses []externalClosureUse
	for _, clause := range rules {
		if clause.Head.Predicate == pred {
			continue
		}
		var clauseUses []externalClosureUse
		for i, premise := range clause.Premises {
			switch typed := premise.(type) {
			case ast.Atom:
				if typed.Predicate == pred {
					clauseUses = append(clauseUses, externalClosureUse{clause: clause, index: i, atom: typed})
				}
			case ast.NegAtom:
				if typed.Atom.Predicate == pred {
					clauseUses = append(clauseUses, externalClosureUse{clause: clause, index: i, atom: typed.Atom})
				}
			case ast.TemporalAtom:
				if typed.Atom.Predicate == pred {
					return 0, nil, false
				}
			case ast.TemporalLiteral:
				if p, ok := premisePredicate(typed); ok && p == pred {
					return 0, nil, false
				}
			}
		}
		if len(clauseUses) == 0 {
			continue
		}
		if len(clauseUses) > 1 || clause.Transform != nil || clause.HeadTime != nil {
			return 0, nil, false
		}
		if len(clauseUses[0].atom.Args) != 2 {
			return 0, nil, false
		}
		uses = append(uses, clauseUses[0])
	}
	if len(uses) == 0 {
		return 0, nil, false
	}

	forwardSeeds, forwardOK := extractAllSeedsForSide(uses, 0, pred, info, predDeps)
	backwardSeeds, backwardOK := extractAllSeedsForSide(uses, 1, pred, info, predDeps)

	switch {
	case forwardOK && !backwardOK:
		return demandForward, forwardSeeds, true
	case !forwardOK && backwardOK:
		return demandBackward, backwardSeeds, true
	case forwardOK && backwardOK:
		if preferBackwardSeeds(forwardSeeds, backwardSeeds, info) {
			return demandBackward, backwardSeeds, true
		}
		return demandForward, forwardSeeds, true
	default:
		return 0, nil, false
	}
}

func preferBackwardSeeds(forwardSeeds, backwardSeeds []demandSeedSpec, info *mangleanalysis.ProgramInfo) bool {
	fwdMin, fwdSum := seedGroupSelectivity(forwardSeeds, info)
	bwdMin, bwdSum := seedGroupSelectivity(backwardSeeds, info)
	if bwdMin != fwdMin {
		return bwdMin > fwdMin
	}
	return bwdSum > fwdSum
}

func seedGroupSelectivity(seeds []demandSeedSpec, info *mangleanalysis.ProgramInfo) (minTier, sumTier int) {
	if len(seeds) == 0 {
		return 0, 0
	}
	minTier = seedSelectivityTier(seeds[0], info)
	sumTier = minTier
	for _, s := range seeds[1:] {
		tier := seedSelectivityTier(s, info)
		if tier < minTier {
			minTier = tier
		}
		sumTier += tier
	}
	return minTier, sumTier
}

func seedSelectivityTier(seed demandSeedSpec, info *mangleanalysis.ProgramInfo) int {
	if seed.isConst {
		return 4
	}
	if len(seed.premises) != 1 {
		return 3
	}
	atom, ok := seed.premises[0].(ast.Atom)
	if !ok {
		return 3
	}
	if info != nil {
		if _, isIDB := info.IdbPredicates[atom.Predicate]; isIDB {
			return 3
		}
	}
	seenVars := make(map[ast.Variable]struct{}, len(atom.Args))
	for _, arg := range atom.Args {
		switch typed := arg.(type) {
		case ast.Variable:
			if isWildcard(typed) {
				continue
			}
			if _, dup := seenVars[typed]; dup {
				return 3
			}
			seenVars[typed] = struct{}{}
		default:
			return 3
		}
	}
	return 2
}

func extractAllSeedsForSide(
	uses []externalClosureUse,
	side int,
	targetPred ast.PredicateSym,
	info *mangleanalysis.ProgramInfo,
	predDeps map[ast.PredicateSym]map[ast.PredicateSym]struct{},
) ([]demandSeedSpec, bool) {
	seeds := make([]demandSeedSpec, 0, len(uses))
	for _, use := range uses {
		boundArg := use.atom.Args[side]
		otherArg := use.atom.Args[1-side]
		spec, ok := extractSeedForUse(use.clause, use.index, boundArg, otherArg, targetPred, info, predDeps)
		if !ok {
			return nil, false
		}
		seeds = append(seeds, spec)
	}
	return seeds, true
}

func extractSeedForUse(
	clause ast.Clause,
	useIdx int,
	boundArg ast.BaseTerm,
	otherArg ast.BaseTerm,
	targetPred ast.PredicateSym,
	info *mangleanalysis.ProgramInfo,
	predDeps map[ast.PredicateSym]map[ast.PredicateSym]struct{},
) (demandSeedSpec, bool) {
	if c, ok := boundArg.(ast.Constant); ok {
		return demandSeedSpec{isConst: true, constVal: c}, true
	}
	boundVar, ok := nonWildcardVar(boundArg)
	if !ok {
		return demandSeedSpec{}, false
	}
	if _, c, hasConst := eqClass(boundVar, clause.Premises, useIdx); hasConst {
		return demandSeedSpec{isConst: true, constVal: c}, true
	}

	kinds := make([]premiseKind, len(clause.Premises))
	for i, premise := range clause.Premises {
		if i == useIdx {
			continue
		}
		kinds[i] = classifySeedPremise(premise, targetPred, info, predDeps)
	}

	otherVar, hasOther := nonWildcardVar(otherArg)
	if hasOther && otherVar == boundVar {
		hasOther = false
	}

	if hasOther {
		if spec, ok := buildSeedSpec(clause.Premises, kinds, boundVar, otherVar, true); ok {
			return spec, true
		}
	}
	return buildSeedSpec(clause.Premises, kinds, boundVar, ast.Variable{}, false)
}

func classifySeedPremise(
	premise ast.Term,
	targetPred ast.PredicateSym,
	info *mangleanalysis.ProgramInfo,
	predDeps map[ast.PredicateSym]map[ast.PredicateSym]struct{},
) premiseKind {
	kind := classifyPremise(premise, info)
	if kind == premiseBarrier {
		return premiseBarrier
	}
	if kind == premiseFilter && hasWildcardTerm(premise) {
		return premiseBarrier
	}
	if pred, ok := premisePredicate(premise); ok {
		if pred == globSym || pred == notGlobSym || dependsOnPred(predDeps, pred, targetPred) {
			return premiseBarrier
		}
		if info != nil {
			if decl := info.Decls[pred]; decl != nil && decl.IsMaybeTemporal() {
				return premiseBarrier
			}
		}
	}
	return kind
}

func buildSeedSpec(
	premises []ast.Term,
	kinds []premiseKind,
	boundVar ast.Variable,
	avoidVar ast.Variable,
	avoidOther bool,
) (demandSeedSpec, bool) {
	componentVars := map[ast.Variable]bool{boundVar: true}
	selected := make([]bool, len(premises))
	selectedCount := 0
	for changed := true; changed; {
		changed = false
		for i, premise := range premises {
			if kinds[i] != premisePositive || selected[i] {
				continue
			}
			vars := termVars(premise)
			if (avoidOther && vars[avoidVar]) || !mapIntersects(vars, componentVars) {
				continue
			}
			selected[i] = true
			selectedCount++
			for v := range vars {
				if !componentVars[v] {
					componentVars[v] = true
					changed = true
				}
			}
		}
	}
	if selectedCount == 0 {
		return demandSeedSpec{}, false
	}

	out := make([]ast.Term, 0, len(premises))
	for i, premise := range premises {
		if selected[i] {
			out = append(out, premise)
		}
	}
	for i, premise := range premises {
		if kinds[i] != premiseFilter {
			continue
		}
		vars := termVars(premise)
		if len(vars) > 0 && allVarsInMap(vars, componentVars) {
			out = append(out, premise)
		}
	}

	return demandSeedSpec{
		headVar:  boundVar,
		premises: out,
	}, true
}

func allVarsInMap(vars, bound map[ast.Variable]bool) bool {
	for v := range vars {
		if !bound[v] {
			return false
		}
	}
	return true
}

func hasWildcardTerm(term ast.Term) bool {
	vars := make(map[ast.Variable]bool)
	ast.AddVars(term, vars)
	return vars[ast.Variable{Symbol: "_"}]
}

type singleVarSubst struct {
	from ast.Variable
	to   ast.Variable
}

func (s singleVarSubst) Get(v ast.Variable) ast.BaseTerm {
	if v == s.from {
		return s.to
	}
	return v
}

func buildSeedClauses(rw demandClosureRewrite) []ast.Clause {
	clauses := make([]ast.Clause, 0, len(rw.seeds))
	seen := make(map[string]struct{}, len(rw.seeds))
	for _, seed := range rw.seeds {
		var clause ast.Clause
		if seed.isConst {
			clause = ast.Clause{
				Head: ast.Atom{Predicate: rw.seedPred, Args: []ast.BaseTerm{seed.constVal}},
			}
		} else {
			clause = ast.Clause{
				Head:     ast.Atom{Predicate: rw.seedPred, Args: []ast.BaseTerm{seed.headVar}},
				Premises: slices.Clone(seed.premises),
			}
		}
		key := clause.String()
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		clauses = append(clauses, clause)
	}
	return clauses
}

func buildRewrittenClosureClauses(rw demandClosureRewrite) []ast.Clause {
	clauses := make([]ast.Clause, 0, len(rw.edges)*2)
	for _, edge := range rw.edges {
		headA, headB := edge.u, edge.v
		head := ast.Atom{Predicate: rw.pred, Args: []ast.BaseTerm{headA, headB}}

		usedVars := map[ast.Variable]bool{headA: true, headB: true}
		for _, premise := range edge.premises {
			ast.AddVars(premise, usedVars)
		}
		mid := ast.FreshVariable(usedVars)

		seedVar := headB
		recArgs := []ast.BaseTerm{mid, headB}
		if rw.direction == demandForward {
			seedVar = headA
			recArgs = []ast.BaseTerm{headA, mid}
		}

		basePremises := make([]ast.Term, 0, 1+len(edge.premises))
		basePremises = append(basePremises, ast.Atom{Predicate: rw.seedPred, Args: []ast.BaseTerm{seedVar}})
		basePremises = append(basePremises, edge.premises...)
		clauses = append(clauses, ast.Clause{Head: head, Premises: basePremises})

		subst := singleVarSubst{from: seedVar, to: mid}
		recPremises := make([]ast.Term, 0, 1+len(edge.premises))
		recPremises = append(recPremises, ast.Atom{Predicate: rw.pred, Args: recArgs})
		for _, premise := range edge.premises {
			recPremises = append(recPremises, premise.ApplySubst(subst))
		}
		clauses = append(clauses, ast.Clause{Head: head, Premises: recPremises})
	}
	return clauses
}

func applyRewriteToRules(rules []ast.Clause, rw demandClosureRewrite) []ast.Clause {
	out := make([]ast.Clause, 0, len(rules)+len(rw.seeds)+len(rw.edges)*2)
	for _, clause := range rules {
		if clause.Head.Predicate == rw.pred {
			continue
		}
		out = append(out, clause)
	}
	for _, seedClause := range buildSeedClauses(rw) {
		if len(seedClause.Premises) > 0 {
			out = append(out, seedClause)
		}
	}
	out = append(out, buildRewrittenClosureClauses(rw)...)
	return out
}

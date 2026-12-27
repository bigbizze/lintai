package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	mangleanalysis "codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"codeberg.org/TauCeti/mangle-go/parse"
)

type catalogSCCUnit struct {
	id            string
	preds         []ast.PredicateSym
	predSet       map[ast.PredicateSym]struct{}
	info          *mangleanalysis.ProgramInfo
	strata        []mangleanalysis.Nodeset
	predToStratum map[ast.PredicateSym]int
	recursive     bool
	baseDeps      map[ast.PredicateSym]struct{}
	unitDeps      []string
	virtual       bool
	virtualDef    *virtualClosureDef
}

type catalogGraph struct {
	units           map[string]*catalogSCCUnit
	predToUnit      map[ast.PredicateSym]*catalogSCCUnit
	virtualClosures map[ast.PredicateSym]virtualClosureDef
	virtualUnits    map[string]*catalogSCCUnit
}

func virtualUnitID(ordinaryUnitID string) string {
	return "virtual:" + ordinaryUnitID
}

func (g *catalogGraph) unitByID(id string) *catalogSCCUnit {
	if g == nil {
		return nil
	}
	if u, ok := g.units[id]; ok {
		return u
	}
	if g.virtualUnits != nil {
		return g.virtualUnits[id]
	}
	return nil
}

func premisePredicate(premise ast.Term) (ast.PredicateSym, bool) {
	switch typed := premise.(type) {
	case ast.Atom:
		return typed.Predicate, true
	case ast.NegAtom:
		return typed.Atom.Predicate, true
	default:
		return ast.PredicateSym{}, false
	}
}

func isPlainSharedDecl(decl *ast.Decl, extensional bool) bool {
	if decl == nil {
		return false
	}
	return decl.IsExtensional() == extensional &&
		!decl.IsExternal() &&
		!decl.DeferredPredicate() &&
		!decl.IsTemporal() &&
		!decl.IsMaybeTemporal() &&
		len(decl.Modes()) == 0 &&
		!declHasFunDepsOrMerge(decl)
}

func declHasFunDepsOrMerge(decl *ast.Decl) bool {
	for _, descr := range decl.Descr {
		if descr.Predicate.Symbol == ast.DescrFunDep || descr.Predicate.Symbol == ast.DescrMergePredicate {
			return true
		}
	}
	return false
}

func formatUnitID(preds []ast.PredicateSym) string {
	parts := make([]string, len(preds))
	for i, p := range preds {
		parts[i] = fmt.Sprintf("%s/%d", p.Symbol, p.Arity)
	}
	return strings.Join(parts, ",")
}

func buildCatalogGraph(sources []parse.SourceUnit, schemaDecls map[ast.PredicateSym]ast.Decl) *catalogGraph {
	empty := &catalogGraph{
		units:      make(map[string]*catalogSCCUnit),
		predToUnit: make(map[ast.PredicateSym]*catalogSCCUnit),
	}
	info, err := mangleanalysis.Analyze(sources, nil)
	if err != nil || info == nil || len(info.IdbPredicates) == 0 {
		return empty
	}
	strata, predToStratum, err := mangleanalysis.Stratify(mangleanalysis.Program{
		EdbPredicates: info.EdbPredicates,
		IdbPredicates: info.IdbPredicates,
		Rules:         info.Rules,
	})
	if err != nil {
		return empty
	}

	initialFactPreds := make(map[ast.PredicateSym]struct{}, len(info.InitialFacts))
	for _, fact := range info.InitialFacts {
		initialFactPreds[fact.Predicate] = struct{}{}
	}

	clausesByStratum := make([][]ast.Clause, len(strata))
	for _, clause := range info.Rules {
		if s, ok := predToStratum[clause.Head.Predicate]; ok {
			clausesByStratum[s] = append(clausesByStratum[s], clause)
		}
	}

	eligible := make([]bool, len(strata))
	stratumUnitID := make([]string, len(strata))

	for s, nodeset := range strata {
		clauses := clausesByStratum[s]
		if len(nodeset) == 0 || len(clauses) == 0 {
			continue
		}

		isEligible := true
		for p := range nodeset {
			if p.IsInternalPredicate() {
				isEligible = false
				break
			}
			if _, hasInit := initialFactPreds[p]; hasInit {
				isEligible = false
				break
			}
			schemaDecl, ok := schemaDecls[p]
			if !ok || schemaDecl.IsExtensional() || strings.HasPrefix(p.Symbol, "lintai.") {
				isEligible = false
				break
			}
			if !isPlainSharedDecl(info.Decls[p], false) {
				isEligible = false
				break
			}
		}
		if !isEligible {
			continue
		}

		baseDeps := make(map[ast.PredicateSym]struct{})
		unitEDB := make(map[ast.PredicateSym]struct{})
		directUnitDepSet := make(map[string]struct{})
		recursive := len(nodeset) > 1

		for _, clause := range clauses {
			if clause.HeadTime != nil || clause.Transform != nil {
				isEligible = false
				break
			}
			if checkClausePureTimeFunctions(clause) != nil {
				isEligible = false
				break
			}
			for _, premise := range clause.Premises {
				pred, ok := premisePredicate(premise)
				if !ok {
					switch premise.(type) {
					case ast.Eq, ast.Ineq:
						continue
					default:
						isEligible = false
					}
					break
				}
				if pred.IsBuiltin() {
					continue
				}
				if isExternalPredicate(info, pred) || strings.HasPrefix(pred.Symbol, "lintai.") {
					isEligible = false
					break
				}
				if _, hasInit := initialFactPreds[pred]; hasInit {
					isEligible = false
					break
				}
				if _, isIDB := info.IdbPredicates[pred]; isIDB {
					depStratum, ok := predToStratum[pred]
					if !ok {
						isEligible = false
						break
					}
					if depStratum == s {
						recursive = true
						continue
					}
					if !eligible[depStratum] {
						isEligible = false
						break
					}
					directUnitDepSet[stratumUnitID[depStratum]] = struct{}{}
					unitEDB[pred] = struct{}{}
					continue
				}
				if _, isEDB := info.EdbPredicates[pred]; isEDB {
					schemaDecl, ok := schemaDecls[pred]
					if !ok || !schemaDecl.IsExtensional() || strings.HasPrefix(pred.Symbol, "lintai.") {
						isEligible = false
						break
					}
					if !isPlainSharedDecl(info.Decls[pred], true) {
						isEligible = false
						break
					}
					baseDeps[pred] = struct{}{}
					unitEDB[pred] = struct{}{}
					continue
				}
				isEligible = false
				break
			}
			if !isEligible {
				break
			}
		}
		if !isEligible {
			continue
		}

		preds := make([]ast.PredicateSym, 0, len(nodeset))
		predSet := make(map[ast.PredicateSym]struct{}, len(nodeset))
		unitPredToStratum := make(map[ast.PredicateSym]int, len(nodeset))
		unitNodeset := make(mangleanalysis.Nodeset, len(nodeset))
		unitDecls := make(map[ast.PredicateSym]*ast.Decl, len(nodeset)+len(unitEDB))
		for p := range nodeset {
			preds = append(preds, p)
			predSet[p] = struct{}{}
			unitPredToStratum[p] = 0
			unitNodeset[p] = struct{}{}
			unitDecls[p] = info.Decls[p]
		}
		slices.SortFunc(preds, comparePredicateSym)
		for e := range unitEDB {
			unitDecls[e] = info.Decls[e]
		}

		unitDeps := make([]string, 0, len(directUnitDepSet))
		for depID := range directUnitDepSet {
			unitDeps = append(unitDeps, depID)
		}
		slices.Sort(unitDeps)

		unitID := formatUnitID(preds)
		unit := &catalogSCCUnit{
			id:      unitID,
			preds:   preds,
			predSet: predSet,
			info: &mangleanalysis.ProgramInfo{
				EdbPredicates: unitEDB,
				IdbPredicates: predSet,
				Rules:         slices.Clone(clauses),
				Decls:         unitDecls,
			},
			strata:        []mangleanalysis.Nodeset{unitNodeset},
			predToStratum: unitPredToStratum,
			recursive:     recursive,
			baseDeps:      baseDeps,
			unitDeps:      unitDeps,
		}
		eligible[s] = true
		stratumUnitID[s] = unitID
		empty.units[unitID] = unit
		for p := range predSet {
			empty.predToUnit[p] = unit
		}
	}

	if defs := recognizeVirtualClosures(empty, prototypeVirtualClosures); len(defs) > 0 {
		empty.virtualClosures = defs
		empty.virtualUnits = make(map[string]*catalogSCCUnit, len(defs))
		for _, def := range defs {
			orig := empty.units[def.unitID]
			if orig == nil {
				continue
			}
			defCopy := def
			vID := virtualUnitID(orig.id)
			empty.virtualUnits[vID] = &catalogSCCUnit{
				id:         vID,
				preds:      orig.preds,
				predSet:    orig.predSet,
				info:       orig.info,
				recursive:  true,
				baseDeps:   orig.baseDeps,
				unitDeps:   orig.unitDeps,
				virtual:    true,
				virtualDef: &defCopy,
			}
		}
	}

	return empty
}

func topoSortUnits(graph *catalogGraph, demanded map[string]struct{}) []string {
	inDegree := make(map[string]int, len(demanded))
	dependents := make(map[string][]string, len(demanded))
	for id := range demanded {
		inDegree[id] = 0
	}
	for id := range demanded {
		u := graph.unitByID(id)
		for _, depID := range u.unitDeps {
			if _, ok := demanded[depID]; ok {
				inDegree[id]++
				dependents[depID] = append(dependents[depID], id)
			}
		}
	}
	ready := make([]string, 0, len(demanded))
	for id, deg := range inDegree {
		if deg == 0 {
			ready = append(ready, id)
		}
	}
	slices.Sort(ready)
	order := make([]string, 0, len(demanded))
	for len(ready) > 0 {
		curr := ready[0]
		ready = ready[1:]
		order = append(order, curr)
		for _, next := range dependents[curr] {
			inDegree[next]--
			if inDegree[next] == 0 {
				idx, _ := slices.BinarySearch(ready, next)
				ready = slices.Insert(ready, idx, next)
			}
		}
	}
	return order
}

type catalogUnitRun struct {
	unit        *catalogSCCUnit
	deps        []*catalogUnitRun
	consumerIDs []string
	done        chan struct{}

	// Written once by this unit's goroutine before close(done).
	status       string
	rootCauseID  string
	rootCauseErr error
	counts       map[ast.PredicateSym]int
	elapsed      *time.Duration

	// Store lifetime guarded by storeMu.
	storeMu        sync.Mutex
	store          factstore.ReadOnlyFactStore
	graph          *virtualGraph
	remainingUsers int
	released       bool
	onReleased     func(unitID string)
}

func (u *catalogUnitRun) publishStore(store factstore.ReadOnlyFactStore) {
	u.storeMu.Lock()
	if !u.released {
		u.store = store
	}
	u.storeMu.Unlock()
}

func (u *catalogUnitRun) loadStore() factstore.ReadOnlyFactStore {
	u.storeMu.Lock()
	s := u.store
	u.storeMu.Unlock()
	return s
}

func (u *catalogUnitRun) publishGraph(g *virtualGraph) {
	u.storeMu.Lock()
	if !u.released {
		u.graph = g
	}
	u.storeMu.Unlock()
}

func (u *catalogUnitRun) loadGraph() *virtualGraph {
	u.storeMu.Lock()
	g := u.graph
	u.storeMu.Unlock()
	return g
}

func (u *catalogUnitRun) releaseUser() {
	notify := false
	u.storeMu.Lock()
	u.remainingUsers--
	if u.remainingUsers <= 0 && !u.released {
		u.released = true
		u.store = nil
		u.graph = nil
		notify = u.onReleased != nil
	}
	u.storeMu.Unlock()
	if notify {
		u.onReleased(u.unit.id)
	}
}

type consumerRulePlan struct {
	transitiveDeps []*catalogUnitRun
	heldDeps       []*catalogUnitRun
}

type sharedPlan struct {
	units            []*catalogUnitRun
	consumerPlans    map[int]consumerRulePlan
	independentRules []int
	consumerRules    []int
}

type consumerSharedInput struct {
	store       factstore.ReadOnlyFactStore
	graph       *virtualGraph
	virtual     bool
	orientation virtualClosureOrientation
	predicates  map[ast.PredicateSym]struct{}
	counts      map[ast.PredicateSym]int
}

type plannedStratumMeta struct {
	shared       bool
	sharedUnitID string
	recursive    bool
	predicates   []ast.PredicateSym // sorted non-internal predicates when shared == true
	physIdx      int                // index into private strata when shared == false
}

type privateRulePlan struct {
	info              *mangleanalysis.ProgramInfo
	strata            []mangleanalysis.Nodeset
	predToStratum     map[ast.PredicateSym]int
	stratumLayout     []plannedStratumMeta
	directUnitIDs     []string // sorted
	transitiveUnitIDs []string // topological order; used for budget & explain
	sharedPredicates  map[ast.PredicateSym]struct{}
	virtualPredicates map[ast.PredicateSym]struct{}
}

func buildPrivateRulePlan(
	info *mangleanalysis.ProgramInfo,
	strata []mangleanalysis.Nodeset,
	expectSyms []ast.PredicateSym,
	graph *catalogGraph,
	virtualSyms map[ast.PredicateSym]struct{},
) (*privateRulePlan, *phaseError) {
	if graph == nil || len(graph.units) == 0 || info == nil {
		return nil, nil
	}

	unitForPred := func(pred ast.PredicateSym) (*catalogSCCUnit, bool) {
		u, isShared := graph.predToUnit[pred]
		if !isShared {
			return nil, false
		}
		if _, isVirt := virtualSyms[pred]; isVirt {
			if vu := graph.virtualUnits[virtualUnitID(u.id)]; vu != nil {
				return vu, true
			}
		}
		return u, true
	}

	directUnitSet := make(map[string]struct{})
	for _, clause := range info.Rules {
		if _, isShared := graph.predToUnit[clause.Head.Predicate]; isShared {
			continue
		}
		for _, premise := range clause.Premises {
			pred, ok := premisePredicate(premise)
			if !ok {
				continue
			}
			if u, isShared := unitForPred(pred); isShared {
				directUnitSet[u.id] = struct{}{}
			}
		}
	}
	for _, sym := range expectSyms {
		if u, isShared := unitForPred(sym); isShared {
			directUnitSet[u.id] = struct{}{}
		}
	}
	if len(directUnitSet) == 0 {
		return nil, nil
	}

	directUnitIDs := make([]string, 0, len(directUnitSet))
	stack := make([]string, 0, len(directUnitSet))
	for id := range directUnitSet {
		directUnitIDs = append(directUnitIDs, id)
		stack = append(stack, id)
	}
	slices.Sort(directUnitIDs)

	transitiveUnitSet := make(map[string]struct{}, len(directUnitSet))
	for len(stack) > 0 {
		curr := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if _, seen := transitiveUnitSet[curr]; seen {
			continue
		}
		u := graph.unitByID(curr)
		if u == nil {
			return nil, failPhase("program_analysis", "catalog graph references unknown unit %q", curr)
		}
		transitiveUnitSet[curr] = struct{}{}
		stack = append(stack, u.unitDeps...)
	}

	transitiveUnitIDs := topoSortUnits(graph, transitiveUnitSet)
	if len(transitiveUnitIDs) != len(transitiveUnitSet) {
		return nil, failPhase("program_analysis", "catalog unit dependency graph contains a cycle")
	}

	sharedPredicates := make(map[ast.PredicateSym]struct{})
	var virtualPredicates map[ast.PredicateSym]struct{}
	predToUnit := make(map[ast.PredicateSym]*catalogSCCUnit)
	for _, id := range transitiveUnitIDs {
		u := graph.unitByID(id)
		for sym := range u.predSet {
			if _, needed := info.IdbPredicates[sym]; !needed {
				continue
			}
			sharedPredicates[sym] = struct{}{}
			predToUnit[sym] = u
			if u.virtual {
				if virtualPredicates == nil {
					virtualPredicates = make(map[ast.PredicateSym]struct{})
				}
				virtualPredicates[sym] = struct{}{}
			}
		}
	}
	if len(sharedPredicates) == 0 {
		return nil, nil
	}

	physStrata := make([]mangleanalysis.Nodeset, 0, len(strata))
	physPredToStratum := make(map[ast.PredicateSym]int, len(info.IdbPredicates))
	stratumLayout := make([]plannedStratumMeta, len(strata))

	for origIdx, nodeset := range strata {
		sharedCount := 0
		sharedUnitID := ""
		recursive := len(nodeset) > 1
		for sym := range nodeset {
			u, isShared := predToUnit[sym]
			if !isShared {
				continue
			}
			sharedCount++
			if sharedUnitID == "" {
				sharedUnitID = u.id
			} else if sharedUnitID != u.id {
				return nil, failPhase("program_analysis", "stratum mixes distinct catalog units %s and %s", sharedUnitID, u.id)
			}
			if u.recursive {
				recursive = true
			}
		}
		if sharedCount == 0 {
			physIdx := len(physStrata)
			physStrata = append(physStrata, nodeset)
			for sym := range nodeset {
				physPredToStratum[sym] = physIdx
			}
			stratumLayout[origIdx] = plannedStratumMeta{
				shared:  false,
				physIdx: physIdx,
			}
			continue
		}
		if sharedCount != len(nodeset) {
			return nil, failPhase("program_analysis", "stratum mixes shared catalog unit %s with private predicates", sharedUnitID)
		}
		preds := make([]ast.PredicateSym, 0, len(nodeset))
		for sym := range nodeset {
			if !sym.IsInternalPredicate() {
				preds = append(preds, sym)
			}
		}
		slices.SortFunc(preds, comparePredicateSym)
		stratumLayout[origIdx] = plannedStratumMeta{
			shared:       true,
			sharedUnitID: sharedUnitID,
			recursive:    recursive,
			predicates:   preds,
		}
	}

	physIDB := make(map[ast.PredicateSym]struct{}, len(info.IdbPredicates))
	for sym := range info.IdbPredicates {
		if _, isShared := sharedPredicates[sym]; !isShared {
			physIDB[sym] = struct{}{}
		}
	}
	physEDB := make(map[ast.PredicateSym]struct{}, len(info.EdbPredicates)+len(sharedPredicates))
	for sym := range info.EdbPredicates {
		physEDB[sym] = struct{}{}
	}
	for sym := range sharedPredicates {
		physEDB[sym] = struct{}{}
	}
	physRules := make([]ast.Clause, 0, len(info.Rules))
	for _, clause := range info.Rules {
		if _, isShared := sharedPredicates[clause.Head.Predicate]; !isShared {
			physRules = append(physRules, clause)
		}
	}

	copied := *info
	copied.IdbPredicates = physIDB
	copied.EdbPredicates = physEDB
	copied.Rules = physRules

	return &privateRulePlan{
		info:              &copied,
		strata:            physStrata,
		predToStratum:     physPredToStratum,
		stratumLayout:     stratumLayout,
		directUnitIDs:     directUnitIDs,
		transitiveUnitIDs: transitiveUnitIDs,
		sharedPredicates:  sharedPredicates,
		virtualPredicates: virtualPredicates,
	}, nil
}

func planSharedEvaluations(
	jobs []*ruleRecord,
	producers producerCatalog,
	explain bool,
	hooks testHooks,
) sharedPlan {
	plan := sharedPlan{
		consumerPlans:    make(map[int]consumerRulePlan),
		independentRules: make([]int, 0, len(jobs)),
	}
	graph := producers.graph
	if hooks.disableSharedPrelude || len(jobs) == 0 || graph == nil || len(graph.units) == 0 {
		for i := range jobs {
			plan.independentRules = append(plan.independentRules, i)
		}
		return plan
	}

	demandedUnits := make(map[string]struct{})
	unitConsumers := make(map[string]map[string]struct{})

	for jobIdx, rule := range jobs {
		if rule == nil || rule.plan == nil || rule.plan.private == nil || len(rule.plan.private.directUnitIDs) == 0 {
			plan.independentRules = append(plan.independentRules, jobIdx)
			continue
		}
		for _, id := range rule.plan.private.transitiveUnitIDs {
			demandedUnits[id] = struct{}{}
			if unitConsumers[id] == nil {
				unitConsumers[id] = make(map[string]struct{})
			}
			unitConsumers[id][rule.metadata.ID] = struct{}{}
		}
		plan.consumerRules = append(plan.consumerRules, jobIdx)
	}

	if len(demandedUnits) == 0 {
		return plan
	}

	order := topoSortUnits(graph, demandedUnits)
	runByID := make(map[string]*catalogUnitRun, len(order))
	plan.units = make([]*catalogUnitRun, 0, len(order))
	for _, id := range order {
		u := graph.unitByID(id)
		consumers := make([]string, 0, len(unitConsumers[id]))
		for cid := range unitConsumers[id] {
			consumers = append(consumers, cid)
		}
		slices.Sort(consumers)
		run := &catalogUnitRun{
			unit:        u,
			consumerIDs: consumers,
			done:        make(chan struct{}),
			status:      TimingStatusCancelled,
			onReleased:  hooks.onUnitStoreReleased,
		}
		runByID[id] = run
		plan.units = append(plan.units, run)
	}

	for _, run := range plan.units {
		if len(run.unit.unitDeps) == 0 {
			continue
		}
		run.deps = make([]*catalogUnitRun, 0, len(run.unit.unitDeps))
		for _, depID := range run.unit.unitDeps {
			dep := runByID[depID]
			run.deps = append(run.deps, dep)
			dep.remainingUsers++
		}
	}

	for _, jobIdx := range plan.consumerRules {
		priv := jobs[jobIdx].plan.private
		directList := make([]*catalogUnitRun, len(priv.directUnitIDs))
		for i, id := range priv.directUnitIDs {
			directList[i] = runByID[id]
		}
		transitiveList := make([]*catalogUnitRun, len(priv.transitiveUnitIDs))
		for i, id := range priv.transitiveUnitIDs {
			transitiveList[i] = runByID[id]
		}
		held := directList
		if explain {
			held = transitiveList
		}
		for _, dep := range held {
			dep.remainingUsers++
		}
		plan.consumerPlans[jobIdx] = consumerRulePlan{
			transitiveDeps: transitiveList,
			heldDeps:       held,
		}
	}

	return plan
}

func awaitCatalogDeps(ctx context.Context, deps []*catalogUnitRun) (rootCauseID string, rootCauseErr error, cancelled bool) {
	for _, dep := range deps {
		select {
		case <-dep.done:
		case <-ctx.Done():
			return "", nil, true
		}
		if ctx.Err() != nil || dep.status == TimingStatusCancelled {
			return "", nil, true
		}
		if dep.status == TimingStatusFailed || dep.status == TimingStatusSkipped {
			if rootCauseErr == nil || dep.rootCauseID < rootCauseID {
				rootCauseID = dep.rootCauseID
				rootCauseErr = dep.rootCauseErr
			}
		}
	}
	return rootCauseID, rootCauseErr, false
}

func runCatalogUnit(
	ctx context.Context,
	run *catalogUnitRun,
	assembled composedFacts,
	options Config,
	hooks testHooks,
) {
	var start time.Time
	fail := func(err error) {
		run.status = TimingStatusFailed
		run.rootCauseID = run.unit.id
		run.rootCauseErr = err
		if !start.IsZero() {
			d := time.Since(start)
			run.elapsed = &d
		}
	}
	defer func() {
		for _, dep := range run.deps {
			dep.releaseUser()
		}
		close(run.done)
	}()
	defer func() {
		if recovered := recover(); recovered != nil {
			fail(fmt.Errorf("catalog unit %s panicked: %v", run.unit.id, recovered))
		}
	}()

	minFailID, minFailErr, cancelled := awaitCatalogDeps(ctx, run.deps)
	if cancelled {
		return
	}
	if minFailErr != nil {
		run.status = TimingStatusSkipped
		run.rootCauseID = minFailID
		run.rootCauseErr = minFailErr
		run.elapsed = nil
		return
	}

	start = time.Now()

	if hooks.beforeSharedEvaluation != nil {
		if err := hooks.beforeSharedEvaluation(run.unit.id); err != nil {
			fail(err)
			return
		}
	}
	if ctx.Err() != nil {
		return
	}

	if run.unit.virtual {
		def := run.unit.virtualDef
		if def == nil {
			fail(fmt.Errorf("catalog unit %s is missing virtual closure definition", run.unit.id))
			return
		}
		depByPred := make(map[ast.PredicateSym]*catalogUnitRun, len(run.deps))
		for _, dep := range run.deps {
			for sym := range dep.unit.predSet {
				depByPred[sym] = dep
			}
		}
		sources := make([]virtualEdgeSource, 0, len(def.edges))
		for _, edgePred := range def.edges {
			if dep, ok := depByPred[edgePred]; ok {
				depStore := dep.loadStore()
				if depStore == nil {
					fail(fmt.Errorf("catalog unit %s: store of dependency %s was released before use", run.unit.id, dep.unit.id))
					return
				}
				sources = append(sources, virtualEdgeSource{
					store: depStore,
					pred:  edgePred,
				})
			} else {
				sources = append(sources, virtualEdgeSource{
					store: assembled.base,
					pred:  edgePred,
				})
			}
		}
		graph, buildErr := buildVirtualGraph(ctx, sources)
		if ctx.Err() != nil {
			return
		}
		if buildErr != nil {
			fail(buildErr)
			return
		}
		d := time.Since(start)
		run.elapsed = &d
		run.status = TimingStatusCompleted
		run.publishGraph(graph)
		return
	}

	unitReads, err := newRoutedReadSet(assembled.base, run.unit.baseDeps, assembled.factCounts)
	if err != nil {
		fail(err)
		return
	}
	for _, dep := range run.deps {
		depStore := dep.loadStore()
		if depStore == nil {
			fail(fmt.Errorf("catalog unit %s: store of dependency %s was released before use", run.unit.id, dep.unit.id))
			return
		}
		for sym := range dep.unit.predSet {
			if _, needed := run.unit.info.EdbPredicates[sym]; !needed {
				continue
			}
			if _, err := unitReads.addOne(sym, depStore, dep.counts); err != nil {
				fail(err)
				return
			}
		}
	}

	res, evalErr := evalStratifiedWithRetry(stratifiedEvalParams{
		ctx:                ctx,
		info:               run.unit.info,
		strata:             run.unit.strata,
		predToStratum:      run.unit.predToStratum,
		reads:              unitReads,
		factLimit:          options.FactLimit,
		disableJoinReorder: hooks.disableJoinReorder,
		countRows:          true,
	})
	if ctx.Err() != nil {
		return
	}
	if evalErr != nil {
		fail(evalErr)
		return
	}

	counts := make(map[ast.PredicateSym]int, len(run.unit.predSet))
	for sym := range run.unit.predSet {
		counts[sym] = res.store.counts[sym]
	}
	d := time.Since(start)
	run.counts = counts
	run.elapsed = &d
	run.status = TimingStatusCompleted
	run.publishStore(res.store.writable)
}

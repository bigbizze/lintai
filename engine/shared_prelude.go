package engine

import (
	"context"
	"fmt"
	"maps"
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
}

type catalogGraph struct {
	identity   string
	units      map[string]*catalogSCCUnit
	predToUnit map[ast.PredicateSym]*catalogSCCUnit
	topoOrder  []string
}

var catalogGraphCache sync.Map

func getOrBuildCatalogGraph(sources []parse.SourceUnit, schemaDecls map[ast.PredicateSym]ast.Decl, identity string) *catalogGraph {
	if identity != "" {
		if cached, ok := catalogGraphCache.Load(identity); ok {
			return cached.(*catalogGraph)
		}
	}
	graph := buildCatalogGraph(sources, schemaDecls, identity)
	if identity != "" {
		actual, _ := catalogGraphCache.LoadOrStore(identity, graph)
		return actual.(*catalogGraph)
	}
	return graph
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
		(extensional || len(decl.FunDeps()) == 0) &&
		!declHasFunDepsOrMerge(decl)
}

func declHasFunDepsOrMerge(decl *ast.Decl) bool {
	if decl == nil {
		return false
	}
	if len(decl.FunDeps()) > 0 {
		return true
	}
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

func buildCatalogGraph(sources []parse.SourceUnit, schemaDecls map[ast.PredicateSym]ast.Decl, identity string) *catalogGraph {
	empty := &catalogGraph{
		identity:   identity,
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
				var pred ast.PredicateSym
				switch typed := premise.(type) {
				case ast.Atom:
					pred = typed.Predicate
				case ast.NegAtom:
					pred = typed.Atom.Predicate
				case ast.Eq, ast.Ineq:
					continue
				default:
					isEligible = false
				}
				if !isEligible {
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

	allDemanded := make(map[string]struct{}, len(empty.units))
	for id := range empty.units {
		allDemanded[id] = struct{}{}
	}
	empty.topoOrder = topoSortUnits(empty.units, allDemanded)
	return empty
}

func topoSortUnits(units map[string]*catalogSCCUnit, demanded map[string]struct{}) []string {
	inDegree := make(map[string]int, len(demanded))
	dependents := make(map[string][]string, len(demanded))
	for id := range demanded {
		inDegree[id] = 0
	}
	for id := range demanded {
		u := units[id]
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

type catalogUnitKey struct {
	catalogIdentity string
	snapshotID      string
	unitID          string
}

type catalogUnitRun struct {
	key         catalogUnitKey
	unit        *catalogSCCUnit
	deps        []*catalogUnitRun
	consumerIDs []string
	done        chan struct{}

	// Written once by this unit's goroutine before close(done).
	status       string
	err          error
	rootCauseID  string
	rootCauseErr error
	counts       map[ast.PredicateSym]int
	totalRows    int

	// Store lifetime guarded by storeMu.
	storeMu        sync.Mutex
	store          factstore.ReadOnlyFactStore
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

func (u *catalogUnitRun) releaseUser() {
	notify := false
	u.storeMu.Lock()
	u.remainingUsers--
	if u.remainingUsers <= 0 && !u.released {
		u.released = true
		u.store = nil
		notify = u.onReleased != nil
	}
	u.storeMu.Unlock()
	if notify {
		u.onReleased(u.unit.id)
	}
}

type consumerRulePlan struct {
	directDeps     []*catalogUnitRun
	transitiveDeps []*catalogUnitRun
	heldDeps       []*catalogUnitRun
}

type sharedPlan struct {
	units            []*catalogUnitRun
	unitsByKey       map[catalogUnitKey]*catalogUnitRun
	consumerPlans    map[int]consumerRulePlan
	independentRules []int
	consumerRules    []int
}

type consumerSharedInput struct {
	id         string
	store      factstore.ReadOnlyFactStore
	predicates map[ast.PredicateSym]struct{}
	counts     map[ast.PredicateSym]int
	recursive  bool
}

type mergedStratumMeta struct {
	shared     bool
	sharedID   string
	recursive  bool
	predicates []PredicateTiming
	physIdx    int
}

type prunedConsumerPlan struct {
	info          *mangleanalysis.ProgramInfo
	strata        []mangleanalysis.Nodeset
	predToStratum map[ast.PredicateSym]int
	sharedStores  map[ast.PredicateSym]factstore.ReadOnlyFactStore
	catalogRows   int
	stratumMeta   []mergedStratumMeta
	sharedCounts  map[ast.PredicateSym]int
}

func planSharedEvaluations(
	jobs []*ruleRecord,
	producers producerCatalog,
	snapshotID string,
	explain bool,
	hooks testHooks,
) sharedPlan {
	plan := sharedPlan{
		unitsByKey:       make(map[catalogUnitKey]*catalogUnitRun),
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

	type ruleDemand struct {
		transitive map[string]struct{}
		direct     map[string]struct{}
	}
	demands := make(map[int]ruleDemand)
	demandedUnits := make(map[string]struct{})
	unitConsumers := make(map[string]map[string]struct{})

	for jobIdx, rule := range jobs {
		if rule == nil || rule.plan == nil || rule.plan.info == nil {
			plan.independentRules = append(plan.independentRules, jobIdx)
			continue
		}
		candidateUnits := make(map[string]struct{})
		for sym := range rule.plan.info.IdbPredicates {
			if u, ok := graph.predToUnit[sym]; ok {
				candidateUnits[u.id] = struct{}{}
			}
		}
		if len(candidateUnits) == 0 {
			plan.independentRules = append(plan.independentRules, jobIdx)
			continue
		}

		// Verify indivisibility: every candidate SCC must appear whole in a single
		// logical stratum and all of its upstream catalog SCCs must be present.
		validUnits := make(map[string]struct{}, len(candidateUnits))
		for id := range candidateUnits {
			u := graph.units[id]
			whole := true
			stratumIdx := -1
			for sym := range u.predSet {
				if _, ok := rule.plan.info.IdbPredicates[sym]; !ok {
					whole = false
					break
				}
				s, ok := rule.plan.predToStratum[sym]
				if !ok || (stratumIdx >= 0 && s != stratumIdx) {
					whole = false
					break
				}
				stratumIdx = s
			}
			if whole && stratumIdx >= 0 && len(rule.plan.strata[stratumIdx]) != len(u.predSet) {
				whole = false
			}
			if whole {
				validUnits[id] = struct{}{}
			}
		}
		// Drop any unit whose transitive upstream dep is not valid in this rule.
		changed := true
		for changed {
			changed = false
			for id := range validUnits {
				u := graph.units[id]
				for _, depID := range u.unitDeps {
					if _, ok := validUnits[depID]; !ok {
						delete(validUnits, id)
						changed = true
						break
					}
				}
			}
		}
		if len(validUnits) == 0 {
			plan.independentRules = append(plan.independentRules, jobIdx)
			continue
		}

		allSharedPreds := make(map[ast.PredicateSym]struct{})
		for id := range validUnits {
			maps.Copy(allSharedPreds, graph.units[id].predSet)
		}

		directUnits := make(map[string]struct{})
		for _, clause := range rule.plan.info.Rules {
			if _, isShared := allSharedPreds[clause.Head.Predicate]; isShared {
				continue
			}
			for _, premise := range clause.Premises {
				var pred ast.PredicateSym
				switch typed := premise.(type) {
				case ast.Atom:
					pred = typed.Predicate
				case ast.NegAtom:
					pred = typed.Atom.Predicate
				default:
					continue
				}
				if u, ok := graph.predToUnit[pred]; ok {
					if _, valid := validUnits[u.id]; valid {
						directUnits[u.id] = struct{}{}
					}
				}
			}
		}
		for _, sym := range rule.plan.expectSyms {
			if u, ok := graph.predToUnit[sym]; ok {
				if _, valid := validUnits[u.id]; valid {
					directUnits[u.id] = struct{}{}
				}
			}
		}
		for _, decl := range rule.plan.reportDecls {
			if u, ok := graph.predToUnit[decl.DeclaredAtom.Predicate]; ok {
				if _, valid := validUnits[u.id]; valid {
					directUnits[u.id] = struct{}{}
				}
			}
		}
		if len(directUnits) == 0 {
			maps.Copy(directUnits, validUnits)
		}

		// Close transitive set upward from directUnits so unused catalog predicates
		// cannot stay demanded without a user.
		transitiveUnits := make(map[string]struct{}, len(validUnits))
		stack := make([]string, 0, len(directUnits))
		for id := range directUnits {
			stack = append(stack, id)
		}
		for len(stack) > 0 {
			curr := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if _, seen := transitiveUnits[curr]; seen {
				continue
			}
			transitiveUnits[curr] = struct{}{}
			for _, depID := range graph.units[curr].unitDeps {
				if _, valid := validUnits[depID]; valid {
					stack = append(stack, depID)
				}
			}
		}

		demands[jobIdx] = ruleDemand{
			transitive: transitiveUnits,
			direct:     directUnits,
		}
		for id := range transitiveUnits {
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

	order := topoSortUnits(graph.units, demandedUnits)
	runByID := make(map[string]*catalogUnitRun, len(order))
	plan.units = make([]*catalogUnitRun, 0, len(order))
	for _, id := range order {
		u := graph.units[id]
		consumers := make([]string, 0, len(unitConsumers[id]))
		for cid := range unitConsumers[id] {
			consumers = append(consumers, cid)
		}
		slices.Sort(consumers)
		key := catalogUnitKey{
			catalogIdentity: producers.identity,
			snapshotID:      snapshotID,
			unitID:          id,
		}
		run := &catalogUnitRun{
			key:         key,
			unit:        u,
			consumerIDs: consumers,
			done:        make(chan struct{}),
			status:      TimingStatusCancelled,
			onReleased:  hooks.onUnitStoreReleased,
		}
		runByID[id] = run
		plan.unitsByKey[key] = run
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
		d := demands[jobIdx]
		directList := make([]*catalogUnitRun, 0, len(d.direct))
		for id := range d.direct {
			directList = append(directList, runByID[id])
		}
		slices.SortFunc(directList, func(a, b *catalogUnitRun) int {
			return strings.Compare(a.unit.id, b.unit.id)
		})
		transitiveList := make([]*catalogUnitRun, 0, len(d.transitive))
		for _, id := range order {
			if _, ok := d.transitive[id]; ok {
				transitiveList = append(transitiveList, runByID[id])
			}
		}
		held := directList
		if explain {
			held = transitiveList
		}
		for _, dep := range held {
			dep.remainingUsers++
		}
		plan.consumerPlans[jobIdx] = consumerRulePlan{
			directDeps:     directList,
			transitiveDeps: transitiveList,
			heldDeps:       held,
		}
	}

	return plan
}

func runCatalogUnit(
	ctx context.Context,
	run *catalogUnitRun,
	assembled composedFacts,
	options Config,
	hooks testHooks,
	timing *SharedTiming,
) {
	var start time.Time
	defer func() {
		for _, dep := range run.deps {
			dep.releaseUser()
		}
		close(run.done)
	}()
	defer func() {
		if recovered := recover(); recovered != nil {
			err := fmt.Errorf("catalog unit %s panicked: %v", run.unit.id, recovered)
			run.status = TimingStatusFailed
			run.err = err
			run.rootCauseID = run.unit.id
			run.rootCauseErr = err
			if timing != nil {
				timing.Status = TimingStatusFailed
				timing.Rows = 0
				if !start.IsZero() {
					timing.ElapsedUS = durationUSPtr(time.Since(start))
				}
			}
		}
	}()

	var minFailID string
	var minFailErr error
	for _, dep := range run.deps {
		select {
		case <-dep.done:
		case <-ctx.Done():
			run.status = TimingStatusCancelled
			run.err = ctx.Err()
			if timing != nil {
				timing.Status = TimingStatusCancelled
			}
			return
		}
		if err := ctx.Err(); err != nil {
			run.status = TimingStatusCancelled
			run.err = err
			if timing != nil {
				timing.Status = TimingStatusCancelled
			}
			return
		}
		if dep.status == TimingStatusCancelled {
			run.status = TimingStatusCancelled
			run.err = dep.err
			if timing != nil {
				timing.Status = TimingStatusCancelled
			}
			return
		}
		if dep.status == TimingStatusFailed || dep.status == TimingStatusSkipped {
			if minFailErr == nil || dep.rootCauseID < minFailID {
				minFailID = dep.rootCauseID
				minFailErr = dep.rootCauseErr
			}
		}
	}
	if minFailErr != nil {
		run.status = TimingStatusSkipped
		run.err = minFailErr
		run.rootCauseID = minFailID
		run.rootCauseErr = minFailErr
		if timing != nil {
			timing.Status = TimingStatusSkipped
			timing.Rows = 0
			timing.ElapsedUS = nil
		}
		return
	}

	if timing != nil {
		start = time.Now()
	}

	if hooks.beforeSharedEvaluation != nil {
		if err := hooks.beforeSharedEvaluation(run.unit.id); err != nil {
			run.status = TimingStatusFailed
			run.err = err
			run.rootCauseID = run.unit.id
			run.rootCauseErr = err
			if timing != nil {
				timing.Status = TimingStatusFailed
				timing.Rows = 0
				timing.ElapsedUS = durationUSPtr(time.Since(start))
			}
			return
		}
	}
	if err := ctx.Err(); err != nil {
		run.status = TimingStatusCancelled
		run.err = err
		if timing != nil {
			timing.Status = TimingStatusCancelled
		}
		return
	}

	effectiveLimit := options.FactLimit
	if effectiveLimit <= 0 {
		effectiveLimit = DefaultFactLimit
	}

	unitReads, knownCounts := newRoutedReadSet(assembled.base, run.unit.baseDeps, assembled.factCounts)
	for _, dep := range run.deps {
		depStore := dep.loadStore()
		for sym := range dep.unit.predSet {
			if _, needed := run.unit.info.EdbPredicates[sym]; !needed {
				continue
			}
			if _, err := unitReads.addOne(sym, depStore, dep.counts); err != nil {
				run.status = TimingStatusFailed
				run.err = err
				run.rootCauseID = run.unit.id
				run.rootCauseErr = err
				if timing != nil {
					timing.Status = TimingStatusFailed
					timing.Rows = 0
					timing.ElapsedUS = durationUSPtr(time.Since(start))
				}
				return
			}
			knownCounts[sym] = dep.counts[sym]
		}
	}
	if err := unitReads.validateProgram(run.unit.info); err != nil {
		run.status = TimingStatusFailed
		run.err = err
		run.rootCauseID = run.unit.id
		run.rootCauseErr = err
		if timing != nil {
			timing.Status = TimingStatusFailed
			timing.Rows = 0
			timing.ElapsedUS = durationUSPtr(time.Since(start))
		}
		return
	}

	evalInfo := run.unit.info
	var planned joinPlan
	if !hooks.disableJoinReorder {
		planned = planJoinOrder(run.unit.info, run.unit.predToStratum, knownCounts)
		evalInfo = planned.info
	}

	evalAttempt := func(info *mangleanalysis.ProgramInfo) (*factstore.MultiIndexedArrayInMemoryStore, *countingFactStore, error) {
		rawDerived := factstore.NewMultiIndexedArrayInMemoryStore()
		counter := &countingFactStore{MultiIndexedArrayInMemoryStore: rawDerived, counts: make(map[ast.PredicateSym]int)}
		store := unitReads.store(counter)
		_, err := runEvaluation(info, run.unit.strata, run.unit.predToStratum, store, effectiveLimit, nil)
		if err == nil {
			if derived := rawDerived.EstimateFactCount(); derived > effectiveLimit {
				err = fmt.Errorf("fact size limit reached %d > %d", derived, effectiveLimit)
			}
		}
		return rawDerived, counter, err
	}

	rawDerived, counter, evalErr := evalAttempt(evalInfo)
	if evalErr != nil && planned.changed && isFactLimitError(evalErr) && ctx.Err() == nil {
		rawDerived, counter, evalErr = evalAttempt(run.unit.info)
	}
	if err := ctx.Err(); err != nil {
		run.status = TimingStatusCancelled
		run.err = err
		if timing != nil {
			timing.Status = TimingStatusCancelled
		}
		return
	}
	if evalErr != nil {
		run.status = TimingStatusFailed
		run.err = evalErr
		run.rootCauseID = run.unit.id
		run.rootCauseErr = evalErr
		if timing != nil {
			timing.Status = TimingStatusFailed
			timing.Rows = 0
			timing.ElapsedUS = durationUSPtr(time.Since(start))
		}
		return
	}

	counts := make(map[ast.PredicateSym]int, len(run.unit.predSet))
	totalRows := 0
	for sym := range run.unit.predSet {
		n := counter.counts[sym]
		counts[sym] = n
		totalRows += n
	}
	run.counts = counts
	run.totalRows = totalRows
	run.status = TimingStatusCompleted
	run.publishStore(rawDerived)
	if timing != nil {
		timing.Status = TimingStatusCompleted
		timing.ElapsedUS = durationUSPtr(time.Since(start))
		timing.Rows = totalRows
		for i := range timing.Predicates {
			sym := ast.PredicateSym{Symbol: timing.Predicates[i].Name, Arity: timing.Predicates[i].Arity}
			timing.Predicates[i].Rows = counts[sym]
		}
	}
}

func pruneConsumerPlan(plan *rulePlan, inputs []consumerSharedInput, withTiming bool) (prunedConsumerPlan, bool) {
	if plan == nil || plan.info == nil || len(inputs) == 0 {
		return prunedConsumerPlan{}, false
	}

	sharedPreds := make(map[ast.PredicateSym]struct{})
	predToSharedID := make(map[ast.PredicateSym]string)
	predRecursive := make(map[ast.PredicateSym]bool)
	predCounts := make(map[ast.PredicateSym]int)
	sharedStores := make(map[ast.PredicateSym]factstore.ReadOnlyFactStore)
	catalogRows := 0

	for _, input := range inputs {
		for sym := range input.predicates {
			if _, needed := plan.info.IdbPredicates[sym]; !needed {
				continue
			}
			if _, alreadyAssigned := sharedPreds[sym]; alreadyAssigned {
				continue
			}
			sharedPreds[sym] = struct{}{}
			if input.store != nil {
				sharedStores[sym] = input.store
			}
			predToSharedID[sym] = input.id
			predRecursive[sym] = input.recursive
			if n, ok := input.counts[sym]; ok {
				predCounts[sym] = n
				catalogRows += n
			}
		}
	}

	if len(sharedPreds) == 0 {
		return prunedConsumerPlan{}, false
	}

	// Verify every logical stratum is either completely shared (from one SCC unit) or completely local.
	physStrata := make([]mangleanalysis.Nodeset, 0, len(plan.strata))
	physPredToStratum := make(map[ast.PredicateSym]int, len(plan.predToStratum))
	stratumMeta := make([]mergedStratumMeta, len(plan.strata))

	for origIdx, nodeset := range plan.strata {
		sharedCount := 0
		sharedID := ""
		recursive := len(nodeset) > 1
		mixedID := false
		for sym := range nodeset {
			if _, isShared := sharedPreds[sym]; isShared {
				sharedCount++
				id := predToSharedID[sym]
				if sharedID == "" {
					sharedID = id
				} else if sharedID != id {
					mixedID = true
				}
				if predRecursive[sym] {
					recursive = true
				}
			}
		}
		if sharedCount == 0 {
			physIdx := len(physStrata)
			physStrata = append(physStrata, nodeset)
			for sym := range nodeset {
				physPredToStratum[sym] = physIdx
			}
			stratumMeta[origIdx] = mergedStratumMeta{
				shared:  false,
				physIdx: physIdx,
			}
			continue
		}
		if sharedCount != len(nodeset) || mixedID {
			return prunedConsumerPlan{}, false
		}
		if !withTiming {
			continue
		}
		preds := make([]PredicateTiming, 0, len(nodeset))
		for sym := range nodeset {
			if sym.IsInternalPredicate() {
				continue
			}
			preds = append(preds, PredicateTiming{
				Name:  sym.Symbol,
				Arity: sym.Arity,
				Rows:  predCounts[sym],
			})
		}
		sortPredicateTimings(preds)
		stratumMeta[origIdx] = mergedStratumMeta{
			shared:     true,
			sharedID:   sharedID,
			recursive:  recursive,
			predicates: preds,
		}
	}

	physIDB := make(map[ast.PredicateSym]struct{}, len(plan.info.IdbPredicates))
	for sym := range plan.info.IdbPredicates {
		if _, isShared := sharedPreds[sym]; !isShared {
			physIDB[sym] = struct{}{}
		}
	}
	physEDB := make(map[ast.PredicateSym]struct{}, len(plan.info.EdbPredicates)+len(sharedPreds))
	for sym := range plan.info.EdbPredicates {
		physEDB[sym] = struct{}{}
	}
	for sym := range sharedPreds {
		physEDB[sym] = struct{}{}
	}
	physRules := make([]ast.Clause, 0, len(plan.info.Rules))
	for _, clause := range plan.info.Rules {
		if _, isShared := sharedPreds[clause.Head.Predicate]; !isShared {
			physRules = append(physRules, clause)
		}
	}

	// Ensure every shared predicate directly referenced by private clauses or expectSyms has a routed store.
	for _, clause := range physRules {
		for _, premise := range clause.Premises {
			var pred ast.PredicateSym
			switch typed := premise.(type) {
			case ast.Atom:
				pred = typed.Predicate
			case ast.NegAtom:
				pred = typed.Atom.Predicate
			default:
				continue
			}
			if _, isShared := sharedPreds[pred]; isShared {
				if _, routed := sharedStores[pred]; !routed {
					return prunedConsumerPlan{}, false
				}
			}
		}
	}
	for _, sym := range plan.expectSyms {
		if _, isShared := sharedPreds[sym]; isShared {
			if _, routed := sharedStores[sym]; !routed {
				return prunedConsumerPlan{}, false
			}
		}
	}

	copied := *plan.info
	copied.IdbPredicates = physIDB
	copied.EdbPredicates = physEDB
	copied.Rules = physRules

	return prunedConsumerPlan{
		info:          &copied,
		strata:        physStrata,
		predToStratum: physPredToStratum,
		sharedStores:  sharedStores,
		catalogRows:   catalogRows,
		stratumMeta:   stratumMeta,
		sharedCounts:  predCounts,
	}, true
}

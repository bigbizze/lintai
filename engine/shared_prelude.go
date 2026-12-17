package engine

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	mangleanalysis "codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"codeberg.org/TauCeti/mangle-go/parse"
	"github.com/bigbizze/lintai/internal/canonical"
)

func isEligibleSharedRootLocal(localName string, arity int) bool {
	return arity == 2 && (localName == "calls_reach" || localName == "imports_reach")
}

type catalogOwnership struct {
	baseOwners    map[ast.PredicateSym]producerEntry
	preludeOwners map[ast.PredicateSym]producerEntry
}

func buildCatalogOwnership(catalog producerCatalog) catalogOwnership {
	ownership := catalogOwnership{
		baseOwners:    make(map[ast.PredicateSym]producerEntry),
		preludeOwners: make(map[ast.PredicateSym]producerEntry),
	}
	for _, entry := range catalog.entries {
		for _, rel := range entry.description.BaseRelations {
			ownership.baseOwners[ast.PredicateSym{Symbol: rel.Predicate.Name, Arity: rel.Predicate.Arity}] = entry
		}
		for _, rel := range entry.description.Helpers {
			ownership.preludeOwners[ast.PredicateSym{Symbol: rel.Predicate.Name, Arity: rel.Predicate.Arity}] = entry
		}
	}
	return ownership
}

type canonicalClosure struct {
	root           ast.PredicateSym
	namespace      string
	info           *mangleanalysis.ProgramInfo
	strata         []mangleanalysis.Nodeset
	predToStratum  map[ast.PredicateSym]int
	idbPredicates  map[ast.PredicateSym]struct{}
	basePredicates map[ast.PredicateSym]struct{}
	declStrings    map[ast.PredicateSym]string
	sortedRules    []string
	key            string
}

type sharedResult struct {
	store     factstore.ReadOnlyFactStore
	counts    map[ast.PredicateSym]int
	totalRows int
}

type sharedJob struct {
	id             string
	key            string
	root           ast.PredicateSym
	info           *mangleanalysis.ProgramInfo
	strata         []mangleanalysis.Nodeset
	predToStratum  map[ast.PredicateSym]int
	idbPredicates  map[ast.PredicateSym]struct{}
	basePredicates map[ast.PredicateSym]struct{}
	deps           []*sharedJob
	consumerIDs    []string

	done   chan struct{}
	result *sharedResult
	err    error
}

type sharedPlan struct {
	jobs             []*sharedJob
	consumerDeps     map[int][]*sharedJob
	independentRules []int
	consumerRules    []int
}

type consumerSharedInput struct {
	id         string
	store      factstore.ReadOnlyFactStore
	predicates map[ast.PredicateSym]struct{}
	counts     map[ast.PredicateSym]int
}

type mergedStratumMeta struct {
	shared     bool
	sharedID   string
	predicates []PredicateTiming
	physIdx    int
}

type prunedConsumerPlan struct {
	info          *mangleanalysis.ProgramInfo
	strata        []mangleanalysis.Nodeset
	predToStratum map[ast.PredicateSym]int
	readViews     []factstore.ReadOnlyFactStore
	remaining     int
	stratumMeta   []mergedStratumMeta
}

func isPlainSharedIDBDecl(decl *ast.Decl) bool {
	if decl == nil {
		return false
	}
	return !decl.IsExtensional() &&
		!decl.IsExternal() &&
		!decl.DeferredPredicate() &&
		!decl.IsTemporal() &&
		!decl.IsMaybeTemporal() &&
		len(decl.Modes()) == 0 &&
		len(decl.FunDeps()) == 0
}

func isPlainSharedEDBDecl(decl *ast.Decl) bool {
	if decl == nil {
		return false
	}
	return decl.IsExtensional() &&
		!decl.IsExternal() &&
		!decl.DeferredPredicate() &&
		!decl.IsTemporal() &&
		!decl.IsMaybeTemporal() &&
		len(decl.Modes()) == 0
}

func extractDependencyClosure(
	root ast.PredicateSym,
	info *mangleanalysis.ProgramInfo,
	strata []mangleanalysis.Nodeset,
	predToStratum map[ast.PredicateSym]int,
	allowIDB func(ast.PredicateSym) bool,
	allowEDB func(ast.PredicateSym) bool,
	forbidden map[ast.PredicateSym]struct{},
) (map[ast.PredicateSym]struct{}, map[ast.PredicateSym]struct{}, []ast.Clause, bool) {
	if info == nil {
		return nil, nil, nil, false
	}
	if _, ok := info.IdbPredicates[root]; !ok {
		return nil, nil, nil, false
	}
	if _, blocked := forbidden[root]; blocked || !allowIDB(root) {
		return nil, nil, nil, false
	}

	rulesByHead := make(map[ast.PredicateSym][]ast.Clause)
	for _, clause := range info.Rules {
		rulesByHead[clause.Head.Predicate] = append(rulesByHead[clause.Head.Predicate], clause)
	}

	idbSet := make(map[ast.PredicateSym]struct{})
	edbSet := make(map[ast.PredicateSym]struct{})
	var closureRules []ast.Clause
	queue := []ast.PredicateSym{root}

	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		if _, seen := idbSet[p]; seen {
			continue
		}
		if _, blocked := forbidden[p]; blocked || !allowIDB(p) {
			return nil, nil, nil, false
		}
		if _, isIDB := info.IdbPredicates[p]; !isIDB {
			return nil, nil, nil, false
		}
		if !isPlainSharedIDBDecl(info.Decls[p]) {
			return nil, nil, nil, false
		}
		stratumIdx, hasStratum := predToStratum[p]
		if !hasStratum || stratumIdx < 0 || stratumIdx >= len(strata) {
			return nil, nil, nil, false
		}
		idbSet[p] = struct{}{}
		for peer := range strata[stratumIdx] {
			if _, seen := idbSet[peer]; !seen {
				queue = append(queue, peer)
			}
		}

		headRules := rulesByHead[p]
		if len(headRules) == 0 {
			return nil, nil, nil, false
		}
		for _, clause := range headRules {
			if clause.HeadTime != nil || clause.Transform != nil {
				return nil, nil, nil, false
			}
			for _, premise := range clause.Premises {
				switch typed := premise.(type) {
				case ast.Atom:
					if typed.Predicate.IsBuiltin() {
						continue
					}
					if isExternalPredicate(info, typed.Predicate) || strings.HasPrefix(typed.Predicate.Symbol, "lintai.") {
						return nil, nil, nil, false
					}
					if _, isIDB := info.IdbPredicates[typed.Predicate]; isIDB {
						if _, seen := idbSet[typed.Predicate]; !seen {
							queue = append(queue, typed.Predicate)
						}
					} else if _, isEDB := info.EdbPredicates[typed.Predicate]; isEDB {
						edbSet[typed.Predicate] = struct{}{}
					} else {
						return nil, nil, nil, false
					}
				case ast.NegAtom:
					if typed.Atom.Predicate.IsBuiltin() {
						continue
					}
					if isExternalPredicate(info, typed.Atom.Predicate) || strings.HasPrefix(typed.Atom.Predicate.Symbol, "lintai.") {
						return nil, nil, nil, false
					}
					if _, isIDB := info.IdbPredicates[typed.Atom.Predicate]; isIDB {
						if _, seen := idbSet[typed.Atom.Predicate]; !seen {
							queue = append(queue, typed.Atom.Predicate)
						}
					} else if _, isEDB := info.EdbPredicates[typed.Atom.Predicate]; isEDB {
						edbSet[typed.Atom.Predicate] = struct{}{}
					} else {
						return nil, nil, nil, false
					}
				case ast.Eq, ast.Ineq:
					continue
				default:
					return nil, nil, nil, false
				}
			}
			closureRules = append(closureRules, clause)
		}
	}

	for e := range edbSet {
		if _, blocked := forbidden[e]; blocked || !allowEDB(e) {
			return nil, nil, nil, false
		}
		if _, isIDB := info.IdbPredicates[e]; isIDB {
			return nil, nil, nil, false
		}
		if !isPlainSharedEDBDecl(info.Decls[e]) {
			return nil, nil, nil, false
		}
	}

	return idbSet, edbSet, closureRules, true
}

func buildProducerClosure(
	root ast.PredicateSym,
	producers producerCatalog,
	ownership catalogOwnership,
	snapshotID string,
	effectiveLimit int,
	disableJoinReorder bool,
) (*canonicalClosure, bool) {
	owner, ok := ownership.preludeOwners[root]
	if !ok {
		return nil, false
	}
	ns := owner.description.Namespace
	localName, hasPrefix := strings.CutPrefix(root.Symbol, ns+".")
	if !hasPrefix || !isEligibleSharedRootLocal(localName, root.Arity) {
		return nil, false
	}

	catalogView, _ := catalogForRule(producers.sources, parse.SourceUnit{}, []string{root.Symbol})
	if perr := checkPureTimeFunctions(catalogView); perr != nil {
		return nil, false
	}
	info, err := mangleanalysis.Analyze(catalogView, nil)
	if err != nil || len(info.InitialFacts) > 0 {
		return nil, false
	}
	strata, predToStratum, err := mangleanalysis.Stratify(mangleanalysis.Program{
		EdbPredicates: info.EdbPredicates,
		IdbPredicates: info.IdbPredicates,
		Rules:         info.Rules,
	})
	if err != nil {
		return nil, false
	}

	allowIDB := func(p ast.PredicateSym) bool {
		_, exists := ownership.preludeOwners[p]
		return exists
	}
	allowEDB := func(e ast.PredicateSym) bool {
		_, exists := ownership.baseOwners[e]
		return exists
	}

	idbSet, edbSet, closureRules, ok := extractDependencyClosure(root, info, strata, predToStratum, allowIDB, allowEDB, nil)
	if !ok || len(idbSet) == 0 {
		return nil, false
	}

	prunedDecls := make(map[ast.PredicateSym]*ast.Decl, len(idbSet)+len(edbSet))
	declStrings := make(map[ast.PredicateSym]string, len(idbSet)+len(edbSet))
	for p := range idbSet {
		prunedDecls[p] = info.Decls[p]
		declStrings[p] = canonicalDeclString(info.Decls[p])
	}
	for e := range edbSet {
		prunedDecls[e] = info.Decls[e]
		declStrings[e] = canonicalDeclString(info.Decls[e])
	}

	prunedInfo := &mangleanalysis.ProgramInfo{
		EdbPredicates: edbSet,
		IdbPredicates: idbSet,
		Rules:         closureRules,
		Decls:         prunedDecls,
	}
	prunedStrata, prunedPredToStratum, err := mangleanalysis.Stratify(mangleanalysis.Program{
		EdbPredicates: prunedInfo.EdbPredicates,
		IdbPredicates: prunedInfo.IdbPredicates,
		Rules:         prunedInfo.Rules,
	})
	if err != nil {
		return nil, false
	}

	sortedRules := sortedClauseStrings(closureRules)

	ownerNamespaces := make(map[string]producerEntry)
	for p := range idbSet {
		entry := ownership.preludeOwners[p]
		ownerNamespaces[entry.description.Namespace] = entry
	}
	for e := range edbSet {
		entry := ownership.baseOwners[e]
		ownerNamespaces[entry.description.Namespace] = entry
	}
	ownerKeys := make([]string, 0, len(ownerNamespaces))
	for name := range ownerNamespaces {
		ownerKeys = append(ownerKeys, name)
	}
	sort.Strings(ownerKeys)
	producerRecords := make([]any, 0, len(ownerKeys))
	for _, name := range ownerKeys {
		desc := ownerNamespaces[name].description
		producerRecords = append(producerRecords, []any{
			desc.Namespace, desc.ImplementationID, desc.ImplementationStamp, desc.ContractVersion, desc.EffectiveConfiguration,
		})
	}

	idbList := sortedPredicateSyms(idbSet)
	idbRecords := make([]any, len(idbList))
	for i, sym := range idbList {
		idbRecords[i] = []any{sym.Symbol, sym.Arity, declStrings[sym]}
	}
	edbList := sortedPredicateSyms(edbSet)
	edbRecords := make([]any, len(edbList))
	for i, sym := range edbList {
		edbRecords[i] = []any{sym.Symbol, sym.Arity, declStrings[sym]}
	}
	ruleRecords := make([]any, len(sortedRules))
	for i, text := range sortedRules {
		ruleRecords[i] = text
	}

	encoded, err := canonical.MarshalStructured([]any{
		"shared-prelude-v1",
		snapshotID,
		ns,
		root.Symbol,
		root.Arity,
		producerRecords,
		idbRecords,
		edbRecords,
		ruleRecords,
		effectiveLimit,
		disableJoinReorder,
	})
	if err != nil {
		return nil, false
	}
	digest := sha256.Sum256(encoded)

	return &canonicalClosure{
		root:           root,
		namespace:      ns,
		info:           prunedInfo,
		strata:         prunedStrata,
		predToStratum:  prunedPredToStratum,
		idbPredicates:  idbSet,
		basePredicates: edbSet,
		declStrings:    declStrings,
		sortedRules:    sortedRules,
		key:            hex.EncodeToString(digest[:]),
	}, true
}

func matchConsumerClosure(plan *rulePlan, canonical *canonicalClosure, ownership catalogOwnership) bool {
	if plan == nil || plan.info == nil {
		return false
	}
	if _, hasRoot := plan.info.IdbPredicates[canonical.root]; !hasRoot {
		return false
	}
	forbidden := make(map[ast.PredicateSym]struct{})
	if plan.ruleFacts != nil {
		for _, pred := range plan.ruleFacts.ListPredicates() {
			forbidden[pred] = struct{}{}
		}
	}
	for _, fact := range plan.info.InitialFacts {
		forbidden[fact.Predicate] = struct{}{}
	}

	allowIDB := func(p ast.PredicateSym) bool {
		_, exists := ownership.preludeOwners[p]
		return exists
	}
	allowEDB := func(e ast.PredicateSym) bool {
		if _, exists := ownership.baseOwners[e]; !exists {
			return false
		}
		_, required := plan.basePredicates[e]
		return required
	}

	idbSet, edbSet, rules, ok := extractDependencyClosure(canonical.root, plan.info, plan.strata, plan.predToStratum, allowIDB, allowEDB, forbidden)
	if !ok {
		return false
	}
	if !predSymSetsEqual(idbSet, canonical.idbPredicates) || !predSymSetsEqual(edbSet, canonical.basePredicates) {
		return false
	}
	for p := range idbSet {
		decl := plan.info.Decls[p]
		if decl == nil || canonicalDeclString(decl) != canonical.declStrings[p] {
			return false
		}
	}
	for e := range edbSet {
		decl := plan.info.Decls[e]
		if decl == nil || canonicalDeclString(decl) != canonical.declStrings[e] {
			return false
		}
	}
	return slices.Equal(sortedClauseStrings(rules), canonical.sortedRules)
}

func planSharedEvaluations(
	jobs []*ruleRecord,
	producers producerCatalog,
	snapshotID string,
	options Config,
	hooks testHooks,
) sharedPlan {
	plan := sharedPlan{
		consumerDeps:     make(map[int][]*sharedJob),
		independentRules: make([]int, 0, len(jobs)),
	}
	if hooks.disableSharedPrelude || len(jobs) < 2 {
		for i := range jobs {
			plan.independentRules = append(plan.independentRules, i)
		}
		return plan
	}

	effectiveLimit := options.FactLimit
	if effectiveLimit <= 0 {
		effectiveLimit = DefaultFactLimit
	}
	ownership := buildCatalogOwnership(producers)

	candidateRoots := make([]ast.PredicateSym, 0)
	for sym, entry := range ownership.preludeOwners {
		localName, hasPrefix := strings.CutPrefix(sym.Symbol, entry.description.Namespace+".")
		if hasPrefix && isEligibleSharedRootLocal(localName, sym.Arity) {
			candidateRoots = append(candidateRoots, sym)
		}
	}
	sortPredicateSyms(candidateRoots)

	canonicalByRoot := make(map[ast.PredicateSym]*canonicalClosure, len(candidateRoots))
	for _, root := range candidateRoots {
		if closure, ok := buildProducerClosure(root, producers, ownership, snapshotID, effectiveLimit, hooks.disableJoinReorder); ok {
			canonicalByRoot[root] = closure
		}
	}
	if len(canonicalByRoot) == 0 {
		for i := range jobs {
			plan.independentRules = append(plan.independentRules, i)
		}
		return plan
	}

	type groupEntry struct {
		closure   *canonicalClosure
		consumers []int
	}
	groups := make(map[string]*groupEntry)
	for jobIdx, rule := range jobs {
		if rule == nil || rule.plan == nil {
			continue
		}
		for _, root := range candidateRoots {
			closure := canonicalByRoot[root]
			if closure == nil {
				continue
			}
			if !matchConsumerClosure(rule.plan, closure, ownership) {
				continue
			}
			g := groups[closure.key]
			if g == nil {
				g = &groupEntry{closure: closure}
				groups[closure.key] = g
			}
			g.consumers = append(g.consumers, jobIdx)
		}
	}

	eligible := make([]*groupEntry, 0, len(groups))
	rootCounts := make(map[ast.PredicateSym]int)
	for _, g := range groups {
		if len(g.consumers) < 2 {
			continue
		}
		eligible = append(eligible, g)
		rootCounts[g.closure.root]++
	}
	if len(eligible) == 0 {
		for i := range jobs {
			plan.independentRules = append(plan.independentRules, i)
		}
		return plan
	}

	slices.SortFunc(eligible, func(a, b *groupEntry) int {
		if c := cmp.Compare(a.closure.root.Symbol, b.closure.root.Symbol); c != 0 {
			return c
		}
		if c := cmp.Compare(a.closure.root.Arity, b.closure.root.Arity); c != 0 {
			return c
		}
		return cmp.Compare(a.closure.key, b.closure.key)
	})

	sharedJobs := make([]*sharedJob, 0, len(eligible))
	for _, g := range eligible {
		id := fmt.Sprintf("%s/%d", g.closure.root.Symbol, g.closure.root.Arity)
		if rootCounts[g.closure.root] > 1 {
			id = fmt.Sprintf("%s#%s", id, g.closure.key[:8])
		}
		consumerIDs := make([]string, len(g.consumers))
		for i, jobIdx := range g.consumers {
			consumerIDs[i] = jobs[jobIdx].metadata.ID
		}
		sort.Strings(consumerIDs)
		sj := &sharedJob{
			id:             id,
			key:            g.closure.key,
			root:           g.closure.root,
			info:           g.closure.info,
			strata:         g.closure.strata,
			predToStratum:  g.closure.predToStratum,
			idbPredicates:  g.closure.idbPredicates,
			basePredicates: g.closure.basePredicates,
			consumerIDs:    consumerIDs,
			done:           make(chan struct{}),
		}
		sharedJobs = append(sharedJobs, sj)
	}

	ordered, ok := topoSortSharedJobs(sharedJobs)
	if !ok {
		for i := range jobs {
			plan.independentRules = append(plan.independentRules, i)
		}
		return plan
	}

	byKey := make(map[string]*sharedJob, len(ordered))
	for _, sj := range ordered {
		byKey[sj.key] = sj
	}

	// Attach consumer dependencies in topological order of the shared jobs.
	consumerHasJob := make(map[int]map[string]struct{})
	for _, g := range eligible {
		for _, jobIdx := range g.consumers {
			if consumerHasJob[jobIdx] == nil {
				consumerHasJob[jobIdx] = make(map[string]struct{})
			}
			consumerHasJob[jobIdx][g.closure.key] = struct{}{}
		}
	}
	for jobIdx := range jobs {
		keys := consumerHasJob[jobIdx]
		if len(keys) == 0 {
			plan.independentRules = append(plan.independentRules, jobIdx)
			continue
		}
		deps := make([]*sharedJob, 0, len(keys))
		for _, sj := range ordered {
			if _, needed := keys[sj.key]; needed {
				deps = append(deps, sj)
			}
		}
		plan.consumerDeps[jobIdx] = deps
		plan.consumerRules = append(plan.consumerRules, jobIdx)
	}

	plan.jobs = ordered
	return plan
}

// topoSortSharedJobs orders shared jobs topologically when one closure depends
// on another shared job's root predicate, breaking ties deterministically by ID.
func topoSortSharedJobs(jobs []*sharedJob) ([]*sharedJob, bool) {
	n := len(jobs)
	inDegree := make([]int, n)
	dependents := make([][]int, n)
	for i := 0; i < n; i++ {
		for j := 0; j < n; j++ {
			if i == j {
				continue
			}
			if _, depends := jobs[j].idbPredicates[jobs[i].root]; depends {
				jobs[j].deps = append(jobs[j].deps, jobs[i])
				dependents[i] = append(dependents[i], j)
				inDegree[j]++
			}
		}
	}
	for _, sj := range jobs {
		slices.SortFunc(sj.deps, func(a, b *sharedJob) int {
			return cmp.Compare(a.id, b.id)
		})
	}

	ready := make([]int, 0, n)
	for i := 0; i < n; i++ {
		if inDegree[i] == 0 {
			ready = append(ready, i)
		}
	}
	sortReady := func() {
		slices.SortFunc(ready, func(a, b int) int {
			return cmp.Compare(jobs[a].id, jobs[b].id)
		})
	}
	sortReady()

	ordered := make([]*sharedJob, 0, n)
	for len(ready) > 0 {
		idx := ready[0]
		ready = ready[1:]
		ordered = append(ordered, jobs[idx])
		for _, depIdx := range dependents[idx] {
			inDegree[depIdx]--
			if inDegree[depIdx] == 0 {
				ready = append(ready, depIdx)
				sortReady()
			}
		}
	}
	if len(ordered) != n {
		return nil, false
	}
	return ordered, true
}

func runSharedJob(
	ctx context.Context,
	job *sharedJob,
	assembled composedFacts,
	options Config,
	hooks testHooks,
	timing *SharedTiming,
) {
	defer close(job.done)

	for _, dep := range job.deps {
		select {
		case <-dep.done:
		case <-ctx.Done():
			job.err = ctx.Err()
			return
		}
		if err := ctx.Err(); err != nil {
			job.err = err
			return
		}
	}

	var start time.Time
	if timing != nil {
		start = time.Now()
	}

	if hooks.beforeSharedEvaluation != nil {
		if err := hooks.beforeSharedEvaluation(job.id); err != nil {
			job.err = err
			if timing != nil {
				timing.ElapsedUS = durationUSPtr(time.Since(start))
			}
			return
		}
	}
	if err := ctx.Err(); err != nil {
		job.err = err
		return
	}

	effectiveLimit := options.FactLimit
	if effectiveLimit <= 0 {
		effectiveLimit = DefaultFactLimit
	}
	baseView, baseCounts := newRestrictedFactStore(assembled.base, job.basePredicates, assembled.factCounts)

	evalInfo := job.info
	var planned joinPlan
	if !hooks.disableJoinReorder {
		knownCounts := collectKnownEDBCountsFromInfo(job.info, nil, baseCounts)
		planned = planJoinOrder(job.info, job.predToStratum, knownCounts)
		evalInfo = planned.info
	}

	evalAttempt := func(info *mangleanalysis.ProgramInfo) (*factstore.MultiIndexedArrayInMemoryStore, *countingFactStore, error) {
		rawDerived := factstore.NewMultiIndexedArrayInMemoryStore()
		counter := &countingFactStore{MultiIndexedArrayInMemoryStore: rawDerived, counts: make(map[ast.PredicateSym]int)}
		store := factstore.NewMergedStore([]factstore.ReadOnlyFactStore{baseView}, counter)
		_, err := runEvaluation(info, job.strata, job.predToStratum, store, effectiveLimit, nil)
		return rawDerived, counter, err
	}

	rawDerived, counter, evalErr := evalAttempt(evalInfo)
	if evalErr != nil && planned.changed && isFactLimitError(evalErr) {
		rawDerived, counter, evalErr = evalAttempt(job.info)
	}
	if evalErr != nil {
		job.err = evalErr
		if timing != nil {
			timing.ElapsedUS = durationUSPtr(time.Since(start))
		}
		return
	}
	if err := ctx.Err(); err != nil {
		job.err = err
		return
	}

	counts := make(map[ast.PredicateSym]int, len(job.idbPredicates))
	totalRows := 0
	for sym := range job.idbPredicates {
		n := counter.counts[sym]
		counts[sym] = n
		totalRows += n
	}

	job.result = &sharedResult{
		store:     rawDerived,
		counts:    counts,
		totalRows: totalRows,
	}
	if timing != nil {
		timing.ElapsedUS = durationUSPtr(time.Since(start))
		timing.Rows = totalRows
		for i := range timing.Predicates {
			sym := ast.PredicateSym{Symbol: timing.Predicates[i].Name, Arity: timing.Predicates[i].Arity}
			timing.Predicates[i].Rows = counts[sym]
		}
	}
}

func (sp *sharedPlan) release(hooks testHooks) {
	released := 0
	for _, sj := range sp.jobs {
		if sj.result != nil {
			sj.result.store = nil
			sj.result.counts = nil
			sj.result = nil
			released++
		}
	}
	if hooks.onSharedRelease != nil {
		hooks.onSharedRelease(released)
	}
}

func pruneConsumerPlan(plan *rulePlan, inputs []consumerSharedInput, effectiveLimit int) (prunedConsumerPlan, bool) {
	if plan == nil || plan.info == nil || len(inputs) == 0 {
		return prunedConsumerPlan{}, false
	}

	sharedPreds := make(map[ast.PredicateSym]struct{})
	predToSharedID := make(map[ast.PredicateSym]string)
	predCounts := make(map[ast.PredicateSym]int)
	readViews := make([]factstore.ReadOnlyFactStore, 0, len(inputs))
	sharedRows := 0

	for _, input := range inputs {
		if input.store == nil {
			continue
		}
		assigned := make(map[ast.PredicateSym]struct{})
		for sym := range input.predicates {
			if _, needed := plan.info.IdbPredicates[sym]; !needed {
				continue
			}
			if _, alreadyAssigned := sharedPreds[sym]; alreadyAssigned {
				continue
			}
			sharedPreds[sym] = struct{}{}
			assigned[sym] = struct{}{}
			predToSharedID[sym] = input.id
			n := input.counts[sym]
			predCounts[sym] = n
			sharedRows += n
		}
		if len(assigned) > 0 {
			view, _ := newRestrictedFactStore(input.store, assigned, input.counts)
			readViews = append(readViews, view)
		}
	}

	if len(sharedPreds) == 0 {
		return prunedConsumerPlan{}, false
	}

	// Subtract the consumer's distinct shared rows from its remaining budget.
	// A remaining budget <= 0 cannot preserve Mangle's exact strict-greater limit
	// check (and runEvaluation resets <= 0 to DefaultFactLimit), so evaluate
	// privately from the outset.
	remaining := effectiveLimit - sharedRows
	if remaining <= 0 {
		return prunedConsumerPlan{}, false
	}

	// Verify every logical stratum is either completely shared or completely local.
	physStrata := make([]mangleanalysis.Nodeset, 0, len(plan.strata))
	physPredToStratum := make(map[ast.PredicateSym]int, len(plan.predToStratum))
	stratumMeta := make([]mergedStratumMeta, len(plan.strata))

	for origIdx, nodeset := range plan.strata {
		sharedCount := 0
		sharedID := ""
		for sym := range nodeset {
			if _, isShared := sharedPreds[sym]; isShared {
				sharedCount++
				if sharedID == "" {
					sharedID = predToSharedID[sym]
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
		if sharedCount != len(nodeset) {
			return prunedConsumerPlan{}, false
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

	copied := *plan.info
	copied.IdbPredicates = physIDB
	copied.EdbPredicates = physEDB
	copied.Rules = physRules

	return prunedConsumerPlan{
		info:          &copied,
		strata:        physStrata,
		predToStratum: physPredToStratum,
		readViews:     readViews,
		remaining:     remaining,
		stratumMeta:   stratumMeta,
	}, true
}

func predSymSetsEqual(a, b map[ast.PredicateSym]struct{}) bool {
	if len(a) != len(b) {
		return false
	}
	for sym := range a {
		if _, ok := b[sym]; !ok {
			return false
		}
	}
	return true
}

func sortedPredicateSyms(set map[ast.PredicateSym]struct{}) []ast.PredicateSym {
	out := make([]ast.PredicateSym, 0, len(set))
	for sym := range set {
		out = append(out, sym)
	}
	sortPredicateSyms(out)
	return out
}

func sortPredicateSyms(items []ast.PredicateSym) {
	slices.SortFunc(items, func(a, b ast.PredicateSym) int {
		if c := cmp.Compare(a.Symbol, b.Symbol); c != 0 {
			return c
		}
		return cmp.Compare(a.Arity, b.Arity)
	})
}

func sortedClauseStrings(clauses []ast.Clause) []string {
	out := make([]string, len(clauses))
	for i, c := range clauses {
		out[i] = c.String()
	}
	sort.Strings(out)
	return out
}

func canonicalDeclString(decl *ast.Decl) string {
	if decl == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(decl.DeclaredAtom.String())
	if len(decl.Descr) > 0 {
		b.WriteString(" descr [")
		for i, atom := range decl.Descr {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(atom.String())
		}
		b.WriteByte(']')
	}
	for _, bound := range decl.Bounds {
		b.WriteString(" bound [")
		for i, term := range bound.Bounds {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(term.String())
		}
		b.WriteByte(']')
	}
	if decl.Constraints != nil {
		b.WriteString(" inclusion [")
		for i, atom := range decl.Constraints.Consequences {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(atom.String())
		}
		for _, alt := range decl.Constraints.Alternatives {
			b.WriteString(" | ")
			for i, atom := range alt {
				if i > 0 {
					b.WriteString(", ")
				}
				b.WriteString(atom.String())
			}
		}
		b.WriteByte(']')
	}
	return b.String()
}

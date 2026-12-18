package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	mangleanalysis "codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"codeberg.org/TauCeti/mangle-go/parse"
)

type sharedResult struct {
	store  factstore.ReadOnlyFactStore
	counts map[ast.PredicateSym]int
}

type sharedJob struct {
	id            string
	info          *mangleanalysis.ProgramInfo
	strata        []mangleanalysis.Nodeset
	predToStratum map[ast.PredicateSym]int
	consumerIDs   []string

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
	sharedStores  map[ast.PredicateSym]factstore.ReadOnlyFactStore
	remaining     int
	stratumMeta   []mergedStratumMeta
	sharedCounts  map[ast.PredicateSym]int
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
		(extensional || len(decl.FunDeps()) == 0)
}

func buildSharedJob(
	root ast.PredicateSym,
	producers producerCatalog,
	jobs []*ruleRecord,
	consumers []int,
) (*sharedJob, bool) {
	catalogView, _ := catalogForRule(producers.sources, parse.SourceUnit{}, []string{root.Symbol})
	if perr := checkPureTimeFunctions(catalogView); perr != nil {
		return nil, false
	}
	if perr := checkFunDepsAndMergePredicates(catalogView); perr != nil {
		return nil, false
	}
	info, err := mangleanalysis.Analyze(catalogView, nil)
	if err != nil || len(info.InitialFacts) > 0 {
		return nil, false
	}
	if _, hasRoot := info.IdbPredicates[root]; !hasRoot {
		return nil, false
	}

	for p := range info.IdbPredicates {
		schemaDecl, ok := producers.schemaDecls[p]
		if !ok || schemaDecl.IsExtensional() || strings.HasPrefix(p.Symbol, "lintai.") {
			return nil, false
		}
		if !isPlainSharedDecl(info.Decls[p], false) {
			return nil, false
		}
	}

	edbSet := make(map[ast.PredicateSym]struct{})
	for _, clause := range info.Rules {
		if clause.HeadTime != nil || clause.Transform != nil {
			return nil, false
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
				return nil, false
			}
			if pred.IsBuiltin() {
				continue
			}
			if isExternalPredicate(info, pred) || strings.HasPrefix(pred.Symbol, "lintai.") {
				return nil, false
			}
			if _, isIDB := info.IdbPredicates[pred]; isIDB {
				continue
			}
			if _, isEDB := info.EdbPredicates[pred]; isEDB {
				edbSet[pred] = struct{}{}
				continue
			}
			return nil, false
		}
	}

	for e := range edbSet {
		schemaDecl, ok := producers.schemaDecls[e]
		if !ok || !schemaDecl.IsExtensional() || strings.HasPrefix(e.Symbol, "lintai.") {
			return nil, false
		}
		if !isPlainSharedDecl(info.Decls[e], true) {
			return nil, false
		}
	}

	prunedDecls := make(map[ast.PredicateSym]*ast.Decl, len(info.IdbPredicates)+len(edbSet))
	for p := range info.IdbPredicates {
		prunedDecls[p] = info.Decls[p]
	}
	for e := range edbSet {
		prunedDecls[e] = info.Decls[e]
	}

	prunedInfo := &mangleanalysis.ProgramInfo{
		EdbPredicates: edbSet,
		IdbPredicates: info.IdbPredicates,
		Rules:         info.Rules,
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

	consumerIDs := make([]string, len(consumers))
	for i, jobIdx := range consumers {
		consumerIDs[i] = jobs[jobIdx].metadata.ID
	}
	slices.Sort(consumerIDs)

	return &sharedJob{
		id:            fmt.Sprintf("%s/%d", root.Symbol, root.Arity),
		info:          prunedInfo,
		strata:        prunedStrata,
		predToStratum: prunedPredToStratum,
		consumerIDs:   consumerIDs,
		done:          make(chan struct{}),
	}, true
}

func planSharedEvaluations(
	jobs []*ruleRecord,
	producers producerCatalog,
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

	for _, entry := range producers.entries {
		ns := entry.description.Namespace
		for _, localName := range []string{"calls_reach", "imports_reach"} {
			root := ast.PredicateSym{Symbol: ns + "." + localName, Arity: 2}
			decl, ok := producers.schemaDecls[root]
			if !ok || decl.IsExtensional() {
				continue
			}

			var consumers []int
			for jobIdx, rule := range jobs {
				if rule == nil || rule.plan == nil || rule.plan.info == nil {
					continue
				}
				if _, usesRoot := rule.plan.info.IdbPredicates[root]; usesRoot {
					consumers = append(consumers, jobIdx)
				}
			}
			if len(consumers) < 2 {
				continue
			}

			sj, ok := buildSharedJob(root, producers, jobs, consumers)
			if !ok {
				continue
			}
			plan.jobs = append(plan.jobs, sj)
			for _, jobIdx := range consumers {
				plan.consumerDeps[jobIdx] = append(plan.consumerDeps[jobIdx], sj)
			}
		}
	}

	for jobIdx := range jobs {
		if len(plan.consumerDeps[jobIdx]) == 0 {
			plan.independentRules = append(plan.independentRules, jobIdx)
		} else {
			plan.consumerRules = append(plan.consumerRules, jobIdx)
		}
	}

	return plan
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
	baseReads := newRoutedReadSet()
	baseCounts, err := baseReads.add(assembled.base, job.info.EdbPredicates, assembled.factCounts)
	if err != nil {
		job.err = err
		if timing != nil {
			timing.ElapsedUS = durationUSPtr(time.Since(start))
		}
		return
	}
	if err := baseReads.validateProgram(job.info); err != nil {
		job.err = err
		if timing != nil {
			timing.ElapsedUS = durationUSPtr(time.Since(start))
		}
		return
	}

	evalInfo := job.info
	var planned joinPlan
	if !hooks.disableJoinReorder {
		knownCounts := collectKnownEDBCountsFromInfo(job.info, nil, baseCounts)
		planned = planJoinOrder(job.info, job.predToStratum, knownCounts)
		evalInfo = planned.info
	}
	if err := baseReads.validateProgram(evalInfo); err != nil {
		job.err = err
		if timing != nil {
			timing.ElapsedUS = durationUSPtr(time.Since(start))
		}
		return
	}

	evalAttempt := func(info *mangleanalysis.ProgramInfo) (*factstore.MultiIndexedArrayInMemoryStore, *countingFactStore, error) {
		rawDerived := factstore.NewMultiIndexedArrayInMemoryStore()
		counter := &countingFactStore{MultiIndexedArrayInMemoryStore: rawDerived, counts: make(map[ast.PredicateSym]int)}
		store := baseReads.store(counter)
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

	counts := make(map[ast.PredicateSym]int, len(job.info.IdbPredicates))
	totalRows := 0
	for sym := range job.info.IdbPredicates {
		n := counter.counts[sym]
		counts[sym] = n
		totalRows += n
	}

	job.result = &sharedResult{
		store:  rawDerived,
		counts: counts,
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

func pruneConsumerPlan(plan *rulePlan, inputs []consumerSharedInput, effectiveLimit int, withTiming bool) (prunedConsumerPlan, bool) {
	if plan == nil || plan.info == nil || len(inputs) == 0 {
		return prunedConsumerPlan{}, false
	}

	sharedPreds := make(map[ast.PredicateSym]struct{})
	predToSharedID := make(map[ast.PredicateSym]string)
	predCounts := make(map[ast.PredicateSym]int)
	sharedStores := make(map[ast.PredicateSym]factstore.ReadOnlyFactStore)
	sharedRows := 0

	for _, input := range inputs {
		if input.store == nil {
			continue
		}
		for sym := range input.predicates {
			if _, needed := plan.info.IdbPredicates[sym]; !needed {
				continue
			}
			if _, alreadyAssigned := sharedPreds[sym]; alreadyAssigned {
				continue
			}
			sharedPreds[sym] = struct{}{}
			sharedStores[sym] = input.store
			predToSharedID[sym] = input.id
			if n, ok := input.counts[sym]; ok {
				predCounts[sym] = n
				sharedRows += n
			}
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
		sharedStores:  sharedStores,
		remaining:     remaining,
		stratumMeta:   stratumMeta,
		sharedCounts:  predCounts,
	}, true
}

package engine

import (
	"context"
	"fmt"
	goruntime "runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"codeberg.org/TauCeti/mangle-go/factstore"
	"github.com/bigbizze/lintai/backend"
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/facts"
	"github.com/bigbizze/lintai/internal/rulepack"
	"github.com/bigbizze/lintai/internal/workspace"
	"github.com/bigbizze/lintai/observe"
	"github.com/bigbizze/lintai/suppressions"
)

type RulePolicy = workspace.RulePolicy

// ConfigLocations locates rule tables, options and entries in the workspace
// configuration file. Only the configuration loader of this module builds a
// non-zero value.
type ConfigLocations = workspace.ConfigLocations

// Config is the analysis policy bound to one session. Open normalizes and
// detaches it; a caller evaluating a different policy opens another session.
type Config struct {
	// WorkspaceRoot is resolved once by Open to a physical directory. Every
	// operation of the session reads and writes workspace files through it,
	// and producers receive it. Open another session to follow a moved link.
	// Absolute RulesLock and SuppressionsLocation paths under WorkspaceRoot
	// are moved onto the same physical directory.
	WorkspaceRoot string
	Rule          map[string]RulePolicy
	FactLimit     int
	// RuleWorkers bounds concurrent rule jobs. Zero selects GOMAXPROCS.
	RuleWorkers int
	Explain     bool
	// RulesLock selects an approval to enforce. Empty enforces none.
	RulesLock string
	// SuppressionsLocation is the path of the suppressions file, relative
	// to the workspace root when it is not absolute. The default is
	// lintai-suppressions.json at the workspace root. A missing file at
	// the default location suppresses nothing. A missing file at a
	// location that is set is an error, unless a suppression update records.
	SuppressionsLocation string
	// ConfigLocations locates rule tables, options and entries in the workspace
	// configuration file. The zero value locates nothing; findings are then
	// reported without a location.
	ConfigLocations ConfigLocations
}

// configLocation turns a range found in ConfigLocations into a diagnostic
// location named relative to the workspace root.
func (options Config) configLocation(found workspace.Range, ok bool) *diagnostics.SourceLocation {
	if !ok || options.ConfigLocations.File == "" {
		return nil
	}
	return &diagnostics.SourceLocation{
		File:      reportingName(options.WorkspaceRoot, options.ConfigLocations.File),
		StartLine: found.StartLine, StartColumn: found.StartColumn,
		EndLine: found.EndLine, EndColumn: found.EndColumn,
	}
}

// SuppressionUpdate is a one-shot write request for UpdateSuppressions.
type SuppressionUpdate struct {
	// All records every error-severity violation of the run.
	All bool
	// Rules records the error-severity violations of these rules.
	Rules []string
	// Prune lowers or removes entries that allow more violations than the
	// run found.
	Prune bool
}

func (update SuppressionUpdate) writing() bool {
	return update.All || len(update.Rules) > 0 || update.Prune
}

type Result struct {
	index         *fileIndex
	Diagnostics   []diagnostics.Diagnostic
	FactRevision  string
	RulesLoaded   int
	AnalyzedFiles []string
	// Warnings are messages for the user that are not diagnostics.
	Warnings []string
	// Suppressed are the violations that the suppressions file
	// suppressed. They are not in Diagnostics.
	Suppressed []diagnostics.Diagnostic
	// UnusedSuppressions are the entries of the suppressions file that
	// allow more violations than the run found. Each one is also an
	// unused_suppression diagnostic in Diagnostics.
	UnusedSuppressions []suppressions.Unused
	// SuppressionsPath is the absolute path of the suppressions file.
	SuppressionsPath string
	// SuppressionsWritten is true when the run wrote the suppressions
	// file.
	SuppressionsWritten bool
	// rules is the list that FilesResult.Rules reports.
	rules []RuleStatus
}

type Session struct {
	config        Config
	hooks         testHooks
	catalog       producerCatalog
	busy          chan struct{}
	closing       chan struct{}
	activeCancel  context.CancelFunc
	mu            sync.Mutex
	ruleEntries   map[string]*ruleEntry
	closed        bool
	closeOnce     sync.Once
	closeErr      error
	currentFacts  *composedFacts
	currentResult *publishedResult
}

// testHooks are in-package synchronization points for tests.
type testHooks struct {
	beforeCollect             func()
	beforeEvaluation          func()
	beforeSharedEvaluation    func(id string) error
	onUnitStoreReleased       func(id string)
	afterDispatch             func()
	beforeWrite               func()
	disableJoinReorder        bool
	disableSharedPrelude      bool
	enableVirtualReachability bool
	onVirtualAttempt          func(virtualAttemptEvent)
}

func virtualReachabilityEnabled(hooks testHooks, explain bool) bool {
	if explain || hooks.disableSharedPrelude {
		return false
	}
	return hooks.enableVirtualReachability
}

// Open binds each producer's validated description once. On success, the
// session owns the producers and closes them once. On error the caller retains
// ownership of every supplied producer.
func Open(config Config, producers ...backend.Producer) (*Session, error) {
	config, err := normalizeConfig(config)
	if err != nil {
		return nil, err
	}
	catalog, err := bindProducers(producers)
	if err != nil {
		return nil, err
	}
	return &Session{config: config, catalog: catalog, busy: make(chan struct{}, 1), closing: make(chan struct{})}, nil
}

func (e *Session) Close() error {
	e.closeOnce.Do(func() {
		e.mu.Lock()
		e.closed = true
		close(e.closing)
		if e.activeCancel != nil {
			e.activeCancel()
		}
		e.mu.Unlock()
		// Wait for the active caller to release the slot before disposing of
		// its resources. Queued callers wake directly on closing.
		e.busy <- struct{}{}
		defer func() { <-e.busy }()
		e.ruleEntries = nil
		e.currentFacts = nil
		e.currentResult = nil
		for _, entry := range e.catalog.entries {
			if err := entry.producer.Close(); err != nil && e.closeErr == nil {
				e.closeErr = err
			}
		}
	})
	return e.closeErr
}

func (e *Session) beginCheck(parent context.Context) (context.Context, func(), error) {
	if parent == nil {
		parent = context.Background()
	}
	select {
	case e.busy <- struct{}{}:
	default:
		select {
		case <-parent.Done():
			return nil, nil, parent.Err()
		case <-e.closing:
			return nil, nil, fmt.Errorf("engine is closed")
		case e.busy <- struct{}{}:
			if err := parent.Err(); err != nil {
				<-e.busy
				return nil, nil, err
			}
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		<-e.busy
		return nil, nil, fmt.Errorf("engine is closed")
	}
	ctx, cancel := context.WithCancel(parent)
	e.activeCancel = cancel
	return ctx, func() {
		cancel()
		e.mu.Lock()
		e.activeCancel = nil
		e.mu.Unlock()
		<-e.busy
	}, nil
}

// Check forces a full read-only analysis.
func (e *Session) Check(ctx context.Context) (Result, error) {
	return e.check(ctx, SuppressionUpdate{})
}

// UpdateSuppressions forces a full analysis and records or prunes suppression
// allowances once. Later operations never inherit the write.
func (e *Session) UpdateSuppressions(ctx context.Context, update SuppressionUpdate) (Result, error) {
	update.Rules = slices.Clone(update.Rules)
	if !update.writing() {
		return Result{}, fmt.Errorf("suppression update records or prunes nothing")
	}
	if err := validateSuppressionUpdate(update); err != nil {
		return Result{}, err
	}
	return e.check(ctx, update)
}

func (e *Session) check(ctx context.Context, update SuppressionUpdate) (Result, error) {
	checkCtx, finish, err := e.beginCheck(ctx)
	if err != nil {
		return Result{}, err
	}
	var recorder *timingRecorder
	if sink, _ := checkCtx.Value(timingSinkKey{}).(func(TimingReport)); sink != nil {
		recorder = newTimingRecorder(sink)
		defer recorder.emit()
	}
	defer finish()
	success := false
	defer func() {
		if !success {
			e.clearCurrent()
		}
	}()
	e.clearPublished()
	result, err := e.runAndPublish(checkCtx, update, observe.Full, recorder)
	if err != nil {
		return Result{}, err
	}
	success = true
	if recorder != nil {
		recorder.report.Complete = true
	}
	return cloneResult(result.result), nil
}

// RefreshFile validates or reanalyzes once and returns one document of the
// completed publication with its workspace problems. file is a name under the
// workspace root or an absolute path; the group carries the document name.
func (e *Session) RefreshFile(ctx context.Context, file string) (FilesResult, error) {
	return e.refresh(ctx, []string{documentName(e.config.WorkspaceRoot, file)}, false)
}

// RefreshAll validates once and returns every analyzed or diagnostic-bearing
// document of the resulting publication, in name order.
func (e *Session) RefreshAll(ctx context.Context) (FilesResult, error) {
	return e.refresh(ctx, nil, true)
}

func (e *Session) refresh(ctx context.Context, files []string, all bool) (FilesResult, error) {
	checkCtx, finish, err := e.beginCheck(ctx)
	if err != nil {
		return FilesResult{}, err
	}
	defer finish()
	success := false
	defer func() {
		if !success {
			e.clearCurrent()
		}
	}()
	e.mu.Lock()
	current := e.currentResult
	e.mu.Unlock()
	expectedPack := rulepack.ExpectedDigest(checkCtx)
	if current != nil && current.reusable && current.virtualEnabled == virtualReachabilityEnabled(e.hooks, e.config.Explain) && (expectedPack == "" || current.packDigest == expectedPack) {
		changed, err := current.observations.Changed(checkCtx, observe.Quick)
		if err != nil {
			return FilesResult{}, err
		}
		if changed == nil {
			e.mu.Lock()
			defer e.mu.Unlock()
			if e.closed {
				return FilesResult{}, fmt.Errorf("session is closed")
			}
			if err := checkCtx.Err(); err != nil {
				return FilesResult{}, err
			}
			success = true
			return current.project(files, all), nil
		}
	}
	e.clearPublished()
	current, err = e.runAndPublish(checkCtx, SuppressionUpdate{}, observe.Quick, nil)
	if err != nil {
		return FilesResult{}, err
	}
	success = true
	return current.project(files, all), nil
}

func (e *Session) clearPublished() {
	e.mu.Lock()
	e.currentResult = nil
	e.mu.Unlock()
}

func (e *Session) clearCurrent() {
	e.clearPublished()
	e.currentFacts = nil
}

// runAndPublish is called by the active operation.
func (e *Session) runAndPublish(checkCtx context.Context, update SuppressionUpdate, mode observe.Mode, recorder *timingRecorder) (*publishedResult, error) {
	config := e.config
	state, err := loadSuppressions(config, update)
	var result Result
	var run runInfo
	var evidence executionEvidence
	if err != nil {
		if config.RulesLock == "" {
			return nil, err
		}
		if usage := validateSuppressionUpdate(update); usage != nil {
			return nil, usage
		}
		result.Diagnostics = []diagnostics.Diagnostic{errorDiagnostic("rules-lock", "integrity", 0, "", nil, err.Error())}
		err = nil
	} else {
		result, run, evidence, err = e.analyzeWithEvidence(checkCtx, mode, state, recorder)
		if err != nil {
			return nil, err
		}
	}
	if err := checkCtx.Err(); err != nil {
		return nil, err
	}
	var write *suppressionWrite
	if run.lock != nil || config.RulesLock == "" {
		write, err = applySuppressions(config, update, state, run, evidence, &result)
	}
	if err != nil {
		return nil, err
	}
	reusable := evidence.reusable && !update.writing()
	published := newPublishedResult(result, config.WorkspaceRoot, verifiedSourceDigests(result, config.WorkspaceRoot, &evidence), observe.Union(evidence.observations, state.observations), reusable)
	published.packDigest = evidence.packDigest
	published.virtualEnabled = virtualReachabilityEnabled(e.hooks, config.Explain)
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil, fmt.Errorf("session is closed")
	}
	if err := checkCtx.Err(); err != nil {
		e.mu.Unlock()
		return nil, err
	}
	if write != nil {
		if err := commitSuppression(checkCtx, write); err != nil {
			e.mu.Unlock()
			return nil, err
		}
		published.result.SuppressionsWritten = true
	}
	e.currentResult = published
	e.mu.Unlock()
	return published, nil
}

// Current reads the last completed generation without refreshing it.
func (e *Session) Current() (Result, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return Result{}, fmt.Errorf("session is closed")
	}
	if e.currentResult == nil {
		return Result{}, fmt.Errorf("analysis results unavailable")
	}
	return cloneResult(e.currentResult.result), nil
}

// DiagnosticsFor reads this completed result without performing a check.
// file is a document name under the workspace root or an absolute path.
func (r Result) DiagnosticsFor(file string) []diagnostics.Diagnostic {
	items := make([]diagnostics.Diagnostic, 0)
	if r.index == nil {
		return items
	}
	for _, index := range r.index.byFile[documentName(r.index.root, file)] {
		items = append(items, r.Diagnostics[index])
	}
	return cloneDiagnostics(items)
}

func cloneDiagnostics(items []diagnostics.Diagnostic) []diagnostics.Diagnostic {
	if items == nil {
		return nil
	}
	cloned := append([]diagnostics.Diagnostic{}, items...)
	for i := range cloned {
		if items[i].SourceLocation != nil {
			value := *items[i].SourceLocation
			cloned[i].SourceLocation = &value
		}
		if items[i].EntityIdentity != nil {
			value := *items[i].EntityIdentity
			cloned[i].EntityIdentity = &value
		}
		if items[i].ConfigEntry != nil {
			value := *items[i].ConfigEntry
			cloned[i].ConfigEntry = &value
		}
		cloned[i].Explanation = append([]string(nil), items[i].Explanation...)
		cloned[i].Provenance.ProducerNamespaces = append([]string(nil), items[i].Provenance.ProducerNamespaces...)
	}
	return cloned
}

func cloneResult(result Result) Result {
	result.Diagnostics = cloneDiagnostics(result.Diagnostics)
	result.Suppressed = cloneDiagnostics(result.Suppressed)
	result.AnalyzedFiles = append([]string(nil), result.AnalyzedFiles...)
	result.Warnings = append([]string(nil), result.Warnings...)
	result.UnusedSuppressions = append([]suppressions.Unused(nil), result.UnusedSuppressions...)
	return result
}

func (e *Session) analyzeWithEvidence(ctx context.Context, mode observe.Mode, state suppressionsState, recorder *timingRecorder) (Result, runInfo, executionEvidence, error) {
	config := e.config
	run := runInfo{
		root:       config.WorkspaceRoot,
		evaluated:  make(map[string]struct{}),
		completed:  make(map[string]struct{}),
		known:      make(map[string]struct{}),
		coverage:   make(map[string]map[string]map[string]struct{}),
		assertions: make(map[string]map[string]assertionSchema),

		configFindings: make(map[string]struct{}),
	}
	evidence := executionEvidence{reusable: true}
	if err := ctx.Err(); err != nil {
		return Result{}, run, evidence, err
	}
	integrity := func(err error) (Result, runInfo, executionEvidence, error) {
		evidence.reusable = false
		return Result{Diagnostics: []diagnostics.Diagnostic{errorDiagnostic("rules-lock", "integrity", 0, "", nil, err.Error())}}, run, evidence, nil
	}
	var prepareStart time.Time
	if recorder != nil {
		prepareStart = time.Now()
		defer func() {
			if recorder.report.PrepareUS == nil {
				recorder.report.PrepareUS = durationUSPtr(time.Since(prepareStart))
			}
		}()
	}
	producerCatalog := e.catalog
	ruleCatalog, err := openRuleCatalog(ctx, config.WorkspaceRoot, e)
	if err != nil {
		if config.RulesLock != "" {
			return integrity(err)
		}
		return Result{}, run, evidence, err
	}
	defer ruleCatalog.close()
	evidence.packDigest = ruleCatalog.digest
	evidence.observations = ruleCatalog.observations
	// An operation-local pack has no persistent observation to validate later.
	evidence.reusable = !ruleCatalog.operationPack
	if config.RulesLock != "" {
		lock, err := ReadRulesLock(config.RulesLock)
		if err != nil {
			return integrity(err)
		}
		if lock.Suppressions, err = allowanceKeys(config.WorkspaceRoot, lock.Suppressions); err != nil {
			return integrity(fmt.Errorf("rules lock %s: %w", config.RulesLock, err))
		}
		if err := lock.verify(config, ruleCatalog.digest, producerCatalog); err != nil {
			return integrity(err)
		}
		if _, failures := suppressions.Limit(state.file, lock.Suppressions); len(failures) > 0 {
			evidence.reusable = false
			items := allowanceDiagnostics(state.path, failures, "", nil)
			sortDiagnostics(items)
			return Result{Diagnostics: items}, run, evidence, nil
		}
		run.lock = &lock
		evidence.observations = observe.Union(evidence.observations, lock.observations)
	}
	run.complete = true
	if err := ruleCatalog.loadMetadata(ctx, true); err != nil {
		return Result{}, run, evidence, err
	}
	knownRules, loaded := classifyRuleIDs(ruleCatalog, config)
	generateRulePrograms(ruleCatalog, config)
	for _, rule := range ruleCatalog.rules {
		if rule.loadError != nil {
			run.complete = false
		}
	}
	prepareRulePlans(ruleCatalog, producerCatalog, virtualReachabilityEnabled(e.hooks, config.Explain))
	jobs, requested := ruleRelationDemand(ruleCatalog)
	if recorder != nil {
		recorder.report.PrepareUS = durationUSPtr(time.Since(prepareStart))
		recorder.initJobs(jobs)
	}
	if e.hooks.beforeCollect != nil {
		e.hooks.beforeCollect()
	}
	var collectStart time.Time
	if recorder != nil {
		collectStart = time.Now()
	}
	assembled, err := producerCatalog.collect(ctx, config.WorkspaceRoot, requested, e.currentFacts, mode)
	if recorder != nil {
		recorder.report.CollectUS = durationUSPtr(time.Since(collectStart))
	}
	if err != nil {
		return Result{}, run, evidence, err
	}
	if recorder != nil {
		recorder.setBase(assembled.factCounts)
	}
	if len(jobs) > 0 {
		e.currentFacts = &assembled
	} else {
		e.currentFacts = nil
	}
	result := Result{
		RulesLoaded:   loaded,
		FactRevision:  assembled.snapshotID,
		AnalyzedFiles: sortedSet(assembled.analyzedFiles),
		Warnings:      collectClosureWarnings(jobs),
		rules:         ruleStatuses(ruleCatalog, config),
	}
	evidence.observations = observe.Union(evidence.observations, assembled.observations)
	evidence.reusable = evidence.reusable && assembled.reusableFromObservations
	producerNames := append([]string(nil), assembled.namespaces...)
	run.producerNames = producerNames
	evidence.sourceDigests = assembled.sourceDigests
	evidence.digestOwners = assembled.digestOwners
	evidence.anchors = assembled.anchors
	evidence.anchorOwners = assembled.anchorOwners
	run.factRevision = assembled.snapshotID
	run.known = knownRules
	var dispatchStart time.Time
	if recorder != nil {
		dispatchStart = time.Now()
	}
	outcomes, dispatchErr := dispatchRuleJobs(ctx, jobs, producerCatalog, assembled, config, e.hooks, recorder)
	if recorder != nil {
		recorder.report.DispatchUS = durationUSPtr(time.Since(dispatchStart))
	}
	if dispatchErr != nil {
		return Result{}, run, evidence, dispatchErr
	}
	outcomeOf := make(map[*ruleRecord]ruleOutcome, len(outcomes))
	for index, outcome := range outcomes {
		rule := jobs[index]
		outcomeOf[rule] = outcome
		if outcome.completed {
			rule.disposition = ruleCompleted
			run.completed[outcome.ruleID] = struct{}{}
			run.coverage[outcome.ruleID] = outcome.coverage
			run.assertions[outcome.ruleID] = outcome.assertions
			if outcome.configFindings > 0 {
				run.configFindings[outcome.ruleID] = struct{}{}
			}
		} else {
			rule.disposition = ruleFailed
		}
	}
	// Each diagnostic keeps the typed finding it came from, so suppression
	// decisions read the finding itself.
	var items []diagnostics.Diagnostic
	var findings []*violation
	for _, rule := range ruleCatalog.rules {
		items = append(items, rule.diagnostics...)
		findings = append(findings, make([]*violation, len(rule.diagnostics))...)
		outcome := outcomeOf[rule]
		for index, item := range outcome.diagnostics {
			var finding *violation
			if outcome.completed {
				finding = &outcome.findings[index]
			}
			items, findings = append(items, item), append(findings, finding)
		}
	}
	unknown := unknownPolicyRules(config, knownRules)
	items, findings = append(items, unknown...), append(findings, make([]*violation, len(unknown))...)
	stampDiagnostics(items, assembled.snapshotID, producerNames)
	result.Diagnostics, evidence.findings = items, findings
	assembleSeverity(config, &result, &run)
	return result, run, evidence, nil
}

// Severity is presentation policy. Successful outcomes remain available when
// an enabled rule changes between warning and error. A rule with a
// configuration finding has incomplete evidence for the failed entries, so it
// gets no coverage for unused suppressions and pruning.
func assembleSeverity(options Config, result *Result, run *runInfo) {
	run.evaluated = make(map[string]struct{})
	for ruleID := range run.completed {
		if _, failedEntry := run.configFindings[ruleID]; failedEntry {
			continue
		}
		if severityOf(options, ruleID) == diagnostics.SeverityError {
			run.evaluated[ruleID] = struct{}{}
		}
	}
	for index := range result.Diagnostics {
		item := &result.Diagnostics[index]
		if item.DiagnosticKind == diagnostics.KindArchitectureViolation {
			item.Severity = severityOf(options, item.RuleID)
		}
	}
}

// analyze is a package-private convenience for tests that exercise
// diagnostics and run eligibility without inspecting typed outcomes.
func (e *Session) analyze(ctx context.Context) (Result, runInfo, error) {
	state, err := loadSuppressions(e.config, SuppressionUpdate{})
	if err != nil {
		return Result{}, runInfo{}, err
	}
	result, run, _, err := e.analyzeWithEvidence(ctx, observe.Full, state, nil)
	return result, run, err
}

type ruleOutcome struct {
	ruleID      string
	completed   bool
	diagnostics []diagnostics.Diagnostic
	findings    []violation
	coverage    map[string]map[string]struct{}
	assertions  map[string]assertionSchema
	// configFindings counts the rows of configuration predicates.
	configFindings int
}

type executionEvidence struct {
	sourceDigests map[string]string
	digestOwners  map[string]map[string]struct{}
	packDigest    string
	// findings holds the typed finding of each diagnostic in Result.Diagnostics
	// at the same index, or nil.
	findings     []*violation
	anchors      map[string]facts.AnchorSupport
	anchorOwners map[string]string
	observations observe.Set
	reusable     bool
}

func (rule *ruleRecord) release() {
	if rule.loaded != nil {
		rule.loaded.Close()
		rule.loaded = nil
	}
	rule.plan = nil
}

type poolWorkItem struct {
	sharedIndex int
	ruleIndex   int
}

func dispatchRuleJobs(ctx context.Context, jobs []*ruleRecord, producers producerCatalog, assembled composedFacts, options Config, hooks testHooks, recorder *timingRecorder) ([]ruleOutcome, error) {
	if len(jobs) == 0 {
		return nil, ctx.Err()
	}

	shared := planSharedEvaluations(jobs, producers, options.Explain, hooks)
	var jobTimings []RuleTiming
	if recorder != nil {
		jobTimings = recorder.report.Rules
	}

	workers := options.RuleWorkers
	if workers == 0 {
		workers = goruntime.GOMAXPROCS(0)
		if workers < 1 {
			workers = 1
		}
	}

	workQueue := make([]poolWorkItem, 0, len(shared.units)+len(jobs))
	if workers == 1 {
		// One worker runs the queue in order. Interleaving each consumer directly
		// after the last unit it holds releases that store before the next unit runs.
		unitPos := make(map[*catalogUnitRun]int, len(shared.units))
		for i, run := range shared.units {
			unitPos[run] = i
		}
		consumersAfter := make([][]int, len(shared.units))
		for _, idx := range shared.consumerRules {
			last := 0
			for _, dep := range shared.consumerPlans[idx].heldDeps {
				last = max(last, unitPos[dep])
			}
			consumersAfter[last] = append(consumersAfter[last], idx)
		}
		for i := range shared.units {
			workQueue = append(workQueue, poolWorkItem{sharedIndex: i, ruleIndex: -1})
			for _, idx := range consumersAfter[i] {
				workQueue = append(workQueue, poolWorkItem{sharedIndex: -1, ruleIndex: idx})
			}
		}
		for _, idx := range shared.independentRules {
			workQueue = append(workQueue, poolWorkItem{sharedIndex: -1, ruleIndex: idx})
		}
	} else {
		// Enqueue catalog SCC units in topological order (tie-broken by unitID),
		// followed by independent rules, then consumer rules.
		for i := range shared.units {
			workQueue = append(workQueue, poolWorkItem{sharedIndex: i, ruleIndex: -1})
		}
		for _, idx := range shared.independentRules {
			workQueue = append(workQueue, poolWorkItem{sharedIndex: -1, ruleIndex: idx})
		}
		for _, idx := range shared.consumerRules {
			workQueue = append(workQueue, poolWorkItem{sharedIndex: -1, ruleIndex: idx})
		}
	}
	if workers > len(workQueue) {
		workers = len(workQueue)
	}

	outcomes := make([]ruleOutcome, len(jobs))
	workChan := make(chan poolWorkItem)
	var group sync.WaitGroup

	for worker := 0; worker < workers; worker++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for item := range workChan {
				if item.sharedIndex >= 0 {
					runCatalogUnit(ctx, shared.units[item.sharedIndex], assembled, options, hooks)
					continue
				}
				index := item.ruleIndex
				rule := jobs[index]
				var jobTiming *RuleTiming
				if jobTimings != nil {
					jobTiming = &jobTimings[index]
				}
				func() {
					cp, isConsumer := shared.consumerPlans[index]
					if isConsumer {
						defer func() {
							for _, dep := range cp.heldDeps {
								dep.releaseUser()
							}
						}()
					}
					defer rule.release()

					var sharedInputs map[string]consumerSharedInput
					if isConsumer {
						inputs, failedErr, cancelled := awaitConsumerInputs(ctx, cp)
						if cancelled {
							return
						}
						if failedErr != nil {
							if jobTiming != nil {
								jobTiming.Status = TimingStatusFailed
								jobTiming.ElapsedUS = durationUSPtr(0)
							}
							outcomes[index] = ruleOutcome{
								ruleID:      rule.metadata.ID,
								diagnostics: []diagnostics.Diagnostic{errorDiagnostic(rule.metadata.ID, "evaluation", rule.metadata.Version, "", nil, failedErr.Error())},
							}
							return
						}
						sharedInputs = inputs
					}
					outcomes[index] = runPreparedRule(ctx, rule, assembled, options, hooks, jobTiming, sharedInputs)
				}()
			}
		}()
	}
	dispatched := 0
dispatch:
	for _, item := range workQueue {
		if err := ctx.Err(); err != nil {
			break
		}
		select {
		case <-ctx.Done():
			break dispatch
		case workChan <- item:
			dispatched++
		}
	}
	close(workChan)
	if hooks.afterDispatch != nil {
		hooks.afterDispatch()
	}
	group.Wait()
	for _, item := range workQueue[dispatched:] {
		if item.sharedIndex >= 0 {
			run := shared.units[item.sharedIndex]
			for _, dep := range run.deps {
				dep.releaseUser()
			}
			close(run.done)
			continue
		}
		idx := item.ruleIndex
		jobs[idx].release()
		if cp, ok := shared.consumerPlans[idx]; ok {
			for _, dep := range cp.heldDeps {
				dep.releaseUser()
			}
		}
	}
	if recorder != nil && len(shared.units) > 0 {
		recorder.setShared(shared.units)
	}
	if err := ctx.Err(); err != nil {
		for _, rule := range jobs {
			rule.release()
		}
		return nil, err
	}
	return outcomes, nil
}

func awaitConsumerInputs(ctx context.Context, cp consumerRulePlan) (map[string]consumerSharedInput, error, bool) {
	_, minFailErr, cancelled := awaitCatalogDeps(ctx, cp.heldDeps)
	if cancelled {
		return nil, nil, true
	}
	if minFailErr != nil {
		return nil, minFailErr, false
	}
	inputs := make(map[string]consumerSharedInput, len(cp.transitiveDeps))
	loadAll := len(cp.heldDeps) == len(cp.transitiveDeps)
	for _, u := range cp.transitiveDeps {
		var store factstore.ReadOnlyFactStore
		var graph *virtualGraph
		if loadAll || slices.Contains(cp.heldDeps, u) {
			if u.unit.virtual {
				graph = u.loadGraph()
			} else {
				store = u.loadStore()
			}
		}
		var orientation virtualClosureOrientation
		if u.unit.virtual && u.unit.virtualDef != nil {
			orientation = u.unit.virtualDef.orientation
		}
		inputs[u.unit.id] = consumerSharedInput{
			store:       store,
			graph:       graph,
			virtual:     u.unit.virtual,
			orientation: orientation,
			predicates:  u.unit.predSet,
			counts:      u.counts,
		}
	}
	return inputs, nil, false
}

func runPreparedRule(ctx context.Context, rule *ruleRecord, assembled composedFacts, options Config, hooks testHooks, jobTiming *RuleTiming, sharedInputs map[string]consumerSharedInput) (outcome ruleOutcome) {
	if jobTiming != nil {
		jobStart := time.Now()
		defer func() {
			if outcome.completed {
				jobTiming.Status = TimingStatusCompleted
			} else {
				jobTiming.Status = TimingStatusFailed
			}
			jobTiming.ElapsedUS = durationUSPtr(time.Since(jobStart))
		}()
	}
	outcome = ruleOutcome{ruleID: rule.metadata.ID}
	violations, perr := rule.plan.evaluate(assembled.base, assembled.factCounts, assembled.anchors, assembled.reportable, evalOptions{
		ctx: ctx, ruleID: rule.metadata.ID, factLimit: options.FactLimit, explain: options.Explain, beforeEvaluation: hooks.beforeEvaluation,
		onVirtualAttempt: hooks.onVirtualAttempt, timing: jobTiming, disableJoinReorder: hooks.disableJoinReorder, shared: sharedInputs,
	})
	if perr != nil {
		outcome.diagnostics = []diagnostics.Diagnostic{errorDiagnostic(rule.metadata.ID, perr.phase, rule.metadata.Version, "", nil, perr.Error())}
		return outcome
	}
	for index := range violations {
		violations[index].ruleID = rule.metadata.ID
	}
	provisional := make([]diagnostics.Diagnostic, 0, len(violations))
	for _, item := range violations {
		message, err := rule.loaded.Message(item.row, item.predicate)
		if err != nil {
			outcome.diagnostics = []diagnostics.Diagnostic{errorDiagnostic(rule.metadata.ID, "message", rule.metadata.Version, "", nil, err.Error())}
			return outcome
		}
		if item.config {
			finding := diagnostics.Diagnostic{
				RuleID: rule.metadata.ID, AssertionID: item.predicate,
				DiagnosticKind: diagnostics.KindRuleConfigurationError, Severity: diagnostics.SeverityError,
				Message:        message,
				Provenance:     diagnostics.Provenance{RuleVersion: rule.metadata.Version},
				Explanation:    append([]string(nil), item.explanation...),
				SourceLocation: options.configLocation(options.ConfigLocations.Option(rule.metadata.ID, item.pointer)),
				ConfigEntry:    &diagnostics.ConfigEntry{Pointer: item.pointer},
			}
			provisional = append(provisional, finding)
			outcome.configFindings++
			continue
		}
		location := item.location
		provisional = append(provisional, diagnostics.Diagnostic{
			RuleID: rule.metadata.ID, AssertionID: item.predicate,
			DiagnosticKind: diagnostics.KindArchitectureViolation, Severity: rule.severity,
			Message: message, SourceLocation: &location,
			EntityIdentity: &diagnostics.EntityIdentity{SemanticKey: item.anchor},
			Provenance:     diagnostics.Provenance{RuleVersion: rule.metadata.Version},
			Explanation:    append([]string(nil), item.explanation...),
		})
	}
	outcome.coverage = make(map[string]map[string]struct{})
	for pred := range rule.plan.basePredicates {
		namespace, _, _ := strings.Cut(pred.Symbol, ".")
		outcome.coverage[namespace] = assembled.producerFiles[namespace]
	}
	outcome.assertions = make(map[string]assertionSchema)
	for _, decl := range rule.plan.reportDecls {
		sym := decl.DeclaredAtom.Predicate
		columns := make([]string, len(decl.DeclaredAtom.Args))
		for i, arg := range decl.DeclaredAtom.Args {
			columns[i] = fmt.Sprint(arg)
		}
		outcome.assertions[sym.Symbol] = assertionSchema{arity: sym.Arity, columns: columns}
	}
	outcome.findings = violations
	outcome.diagnostics = provisional
	outcome.completed = true
	return outcome
}

func sortedSet(values map[string]struct{}) []string {
	result := make([]string, 0, len(values))
	for value := range values {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func ruleIDOrPath(ruleID, rulePath string) string {
	if ruleID != "" {
		return ruleID
	}
	return rulePath
}

// stampDiagnostics attaches the final provenance once to every diagnostic of
// the completed analysis.
func stampDiagnostics(items []diagnostics.Diagnostic, factRevision string, namespaces []string) {
	for index := range items {
		items[index].Provenance.FactRevision = factRevision
		items[index].Provenance.ProducerNamespaces = append([]string(nil), namespaces...)
	}
}

func severityOf(options Config, id string) diagnostics.Severity {
	if level := options.Rule[id].Severity; level != "" {
		return diagnostics.Severity(level)
	}
	return diagnostics.SeverityError
}

func unknownPolicyRules(options Config, known map[string]struct{}) []diagnostics.Diagnostic {
	ids := make([]string, 0)
	for id := range options.Rule {
		if _, ok := known[id]; !ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	result := make([]diagnostics.Diagnostic, 0, len(ids))
	for _, id := range ids {
		item := errorDiagnostic(id, "config", 0, "", nil, fmt.Sprintf("policy is configured for rule %q, but no loaded rule has this id", id))
		item.SourceLocation = options.configLocation(options.ConfigLocations.RuleTable(id))
		result = append(result, item)
	}
	return result
}

func sortDiagnostics(allDiagnostics []diagnostics.Diagnostic) {
	sort.SliceStable(allDiagnostics, func(left, right int) bool {
		return compareDiagnostics(allDiagnostics[left], allDiagnostics[right]) < 0
	})
}

func compareDiagnostics(left, right diagnostics.Diagnostic) int {
	var leftLocation, rightLocation diagnostics.SourceLocation
	if left.SourceLocation != nil {
		leftLocation = *left.SourceLocation
	}
	if right.SourceLocation != nil {
		rightLocation = *right.SourceLocation
	}
	if c := strings.Compare(leftLocation.File, rightLocation.File); c != 0 {
		return c
	}
	if c := leftLocation.StartLine - rightLocation.StartLine; c != 0 {
		return c
	}
	if c := leftLocation.StartColumn - rightLocation.StartColumn; c != 0 {
		return c
	}
	if c := strings.Compare(left.RuleID, right.RuleID); c != 0 {
		return c
	}
	if c := strings.Compare(left.AssertionID, right.AssertionID); c != 0 {
		return c
	}
	leftAnchor, rightAnchor := "", ""
	if left.EntityIdentity != nil {
		leftAnchor = left.EntityIdentity.SemanticKey
	}
	if right.EntityIdentity != nil {
		rightAnchor = right.EntityIdentity.SemanticKey
	}
	if c := strings.Compare(leftAnchor, rightAnchor); c != 0 {
		return c
	}
	leftPointer, rightPointer := "", ""
	if left.ConfigEntry != nil {
		leftPointer = left.ConfigEntry.Pointer
	}
	if right.ConfigEntry != nil {
		rightPointer = right.ConfigEntry.Pointer
	}
	if c := strings.Compare(leftPointer, rightPointer); c != 0 {
		return c
	}
	if c := strings.Compare(left.Phase, right.Phase); c != 0 {
		return c
	}
	return strings.Compare(left.Message, right.Message)
}

// errorDiagnostic reports a rule that could not run. Its severity is always
// error, whatever the configured severity of the rule, so a broken rule
// cannot pass silently.
func errorDiagnostic(ruleID, phase string, ruleVersion int, factRevision string, producers []string, message string) diagnostics.Diagnostic {
	return diagnostics.Diagnostic{
		RuleID:         ruleID,
		AssertionID:    "default",
		DiagnosticKind: diagnostics.KindRuleExecutionError,
		Severity:       diagnostics.SeverityError,
		Message:        message,
		Phase:          phase,
		Provenance: diagnostics.Provenance{
			FactRevision:       factRevision,
			RuleVersion:        ruleVersion,
			ProducerNamespaces: append([]string(nil), producers...),
		},
	}
}

package engine

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	mangleanalysis "codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	mangleengine "codeberg.org/TauCeti/mangle-go/engine"
	"codeberg.org/TauCeti/mangle-go/factstore"
)

const (
	TimingReportVersion = 2

	TimingStatusCompleted = "completed"
	TimingStatusFailed    = "failed"
	TimingStatusSkipped   = "skipped"
	TimingStatusCancelled = "cancelled"

	TimingStrategyOriginal  = "original"
	TimingStrategyReordered = "reordered"
	TimingStrategyShared    = "shared"
)

// TimingReport summarizes monotonic elapsed durations and relation sizes for
// one engine operation.
type TimingReport struct {
	Version    int               `json:"version"`
	Complete   bool              `json:"complete"`
	TotalUS    int64             `json:"total_us"`
	PrepareUS  *int64            `json:"prepare_us"`
	CollectUS  *int64            `json:"collect_us"`
	DispatchUS *int64            `json:"dispatch_us"`
	Base       []PredicateTiming `json:"base"`
	Rules      []RuleTiming      `json:"rules"`
	Shared     []SharedTiming    `json:"shared"`
}

// PredicateTiming records a predicate's qualified name, arity and row count.
type PredicateTiming struct {
	Name  string `json:"name"`
	Arity int    `json:"arity"`
	Rows  int    `json:"rows"`
}

// RuleTiming records elapsed durations and stratum statistics for one planned
// rule job.
type RuleTiming struct {
	ID           string          `json:"id"`
	Path         string          `json:"path"`
	Status       string          `json:"status"`
	ElapsedUS    *int64          `json:"elapsed_us"`
	EvaluationUS *int64          `json:"evaluation_us"`
	FallbackUS   *int64          `json:"fallback_us,omitempty"`
	Strata       []StratumTiming `json:"strata"`
}

// StratumTiming records one evaluated Mangle stratum in execution order.
type StratumTiming struct {
	Predicates []PredicateTiming `json:"predicates"`
	ElapsedUS  *int64            `json:"elapsed_us"`
	Strategy   string            `json:"strategy"`
	SharedID   string            `json:"shared_id,omitempty"`
	Recursive  bool              `json:"recursive"`
}

// SharedTiming records a shared catalog SCC computation.
type SharedTiming struct {
	ID         string            `json:"id"`
	Status     string            `json:"status"`
	Predicates []PredicateTiming `json:"predicates"`
	Consumers  []string          `json:"consumers"`
	Rows       int               `json:"rows"`
	ElapsedUS  *int64            `json:"elapsed_us"`
}

type timingSinkKey struct{}

// WithTimingSink attaches a callback that receives one timing report when the
// engine check operation using ctx finishes. A nil sink disables recording.
func WithTimingSink(ctx context.Context, sink func(TimingReport)) context.Context {
	return context.WithValue(ctx, timingSinkKey{}, sink)
}

type timingRecorder struct {
	sink   func(TimingReport)
	start  time.Time
	report TimingReport
}

func newTimingRecorder(sink func(TimingReport)) *timingRecorder {
	return &timingRecorder{
		sink:  sink,
		start: time.Now(),
		report: TimingReport{
			Version: TimingReportVersion,
			Base:    []PredicateTiming{},
			Rules:   []RuleTiming{},
			Shared:  []SharedTiming{},
		},
	}
}

func (r *timingRecorder) setBase(counts map[ast.PredicateSym]int) {
	base := make([]PredicateTiming, 0, len(counts))
	for sym, rows := range counts {
		base = append(base, PredicateTiming{
			Name:  sym.Symbol,
			Arity: sym.Arity,
			Rows:  rows,
		})
	}
	sortPredicateTimings(base)
	r.report.Base = base
}

func (r *timingRecorder) initJobs(jobs []*ruleRecord) {
	r.report.Rules = make([]RuleTiming, len(jobs))
	for i, job := range jobs {
		r.report.Rules[i] = RuleTiming{
			ID:     job.metadata.ID,
			Path:   job.path,
			Status: TimingStatusCancelled,
			Strata: []StratumTiming{},
		}
	}
}

func (r *timingRecorder) setShared(units []*catalogUnitRun) {
	r.report.Shared = make([]SharedTiming, len(units))
	for i, run := range units {
		preds := make([]PredicateTiming, 0, len(run.unit.preds))
		totalRows := 0
		for _, sym := range run.unit.preds {
			rows := 0
			if run.status == TimingStatusCompleted {
				rows = run.counts[sym]
			}
			totalRows += rows
			preds = append(preds, PredicateTiming{
				Name:  sym.Symbol,
				Arity: sym.Arity,
				Rows:  rows,
			})
		}
		sortPredicateTimings(preds)
		consumers := slices.Clone(run.consumerIDs)
		if consumers == nil {
			consumers = []string{}
		}
		var elapsedUS *int64
		if run.elapsed != nil {
			elapsedUS = durationUSPtr(*run.elapsed)
		}
		r.report.Shared[i] = SharedTiming{
			ID:         run.unit.id,
			Status:     run.status,
			Predicates: preds,
			Consumers:  consumers,
			Rows:       totalRows,
			ElapsedUS:  elapsedUS,
		}
	}
}

func (r *timingRecorder) emit() {
	slices.SortFunc(r.report.Rules, func(a, b RuleTiming) int {
		if c := cmp.Compare(a.ID, b.ID); c != 0 {
			return c
		}
		return cmp.Compare(a.Path, b.Path)
	})
	slices.SortFunc(r.report.Shared, func(a, b SharedTiming) int {
		return cmp.Compare(a.ID, b.ID)
	})
	r.report.TotalUS = max(time.Since(r.start).Microseconds(), 0)
	r.sink(r.report)
}

func durationUSPtr(d time.Duration) *int64 {
	us := max(d.Microseconds(), 0)
	return &us
}

func sortPredicateTimings(items []PredicateTiming) {
	slices.SortFunc(items, func(a, b PredicateTiming) int {
		if c := cmp.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return cmp.Compare(a.Arity, b.Arity)
	})
}

func computeRecursiveStrata(info *mangleanalysis.ProgramInfo, strata []mangleanalysis.Nodeset, predToStratum map[ast.PredicateSym]int) map[int]bool {
	rec := make(map[int]bool)
	for idx, nodeset := range strata {
		if len(nodeset) > 1 {
			rec[idx] = true
		}
	}
	if info == nil {
		return rec
	}
	for _, clause := range info.Rules {
		if isRecursiveClause(clause, predToStratum) {
			if s, ok := predToStratum[clause.Head.Predicate]; ok {
				rec[s] = true
			}
		}
	}
	return rec
}

func isInternalTimingPredicate(sym ast.PredicateSym) bool {
	return sym.IsInternalPredicate() || strings.HasPrefix(sym.Symbol, "__demand_seed_")
}

func buildMergedStrataTimings(layout []plannedStratumMeta, sharedCounts map[ast.PredicateSym]int, stats mangleengine.Stats, counts map[ast.PredicateSym]int, reorderedStrata map[int]bool, recursiveStrata map[int]bool) []StratumTiming {
	strata := make([]StratumTiming, 0, len(layout))
	for _, entry := range layout {
		if entry.shared {
			preds := make([]PredicateTiming, len(entry.predicates))
			for i, sym := range entry.predicates {
				preds[i] = PredicateTiming{
					Name:  sym.Symbol,
					Arity: sym.Arity,
					Rows:  sharedCounts[sym],
				}
			}
			strata = append(strata, StratumTiming{
				Predicates: preds,
				ElapsedUS:  nil,
				Strategy:   TimingStrategyShared,
				SharedID:   entry.sharedUnitID,
				Recursive:  entry.recursive,
			})
			continue
		}
		if entry.physIdx >= 0 && entry.physIdx < len(stats.Strata) {
			if st, ok := buildStratumTiming(entry.physIdx, stats.Strata[entry.physIdx], stats, counts, reorderedStrata, recursiveStrata); ok {
				strata = append(strata, st)
			}
		}
	}
	return strata
}

func buildStrataTimings(stats mangleengine.Stats, counts map[ast.PredicateSym]int, reorderedStrata map[int]bool, recursiveStrata map[int]bool) []StratumTiming {
	strata := make([]StratumTiming, 0, len(stats.Strata))
	for i, syms := range stats.Strata {
		if st, ok := buildStratumTiming(i, syms, stats, counts, reorderedStrata, recursiveStrata); ok {
			strata = append(strata, st)
		}
	}
	return strata
}

func buildStratumTiming(i int, syms []ast.PredicateSym, stats mangleengine.Stats, counts map[ast.PredicateSym]int, reorderedStrata map[int]bool, recursiveStrata map[int]bool) (StratumTiming, bool) {
	predicates := make([]PredicateTiming, 0, len(syms))
	for _, sym := range syms {
		if isInternalTimingPredicate(sym) {
			continue
		}
		predicates = append(predicates, PredicateTiming{
			Name:  sym.Symbol,
			Arity: sym.Arity,
			Rows:  counts[sym],
		})
	}
	if len(predicates) == 0 {
		return StratumTiming{}, false
	}
	sortPredicateTimings(predicates)
	var elapsed *int64
	if i < len(stats.Duration) {
		elapsed = durationUSPtr(stats.Duration[i])
	}
	strategy := TimingStrategyOriginal
	if reorderedStrata[i] {
		strategy = TimingStrategyReordered
	}
	return StratumTiming{
		Predicates: predicates,
		ElapsedUS:  elapsed,
		Strategy:   strategy,
		Recursive:  recursiveStrata[i],
	}, true
}

// countingFactStore wraps a job's private derived store to count successful Add
// calls per non-internal predicate without scanning the store after evaluation.
type countingFactStore struct {
	*factstore.MultiIndexedArrayInMemoryStore
	counts map[ast.PredicateSym]int
}

func (c *countingFactStore) Add(atom ast.Atom) bool {
	if !c.MultiIndexedArrayInMemoryStore.Add(atom) {
		return false
	}
	if !isInternalTimingPredicate(atom.Predicate) {
		c.counts[atom.Predicate]++
	}
	return true
}

func (c *countingFactStore) Merge(other factstore.ReadOnlyFactStore) {
	for _, pred := range other.ListPredicates() {
		_ = other.GetFacts(ast.NewQuery(pred), func(fact ast.Atom) error {
			c.Add(fact)
			return nil
		})
	}
}

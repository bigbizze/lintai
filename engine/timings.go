package engine

import (
	"cmp"
	"context"
	"slices"
	"time"

	mangleanalysis "codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	mangleengine "codeberg.org/TauCeti/mangle-go/engine"
)

const (
	TimingReportVersion = 3

	TimingStatusCompleted = "completed"
	TimingStatusFailed    = "failed"
	TimingStatusSkipped   = "skipped"
	TimingStatusCancelled = "cancelled"

	TimingStrategyOriginal  = "original"
	TimingStrategyReordered = "reordered"
	TimingStrategyShared    = "shared"
	TimingStrategyVirtual   = "virtual"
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
// Rows is nil for virtual predicates, which are not materialized.
type PredicateTiming struct {
	Name  string `json:"name"`
	Arity int    `json:"arity"`
	Rows  *int   `json:"rows"`
}

// RuleTiming records elapsed durations and stratum statistics for one planned
// rule job.
type RuleTiming struct {
	ID                 string                `json:"id"`
	Path               string                `json:"path"`
	Status             string                `json:"status"`
	ElapsedUS          *int64                `json:"elapsed_us"`
	EvaluationUS       *int64                `json:"evaluation_us"`
	ExplainUS          *int64                `json:"explain_us,omitempty"`
	FallbackUS         *int64                `json:"fallback_us,omitempty"`
	Strata             []StratumTiming       `json:"strata"`
	GraphAttempts      []GraphAttemptTiming  `json:"graph_attempts,omitempty"`
	ProofGraphs        []GraphCountersTiming `json:"proof_graphs,omitempty"`
	PartialGraphProofs *int                  `json:"partial_graph_proofs,omitempty"`
}

// GraphAttemptTiming records virtual graph lookup counters for one evaluation
// attempt of a rule.
type GraphAttemptTiming struct {
	Status    string                `json:"status"`
	Discarded bool                  `json:"discarded"`
	Graphs    []GraphCountersTiming `json:"graphs"`
}

// GraphCountersTiming records lookup and traversal counters for one virtual
// closure within an evaluation attempt.
type GraphCountersTiming struct {
	Name           string `json:"name"`
	Membership     int64  `json:"membership"`
	Forward        int64  `json:"forward"`
	Reverse        int64  `json:"reverse"`
	Unbound        int64  `json:"unbound"`
	MemoPairs      int64  `json:"memo_pairs"`
	Traversals     int64  `json:"traversals"`
	EdgesInspected int64  `json:"edges_inspected"`
	CacheHits      int64  `json:"cache_hits"`
}

// StratumTiming records one evaluated Mangle stratum in execution order.
type StratumTiming struct {
	Predicates []PredicateTiming `json:"predicates"`
	ElapsedUS  *int64            `json:"elapsed_us"`
	Strategy   string            `json:"strategy"`
	SharedID   string            `json:"shared_id,omitempty"`
	Recursive  bool              `json:"recursive"`
}

// SharedTiming records a shared catalog SCC computation or virtual graph build.
type SharedTiming struct {
	ID         string            `json:"id"`
	Status     string            `json:"status"`
	Predicates []PredicateTiming `json:"predicates"`
	Consumers  []string          `json:"consumers"`
	Rows       *int              `json:"rows"`
	Edges      *int              `json:"edges,omitempty"`
	BuildUS    *int64            `json:"build_us,omitempty"`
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
			Rows:  intPtr(rows),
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
		isVirtual := run.unit.virtualDef != nil
		preds := make([]PredicateTiming, 0, len(run.unit.preds))
		totalRows := 0
		for _, sym := range run.unit.preds {
			var predRows *int
			if !isVirtual {
				rows := 0
				if run.status == TimingStatusCompleted {
					rows = run.counts[sym]
				}
				totalRows += rows
				predRows = intPtr(rows)
			}
			preds = append(preds, PredicateTiming{
				Name:  sym.Symbol,
				Arity: sym.Arity,
				Rows:  predRows,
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
		entry := SharedTiming{
			ID:         run.unit.id,
			Status:     run.status,
			Predicates: preds,
			Consumers:  consumers,
			ElapsedUS:  elapsedUS,
		}
		if isVirtual {
			if run.edges != nil {
				entry.Edges = intPtr(*run.edges)
			}
			if run.buildDuration != nil {
				entry.BuildUS = durationUSPtr(*run.buildDuration)
			}
		} else {
			entry.Rows = intPtr(totalRows)
		}
		r.report.Shared[i] = entry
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

func intPtr(v int) *int {
	return &v
}

func durationUSPtr(d time.Duration) *int64 {
	us := max(d.Microseconds(), 0)
	return &us
}

func newGraphCountersTiming(pred ast.PredicateSym, c virtualGraphCounters) GraphCountersTiming {
	return GraphCountersTiming{
		Name:           pred.Symbol,
		Membership:     c.Membership,
		Forward:        c.Forward,
		Reverse:        c.Reverse,
		Unbound:        c.Unbound,
		MemoPairs:      c.MemoPairs,
		Traversals:     c.Traversals,
		EdgesInspected: c.EdgesInspected,
		CacheHits:      c.CacheHits,
	}
}

func (rt *RuleTiming) setProofStats(stats virtualProofStats) {
	rt.ExplainUS = durationUSPtr(stats.explainDuration)
	if len(stats.graphs) == 0 {
		return
	}
	preds := make([]ast.PredicateSym, 0, len(stats.graphs))
	for pred := range stats.graphs {
		preds = append(preds, pred)
	}
	slices.SortFunc(preds, comparePredicateSym)
	graphs := make([]GraphCountersTiming, len(preds))
	for i, pred := range preds {
		graphs[i] = newGraphCountersTiming(pred, stats.graphs[pred])
	}
	rt.ProofGraphs = graphs
	rt.PartialGraphProofs = intPtr(stats.partialProofs)
}

func chainVirtualAttemptTiming(timing *RuleTiming, next func(virtualAttemptEvent)) func(virtualAttemptEvent) {
	lastAttempt := -1
	return func(ev virtualAttemptEvent) {
		if ev.attempt != lastAttempt {
			timing.GraphAttempts = append(timing.GraphAttempts, GraphAttemptTiming{
				Status:    ev.status,
				Discarded: ev.discarded,
				Graphs:    []GraphCountersTiming{},
			})
			lastAttempt = ev.attempt
		}
		curr := &timing.GraphAttempts[len(timing.GraphAttempts)-1]
		curr.Graphs = append(curr.Graphs, newGraphCountersTiming(ev.predicate, ev.counters))
		if next != nil {
			next(ev)
		}
	}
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

func buildMergedStrataTimings(layout []plannedStratumMeta, sharedCounts map[ast.PredicateSym]int, stats mangleengine.Stats, counts map[ast.PredicateSym]int, reorderedStrata map[int]bool, recursiveStrata map[int]bool) []StratumTiming {
	localStrata := buildStrataTimings(stats, counts, reorderedStrata, recursiveStrata)
	strata := make([]StratumTiming, 0, len(layout))
	for _, entry := range layout {
		if entry.shared {
			preds := make([]PredicateTiming, len(entry.predicates))
			strategy := TimingStrategyShared
			if entry.virtual {
				strategy = TimingStrategyVirtual
			}
			for i, sym := range entry.predicates {
				var rows *int
				if !entry.virtual {
					rows = intPtr(sharedCounts[sym])
				}
				preds[i] = PredicateTiming{
					Name:  sym.Symbol,
					Arity: sym.Arity,
					Rows:  rows,
				}
			}
			strata = append(strata, StratumTiming{
				Predicates: preds,
				ElapsedUS:  nil,
				Strategy:   strategy,
				SharedID:   entry.sharedUnitID,
				Recursive:  entry.recursive,
			})
			continue
		}
		if entry.physIdx >= 0 && entry.physIdx < len(localStrata) {
			strata = append(strata, localStrata[entry.physIdx])
		}
	}
	return strata
}

func buildStrataTimings(stats mangleengine.Stats, counts map[ast.PredicateSym]int, reorderedStrata map[int]bool, recursiveStrata map[int]bool) []StratumTiming {
	strata := make([]StratumTiming, 0, len(stats.Strata))
	for i, syms := range stats.Strata {
		predicates := make([]PredicateTiming, 0, len(syms))
		for _, sym := range syms {
			if sym.IsInternalPredicate() {
				continue
			}
			predicates = append(predicates, PredicateTiming{
				Name:  sym.Symbol,
				Arity: sym.Arity,
				Rows:  intPtr(counts[sym]),
			})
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
		strata = append(strata, StratumTiming{
			Predicates: predicates,
			ElapsedUS:  elapsed,
			Strategy:   strategy,
			Recursive:  recursiveStrata[i],
		})
	}
	return strata
}

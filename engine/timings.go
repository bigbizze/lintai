package engine

import (
	"cmp"
	"context"
	"slices"
	"time"

	"codeberg.org/TauCeti/mangle-go/ast"
	mangleengine "codeberg.org/TauCeti/mangle-go/engine"
	"codeberg.org/TauCeti/mangle-go/factstore"
)

const (
	TimingReportVersion = 1

	TimingStatusCompleted = "completed"
	TimingStatusFailed    = "failed"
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
}

// SharedTiming records a shared producer-prelude computation.
type SharedTiming struct {
	ID         string            `json:"id"`
	Predicates []PredicateTiming `json:"predicates"`
	Consumers  []string          `json:"consumers"`
	Rows       int               `json:"rows"`
	ElapsedUS  *int64            `json:"elapsed_us"`
}

type timingSinkKey struct{}

// WithTimingSink attaches a callback that receives one timing report when the
// engine check operation using ctx finishes. A nil sink disables recording.
func WithTimingSink(ctx context.Context, sink func(TimingReport)) context.Context {
	if sink == nil {
		return ctx
	}
	return context.WithValue(ctx, timingSinkKey{}, sink)
}

func timingSinkFromContext(ctx context.Context) func(TimingReport) {
	if ctx == nil {
		return nil
	}
	sink, _ := ctx.Value(timingSinkKey{}).(func(TimingReport))
	return sink
}

type timingRecorder struct {
	sink       func(TimingReport)
	start      time.Time
	prepareUS  *int64
	collectUS  *int64
	dispatchUS *int64
	base       []PredicateTiming
	jobs       []RuleTiming
	complete   bool
}

func newTimingRecorder(sink func(TimingReport)) *timingRecorder {
	return &timingRecorder{
		sink:  sink,
		start: time.Now(),
	}
}

func (r *timingRecorder) setPrepare(d time.Duration) {
	r.prepareUS = durationUSPtr(d)
}

func (r *timingRecorder) setCollect(d time.Duration) {
	r.collectUS = durationUSPtr(d)
}

func (r *timingRecorder) setDispatch(d time.Duration) {
	r.dispatchUS = durationUSPtr(d)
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
	r.base = base
}

func (r *timingRecorder) initJobs(jobs []*ruleRecord) {
	r.jobs = make([]RuleTiming, len(jobs))
	for i, job := range jobs {
		r.jobs[i] = RuleTiming{
			ID:     job.metadata.ID,
			Path:   job.path,
			Status: TimingStatusCancelled,
			Strata: []StratumTiming{},
		}
	}
}

func (r *timingRecorder) emit() {
	base := r.base
	if base == nil {
		base = []PredicateTiming{}
	}
	rules := make([]RuleTiming, len(r.jobs))
	copy(rules, r.jobs)
	for i := range rules {
		if rules[i].Strata == nil {
			rules[i].Strata = []StratumTiming{}
		}
	}
	sortRuleTimings(rules)
	r.sink(TimingReport{
		Version:    TimingReportVersion,
		Complete:   r.complete,
		TotalUS:    durationUS(time.Since(r.start)),
		PrepareUS:  r.prepareUS,
		CollectUS:  r.collectUS,
		DispatchUS: r.dispatchUS,
		Base:       base,
		Rules:      rules,
		Shared:     []SharedTiming{},
	})
}

func durationUS(d time.Duration) int64 {
	us := d.Microseconds()
	if us < 0 {
		return 0
	}
	return us
}

func durationUSPtr(d time.Duration) *int64 {
	us := durationUS(d)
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

func sortRuleTimings(items []RuleTiming) {
	slices.SortFunc(items, func(a, b RuleTiming) int {
		if c := cmp.Compare(a.ID, b.ID); c != 0 {
			return c
		}
		return cmp.Compare(a.Path, b.Path)
	})
}

func buildStrataTimings(stats mangleengine.Stats, counts map[ast.PredicateSym]int) []StratumTiming {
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
				Rows:  counts[sym],
			})
		}
		sortPredicateTimings(predicates)
		var elapsed *int64
		if i < len(stats.Duration) {
			elapsed = durationUSPtr(stats.Duration[i])
		}
		strata = append(strata, StratumTiming{
			Predicates: predicates,
			ElapsedUS:  elapsed,
			Strategy:   TimingStrategyOriginal,
		})
	}
	return strata
}

// countingFactStore wraps a job's private derived store to count successful Add
// calls per non-internal predicate without scanning the store after evaluation.
type countingFactStore struct {
	inner  *factstore.MultiIndexedArrayInMemoryStore
	counts map[ast.PredicateSym]int
}

var _ factstore.FactStoreWithRemove = (*countingFactStore)(nil)

func newCountingFactStore(inner *factstore.MultiIndexedArrayInMemoryStore) *countingFactStore {
	return &countingFactStore{
		inner:  inner,
		counts: make(map[ast.PredicateSym]int),
	}
}

func (c *countingFactStore) GetFacts(query ast.Atom, fn func(ast.Atom) error) error {
	return c.inner.GetFacts(query, fn)
}

func (c *countingFactStore) Contains(atom ast.Atom) bool {
	return c.inner.Contains(atom)
}

func (c *countingFactStore) ListPredicates() []ast.PredicateSym {
	return c.inner.ListPredicates()
}

func (c *countingFactStore) EstimateFactCount() int {
	return c.inner.EstimateFactCount()
}

func (c *countingFactStore) Add(atom ast.Atom) bool {
	if !c.inner.Add(atom) {
		return false
	}
	if !atom.Predicate.IsInternalPredicate() {
		c.counts[atom.Predicate]++
	}
	return true
}

func (c *countingFactStore) Remove(atom ast.Atom) bool {
	if !c.inner.Remove(atom) {
		return false
	}
	if !atom.Predicate.IsInternalPredicate() && c.counts[atom.Predicate] > 0 {
		c.counts[atom.Predicate]--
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

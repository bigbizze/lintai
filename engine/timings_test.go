package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"github.com/bigbizze/lintai/facts"
	"github.com/bigbizze/lintai/internal/testpack"
	"github.com/bigbizze/lintai/runtime"
)

func TestTimingTransformDerivedCountsExcludeTmpAndIncludeZeroBase(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	program := `
		Decl active(Code).
		active("a").
		active("c").
		Decl group_count(Code, N).
		group_count(Code, N) :- catalog.item(Entity, Code), active(Code) |> do fn:group_by(Code), let N = fn:count().
		Decl unused_empty(Entity).
		unused_empty(Entity) :- empty.item(Entity, _).
		Decl violation(Entity, Code, N).
		violation(Entity, Code, N) :- catalog.item(Entity, Code), group_count(Code, N), N > 1, !unused_empty(Entity).
	`
	writeTestFile(t, workspace, "lintai-rules/transform.ts", parallelRuleSource("timing.transform", program, `() => "hit"`))

	populated := newParallelFixtureProducer()
	populated.rows[1][1] = facts.String("a")
	empty := newParallelFixtureProducer()
	empty.description.Namespace = "empty"
	empty.description.BaseRelations[0].Predicate.Name = "empty.item"
	empty.description.Helpers[0].Predicate.Name = "empty.usable"
	empty.description.Schema.Prelude = strings.ReplaceAll(empty.description.Schema.Prelude, "catalog.item", "empty.item")
	empty.rows = nil
	empty.anchors = nil

	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
	session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1}, populated, empty)

	var got *TimingReport
	ctx := WithTimingSink(context.Background(), func(report TimingReport) {
		got = &report
	})
	res, err := session.Check(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Diagnostics) != 2 {
		t.Fatalf("got %d diagnostics, want 2: %+v", len(res.Diagnostics), res.Diagnostics)
	}
	if got == nil {
		t.Fatal("timing report was not emitted")
	}
	if got.Version != 1 || !got.Complete {
		t.Fatalf("unexpected header: version=%d complete=%v", got.Version, got.Complete)
	}
	if got.PrepareUS == nil || got.CollectUS == nil || got.DispatchUS == nil {
		t.Fatalf("expected non-nil phase durations: %+v", got)
	}
	wantBase := []PredicateTiming{
		{Name: "catalog.item", Arity: 2, Rows: 3},
		{Name: "empty.item", Arity: 2, Rows: 0},
	}
	if !reflect.DeepEqual(got.Base, wantBase) {
		t.Fatalf("base = %+v, want %+v", got.Base, wantBase)
	}
	if len(got.Shared) != 0 || got.Shared == nil {
		t.Fatalf("shared = %#v, want empty non-nil slice", got.Shared)
	}
	if len(got.Rules) != 1 {
		t.Fatalf("rules len = %d, want 1", len(got.Rules))
	}
	rule := got.Rules[0]
	if rule.ID != "timing.transform" || rule.Path != "lintai-rules/transform.ts" || rule.Status != TimingStatusCompleted {
		t.Fatalf("unexpected rule metadata: %+v", rule)
	}
	if rule.ElapsedUS == nil || rule.EvaluationUS == nil || *rule.ElapsedUS < *rule.EvaluationUS {
		t.Fatalf("invalid rule durations: elapsed=%v eval=%v", rule.ElapsedUS, rule.EvaluationUS)
	}
	if rule.FallbackUS != nil {
		t.Fatalf("unexpected fallback_us: %v", *rule.FallbackUS)
	}
	gotRows := map[string]int{}
	for _, stratum := range rule.Strata {
		if stratum.ElapsedUS == nil || stratum.Strategy != TimingStrategyOriginal || stratum.SharedID != "" {
			t.Fatalf("unexpected stratum header: %+v", stratum)
		}
		for _, pred := range stratum.Predicates {
			if strings.HasSuffix(pred.Name, ast.InternalPredicateSuffix) {
				t.Fatalf("internal predicate leaked into timings: %+v", pred)
			}
			gotRows[fmt.Sprintf("%s/%d", pred.Name, pred.Arity)] = pred.Rows
		}
	}
	wantRows := map[string]int{
		"group_count/2":  2,
		"unused_empty/1": 0,
		"violation/3":    2,
	}
	if !reflect.DeepEqual(gotRows, wantRows) {
		t.Fatalf("derived rows = %+v, want %+v", gotRows, wantRows)
	}

	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), ast.InternalPredicateSuffix) {
		t.Fatalf("serialized report mentions internal suffix: %s", raw)
	}
	if strings.Contains(string(raw), `"fallback_us"`) || strings.Contains(string(raw), `"shared_id"`) {
		t.Fatalf("optional fields should be omitted: %s", raw)
	}

	plan, perr := prepareProgram(session.catalog.sources, session.catalog.schemaDecls, session.catalog.namespaces, runtime.ProgramOutput{Text: program}, []string{"violation"}, nil, nil, nil)
	if perr != nil {
		t.Fatal(perr)
	}
	rawDerived := factstore.NewMultiIndexedArrayInMemoryStore()
	counter := &countingFactStore{MultiIndexedArrayInMemoryStore: rawDerived, counts: make(map[ast.PredicateSym]int)}
	reads := newRoutedReadSet()
	if _, err := reads.add(session.currentFacts.base, plan.basePredicates, session.currentFacts.factCounts); err != nil {
		t.Fatal(err)
	}
	if err := addRuleFactsToReadSet(&reads, plan.ruleFacts, plan.ruleFactCounts); err != nil {
		t.Fatal(err)
	}
	store := reads.store(counter)
	stats, err := runEvaluation(plan.info, plan.strata, plan.predToStratum, store, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	var internalSyms []ast.PredicateSym
	for _, sym := range rawDerived.ListPredicates() {
		if sym.IsInternalPredicate() {
			internalSyms = append(internalSyms, sym)
		}
	}
	if len(internalSyms) == 0 {
		t.Fatalf("expected Mangle to generate a %s predicate, derived=%v", ast.InternalPredicateSuffix, rawDerived.ListPredicates())
	}
	for sym := range counter.counts {
		if sym.IsInternalPredicate() {
			t.Fatalf("countingFactStore recorded internal predicate %v", sym)
		}
	}
	stats.Strata = append(stats.Strata, internalSyms)
	for _, stratum := range buildStrataTimings(stats, counter.counts, nil) {
		for _, pred := range stratum.Predicates {
			if strings.HasSuffix(pred.Name, ast.InternalPredicateSuffix) {
				t.Fatalf("buildStrataTimings leaked internal predicate: %+v", pred)
			}
		}
	}
}

func TestTimingMultiPredicateMutuallyRecursiveStratum(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeTestFile(t, workspace, "lintai-rules/mutual.ts", parallelRuleSource("timing.mutual", `
		Decl edge(A, B).
		edge("a", "b").
		edge("b", "c").
		Decl odd_reach(A, B).
		Decl even_reach(A, B).
		odd_reach(A, B) :- edge(A, B).
		even_reach(A, C) :- odd_reach(A, B), edge(B, C).
		odd_reach(A, C) :- even_reach(A, B), edge(B, C).
		Decl violation(Entity, B).
		violation(Entity, B) :- catalog.item(Entity, A), even_reach(A, B).
	`, `() => "hit"`))

	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
	session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1}, newParallelFixtureProducer())

	var got *TimingReport
	ctx := WithTimingSink(context.Background(), func(report TimingReport) {
		got = &report
	})
	if _, err := session.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got.Rules) != 1 {
		t.Fatalf("unexpected report: %+v", got)
	}
	var mutual *StratumTiming
	for i := range got.Rules[0].Strata {
		if len(got.Rules[0].Strata[i].Predicates) == 2 {
			mutual = &got.Rules[0].Strata[i]
			break
		}
	}
	if mutual == nil {
		t.Fatalf("expected a multi-predicate stratum, got: %+v", got.Rules[0].Strata)
	}
	wantPreds := []PredicateTiming{
		{Name: "even_reach", Arity: 2, Rows: 1},
		{Name: "odd_reach", Arity: 2, Rows: 2},
	}
	if !reflect.DeepEqual(mutual.Predicates, wantPreds) {
		t.Fatalf("stratum predicates = %+v, want %+v", mutual.Predicates, wantPreds)
	}
	if mutual.ElapsedUS == nil || mutual.Strategy != TimingStrategyOriginal {
		t.Fatalf("unexpected multi-predicate stratum metadata: %+v", mutual)
	}
}

func TestTimingFailedRuleAndCancellation(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeTestFile(t, workspace, "lintai-rules/ok.ts", parallelRuleSource("timing.ok", `
		Decl violation(Entity).
		violation(Entity) :- catalog.item(Entity, "c").
	`, `() => "hit"`))
	writeTestFile(t, workspace, "lintai-rules/overflow.ts", parallelRuleSource("timing.overflow", `
		Decl pair(A, B).
		pair(A, B) :- catalog.item(A, _), catalog.item(B, _).
		Decl violation(Entity).
		violation(Entity) :- pair(Entity, _).
	`, `() => "hit"`))

	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
	session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 4}, newParallelFixtureProducer())

	var got *TimingReport
	res, err := session.Check(WithTimingSink(context.Background(), func(report TimingReport) {
		got = &report
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("timing report was not emitted when a rule failed")
	}
	if !got.Complete {
		t.Fatal("complete = false, want true when all jobs finished despite rule error")
	}
	if len(got.Rules) != 2 {
		t.Fatalf("rules len = %d, want 2", len(got.Rules))
	}
	if got.Rules[0].ID != "timing.ok" || got.Rules[0].Status != TimingStatusCompleted || len(got.Rules[0].Strata) == 0 {
		t.Fatalf("unexpected ok rule timing: %+v", got.Rules[0])
	}
	failed := got.Rules[1]
	if failed.ID != "timing.overflow" || failed.Status != TimingStatusFailed {
		t.Fatalf("unexpected failed rule timing: %+v", failed)
	}
	if failed.ElapsedUS == nil || failed.EvaluationUS == nil {
		t.Fatalf("failed rule must retain outer durations: %+v", failed)
	}
	if failed.Strata == nil || len(failed.Strata) != 0 {
		t.Fatalf("failed evaluator rule must report empty non-nil strata, got %#v", failed.Strata)
	}
	foundEvalErr := false
	for _, d := range res.Diagnostics {
		if d.RuleID == "timing.overflow" && d.Phase == "evaluation" {
			foundEvalErr = true
		}
	}
	if !foundEvalErr {
		t.Fatalf("expected evaluation error diagnostic, got %+v", res.Diagnostics)
	}

	cancelCtx, cancel := context.WithCancel(context.Background())
	session.hooks.beforeEvaluation = func() {
		cancel()
	}
	var cancelledReport *TimingReport
	_, err = session.Check(WithTimingSink(cancelCtx, func(report TimingReport) {
		cancelledReport = &report
	}))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if cancelledReport == nil {
		t.Fatal("timing report was not emitted on cancellation")
	}
	if cancelledReport.Complete {
		t.Fatal("complete = true on cancelled run, want false")
	}
	statuses := map[string]int{}
	for _, r := range cancelledReport.Rules {
		statuses[r.Status]++
		if r.Status == TimingStatusCancelled {
			if r.ElapsedUS != nil || r.EvaluationUS != nil || r.Strata == nil || len(r.Strata) != 0 {
				t.Fatalf("cancelled job must have null durations and empty strata: %+v", r)
			}
		}
	}
	if statuses[TimingStatusCancelled] != 1 {
		t.Fatalf("expected 1 cancelled job, got statuses %+v (%+v)", statuses, cancelledReport.Rules)
	}
}

func TestTimingEmptyResult(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeTestFile(t, workspace, "lintai-rules/off.ts", parallelRuleSource("timing.off", `
		Decl violation(Entity).
		violation(Entity) :- catalog.item(Entity, _).
	`, `() => "hit"`))

	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
	session := openTestSession(t, Config{
		WorkspaceRoot: root,
		Rule:          map[string]RulePolicy{"timing.off": {Severity: "off"}},
	}, newParallelFixtureProducer())

	var got *TimingReport
	res, err := session.Check(WithTimingSink(context.Background(), func(report TimingReport) {
		got = &report
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Diagnostics) != 0 {
		t.Fatalf("expected 0 diagnostics, got %+v", res.Diagnostics)
	}
	if got == nil {
		t.Fatal("timing report was not emitted for empty result")
	}
	if !got.Complete || got.PrepareUS == nil || got.CollectUS == nil || got.DispatchUS == nil {
		t.Fatalf("unexpected empty timing report: %+v", got)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"base":[]`) || !strings.Contains(string(raw), `"rules":[]`) || !strings.Contains(string(raw), `"shared":[]`) {
		t.Fatalf("empty collections must marshal as arrays: %s", raw)
	}

	parentCalls := 0
	parentCtx := WithTimingSink(context.Background(), func(TimingReport) {
		parentCalls++
	})
	if _, err := session.Check(WithTimingSink(parentCtx, nil)); err != nil {
		t.Fatal(err)
	}
	if parentCalls != 0 {
		t.Fatalf("WithTimingSink(ctx, nil) invoked parent sink %d times, want 0", parentCalls)
	}

	lockedSession := openTestSession(t, Config{
		WorkspaceRoot: root,
		RulesLock:     filepath.Join(workspace, "missing.lock.json"),
	}, newParallelFixtureProducer())
	var lockedReport *TimingReport
	if _, err := lockedSession.Check(WithTimingSink(context.Background(), func(report TimingReport) {
		lockedReport = &report
	})); err != nil {
		t.Fatal(err)
	}
	if lockedReport == nil || !lockedReport.Complete || lockedReport.PrepareUS == nil || lockedReport.CollectUS != nil || lockedReport.DispatchUS != nil {
		t.Fatalf("early prepare exit must record prepare_us only: %+v", lockedReport)
	}
}

func TestTimingParallelJobsSortedAndIsolated(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	for _, spec := range []struct {
		file, id, code string
	}{
		{"lintai-rules/z-last.ts", "timing.z-rule", "a"},
		{"lintai-rules/a-first.ts", "timing.a-rule", "b"},
		{"lintai-rules/m-mid.ts", "timing.m-rule", "c"},
		{"lintai-rules/b-second.ts", "timing.b-rule", "a"},
	} {
		writeTestFile(t, workspace, spec.file, parallelRuleSource(spec.id, fmt.Sprintf(`
			Decl violation(Entity).
			violation(Entity) :- catalog.item(Entity, %q).
		`, spec.code), `() => "hit"`))
	}

	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
	sessionOff := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 3}, newParallelFixtureProducer())
	resOff, err := sessionOff.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	sessionOn := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 3}, newParallelFixtureProducer())
	var got *TimingReport
	resOn, err := sessionOn.Check(WithTimingSink(context.Background(), func(report TimingReport) {
		got = &report
	}))
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(resOff.Diagnostics, resOn.Diagnostics) || resOff.FactRevision != resOn.FactRevision || resOff.RulesLoaded != resOn.RulesLoaded {
		t.Fatalf("results differed with timings enabled:\noff: %+v\non:  %+v", resOff, resOn)
	}
	if got == nil || !got.Complete || len(got.Rules) != 4 {
		t.Fatalf("unexpected parallel report: %+v", got)
	}
	wantIDs := []string{"timing.a-rule", "timing.b-rule", "timing.m-rule", "timing.z-rule"}
	for i, wantID := range wantIDs {
		if got.Rules[i].ID != wantID || got.Rules[i].Status != TimingStatusCompleted {
			t.Fatalf("rule[%d] = %+v, want id %s completed", i, got.Rules[i], wantID)
		}
		if got.Rules[i].ElapsedUS == nil || got.Rules[i].EvaluationUS == nil {
			t.Fatalf("rule[%d] missing durations: %+v", i, got.Rules[i])
		}
	}
}

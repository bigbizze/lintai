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
	mangleengine "codeberg.org/TauCeti/mangle-go/engine"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"github.com/bigbizze/lintai/backend"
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
	if got.Version != 3 || !got.Complete {
		t.Fatalf("unexpected header: version=%d complete=%v", got.Version, got.Complete)
	}
	if got.PrepareUS == nil || got.CollectUS == nil || got.DispatchUS == nil {
		t.Fatalf("expected non-nil phase durations: %+v", got)
	}
	wantBase := []PredicateTiming{
		{Name: "catalog.item", Arity: 2, Rows: intPtr(3)},
		{Name: "empty.item", Arity: 2, Rows: intPtr(0)},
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
		if stratum.ElapsedUS == nil || stratum.Strategy != TimingStrategyOriginal || stratum.SharedID != "" || stratum.Recursive {
			t.Fatalf("unexpected stratum header: %+v", stratum)
		}
		for _, pred := range stratum.Predicates {
			if strings.HasSuffix(pred.Name, ast.InternalPredicateSuffix) {
				t.Fatalf("internal predicate leaked into timings: %+v", pred)
			}
			if pred.Rows == nil {
				t.Fatalf("ordinary predicate has nil rows: %+v", pred)
			}
			gotRows[fmt.Sprintf("%s/%d", pred.Name, pred.Arity)] = *pred.Rows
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
	if strings.Contains(string(raw), `"fallback_us"`) ||
		strings.Contains(string(raw), `"shared_id"`) ||
		strings.Contains(string(raw), `"graph_attempts"`) ||
		strings.Contains(string(raw), `"explain_us"`) ||
		strings.Contains(string(raw), `"proof_graphs"`) ||
		strings.Contains(string(raw), `"partial_graph_proofs"`) {
		t.Fatalf("optional fields should be omitted: %s", raw)
	}

	internal := ast.PredicateSym{Symbol: "group_count" + ast.InternalPredicateSuffix, Arity: 1}
	stats := mangleengine.Stats{Strata: [][]ast.PredicateSym{{internal}}}
	for _, stratum := range buildStrataTimings(stats, nil, nil, nil) {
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
		{Name: "even_reach", Arity: 2, Rows: intPtr(1)},
		{Name: "odd_reach", Arity: 2, Rows: intPtr(2)},
	}
	if !reflect.DeepEqual(mutual.Predicates, wantPreds) {
		t.Fatalf("stratum predicates = %+v, want %+v", mutual.Predicates, wantPreds)
	}
	if mutual.ElapsedUS == nil || mutual.Strategy != TimingStrategyOriginal || !mutual.Recursive {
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

func TestTimingV3VirtualAndOrdinaryJSONShape(t *testing.T) {
	nodes := []string{"a", "b", "c", "d"}
	edges := [][2]string{{"a", "b"}, {"b", "c"}, {"c", "d"}}
	prod := makeTSVirtualProducer(t, true, edges, nodes, nil, "")
	root := buildTSRulePack(t, map[string]string{
		"ord.ts": makeTSRuleSource("v3.ordinary", ``, `
			Decl violation(A, B).
			violation(A, B) :- ts.calls(A, B).
		`, "violation", "", `(row) => row.A + "->" + row.B`),
		"virt.ts": makeRootReachRule("v3.virtual", "ts:a", ""),
	})

	session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1}, prod)
	var got *TimingReport
	res, err := session.Check(WithTimingSink(context.Background(), func(report TimingReport) {
		copied := report
		got = &copied
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Diagnostics) != 6 {
		t.Fatalf("got %d diagnostics, want 6: %+v", len(res.Diagnostics), res.Diagnostics)
	}
	if got == nil {
		t.Fatal("timing report was not emitted")
	}

	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("timing v3 report: %s", raw)
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal timing JSON: %v", err)
	}
	if decoded["version"] != float64(3) || decoded["complete"] != true {
		t.Fatalf("unexpected header: %s", raw)
	}

	sharedList, ok := decoded["shared"].([]any)
	if !ok || len(sharedList) != 2 {
		t.Fatalf("expected 2 shared entries, got %s", raw)
	}
	sharedByID := make(map[string]map[string]any, len(sharedList))
	for _, item := range sharedList {
		m := item.(map[string]any)
		sharedByID[m["id"].(string)] = m
	}

	ordShared := sharedByID["ts.calls/2"]
	if ordShared == nil {
		t.Fatalf("missing ordinary shared ts.calls/2: %s", raw)
	}
	if ordShared["rows"] != float64(3) {
		t.Fatalf("ordinary shared rows = %v, want 3", ordShared["rows"])
	}
	if _, hasEdges := ordShared["edges"]; hasEdges {
		t.Fatalf("ordinary shared entry must omit edges: %v", ordShared)
	}
	if _, hasBuild := ordShared["build_us"]; hasBuild {
		t.Fatalf("ordinary shared entry must omit build_us: %v", ordShared)
	}
	ordPred := ordShared["predicates"].([]any)[0].(map[string]any)
	if ordPred["rows"] != float64(3) {
		t.Fatalf("ordinary shared predicate rows = %v, want 3", ordPred["rows"])
	}

	virtShared := sharedByID["virtual:ts.calls_reach/2"]
	if virtShared == nil {
		t.Fatalf("missing virtual shared entry: %s", raw)
	}
	if v, exists := virtShared["rows"]; !exists || v != nil {
		t.Fatalf("virtual shared rows = %v (exists=%v), want null", v, exists)
	}
	if virtShared["edges"] != float64(3) {
		t.Fatalf("virtual shared edges = %v, want 3", virtShared["edges"])
	}
	if buildUS, ok := virtShared["build_us"].(float64); !ok || buildUS < 0 {
		t.Fatalf("virtual shared build_us = %v, want non-negative number", virtShared["build_us"])
	}
	virtPred := virtShared["predicates"].([]any)[0].(map[string]any)
	if v, exists := virtPred["rows"]; !exists || v != nil {
		t.Fatalf("virtual shared predicate rows = %v (exists=%v), want null", v, exists)
	}

	rulesList := decoded["rules"].([]any)
	rulesByID := make(map[string]map[string]any, len(rulesList))
	for _, item := range rulesList {
		m := item.(map[string]any)
		rulesByID[m["id"].(string)] = m
	}

	ordRule := rulesByID["v3.ordinary"]
	if _, hasGA := ordRule["graph_attempts"]; hasGA {
		t.Fatalf("ordinary rule must omit graph_attempts: %v", ordRule)
	}

	virtRule := rulesByID["v3.virtual"]
	var foundVirtStratum bool
	for _, item := range virtRule["strata"].([]any) {
		st := item.(map[string]any)
		if st["strategy"] != TimingStrategyVirtual {
			continue
		}
		foundVirtStratum = true
		if st["shared_id"] != "virtual:ts.calls_reach/2" || st["elapsed_us"] != nil || st["recursive"] != true {
			t.Fatalf("unexpected virtual stratum: %v", st)
		}
		sp := st["predicates"].([]any)[0].(map[string]any)
		if sp["name"] != "ts.calls_reach" || sp["arity"] != float64(2) || sp["rows"] != nil {
			t.Fatalf("unexpected virtual stratum predicate: %v", sp)
		}
	}
	if !foundVirtStratum {
		t.Fatalf("virtual rule missing virtual stratum: %v", virtRule["strata"])
	}

	attempts, ok := virtRule["graph_attempts"].([]any)
	if !ok || len(attempts) != 1 {
		t.Fatalf("expected 1 graph_attempt on virtual rule, got %v", virtRule["graph_attempts"])
	}
	att := attempts[0].(map[string]any)
	if att["status"] != TimingStatusCompleted || att["discarded"] != false {
		t.Fatalf("unexpected graph_attempt header: %v", att)
	}
	graphs := att["graphs"].([]any)
	if len(graphs) != 1 {
		t.Fatalf("expected 1 graph entry, got %v", graphs)
	}
	g := graphs[0].(map[string]any)
	if g["name"] != "ts.calls_reach" ||
		g["membership"] != float64(0) ||
		g["forward"] != float64(1) ||
		g["reverse"] != float64(0) ||
		g["unbound"] != float64(0) ||
		g["memo_pairs"] != float64(3) ||
		g["traversals"] != float64(1) ||
		g["edges_inspected"] != float64(3) ||
		g["cache_hits"] != float64(0) {
		t.Fatalf("unexpected graph counters: %v", g)
	}
}

type cancelOnPredStore struct {
	factstore.ReadOnlyFactStore
	pred   ast.PredicateSym
	cancel context.CancelFunc
}

func (s *cancelOnPredStore) GetFacts(query ast.Atom, fn func(ast.Atom) error) error {
	if query.Predicate == s.pred {
		s.cancel()
	}
	return s.ReadOnlyFactStore.GetFacts(query, fn)
}

func TestTimingV3LateCancellationKeepsCompletedAttempt(t *testing.T) {
	prod := makeTSVirtualProducer(t, false, [][2]string{{"a", "b"}}, []string{"a", "b"}, nil, "")
	cat, err := bindProducers([]backend.Producer{prod})
	if err != nil {
		t.Fatal(err)
	}
	out := runtime.ProgramOutput{
		Text: `
			Decl root(A) descr [extensional()].
			Decl reached(A).
			reached(A) :- root(A), ts.calls_reach(A, _).
			Decl violation(A).
			violation(A) :- ts.fn(A, _, _), !reached(A).
		`,
		Facts: map[string][][]any{"root": {{"ts:a"}}},
	}
	plan, perr := prepareProgram(cat.sources, cat.schemaDecls, cat.graph, cat.namespaces, out, []string{"violation"}, nil, nil, nil, true)
	if perr != nil {
		t.Fatalf("prepareProgram: %v", perr)
	}

	baseStore := factstore.NewMultiIndexedArrayInMemoryStore()
	baseStore.Add(ast.NewAtom("ts.fn", ast.String("ts:a"), ast.String("src/a.ts"), ast.String("a")))
	baseStore.Add(ast.NewAtom("ts.fn", ast.String("ts:b"), ast.String("src/b.ts"), ast.String("b")))
	baseStore.Add(ast.NewAtom("ts.calls", ast.String("ts:a"), ast.String("ts:b")))
	callsSym := ast.PredicateSym{Symbol: "ts.calls", Arity: 2}
	reachSym := ast.PredicateSym{Symbol: "ts.calls_reach", Arity: 2}
	g, err := buildVirtualGraph(context.Background(), []virtualEdgeSource{{store: baseStore, pred: callsSym}})
	if err != nil {
		t.Fatal(err)
	}

	// Cancel ctx when Stratum 1 reads ts.fn, after Stratum 0's virtual lookups
	// have already finished. Evaluation succeeds with evalErr == nil, so the
	// recorded graph attempt must be completed and not discarded.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lateBase := &cancelOnPredStore{
		ReadOnlyFactStore: baseStore,
		pred:              ast.PredicateSym{Symbol: "ts.fn", Arity: 3},
		cancel:            cancel,
	}
	var timing RuleTiming
	violations, perr := plan.evaluate(
		lateBase,
		map[ast.PredicateSym]int{{Symbol: "ts.fn", Arity: 3}: 2, callsSym: 1},
		customAnchors("ts:a", "ts:b"),
		map[facts.Predicate]map[string]struct{}{{Name: "ts.fn", Arity: 3}: {"ts:a": {}, "ts:b": {}}},
		evalOptions{
			ctx:    ctx,
			ruleID: "v3.late-cancel",
			timing: &timing,
			shared: map[string]consumerSharedInput{
				"virtual:ts.calls_reach/2": {
					virtual:    &virtualGraphBinding{graph: g, orientation: virtualRightRecursive},
					predicates: map[ast.PredicateSym]struct{}{reachSym: {}},
				},
			},
		},
	)
	if perr != nil {
		t.Fatalf("evaluate failed unexpectedly: %v", perr)
	}
	if ctx.Err() == nil {
		t.Fatal("expected context to be cancelled during stratum 1")
	}
	if len(violations) != 1 || len(timing.Strata) == 0 {
		t.Fatalf("expected completed evaluation with strata, got violations=%d strata=%+v", len(violations), timing.Strata)
	}
	if len(timing.GraphAttempts) != 1 {
		t.Fatalf("expected 1 graph attempt, got %+v", timing.GraphAttempts)
	}
	att := timing.GraphAttempts[0]
	if att.Status != TimingStatusCompleted || att.Discarded {
		t.Fatalf("late cancellation after virtual lookups must keep attempt completed and not discarded: %+v", att)
	}
	if len(att.Graphs) != 1 || att.Graphs[0].Name != "ts.calls_reach" || att.Graphs[0].Forward != 1 || att.Graphs[0].MemoPairs != 1 {
		t.Fatalf("unexpected graph counters: %+v", att.Graphs)
	}
}

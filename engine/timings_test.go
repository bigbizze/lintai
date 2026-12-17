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
	"github.com/bigbizze/lintai/backend"
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/facts"
	"github.com/bigbizze/lintai/internal/testpack"
	"github.com/bigbizze/lintai/observe"
)

type timingFixtureProducer struct {
	description facts.ProducerDescription
	nodes       [][2]string // (id, group)
	edges       [][2]string // (from, to)
}

func newTimingFixtureProducer() *timingFixtureProducer {
	description := facts.ProducerDescription{
		Namespace: "graph", ImplementationID: "fixture.timing",
		ImplementationStamp: "timing-v1", ContractVersion: "timing-contract/1",
		EffectiveConfiguration: map[string]any{},
		Schema: facts.Schema{
			Declarations: strings.Join([]string{
				`Decl node(Node, Group) descr [extensional(), arg(Node, "node id"), arg(Group, "group")].`,
				`Decl edge(From, To) descr [extensional(), arg(From, "from id"), arg(To, "to id")].`,
				`Decl empty(Node) descr [extensional(), arg(Node, "node id")].`,
			}, "\n"),
		},
		BaseRelations: []facts.RelationDescription{
			{
				Predicate: facts.Predicate{Name: "graph.node", Arity: 2},
				Arguments: []facts.ArgumentDescription{
					{Name: "Node", Representations: []facts.ValueKind{facts.StringKind}, Role: facts.EntityRole, ReportSupport: facts.ReportRequired},
					{Name: "Group", Representations: []facts.ValueKind{facts.StringKind}, Role: facts.ValueRole, ReportSupport: facts.ReportNone},
				},
			},
			{
				Predicate: facts.Predicate{Name: "graph.edge", Arity: 2},
				Arguments: []facts.ArgumentDescription{
					{Name: "From", Representations: []facts.ValueKind{facts.StringKind}, Role: facts.EntityRole, ReportSupport: facts.ReportRequired},
					{Name: "To", Representations: []facts.ValueKind{facts.StringKind}, Role: facts.EntityRole, ReportSupport: facts.ReportRequired},
				},
			},
			{
				Predicate: facts.Predicate{Name: "graph.empty", Arity: 1},
				Arguments: []facts.ArgumentDescription{
					{Name: "Node", Representations: []facts.ValueKind{facts.StringKind}, Role: facts.EntityRole, ReportSupport: facts.ReportRequired},
				},
			},
		},
	}
	return &timingFixtureProducer{
		description: description,
		nodes: [][2]string{
			{"n1", "g1"},
			{"n2", "g1"},
			{"n3", "g2"},
		},
		edges: [][2]string{
			{"n1", "n2"},
			{"n2", "n3"},
		},
	}
}

func (p *timingFixtureProducer) Describe() (facts.ProducerDescription, error) {
	return p.description, nil
}

func (p *timingFixtureProducer) Prepare(_ context.Context, request backend.CollectionRequest, _ observe.Mode) (backend.Generation, error) {
	return timingFixtureGeneration{producer: p, requested: request.Predicates}, nil
}

func (p *timingFixtureProducer) Close() error { return nil }

type timingFixtureGeneration struct {
	producer  *timingFixtureProducer
	requested []facts.Predicate
}

func (g timingFixtureGeneration) Metadata() backend.GenerationMetadata {
	return backend.GenerationMetadata{
		InputRevision: "timing-rev-1",
		AnalyzedFiles: []string{"graph/data.txt"},
	}
}

func (g timingFixtureGeneration) Emit(_ context.Context, builder *facts.Builder) error {
	nodeRel, err := builder.Relation("node", 2)
	if err != nil {
		return err
	}
	edgeRel, err := builder.Relation("edge", 2)
	if err != nil {
		return err
	}
	if _, err := builder.Relation("empty", 1); err != nil {
		return err
	}
	for i, n := range g.producer.nodes {
		builder.Anchor(n[0], facts.AnchorSupport{
			Location: diagnostics.SourceLocation{
				File: "graph/data.txt", StartLine: i + 1, StartColumn: 1, EndLine: i + 1, EndColumn: 4,
			},
			Description: "node " + n[0],
		})
		builder.Add(nodeRel, facts.String(n[0]), facts.String(n[1]))
	}
	for _, e := range g.producer.edges {
		builder.Add(edgeRel, facts.String(e[0]), facts.String(e[1]))
	}
	return nil
}

func writeTimingRule(t *testing.T, workspace, relPath, id, program, report string) {
	t.Helper()
	source := fmt.Sprintf(`import { dl, rule } from "@lintai/sdk";
export default rule(%q).version(1)
	.program(dl`+"`%s`"+`)
	.report(%q)
	.message(() => "hit");
`, id, program, report)
	writeTestFile(t, workspace, relPath, source)
}

func TestTimingTransformDerivedCountsExcludeTmpAndIncludeZeroBase(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeTimingRule(t, workspace, "lintai-rules/transform.ts", "timing.transform", `
		Decl group_count(Group, N).
		group_count(Group, N) :- graph.node(Node, Group) |> do fn:group_by(Group), let N = fn:count().
		Decl unused_empty(Node).
		unused_empty(Node) :- graph.empty(Node).
		Decl violation(Node, Group, N).
		violation(Node, Group, N) :- graph.node(Node, Group), group_count(Group, N), N > 1, !unused_empty(Node).
	`, "violation")

	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
	session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1}, newTimingFixtureProducer())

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
		{Name: "graph.empty", Arity: 1, Rows: 0},
		{Name: "graph.node", Arity: 2, Rows: 3},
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
		"group_count/2":  2, // g1 -> 2, g2 -> 1
		"unused_empty/1": 0,
		"violation/3":    2, // n1, n2 in g1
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
}

func TestTimingMultiPredicateMutuallyRecursiveStratum(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeTimingRule(t, workspace, "lintai-rules/mutual.ts", "timing.mutual", `
		Decl odd_reach(A, B).
		Decl even_reach(A, B).
		odd_reach(A, B) :- graph.edge(A, B).
		even_reach(A, C) :- odd_reach(A, B), graph.edge(B, C).
		odd_reach(A, C) :- even_reach(A, B), graph.edge(B, C).
		Decl violation(A, B).
		violation(A, B) :- even_reach(A, B).
	`, "violation")

	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
	session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1}, newTimingFixtureProducer())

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
		{Name: "even_reach", Arity: 2, Rows: 1}, // (n1, n3)
		{Name: "odd_reach", Arity: 2, Rows: 2},  // (n1, n2), (n2, n3)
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
	writeTimingRule(t, workspace, "lintai-rules/ok.ts", "timing.ok", `
		Decl violation(Node).
		violation(Node) :- graph.node(Node, "g2").
	`, "violation")
	writeTimingRule(t, workspace, "lintai-rules/overflow.ts", "timing.overflow", `
		Decl pair(A, B).
		pair(A, B) :- graph.node(A, _), graph.node(B, _).
		Decl violation(Node).
		violation(Node) :- pair(Node, _).
	`, "violation")

	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
	// FactLimit=4 lets timing.ok finish (1 row) while timing.overflow exceeds the limit (9 pairs).
	session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 4}, newTimingFixtureProducer())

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

	// Now cancel after the first job enters evaluation so the second planned job is cancelled.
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
	writeTimingRule(t, workspace, "lintai-rules/off.ts", "timing.off", `
		Decl violation(Node).
		violation(Node) :- graph.node(Node, _).
	`, "violation")

	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
	session := openTestSession(t, Config{
		WorkspaceRoot: root,
		Rule:          map[string]RulePolicy{"timing.off": {Severity: "off"}},
	}, newTimingFixtureProducer())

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
}

func TestTimingParallelJobsSortedAndIsolated(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	for _, spec := range []struct {
		file, id, group string
	}{
		{"lintai-rules/z-last.ts", "timing.z-rule", "g1"},
		{"lintai-rules/a-first.ts", "timing.a-rule", "g2"},
		{"lintai-rules/m-mid.ts", "timing.m-rule", "g1"},
		{"lintai-rules/b-second.ts", "timing.b-rule", "g2"},
	} {
		writeTimingRule(t, workspace, spec.file, spec.id, fmt.Sprintf(`
			Decl violation(Node).
			violation(Node) :- graph.node(Node, %q).
		`, spec.group), "violation")
	}

	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
	sessionOff := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 3}, newTimingFixtureProducer())
	resOff, err := sessionOff.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	sessionOn := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 3}, newTimingFixtureProducer())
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

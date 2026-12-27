package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"github.com/bigbizze/lintai/backend"
	"github.com/bigbizze/lintai/backend/typescript"
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/facts"
	"github.com/bigbizze/lintai/internal/testpack"
	"github.com/bigbizze/lintai/observe"
	"github.com/bigbizze/lintai/runtime"
)

type releaseTracker struct {
	mu     sync.Mutex
	counts map[string]int
}

func newReleaseTracker(s *Session) *releaseTracker {
	rt := &releaseTracker{counts: make(map[string]int)}
	s.hooks.onUnitStoreReleased = func(id string) {
		rt.mu.Lock()
		rt.counts[id]++
		rt.mu.Unlock()
	}
	return rt
}

func (rt *releaseTracker) released(id string) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.counts[id] > 0
}

func (rt *releaseTracker) assertReleasedOnce(t *testing.T, ids ...string) {
	t.Helper()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for _, id := range ids {
		if rt.counts[id] != 1 {
			t.Fatalf("unit %s released %d times, want 1 (all=%+v)", id, rt.counts[id], rt.counts)
		}
	}
}

func customAnchors(ids ...string) map[string]facts.AnchorSupport {
	anchors := make(map[string]facts.AnchorSupport, len(ids))
	for i, id := range ids {
		anchors[id] = facts.AnchorSupport{
			Location: diagnostics.SourceLocation{
				File: "custom/data.sql", StartLine: i + 1, StartColumn: 1, EndLine: i + 1, EndColumn: 5,
			},
		}
	}
	return anchors
}

func skewRetryRuleSource(ruleID, entityAnchor, relationName string) string {
	return `import { dl, rule } from "@lintai/sdk";
let calls = 0;
export default rule("` + ruleID + `").version(1)
	.facts(() => {
		const medium = [];
		for (let i = 0; i < 5; i++) medium.push(["hot", ` + "`y${i}`" + `]);
		for (let i = 0; i < 7; i++) medium.push([` + "`cold${i}`" + `, "y0"]);
		const filt = [["` + entityAnchor + `", "z0"]];
		for (let i = 1; i < 15; i++) filt.push([` + "`unrelated${i}`" + `, ` + "`z${i}`" + `]);
		return { medium, filt };
	})
	.program(dl` + "`" + `
		Decl filt(X, Z) descr [extensional()].
		Decl medium(K, Y) descr [extensional()].
		Decl hit(X, K, Y, Z).
		hit(X, K, Y, Z) :- filt(X, Z), ` + relationName + `(X, K), medium(K, Y).
	` + "`" + `)
	.report("hit")
	.message((row) => {
		calls += 1;
		return ` + "`${row.K}:${row.X}:${row.Y}:${calls}`" + `;
	});
`
}

type customCatalogProducer struct {
	description facts.ProducerDescription
	rowsByRel   map[string][][]facts.Value
	anchors     map[string]facts.AnchorSupport
}

func (p *customCatalogProducer) Describe() (facts.ProducerDescription, error) {
	return p.description, nil
}

func (p *customCatalogProducer) Prepare(_ context.Context, req backend.CollectionRequest, _ observe.Mode) (backend.Generation, error) {
	return &customCatalogGeneration{producer: p, request: req}, nil
}

func (p *customCatalogProducer) Close() error { return nil }

type customCatalogGeneration struct {
	producer *customCatalogProducer
	request  backend.CollectionRequest
}

func (g *customCatalogGeneration) Metadata() backend.GenerationMetadata {
	return backend.GenerationMetadata{
		InputRevision: "custom-catalog-v1",
		AnalyzedFiles: []string{"custom/data.sql"},
	}
}

func (g *customCatalogGeneration) Emit(_ context.Context, dst *facts.Builder) error {
	for id, support := range g.producer.anchors {
		if support.Description == "" {
			support.Description = "anchor " + id
		}
		dst.Anchor(id, support)
	}
	nsPrefix := g.producer.description.Namespace + "."
	for _, pred := range g.request.Predicates {
		localName := strings.TrimPrefix(pred.Name, nsPrefix)
		relation, err := dst.Relation(localName, pred.Arity)
		if err != nil {
			return err
		}
		for _, row := range g.producer.rowsByRel[pred.Name] {
			dst.Add(relation, row...)
		}
	}
	return nil
}

func newCustomCatalogProducer(t *testing.T, namespace, decls, prelude string, rowsByRel map[string][][]facts.Value, anchors map[string]facts.AnchorSupport) *customCatalogProducer {
	t.Helper()
	desc, err := facts.DescribeSchema(namespace, "test.custom."+namespace, "v1", "1", nil, facts.Schema{
		Declarations: decls,
		Prelude:      prelude,
	})
	if err != nil {
		t.Fatalf("DescribeSchema: %v", err)
	}
	return &customCatalogProducer{
		description: desc,
		rowsByRel:   rowsByRel,
		anchors:     anchors,
	}
}

func TestCatalogSCCSingleStratificationNoDuplicateCalls(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeSharedTSWorkspace(t, workspace)
	writeTestFile(t, workspace, "src/infra/clock.ts", `export function readClock(): number { return Date.now(); }
`)
	writeTestFile(t, workspace, "src/core/use_clock.ts", `import { readClock } from "../infra/clock";
export function coreClock(): number { return readClock(); }
`)

	writeTestFile(t, workspace, "lintai-rules/r-calls-reach.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("scc.calls-reach").version(1).program(dl`+"`"+`
	Decl violation(Fn).
	violation(Fn) :- ts.calls_reach(Fn, _), ts.fn(Fn, _, _).
`+"`"+`).report("violation").message(() => "calls_reach");
`)
	writeTestFile(t, workspace, "lintai-rules/r-calls-or-refs.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("scc.calls-or-refs").version(1).program(dl`+"`"+`
	Decl violation(Fn).
	violation(Fn) :- ts.calls_or_refs_reach(Fn, _), ts.fn(Fn, _, _).
`+"`"+`).report("violation").message(() => "calls_or_refs");
`)
	writeTestFile(t, workspace, "lintai-rules/r-ambient.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("scc.owner-ambient").version(1).program(dl`+"`"+`
	Decl violation(Fn, Source).
	violation(Fn, Source) :- ts.owner_reaches_ambient(Fn, Source), ts.fn(Fn, _, _).
`+"`"+`).report("violation").message(() => "ambient");
`)
	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

	session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 4}, typescript.New())
	var mu sync.Mutex
	unitExecCount := make(map[string]int)
	session.hooks.beforeSharedEvaluation = func(id string) error {
		mu.Lock()
		unitExecCount[id]++
		mu.Unlock()
		return nil
	}

	var rep *TimingReport
	res, err := session.Check(WithTimingSink(context.Background(), func(r TimingReport) { rep = &r }))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Diagnostics) == 0 {
		t.Fatal("expected violations")
	}
	if unitExecCount["ts.calls/2"] != 1 {
		t.Fatalf("ts.calls/2 executed %d times, want 1 (all=%+v)", unitExecCount["ts.calls/2"], unitExecCount)
	}
	for _, id := range []string{"ts.calls_reach/2", "ts.calls_or_refs_reach/2", "ts.owner_reaches_ambient/2"} {
		if unitExecCount[id] != 1 {
			t.Fatalf("%s executed %d times, want 1", id, unitExecCount[id])
		}
	}
	idx := slices.IndexFunc(rep.Shared, func(s SharedTiming) bool { return s.ID == "ts.calls/2" })
	if idx < 0 {
		t.Fatalf("missing ts.calls/2 in shared timings: %+v", rep.Shared)
	}
	wantConsumers := []string{"scc.calls-or-refs", "scc.calls-reach", "scc.owner-ambient"}
	if !reflect.DeepEqual(rep.Shared[idx].Consumers, wantConsumers) {
		t.Fatalf("ts.calls/2 consumers = %v, want %v", rep.Shared[idx].Consumers, wantConsumers)
	}
}

func TestCatalogSCCMultiPredicateIndivisible(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	decls := `
		Decl node(Id) descr [extensional(), arg_role(Id, "entity"), arg_report_support(Id, "required")].
		Decl edge(A, B) descr [extensional()].
	`
	prelude := `
		Decl odd_reach(A, B).
		Decl even_reach(A, B).
		odd_reach(A, B) :- edge(A, B).
		even_reach(A, C) :- odd_reach(A, B), edge(B, C).
		odd_reach(A, C) :- even_reach(A, B), edge(B, C).

		Decl bad_a(A, N).
		Decl bad_b(A, N).
		bad_a(A, N) :- edge(A, _) |> do fn:group_by(A), let N = fn:count().
		bad_b(A, N) :- bad_a(A, N).
	`
	anchors := customAnchors("n1", "n2", "n3")
	rows := map[string][][]facts.Value{
		"demo.node": {{facts.String("n1")}, {facts.String("n2")}, {facts.String("n3")}},
		"demo.edge": {{facts.String("demo:n1"), facts.String("demo:n2")}, {facts.String("demo:n2"), facts.String("demo:n3")}},
	}

	workspace := t.TempDir()
	writeTestFile(t, workspace, "lintai-rules/even.ts", parallelRuleSource("scc.even", `
		Decl violation(A, B).
		violation(A, B) :- demo.node(A), demo.even_reach(A, B).
	`, `(row) => row.A + "->" + row.B`))
	writeTestFile(t, workspace, "lintai-rules/odd.ts", parallelRuleSource("scc.odd", `
		Decl violation(A, B).
		violation(A, B) :- demo.node(A), demo.odd_reach(A, B).
	`, `(row) => row.A + "->" + row.B`))
	writeTestFile(t, workspace, "lintai-rules/bad.ts", parallelRuleSource("scc.ineligible", `
		Decl violation(A, N).
		violation(A, N) :- demo.node(A), demo.bad_b(A, N).
	`, `(row) => row.A + ":" + row.N`))

	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
	prod := newCustomCatalogProducer(t, "demo", decls, prelude, rows, anchors)

	refSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, Explain: true}, prod)
	refSession.hooks.disableSharedPrelude = true
	refRes, err := refSession.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 4, Explain: true}, prod)
	var rep *TimingReport
	gotRes, err := session.Check(WithTimingSink(context.Background(), func(r TimingReport) { rep = &r }))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotRes.Diagnostics, refRes.Diagnostics) {
		t.Fatalf("diagnostics mismatch:\ngot:  %+v\nwant: %+v", gotRes.Diagnostics, refRes.Diagnostics)
	}
	if len(gotRes.Diagnostics) != 5 {
		t.Fatalf("expected 5 diagnostics, got %d: %+v", len(gotRes.Diagnostics), gotRes.Diagnostics)
	}

	wantUnitID := "demo.even_reach/2,demo.odd_reach/2"
	if rep == nil || len(rep.Shared) != 1 || rep.Shared[0].ID != wantUnitID {
		t.Fatalf("expected exactly 1 multi-predicate SCC unit %q (and no ineligible bad_a/bad_b), got %+v", wantUnitID, rep.Shared)
	}
	if rep.Shared[0].Status != TimingStatusCompleted || rep.Shared[0].Rows != 3 {
		t.Fatalf("unexpected multi-predicate shared entry: %+v", rep.Shared[0])
	}
	wantPreds := []PredicateTiming{
		{Name: "demo.even_reach", Arity: 2, Rows: 1},
		{Name: "demo.odd_reach", Arity: 2, Rows: 2},
	}
	if !reflect.DeepEqual(rep.Shared[0].Predicates, wantPreds) {
		t.Fatalf("predicates = %+v, want %+v", rep.Shared[0].Predicates, wantPreds)
	}
	for _, r := range rep.Rules {
		if r.ID == "scc.even" || r.ID == "scc.odd" {
			found := false
			for _, s := range r.Strata {
				if s.Strategy == TimingStrategyShared && s.SharedID == wantUnitID && s.Recursive {
					found = true
				}
			}
			if !found {
				t.Fatalf("rule %s missing recursive multi-predicate shared stratum: %+v", r.ID, r.Strata)
			}
		}
		if r.ID == "scc.ineligible" {
			for _, s := range r.Strata {
				if s.Strategy == TimingStrategyShared {
					t.Fatalf("ineligible transform SCC must not be shared: %+v", r.Strata)
				}
			}
		}
	}
}

func TestCatalogSCCRefCountedStoreRelease(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeSharedTSWorkspace(t, workspace)
	writeTestFile(t, workspace, "lintai-rules/single.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("release.consumer").version(1).program(dl`+"`"+`
	Decl violation(Caller, Callee).
	violation(Caller, Callee) :- ts.calls_reach(Caller, Callee), ts.fn(Caller, _, "coreStep").
`+"`"+`).report("violation").message(() => "hit");
`)
	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

	for _, tc := range []struct {
		name               string
		explain            bool
		wantReleasedBefore bool
	}{
		{name: "explain_off_releases_upstream_before_consumer", explain: false, wantReleasedBefore: true},
		{name: "explain_on_holds_upstream_until_consumer_finishes", explain: true, wantReleasedBefore: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, Explain: tc.explain}, typescript.New())
			tracker := newReleaseTracker(session)
			callsReleasedBeforeConsumer := false
			session.hooks.beforeEvaluation = func() {
				callsReleasedBeforeConsumer = tracker.released("ts.calls/2")
			}
			res, err := session.Check(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if callsReleasedBeforeConsumer != tc.wantReleasedBefore {
				t.Fatalf("callsReleasedBeforeConsumer = %v, want %v (explain=%v)", callsReleasedBeforeConsumer, tc.wantReleasedBefore, tc.explain)
			}
			tracker.assertReleasedOnce(t, "ts.calls/2", "ts.calls_reach/2")
			if tc.explain && (len(res.Diagnostics) == 0 || len(res.Diagnostics[0].Explanation) == 0) {
				t.Fatalf("expected non-empty explanation: %+v", res.Diagnostics)
			}
		})
	}

	for _, explain := range []bool{false, true} {
		t.Run(fmt.Sprintf("failure_path_explain=%v", explain), func(t *testing.T) {
			session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2, Explain: explain}, typescript.New())
			tracker := newReleaseTracker(session)
			session.hooks.beforeSharedEvaluation = func(id string) error {
				if id == "ts.calls_reach/2" {
					return errors.New("boom")
				}
				return nil
			}
			if _, err := session.Check(context.Background()); err != nil {
				t.Fatal(err)
			}
			tracker.assertReleasedOnce(t, "ts.calls/2", "ts.calls_reach/2")
		})
	}

	t.Run("cancellation_path_releases_stores", func(t *testing.T) {
		session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, Explain: true}, typescript.New())
		ctx, cancel := context.WithCancel(context.Background())
		tracker := newReleaseTracker(session)
		session.hooks.beforeSharedEvaluation = func(id string) error {
			if id == "ts.calls_reach/2" {
				cancel()
			}
			return nil
		}
		_, err := session.Check(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		tracker.assertReleasedOnce(t, "ts.calls/2", "ts.calls_reach/2")
	})
}

func TestCatalogSCCFailedNegativeDependencyFailsConsumer(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeSharedTSWorkspace(t, workspace)
	writeTestFile(t, workspace, "src/side/effect.ts", `export const sideInit = 1;
`)
	writeTestFile(t, workspace, "src/side/loader.ts", `import "./effect";
export function loadSide(): number { return 1; }
`)
	writeSharedConsumerRulePack(t, workspace)
	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

	session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 4}, typescript.New())
	var mu sync.Mutex
	ranUnits := map[string]bool{}
	session.hooks.beforeSharedEvaluation = func(id string) error {
		mu.Lock()
		ranUnits[id] = true
		mu.Unlock()
		if id == "ts.import_has_symbols/1" {
			return errors.New("import_has_symbols exploded")
		}
		return nil
	}

	var rep *TimingReport
	res, err := session.Check(WithTimingSink(context.Background(), func(r TimingReport) { rep = &r }))
	if err != nil {
		t.Fatal(err)
	}
	for _, skippedID := range []string{"ts.import_runtime/1", "ts.module_imports/2", "ts.imports_reach/2"} {
		if ranUnits[skippedID] {
			t.Fatalf("downstream unit %s must be skipped after negative dep failure, but ran", skippedID)
		}
	}
	if rep == nil || !rep.Complete || len(rep.Shared) != 6 {
		t.Fatalf("unexpected timing report: %+v", rep)
	}
	sharedByID := map[string]SharedTiming{}
	for _, s := range rep.Shared {
		sharedByID[s.ID] = s
	}
	if s := sharedByID["ts.import_has_symbols/1"]; s.Status != TimingStatusFailed || s.Rows != 0 || s.ElapsedUS == nil {
		t.Fatalf("import_has_symbols = %+v, want failed with rows=0 and non-nil elapsed_us", s)
	}
	if s := sharedByID["ts.calls_reach/2"]; s.Status != TimingStatusCompleted || s.Rows == 0 || s.ElapsedUS == nil {
		t.Fatalf("unrelated shared unit ts.calls_reach/2 should succeed: %+v", s)
	}
	for _, skippedID := range []string{"ts.import_runtime/1", "ts.module_imports/2", "ts.imports_reach/2"} {
		if s := sharedByID[skippedID]; s.Status != TimingStatusSkipped || s.ElapsedUS != nil || s.Rows != 0 {
			t.Fatalf("unit %s = %+v, want skipped with nil elapsed_us", skippedID, s)
		}
	}
	byRule := diagnosticsByRule(res.Diagnostics)
	for _, id := range []string{"shared.import-cycles", "shared.import-domain-infra"} {
		diags := byRule[id]
		if len(diags) != 1 || diags[0].DiagnosticKind != diagnostics.KindRuleExecutionError || diags[0].Phase != "evaluation" || !strings.Contains(diags[0].Message, "import_has_symbols exploded") {
			t.Fatalf("consumer %s must fail with root-cause error (never empty substitution), got %+v", id, diags)
		}
		if diags[0].Provenance.FactRevision == "" || len(diags[0].Provenance.ProducerNamespaces) == 0 || diags[0].Provenance.RuleVersion != 1 {
			t.Fatalf("affected consumer %s missing provenance: %+v", id, diags[0].Provenance)
		}
	}
	for _, rt := range rep.Rules {
		if strings.HasPrefix(rt.ID, "shared.import-") {
			if rt.Status != TimingStatusFailed || rt.ElapsedUS == nil || len(rt.Strata) != 0 {
				t.Fatalf("affected consumer %s bad timing: %+v", rt.ID, rt)
			}
		}
		if strings.HasPrefix(rt.ID, "shared.call-") {
			if rt.Status != TimingStatusCompleted {
				t.Fatalf("unaffected call consumer %s should complete: %+v", rt.ID, rt)
			}
			usedShared := false
			for _, s := range rt.Strata {
				if s.Strategy == TimingStrategyShared && s.SharedID == "ts.calls_reach/2" {
					usedShared = true
				}
			}
			if !usedShared {
				t.Fatalf("unaffected call consumer %s should still use shared store: %+v", rt.ID, rt)
			}
		}
	}
	// Call consumers and independent rules must still succeed.
	if len(byRule["shared.call-core-infra"]) == 0 || byRule["shared.call-core-infra"][0].DiagnosticKind != diagnostics.KindArchitectureViolation {
		t.Fatalf("unrelated call consumer should succeed, got %+v", byRule["shared.call-core-infra"])
	}
	if len(byRule["shared.independent-shell-fn"]) == 0 || byRule["shared.independent-shell-fn"][0].DiagnosticKind != diagnostics.KindArchitectureViolation {
		t.Fatalf("independent rule should succeed, got %+v", byRule["shared.independent-shell-fn"])
	}
}

func TestCatalogSCCDeterministicMultiFailureErrorSelection(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeSharedTSWorkspace(t, workspace)
	writeTestFile(t, workspace, "lintai-rules/both.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("multi.fail").version(1).program(dl`+"`"+`
	Decl violation(Fn).
	violation(Fn) :- ts.calls_reach(Fn, _), ts.imports_reach(_, _), ts.fn(Fn, _, _).
`+"`"+`).report("violation").message(() => "hit");
`)
	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

	// Under 4 workers, force ts.import_has_symbols/1 to fail BEFORE ts.calls/2 in wall time.
	// Deterministic root-cause selection must still pick ts.calls/2 ("ts.calls/2" < "ts.import_has_symbols/1").
	session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 4}, typescript.New())
	importFailed := make(chan struct{})
	session.hooks.beforeSharedEvaluation = func(id string) error {
		switch id {
		case "ts.import_has_symbols/1":
			close(importFailed)
			return errors.New("later-id-error")
		case "ts.calls/2":
			select {
			case <-importFailed:
			case <-time.After(2 * time.Second):
			}
			return errors.New("earlier-id-error")
		}
		return nil
	}

	res, err := session.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Diagnostics) != 1 || res.Diagnostics[0].Phase != "evaluation" || !strings.Contains(res.Diagnostics[0].Message, "earlier-id-error") {
		t.Fatalf("expected deterministic first-by-unitID error (earlier-id-error), got %+v", res.Diagnostics)
	}
}

func TestCatalogSCCCancellationDuringWait(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeSharedTSWorkspace(t, workspace)
	writeTestFile(t, workspace, "lintai-rules/waiter.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("cancel.waiter").version(1).program(dl`+"`"+`
	Decl violation(Fn).
	violation(Fn) :- ts.calls_reach(Fn, _), ts.fn(Fn, _, _).
`+"`"+`).report("violation").message(() => "hit");
`)
	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

	session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 4}, typescript.New())
	ctx, cancel := context.WithCancel(context.Background())
	var consumerRan atomic.Bool
	tracker := newReleaseTracker(session)
	dispatched := make(chan struct{})
	session.hooks.afterDispatch = func() {
		close(dispatched)
	}
	session.hooks.beforeSharedEvaluation = func(id string) error {
		if id == "ts.calls/2" {
			// Wait until every queue item is with a worker so ts.calls_reach/2 and
			// cancel.waiter can only end through the dependency wait.
			<-dispatched
			cancel()
		}
		return nil
	}
	session.hooks.beforeEvaluation = func() {
		consumerRan.Store(true)
	}

	var rep *TimingReport
	_, err = session.Check(WithTimingSink(ctx, func(r TimingReport) { rep = &r }))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if consumerRan.Load() {
		t.Fatal("consumer must not evaluate after cancellation during wait")
	}
	if rep == nil || rep.Complete {
		t.Fatalf("cancelled report must have complete=false: %+v", rep)
	}
	tracker.assertReleasedOnce(t, "ts.calls/2", "ts.calls_reach/2")
	if session.currentFacts != nil || session.currentResult != nil {
		t.Fatal("cancelled check must not retain session facts or results")
	}
}

func TestFactLimit4To1ProjectionWithLimit5(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	decls := `
		Decl item(Entity, Tag) descr [extensional(), arg_role(Entity, "entity"), arg_report_support(Entity, "required")].
	`
	prelude := `
		Decl tagged(Entity, Tag).
		tagged(E, T) :- item(E, T).
	`
	anchors := customAnchors("e1")
	rows := map[string][][]facts.Value{
		"demo.item": {
			{facts.String("e1"), facts.String("t0")},
			{facts.String("e1"), facts.String("t1")},
			{facts.String("e1"), facts.String("t2")},
			{facts.String("e1"), facts.String("t3")},
		},
	}

	workspace := t.TempDir()
	// Projects 4 catalog rows (demo.tagged) down to 1 distinct violation row.
	writeTestFile(t, workspace, "lintai-rules/proj.ts", parallelRuleSource("limit.proj", `
		Decl violation(Entity).
		violation(E) :- demo.tagged(E, _).
	`, `() => "projected"`))
	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
	prod := newCustomCatalogProducer(t, "demo", decls, prelude, rows, anchors)

	// Limit 5: catalogRows=4, privateDerivedRows=1, total 5 <= 5, succeeds.
	passSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 5}, prod)
	var rep *TimingReport
	passRes, err := passSession.Check(WithTimingSink(context.Background(), func(r TimingReport) { rep = &r }))
	if err != nil {
		t.Fatal(err)
	}
	if len(passRes.Diagnostics) != 1 || passRes.Diagnostics[0].DiagnosticKind != diagnostics.KindArchitectureViolation {
		t.Fatalf("limit 5 should pass 4-to-1 projection, got %+v", passRes.Diagnostics)
	}
	if rep == nil || len(rep.Shared) != 1 || rep.Shared[0].Rows != 4 {
		t.Fatalf("expected shared demo.tagged/2 with 4 rows, got %+v", rep)
	}

	// Limit 4: catalogRows=4, privateDerivedRows=1, total 5 > 4, fails.
	failSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 4}, prod)
	failRes, err := failSession.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	assertFactLimitFailure(t, failRes.Diagnostics, "limit.proj")
}

func TestFactLimitDoAggregateExceedingLimit1FailsBothConsumerAndPrivate(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	decls := `
		Decl item(Entity, Group) descr [extensional(), arg_role(Entity, "entity"), arg_report_support(Entity, "required")].
		Decl marker(Group) descr [extensional()].
	`
	prelude := `
		Decl active_group(Group).
		active_group(G) :- marker(G).
	`
	anchors := customAnchors("e1", "e2", "e3", "e4")
	rows := map[string][][]facts.Value{
		"demo.item": {
			{facts.String("e1"), facts.String("g1")},
			{facts.String("e2"), facts.String("g2")},
			{facts.String("e3"), facts.String("g3")},
			{facts.String("e4"), facts.String("g4")},
		},
		"demo.marker": {
			{facts.String("g1")},
		},
	}

	workspace := t.TempDir()
	// Private-only rule: do-aggregate emits 4 rows (directly over base EDB demo.item).
	writeTestFile(t, workspace, "lintai-rules/priv-agg.ts", parallelRuleSource("agg.private", `
		Decl agg(Group, N).
		agg(Group, N) :- demo.item(_, Group) |> do fn:group_by(Group), let N = fn:count().
		Decl violation(Entity).
		violation(Entity) :- demo.item(Entity, "never"), agg("never", _).
	`, `() => "priv"`))
	// Catalog consumer rule: uses demo.active_group/1 (1 row) + do-aggregate emitting 4 rows.
	writeTestFile(t, workspace, "lintai-rules/cons-agg.ts", parallelRuleSource("agg.consumer", `
		Decl agg(Group, N).
		agg(Group, N) :- demo.item(_, Group) |> do fn:group_by(Group), let N = fn:count().
		Decl violation(Entity).
		violation(Entity) :- demo.active_group("never"), demo.item(Entity, "never"), agg("never", _).
	`, `() => "cons"`))
	// Exact-boundary private rule: 1 catalog row (active_group) + 1 do-aggregate row = 2 total.
	writeTestFile(t, workspace, "lintai-rules/cons-agg-one.ts", parallelRuleSource("agg.consumer-one", `
		Decl agg(Group, N).
		agg(Group, N) :- demo.active_group(Group) |> do fn:group_by(Group), let N = fn:count().
		Decl violation(Entity).
		violation(Entity) :- demo.item(Entity, "never"), agg("never", _).
	`, `() => "cons1"`))

	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
	prod := newCustomCatalogProducer(t, "demo", decls, prelude, rows, anchors)

	// FactLimit=1 fails all three rules during evaluation.
	session1 := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2, FactLimit: 1}, prod)
	res1, err := session1.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	byRule1 := diagnosticsByRule(res1.Diagnostics)
	assertFactLimitFailure(t, byRule1["agg.private"], "agg.private")
	assertFactLimitFailure(t, byRule1["agg.consumer"], "agg.consumer")
	assertFactLimitFailure(t, byRule1["agg.consumer-one"], "agg.consumer-one")

	// All 3 rules pass with a generous limit.
	sessionLarge := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 100}, prod)
	resLarge, err := sessionLarge.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(resLarge.Diagnostics) != 0 {
		t.Fatalf("expected all 3 rules to pass at limit 100, got %+v", resLarge.Diagnostics)
	}

	// Verify agg.consumer-one exact boundary: catalogRows(1) + privateDerivedRows(1) = 2
	// (fails at limit 1 above, passes at limit 2).
	sPass := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 2}, prod)
	rPass, err := sPass.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if diags := diagnosticsByRule(rPass.Diagnostics)["agg.consumer-one"]; len(diags) != 0 {
		t.Fatalf("agg.consumer-one should pass at limit 2, got %+v", diags)
	}
}

func TestCatalogSCCPrivateJoinOrderRetryPreservesSharedInputsAndTimings(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	decls := `
		Decl item(X, K) descr [extensional(), arg_role(X, "entity"), arg_report_support(X, "required")].
	`
	prelude := `
		Decl hot(X, K).
		hot(X, K) :- item(X, K).
	`
	ids := make([]string, 10)
	itemRows := make([][]facts.Value, 10)
	for i := range 10 {
		ids[i] = fmt.Sprintf("x%d", i)
		itemRows[i] = []facts.Value{facts.String(ids[i]), facts.String("hot")}
	}
	prod := newCustomCatalogProducer(t, "demo", decls, prelude, map[string][][]facts.Value{"demo.item": itemRows}, customAnchors(ids...))

	workspace := t.TempDir()
	// demo.hot has 10 rows (catalogRows = 10).
	// Reordered join starts at demo.hot(10) * medium(5 hot rows) = 50 intermediate rows (> 35) and retries.
	// Written order filt(15) -> demo.hot(1 match on x0) -> medium(5) produces 5 rows (10 + 5 = 15 <= 35) and succeeds.
	writeTestFile(t, workspace, "lintai-rules/skew-consumer.ts", skewRetryRuleSource("retry.skew-consumer", "demo:x0", "demo.hot"))
	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

	refSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 35, Explain: true}, prod)
	refSession.hooks.disableSharedPrelude = true
	refSession.hooks.disableJoinReorder = true
	refRes, err := refSession.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 35, Explain: true}, prod)
	var sharedRuns atomic.Int64
	session.hooks.beforeSharedEvaluation = func(id string) error {
		if id == "demo.hot/2" {
			sharedRuns.Add(1)
		}
		return nil
	}
	var rep *TimingReport
	res, err := session.Check(WithTimingSink(context.Background(), func(r TimingReport) { rep = &r }))
	if err != nil {
		t.Fatal(err)
	}
	if sharedRuns.Load() != 1 {
		t.Fatalf("demo.hot/2 ran %d times, want 1 (must not re-run on consumer retry)", sharedRuns.Load())
	}
	if !reflect.DeepEqual(res.Diagnostics, refRes.Diagnostics) {
		t.Fatalf("retried consumer diagnostics/explanations differ from reference:\ngot:  %+v\nwant: %+v", res.Diagnostics, refRes.Diagnostics)
	}
	if len(res.Diagnostics) != 5 {
		t.Fatalf("expected 5 findings after private retry, got %d", len(res.Diagnostics))
	}
	if rep == nil || len(rep.Rules) != 1 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	rt := rep.Rules[0]
	if rt.Status != TimingStatusCompleted || rt.FallbackUS == nil {
		t.Fatalf("expected completed rule with fallback_us after retry: %+v", rt)
	}
	foundSharedHot := false
	foundOrigHit := false
	for _, s := range rt.Strata {
		if s.Strategy == TimingStrategyShared && s.SharedID == "demo.hot/2" && !s.Recursive {
			foundSharedHot = true
		}
		if s.Strategy == TimingStrategyOriginal && len(s.Predicates) == 1 && s.Predicates[0].Name == "hit" {
			foundOrigHit = true
		}
	}
	if !foundSharedHot || !foundOrigHit {
		t.Fatalf("private retry must preserve shared_id stratum and mark retried private stratum original: %+v", rt.Strata)
	}
}

func TestCatalogSCCFullNestedExplainParity(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeTestFile(t, workspace, "tsconfig.json", `{
  "compilerOptions": { "strict": true, "target": "ES2022", "module": "ESNext", "moduleResolution": "bundler", "types": [] },
  "include": ["src"]
}
`)
	// Diamond call graph (multiple proofs: entry -> left -> sink AND entry -> right -> sink).
	writeTestFile(t, workspace, "src/calls/sink.ts", `export function sink(): number { return 1; }
`)
	writeTestFile(t, workspace, "src/calls/left.ts", `import { sink } from "./sink";
export function left(): number { return sink(); }
`)
	writeTestFile(t, workspace, "src/calls/right.ts", `import { sink } from "./sink";
export function right(): number { return sink(); }
`)
	writeTestFile(t, workspace, "src/calls/entry.ts", `import { left } from "./left";
import { right } from "./right";
export function entry(): number { return left() + right(); }
`)
	// Side-effect import (triggers !ts.import_has_symbols in ts.import_runtime).
	writeTestFile(t, workspace, "src/imports/effect.ts", `export const initialized = true;
`)
	writeTestFile(t, workspace, "src/imports/mid.ts", `import "./effect";
export function mid(): number { return 1; }
`)
	writeTestFile(t, workspace, "src/imports/top.ts", `import { mid } from "./mid";
export function top(): number { return mid(); }
`)

	writeTestFile(t, workspace, "lintai-rules/explain-calls.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("explain.calls").version(1).program(dl`+"`"+`
	Decl violation(Caller, Callee).
	violation(Caller, Callee) :-
		ts.fn(Caller, _, "entry"),
		ts.calls_reach(Caller, Callee),
		ts.fn(Callee, _, "sink").
`+"`"+`).report("violation").message(() => "entry reaches sink");
`)
	writeTestFile(t, workspace, "lintai-rules/explain-imports.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("explain.imports").version(1).program(dl`+"`"+`
	Decl violation(Mod, To).
	violation(Mod, To) :-
		ts.module_path(Mod, From),
		lintai.glob(From, "src/imports/top.ts"),
		ts.imports_reach(From, To),
		lintai.glob(To, "src/imports/effect.ts").
`+"`"+`).report("violation").message(() => "top reaches effect");
`)
	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

	refSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, Explain: true}, typescript.New())
	refSession.hooks.disableSharedPrelude = true
	refRes, err := refSession.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	for _, workers := range []int{1, 4} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: workers, Explain: true}, typescript.New())
			gotRes, err := session.Check(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(gotRes.Diagnostics, refRes.Diagnostics) {
				t.Fatalf("explain diagnostics mismatch (workers=%d):\ngot:  %+v\nwant: %+v", workers, gotRes.Diagnostics, refRes.Diagnostics)
			}
			byRule := diagnosticsByRule(gotRes.Diagnostics)
			callsExpl := strings.Join(byRule["explain.calls"][0].Explanation, "\n")
			for _, want := range []string{"ts.calls_reach(", "ts.calls(", "ts.call_edge(", "ts.site_owner("} {
				if !strings.Contains(callsExpl, want) {
					t.Fatalf("calls explanation missing %q:\n%s", want, callsExpl)
				}
			}
			importsExpl := strings.Join(byRule["explain.imports"][0].Explanation, "\n")
			for _, want := range []string{"ts.imports_reach(", "ts.module_imports(", "ts.import_runtime(", "!ts.import_has_symbols(", "ts.import_edge("} {
				if !strings.Contains(importsExpl, want) {
					t.Fatalf("imports explanation missing %q:\n%s", want, importsExpl)
				}
			}
		})
	}
}

func TestTimingsV2SchemaAndDependencyWaitExclusion(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeSharedTSWorkspace(t, workspace)
	writeTestFile(t, workspace, "lintai-rules/consumer.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("timing.v2-consumer").version(1).program(dl`+"`"+`
	Decl violation(Fn).
	violation(Fn) :- ts.calls_reach(Fn, _), ts.fn(Fn, _, "coreStep").
`+"`"+`).report("violation").message(() => "hit");
`)
	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

	session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 4}, typescript.New())
	const sleepDur = 40 * time.Millisecond
	session.hooks.beforeSharedEvaluation = func(id string) error {
		if id == "ts.calls/2" {
			time.Sleep(sleepDur)
		}
		return nil
	}

	var rep *TimingReport
	if _, err := session.Check(WithTimingSink(context.Background(), func(r TimingReport) { rep = &r })); err != nil {
		t.Fatal(err)
	}
	if rep == nil || rep.Version != 2 || !rep.Complete {
		t.Fatalf("unexpected v2 report header: %+v", rep)
	}
	raw, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{`"version":2`, `"status":"completed"`, `"recursive":true`, `"recursive":false`} {
		if !strings.Contains(text, want) {
			t.Fatalf("v2 JSON missing %s:\n%s", want, text)
		}
	}
	if len(rep.Rules) != 1 || rep.Rules[0].ElapsedUS == nil {
		t.Fatalf("unexpected rule timing: %+v", rep.Rules)
	}
	// Consumer rule elapsed_us excludes dependency wait (ts.calls/2 slept 40ms).
	if *rep.Rules[0].ElapsedUS >= sleepDur.Microseconds() {
		t.Fatalf("consumer rule elapsed_us=%d us appears to include %d us catalog dependency wait", *rep.Rules[0].ElapsedUS, sleepDur.Microseconds())
	}
	// Downstream unit ts.calls_reach/2 elapsed_us also excludes ts.calls/2's 40ms wait.
	var callsReach *SharedTiming
	for i := range rep.Shared {
		if rep.Shared[i].ID == "ts.calls_reach/2" {
			callsReach = &rep.Shared[i]
			break
		}
	}
	if callsReach == nil || callsReach.ElapsedUS == nil {
		t.Fatalf("expected ts.calls_reach/2 timing with non-nil elapsed_us, got %+v", rep.Shared)
	}
	if *callsReach.ElapsedUS >= sleepDur.Microseconds() {
		t.Fatalf("ts.calls_reach/2 elapsed_us=%d us appears to include %d us upstream wait", *callsReach.ElapsedUS, sleepDur.Microseconds())
	}
}

func TestCatalogSCCUnitRetryAndPanicRecovery(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("unit_reordered_limit_retries_own_original_order_once", func(t *testing.T) {
		decls := `
			Decl filt(X, Z) descr [extensional(), arg_role(X, "entity"), arg_report_support(X, "required")].
			Decl item(X, K) descr [extensional()].
			Decl medium(K, Y) descr [extensional()].
		`
		prelude := `
			Decl hit(X, K, Y, Z).
			hit(X, K, Y, Z) :- filt(X, Z), item(X, K), medium(K, Y).
		`
		ids := make([]string, 0, 15)
		filtRows := make([][]facts.Value, 0, 15)
		ids = append(ids, "x0")
		filtRows = append(filtRows, []facts.Value{facts.String("x0"), facts.String("z0")})
		for i := 1; i < 15; i++ {
			id := fmt.Sprintf("u%d", i)
			ids = append(ids, id)
			filtRows = append(filtRows, []facts.Value{facts.String(id), facts.String(fmt.Sprintf("z%d", i))})
		}
		itemRows := make([][]facts.Value, 10)
		for i := range 10 {
			itemRows[i] = []facts.Value{facts.String(fmt.Sprintf("demo:x%d", i)), facts.String("hot")}
		}
		mediumRows := make([][]facts.Value, 0, 12)
		for i := range 5 {
			mediumRows = append(mediumRows, []facts.Value{facts.String("hot"), facts.String(fmt.Sprintf("y%d", i))})
		}
		for i := range 7 {
			mediumRows = append(mediumRows, []facts.Value{facts.String(fmt.Sprintf("cold%d", i)), facts.String("y0")})
		}
		prod := newCustomCatalogProducer(t, "demo", decls, prelude, map[string][][]facts.Value{
			"demo.filt":   filtRows,
			"demo.item":   itemRows,
			"demo.medium": mediumRows,
		}, customAnchors(ids...))

		ws := t.TempDir()
		writeTestFile(t, ws, "lintai-rules/use-hit.ts", parallelRuleSource("unit.retry", `
			Decl violation(X, Y).
			violation(X, Y) :- demo.hit(X, _, Y, _).
		`, `(row) => row.X + ":" + row.Y`))
		root := testpack.Build(t, repoRoot, ws, "lintai-rules/*.ts")

		// FactLimit=25: reordered unit joins item(10)*medium(5)=50 > 25, retries written order
		// filt(15)->item(1)->medium(5) producing 5 rows <= 25, and consumer adds 5 rows (total 10 <= 25).
		session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 25}, prod)
		var rep *TimingReport
		res, err := session.Check(WithTimingSink(context.Background(), func(r TimingReport) { rep = &r }))
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Diagnostics) != 5 {
			t.Fatalf("expected 5 findings after unit retry, got %d: %+v", len(res.Diagnostics), res.Diagnostics)
		}
		if rep == nil || len(rep.Shared) != 1 || rep.Shared[0].Status != TimingStatusCompleted || rep.Shared[0].Rows != 5 {
			t.Fatalf("unexpected shared timing after unit retry: %+v", rep)
		}
	})

	t.Run("unit_panic_marks_failed_skips_downstream_and_releases_stores", func(t *testing.T) {
		ws := t.TempDir()
		writeSharedTSWorkspace(t, ws)
		writeSharedConsumerRulePack(t, ws)
		root := testpack.Build(t, repoRoot, ws, "lintai-rules/*.ts")

		session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2}, typescript.New())
		tracker := newReleaseTracker(session)
		session.hooks.beforeSharedEvaluation = func(id string) error {
			if id == "ts.calls/2" {
				panic("simulated unit panic")
			}
			return nil
		}

		var rep *TimingReport
		res, err := session.Check(WithTimingSink(context.Background(), func(r TimingReport) { rep = &r }))
		if err != nil {
			t.Fatal(err)
		}
		sharedByID := map[string]SharedTiming{}
		for _, s := range rep.Shared {
			sharedByID[s.ID] = s
		}
		if sharedByID["ts.calls/2"].Status != TimingStatusFailed {
			t.Fatalf("panicked unit status = %+v, want failed", sharedByID["ts.calls/2"])
		}
		if sharedByID["ts.calls_reach/2"].Status != TimingStatusSkipped || sharedByID["ts.calls_reach/2"].ElapsedUS != nil {
			t.Fatalf("downstream unit must be skipped: %+v", sharedByID["ts.calls_reach/2"])
		}
		byRule := diagnosticsByRule(res.Diagnostics)
		for _, id := range []string{"shared.call-core-infra", "shared.call-domain-sink", "shared.call-pure-shell"} {
			diags := byRule[id]
			if len(diags) != 1 || diags[0].Phase != "evaluation" || !strings.Contains(diags[0].Message, "simulated unit panic") {
				t.Fatalf("consumer %s should fail with panic root cause, got %+v", id, diags)
			}
		}
		tracker.assertReleasedOnce(t, "ts.calls/2", "ts.calls_reach/2")
	})
}

func TestPrepareProgramRejectsInvalidSharedStratumSplit(t *testing.T) {
	mutualProd := newCustomCatalogProducer(t, "demo", `
		Decl edge(A, B) descr [extensional()].
	`, `
		Decl odd_reach(A, B).
		Decl even_reach(A, B).
		odd_reach(A, B) :- edge(A, B).
		even_reach(A, C) :- odd_reach(A, B), edge(B, C).
		odd_reach(A, C) :- even_reach(A, B), edge(B, C).
	`, nil, nil)
	mutualCat, err := bindProducers([]backend.Producer{mutualProd})
	if err != nil {
		t.Fatal(err)
	}
	evenSym := ast.PredicateSym{Symbol: "demo.even_reach", Arity: 2}
	oddSym := ast.PredicateSym{Symbol: "demo.odd_reach", Arity: 2}

	chainProd := newCustomCatalogProducer(t, "demo", `
		Decl edge(A, B) descr [extensional()].
	`, `
		Decl step(A, B).
		Decl reach(A, B).
		step(A, B) :- edge(A, B).
		reach(A, B) :- step(A, B).
		reach(A, C) :- reach(A, B), step(B, C).
	`, nil, nil)
	chainCat, err := bindProducers([]backend.Producer{chainProd})
	if err != nil {
		t.Fatal(err)
	}
	stepSym := ast.PredicateSym{Symbol: "demo.step", Arity: 2}
	reachSym := ast.PredicateSym{Symbol: "demo.reach", Arity: 2}

	cases := []struct {
		name           string
		cat            producerCatalog
		graph          *catalogGraph
		ruleText       string
		expectNonEmpty []string
		wantSub        string
	}{
		{
			name: "mixed_shared_and_private_stratum",
			cat:  mutualCat,
			graph: func() *catalogGraph {
				u := &catalogSCCUnit{
					id:      "demo.even_reach/2",
					predSet: map[ast.PredicateSym]struct{}{evenSym: {}},
				}
				return &catalogGraph{
					units:      map[string]*catalogSCCUnit{u.id: u},
					predToUnit: map[ast.PredicateSym]*catalogSCCUnit{evenSym: u},
				}
			}(),
			ruleText: `
				Decl violation(A, B).
				violation(A, B) :- demo.even_reach(A, B).
			`,
			wantSub: "mixes shared catalog unit",
		},
		{
			name: "mixed_distinct_unit_ids_in_stratum",
			cat:  mutualCat,
			graph: func() *catalogGraph {
				uEven := &catalogSCCUnit{
					id:      "demo.even_reach/2",
					predSet: map[ast.PredicateSym]struct{}{evenSym: {}},
				}
				uOdd := &catalogSCCUnit{
					id:      "demo.odd_reach/2",
					predSet: map[ast.PredicateSym]struct{}{oddSym: {}},
				}
				return &catalogGraph{
					units:      map[string]*catalogSCCUnit{uEven.id: uEven, uOdd.id: uOdd},
					predToUnit: map[ast.PredicateSym]*catalogSCCUnit{evenSym: uEven, oddSym: uOdd},
				}
			}(),
			ruleText: `
				Decl violation(A, B).
				violation(A, B) :- demo.even_reach(A, B), demo.odd_reach(A, B).
			`,
			wantSub: "mixes distinct catalog units",
		},
		{
			name: "private_clause_references_unrouted_shared_predicate",
			cat:  chainCat,
			graph: func() *catalogGraph {
				uStep := &catalogSCCUnit{
					id:      "demo.step/2",
					predSet: map[ast.PredicateSym]struct{}{stepSym: {}},
				}
				uReach := &catalogSCCUnit{
					id:       "demo.reach/2",
					predSet:  map[ast.PredicateSym]struct{}{reachSym: {}},
					unitDeps: []string{uStep.id},
				}
				// Omit stepSym from predToUnit so step/2 is pulled in only via unitDeps
				// and not marked as a direct dependency of the consumer.
				return &catalogGraph{
					units:      map[string]*catalogSCCUnit{uStep.id: uStep, uReach.id: uReach},
					predToUnit: map[ast.PredicateSym]*catalogSCCUnit{reachSym: uReach},
				}
			}(),
			ruleText: `
				Decl violation(A, B).
				violation(A, B) :- demo.reach(A, B), demo.step(A, B).
			`,
			wantSub: "unrouted shared predicate",
		},
		{
			name: "expect_non_empty_references_unrouted_shared_predicate",
			cat:  chainCat,
			graph: func() *catalogGraph {
				uStep := &catalogSCCUnit{
					id:      "demo.step/2",
					predSet: map[ast.PredicateSym]struct{}{stepSym: {}},
				}
				uReach := &catalogSCCUnit{
					id:       "demo.reach/2",
					predSet:  map[ast.PredicateSym]struct{}{reachSym: {}},
					unitDeps: []string{uStep.id},
				}
				return &catalogGraph{
					units:      map[string]*catalogSCCUnit{uStep.id: uStep, uReach.id: uReach},
					predToUnit: map[ast.PredicateSym]*catalogSCCUnit{reachSym: uReach},
				}
			}(),
			ruleText: `
				Decl violation(A, B).
				violation(A, B) :- demo.reach(A, B).
			`,
			expectNonEmpty: []string{"demo.step"},
			wantSub:        "unrouted shared predicate",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, perr := prepareProgram(
				tc.cat.sources,
				tc.cat.schemaDecls,
				tc.graph,
				tc.cat.namespaces,
				runtime.ProgramOutput{Text: tc.ruleText},
				[]string{"violation"},
				nil,
				tc.expectNonEmpty,
				nil,
			)
			if perr == nil {
				t.Fatalf("expected program_analysis error for %s, got nil", tc.name)
			}
			if perr.phase != "program_analysis" {
				t.Fatalf("phase = %q, want program_analysis (err=%v)", perr.phase, perr)
			}
			if !strings.Contains(perr.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want %q", perr.Error(), tc.wantSub)
			}
		})
	}
}

func TestRunCatalogUnitFailsOnNilDependencyStore(t *testing.T) {
	prod := newCustomCatalogProducer(t, "demo", `
		Decl item(X) descr [extensional()].
		Decl blocked(X) descr [extensional()].
	`, `
		Decl is_blocked(X).
		is_blocked(X) :- blocked(X).
		Decl allowed(X).
		allowed(X) :- item(X), !is_blocked(X).
	`, nil, nil)
	cat, err := bindProducers([]backend.Producer{prod})
	if err != nil {
		t.Fatal(err)
	}
	depUnit := cat.graph.units["demo.is_blocked/1"]
	targetUnit := cat.graph.units["demo.allowed/1"]
	if depUnit == nil || targetUnit == nil {
		t.Fatalf("missing catalog units: %+v", cat.graph.units)
	}

	depRun := &catalogUnitRun{
		unit:   depUnit,
		done:   make(chan struct{}),
		status: TimingStatusCompleted,
		counts: map[ast.PredicateSym]int{{Symbol: "demo.is_blocked", Arity: 1}: 1},
		// store intentionally left nil to simulate premature release.
	}
	close(depRun.done)

	targetRun := &catalogUnitRun{
		unit:   targetUnit,
		deps:   []*catalogUnitRun{depRun},
		done:   make(chan struct{}),
		status: TimingStatusCancelled,
	}

	baseStore := factstore.NewMultiIndexedArrayInMemoryStore()
	baseStore.Add(ast.NewAtom("demo.item", ast.String("x1")))
	assembled := composedFacts{
		base:       baseStore,
		factCounts: map[ast.PredicateSym]int{{Symbol: "demo.item", Arity: 1}: 1},
	}

	runCatalogUnit(context.Background(), targetRun, assembled, Config{}, testHooks{})
	if targetRun.status != TimingStatusFailed {
		t.Fatalf("status = %q, want %q", targetRun.status, TimingStatusFailed)
	}
	if targetRun.rootCauseErr == nil || !strings.Contains(targetRun.rootCauseErr.Error(), "released before use") {
		t.Fatalf("rootCauseErr = %v, want dependency released-before-use error", targetRun.rootCauseErr)
	}
	if targetRun.loadStore() != nil {
		t.Fatal("failed catalog unit must not publish a store")
	}
}

func TestRunCatalogUnitPostEvalTotalLimitDoesNotRetry(t *testing.T) {
	prod := newCustomCatalogProducer(t, "demo", `
		Decl big(X, K) descr [extensional()].
		Decl small(K, Y) descr [extensional()].
		Decl extra(X, Y) descr [extensional()].
	`, `
		Decl out(X, Y).
		out(X, Y) :- big(X, K), small(K, Y).
		out(X, Y) :- extra(X, Y).
	`, nil, nil)
	cat, err := bindProducers([]backend.Producer{prod})
	if err != nil {
		t.Fatal(err)
	}
	unit := cat.graph.units["demo.out/2"]
	if unit == nil {
		t.Fatalf("missing demo.out/2 unit: %+v", cat.graph.units)
	}

	baseRaw := factstore.NewMultiIndexedArrayInMemoryStore()
	// big has 6 rows, small has 2 rows (so join planner reorders big, small -> small, big).
	// Clause 1 produces 3 rows (<= limit 4); clause 2 produces 3 distinct rows (<= limit 4).
	// Combined total is 6 rows > limit 4, triggering post-evaluation total limit.
	for i := range 3 {
		baseRaw.Add(ast.NewAtom("demo.big", ast.String(fmt.Sprintf("b%d", i)), ast.String("k0")))
	}
	for i := 3; i < 6; i++ {
		baseRaw.Add(ast.NewAtom("demo.big", ast.String(fmt.Sprintf("b%d", i)), ast.String("cold")))
	}
	baseRaw.Add(ast.NewAtom("demo.small", ast.String("k0"), ast.String("y0")))
	baseRaw.Add(ast.NewAtom("demo.small", ast.String("unused"), ast.String("y1")))
	for i := range 3 {
		baseRaw.Add(ast.NewAtom("demo.extra", ast.String(fmt.Sprintf("e%d", i)), ast.String("ye")))
	}

	factCounts := map[ast.PredicateSym]int{
		{Symbol: "demo.big", Arity: 2}:   6,
		{Symbol: "demo.small", Arity: 2}: 2,
		{Symbol: "demo.extra", Arity: 2}: 3,
	}
	// Confirm join planner actually reorders clause 1.
	planned := planJoinOrder(unit.info, unit.predToStratum, factCounts)
	if !planned.changed {
		t.Fatal("expected join planner to reorder big/small clause")
	}

	countingBase := newCountingReadStore(baseRaw)
	run := &catalogUnitRun{
		unit:   unit,
		done:   make(chan struct{}),
		status: TimingStatusCancelled,
	}
	assembled := composedFacts{
		base:       countingBase,
		factCounts: factCounts,
	}

	runCatalogUnit(context.Background(), run, assembled, Config{FactLimit: 4}, testHooks{})
	if run.status != TimingStatusFailed {
		t.Fatalf("status = %q, want %q", run.status, TimingStatusFailed)
	}
	if run.rootCauseErr == nil || !strings.Contains(run.rootCauseErr.Error(), "fact size limit reached") {
		t.Fatalf("rootCauseErr = %v, want fact size limit error", run.rootCauseErr)
	}

	extraScans := 0
	unindexedBigScans := 0
	for _, q := range countingBase.queries {
		if q.predicate == "demo.extra" {
			extraScans++
		}
		if q.predicate == "demo.big" && !q.boundMask[0] && !q.boundMask[1] {
			unindexedBigScans++
		}
	}
	if extraScans != 1 || unindexedBigScans != 0 {
		t.Fatalf("post-evaluation total limit retried in written order: extraScans=%d unindexedBigScans=%d queries=%+v",
			extraScans, unindexedBigScans, countingBase.queries)
	}
}

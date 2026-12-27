package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	mangleanalysis "codeberg.org/TauCeti/mangle-go/analysis"
	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"github.com/bigbizze/lintai/backend"
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/facts"
	"github.com/bigbizze/lintai/internal/testpack"
	"github.com/bigbizze/lintai/runtime"
)

type virtualRunCapture struct {
	result   Result
	err      error
	timing   *TimingReport
	events   []virtualAttemptEvent
	unitsRan map[string]int
	released map[string]int
}

func makeTSVirtualProducer(
	t *testing.T,
	derivedEdge bool,
	edges [][2]string,
	nodes []string,
	denoms map[string]int64,
	customCallsRule string,
) *customCatalogProducer {
	t.Helper()
	var decls, prelude string
	rows := make(map[string][][]facts.Value)
	anchors := customAnchors(nodes...)
	for _, n := range nodes {
		rows["ts.fn"] = append(rows["ts.fn"], []facts.Value{
			facts.String(n),
			facts.String("src/" + n + ".ts"),
			facts.String(n),
		})
	}
	if len(nodes) > 0 {
		rows["ts.anchor"] = [][]facts.Value{{facts.String(nodes[0])}}
	}
	for id, val := range denoms {
		rows["ts.denom"] = append(rows["ts.denom"], []facts.Value{
			facts.String(id),
			facts.Number(val),
		})
	}
	if derivedEdge {
		decls = `
			Decl fn(Id, File, Name) descr [extensional(), arg_role(Id, "entity"), arg_report_support(Id, "required")].
			Decl anchor(Id) descr [extensional(), arg_role(Id, "entity"), arg_report_support(Id, "required")].
			Decl site_owner(Site, Owner) descr [extensional(), arg_role(Owner, "entity"), arg_report_support(Owner, "required")].
			Decl call_edge(Site, Callee) descr [extensional(), arg_role(Callee, "entity"), arg_report_support(Callee, "optional")].
			Decl denom(Id, Val) descr [extensional(), arg_role(Id, "entity"), arg_report_support(Id, "optional"), arg_representation(Val, "integer")].
		`
		callsClause := "calls(Owner, Callee) :- site_owner(Site, Owner), call_edge(Site, Callee)."
		if customCallsRule != "" {
			callsClause = customCallsRule
		}
		prelude = `
			Decl calls(Owner, Callee).
			` + callsClause + `
			Decl calls_reach(Owner, Callee).
			calls_reach(A, B) :- calls(A, B).
			calls_reach(A, C) :- calls(A, B), calls_reach(B, C).
		`
		for i, e := range edges {
			site := fmt.Sprintf("s%d", i)
			rows["ts.site_owner"] = append(rows["ts.site_owner"], []facts.Value{
				facts.String(site),
				facts.String(e[0]),
			})
			rows["ts.call_edge"] = append(rows["ts.call_edge"], []facts.Value{
				facts.String(site),
				facts.String(e[1]),
			})
		}
	} else {
		decls = `
			Decl fn(Id, File, Name) descr [extensional(), arg_role(Id, "entity"), arg_report_support(Id, "required")].
			Decl anchor(Id) descr [extensional(), arg_role(Id, "entity"), arg_report_support(Id, "required")].
			Decl calls(Owner, Callee) descr [extensional(), arg_role(Owner, "entity"), arg_report_support(Owner, "required"), arg_role(Callee, "entity"), arg_report_support(Callee, "optional")].
			Decl denom(Id, Val) descr [extensional(), arg_role(Id, "entity"), arg_report_support(Id, "optional"), arg_representation(Val, "integer")].
		`
		prelude = `
			Decl calls_reach(Owner, Callee).
			calls_reach(A, B) :- calls(A, B).
			calls_reach(A, C) :- calls(A, B), calls_reach(B, C).
		`
		for _, e := range edges {
			rows["ts.calls"] = append(rows["ts.calls"], []facts.Value{
				facts.String(e[0]),
				facts.String(e[1]),
			})
		}
	}
	return newCustomCatalogProducer(t, "ts", decls, prelude, rows, anchors)
}

func makeTSRuleSource(id, factsJS, program, report, expectNonEmpty, msgJS string) string {
	var b strings.Builder
	b.WriteString(`import { dl, rule } from "@lintai/sdk";` + "\n")
	b.WriteString(fmt.Sprintf(`export default rule(%q).version(1)`, id))
	if factsJS != "" {
		b.WriteString("\n\t.facts(() => (" + factsJS + "))")
	}
	b.WriteString("\n\t.program(dl`" + program + "`)")
	if report != "" {
		b.WriteString(fmt.Sprintf("\n\t.report(%q)", report))
	}
	if expectNonEmpty != "" {
		b.WriteString(fmt.Sprintf("\n\t.expectNonEmpty(%q)", expectNonEmpty))
	}
	if msgJS != "" {
		b.WriteString("\n\t.message(" + msgJS + ")")
	} else {
		b.WriteString(`\n\t.message(() => "hit")`)
	}
	b.WriteString(";\n")
	return b.String()
}

func runCapturedCheck(t *testing.T, ctx context.Context, cfg Config, enableVirtual bool, producer backend.Producer, setupHooks func(*testHooks)) virtualRunCapture {
	t.Helper()
	session := openTestSession(t, cfg, producer)
	return runCapturedCheckOnSession(ctx, session, enableVirtual, setupHooks)
}

func runCapturedCheckOnSession(ctx context.Context, session *Session, enableVirtual bool, setupHooks func(*testHooks)) virtualRunCapture {
	var mu sync.Mutex
	out := virtualRunCapture{
		unitsRan: make(map[string]int),
		released: make(map[string]int),
	}
	session.hooks = testHooks{
		enableVirtualReachability: enableVirtual,
		beforeSharedEvaluation: func(id string) error {
			mu.Lock()
			out.unitsRan[id]++
			mu.Unlock()
			return nil
		},
		onUnitStoreReleased: func(id string) {
			mu.Lock()
			out.released[id]++
			mu.Unlock()
		},
		onVirtualAttempt: func(ev virtualAttemptEvent) {
			mu.Lock()
			out.events = append(out.events, ev)
			mu.Unlock()
		},
	}
	if setupHooks != nil {
		setupHooks(&session.hooks)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	out.result, out.err = session.Check(WithTimingSink(ctx, func(r TimingReport) {
		copied := r
		out.timing = &copied
	}))
	return out
}

func eventsForRule(events []virtualAttemptEvent, ruleID string) []virtualAttemptEvent {
	var out []virtualAttemptEvent
	for _, ev := range events {
		if ev.ruleID == ruleID {
			out = append(out, ev)
		}
	}
	return out
}

func zeroTimingDurations(r TimingReport) TimingReport {
	zero := int64(0)
	r.TotalUS = 0
	if r.PrepareUS != nil {
		r.PrepareUS = &zero
	}
	if r.CollectUS != nil {
		r.CollectUS = &zero
	}
	if r.DispatchUS != nil {
		r.DispatchUS = &zero
	}
	rules := slices.Clone(r.Rules)
	for i := range rules {
		if rules[i].ElapsedUS != nil {
			rules[i].ElapsedUS = &zero
		}
		if rules[i].EvaluationUS != nil {
			rules[i].EvaluationUS = &zero
		}
		if rules[i].FallbackUS != nil {
			rules[i].FallbackUS = &zero
		}
		strata := slices.Clone(rules[i].Strata)
		for j := range strata {
			if strata[j].ElapsedUS != nil {
				strata[j].ElapsedUS = &zero
			}
		}
		rules[i].Strata = strata
	}
	r.Rules = rules
	shared := slices.Clone(r.Shared)
	for i := range shared {
		if shared[i].ElapsedUS != nil {
			shared[i].ElapsedUS = &zero
		}
	}
	r.Shared = shared
	return r
}

func TestVirtualRuntimeSemantics(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}

	denseNodes := []string{"d0", "d1", "d2", "d3", "d4", "d5"}
	var denseEdges [][2]string
	for i, a := range denseNodes {
		for j, b := range denseNodes {
			if i != j && (i < j || (i+j)%2 == 0) {
				denseEdges = append(denseEdges, [2]string{a, b})
			}
		}
	}

	cases := []struct {
		name            string
		derivedEdge     bool
		nodes           []string
		edges           [][2]string
		denoms          map[string]int64
		customCallsRule string
		factsJS         string
		program         string
		msgJS           string
		wantErrPhase    string
		wantMinFindings int
		wantVirtualRan  bool
	}{
		{
			name:        "cyclic_positive_and_negated_catalog_edge",
			derivedEdge: true,
			nodes:       []string{"a", "b", "c", "d", "loop", "isolated"},
			edges: [][2]string{
				{"a", "b"}, {"b", "c"}, {"c", "a"}, {"c", "d"}, {"loop", "loop"},
			},
			factsJS: `{ root: [["ts:a"], ["ts:loop"]], sink: [["ts:d"]] }`,
			program: `
				Decl root(A) descr [extensional()].
				Decl sink(B) descr [extensional()].
				Decl violation(A, Kind, B).
				violation(A, "fwd", B) :- root(A), ts.calls_reach(A, B).
				violation(A, "rev", B) :- ts.calls_reach(A, B), sink(B).
				violation(A, "cyc", B) :- root(A), ts.calls_reach(A, B), ts.calls_reach(B, A).
				violation(A, "neg", B) :- root(A), ts.fn(B, _, _), !ts.calls_reach(A, B).
			`,
			msgJS:           `(row) => row.Kind + ":" + row.A + "->" + row.B`,
			wantMinFindings: 10,
			wantVirtualRan:  true,
		},
		{
			name:        "disconnected_base_predicate_edge",
			derivedEdge: false,
			nodes:       []string{"c1a", "c1b", "c2a", "c2b", "alone"},
			edges: [][2]string{
				{"c1a", "c1b"}, {"c2a", "c2b"},
			},
			factsJS: `{ root: [["ts:c1a"], ["ts:alone"]], sink: [["ts:c2b"]] }`,
			program: `
				Decl root(A) descr [extensional()].
				Decl sink(B) descr [extensional()].
				Decl violation(A, Kind, B).
				violation(A, "fwd", B) :- root(A), ts.calls_reach(A, B).
				violation(A, "rev", B) :- ts.calls_reach(A, B), sink(B).
				violation(A, "neg", B) :- root(A), ts.fn(B, _, _), !ts.calls_reach(A, B).
			`,
			msgJS:           `(row) => row.Kind + ":" + row.A + "->" + row.B`,
			wantMinFindings: 10,
			wantVirtualRan:  true,
		},
		{
			name:        "dense_graph_positive_and_negated",
			derivedEdge: true,
			nodes:       denseNodes,
			edges:       denseEdges,
			factsJS:     `{ root: [["ts:d0"], ["ts:d3"]] }`,
			program: `
				Decl root(A) descr [extensional()].
				Decl violation(A, Kind, B).
				violation(A, "pos", B) :- root(A), ts.calls_reach(A, B).
				violation(A, "neg", B) :- root(A), ts.fn(B, _, _), !ts.calls_reach(A, B).
			`,
			msgJS:           `(row) => row.Kind + ":" + row.A + "->" + row.B`,
			wantMinFindings: 12,
			wantVirtualRan:  true,
		},
		{
			name:        "guarded_division_before_lookup_passes",
			derivedEdge: true,
			nodes:       []string{"a", "b", "zero_root"},
			edges:       [][2]string{{"a", "b"}},
			denoms:      map[string]int64{"a": 2, "zero_root": 0},
			factsJS:     `{ root: [["ts:a"], ["ts:zero_root"]] }`,
			program: `
				Decl root(A) descr [extensional()].
				Decl violation(A, B, Q).
				violation(A, B, Q) :- root(A), ts.denom(A, D), D != 0, Q = fn:div(10, D), ts.calls_reach(A, B).
			`,
			msgJS:           `(row) => row.A + "->" + row.B + ":" + row.Q`,
			wantMinFindings: 1,
			wantVirtualRan:  true,
		},
		{
			name:        "unguarded_division_before_lookup_fails",
			derivedEdge: true,
			nodes:       []string{"a", "b", "zero_no_edge"},
			edges:       [][2]string{{"a", "b"}},
			denoms:      map[string]int64{"a": 2, "zero_no_edge": 0},
			factsJS:     `{ root: [["ts:zero_no_edge"]] }`,
			program: `
				Decl root(A) descr [extensional()].
				Decl violation(A, B, Q).
				violation(A, B, Q) :- root(A), ts.denom(A, D), Q = fn:div(10, D), ts.calls_reach(A, B).
			`,
			msgJS:          `(row) => row.A + "->" + row.B + ":" + row.Q`,
			wantErrPhase:   "evaluation",
			wantVirtualRan: true,
		},
		{
			name:        "guarded_division_after_lookup_passes",
			derivedEdge: true,
			nodes:       []string{"a", "b", "c"},
			edges:       [][2]string{{"a", "b"}, {"b", "c"}},
			denoms:      map[string]int64{"b": 5, "c": 0},
			factsJS:     `{ root: [["ts:a"]] }`,
			program: `
				Decl root(A) descr [extensional()].
				Decl violation(A, B, Q).
				violation(A, B, Q) :- root(A), ts.calls_reach(A, B), ts.denom(B, D), D != 0, Q = fn:div(10, D).
			`,
			msgJS:           `(row) => row.A + "->" + row.B + ":" + row.Q`,
			wantMinFindings: 1,
			wantVirtualRan:  true,
		},
		{
			name:        "unguarded_division_after_lookup_fails",
			derivedEdge: true,
			nodes:       []string{"a", "b", "c"},
			edges:       [][2]string{{"a", "b"}, {"b", "c"}},
			denoms:      map[string]int64{"b": 5, "c": 0},
			factsJS:     `{ root: [["ts:a"]] }`,
			program: `
				Decl root(A) descr [extensional()].
				Decl violation(A, B, Q).
				violation(A, B, Q) :- root(A), ts.calls_reach(A, B), ts.denom(B, D), Q = fn:div(10, D).
			`,
			msgJS:          `(row) => row.A + "->" + row.B + ":" + row.Q`,
			wantErrPhase:   "evaluation",
			wantVirtualRan: true,
		},
		{
			name:            "failing_edge_expression",
			derivedEdge:     true,
			nodes:           []string{"a", "b"},
			edges:           [][2]string{{"a", "b"}},
			denoms:          map[string]int64{"a": 0},
			customCallsRule: `calls(Owner, Callee) :- site_owner(Site, Owner), call_edge(Site, Callee), denom(Owner, D), _ = fn:div(1, D).`,
			factsJS:         `{ root: [["ts:a"]] }`,
			program: `
				Decl root(A) descr [extensional()].
				Decl violation(A, B).
				violation(A, B) :- root(A), ts.calls_reach(A, B).
			`,
			msgJS:          `(row) => row.A + "->" + row.B`,
			wantErrPhase:   "evaluation",
			wantVirtualRan: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workspace := t.TempDir()
			writeTestFile(t, workspace, "lintai-rules/r.ts", makeTSRuleSource("sem."+tc.name, tc.factsJS, tc.program, "violation", "", tc.msgJS))
			root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
			prod := makeTSVirtualProducer(t, tc.derivedEdge, tc.edges, tc.nodes, tc.denoms, tc.customCallsRule)
			cfg := Config{WorkspaceRoot: root, RuleWorkers: 1}

			ctrl := runCapturedCheck(t, context.Background(), cfg, false, prod, nil)
			virt := runCapturedCheck(t, context.Background(), cfg, true, prod, nil)

			if ctrl.err != nil || virt.err != nil {
				t.Fatalf("unexpected top-level errors: ctrl=%v virt=%v", ctrl.err, virt.err)
			}
			if !reflect.DeepEqual(virt.result.Diagnostics, ctrl.result.Diagnostics) {
				t.Fatalf("diagnostics mismatch:\nvirt: %+v\nctrl: %+v", virt.result.Diagnostics, ctrl.result.Diagnostics)
			}
			if tc.wantErrPhase != "" {
				if len(virt.result.Diagnostics) != 1 || virt.result.Diagnostics[0].Phase != tc.wantErrPhase {
					t.Fatalf("diagnostics = %+v, want single %q error", virt.result.Diagnostics, tc.wantErrPhase)
				}
			} else if len(virt.result.Diagnostics) < tc.wantMinFindings {
				t.Fatalf("got %d findings, want >= %d", len(virt.result.Diagnostics), tc.wantMinFindings)
			}
			if tc.wantVirtualRan {
				if virt.unitsRan["virtual:ts.calls_reach/2"] != 1 {
					t.Fatalf("expected virtual unit to run once, got %+v", virt.unitsRan)
				}
				if virt.unitsRan["ts.calls_reach/2"] != 0 {
					t.Fatalf("ordinary closure unit should not run, got %+v", virt.unitsRan)
				}
				for _, ev := range virt.events {
					if ev.counters.Unbound != 0 {
						t.Fatalf("expected zero unbound lookups, got %+v", ev)
					}
				}
			} else if virt.unitsRan["ts.calls_reach/2"] != 0 {
				t.Fatalf("ordinary closure unit should not run when edge fails, got %+v", virt.unitsRan)
			}
		})
	}
}

func TestVirtualRuntimeSwitchExplainAndPlanCache(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeTestFile(t, workspace, "lintai-rules/r.ts", makeTSRuleSource("switch.rule",
		`{ root: [["ts:a"]] }`,
		`
			Decl root(A) descr [extensional()].
			Decl violation(A, B).
			violation(A, B) :- root(A), ts.calls_reach(A, B).
		`,
		"violation", "", `(row) => row.A + "->" + row.B`,
	))
	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
	prod := makeTSVirtualProducer(t, true, [][2]string{{"a", "b"}, {"b", "c"}}, []string{"a", "b", "c"}, nil, "")

	t.Run("explain_stays_on_ordinary_path", func(t *testing.T) {
		cfg := Config{WorkspaceRoot: root, RuleWorkers: 1, Explain: true}
		ctrl := runCapturedCheck(t, context.Background(), cfg, false, prod, nil)
		virt := runCapturedCheck(t, context.Background(), cfg, true, prod, nil)
		if ctrl.err != nil || virt.err != nil {
			t.Fatalf("errors: ctrl=%v virt=%v", ctrl.err, virt.err)
		}
		if !reflect.DeepEqual(virt.result, ctrl.result) {
			t.Fatalf("explain result differs:\nvirt: %+v\nctrl: %+v", virt.result, ctrl.result)
		}
		if len(virt.result.Diagnostics) != 2 || len(virt.result.Diagnostics[0].Explanation) == 0 {
			t.Fatalf("expected populated explanations, got %+v", virt.result.Diagnostics)
		}
		if virt.unitsRan["virtual:ts.calls_reach/2"] != 0 || virt.unitsRan["ts.calls_reach/2"] != 1 {
			t.Fatalf("explain must stay on ordinary path, unitsRan=%+v", virt.unitsRan)
		}
		if len(virt.events) != 0 {
			t.Fatalf("explain must emit no virtual events, got %+v", virt.events)
		}
		ctrlJSON, _ := json.Marshal(zeroTimingDurations(*ctrl.timing))
		virtJSON, _ := json.Marshal(zeroTimingDurations(*virt.timing))
		if string(ctrlJSON) != string(virtJSON) {
			t.Fatalf("timing JSON mismatch:\nvirt: %s\nctrl: %s", virtJSON, ctrlJSON)
		}
	})

	t.Run("cached_plan_never_crosses_switch_setting", func(t *testing.T) {
		session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1}, prod)

		r1 := runCapturedCheckOnSession(context.Background(), session, false, nil)
		if r1.err != nil {
			t.Fatal(r1.err)
		}
		if r1.unitsRan["ts.calls_reach/2"] != 1 || r1.unitsRan["virtual:ts.calls_reach/2"] != 0 || len(r1.events) != 0 {
			t.Fatalf("off run used virtual path: units=%+v events=%+v", r1.unitsRan, r1.events)
		}

		r2 := runCapturedCheckOnSession(context.Background(), session, true, nil)
		if r2.err != nil {
			t.Fatal(r2.err)
		}
		if r2.unitsRan["virtual:ts.calls_reach/2"] != 1 || r2.unitsRan["ts.calls_reach/2"] != 0 || len(r2.events) != 1 {
			t.Fatalf("on run reused cached ordinary plan: units=%+v events=%+v", r2.unitsRan, r2.events)
		}
		if !reflect.DeepEqual(r2.result.Diagnostics, r1.result.Diagnostics) {
			t.Fatalf("diagnostics mismatch across toggle")
		}

		r3 := runCapturedCheckOnSession(context.Background(), session, false, nil)
		if r3.err != nil {
			t.Fatal(r3.err)
		}
		if r3.unitsRan["ts.calls_reach/2"] != 1 || r3.unitsRan["virtual:ts.calls_reach/2"] != 0 || len(r3.events) != 0 {
			t.Fatalf("off run reused cached virtual plan: units=%+v events=%+v", r3.unitsRan, r3.events)
		}
		j1, _ := json.Marshal(zeroTimingDurations(*r1.timing))
		j3, _ := json.Marshal(zeroTimingDurations(*r3.timing))
		if string(j1) != string(j3) {
			t.Fatalf("timing JSON changed after toggling off:\nr1: %s\nr3: %s", j1, j3)
		}
	})

	t.Run("logical_info_unchanged_and_physical_removes_virtual_stratum", func(t *testing.T) {
		cat, err := bindProducers([]backend.Producer{prod})
		if err != nil {
			t.Fatal(err)
		}
		out := runtime.ProgramOutput{
			Text: `
				Decl root(A) descr [extensional()].
				Decl violation(A, B).
				violation(A, B) :- root(A), ts.calls_reach(A, B).
			`,
			Facts: map[string][][]any{"root": {{"a"}}},
		}
		plan, perr := prepareProgramWithVirtual(cat.sources, cat.schemaDecls, cat.graph, cat.namespaces, out, []string{"violation"}, nil, nil, nil, true)
		if perr != nil {
			t.Fatalf("prepareProgramWithVirtual failed: %v", perr)
		}
		reachSym := ast.PredicateSym{Symbol: "ts.calls_reach", Arity: 2}
		if _, ok := plan.info.IdbPredicates[reachSym]; !ok {
			t.Fatalf("logical info lost ts.calls_reach IDB")
		}
		if plan.private == nil {
			t.Fatalf("expected private plan")
		}
		if _, ok := plan.private.info.IdbPredicates[reachSym]; ok {
			t.Fatalf("physical IDB must not contain virtual ts.calls_reach")
		}
		if _, ok := plan.private.info.EdbPredicates[reachSym]; !ok {
			t.Fatalf("physical EDB must contain virtual ts.calls_reach")
		}
		for _, cl := range plan.private.info.Rules {
			if cl.Head.Predicate == reachSym {
				t.Fatalf("physical rules must not derive ts.calls_reach")
			}
		}
		if _, ok := plan.private.virtualPredicates[reachSym]; !ok {
			t.Fatalf("expected ts.calls_reach in virtualPredicates")
		}
	})
}

func TestVirtualRuntimeOwnership(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	nodes := []string{"a", "b", "c", "d"}
	edges := [][2]string{{"a", "b"}, {"b", "c"}, {"c", "d"}}

	t.Run("no_traversal_for_unused_or_expect_only_with_timing", func(t *testing.T) {
		workspace := t.TempDir()
		writeTestFile(t, workspace, "lintai-rules/unused.ts", makeTSRuleSource("own.unused",
			``,
			`Decl violation(A). violation(A) :- ts.fn(A, _, "a").`,
			"violation", "", `(row) => row.A`,
		))
		writeTestFile(t, workspace, "lintai-rules/expect.ts", makeTSRuleSource("own.expect",
			``,
			`Decl violation(A). violation(A) :- ts.fn(A, _, "b").`,
			"violation", "ts.calls_reach", `(row) => row.A`,
		))
		writeTestFile(t, workspace, "lintai-rules/empty_root.ts", makeTSRuleSource("own.empty_root",
			`{ root: [] }`,
			`
				Decl root(A) descr [extensional()].
				Decl violation(A, B).
				violation(A, B) :- root(A), ts.calls_reach(A, B).
			`,
			"violation", "", `(row) => row.A + "->" + row.B`,
		))
		root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

		for _, tc := range []struct {
			name  string
			edges [][2]string
		}{
			{name: "nonempty_edges", edges: edges},
			{name: "empty_edges", edges: nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				prod := makeTSVirtualProducer(t, true, tc.edges, nodes, nil, "")
				cfg := Config{WorkspaceRoot: root, RuleWorkers: 1}
				ctrl := runCapturedCheck(t, context.Background(), cfg, false, prod, nil)
				virt := runCapturedCheck(t, context.Background(), cfg, true, prod, nil)
				if ctrl.err != nil || virt.err != nil {
					t.Fatalf("errors: ctrl=%v virt=%v", ctrl.err, virt.err)
				}
				if !reflect.DeepEqual(virt.result.Diagnostics, ctrl.result.Diagnostics) {
					t.Fatalf("diagnostics mismatch:\nvirt: %+v\nctrl: %+v", virt.result.Diagnostics, ctrl.result.Diagnostics)
				}
				if virt.unitsRan["ts.calls_reach/2"] != 0 {
					t.Fatalf("ordinary closure should not run: %+v", virt.unitsRan)
				}
				if virt.unitsRan["virtual:ts.calls_reach/2"] != 1 {
					t.Fatalf("virtual closure should run once: %+v", virt.unitsRan)
				}
				for _, ev := range virt.events {
					if ev.counters != (virtualGraphCounters{}) || ev.memoPairs != 0 {
						t.Fatalf("expected zero lookups/traversals for %s, got %+v", ev.ruleID, ev)
					}
				}
			})
		}

		// When only the unused rule exists, the virtual graph unit must not run at all.
		unusedWS := t.TempDir()
		writeTestFile(t, unusedWS, "lintai-rules/unused.ts", makeTSRuleSource("own.unused_only",
			``,
			`Decl violation(A). violation(A) :- ts.fn(A, _, "a").`,
			"violation", "", `(row) => row.A`,
		))
		unusedRoot := testpack.Build(t, repoRoot, unusedWS, "lintai-rules/*.ts")
		prod := makeTSVirtualProducer(t, true, edges, nodes, nil, "")
		virt := runCapturedCheck(t, context.Background(), Config{WorkspaceRoot: unusedRoot, RuleWorkers: 1}, true, prod, nil)
		if virt.err != nil {
			t.Fatal(virt.err)
		}
		if len(virt.unitsRan) != 0 || len(virt.events) != 0 {
			t.Fatalf("unused closure scheduled units=%+v events=%+v", virt.unitsRan, virt.events)
		}
	})

	t.Run("graph_survives_edge_store_release", func(t *testing.T) {
		workspace := t.TempDir()
		writeTestFile(t, workspace, "lintai-rules/virt.ts", makeTSRuleSource("own.survive",
			`{ root: [["ts:a"]] }`,
			`
				Decl root(A) descr [extensional()].
				Decl violation(A, B).
				violation(A, B) :- root(A), ts.calls_reach(A, B).
			`,
			"violation", "", `(row) => row.A + "->" + row.B`,
		))
		root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
		prod := makeTSVirtualProducer(t, true, edges, nodes, nil, "")
		cfg := Config{WorkspaceRoot: root, RuleWorkers: 1}

		ctrl := runCapturedCheck(t, context.Background(), cfg, false, prod, nil)

		var edgeReleased atomic.Bool
		var edgeReleasedBeforeEval atomic.Bool
		virt := runCapturedCheck(t, context.Background(), cfg, true, prod, func(h *testHooks) {
			origRelease := h.onUnitStoreReleased
			h.onUnitStoreReleased = func(id string) {
				origRelease(id)
				if id == "ts.calls/2" {
					edgeReleased.Store(true)
				}
			}
			h.beforeEvaluation = func() {
				if edgeReleased.Load() {
					edgeReleasedBeforeEval.Store(true)
				}
			}
		})
		if virt.err != nil {
			t.Fatal(virt.err)
		}
		if !edgeReleasedBeforeEval.Load() {
			t.Fatalf("expected ts.calls/2 store to be released before consumer evaluation")
		}
		if !reflect.DeepEqual(virt.result.Diagnostics, ctrl.result.Diagnostics) {
			t.Fatalf("diagnostics mismatch:\nvirt: %+v\nctrl: %+v", virt.result.Diagnostics, ctrl.result.Diagnostics)
		}
		if virt.released["ts.calls/2"] != 1 || virt.released["virtual:ts.calls_reach/2"] != 1 {
			t.Fatalf("unexpected release counts: %+v", virt.released)
		}
	})

	t.Run("siblings_added_and_removed_across_refreshes", func(t *testing.T) {
		workspace := t.TempDir()
		prod := makeTSVirtualProducer(t, true, edges, nodes, nil, "")

		ordRule := makeTSRuleSource("sib.ord", ``, `
			Decl violation(Anchor, A, B).
			violation(Anchor, A, B) :- ts.anchor(Anchor), ts.calls_reach(A, B).
		`, "violation", "", `(row) => "ord:" + row.A + "->" + row.B`)
		virtRule := makeTSRuleSource("sib.virt", `{ root: [["ts:a"]] }`, `
			Decl root(A) descr [extensional()].
			Decl violation(A, B).
			violation(A, B) :- root(A), ts.calls_reach(A, B).
		`, "violation", "", `(row) => "virt:" + row.A + "->" + row.B`)
		expectRule := makeTSRuleSource("sib.expect", ``, `
			Decl violation(A).
			violation(A) :- ts.fn(A, _, "d").
		`, "violation", "ts.calls_reach", `(row) => "exp:" + row.A`)

		buildRules := func(files map[string]string) string {
			rulesDir := filepath.Join(workspace, "lintai-rules")
			_ = os.RemoveAll(rulesDir)
			var names []string
			for name, src := range files {
				writeTestFile(t, workspace, filepath.Join("lintai-rules", name), src)
				names = append(names, filepath.Join("lintai-rules", name))
			}
			slices.Sort(names)
			return testpack.Build(t, repoRoot, workspace, names...)
		}

		steps := []struct {
			name      string
			files     map[string]string
			wantUnits map[string]int
		}{
			{
				name:      "all_three",
				files:     map[string]string{"ord.ts": ordRule, "virt.ts": virtRule, "exp.ts": expectRule},
				wantUnits: map[string]int{"ts.calls/2": 1, "ts.calls_reach/2": 1, "virtual:ts.calls_reach/2": 1},
			},
			{
				name:      "remove_ordinary",
				files:     map[string]string{"virt.ts": virtRule, "exp.ts": expectRule},
				wantUnits: map[string]int{"ts.calls/2": 1, "virtual:ts.calls_reach/2": 1},
			},
			{
				name:      "only_ordinary",
				files:     map[string]string{"ord.ts": ordRule},
				wantUnits: map[string]int{"ts.calls/2": 1, "ts.calls_reach/2": 1},
			},
			{
				name:      "ordinary_and_expect_only",
				files:     map[string]string{"ord.ts": ordRule, "exp.ts": expectRule},
				wantUnits: map[string]int{"ts.calls/2": 1, "ts.calls_reach/2": 1, "virtual:ts.calls_reach/2": 1},
			},
		}

		root := buildRules(steps[0].files)
		virtSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2}, prod)
		ctrlSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2}, prod)

		for i, step := range steps {
			if i > 0 {
				buildRules(step.files)
			}
			var mu sync.Mutex
			ran := make(map[string]int)
			released := make(map[string]int)
			virtSession.hooks = testHooks{
				enableVirtualReachability: true,
				beforeSharedEvaluation: func(id string) error {
					mu.Lock()
					ran[id]++
					mu.Unlock()
					return nil
				},
				onUnitStoreReleased: func(id string) {
					mu.Lock()
					released[id]++
					mu.Unlock()
				},
			}
			vRes, err := virtSession.RefreshAll(context.Background())
			if err != nil {
				t.Fatalf("step %s virtual RefreshAll: %v", step.name, err)
			}
			cRes, err := ctrlSession.RefreshAll(context.Background())
			if err != nil {
				t.Fatalf("step %s control RefreshAll: %v", step.name, err)
			}
			if !reflect.DeepEqual(vRes, cRes) {
				t.Fatalf("step %s FilesResult mismatch:\nvirt: %+v\nctrl: %+v", step.name, vRes, cRes)
			}
			if !reflect.DeepEqual(ran, step.wantUnits) {
				t.Fatalf("step %s units ran = %+v, want %+v", step.name, ran, step.wantUnits)
			}
			if !reflect.DeepEqual(released, step.wantUnits) {
				t.Fatalf("step %s released = %+v, want %+v", step.name, released, step.wantUnits)
			}
		}
	})

	t.Run("two_unbound_consumers_share_materialization_zero_graph_lookups", func(t *testing.T) {
		workspace := t.TempDir()
		writeTestFile(t, workspace, "lintai-rules/u1.ts", makeTSRuleSource("own.unbound1", ``, `
			Decl violation(Anchor, A, B).
			violation(Anchor, A, B) :- ts.anchor(Anchor), ts.calls_reach(A, B).
		`, "violation", "", `(row) => "u1:" + row.A + "->" + row.B`))
		writeTestFile(t, workspace, "lintai-rules/u2.ts", makeTSRuleSource("own.unbound2", ``, `
			Decl violation(Anchor, A, B).
			violation(Anchor, A, B) :- ts.calls_reach(A, B), ts.anchor(Anchor).
		`, "violation", "", `(row) => "u2:" + row.A + "->" + row.B`))
		root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
		prod := makeTSVirtualProducer(t, true, edges, nodes, nil, "")
		cfg := Config{WorkspaceRoot: root, RuleWorkers: 2}

		ctrl := runCapturedCheck(t, context.Background(), cfg, false, prod, nil)
		virt := runCapturedCheck(t, context.Background(), cfg, true, prod, nil)
		if ctrl.err != nil || virt.err != nil {
			t.Fatalf("errors: ctrl=%v virt=%v", ctrl.err, virt.err)
		}
		if !reflect.DeepEqual(virt.result.Diagnostics, ctrl.result.Diagnostics) {
			t.Fatalf("diagnostics mismatch")
		}
		if virt.unitsRan["ts.calls_reach/2"] != 1 || virt.unitsRan["virtual:ts.calls_reach/2"] != 0 {
			t.Fatalf("expected one shared materialization and zero graph units, got %+v", virt.unitsRan)
		}
		if len(virt.events) != 0 {
			t.Fatalf("expected zero graph lookups, got %+v", virt.events)
		}
	})

	t.Run("concurrent_consumers_with_retry_and_cancellation", func(t *testing.T) {
		// Build graph where "big" reaches 20 nodes and "small" reaches 2 nodes.
		bigNodes := []string{"big", "small", "s1", "s2"}
		bigEdges := [][2]string{{"small", "s1"}, {"s1", "s2"}}
		for i := range 20 {
			name := fmt.Sprintf("b%02d", i)
			bigNodes = append(bigNodes, name)
			bigEdges = append(bigEdges, [2]string{"big", name})
		}
		prod := makeTSVirtualProducer(t, false, bigEdges, bigNodes, nil, "")

		workspace := t.TempDir()
		writeTestFile(t, workspace, "lintai-rules/retry.ts", makeTSRuleSource("conc.retry",
			`{ seed: [["ts:big"], ["ts:small"]], target: [["ts:s1"], ["ts:s2"], ["ts:missing"]] }`,
			`
				Decl seed(A) descr [extensional()].
				Decl target(B) descr [extensional()].
				Decl violation(A, B).
				violation(A, B) :- target(B), ts.calls_reach(A, B), seed(A).
			`,
			"violation", "", `(row) => "retry:" + row.A + "->" + row.B`,
		))
		for i := range 3 {
			id := fmt.Sprintf("conc.worker%d", i)
			writeTestFile(t, workspace, fmt.Sprintf("lintai-rules/w%d.ts", i), makeTSRuleSource(id,
				`{ root: [["ts:small"]] }`,
				`
					Decl root(A) descr [extensional()].
					Decl violation(A, B).
					violation(A, B) :- root(A), ts.calls_reach(A, B).
				`,
				"violation", "", `(row) => row.A + "->" + row.B`,
			))
		}
		root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

		// Concurrent success with retry under -race.
		cfg := Config{WorkspaceRoot: root, RuleWorkers: 4, FactLimit: 10}
		virt := runCapturedCheck(t, context.Background(), cfg, true, prod, nil)
		if virt.err != nil {
			t.Fatal(virt.err)
		}
		if len(virt.result.Diagnostics) != 8 {
			t.Fatalf("expected 8 findings across 4 rules (2 each), got %d: %+v", len(virt.result.Diagnostics), virt.result.Diagnostics)
		}
		retryEvs := eventsForRule(virt.events, "conc.retry")
		if len(retryEvs) != 2 || !retryEvs[0].discarded || retryEvs[1].discarded {
			t.Fatalf("expected discarded attempt then succeeded retry for conc.retry, got %+v", retryEvs)
		}
		if virt.released["virtual:ts.calls_reach/2"] != 1 {
			t.Fatalf("expected virtual unit released once, got %+v", virt.released)
		}

		// Concurrent cancellation under -race.
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var once sync.Once
		cancelled := runCapturedCheck(t, ctx, cfg, true, prod, func(h *testHooks) {
			h.beforeEvaluation = func() {
				once.Do(cancel)
			}
		})
		if !errors.Is(cancelled.err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", cancelled.err)
		}
		if cancelled.released["virtual:ts.calls_reach/2"] != 1 {
			t.Fatalf("expected virtual unit released once on cancellation, got %+v", cancelled.released)
		}
	})
}

func TestVirtualRuntimeIndependence(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	nodes := []string{"a", "b", "c", "d", "e"}
	edges := [][2]string{{"a", "b"}, {"b", "c"}, {"c", "d"}, {"d", "b"}, {"e", "d"}}
	prod := makeTSVirtualProducer(t, true, edges, nodes, nil, "")

	targetRule := makeTSRuleSource("indep.target", `{ root: [["ts:a"]] }`, `
		Decl root(A) descr [extensional()].
		Decl violation(A, B).
		violation(A, B) :- root(A), ts.calls_reach(A, B).
	`, "violation", "", `(row) => row.A + "->" + row.B`)
	ordSibling := makeTSRuleSource("indep.ord", ``, `
		Decl violation(Anchor, A, B).
		violation(Anchor, A, B) :- ts.anchor(Anchor), ts.calls_reach(A, B).
	`, "violation", "", `(row) => row.A + "->" + row.B`)
	virtSibling := makeTSRuleSource("indep.virt2", `{ sink: [["ts:d"]] }`, `
		Decl sink(B) descr [extensional()].
		Decl violation(A, B).
		violation(A, B) :- ts.calls_reach(A, B), sink(B).
	`, "violation", "", `(row) => row.A + "->" + row.B`)
	expectSibling := makeTSRuleSource("indep.exp", ``, `
		Decl violation(A).
		violation(A) :- ts.fn(A, _, "e").
	`, "violation", "ts.calls_reach", `(row) => row.A`)

	soloWS := t.TempDir()
	writeTestFile(t, soloWS, "lintai-rules/target.ts", targetRule)
	soloRoot := testpack.Build(t, repoRoot, soloWS, "lintai-rules/*.ts")

	sibWS := t.TempDir()
	writeTestFile(t, sibWS, "lintai-rules/target.ts", targetRule)
	writeTestFile(t, sibWS, "lintai-rules/ord.ts", ordSibling)
	writeTestFile(t, sibWS, "lintai-rules/virt2.ts", virtSibling)
	writeTestFile(t, sibWS, "lintai-rules/exp.ts", expectSibling)
	sibRoot := testpack.Build(t, repoRoot, sibWS, "lintai-rules/*.ts")

	filterDiag := func(items []diagnostics.Diagnostic, id string) []diagnostics.Diagnostic {
		var out []diagnostics.Diagnostic
		for _, d := range items {
			if d.RuleID == id {
				d.Provenance.FactRevision = ""
				out = append(out, d)
			}
		}
		return out
	}

	var wantDiags []diagnostics.Diagnostic
	var wantEvents []virtualAttemptEvent

	configs := []struct {
		name       string
		root       string
		workers    int
		withTiming bool
	}{
		{name: "alone_1w_timing", root: soloRoot, workers: 1, withTiming: true},
		{name: "alone_1w_no_timing", root: soloRoot, workers: 1, withTiming: false},
		{name: "alone_4w_timing", root: soloRoot, workers: 4, withTiming: true},
		{name: "siblings_1w_timing", root: sibRoot, workers: 1, withTiming: true},
		{name: "siblings_4w_timing", root: sibRoot, workers: 4, withTiming: true},
	}

	for i, tc := range configs {
		session := openTestSession(t, Config{WorkspaceRoot: tc.root, RuleWorkers: tc.workers}, prod)
		var mu sync.Mutex
		var events []virtualAttemptEvent
		session.hooks.enableVirtualReachability = true
		session.hooks.onVirtualAttempt = func(ev virtualAttemptEvent) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}
		ctx := context.Background()
		if tc.withTiming {
			ctx = WithTimingSink(ctx, func(TimingReport) {})
		}
		res, err := session.Check(ctx)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		gotDiags := filterDiag(res.Diagnostics, "indep.target")
		gotEvents := eventsForRule(events, "indep.target")
		if len(gotDiags) != 3 || len(gotEvents) != 1 {
			t.Fatalf("%s: unexpected diags=%d events=%+v", tc.name, len(gotDiags), gotEvents)
		}
		if i == 0 {
			wantDiags = gotDiags
			wantEvents = gotEvents
			continue
		}
		if !reflect.DeepEqual(gotDiags, wantDiags) {
			t.Fatalf("%s: diagnostics differ from baseline:\ngot:  %+v\nwant: %+v", tc.name, gotDiags, wantDiags)
		}
		if !reflect.DeepEqual(gotEvents, wantEvents) {
			t.Fatalf("%s: counters differ from baseline:\ngot:  %+v\nwant: %+v", tc.name, gotEvents, wantEvents)
		}
	}
}

func TestVirtualRuntimeLimitsAndRetry(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("exact_boundaries_L_minus_1_L_and_L_plus_1", func(t *testing.T) {
		// Catalog unit ts.calls has C=5 edges: a->b, b->c, c->d, x->y, y->z.
		// Selective root "a" reaches 3 nodes: M=3, D=3 -> total C+D+M = 11.
		nodes := []string{"a", "b", "c", "d", "x", "y", "z"}
		edges := [][2]string{{"a", "b"}, {"b", "c"}, {"c", "d"}, {"x", "y"}, {"y", "z"}}
		prod := makeTSVirtualProducer(t, true, edges, nodes, nil, "")

		workspace := t.TempDir()
		writeTestFile(t, workspace, "lintai-rules/bound.ts", makeTSRuleSource("lim.bound",
			`{ root: [["ts:a"]] }`,
			`
				Decl root(A) descr [extensional()].
				Decl violation(A, B).
				violation(A, B) :- root(A), ts.calls_reach(A, B).
			`,
			"violation", "", `(row) => row.A + "->" + row.B`,
		))
		root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

		ctrlPass := runCapturedCheck(t, context.Background(), Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 100}, false, prod, nil)
		if ctrlPass.err != nil || len(ctrlPass.result.Diagnostics) != 3 {
			t.Fatalf("control failed: err=%v diags=%+v", ctrlPass.err, ctrlPass.result.Diagnostics)
		}

		for _, tc := range []struct {
			name     string
			limit    int
			wantPass bool
		}{
			{name: "L_minus_1", limit: 10, wantPass: false},
			{name: "L_exact", limit: 11, wantPass: true},
			{name: "L_plus_1", limit: 12, wantPass: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				virt := runCapturedCheck(t, context.Background(), Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: tc.limit}, true, prod, nil)
				if virt.err != nil {
					t.Fatal(virt.err)
				}
				if tc.wantPass {
					if !reflect.DeepEqual(virt.result.Diagnostics, ctrlPass.result.Diagnostics) {
						t.Fatalf("diagnostics mismatch at L=%d:\nvirt: %+v\nctrl: %+v", tc.limit, virt.result.Diagnostics, ctrlPass.result.Diagnostics)
					}
					if len(virt.events) != 1 || virt.events[0].discarded || virt.events[0].memoPairs != 3 {
						t.Fatalf("unexpected events at L=%d: %+v", tc.limit, virt.events)
					}
				} else {
					if len(virt.result.Diagnostics) != 1 || virt.result.Diagnostics[0].Phase != "evaluation" || !strings.Contains(virt.result.Diagnostics[0].Message, "fact size limit reached") {
						t.Fatalf("expected fact limit error at L=%d, got %+v", tc.limit, virt.result.Diagnostics)
					}
					if len(virt.events) != 1 || !virt.events[0].discarded {
						t.Fatalf("expected single discarded attempt at L=%d, got %+v", tc.limit, virt.events)
					}
					if virt.timing.Rules[0].FallbackUS != nil {
						t.Fatalf("unexpected fallback on unchanged order at L=%d", tc.limit)
					}
				}
			})
		}
	})

	t.Run("catalog_only_overflow_preflight_no_retry", func(t *testing.T) {
		decls := `
			Decl fn(Id, File, Name) descr [extensional(), arg_role(Id, "entity"), arg_report_support(Id, "required")].
			Decl site_owner(Site, Owner) descr [extensional()].
			Decl call_edge(Site, Callee) descr [extensional()].
			Decl tag_raw(Id, Tag) descr [extensional()].
		`
		prelude := `
			Decl calls(Owner, Callee).
			calls(O, C) :- site_owner(S, O), call_edge(S, C).
			Decl calls_reach(Owner, Callee).
			calls_reach(A, B) :- calls(A, B).
			calls_reach(A, C) :- calls(A, B), calls_reach(B, C).
			Decl tagged(Id, Tag).
			tagged(I, T) :- tag_raw(I, T).
		`
		rows := map[string][][]facts.Value{
			"ts.fn":         {{facts.String("a"), facts.String("a.ts"), facts.String("a")}, {facts.String("b"), facts.String("b.ts"), facts.String("b")}, {facts.String("c"), facts.String("c.ts"), facts.String("c")}},
			"ts.site_owner": {{facts.String("s1"), facts.String("a")}, {facts.String("s2"), facts.String("b")}, {facts.String("s3"), facts.String("c")}},
			"ts.call_edge":  {{facts.String("s1"), facts.String("b")}, {facts.String("s2"), facts.String("c")}, {facts.String("s3"), facts.String("a")}},
			"ts.tag_raw":    {{facts.String("a"), facts.String("t1")}, {facts.String("b"), facts.String("t2")}, {facts.String("c"), facts.String("t3")}},
		}
		twoUnitProd := newCustomCatalogProducer(t, "ts", decls, prelude, rows, customAnchors("a", "b", "c"))
		ws := t.TempDir()
		writeTestFile(t, ws, "lintai-rules/preflight.ts", makeTSRuleSource("lim.preflight",
			`{ seed: [["a"]], target: [["b"], ["c"]] }`,
			`
				Decl seed(A) descr [extensional()].
				Decl target(B) descr [extensional()].
				Decl violation(A, B, T).
				violation(A, B, T) :- target(B), ts.calls_reach(A, B), seed(A), ts.tagged(A, T).
			`,
			"violation", "", `(row) => row.A + "->" + row.B + ":" + row.T`,
		))
		root := testpack.Build(t, repoRoot, ws, "lintai-rules/*.ts")

		// ts.calls=3 <= 5, ts.tagged=3 <= 5, consumer C=6 > 5 -> preflight rejects with 0 traversals and no retry.
		virt := runCapturedCheck(t, context.Background(), Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 5}, true, twoUnitProd, nil)
		if virt.err != nil {
			t.Fatal(virt.err)
		}
		if len(virt.result.Diagnostics) != 1 || !strings.Contains(virt.result.Diagnostics[0].Message, "fact size limit reached 6 > 5") {
			t.Fatalf("expected preflight limit 6 > 5, got %+v", virt.result.Diagnostics)
		}
		if len(virt.events) != 0 {
			t.Fatalf("preflight rejection must perform zero attempts/traversals, got %+v", virt.events)
		}
		if virt.timing.Rules[0].FallbackUS != nil {
			t.Fatalf("preflight rejection must not retry, got fallback_us=%d", *virt.timing.Rules[0].FallbackUS)
		}
	})

	t.Run("oversized_single_lookup_stops_before_excess_pair", func(t *testing.T) {
		nodes := []string{"root"}
		var edges [][2]string
		for i := range 25 {
			dst := fmt.Sprintf("n%02d", i)
			nodes = append(nodes, dst)
			edges = append(edges, [2]string{"root", dst})
		}
		prod := makeTSVirtualProducer(t, false, edges, nodes, nil, "")
		workspace := t.TempDir()
		writeTestFile(t, workspace, "lintai-rules/single.ts", makeTSRuleSource("lim.single",
			`{ seed: [["ts:root"]] }`,
			`
				Decl seed(A) descr [extensional()].
				Decl violation(A, B).
				violation(A, B) :- seed(A), ts.calls_reach(A, B).
			`,
			"violation", "", `(row) => row.A + "->" + row.B`,
		))
		root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

		virt := runCapturedCheck(t, context.Background(), Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 5}, true, prod, nil)
		if virt.err != nil {
			t.Fatal(virt.err)
		}
		if len(virt.result.Diagnostics) != 1 || !strings.Contains(virt.result.Diagnostics[0].Message, "fact size limit reached") {
			t.Fatalf("expected fact limit error, got %+v", virt.result.Diagnostics)
		}
		if len(virt.events) != 1 || !virt.events[0].discarded {
			t.Fatalf("expected 1 discarded attempt, got %+v", virt.events)
		}
		if virt.events[0].memoPairs > 5 || virt.events[0].counters.MemoPairs > 5 {
			t.Fatalf("oversized lookup retained excess pairs beyond L=5: %+v", virt.events[0])
		}
		if virt.timing.Rules[0].FallbackUS != nil {
			t.Fatalf("unchanged order must not retry")
		}
	})

	t.Run("retry_succeeds_and_no_retry_partitions", func(t *testing.T) {
		// "big" reaches 25 nodes; "small" reaches 2 nodes ("s1", "s2").
		nodes := []string{"big", "small", "s1", "s2", "x0", "x1", "x2"}
		edges := [][2]string{{"small", "s1"}, {"s1", "s2"}, {"x0", "x1"}, {"x1", "x2"}}
		for i := range 25 {
			dst := fmt.Sprintf("b%02d", i)
			nodes = append(nodes, dst)
			edges = append(edges, [2]string{"big", dst})
		}
		// Derived edge catalog unit ts.calls has C = 29 rows.
		prodDerived := makeTSVirtualProducer(t, true, edges, nodes, nil, "")
		prodBase := makeTSVirtualProducer(t, false, edges, nodes, nil, "")

		retryRule := makeTSRuleSource("lim.retry",
			`{ seed: [["ts:big"], ["ts:small"]], target: [["ts:s1"], ["ts:s2"], ["ts:missing"]] }`,
			`
				Decl seed(A) descr [extensional()].
				Decl target(B) descr [extensional()].
				Decl violation(A, B).
				violation(A, B) :- target(B), ts.calls_reach(A, B), seed(A).
			`,
			"violation", "", `(row) => row.A + "->" + row.B`,
		)
		retryWS := t.TempDir()
		writeTestFile(t, retryWS, "lintai-rules/retry.ts", retryRule)
		retryRoot := testpack.Build(t, repoRoot, retryWS, "lintai-rules/*.ts")

		ctrl := runCapturedCheck(t, context.Background(), Config{WorkspaceRoot: retryRoot, RuleWorkers: 1, FactLimit: 1000}, false, prodBase, nil)
		if ctrl.err != nil || len(ctrl.result.Diagnostics) != 2 {
			t.Fatalf("control failed: err=%v diags=%+v", ctrl.err, ctrl.result.Diagnostics)
		}

		// 1. Retry succeeds after graph budget exhaustion.
		t.Run("retry_succeeds_graph_budget", func(t *testing.T) {
			virt := runCapturedCheck(t, context.Background(), Config{WorkspaceRoot: retryRoot, RuleWorkers: 1, FactLimit: 10}, true, prodBase, nil)
			if virt.err != nil {
				t.Fatal(virt.err)
			}
			if !reflect.DeepEqual(virt.result.Diagnostics, ctrl.result.Diagnostics) {
				t.Fatalf("diagnostics mismatch:\nvirt: %+v\nctrl: %+v", virt.result.Diagnostics, ctrl.result.Diagnostics)
			}
			if virt.timing.Rules[0].FallbackUS == nil {
				t.Fatalf("expected fallback_us for real retry")
			}
			if len(virt.events) != 2 || !virt.events[0].discarded || virt.events[1].discarded {
				t.Fatalf("expected [discarded, kept] events, got %+v", virt.events)
			}
			if virt.events[0].counters.Forward == 0 || virt.events[1].counters.Reverse == 0 {
				t.Fatalf("expected forward on attempt 1 and reverse on attempt 2, got %+v", virt.events)
			}
			if virt.unitsRan["ts.calls_reach/2"] != 0 {
				t.Fatalf("must never switch to ordinary closure")
			}
		})

		// 2. Retry succeeds after final excess with M > 0 (C + D + M > L only in CheckFinal).
		t.Run("retry_succeeds_final_excess_M_gt_0", func(t *testing.T) {
			// C = 29, L = 60.
			// Stratum 0 (reordered): hit charges M = 27 ("big"->25 + "small"->2) and derives 2 rows -> C+D+M = 58 <= 60.
			// Stratum 1 (depends on hit): pad derives 5 rows; Stratum 2: violation derives 2 rows -> D = 9, D+M = 36 <= 60.
			// CheckFinal sees 29+9+27 = 65 > 60 with M = 27 > 0, triggering one written-order retry (M = 3, total = 41 <= 60).
			finalWS := t.TempDir()
			writeTestFile(t, finalWS, "lintai-rules/final_retry.ts", makeTSRuleSource("lim.final_m_gt_0",
				`{ seed: [["ts:big"], ["ts:small"]], target: [["ts:s1"], ["ts:s2"], ["ts:missing"]], pad_src: [["p1"], ["p2"], ["p3"], ["p4"], ["p5"]] }`,
				`
					Decl seed(A) descr [extensional()].
					Decl target(B) descr [extensional()].
					Decl pad_src(X) descr [extensional()].
					Decl hit(A, B).
					hit(A, B) :- target(B), ts.calls_reach(A, B), seed(A).
					Decl pad(A, X).
					pad(A, X) :- hit(A, _), pad_src(X).
					Decl violation(A, B).
					violation(A, B) :- hit(A, B), pad(A, "p1").
				`,
				"violation", "", `(row) => row.A + "->" + row.B`,
			))
			finalRoot := testpack.Build(t, repoRoot, finalWS, "lintai-rules/*.ts")

			ctrlFinal := runCapturedCheck(t, context.Background(), Config{WorkspaceRoot: finalRoot, RuleWorkers: 1, FactLimit: 1000}, false, prodDerived, nil)
			virt := runCapturedCheck(t, context.Background(), Config{WorkspaceRoot: finalRoot, RuleWorkers: 1, FactLimit: 60}, true, prodDerived, nil)
			if virt.err != nil {
				t.Fatal(virt.err)
			}
			if !reflect.DeepEqual(virt.result.Diagnostics, ctrlFinal.result.Diagnostics) {
				t.Fatalf("diagnostics mismatch:\nvirt: %+v\nctrl: %+v", virt.result.Diagnostics, ctrlFinal.result.Diagnostics)
			}
			if virt.timing.Rules[0].FallbackUS == nil {
				t.Fatalf("expected fallback_us for final-excess M>0 retry")
			}
			if len(virt.events) != 2 || !virt.events[0].discarded || virt.events[0].memoPairs != 27 || virt.events[1].discarded || virt.events[1].memoPairs != 3 {
				t.Fatalf("expected attempt 1 (discarded, M=27) then attempt 2 (kept, M=3), got %+v", virt.events)
			}
		})

		// 3. No retry for final excess with M == 0 even when join order changed.
		t.Run("no_retry_final_excess_M_eq_0", func(t *testing.T) {
			// C = 29, L = 32. seed has only absent nodes ("none1", "none2") -> M = 0.
			// pad derives 5 rows -> C + D + M = 34 > 32 with M == 0 -> must NOT retry.
			m0WS := t.TempDir()
			writeTestFile(t, m0WS, "lintai-rules/m0.ts", makeTSRuleSource("lim.final_m_eq_0",
				`{ seed: [["ts:none1"], ["ts:none2"]], target: [["ts:s1"], ["ts:s2"], ["ts:missing"]], pad_src: [["p1"], ["p2"], ["p3"], ["p4"], ["p5"]] }`,
				`
					Decl seed(A) descr [extensional()].
					Decl target(B) descr [extensional()].
					Decl pad_src(X) descr [extensional()].
					Decl hit(A, B).
					hit(A, B) :- target(B), ts.calls_reach(A, B), seed(A).
					Decl pad(X).
					pad(X) :- pad_src(X).
					Decl violation(A, B).
					violation(A, B) :- hit(A, B), pad("p1").
				`,
				"violation", "", `(row) => row.A + "->" + row.B`,
			))
			m0Root := testpack.Build(t, repoRoot, m0WS, "lintai-rules/*.ts")

			virt := runCapturedCheck(t, context.Background(), Config{WorkspaceRoot: m0Root, RuleWorkers: 1, FactLimit: 32}, true, prodDerived, nil)
			if virt.err != nil {
				t.Fatal(virt.err)
			}
			if len(virt.result.Diagnostics) != 1 || !strings.Contains(virt.result.Diagnostics[0].Message, "fact size limit reached") {
				t.Fatalf("expected fact limit error, got %+v", virt.result.Diagnostics)
			}
			if virt.timing.Rules[0].FallbackUS != nil {
				t.Fatalf("final excess with M==0 must not retry, got fallback_us=%d", *virt.timing.Rules[0].FallbackUS)
			}
			if len(virt.events) != 1 || !virt.events[0].discarded || virt.events[0].memoPairs != 0 {
				t.Fatalf("expected single discarded attempt with M=0, got %+v", virt.events)
			}
		})

		// 4. No retry on cancellation even when join order changed.
		t.Run("no_retry_cancellation", func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			virt := runCapturedCheck(t, ctx, Config{WorkspaceRoot: retryRoot, RuleWorkers: 1, FactLimit: 10}, true, prodBase, func(h *testHooks) {
				h.beforeEvaluation = cancel
			})
			if !errors.Is(virt.err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", virt.err)
			}
			if virt.timing.Rules[0].FallbackUS != nil {
				t.Fatalf("cancellation must not retry, got fallback_us=%d", *virt.timing.Rules[0].FallbackUS)
			}
			if len(virt.events) != 1 || !virt.events[0].discarded {
				t.Fatalf("expected single discarded attempt on cancellation, got %+v", virt.events)
			}
		})

		// 5. Retry that also fails never switches from virtual to ordinary.
		t.Run("retry_also_fails_never_switches_to_ordinary", func(t *testing.T) {
			virt := runCapturedCheck(t, context.Background(), Config{WorkspaceRoot: retryRoot, RuleWorkers: 1, FactLimit: 1}, true, prodBase, nil)
			if virt.err != nil {
				t.Fatal(virt.err)
			}
			if len(virt.result.Diagnostics) != 1 || !strings.Contains(virt.result.Diagnostics[0].Message, "fact size limit reached") {
				t.Fatalf("expected fact limit error, got %+v", virt.result.Diagnostics)
			}
			if virt.timing.Rules[0].FallbackUS == nil {
				t.Fatalf("expected fallback_us when retry ran")
			}
			if len(virt.events) != 2 || !virt.events[0].discarded || !virt.events[1].discarded {
				t.Fatalf("expected two discarded virtual attempts, got %+v", virt.events)
			}
			if virt.unitsRan["ts.calls_reach/2"] != 0 {
				t.Fatalf("must never switch to ordinary closure after error")
			}
		})
	})

	t.Run("preflight_overflow_no_retry_and_panic_recovery", func(t *testing.T) {
		info := &mangleanalysis.ProgramInfo{
			Decls: map[ast.PredicateSym]*ast.Decl{},
		}
		store := factstore.NewMultiIndexedArrayInMemoryStore()
		if _, err := runEvaluation(info, nil, nil, store, 10, func() {
			panic(virtualAbortPanic{err: context.Canceled})
		}); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled from virtualAbortPanic, got %v", err)
		}
		if _, err := runEvaluation(info, nil, nil, store, 10, func() {
			panic(virtualAbortPanic{err: errors.New("fact size limit reached 11 > 10")})
		}); !isFactLimitError(err) {
			t.Fatalf("expected fact limit error from virtualAbortPanic, got %v", err)
		}
		if _, err := runEvaluation(info, nil, nil, store, 10, func() {
			panic("boom")
		}); err == nil || !strings.Contains(err.Error(), "evaluation failed: boom") {
			t.Fatalf("unexpected non-virtual panic error: %v", err)
		}

		// Preflight overflow: baseEstimate + FactLimit >= math.MaxInt rejects before evaluation.
		backing := factstore.NewMultiIndexedArrayInMemoryStore()
		var reads routedReadSet
		if _, err := reads.addOne(ast.PredicateSym{Symbol: "base", Arity: 1}, backing, map[ast.PredicateSym]int{{Symbol: "base", Arity: 1}: 10}); err != nil {
			t.Fatal(err)
		}
		res, err := evalStratifiedWithRetry(stratifiedEvalParams{
			info:      info,
			reads:     reads,
			factLimit: math.MaxInt - 5,
		})
		if err == nil || !strings.Contains(err.Error(), "fact size limit overflow") {
			t.Fatalf("expected preflight overflow error, got %v", err)
		}
		if res.fallbackDuration != nil {
			t.Fatalf("preflight overflow must not retry")
		}
	})
}

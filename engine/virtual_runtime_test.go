package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/bigbizze/lintai/backend/typescript"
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
	commonDecls := `
		Decl fn(Id, File, Name) descr [extensional(), arg_role(Id, "entity"), arg_report_support(Id, "required")].
		Decl anchor(Id) descr [extensional(), arg_role(Id, "entity"), arg_report_support(Id, "required")].
		Decl denom(Id, Val) descr [extensional(), arg_role(Id, "entity"), arg_report_support(Id, "optional"), arg_representation(Val, "integer")].
	`
	reachPrelude := `
		Decl calls_reach(Owner, Callee).
		calls_reach(A, B) :- calls(A, B).
		calls_reach(A, C) :- calls(A, B), calls_reach(B, C).
	`
	var decls, prelude string
	if derivedEdge {
		decls = commonDecls + `
			Decl site_owner(Site, Owner) descr [extensional(), arg_role(Owner, "entity"), arg_report_support(Owner, "required")].
			Decl call_edge(Site, Callee) descr [extensional(), arg_role(Callee, "entity"), arg_report_support(Callee, "optional")].
		`
		callsClause := "calls(Owner, Callee) :- site_owner(Site, Owner), call_edge(Site, Callee)."
		if customCallsRule != "" {
			callsClause = customCallsRule
		}
		prelude = "Decl calls(Owner, Callee).\n" + callsClause + "\n" + reachPrelude
		for i, e := range edges {
			site := fmt.Sprintf("s%d", i)
			rows["ts.site_owner"] = append(rows["ts.site_owner"], []facts.Value{facts.String(site), facts.String(e[0])})
			rows["ts.call_edge"] = append(rows["ts.call_edge"], []facts.Value{facts.String(site), facts.String(e[1])})
		}
	} else {
		decls = commonDecls + `
			Decl calls(Owner, Callee) descr [extensional(), arg_role(Owner, "entity"), arg_report_support(Owner, "required"), arg_role(Callee, "entity"), arg_report_support(Callee, "optional")].
		`
		prelude = reachPrelude
		for _, e := range edges {
			rows["ts.calls"] = append(rows["ts.calls"], []facts.Value{facts.String(e[0]), facts.String(e[1])})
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
		b.WriteString("\n\t.message(() => \"hit\")")
	}
	b.WriteString(";\n")
	return b.String()
}

func makeRootReachRule(id, rootID, msgPrefix string) string {
	factsJS := `{ root: [] }`
	if rootID != "" {
		factsJS = fmt.Sprintf(`{ root: [[%q]] }`, rootID)
	}
	msgJS := `(row) => row.A + "->" + row.B`
	if msgPrefix != "" {
		msgJS = fmt.Sprintf(`(row) => %q + row.A + "->" + row.B`, msgPrefix)
	}
	return makeTSRuleSource(id, factsJS, `
		Decl root(A) descr [extensional()].
		Decl violation(A, B).
		violation(A, B) :- root(A), ts.calls_reach(A, B).
	`, "violation", "", msgJS)
}

func makeRetryGraphData() ([]string, [][2]string) {
	nodes := []string{"big", "small", "s1", "s2", "x0", "x1", "x2"}
	edges := [][2]string{{"small", "s1"}, {"s1", "s2"}, {"x0", "x1"}, {"x1", "x2"}}
	for i := range 25 {
		dst := fmt.Sprintf("b%02d", i)
		nodes = append(nodes, dst)
		edges = append(edges, [2]string{"big", dst})
	}
	return nodes, edges
}

func makeTargetRetryRule(id, msgPrefix string) string {
	msgJS := `(row) => row.A + "->" + row.B`
	if msgPrefix != "" {
		msgJS = fmt.Sprintf(`(row) => %q + row.A + "->" + row.B`, msgPrefix)
	}
	return makeTSRuleSource(id,
		`{ seed: [["ts:big"], ["ts:small"]], target: [["ts:s1"], ["ts:s2"], ["ts:missing"]] }`,
		`
			Decl seed(A) descr [extensional()].
			Decl target(B) descr [extensional()].
			Decl violation(A, B).
			violation(A, B) :- target(B), ts.calls_reach(A, B), seed(A).
		`,
		"violation", "", msgJS,
	)
}

func buildTSRulePackIn(t *testing.T, workspace string, files map[string]string) string {
	t.Helper()
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.RemoveAll(filepath.Join(workspace, "lintai-rules"))
	var names []string
	for name, src := range files {
		rel := filepath.Join("lintai-rules", name)
		writeTestFile(t, workspace, rel, src)
		names = append(names, rel)
	}
	slices.Sort(names)
	return testpack.Build(t, repoRoot, workspace, names...)
}

func buildTSRulePack(t *testing.T, files map[string]string) string {
	t.Helper()
	return buildTSRulePackIn(t, t.TempDir(), files)
}

func newCaptureHooks(enableVirtual bool, out *virtualRunCapture, mu *sync.Mutex, setupHooks func(*testHooks)) testHooks {
	h := testHooks{
		disableVirtualReachability: !enableVirtual,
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
		setupHooks(&h)
	}
	return h
}

func runCapturedCheck(t *testing.T, ctx context.Context, cfg Config, enableVirtual bool, producer backend.Producer, setupHooks func(*testHooks)) virtualRunCapture {
	t.Helper()
	session := openTestSession(t, cfg, producer)
	var mu sync.Mutex
	out := virtualRunCapture{
		unitsRan: make(map[string]int),
		released: make(map[string]int),
	}
	session.hooks = newCaptureHooks(enableVirtual, &out, &mu, setupHooks)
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

func ruleTimingByID(t *testing.T, rep *TimingReport, ruleID string) RuleTiming {
	t.Helper()
	if rep == nil {
		t.Fatalf("missing timing report for %s", ruleID)
	}
	for _, r := range rep.Rules {
		if r.ID == ruleID {
			return r
		}
	}
	t.Fatalf("rule %s not found in timing report: %+v", ruleID, rep.Rules)
	return RuleTiming{}
}

func proofGraphByName(t *testing.T, rt RuleTiming, name string) GraphCountersTiming {
	t.Helper()
	for _, g := range rt.ProofGraphs {
		if g.Name == name {
			return g
		}
	}
	t.Fatalf("proof graph %s not found in %+v", name, rt.ProofGraphs)
	return GraphCountersTiming{}
}

func zeroTimingDurations(r *TimingReport) {
	zero := int64(0)
	r.TotalUS = 0
	for _, p := range []**int64{&r.PrepareUS, &r.CollectUS, &r.DispatchUS} {
		if *p != nil {
			*p = &zero
		}
	}
	for i := range r.Rules {
		for _, p := range []**int64{&r.Rules[i].ElapsedUS, &r.Rules[i].EvaluationUS, &r.Rules[i].ExplainUS, &r.Rules[i].FallbackUS} {
			if *p != nil {
				*p = &zero
			}
		}
		for j := range r.Rules[i].Strata {
			if r.Rules[i].Strata[j].ElapsedUS != nil {
				r.Rules[i].Strata[j].ElapsedUS = &zero
			}
		}
	}
	for i := range r.Shared {
		if r.Shared[i].ElapsedUS != nil {
			r.Shared[i].ElapsedUS = &zero
		}
		if r.Shared[i].BuildUS != nil {
			r.Shared[i].BuildUS = &zero
		}
	}
}

func TestVirtualRuntimeSemantics(t *testing.T) {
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
			edges:       [][2]string{{"a", "b"}, {"b", "c"}, {"c", "a"}, {"c", "d"}, {"loop", "loop"}},
			factsJS:     `{ root: [["ts:a"], ["ts:loop"]], sink: [["ts:d"]] }`,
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
			edges:       [][2]string{{"c1a", "c1b"}, {"c2a", "c2b"}},
			factsJS:     `{ root: [["ts:c1a"], ["ts:alone"]], sink: [["ts:c2b"]] }`,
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
			root := buildTSRulePack(t, map[string]string{
				"r.ts": makeTSRuleSource("sem."+tc.name, tc.factsJS, tc.program, "violation", "", tc.msgJS),
			})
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
				if virt.unitsRan["virtual:ts.calls_reach/2"] != 1 || virt.unitsRan["ts.calls_reach/2"] != 0 {
					t.Fatalf("unexpected units ran: %+v", virt.unitsRan)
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

func TestVirtualRuntimeSwitchExplainAndPlan(t *testing.T) {
	root := buildTSRulePack(t, map[string]string{
		"r.ts": makeRootReachRule("switch.rule", "ts:a", ""),
	})
	prod := makeTSVirtualProducer(t, true, [][2]string{{"a", "b"}, {"b", "c"}}, []string{"a", "b", "c"}, nil, "")

	t.Run("explain_uses_same_virtual_strategy_and_counters", func(t *testing.T) {
		noExplainCfg := Config{WorkspaceRoot: root, RuleWorkers: 1, Explain: false}
		explainCfg := Config{WorkspaceRoot: root, RuleWorkers: 1, Explain: true}
		ctrl := runCapturedCheck(t, context.Background(), explainCfg, false, prod, nil)
		virtNoExplain := runCapturedCheck(t, context.Background(), noExplainCfg, true, prod, nil)
		virtExplain := runCapturedCheck(t, context.Background(), explainCfg, true, prod, nil)
		if ctrl.err != nil || virtNoExplain.err != nil || virtExplain.err != nil {
			t.Fatalf("errors: ctrl=%v virtNoExplain=%v virtExplain=%v", ctrl.err, virtNoExplain.err, virtExplain.err)
		}
		virtCmp, ctrlCmp := virtExplain.result, ctrl.result
		virtCmp.Warnings, ctrlCmp.Warnings = nil, nil
		if !reflect.DeepEqual(virtCmp, ctrlCmp) {
			t.Fatalf("explain result differs:\nvirt: %+v\nctrl: %+v", virtExplain.result, ctrl.result)
		}
		if len(virtExplain.result.Warnings) != 0 {
			t.Fatalf("virtual explain run should suppress closure warning, got %v", virtExplain.result.Warnings)
		}
		strippedExplain := cloneDiagnostics(virtExplain.result.Diagnostics)
		for i := range strippedExplain {
			strippedExplain[i].Explanation = nil
		}
		if !reflect.DeepEqual(strippedExplain, virtNoExplain.result.Diagnostics) {
			t.Fatalf("diagnostics apart from explanation differed:\nexplain:    %+v\nno-explain: %+v", strippedExplain, virtNoExplain.result.Diagnostics)
		}
		if len(virtExplain.result.Diagnostics) != 2 || len(virtExplain.result.Diagnostics[0].Explanation) <= 1 {
			t.Fatalf("expected full proofs with premises, got %+v", virtExplain.result.Diagnostics)
		}
		if virtExplain.unitsRan["virtual:ts.calls_reach/2"] != 1 || virtExplain.unitsRan["ts.calls_reach/2"] != 0 {
			t.Fatalf("explain must use virtual path, unitsRan=%+v", virtExplain.unitsRan)
		}
		if !reflect.DeepEqual(virtExplain.events, virtNoExplain.events) {
			t.Fatalf("evaluation counters differed with explain:\nexplain:    %+v\nno-explain: %+v", virtExplain.events, virtNoExplain.events)
		}
		noExpRule := ruleTimingByID(t, virtNoExplain.timing, "switch.rule")
		if noExpRule.ExplainUS != nil || noExpRule.ProofGraphs != nil || noExpRule.PartialGraphProofs != nil {
			t.Fatalf("non-explain timing must omit proof fields: %+v", noExpRule)
		}
		expRule := ruleTimingByID(t, virtExplain.timing, "switch.rule")
		if expRule.ExplainUS == nil || expRule.PartialGraphProofs == nil || *expRule.PartialGraphProofs != 0 || len(expRule.ProofGraphs) != 1 || expRule.ProofGraphs[0].Name != "ts.calls_reach" {
			t.Fatalf("explain timing missing expected proof fields: %+v", expRule)
		}
		explainCopy := *virtExplain.timing
		explainCopy.Rules = slices.Clone(explainCopy.Rules)
		explainCopy.Rules[0].ExplainUS = nil
		explainCopy.Rules[0].ProofGraphs = nil
		explainCopy.Rules[0].PartialGraphProofs = nil
		zeroTimingDurations(virtNoExplain.timing)
		zeroTimingDurations(&explainCopy)
		noExplainJSON, _ := json.Marshal(virtNoExplain.timing)
		explainJSON, _ := json.Marshal(&explainCopy)
		if string(explainJSON) != string(noExplainJSON) {
			t.Fatalf("non-proof timing JSON mismatch between explain and non-explain:\nexplain:    %s\nno-explain: %s", explainJSON, noExplainJSON)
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
			Facts: map[string][][]any{"root": {{"ts:a"}}},
		}
		plan, perr := prepareProgram(cat.sources, cat.schemaDecls, cat.graph, cat.namespaces, out, []string{"violation"}, nil, nil, nil, true)
		if perr != nil {
			t.Fatalf("prepareProgram failed: %v", perr)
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
	nodes := []string{"a", "b", "c", "d"}
	edges := [][2]string{{"a", "b"}, {"b", "c"}, {"c", "d"}}

	t.Run("no_traversal_for_unused_or_expect_only_with_timing", func(t *testing.T) {
		root := buildTSRulePack(t, map[string]string{
			"unused.ts":     makeTSRuleSource("own.unused", ``, `Decl violation(A). violation(A) :- ts.fn(A, _, "a").`, "violation", "", `(row) => row.A`),
			"expect.ts":     makeTSRuleSource("own.expect", ``, `Decl violation(A). violation(A) :- ts.fn(A, _, "b").`, "violation", "ts.calls_reach", `(row) => row.A`),
			"empty_root.ts": makeRootReachRule("own.empty_root", "", ""),
		})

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
				if virt.unitsRan["ts.calls_reach/2"] != 0 || virt.unitsRan["virtual:ts.calls_reach/2"] != 1 {
					t.Fatalf("unexpected units ran: %+v", virt.unitsRan)
				}
				for _, ev := range virt.events {
					if ev.counters != (virtualGraphCounters{}) || ev.memoPairs != 0 {
						t.Fatalf("expected zero lookups/traversals for %s, got %+v", ev.ruleID, ev)
					}
				}
			})
		}

		unusedRoot := buildTSRulePack(t, map[string]string{
			"unused.ts": makeTSRuleSource("own.unused_only", ``, `Decl violation(A). violation(A) :- ts.fn(A, _, "a").`, "violation", "", `(row) => row.A`),
		})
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
		root := buildTSRulePack(t, map[string]string{
			"virt.ts": makeRootReachRule("own.survive", "ts:a", ""),
		})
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
		virtRule := makeRootReachRule("sib.virt", "ts:a", "virt:")
		expectRule := makeTSRuleSource("sib.expect", ``, `
			Decl violation(A).
			violation(A) :- ts.fn(A, _, "d").
		`, "violation", "ts.calls_reach", `(row) => "exp:" + row.A`)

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

		root := buildTSRulePackIn(t, workspace, steps[0].files)
		virtSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2}, prod)
		ctrlSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2}, prod)
		ctrlSession.hooks.disableVirtualReachability = true

		for i, step := range steps {
			if i > 0 {
				buildTSRulePackIn(t, workspace, step.files)
			}
			var mu sync.Mutex
			cap := virtualRunCapture{unitsRan: make(map[string]int), released: make(map[string]int)}
			virtSession.hooks = newCaptureHooks(true, &cap, &mu, nil)
			vRes, err := virtSession.RefreshAll(context.Background())
			if err != nil {
				t.Fatalf("step %s virtual RefreshAll: %v", step.name, err)
			}
			cRes, err := ctrlSession.RefreshAll(context.Background())
			if err != nil {
				t.Fatalf("step %s control RefreshAll: %v", step.name, err)
			}
			vCmp, cCmp := vRes, cRes
			vCmp.Warnings, cCmp.Warnings = nil, nil
			if !reflect.DeepEqual(vCmp, cCmp) {
				t.Fatalf("step %s FilesResult mismatch:\nvirt: %+v\nctrl: %+v", step.name, vRes, cRes)
			}
			if len(vRes.Warnings) != 0 {
				t.Fatalf("step %s virtual RefreshAll expected no closure warnings, got %v", step.name, vRes.Warnings)
			}
			if !reflect.DeepEqual(cap.unitsRan, step.wantUnits) {
				t.Fatalf("step %s units ran = %+v, want %+v", step.name, cap.unitsRan, step.wantUnits)
			}
			if !reflect.DeepEqual(cap.released, step.wantUnits) {
				t.Fatalf("step %s released = %+v, want %+v", step.name, cap.released, step.wantUnits)
			}
		}
	})

	t.Run("two_unbound_consumers_share_materialization_zero_graph_lookups", func(t *testing.T) {
		root := buildTSRulePack(t, map[string]string{
			"u1.ts": makeTSRuleSource("own.unbound1", ``, `
				Decl violation(Anchor, A, B).
				violation(Anchor, A, B) :- ts.anchor(Anchor), ts.calls_reach(A, B).
			`, "violation", "", `(row) => "u1:" + row.A + "->" + row.B`),
			"u2.ts": makeTSRuleSource("own.unbound2", ``, `
				Decl violation(Anchor, A, B).
				violation(Anchor, A, B) :- ts.calls_reach(A, B), ts.anchor(Anchor).
			`, "violation", "", `(row) => "u2:" + row.A + "->" + row.B`),
		})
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
		bigNodes, bigEdges := makeRetryGraphData()
		prod := makeTSVirtualProducer(t, false, bigEdges, bigNodes, nil, "")

		files := map[string]string{
			"retry.ts": makeTargetRetryRule("conc.retry", "retry:"),
		}
		for i := range 3 {
			files[fmt.Sprintf("w%d.ts", i)] = makeRootReachRule(fmt.Sprintf("conc.worker%d", i), "ts:small", "")
		}
		root := buildTSRulePack(t, files)

		ctrl := runCapturedCheck(t, context.Background(), Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 1000}, false, prod, nil)
		if ctrl.err != nil || len(ctrl.result.Diagnostics) != 8 {
			t.Fatalf("control failed: err=%v diags=%+v", ctrl.err, ctrl.result.Diagnostics)
		}

		cfg := Config{WorkspaceRoot: root, RuleWorkers: 4, FactLimit: 10}
		virt := runCapturedCheck(t, context.Background(), cfg, true, prod, nil)
		if virt.err != nil {
			t.Fatal(virt.err)
		}
		if !reflect.DeepEqual(virt.result.Diagnostics, ctrl.result.Diagnostics) {
			t.Fatalf("diagnostics mismatch:\nvirt: %+v\nctrl: %+v", virt.result.Diagnostics, ctrl.result.Diagnostics)
		}
		if virt.unitsRan["ts.calls_reach/2"] != 0 {
			t.Fatalf("must never switch to ordinary closure, unitsRan=%+v", virt.unitsRan)
		}
		retryIdx := slices.IndexFunc(virt.timing.Rules, func(r RuleTiming) bool { return r.ID == "conc.retry" })
		if retryIdx < 0 || virt.timing.Rules[retryIdx].FallbackUS == nil {
			t.Fatalf("expected fallback_us for real retry on conc.retry, got %+v", virt.timing.Rules)
		}
		retryEvs := eventsForRule(virt.events, "conc.retry")
		if len(retryEvs) != 2 || !retryEvs[0].discarded || retryEvs[1].discarded {
			t.Fatalf("expected [discarded, kept] attempts for conc.retry, got %+v", retryEvs)
		}
		if retryEvs[0].counters.Forward == 0 || retryEvs[1].counters.Reverse == 0 {
			t.Fatalf("expected forward on attempt 1 and reverse on attempt 2, got %+v", retryEvs)
		}
		if virt.released["virtual:ts.calls_reach/2"] != 1 {
			t.Fatalf("expected virtual unit released once, got %+v", virt.released)
		}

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
	nodes := []string{"a", "b", "c", "d", "e"}
	edges := [][2]string{{"a", "b"}, {"b", "c"}, {"c", "d"}, {"d", "b"}, {"e", "d"}}
	prod := makeTSVirtualProducer(t, true, edges, nodes, nil, "")

	targetRule := makeRootReachRule("indep.target", "ts:a", "")
	soloRoot := buildTSRulePack(t, map[string]string{"target.ts": targetRule})
	sibRoot := buildTSRulePack(t, map[string]string{
		"target.ts": targetRule,
		"ord.ts": makeTSRuleSource("indep.ord", ``, `
			Decl violation(Anchor, A, B).
			violation(Anchor, A, B) :- ts.anchor(Anchor), ts.calls_reach(A, B).
		`, "violation", "", `(row) => row.A + "->" + row.B`),
		"virt2.ts": makeTSRuleSource("indep.virt2", `{ sink: [["ts:d"]] }`, `
			Decl sink(B) descr [extensional()].
			Decl violation(A, B).
			violation(A, B) :- ts.calls_reach(A, B), sink(B).
		`, "violation", "", `(row) => row.A + "->" + row.B`),
		"exp.ts": makeTSRuleSource("indep.exp", ``, `
			Decl violation(A).
			violation(A) :- ts.fn(A, _, "e").
		`, "violation", "ts.calls_reach", `(row) => row.A`),
	})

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
		{name: "siblings_4w_timing", root: sibRoot, workers: 4, withTiming: true},
	}

	for i, tc := range configs {
		var gotDiags []diagnostics.Diagnostic
		var gotEvents []virtualAttemptEvent
		if tc.withTiming {
			cap := runCapturedCheck(t, context.Background(), Config{WorkspaceRoot: tc.root, RuleWorkers: tc.workers}, true, prod, nil)
			if cap.err != nil {
				t.Fatalf("%s: %v", tc.name, cap.err)
			}
			gotDiags = filterDiag(cap.result.Diagnostics, "indep.target")
			gotEvents = eventsForRule(cap.events, "indep.target")
		} else {
			session := openTestSession(t, Config{WorkspaceRoot: tc.root, RuleWorkers: tc.workers}, prod)
			var mu sync.Mutex
			cap := virtualRunCapture{unitsRan: make(map[string]int), released: make(map[string]int)}
			session.hooks = newCaptureHooks(true, &cap, &mu, nil)
			res, err := session.Check(context.Background())
			if err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			gotDiags = filterDiag(res.Diagnostics, "indep.target")
			gotEvents = eventsForRule(cap.events, "indep.target")
		}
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
	t.Run("exact_boundaries_L_minus_1_L_and_L_plus_1", func(t *testing.T) {
		// ts.calls has C=5 edges; selective root "a" reaches 3 nodes: M=3, D=3 -> total C+D+M = 11.
		nodes := []string{"a", "b", "c", "d", "x", "y", "z"}
		edges := [][2]string{{"a", "b"}, {"b", "c"}, {"c", "d"}, {"x", "y"}, {"y", "z"}}
		prod := makeTSVirtualProducer(t, true, edges, nodes, nil, "")

		root := buildTSRulePack(t, map[string]string{
			"bound.ts": makeRootReachRule("lim.bound", "ts:a", ""),
		})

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
		root := buildTSRulePack(t, map[string]string{
			"preflight.ts": makeTSRuleSource("lim.preflight",
				`{ seed: [["a"]], target: [["b"], ["c"]] }`,
				`
					Decl seed(A) descr [extensional()].
					Decl target(B) descr [extensional()].
					Decl violation(A, B, T).
					violation(A, B, T) :- target(B), ts.calls_reach(A, B), seed(A), ts.tagged(A, T).
				`,
				"violation", "", `(row) => row.A + "->" + row.B + ":" + row.T`,
			),
		})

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

	t.Run("retry_and_no_retry_partitions", func(t *testing.T) {
		nodes, edges := makeRetryGraphData()
		// Derived edge catalog unit ts.calls has C = 29 rows.
		prodDerived := makeTSVirtualProducer(t, true, edges, nodes, nil, "")
		prodBase := makeTSVirtualProducer(t, false, edges, nodes, nil, "")

		retryRoot := buildTSRulePack(t, map[string]string{
			"retry.ts": makeTargetRetryRule("lim.retry", ""),
		})

		t.Run("retry_succeeds_final_excess_M_gt_0", func(t *testing.T) {
			// C = 29, L = 60.
			// Stratum 0 (reordered): hit charges M = 27 ("big"->25 + "small"->2) and derives 2 rows -> C+D+M = 58 <= 60.
			// Stratum 1 (depends on hit): pad derives 5 rows; Stratum 2: violation derives 2 rows -> D = 9, D+M = 36 <= 60.
			// CheckFinal sees 29+9+27 = 65 > 60 with M = 27 > 0, triggering one written-order retry (M = 3, total = 41 <= 60).
			finalRoot := buildTSRulePack(t, map[string]string{
				"final_retry.ts": makeTSRuleSource("lim.final_m_gt_0",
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
				),
			})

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

		t.Run("retry_succeeds_written_order_unbound_first", func(t *testing.T) {
			// Written order starts with unbound ts.calls_reach(A, B) (31 total pairs in shared retry graph).
			// Reordered attempt picks tag(A, T) (10 rows: 9 on "ts:big", 1 on "ts:small") before only_small(B, Z) (12 rows),
			// joining tag(A, T) * calls_reach(A, B) = 227 intermediate rows > FactLimit 50.
			// Written-order retry scans calls_reach unbound once (M=31), filters by only_small (3 rows) then tag (2 rows), passing at 33 <= 50.
			unboundRoot := buildTSRulePack(t, map[string]string{
				"unbound_retry.ts": makeTSRuleSource("lim.unbound_retry",
					`{
						tag: [
							["ts:big", "t0"], ["ts:big", "t1"], ["ts:big", "t2"],
							["ts:big", "t3"], ["ts:big", "t4"], ["ts:big", "t5"],
							["ts:big", "t6"], ["ts:big", "t7"], ["ts:big", "t8"],
							["ts:small", "t9"]
						],
						only_small: [
							["ts:s1", "z0"], ["ts:s2", "z1"],
							["ts:u0", "z2"], ["ts:u1", "z3"], ["ts:u2", "z4"], ["ts:u3", "z5"],
							["ts:u4", "z6"], ["ts:u5", "z7"], ["ts:u6", "z8"], ["ts:u7", "z9"],
							["ts:u8", "z10"], ["ts:u9", "z11"]
						]
					}`,
					`
						Decl tag(A, T) descr [extensional()].
						Decl only_small(B, Z) descr [extensional()].
						Decl violation(A, B, T, Z).
						violation(A, B, T, Z) :- ts.calls_reach(A, B), only_small(B, Z), tag(A, T).
					`,
					"violation", "", `(row) => row.A + "->" + row.B + ":" + row.T + ":" + row.Z`,
				),
			})

			ctrl := runCapturedCheck(t, context.Background(), Config{WorkspaceRoot: unboundRoot, RuleWorkers: 1, FactLimit: 1000}, false, prodBase, nil)
			if ctrl.err != nil || len(ctrl.result.Diagnostics) != 2 {
				t.Fatalf("control failed: err=%v diags=%+v", ctrl.err, ctrl.result.Diagnostics)
			}

			virt := runCapturedCheck(t, context.Background(), Config{WorkspaceRoot: unboundRoot, RuleWorkers: 1, FactLimit: 50}, true, prodBase, nil)
			if virt.err != nil {
				t.Fatal(virt.err)
			}
			if !reflect.DeepEqual(virt.result.Diagnostics, ctrl.result.Diagnostics) {
				t.Fatalf("diagnostics mismatch:\nvirt: %+v\nctrl: %+v", virt.result.Diagnostics, ctrl.result.Diagnostics)
			}
			if virt.timing.Rules[0].FallbackUS == nil {
				t.Fatalf("expected fallback_us for written-order retry")
			}
			if len(virt.events) != 2 || !virt.events[0].discarded || virt.events[1].discarded {
				t.Fatalf("expected [discarded, kept] events, got %+v", virt.events)
			}
			if virt.events[0].counters.Unbound != 0 || virt.events[1].counters.Unbound != 1 {
				t.Fatalf("expected attempt 1 Unbound=0 and retry Unbound=1, got %+v", virt.events)
			}
			if virt.unitsRan["ts.calls_reach/2"] != 0 {
				t.Fatalf("must never switch to ordinary closure, unitsRan=%+v", virt.unitsRan)
			}
		})

		t.Run("no_retry_final_excess_M_eq_0", func(t *testing.T) {
			// C = 29, L = 32; absent roots keep M = 0 while pad adds D = 5 -> 34 > 32 with M == 0.
			m0Root := buildTSRulePack(t, map[string]string{
				"m0.ts": makeTSRuleSource("lim.final_m_eq_0",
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
				),
			})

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
			if virt.events[0].memoPairs > 1 || virt.events[0].counters.MemoPairs > 1 {
				t.Fatalf("oversized lookup retained excess pairs beyond L=1: %+v", virt.events[0])
			}
			if virt.unitsRan["ts.calls_reach/2"] != 0 {
				t.Fatalf("must never switch to ordinary closure after error")
			}
		})
	})

	t.Run("non_virtual_panic_not_swallowed", func(t *testing.T) {
		info := &mangleanalysis.ProgramInfo{Decls: map[ast.PredicateSym]*ast.Decl{}}
		store := factstore.NewMultiIndexedArrayInMemoryStore()
		if _, err := runEvaluation(info, nil, nil, store, 10, func() {
			panic("boom")
		}); err == nil || !strings.Contains(err.Error(), "evaluation failed: boom") {
			t.Fatalf("unexpected non-virtual panic error: %v", err)
		}
	})
}

func TestVirtualStage1CatalogClosures(t *testing.T) {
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
	// Cyclic + disconnected imports, calls, call/ref union, and types.
	writeTestFile(t, workspace, "src/mod_c.ts", `export function fC(): number { return 1; }
`)
	writeTestFile(t, workspace, "src/mod_b.ts", `import { fA } from "./mod_a";
import { fC } from "./mod_c";
export function fB(flag: boolean): number { return flag ? fA(false) : fC(); }
`)
	writeTestFile(t, workspace, "src/mod_a.ts", `import { fB } from "./mod_b";
export function fRefEnd(): number { return 2; }
export function fRefMid(): number { return fRefEnd(); }
export function fA(flag: boolean): number {
  const cb = fRefMid;
  return flag ? fB(false) + cb() : 0;
}
`)
	writeTestFile(t, workspace, "src/dis_e.ts", `export function fE(): number { return 3; }
`)
	writeTestFile(t, workspace, "src/dis_d.ts", `import { fE } from "./dis_e";
export function fD(): number { return fE(); }
`)
	writeTestFile(t, workspace, "src/isolated.ts", `export function fIso(): number { return 4; }
`)
	writeTestFile(t, workspace, "src/types.ts", `export interface LeafType { leaf: number; }
export interface CycleB { back: CycleA; leaf: LeafType; }
export interface CycleA { next: CycleB; }
export interface DisB { val: string; }
export interface DisA { other: DisB; }
export interface IsoType { only: boolean; }
export function useTypes(a: CycleA, d: DisA, i: IsoType): number { return a && d && i ? 1 : 0; }
`)

	ruleFiles := map[string]string{
		"imports.ts": makeTSRuleSource("stage1.imports", ``, `
			Decl violation(Mod, Kind, To).
			violation(Mod, "pos", To) :-
				ts.module_path(Mod, From),
				lintai.glob(From, "src/mod_a.ts"),
				ts.imports_reach(From, To).
			violation(Mod, "neg", To) :-
				ts.module_path(Mod, From),
				lintai.glob(From, "src/mod_a.ts"),
				ts.module_path(_, To),
				!ts.imports_reach(From, To).
		`, "violation", "", `(row) => row.Kind + ":" + row.To`),
		"calls.ts": makeTSRuleSource("stage1.calls", ``, `
			Decl violation(Fn, Kind, Target).
			violation(Fn, "pos", Target) :-
				ts.fn(Fn, _, "fA"),
				ts.calls_reach(Fn, Target).
			violation(Fn, "neg", Target) :-
				ts.fn(Fn, _, "fA"),
				ts.fn(Target, _, _),
				!ts.calls_reach(Fn, Target).
		`, "violation", "", `(row) => row.Kind + ":" + row.Target`),
		"calls_or_refs.ts": makeTSRuleSource("stage1.calls_or_refs", ``, `
			Decl violation(Fn, Kind, Target).
			violation(Fn, "pos", Target) :-
				ts.fn(Fn, _, "fA"),
				ts.calls_or_refs_reach(Fn, Target).
			violation(Fn, "neg", Target) :-
				ts.fn(Fn, _, "fA"),
				ts.fn(Target, _, _),
				!ts.calls_or_refs_reach(Fn, Target).
		`, "violation", "", `(row) => row.Kind + ":" + row.Target`),
		"types.ts": makeTSRuleSource("stage1.types", ``, `
			Decl root_type(Fn, T).
			root_type(Fn, T) :-
				ts.fn(Fn, _, "useTypes"),
				ts.fn_signature(Fn, Sig),
				ts.signature_param(Sig, 0, T).
			Decl named_type(T, Name).
			named_type(T, Name) :- ts.type_named(T, _, Name).
			Decl violation(Fn, Kind, Name).
			violation(Fn, "pos", Name) :-
				root_type(Fn, T),
				ts.type_contains(T, Inner),
				named_type(Inner, Name).
			violation(Fn, "neg", Name) :-
				root_type(Fn, T),
				named_type(Other, Name),
				!ts.type_contains(T, Other).
		`, "violation", "", `(row) => row.Kind + ":" + row.Name`),
	}
	var paths []string
	for name, src := range ruleFiles {
		rel := filepath.Join("lintai-rules", name)
		writeTestFile(t, workspace, rel, src)
		paths = append(paths, rel)
	}
	slices.Sort(paths)
	root := testpack.Build(t, repoRoot, workspace, paths...)

	cfg := Config{WorkspaceRoot: root, RuleWorkers: 2}
	ctrl := runCapturedCheck(t, context.Background(), cfg, false, typescript.New(), nil)
	virt := runCapturedCheck(t, context.Background(), cfg, true, typescript.New(), nil)
	if ctrl.err != nil || virt.err != nil {
		t.Fatalf("errors: ctrl=%v virt=%v", ctrl.err, virt.err)
	}
	if !reflect.DeepEqual(virt.result.Diagnostics, ctrl.result.Diagnostics) {
		t.Fatalf("diagnostics mismatch:\nvirt: %+v\nctrl: %+v", virt.result.Diagnostics, ctrl.result.Diagnostics)
	}

	byRule := diagnosticsByRule(virt.result.Diagnostics)
	for _, id := range []string{"stage1.imports", "stage1.calls", "stage1.calls_or_refs", "stage1.types"} {
		var hasPos, hasNeg bool
		for _, d := range byRule[id] {
			if strings.HasPrefix(d.Message, "pos:") {
				hasPos = true
			}
			if strings.HasPrefix(d.Message, "neg:") {
				hasNeg = true
			}
		}
		if !hasPos || !hasNeg {
			t.Fatalf("rule %s expected both positive and negated findings, got %+v", id, byRule[id])
		}
	}

	for _, unit := range []string{
		"virtual:ts.imports_reach/2",
		"virtual:ts.calls_reach/2",
		"virtual:ts.calls_or_refs_reach/2",
		"virtual:ts.type_contains/2",
	} {
		if virt.unitsRan[unit] != 1 {
			t.Fatalf("expected %s to run once, got unitsRan=%+v", unit, virt.unitsRan)
		}
	}
	for _, ordUnit := range []string{
		"ts.imports_reach/2",
		"ts.calls_reach/2",
		"ts.calls_or_refs_reach/2",
		"ts.type_contains/2",
	} {
		if virt.unitsRan[ordUnit] != 0 {
			t.Fatalf("ordinary unit %s should not run, got unitsRan=%+v", ordUnit, virt.unitsRan)
		}
	}
	for _, ev := range virt.events {
		if ev.counters.Unbound != 0 {
			t.Fatalf("expected zero unbound lookups, got %+v", ev)
		}
	}
}

func TestVirtualExplainMatchesOrdinaryControl(t *testing.T) {
	// Cycle c0->c1->c2->c0, long path p0->p1->p2->p3->p4->p5->p6, and isolated node for negation.
	nodes := []string{"c0", "c1", "c2", "p0", "p1", "p2", "p3", "p4", "p5", "p6", "iso"}
	edges := [][2]string{
		{"c0", "c1"}, {"c1", "c2"}, {"c2", "c0"},
		{"p0", "p1"}, {"p1", "p2"}, {"p2", "p3"}, {"p3", "p4"}, {"p4", "p5"}, {"p5", "p6"},
	}
	prod := makeTSVirtualProducer(t, true, edges, nodes, nil, "")

	root := buildTSRulePack(t, map[string]string{
		"explain.ts": makeTSRuleSource("exp.all",
			`{ cyc_root: [["ts:c0"]], path_root: [["ts:p0"]], path_end: [["ts:p6"]], iso: [["ts:iso"]] }`,
			`
				Decl cyc_root(A) descr [extensional()].
				Decl path_root(A) descr [extensional()].
				Decl path_end(B) descr [extensional()].
				Decl iso(B) descr [extensional()].
				Decl violation(A, Kind, B).
				violation(A, "cycle", A) :- cyc_root(A), ts.calls_reach(A, A).
				violation(A, "path", B) :- path_root(A), path_end(B), ts.calls_reach(A, B).
				violation(A, "neg", B) :- path_root(A), iso(B), !ts.calls_reach(A, B).
			`,
			"violation", "", `(row) => row.Kind + ":" + row.A + "->" + row.B`,
		),
	})

	explainCfg := Config{WorkspaceRoot: root, RuleWorkers: 1, Explain: true}
	noExplainCfg := Config{WorkspaceRoot: root, RuleWorkers: 1, Explain: false}

	ctrl := runCapturedCheck(t, context.Background(), explainCfg, false, prod, nil)
	virtNoExplain := runCapturedCheck(t, context.Background(), noExplainCfg, true, prod, nil)
	var edgeReleasedBeforeEval atomic.Bool
	var edgeReleased atomic.Bool
	virtExplain := runCapturedCheck(t, context.Background(), explainCfg, true, prod, func(h *testHooks) {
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

	if ctrl.err != nil || virtNoExplain.err != nil || virtExplain.err != nil {
		t.Fatalf("errors: ctrl=%v noExplain=%v explain=%v", ctrl.err, virtNoExplain.err, virtExplain.err)
	}
	if edgeReleasedBeforeEval.Load() {
		t.Fatal("ts.calls/2 edge input must remain held until explanation completes")
	}
	if virtExplain.released["ts.calls/2"] != 1 || virtExplain.released["virtual:ts.calls_reach/2"] != 1 {
		t.Fatalf("expected graph and edge inputs released once after explain, got %+v", virtExplain.released)
	}
	if !reflect.DeepEqual(virtExplain.result.Diagnostics, ctrl.result.Diagnostics) {
		t.Fatalf("explain diagnostics mismatch:\nvirt: %+v\nctrl: %+v", virtExplain.result.Diagnostics, ctrl.result.Diagnostics)
	}
	if len(virtExplain.result.Diagnostics) != 3 {
		t.Fatalf("expected 3 findings (cycle, path, neg), got %+v", virtExplain.result.Diagnostics)
	}
	for _, d := range virtExplain.result.Diagnostics {
		if len(d.Explanation) <= 1 {
			t.Fatalf("explanation for %s returned goal alone without premises: %q", d.Message, d.Explanation)
		}
		joined := strings.Join(d.Explanation, "\n")
		switch {
		case strings.HasPrefix(d.Message, "cycle:"), strings.HasPrefix(d.Message, "path:"):
			for _, want := range []string{"ts.calls_reach(", "ts.calls(", "ts.call_edge(", "ts.site_owner("} {
				if !strings.Contains(joined, want) {
					t.Fatalf("%s explanation missing premise %q:\n%s", d.Message, want, joined)
				}
			}
		case strings.HasPrefix(d.Message, "neg:"):
			if !strings.Contains(joined, "!ts.calls_reach(") {
				t.Fatalf("neg explanation missing negated premise:\n%s", joined)
			}
		}
	}
	if !reflect.DeepEqual(virtExplain.events, virtNoExplain.events) {
		t.Fatalf("proof lookups changed evaluation counters:\nexplain:    %+v\nno-explain: %+v", virtExplain.events, virtNoExplain.events)
	}
	expTiming := ruleTimingByID(t, virtExplain.timing, "exp.all")
	if expTiming.ExplainUS == nil {
		t.Fatalf("expected non-nil explain_us: %+v", expTiming)
	}
	if expTiming.PartialGraphProofs == nil || *expTiming.PartialGraphProofs != 0 {
		t.Fatalf("expected 0 partial_graph_proofs, got %+v", expTiming.PartialGraphProofs)
	}
	if c := proofGraphByName(t, expTiming, "ts.calls_reach"); c.Membership == 0 || c.MemoPairs == 0 {
		t.Fatalf("expected non-zero proof counters for ts.calls_reach, got %+v", c)
	}
}

type cancellingProofStore struct {
	factstore.ReadOnlyFactStore
	targetPred ast.PredicateSym
	armed      *atomic.Bool
	cancel     context.CancelFunc
	once       sync.Once
}

func (s *cancellingProofStore) GetFacts(query ast.Atom, fn func(ast.Atom) error) error {
	if s.armed.Load() && query.Predicate == s.targetPred {
		s.once.Do(s.cancel)
	}
	return s.ReadOnlyFactStore.GetFacts(query, fn)
}

func TestVirtualExplainUnboundBudgetAndCancellation(t *testing.T) {
	callsReachSym := ast.PredicateSym{Symbol: "ts.calls_reach", Arity: 2}

	t.Run("unbound_proof_read", func(t *testing.T) {
		nodes := []string{"a", "b", "c", "x", "y"}
		edges := [][2]string{{"a", "b"}, {"b", "c"}, {"x", "y"}}
		prod := makeTSVirtualProducer(t, true, edges, nodes, nil, "")

		// Written order starts with unbound ts.calls_reach(A, B); evaluation reorders
		// to sink(B), ts.calls_reach(A, B), anchor(Anchor) (0 unbound eval lookups),
		// while provenance follows written order and executes an unbound proof read.
		root := buildTSRulePack(t, map[string]string{
			"unbound.ts": makeTSRuleSource("exp.unbound",
				`{ sink: [["ts:c"]] }`,
				`
					Decl sink(B) descr [extensional()].
					Decl violation(Anchor).
					violation(Anchor) :- ts.calls_reach(A, B), sink(B), ts.anchor(Anchor).
				`,
				"violation", "", `(row) => row.Anchor`,
			),
		})

		explainCfg := Config{WorkspaceRoot: root, RuleWorkers: 1, Explain: true}
		noExplainCfg := Config{WorkspaceRoot: root, RuleWorkers: 1, Explain: false}
		ctrl := runCapturedCheck(t, context.Background(), explainCfg, false, prod, nil)
		virtNoExplain := runCapturedCheck(t, context.Background(), noExplainCfg, true, prod, nil)
		virtExplain := runCapturedCheck(t, context.Background(), explainCfg, true, prod, nil)

		if ctrl.err != nil || virtNoExplain.err != nil || virtExplain.err != nil {
			t.Fatalf("errors: ctrl=%v noExplain=%v explain=%v", ctrl.err, virtNoExplain.err, virtExplain.err)
		}
		if !reflect.DeepEqual(virtExplain.result.Diagnostics, ctrl.result.Diagnostics) {
			t.Fatalf("diagnostics mismatch:\nvirt: %+v\nctrl: %+v", virtExplain.result.Diagnostics, ctrl.result.Diagnostics)
		}
		if len(virtExplain.result.Diagnostics) != 1 || len(virtExplain.result.Diagnostics[0].Explanation) <= 1 {
			t.Fatalf("expected full explanation with premises, got %+v", virtExplain.result.Diagnostics)
		}
		if !reflect.DeepEqual(virtExplain.events, virtNoExplain.events) {
			t.Fatalf("evaluation counters differed with explain:\nexplain:    %+v\nno-explain: %+v", virtExplain.events, virtNoExplain.events)
		}
		if virtExplain.events[0].counters.Unbound != 0 {
			t.Fatalf("expected zero unbound evaluation lookups, got %+v", virtExplain.events[0])
		}
		if c := proofGraphByName(t, ruleTimingByID(t, virtExplain.timing, "exp.unbound"), "ts.calls_reach"); c.Unbound == 0 {
			t.Fatalf("expected unbound proof lookup, got %+v", c)
		}
	})

	t.Run("exhausted_proof_budget_positive_and_negated", func(t *testing.T) {
		// Base edge store (C=0).
		// Positive path: a -> m1 -> m2 -> dst (M=3 forward from a).
		// Negated root:  n0 -> dead (M=1 forward from n0; outDeg(n0)=1 < inDeg(dst)=21).
		// Huge fan-in:   p00..p19 -> dst (20 extra predecessors -> reverse from dst discovers 23 pairs > L=10).
		nodes := []string{"a", "m1", "m2", "dst", "n0", "dead"}
		edges := [][2]string{{"a", "m1"}, {"m1", "m2"}, {"m2", "dst"}, {"n0", "dead"}}
		for i := range 20 {
			p := fmt.Sprintf("p%02d", i)
			nodes = append(nodes, p)
			edges = append(edges, [2]string{p, "dst"})
		}
		prod := makeTSVirtualProducer(t, false, edges, nodes, nil, "")

		root := buildTSRulePack(t, map[string]string{
			"budget.ts": makeTSRuleSource("exp.budget",
				`{ pos_root: [["ts:a"]], neg_root: [["ts:n0"]], target: [["ts:dst"]] }`,
				`
					Decl pos_root(A) descr [extensional()].
					Decl neg_root(A) descr [extensional()].
					Decl target(B) descr [extensional()].
					Decl violation(A, Kind, B).
					violation(A, "pos", B) :- pos_root(A), ts.calls_reach(A, B), target(B).
					violation(A, "neg", B) :- neg_root(A), target(B), !ts.calls_reach(A, B).
				`,
				"violation", "", `(row) => row.Kind + ":" + row.A + "->" + row.B`,
			),
		})

		noExplain := runCapturedCheck(t, context.Background(), Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 10, Explain: false}, true, prod, nil)
		withExplain := runCapturedCheck(t, context.Background(), Config{WorkspaceRoot: root, RuleWorkers: 1, FactLimit: 10, Explain: true}, true, prod, nil)

		if noExplain.err != nil || withExplain.err != nil {
			t.Fatalf("unexpected errors: noExplain=%v withExplain=%v", noExplain.err, withExplain.err)
		}
		if len(withExplain.result.Diagnostics) != 2 {
			t.Fatalf("expected 2 findings, got %+v", withExplain.result.Diagnostics)
		}
		stripped := cloneDiagnostics(withExplain.result.Diagnostics)
		for i := range stripped {
			stripped[i].Explanation = nil
		}
		if !reflect.DeepEqual(stripped, noExplain.result.Diagnostics) {
			t.Fatalf("verdict differed on exhausted proof budget:\nexplain:    %+v\nno-explain: %+v", stripped, noExplain.result.Diagnostics)
		}
		if !reflect.DeepEqual(withExplain.events, noExplain.events) {
			t.Fatalf("evaluation counters differed on exhausted proof budget:\nexplain:    %+v\nno-explain: %+v", withExplain.events, noExplain.events)
		}
		for _, d := range withExplain.result.Diagnostics {
			if len(d.Explanation) != 2 || d.Explanation[1] != partialGraphProofBudgetMarker {
				t.Fatalf("expected exact two-line partial proof for %s, got %q", d.Message, d.Explanation)
			}
			if !strings.HasPrefix(d.Explanation[0], "violation(") {
				t.Fatalf("first line should be ground goal, got %q", d.Explanation)
			}
		}
		expTiming := ruleTimingByID(t, withExplain.timing, "exp.budget")
		if expTiming.PartialGraphProofs == nil || *expTiming.PartialGraphProofs != 2 {
			t.Fatalf("partial_graph_proofs = %v, want 2", expTiming.PartialGraphProofs)
		}
		if c := proofGraphByName(t, expTiming, "ts.calls_reach"); c.MemoPairs != 10 {
			t.Fatalf("proof MemoPairs = %d, want 10 (exact limit L)", c.MemoPairs)
		}
	})

	t.Run("cancellation_during_proof_search", func(t *testing.T) {
		nodes := []string{"a", "b", "c", "d"}
		edges := [][2]string{{"a", "b"}, {"b", "c"}, {"c", "d"}}
		prod := makeTSVirtualProducer(t, true, edges, nodes, nil, "")

		// 1. Mid-proof cancellation inside provenance stops rule.plan.evaluate with
		// context.Canceled (never a partial proof) and returns no findings.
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
			Facts: map[string][][]any{"root": {{"ts:a"}}},
		}
		plan, perr := prepareProgram(cat.sources, cat.schemaDecls, cat.graph, cat.namespaces, out, []string{"violation"}, nil, nil, nil, true)
		if perr != nil {
			t.Fatalf("prepareProgram: %v", perr)
		}
		baseStore := factstore.NewMultiIndexedArrayInMemoryStore()
		callsStore := factstore.NewMultiIndexedArrayInMemoryStore()
		callsSym := ast.PredicateSym{Symbol: "ts.calls", Arity: 2}
		callEdgeSym := ast.PredicateSym{Symbol: "ts.call_edge", Arity: 2}
		for i, e := range edges {
			site := ast.String(fmt.Sprintf("s%d", i))
			src := ast.String("ts:" + e[0])
			dst := ast.String("ts:" + e[1])
			baseStore.Add(ast.NewAtom("ts.site_owner", site, src))
			baseStore.Add(ast.NewAtom("ts.call_edge", site, dst))
			callsStore.Add(ast.NewAtom("ts.calls", src, dst))
		}
		g, err := buildVirtualGraph(context.Background(), []virtualEdgeSource{{store: callsStore, pred: callsSym}})
		if err != nil {
			t.Fatal(err)
		}
		ctxMid, cancelMid := context.WithCancel(context.Background())
		defer cancelMid()
		var armed atomic.Bool
		cancellingBase := &cancellingProofStore{
			ReadOnlyFactStore: baseStore,
			targetPred:        callEdgeSym,
			armed:             &armed,
			cancel:            cancelMid,
		}
		var proofStats virtualProofStats
		var midTiming RuleTiming
		sharedInputs := map[string]consumerSharedInput{
			"ts.calls/2": {
				store:      callsStore,
				predicates: map[ast.PredicateSym]struct{}{callsSym: {}},
				counts:     map[ast.PredicateSym]int{callsSym: len(edges)},
			},
			"virtual:ts.calls_reach/2": {
				virtual:    &virtualGraphBinding{graph: g, orientation: virtualRightRecursive},
				predicates: map[ast.PredicateSym]struct{}{callsReachSym: {}},
			},
		}
		anchors := customAnchors("ts:a", "ts:b", "ts:c", "ts:d")
		reportable := map[facts.Predicate]map[string]struct{}{
			{Name: "ts.site_owner", Arity: 2}: {"ts:a": {}},
		}
		violations, perr := plan.evaluate(cancellingBase, nil, anchors, reportable, evalOptions{
			ctx:              ctxMid,
			ruleID:           "exp.cancel.mid",
			explain:          true,
			onVirtualAttempt: func(virtualAttemptEvent) { armed.Store(true) },
			proofStats:       &proofStats,
			timing:           &midTiming,
			shared:           sharedInputs,
		})
		if perr == nil || perr.phase != "report" || !errors.Is(perr.err, context.Canceled) {
			t.Fatalf("mid-proof cancel: perr=%v (phase=%v) violations=%+v, want report/context.Canceled", perr, perr, violations)
		}
		if len(violations) != 0 {
			t.Fatalf("mid-proof cancel must return no violations, got %+v", violations)
		}
		if proofStats.partialProofs != 0 {
			t.Fatalf("mid-proof cancel must not become a partial proof, got %d", proofStats.partialProofs)
		}
		if midTiming.ExplainUS == nil || midTiming.PartialGraphProofs == nil || *midTiming.PartialGraphProofs != 0 || len(midTiming.ProofGraphs) != 1 || midTiming.ProofGraphs[0].Name != "ts.calls_reach" {
			t.Fatalf("report-phase failure must retain proof timing fields: %+v", midTiming)
		}

		// 2. End-to-end Session.Check cancellation after evaluation completes and
		// before explanation finishes returns context.Canceled and releases all units.
		root := buildTSRulePack(t, map[string]string{
			"cancel.ts": makeRootReachRule("exp.cancel", "ts:a", ""),
		})
		ctxSess, cancelSess := context.WithCancel(context.Background())
		defer cancelSess()
		res := runCapturedCheck(t, ctxSess, Config{WorkspaceRoot: root, RuleWorkers: 1, Explain: true}, true, prod, func(h *testHooks) {
			origAttempt := h.onVirtualAttempt
			h.onVirtualAttempt = func(ev virtualAttemptEvent) {
				origAttempt(ev)
				cancelSess()
			}
		})
		if !errors.Is(res.err, context.Canceled) {
			t.Fatalf("session cancel: err=%v result=%+v, want context.Canceled", res.err, res.result)
		}
		cancelTiming := ruleTimingByID(t, res.timing, "exp.cancel")
		if cancelTiming.PartialGraphProofs != nil && *cancelTiming.PartialGraphProofs != 0 {
			t.Fatalf("session cancel must not become a partial proof, got partial_graph_proofs=%d", *cancelTiming.PartialGraphProofs)
		}
		if res.released["ts.calls/2"] != 1 || res.released["virtual:ts.calls_reach/2"] != 1 {
			t.Fatalf("expected graph and edge stores released once on proof cancellation, got %+v", res.released)
		}
	})
}

package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/factstore"
	"github.com/bigbizze/lintai/backend"
	"github.com/bigbizze/lintai/backend/typescript"
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/internal/testpack"
	"github.com/bigbizze/lintai/observe"
	"github.com/bigbizze/lintai/runtime"
)

func writeSharedTSWorkspace(t *testing.T, workspace string) {
	t.Helper()
	writeTestFile(t, workspace, "tsconfig.json", `{
  "compilerOptions": { "strict": true, "target": "ES2022", "module": "ESNext", "moduleResolution": "bundler", "types": [] },
  "include": ["src"]
}
`)
	// Call chain across layers: pure -> domain -> core -> infra/sink/shell
	writeTestFile(t, workspace, "src/infra/db.ts", `export function dbWrite(x: number): number { return x + 1; }
`)
	writeTestFile(t, workspace, "src/sink/log.ts", `export function sinkEmit(x: number): number { return x + 2; }
`)
	writeTestFile(t, workspace, "src/shell/io.ts", `export function shellRun(x: number): number { return x + 3; }
`)
	writeTestFile(t, workspace, "src/core/service.ts", `import { dbWrite } from "../infra/db";
import { sinkEmit } from "../sink/log";
export type CoreType = { readonly id: string };
export function coreStep(x: number): number { return dbWrite(x) + sinkEmit(x); }
`)
	writeTestFile(t, workspace, "src/domain/logic.ts", `import { coreStep } from "../core/service";
import type { CoreType } from "../core/service";
export function domainStep(x: number, _t?: CoreType): number { return coreStep(x); }
`)
	writeTestFile(t, workspace, "src/pure/calc.ts", `import { shellRun } from "../shell/io";
import { type CoreType } from "../core/service";
export function pureCalc(x: number, _t?: CoreType): number { return shellRun(x); }
`)
	// Two-node runtime import cycle
	writeTestFile(t, workspace, "src/cycle/a.ts", `import { cycleB } from "./b";
export function cycleA(n: number): number { return n <= 0 ? 0 : cycleB(n - 1); }
`)
	writeTestFile(t, workspace, "src/cycle/b.ts", `import { cycleA } from "./a";
export function cycleB(n: number): number { return n <= 0 ? 1 : cycleA(n - 1); }
`)
	// Type-only reverse edge must NOT form a runtime import cycle.
	writeTestFile(t, workspace, "src/types/left.ts", `import { rightVal } from "./right";
export interface LeftShape { readonly v: number; }
export function leftVal(): number { return rightVal(); }
`)
	writeTestFile(t, workspace, "src/types/right.ts", `import type { LeftShape } from "./left";
export function rightVal(_s?: LeftShape): number { return 42; }
`)
}

func writeSharedConsumerRulePack(t *testing.T, workspace string) {
	t.Helper()
	// 3 call consumers (ts.calls_reach)
	writeTestFile(t, workspace, "lintai-rules/call-core-infra.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("shared.call-core-infra")
	.version(1)
	.program(dl`+"`"+`
		Decl violation(Caller, CalleeFile).
		violation(Caller, CalleeFile) :-
			ts.fn(Caller, CallerFile, _),
			lintai.glob(CallerFile, "src/core/**"),
			ts.calls_reach(Caller, Callee),
			ts.fn(Callee, CalleeFile, _),
			lintai.glob(CalleeFile, "src/infra/**").
	`+"`"+`)
	.report("violation")
	.suppression("violation", { by: ["CalleeFile"] })
	.expectNonEmpty("ts.calls_reach")
	.message((row) => "core calls infra " + row.CalleeFile);
`)
	writeTestFile(t, workspace, "lintai-rules/call-domain-sink.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("shared.call-domain-sink")
	.version(1)
	.program(dl`+"`"+`
		Decl violation(Caller, CalleeFile).
		violation(Caller, CalleeFile) :-
			ts.fn(Caller, CallerFile, _),
			lintai.glob(CallerFile, "src/domain/**"),
			ts.calls_reach(Caller, Callee),
			ts.fn(Callee, CalleeFile, _),
			lintai.glob(CalleeFile, "src/sink/**").
	`+"`"+`)
	.report("violation")
	.message((row) => "domain calls sink " + row.CalleeFile);
`)
	writeTestFile(t, workspace, "lintai-rules/call-pure-shell.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("shared.call-pure-shell")
	.version(1)
	.program(dl`+"`"+`
		Decl violation(Caller, CalleeFile).
		violation(Caller, CalleeFile) :-
			ts.fn(Caller, CallerFile, _),
			lintai.glob(CallerFile, "src/pure/**"),
			ts.calls_reach(Caller, Callee),
			ts.fn(Callee, CalleeFile, _),
			lintai.glob(CalleeFile, "src/shell/**").
	`+"`"+`)
	.report("violation")
	.message((row) => "pure calls shell " + row.CalleeFile);
`)
	// 2 import consumers (ts.imports_reach)
	writeTestFile(t, workspace, "lintai-rules/import-cycles.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("shared.import-cycles")
	.version(1)
	.program(dl`+"`"+`
		Decl src_file(File).
		src_file(File) :- ts.module_path(_, File), lintai.glob(File, "src/**").
		Decl violation(Module, From, To).
		violation(Module, From, To) :-
			src_file(From), src_file(To), From != To,
			ts.imports_reach(From, To), ts.imports_reach(To, From),
			ts.module_path(Module, From).
	`+"`"+`)
	.report("violation")
	.expectNonEmpty("ts.imports_reach")
	.message((row) => "cycle " + row.From + " -> " + row.To);
`)
	writeTestFile(t, workspace, "lintai-rules/import-domain-infra.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("shared.import-domain-infra")
	.version(1)
	.program(dl`+"`"+`
		Decl violation(Module, To).
		violation(Module, To) :-
			ts.module_path(Module, From),
			lintai.glob(From, "src/domain/**"),
			ts.imports_reach(From, To),
			lintai.glob(To, "src/infra/**").
	`+"`"+`)
	.report("violation")
	.message((row) => "domain imports infra " + row.To);
`)
	// 1 independent rule (uses neither calls_reach nor imports_reach)
	writeTestFile(t, workspace, "lintai-rules/independent-shell-fn.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("shared.independent-shell-fn")
	.version(1)
	.program(dl`+"`"+`
		Decl violation(Fn, Name).
		violation(Fn, Name) :-
			ts.fn(Fn, File, Name),
			lintai.glob(File, "src/shell/**").
	`+"`"+`)
	.report("violation")
	.message((row) => "shell fn " + row.Name);
`)
}

func TestSharedPreludeCallAndImportClosuresInWorkerPool(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeSharedTSWorkspace(t, workspace)
	writeSharedConsumerRulePack(t, workspace)
	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

	for _, workers := range []int{1, 4} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: workers}, typescript.New())
			var mu sync.Mutex
			sharedOrder := make([]string, 0)
			sharedCounts := make(map[string]int)
			collected := false
			session.hooks.beforeCollect = func() {
				mu.Lock()
				collected = true
				mu.Unlock()
			}
			session.hooks.beforeSharedEvaluation = func(id string) error {
				mu.Lock()
				defer mu.Unlock()
				if !collected {
					return fmt.Errorf("shared job %s ran before collection", id)
				}
				sharedOrder = append(sharedOrder, id)
				sharedCounts[id]++
				return nil
			}

			var report *TimingReport
			res, err := session.Check(WithTimingSink(context.Background(), func(r TimingReport) {
				report = &r
			}))
			if err != nil {
				t.Fatalf("Check failed: %v", err)
			}
			if len(res.Diagnostics) == 0 {
				t.Fatal("expected planted diagnostics")
			}
			wantUnitIDs := []string{
				"ts.calls/2",
				"ts.calls_reach/2",
				"ts.import_has_symbols/1",
				"ts.import_runtime/1",
				"ts.imports_reach/2",
				"ts.module_imports/2",
			}
			if len(sharedOrder) != len(wantUnitIDs) {
				t.Fatalf("shared execution counts = %+v (order=%v), want %d units", sharedCounts, sharedOrder, len(wantUnitIDs))
			}
			for _, id := range wantUnitIDs {
				if sharedCounts[id] != 1 {
					t.Fatalf("shared unit %s ran %d times, want 1 (all=%+v)", id, sharedCounts[id], sharedCounts)
				}
			}
			if report == nil || !report.Complete || report.Version != 2 || report.DispatchUS == nil {
				t.Fatalf("invalid timing report: %+v", report)
			}
			if len(report.Shared) != len(wantUnitIDs) {
				t.Fatalf("shared timings len = %d, want %d: %+v", len(report.Shared), len(wantUnitIDs), report.Shared)
			}

			sharedByID := make(map[string]SharedTiming, len(report.Shared))
			for i, entry := range report.Shared {
				if entry.ID != wantUnitIDs[i] {
					t.Fatalf("shared[%d].ID = %q, want %q", i, entry.ID, wantUnitIDs[i])
				}
				if entry.Status != TimingStatusCompleted {
					t.Fatalf("shared %s status = %q, want completed", entry.ID, entry.Status)
				}
				if entry.ElapsedUS == nil {
					t.Fatalf("shared entry %s missing elapsed_us", entry.ID)
				}
				sum := 0
				for _, p := range entry.Predicates {
					sum += p.Rows
				}
				if entry.Rows != sum {
					t.Fatalf("shared entry %s rows=%d, predicate sum=%d (%+v)", entry.ID, entry.Rows, sum, entry.Predicates)
				}
				sharedByID[entry.ID] = entry
			}

			wantCallConsumers := []string{"shared.call-core-infra", "shared.call-domain-sink", "shared.call-pure-shell"}
			for _, id := range []string{"ts.calls/2", "ts.calls_reach/2"} {
				if !reflect.DeepEqual(sharedByID[id].Consumers, wantCallConsumers) {
					t.Fatalf("%s consumers = %v, want %v", id, sharedByID[id].Consumers, wantCallConsumers)
				}
				if sharedByID[id].Rows == 0 {
					t.Fatalf("%s expected non-zero rows", id)
				}
			}
			wantImportConsumers := []string{"shared.import-cycles", "shared.import-domain-infra"}
			for _, id := range []string{"ts.import_has_symbols/1", "ts.import_runtime/1", "ts.module_imports/2", "ts.imports_reach/2"} {
				if !reflect.DeepEqual(sharedByID[id].Consumers, wantImportConsumers) {
					t.Fatalf("%s consumers = %v, want %v", id, sharedByID[id].Consumers, wantImportConsumers)
				}
			}

			byRule := make(map[string]RuleTiming, len(report.Rules))
			for _, r := range report.Rules {
				byRule[r.ID] = r
			}
			for _, id := range wantCallConsumers {
				rt := byRule[id]
				gotSharedIDs := map[string]bool{}
				for _, s := range rt.Strata {
					if s.Strategy == TimingStrategyShared {
						if s.ElapsedUS != nil {
							t.Fatalf("rule %s bad shared stratum: %+v", id, s)
						}
						gotSharedIDs[s.SharedID] = s.Recursive
					}
				}
				wantSharedRec := map[string]bool{
					"ts.calls/2":       false,
					"ts.calls_reach/2": true,
				}
				if !reflect.DeepEqual(gotSharedIDs, wantSharedRec) {
					t.Fatalf("rule %s shared strata = %+v, want %+v", id, gotSharedIDs, wantSharedRec)
				}
			}
			for _, id := range wantImportConsumers {
				rt := byRule[id]
				gotSharedIDs := map[string]bool{}
				for _, s := range rt.Strata {
					if s.Strategy == TimingStrategyShared {
						if s.ElapsedUS != nil {
							t.Fatalf("rule %s bad shared stratum: %+v", id, s)
						}
						gotSharedIDs[s.SharedID] = s.Recursive
					}
				}
				wantSharedRec := map[string]bool{
					"ts.import_has_symbols/1": false,
					"ts.import_runtime/1":     false,
					"ts.module_imports/2":     false,
					"ts.imports_reach/2":      true,
				}
				if !reflect.DeepEqual(gotSharedIDs, wantSharedRec) {
					t.Fatalf("rule %s shared strata = %+v, want %+v", id, gotSharedIDs, wantSharedRec)
				}
			}
			ind := byRule["shared.independent-shell-fn"]
			for _, s := range ind.Strata {
				if s.Strategy == TimingStrategyShared || s.SharedID != "" {
					t.Fatalf("independent rule unexpectedly used shared stratum: %+v", s)
				}
			}
		})
	}

	// Single consumer DOES execute demanded eligible catalog SCC units (consumers >= 1).
	singleWorkspace := t.TempDir()
	writeSharedTSWorkspace(t, singleWorkspace)
	writeTestFile(t, singleWorkspace, "lintai-rules/single-call.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("shared.single-call")
	.version(1)
	.program(dl`+"`"+`
		Decl violation(Caller).
		violation(Caller) :- ts.calls_reach(Caller, _).
	`+"`"+`)
	.report("violation")
	.message(() => "hit");
`)
	singleRoot := testpack.Build(t, repoRoot, singleWorkspace, "lintai-rules/*.ts")
	singleSession := openTestSession(t, Config{WorkspaceRoot: singleRoot, RuleWorkers: 1}, typescript.New())
	var singleReport *TimingReport
	if _, err := singleSession.Check(WithTimingSink(context.Background(), func(r TimingReport) {
		singleReport = &r
	})); err != nil {
		t.Fatal(err)
	}
	if singleReport == nil || len(singleReport.Shared) != 2 {
		t.Fatalf("single consumer should execute demanded catalog SCC units (calls, calls_reach): %+v", singleReport)
	}
	if singleReport.Shared[0].ID != "ts.calls/2" || singleReport.Shared[1].ID != "ts.calls_reach/2" {
		t.Fatalf("single consumer shared units = %+v", singleReport.Shared)
	}
	for _, entry := range singleReport.Shared {
		if entry.Status != TimingStatusCompleted || !reflect.DeepEqual(entry.Consumers, []string{"shared.single-call"}) {
			t.Fatalf("unexpected single consumer shared entry: %+v", entry)
		}
	}
}

func TestSharedPreludeFactLimitBudgetAccounting(t *testing.T) {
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
	// Exact chain: f0 -> f1 -> f2 -> f3
	// ts.calls = 3 rows, ts.calls_reach = 6 rows => exact shared closure size = 9 rows.
	writeTestFile(t, workspace, "src/chain.ts", `export function f3(x: number): number { return x; }
export function f2(x: number): number { return f3(x); }
export function f1(x: number): number { return f2(x); }
export function f0(x: number): number { return f1(x); }
`)

	// Rule A: derives 0 additional rows (impossible filter).
	writeTestFile(t, workspace, "lintai-rules/a-zero.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("budget.zero-extra")
	.version(1)
	.program(dl`+"`"+`
		Decl violation(Fn).
		violation(Fn) :- ts.calls_reach(Fn, _), ts.fn(Fn, _, "does_not_exist").
	`+"`"+`)
	.report("violation")
	.message(() => "none");
`)
	// Rule B: derives 1 additional row (f2 -> f3, single outgoing edge so no intermediate spike).
	writeTestFile(t, workspace, "lintai-rules/b-one.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("budget.one-extra")
	.version(1)
	.program(dl`+"`"+`
		Decl violation(Fn).
		violation(Fn) :- ts.fn(Fn, _, "f2"), ts.calls_reach(Fn, Callee), ts.fn(Callee, _, "f3").
	`+"`"+`)
	.report("violation")
	.message(() => "one");
`)
	// Rule C: derives 2 additional rows (f0 and f1 reaching f3).
	writeTestFile(t, workspace, "lintai-rules/c-two.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("budget.two-extra")
	.version(1)
	.program(dl`+"`"+`
		Decl violation(Fn).
		violation(Fn) :- ts.calls_reach(Fn, Callee), ts.fn(Fn, _, "f0"), ts.fn(Callee, _, "f3").
		violation(Fn) :- ts.calls_reach(Fn, Callee), ts.fn(Fn, _, "f1"), ts.fn(Callee, _, "f3").
	`+"`"+`)
	.report("violation")
	.message(() => "two");
`)
	// Rule D: independent rule deriving 1 row.
	writeTestFile(t, workspace, "lintai-rules/d-ind.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("budget.independent")
	.version(1)
	.program(dl`+"`"+`
		Decl violation(Fn).
		violation(Fn) :- ts.fn(Fn, _, "f3").
	`+"`"+`)
	.report("violation")
	.message(() => "ind");
`)
	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

	// First confirm the exact catalog SCC sizes: ts.calls/2 = 3, ts.calls_reach/2 = 6 => K = 9.
	var probe *TimingReport
	probeSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2}, typescript.New())
	if _, err := probeSession.Check(WithTimingSink(context.Background(), func(r TimingReport) { probe = &r })); err != nil {
		t.Fatal(err)
	}
	if probe == nil || len(probe.Shared) != 2 || probe.Shared[0].Rows != 3 || probe.Shared[1].Rows != 6 {
		t.Fatalf("expected 2 catalog SCC units (3 + 6 rows), got %+v", probe)
	}

	const K = 9

	// Case 1: FactLimit == K (catalogRows == effectiveLimit).
	// budget.zero-extra derives 9 + 0 = 9 <= 9 => PASSES via shared catalog stores.
	// budget.one-extra derives 9 + 1 = 10 > 9 => FAILS cumulative post-check.
	// budget.two-extra derives 9 + 2 = 11 > 9 => FAILS cumulative post-check.
	// budget.independent derives 1 <= 9 => PASSES.
	t.Run("limit_equals_shared_rows", func(t *testing.T) {
		session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2, FactLimit: K}, typescript.New())
		var rep *TimingReport
		res, err := session.Check(WithTimingSink(context.Background(), func(r TimingReport) { rep = &r }))
		if err != nil {
			t.Fatal(err)
		}
		byRule := diagnosticsByRule(res.Diagnostics)
		if len(byRule["budget.zero-extra"]) != 0 {
			t.Fatalf("zero-extra should pass with 0 findings when catalogRows == limit, got %+v", byRule["budget.zero-extra"])
		}
		assertFactLimitFailure(t, byRule["budget.one-extra"], "budget.one-extra")
		assertFactLimitFailure(t, byRule["budget.two-extra"], "budget.two-extra")
		if len(byRule["budget.independent"]) != 1 || byRule["budget.independent"][0].DiagnosticKind != diagnostics.KindArchitectureViolation {
			t.Fatalf("independent rule should pass, got %+v", byRule["budget.independent"])
		}
		for _, rt := range rep.Rules {
			if rt.ID == "budget.zero-extra" {
				if rt.Status != TimingStatusCompleted || rt.FallbackUS != nil {
					t.Fatalf("zero-extra timing = %+v", rt)
				}
				foundShared := false
				for _, s := range rt.Strata {
					if s.Strategy == TimingStrategyShared && s.SharedID == "ts.calls_reach/2" {
						foundShared = true
					}
				}
				if !foundShared {
					t.Fatalf("zero-extra should use shared catalog stores even when catalogRows == limit: %+v", rt)
				}
			}
			if rt.ID == "budget.one-extra" && rt.FallbackUS != nil {
				t.Fatalf("one-extra should fail cumulative post-check without private fallback: %+v", rt)
			}
		}
	})

	// Case 2: FactLimit == K + 1.
	// budget.zero-extra derives 9 + 0 <= 10 => PASSES via shared store.
	// budget.one-extra derives 9 + 1 <= 10 => PASSES via shared store.
	// budget.two-extra derives 9 + 2 = 11 > 10 => FAILS cumulative post-check.
	t.Run("limit_allows_one_extra_row", func(t *testing.T) {
		session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2, FactLimit: K + 1}, typescript.New())
		var rep *TimingReport
		res, err := session.Check(WithTimingSink(context.Background(), func(r TimingReport) { rep = &r }))
		if err != nil {
			t.Fatal(err)
		}
		byRule := diagnosticsByRule(res.Diagnostics)
		if len(byRule["budget.zero-extra"]) != 0 {
			t.Fatalf("zero-extra unexpected diagnostics: %+v", byRule["budget.zero-extra"])
		}
		if len(byRule["budget.one-extra"]) != 1 || byRule["budget.one-extra"][0].DiagnosticKind != diagnostics.KindArchitectureViolation {
			t.Fatalf("one-extra should pass with 1 violation, got %+v", byRule["budget.one-extra"])
		}
		assertFactLimitFailure(t, byRule["budget.two-extra"], "budget.two-extra")
		for _, rt := range rep.Rules {
			if rt.ID == "budget.one-extra" {
				foundShared := false
				for _, s := range rt.Strata {
					if s.Strategy == TimingStrategyShared && s.SharedID == "ts.calls_reach/2" {
						foundShared = true
					}
				}
				if !foundShared {
					t.Fatalf("one-extra should have used shared store: %+v", rt)
				}
			}
			if rt.ID == "budget.two-extra" {
				if rt.Status != TimingStatusFailed {
					t.Fatalf("two-extra should fail cumulative post-check: %+v", rt)
				}
			}
		}
	})

	// Case 3: FactLimit == K - 1 (8): each SCC unit passes individually (3 <= 8, 6 <= 8),
	// and consumers fail immediately in pre-private short-circuit (catalogRows 9 > 8).
	t.Run("limit_below_cumulative_catalog_rows", func(t *testing.T) {
		session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2, FactLimit: K - 1}, typescript.New())
		var evalRuns atomic.Int64
		session.hooks.beforeEvaluation = func() {
			evalRuns.Add(1)
		}
		var rep *TimingReport
		res, err := session.Check(WithTimingSink(context.Background(), func(r TimingReport) { rep = &r }))
		if err != nil {
			t.Fatal(err)
		}
		byRule := diagnosticsByRule(res.Diagnostics)
		assertFactLimitFailure(t, byRule["budget.zero-extra"], "budget.zero-extra")
		assertFactLimitFailure(t, byRule["budget.one-extra"], "budget.one-extra")
		assertFactLimitFailure(t, byRule["budget.two-extra"], "budget.two-extra")
		if len(byRule["budget.independent"]) != 1 || byRule["budget.independent"][0].DiagnosticKind != diagnostics.KindArchitectureViolation {
			t.Fatalf("independent rule should still pass: %+v", byRule["budget.independent"])
		}
		// Only budget.independent should have entered private Mangle evaluation; all 3 consumers short-circuited.
		if evalRuns.Load() != 1 {
			t.Fatalf("expected 1 private evaluation (independent rule only), got %d", evalRuns.Load())
		}
		if rep == nil || len(rep.Shared) != 2 || rep.Shared[0].Status != TimingStatusCompleted || rep.Shared[1].Status != TimingStatusCompleted {
			t.Fatalf("individual SCC units should succeed at limit 8: %+v", rep)
		}
	})

	// Case 4: FactLimit == 5 (below ts.calls_reach/2 = 6): ts.calls/2 succeeds, ts.calls_reach/2 fails,
	// partial store discarded, consumers fail without running private clauses.
	t.Run("limit_below_single_unit_rows", func(t *testing.T) {
		session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2, FactLimit: 5}, typescript.New())
		var rep *TimingReport
		res, err := session.Check(WithTimingSink(context.Background(), func(r TimingReport) { rep = &r }))
		if err != nil {
			t.Fatal(err)
		}
		byRule := diagnosticsByRule(res.Diagnostics)
		assertFactLimitFailure(t, byRule["budget.zero-extra"], "budget.zero-extra")
		assertFactLimitFailure(t, byRule["budget.one-extra"], "budget.one-extra")
		assertFactLimitFailure(t, byRule["budget.two-extra"], "budget.two-extra")
		if len(byRule["budget.independent"]) != 1 || byRule["budget.independent"][0].DiagnosticKind != diagnostics.KindArchitectureViolation {
			t.Fatalf("independent rule should still pass: %+v", byRule["budget.independent"])
		}
		if rep == nil || len(rep.Shared) != 2 {
			t.Fatalf("expected 2 shared entries, got %+v", rep)
		}
		if rep.Shared[0].ID != "ts.calls/2" || rep.Shared[0].Status != TimingStatusCompleted || rep.Shared[0].Rows != 3 {
			t.Fatalf("unexpected ts.calls/2 entry: %+v", rep.Shared[0])
		}
		if rep.Shared[1].ID != "ts.calls_reach/2" || rep.Shared[1].Status != TimingStatusFailed || rep.Shared[1].Rows != 0 {
			t.Fatalf("failed ts.calls_reach/2 must discard partial rows: %+v", rep.Shared[1])
		}
	})
}

func TestSharedPreludeIsolationOnDefinitionAndPrivateFact(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}

	// Part 1: Rule-local definitions with identical shapes/sizes (e.g., public_contains)
	// and rules with private facts() remain independent.
	workspace := t.TempDir()
	writeSharedTSWorkspace(t, workspace)
	writeTestFile(t, workspace, "lintai-rules/local-a.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("iso.local-a")
	.version(1)
	.facts(() => ({ allowed: [["src/infra/db.ts"]] }))
	.program(dl`+"`"+`
		Decl allowed(File) descr [extensional()].
		Decl public_contains(A, B).
		public_contains(A, B) :- ts.calls(A, B).
		public_contains(A, C) :- ts.calls(A, B), public_contains(B, C).
		Decl violation(Fn, File).
		violation(Fn, File) :- public_contains(Fn, Callee), ts.fn(Callee, File, _), allowed(File).
	`+"`"+`)
	.report("violation")
	.message((row) => "a:" + row.File);
`)
	writeTestFile(t, workspace, "lintai-rules/local-b.ts", `import { dl, rule } from "@lintai/sdk";
export default rule("iso.local-b")
	.version(1)
	.facts(() => ({ allowed: [["src/sink/log.ts"]] }))
	.program(dl`+"`"+`
		Decl allowed(File) descr [extensional()].
		Decl public_contains(A, B).
		public_contains(A, B) :- ts.calls(A, B).
		public_contains(A, C) :- ts.calls(A, B), public_contains(B, C).
		Decl violation(Fn, File).
		violation(Fn, File) :- public_contains(Fn, Callee), ts.fn(Callee, File, _), allowed(File).
	`+"`"+`)
	.report("violation")
	.message((row) => "b:" + row.File);
`)
	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")
	session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2}, typescript.New())
	var rep *TimingReport
	res, err := session.Check(WithTimingSink(context.Background(), func(r TimingReport) { rep = &r }))
	if err != nil {
		t.Fatal(err)
	}
	if rep == nil || len(rep.Shared) != 1 || rep.Shared[0].ID != "ts.calls/2" {
		t.Fatalf("only catalog ts.calls/2 may be shared (rule-local public_contains must never be shared): %+v", rep)
	}
	byRule := diagnosticsByRule(res.Diagnostics)
	for _, d := range byRule["iso.local-a"] {
		if !strings.Contains(d.Message, "src/infra/db.ts") {
			t.Fatalf("iso.local-a leaked foreign facts: %+v", d)
		}
	}
	for _, d := range byRule["iso.local-b"] {
		if !strings.Contains(d.Message, "src/sink/log.ts") {
			t.Fatalf("iso.local-b leaked foreign facts: %+v", d)
		}
	}
	if len(byRule["iso.local-a"]) == 0 || len(byRule["iso.local-b"]) == 0 {
		t.Fatalf("expected isolated findings for both rules: %+v", byRule)
	}

	// Part 2: Two producers with distinct namespaces ("ts" and "alt") keep separate shared jobs.
	twoProducers, err := bindProducers([]backend.Producer{
		typescript.New(typescript.Options{Namespace: "ts"}),
		typescript.New(typescript.Options{Namespace: "alt"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	makeNSJob := func(id, ns string) *ruleRecord {
		plan, perr := prepareProgram(
			twoProducers.sources, twoProducers.schemaDecls, twoProducers.namespaces,
			runtime.ProgramOutput{Text: fmt.Sprintf(`Decl v(A). v(A) :- %s.calls_reach(A, _).`, ns)},
			[]string{"v"}, nil, nil, nil,
		)
		if perr != nil {
			t.Fatal(perr)
		}
		return &ruleRecord{metadata: runtime.RuleMetadata{ID: id}, plan: plan}
	}
	spNS := planSharedEvaluations([]*ruleRecord{
		makeNSJob("ts-1", "ts"),
		makeNSJob("alt-1", "alt"),
		makeNSJob("ts-2", "ts"),
	}, twoProducers, "snap-ns", false, testHooks{})
	gotConsumers := make(map[string][]string, len(spNS.units))
	for _, u := range spNS.units {
		gotConsumers[u.unit.id] = u.consumerIDs
	}
	wantConsumers := map[string][]string{
		"ts.calls/2":        {"ts-1", "ts-2"},
		"ts.calls_reach/2":  {"ts-1", "ts-2"},
		"alt.calls/2":       {"alt-1"},
		"alt.calls_reach/2": {"alt-1"},
	}
	if !reflect.DeepEqual(gotConsumers, wantConsumers) {
		t.Fatalf("namespaces must not cross-share: got=%+v want=%+v", gotConsumers, wantConsumers)
	}
	if len(spNS.independentRules) != 0 {
		t.Fatalf("all 3 rules use catalog predicates, got independent=%v", spNS.independentRules)
	}
}

func TestSharedPreludeSourceChangeRefreshMatchesFreshSession(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeSharedTSWorkspace(t, workspace)
	writeSharedConsumerRulePack(t, workspace)
	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

	session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2, Explain: true}, typescript.New())
	before, err := session.RefreshAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(before.Files) == 0 {
		t.Fatal("expected analyzed files before edit")
	}

	// Edit source files: break the cycle and remove the pure->shell call, and add a new domain->infra direct call.
	if err := os.WriteFile(filepath.Join(root, "src/cycle/b.ts"), []byte("export function cycleB(n: number): number { return n + 1; }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src/pure/calc.ts"), []byte("export function pureCalc(x: number): number { return x * 2; }\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	refreshed, err := session.RefreshAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	freshSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2, Explain: true}, typescript.New())
	fresh, err := freshSession.RefreshAll(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(refreshed, fresh) {
		t.Fatalf("refreshed session after source change differs from fresh session:\nrefreshed: %+v\nfresh:     %+v", refreshed, fresh)
	}
	if refreshed.FactRevision == before.FactRevision {
		t.Fatal("expected fact revision to change after source edits")
	}
}

func TestSharedPreludeFailurePropagatesAndIsolatesOtherRules(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeSharedTSWorkspace(t, workspace)
	writeSharedConsumerRulePack(t, workspace)
	writeTestFile(t, workspace, "lintai-rules/call-stateful.ts", `import { dl, rule } from "@lintai/sdk";
let count = 0;
export default rule("shared.call-stateful")
	.version(1)
	.program(dl`+"`"+`
		Decl violation(Caller, CalleeFile).
		violation(Caller, CalleeFile) :-
			ts.fn(Caller, CallerFile, _),
			lintai.glob(CallerFile, "src/core/**"),
			ts.calls_reach(Caller, Callee),
			ts.fn(Callee, CalleeFile, _),
			lintai.glob(CalleeFile, "src/infra/**").
	`+"`"+`)
	.report("violation")
	.message((row) => { count++; return "n=" + count + ":" + row.CalleeFile; });
`)
	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

	refSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1, Explain: true}, typescript.New())
	refSession.hooks.disableSharedPrelude = true
	refRes, err := refSession.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	failSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 4, Explain: true}, typescript.New())
	failSession.hooks.beforeSharedEvaluation = func(id string) error {
		if id == "ts.calls_reach/2" {
			return errors.New("injected shared calls_reach failure")
		}
		return nil
	}
	var rep *TimingReport
	failRes, err := failSession.Check(WithTimingSink(context.Background(), func(r TimingReport) { rep = &r }))
	if err != nil {
		t.Fatal(err)
	}

	failByRule := diagnosticsByRule(failRes.Diagnostics)
	refByRule := diagnosticsByRule(refRes.Diagnostics)
	for _, callRuleID := range []string{"shared.call-core-infra", "shared.call-domain-sink", "shared.call-pure-shell", "shared.call-stateful"} {
		diags := failByRule[callRuleID]
		if len(diags) != 1 || diags[0].DiagnosticKind != diagnostics.KindRuleExecutionError || diags[0].Phase != "evaluation" || !strings.Contains(diags[0].Message, "injected shared calls_reach failure") {
			t.Fatalf("affected consumer %s should fail cleanly in evaluation phase, got %+v", callRuleID, diags)
		}
		if diags[0].Provenance.FactRevision == "" || len(diags[0].Provenance.ProducerNamespaces) == 0 || diags[0].Provenance.RuleVersion != 1 {
			t.Fatalf("affected consumer %s missing provenance: %+v", callRuleID, diags[0].Provenance)
		}
	}
	for _, okRuleID := range []string{"shared.import-cycles", "shared.import-domain-infra", "shared.independent-shell-fn"} {
		if !reflect.DeepEqual(failByRule[okRuleID], refByRule[okRuleID]) {
			t.Fatalf("unaffected rule %s diagnostics differ:\ngot:  %+v\nwant: %+v", okRuleID, failByRule[okRuleID], refByRule[okRuleID])
		}
	}

	if rep == nil || !rep.Complete || len(rep.Shared) != 6 {
		t.Fatalf("unexpected timing report: %+v", rep)
	}
	sharedByID := make(map[string]SharedTiming, len(rep.Shared))
	for _, s := range rep.Shared {
		sharedByID[s.ID] = s
	}
	if s := sharedByID["ts.calls_reach/2"]; s.Status != TimingStatusFailed || s.Rows != 0 || s.ElapsedUS == nil {
		t.Fatalf("failed shared unit should have status=failed, rows=0, non-nil elapsed_us: %+v", s)
	}
	if s := sharedByID["ts.imports_reach/2"]; s.Status != TimingStatusCompleted || s.Rows == 0 || s.ElapsedUS == nil {
		t.Fatalf("unrelated shared unit should succeed: %+v", s)
	}
	for _, rt := range rep.Rules {
		if strings.HasPrefix(rt.ID, "shared.call-") {
			if rt.Status != TimingStatusFailed || rt.ElapsedUS == nil || len(rt.Strata) != 0 {
				t.Fatalf("affected consumer %s bad timing: %+v", rt.ID, rt)
			}
		}
		if strings.HasPrefix(rt.ID, "shared.import-") {
			if rt.Status != TimingStatusCompleted {
				t.Fatalf("unaffected import consumer %s should complete: %+v", rt.ID, rt)
			}
			usedShared := false
			for _, s := range rt.Strata {
				if s.Strategy == TimingStrategyShared && s.SharedID == "ts.imports_reach/2" {
					usedShared = true
				}
			}
			if !usedShared {
				t.Fatalf("unaffected import consumer %s should still use shared store: %+v", rt.ID, rt)
			}
		}
	}
}

func TestSharedPreludeCancellationLeavesNoPartialStore(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeSharedTSWorkspace(t, workspace)
	writeSharedConsumerRulePack(t, workspace)
	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

	// Phase A: Cancel during the first shared job -> no consumer private fallback, incomplete report, no retained state.
	t.Run("cancel_during_shared_job", func(t *testing.T) {
		session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2}, typescript.New())
		ctx, cancel := context.WithCancel(context.Background())
		var ruleEvals atomic.Int64
		session.hooks.beforeSharedEvaluation = func(id string) error {
			cancel()
			return nil
		}
		session.hooks.beforeEvaluation = func() {
			ruleEvals.Add(1)
		}
		var rep *TimingReport
		_, err := session.Check(WithTimingSink(ctx, func(r TimingReport) { rep = &r }))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if ruleEvals.Load() != 0 {
			t.Fatalf("cancelled run should not start consumer fallback evaluations, got %d", ruleEvals.Load())
		}
		if rep == nil || rep.Complete {
			t.Fatalf("cancelled timing report must have complete=false: %+v", rep)
		}
		if session.currentFacts != nil || session.currentResult != nil {
			t.Fatal("cancelled check must not retain session facts or results")
		}
	})

	// Phase B: Shared jobs publish, then cancel during first rule evaluation -> no retained session state.
	t.Run("cancel_after_shared_publish", func(t *testing.T) {
		session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 1}, typescript.New())
		ctx, cancel := context.WithCancel(context.Background())
		session.hooks.beforeEvaluation = func() {
			cancel()
		}
		_, err := session.Check(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if session.currentFacts != nil || session.currentResult != nil {
			t.Fatal("cancelled check must not retain session facts or results")
		}
	})
}

func TestSharedPreludeOutputParityWithReferencePath(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeSharedTSWorkspace(t, workspace)
	writeSharedConsumerRulePack(t, workspace)
	root := testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

	// Seed a suppressions file with one matching allowance (with reason) and one stale unused allowance.
	suppPath := filepath.Join(t.TempDir(), "lintai-suppressions.json")
	seedSession := openTestSession(t, Config{
		WorkspaceRoot:        root,
		RuleWorkers:          1,
		SuppressionsLocation: suppPath,
	}, typescript.New())
	seedSession.hooks.disableSharedPrelude = true
	if _, err := seedSession.UpdateSuppressions(context.Background(), SuppressionUpdate{Rules: []string{"shared.call-core-infra"}}); err != nil {
		t.Fatal(err)
	}
	// Add a stale unused suppression for shared.call-pure-shell on a clean file (src/core/service.ts).
	rawSupp, err := os.ReadFile(suppPath)
	if err != nil {
		t.Fatal(err)
	}
	staleEntry := strings.Replace(string(rawSupp), `"entries": [`, `"entries": [{"file":"src/core/service.ts","rule":"shared.call-pure-shell","assertion":{"name":"violation","arity":2},"groups":[{"namespace":"ts","key":null,"reasons":[],"description":"stale","count":1}]},`, 1)
	if err := os.WriteFile(suppPath, []byte(staleEntry), 0o600); err != nil {
		t.Fatal(err)
	}

	run := func(workers int, disableShared bool) (Result, runInfo, executionEvidence) {
		t.Helper()
		cfg := Config{
			WorkspaceRoot:        root,
			RuleWorkers:          workers,
			Explain:              true,
			SuppressionsLocation: suppPath,
		}
		session := openTestSession(t, cfg, typescript.New())
		session.hooks.disableSharedPrelude = disableShared
		state, err := loadSuppressions(session.config, SuppressionUpdate{})
		if err != nil {
			t.Fatal(err)
		}
		res, info, evidence, err := session.analyzeWithEvidence(context.Background(), observe.Full, state, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := applySuppressions(session.config, SuppressionUpdate{}, state, info, evidence, &res); err != nil {
			t.Fatal(err)
		}
		return res, info, evidence
	}

	refRes, refInfo, refEvidence := run(1, true)
	if len(refRes.Diagnostics) == 0 || len(refRes.Suppressed) == 0 || len(refRes.UnusedSuppressions) == 0 {
		t.Fatalf("parity fixture must exercise violations, suppressions, and unused suppressions: diags=%d supp=%d unused=%d",
			len(refRes.Diagnostics), len(refRes.Suppressed), len(refRes.UnusedSuppressions))
	}
	for _, d := range refRes.Diagnostics {
		if d.DiagnosticKind == diagnostics.KindArchitectureViolation && len(d.Explanation) == 0 {
			t.Fatalf("expected non-empty explanation for %+v", d)
		}
	}

	for _, workers := range []int{1, 4} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			gotRes, gotInfo, gotEvidence := run(workers, false)
			if !reflect.DeepEqual(gotRes, refRes) {
				t.Fatalf("Result differs from reference (workers=%d):\ngot:  %+v\nwant: %+v", workers, gotRes, refRes)
			}
			if !reflect.DeepEqual(gotInfo.coverage, refInfo.coverage) {
				t.Fatalf("coverage differs: got=%+v want=%+v", gotInfo.coverage, refInfo.coverage)
			}
			if !reflect.DeepEqual(gotInfo.evaluated, refInfo.evaluated) {
				t.Fatalf("evaluated differs: got=%+v want=%+v", gotInfo.evaluated, refInfo.evaluated)
			}
			if !reflect.DeepEqual(gotInfo.completed, refInfo.completed) {
				t.Fatalf("completed differs: got=%+v want=%+v", gotInfo.completed, refInfo.completed)
			}
			if !reflect.DeepEqual(gotInfo.assertions, refInfo.assertions) {
				t.Fatalf("assertions differ: got=%+v want=%+v", gotInfo.assertions, refInfo.assertions)
			}
			if !reflect.DeepEqual(gotEvidence.findings, refEvidence.findings) {
				t.Fatalf("typed findings differ: got=%+v want=%+v", gotEvidence.findings, refEvidence.findings)
			}
		})
	}
}

func diagnosticsByRule(items []diagnostics.Diagnostic) map[string][]diagnostics.Diagnostic {
	out := make(map[string][]diagnostics.Diagnostic)
	for _, item := range items {
		out[item.RuleID] = append(out[item.RuleID], item)
	}
	return out
}

func assertFactLimitFailure(t *testing.T, items []diagnostics.Diagnostic, ruleID string) {
	t.Helper()
	if len(items) != 1 || items[0].DiagnosticKind != diagnostics.KindRuleExecutionError || items[0].Phase != "evaluation" || !strings.Contains(items[0].Message, "fact size limit") {
		t.Fatalf("%s expected evaluation fact size limit error, got %+v", ruleID, items)
	}
}

func TestSharedPreludeJoinOrderUsesSharedCounts(t *testing.T) {
	t.Run("shared_closure_reorders_after_tiny_and_populates_counts_without_timing", func(t *testing.T) {
		info, strata, predToStratum := analyzeSnippet(t, `
			Decl edge(A, B) descr [extensional()].
			Decl tiny(B) descr [extensional()].
			Decl reach(A, B).
			reach(A, B) :- edge(A, B).
			reach(A, C) :- edge(A, B), reach(B, C).
			Decl out(A, B).
			out(A, B) :- reach(A, B), tiny(B).
		`)
		edgeSym := ast.PredicateSym{Symbol: "edge", Arity: 2}
		tinySym := ast.PredicateSym{Symbol: "tiny", Arity: 1}
		reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}
		plan := &rulePlan{
			info:          info,
			strata:        strata,
			predToStratum: predToStratum,
			ruleFacts:     factstore.NewMultiIndexedArrayInMemoryStore(),
			basePredicates: map[ast.PredicateSym]struct{}{
				edgeSym: {},
				tinySym: {},
			},
		}
		baseCounts := map[ast.PredicateSym]int{
			edgeSym: 50,
			tinySym: 5,
		}

		// Without a shared input, reach is unsized so the order stays unchanged.
		privateCounts := collectKnownEDBCounts(plan, baseCounts)
		privatePlan := planJoinOrder(plan.info, plan.predToStratum, privateCounts)
		if privatePlan.changed {
			t.Fatalf("expected private plan without shared input to keep original order, got %v",
				clausePremiseStrings(findRuleClause(t, privatePlan.info, "out")))
		}
		if got := clausePremiseStrings(findRuleClause(t, privatePlan.info, "out")); !reflect.DeepEqual(got, []string{"reach(A,B)", "tiny(B)"}) {
			t.Fatalf("private premises = %v, want [reach(A,B) tiny(B)]", got)
		}

		sharedStore := factstore.NewMultiIndexedArrayInMemoryStore()
		for i := range 500 {
			sharedStore.Add(ast.NewAtom("reach", ast.String(fmt.Sprintf("a%d", i)), ast.String(fmt.Sprintf("b%d", i))))
		}
		baseStore := factstore.NewMultiIndexedArrayInMemoryStore()
		for i := range 5 {
			baseStore.Add(ast.NewAtom("tiny", ast.String(fmt.Sprintf("b%d", i))))
		}
		countingBase := newCountingReadStore(baseStore)
		countingShared := newCountingReadStore(sharedStore)
		sharedInput := consumerSharedInput{
			id:         "reach/2",
			store:      countingShared,
			predicates: map[ast.PredicateSym]struct{}{reachSym: {}},
			counts:     map[ast.PredicateSym]int{reachSym: 500},
		}
		if _, perr := plan.evaluate(countingBase, baseCounts, nil, nil, evalOptions{
			shared: []consumerSharedInput{sharedInput},
		}); perr != nil {
			t.Fatalf("plan.evaluate with shared input failed: %v", perr)
		}
		if len(countingBase.queries) != 1 || countingBase.queries[0].predicate != "tiny" || countingBase.queries[0].boundMask[0] {
			t.Fatalf("expected 1 unindexed scan of tiny, got %+v", countingBase.queries)
		}
		if len(countingShared.queries) != 5 {
			t.Fatalf("expected 5 indexed probes of shared reach, got %d (%+v)", len(countingShared.queries), countingShared.queries)
		}
		for i, q := range countingShared.queries {
			if q.predicate != "reach" || !reflect.DeepEqual(q.boundMask, []bool{false, true}) {
				t.Fatalf("reach query %d = %+v, want boundMask [false true]", i, q)
			}
		}
	})

	t.Run("zero_row_and_missing_shared_counts", func(t *testing.T) {
		info, strata, predToStratum := analyzeSnippet(t, `
			Decl edge(A, B) descr [extensional()].
			Decl scope(A, B) descr [extensional()].
			Decl reach(A, B).
			reach(A, B) :- edge(A, B).
			reach(A, C) :- edge(A, B), reach(B, C).
			Decl out(A, B).
			out(A, B) :- scope(A, B), reach(A, B).
		`)
		edgeSym := ast.PredicateSym{Symbol: "edge", Arity: 2}
		scopeSym := ast.PredicateSym{Symbol: "scope", Arity: 2}
		reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}
		plan := &rulePlan{
			info:          info,
			strata:        strata,
			predToStratum: predToStratum,
			ruleFacts:     factstore.NewMultiIndexedArrayInMemoryStore(),
			basePredicates: map[ast.PredicateSym]struct{}{
				edgeSym:  {},
				scopeSym: {},
			},
		}
		scopeRows := [][2]string{{"a0", "b0"}, {"a1", "b1"}}
		baseStore := factstore.NewMultiIndexedArrayInMemoryStore()
		for _, pair := range scopeRows {
			baseStore.Add(ast.NewAtom("scope", ast.String(pair[0]), ast.String(pair[1])))
		}
		baseCounts := map[ast.PredicateSym]int{
			edgeSym:  10,
			scopeSym: len(scopeRows),
		}

		cases := []struct {
			name             string
			sharedRows       [][2]string
			inputCounts      map[ast.PredicateSym]int
			wantSharedCount  int
			wantCountPresent bool
			wantReachFirst   bool
		}{
			{
				name:             "zero_row",
				inputCounts:      map[ast.PredicateSym]int{reachSym: 0},
				wantSharedCount:  0,
				wantCountPresent: true,
				wantReachFirst:   true,
			},
			{
				name:             "missing_count",
				sharedRows:       [][2]string{{"a0", "b0"}},
				inputCounts:      map[ast.PredicateSym]int{},
				wantCountPresent: false,
				wantReachFirst:   false,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				sharedStore := factstore.NewMultiIndexedArrayInMemoryStore()
				for _, pair := range tc.sharedRows {
					sharedStore.Add(ast.NewAtom("reach", ast.String(pair[0]), ast.String(pair[1])))
				}

				input := consumerSharedInput{
					id:         "reach/2",
					store:      sharedStore,
					predicates: map[ast.PredicateSym]struct{}{reachSym: {}},
					counts:     tc.inputCounts,
				}
				pruned, ok := pruneConsumerPlan(plan, []consumerSharedInput{input}, false)
				if !ok {
					t.Fatal("expected pruneConsumerPlan to succeed")
				}
				gotCount, exists := pruned.sharedCounts[reachSym]
				if exists != tc.wantCountPresent || (exists && gotCount != tc.wantSharedCount) {
					t.Fatalf("pruned.sharedCounts[reach/2] = (%d, %v), want (%d, %v)",
						gotCount, exists, tc.wantSharedCount, tc.wantCountPresent)
				}

				countingBase := newCountingReadStore(baseStore)
				countingShared := newCountingReadStore(sharedStore)
				input.store = countingShared
				// Reset queries right before Mangle runs so newRestrictedFactStore's
				// setup count scan on missing_count is excluded from join-order assertions.
				if _, perr := plan.evaluate(countingBase, baseCounts, nil, nil, evalOptions{
					shared: []consumerSharedInput{input},
					beforeEvaluation: func() {
						countingBase.lookups = 0
						countingBase.queries = nil
						countingShared.lookups = 0
						countingShared.queries = nil
					},
				}); perr != nil {
					t.Fatalf("plan.evaluate failed: %v", perr)
				}

				if tc.wantReachFirst {
					if len(countingShared.queries) != 1 || countingShared.queries[0].predicate != "reach" || !reflect.DeepEqual(countingShared.queries[0].boundMask, []bool{false, false}) || countingShared.queries[0].yieldCount != 0 {
						t.Fatalf("expected 1 empty unindexed scan of reach, got %+v", countingShared.queries)
					}
					if len(countingBase.queries) != 0 {
						t.Fatalf("expected 0 scans of scope after empty reach, got %+v", countingBase.queries)
					}
					return
				}

				if len(countingBase.queries) != 1 || countingBase.queries[0].predicate != "scope" || !reflect.DeepEqual(countingBase.queries[0].boundMask, []bool{false, false}) || countingBase.queries[0].yieldCount != len(scopeRows) {
					t.Fatalf("expected 1 unindexed scan of scope, got %+v", countingBase.queries)
				}
				if len(countingShared.queries) != len(scopeRows) {
					t.Fatalf("expected %d bound probes of reach after scope, got %+v", len(scopeRows), countingShared.queries)
				}
				for i, q := range countingShared.queries {
					if q.predicate != "reach" || !reflect.DeepEqual(q.boundMask, []bool{true, true}) {
						t.Fatalf("reach query %d = %+v, want boundMask [true true]", i, q)
					}
				}
			})
		}
	})
}

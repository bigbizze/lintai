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
			if sharedCounts["ts.calls_reach/2"] != 1 || sharedCounts["ts.imports_reach/2"] != 1 || len(sharedOrder) != 2 {
				t.Fatalf("shared execution counts = %+v (order=%v), want 1 each", sharedCounts, sharedOrder)
			}
			if report == nil || !report.Complete || report.DispatchUS == nil {
				t.Fatalf("invalid timing report: %+v", report)
			}
			if len(report.Shared) != 2 {
				t.Fatalf("shared timings len = %d, want 2: %+v", len(report.Shared), report.Shared)
			}

			callsShared := report.Shared[0]
			importsShared := report.Shared[1]
			if callsShared.ID != "ts.calls_reach/2" || importsShared.ID != "ts.imports_reach/2" {
				t.Fatalf("shared IDs = %q, %q", callsShared.ID, importsShared.ID)
			}
			wantCallConsumers := []string{"shared.call-core-infra", "shared.call-domain-sink", "shared.call-pure-shell"}
			if !reflect.DeepEqual(callsShared.Consumers, wantCallConsumers) {
				t.Fatalf("call consumers = %v, want %v", callsShared.Consumers, wantCallConsumers)
			}
			wantImportConsumers := []string{"shared.import-cycles", "shared.import-domain-infra"}
			if !reflect.DeepEqual(importsShared.Consumers, wantImportConsumers) {
				t.Fatalf("import consumers = %v, want %v", importsShared.Consumers, wantImportConsumers)
			}
			for _, entry := range report.Shared {
				if entry.ElapsedUS == nil {
					t.Fatalf("shared entry %s missing elapsed_us", entry.ID)
				}
				sum := 0
				for _, p := range entry.Predicates {
					sum += p.Rows
				}
				if entry.Rows != sum || entry.Rows == 0 {
					t.Fatalf("shared entry %s rows=%d, predicate sum=%d (%+v)", entry.ID, entry.Rows, sum, entry.Predicates)
				}
			}

			byRule := make(map[string]RuleTiming, len(report.Rules))
			for _, r := range report.Rules {
				byRule[r.ID] = r
			}
			for _, id := range wantCallConsumers {
				rt := byRule[id]
				var sharedPreds []PredicateTiming
				for _, s := range rt.Strata {
					if s.Strategy == TimingStrategyShared {
						if s.SharedID != "ts.calls_reach/2" || s.ElapsedUS != nil {
							t.Fatalf("rule %s bad shared stratum: %+v", id, s)
						}
						sharedPreds = append(sharedPreds, s.Predicates...)
					}
				}
				sortPredicateTimings(sharedPreds)
				if !reflect.DeepEqual(sharedPreds, callsShared.Predicates) {
					t.Fatalf("rule %s shared predicates = %+v, want %+v", id, sharedPreds, callsShared.Predicates)
				}
			}
			for _, id := range wantImportConsumers {
				rt := byRule[id]
				var sharedPreds []PredicateTiming
				for _, s := range rt.Strata {
					if s.Strategy == TimingStrategyShared {
						if s.SharedID != "ts.imports_reach/2" || s.ElapsedUS != nil {
							t.Fatalf("rule %s bad shared stratum: %+v", id, s)
						}
						sharedPreds = append(sharedPreds, s.Predicates...)
					}
				}
				sortPredicateTimings(sharedPreds)
				if !reflect.DeepEqual(sharedPreds, importsShared.Predicates) {
					t.Fatalf("rule %s shared predicates = %+v, want %+v", id, sharedPreds, importsShared.Predicates)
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

	// Single consumer must NOT trigger sharing.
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
	if singleReport == nil || len(singleReport.Shared) != 0 {
		t.Fatalf("single consumer should not share: %+v", singleReport)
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

	// First confirm the exact shared closure size K = 9.
	var probe *TimingReport
	probeSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2}, typescript.New())
	if _, err := probeSession.Check(WithTimingSink(context.Background(), func(r TimingReport) { probe = &r })); err != nil {
		t.Fatal(err)
	}
	if probe == nil || len(probe.Shared) != 1 || probe.Shared[0].Rows != 9 {
		t.Fatalf("expected 1 shared job with 9 rows, got %+v", probe)
	}

	const K = 9

	// Case 1: FactLimit == K (remaining budget == 0 <= 0 -> evaluates privately from outset).
	// budget.zero-extra derives 9 + 0 = 9 <= 9 => PASSES.
	// budget.one-extra derives 9 + 1 = 10 > 9 => FAILS privately.
	// budget.two-extra derives 9 + 2 = 11 > 9 => FAILS privately.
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
			t.Fatalf("zero-extra should pass with 0 findings when shared rows == limit, got %+v", byRule["budget.zero-extra"])
		}
		assertFactLimitFailure(t, byRule["budget.one-extra"], "budget.one-extra")
		assertFactLimitFailure(t, byRule["budget.two-extra"], "budget.two-extra")
		if len(byRule["budget.independent"]) != 1 || byRule["budget.independent"][0].DiagnosticKind != diagnostics.KindArchitectureViolation {
			t.Fatalf("independent rule should pass, got %+v", byRule["budget.independent"])
		}
		// Consumers with remaining budget <= 0 must evaluate privately from the outset (no shared stratum).
		for _, rt := range rep.Rules {
			if rt.ID == "budget.zero-extra" {
				if rt.Status != TimingStatusCompleted || rt.FallbackUS != nil {
					t.Fatalf("zero-extra timing = %+v", rt)
				}
				for _, s := range rt.Strata {
					if s.Strategy == TimingStrategyShared {
						t.Fatalf("zero-extra should have evaluated privately when remaining budget <= 0: %+v", rt)
					}
				}
			}
		}

		// With join reordering disabled, verify failing consumers with remaining budget <= 0
		// evaluate privately from the outset without any fallback retry.
		noReorderSession := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2, FactLimit: K}, typescript.New())
		noReorderSession.hooks.disableJoinReorder = true
		var noReorderRep *TimingReport
		noReorderRes, err := noReorderSession.Check(WithTimingSink(context.Background(), func(r TimingReport) { noReorderRep = &r }))
		if err != nil {
			t.Fatal(err)
		}
		noReorderByRule := diagnosticsByRule(noReorderRes.Diagnostics)
		assertFactLimitFailure(t, noReorderByRule["budget.one-extra"], "budget.one-extra")
		for _, rt := range noReorderRep.Rules {
			if rt.ID == "budget.one-extra" && rt.FallbackUS != nil {
				t.Fatalf("one-extra should evaluate privately from outset without fallback retry: %+v", rt)
			}
		}
	})

	// Case 2: FactLimit == K + 1 (remaining budget == 1 > 0 -> uses shared store).
	// budget.zero-extra derives 0 <= 1 => PASSES via shared store.
	// budget.one-extra derives 1 <= 1 => PASSES via shared store.
	// budget.two-extra derives 2 > 1 => hits limit, single fallback to private, FAILS.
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
				if rt.Status != TimingStatusFailed || rt.FallbackUS == nil {
					t.Fatalf("two-extra should record single bounded fallback on limit error: %+v", rt)
				}
			}
		}
	})

	// Case 3: FactLimit == K - 1 (shared job itself exceeds limit, falls back to private).
	t.Run("limit_below_shared_rows", func(t *testing.T) {
		session := openTestSession(t, Config{WorkspaceRoot: root, RuleWorkers: 2, FactLimit: K - 1}, typescript.New())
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
		if rep == nil || len(rep.Shared) != 1 || rep.Shared[0].Rows != 0 {
			t.Fatalf("failed shared job must discard partial rows: %+v", rep)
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
	if rep == nil || len(rep.Shared) != 0 {
		t.Fatalf("rule-local public_contains must never be shared: %+v", rep)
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
	}, twoProducers, testHooks{})
	if len(spNS.jobs) != 1 || spNS.jobs[0].id != "ts.calls_reach/2" || !reflect.DeepEqual(spNS.jobs[0].consumerIDs, []string{"ts-1", "ts-2"}) {
		t.Fatalf("namespaces must not cross-share: %+v", spNS.jobs)
	}
	if !reflect.DeepEqual(spNS.independentRules, []int{1}) {
		t.Fatalf("alt-1 should be independent: %v", spNS.independentRules)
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

func TestSharedPreludeFailureFallsBackToPrivateAndIsolatesOtherRules(t *testing.T) {
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeSharedTSWorkspace(t, workspace)
	writeSharedConsumerRulePack(t, workspace)
	// Add a stateful-message call consumer to prove callbacks are never repeated on shared failure.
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

	if !reflect.DeepEqual(failRes.Diagnostics, refRes.Diagnostics) {
		t.Fatalf("shared failure fallback diagnostics differ from reference:\ngot:  %+v\nwant: %+v", failRes.Diagnostics, refRes.Diagnostics)
	}
	if rep == nil || !rep.Complete || len(rep.Shared) != 2 {
		t.Fatalf("unexpected timing report: %+v", rep)
	}
	if rep.Shared[0].ID != "ts.calls_reach/2" || rep.Shared[0].Rows != 0 || rep.Shared[0].ElapsedUS == nil {
		t.Fatalf("failed shared job should discard rows and retain elapsed_us: %+v", rep.Shared[0])
	}
	if rep.Shared[1].ID != "ts.imports_reach/2" || rep.Shared[1].Rows == 0 || rep.Shared[1].ElapsedUS == nil {
		t.Fatalf("unrelated shared job should succeed: %+v", rep.Shared[1])
	}
	for _, rt := range rep.Rules {
		if strings.HasPrefix(rt.ID, "shared.call-") {
			for _, s := range rt.Strata {
				if s.Strategy == TimingStrategyShared {
					t.Fatalf("affected consumer %s should have run privately: %+v", rt.ID, rt)
				}
			}
		}
		if strings.HasPrefix(rt.ID, "shared.import-") {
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

		// Without a shared input, reach is unsized so the order stays unchanged (row 11).
		privateCounts := collectKnownEDBCounts(plan, baseCounts)
		privatePlan := planJoinOrder(plan.info, plan.predToStratum, privateCounts)
		if privatePlan.changed {
			t.Fatalf("expected private plan without shared input to keep original order, got %v",
				clausePremiseStrings(findRuleClause(t, privatePlan.info, "out")))
		}
		if got := clausePremiseStrings(findRuleClause(t, privatePlan.info, "out")); !reflect.DeepEqual(got, []string{"reach(A,B)", "tiny(B)"}) {
			t.Fatalf("private premises = %v, want [reach(A,B) tiny(B)]", got)
		}

		// With a shared input supplying reach with 500 rows and withTiming=false,
		// sharedCounts is populated and the planner reorders tiny(B) first.
		sharedStore := factstore.NewMultiIndexedArrayInMemoryStore()
		for i := range 500 {
			sharedStore.Add(ast.NewAtom("reach", ast.String(fmt.Sprintf("a%d", i)), ast.String(fmt.Sprintf("b%d", i))))
		}
		sharedInput := consumerSharedInput{
			id:         "reach/2",
			store:      sharedStore,
			predicates: map[ast.PredicateSym]struct{}{reachSym: {}},
			counts:     map[ast.PredicateSym]int{reachSym: 500},
		}
		pruned, ok := pruneConsumerPlan(plan, []consumerSharedInput{sharedInput}, DefaultFactLimit, false)
		if !ok {
			t.Fatal("expected pruneConsumerPlan to succeed")
		}
		if got, exists := pruned.sharedCounts[reachSym]; !exists || got != 500 {
			t.Fatalf("pruned.sharedCounts[reach/2] = (%d, %v), want (500, true)", got, exists)
		}

		knownCounts := collectKnownEDBCounts(plan, baseCounts)
		for sym, rows := range pruned.sharedCounts {
			knownCounts[sym] = rows
		}
		sharedPlan := planJoinOrder(pruned.info, pruned.predToStratum, knownCounts)
		if !sharedPlan.changed {
			t.Fatal("expected shared plan to reorder tiny(B) before reach(A, B)")
		}
		if got := clausePremiseStrings(findRuleClause(t, sharedPlan.info, "out")); !reflect.DeepEqual(got, []string{"tiny(B)", "reach(A,B)"}) {
			t.Fatalf("shared premises = %v, want [tiny(B) reach(A,B)]", got)
		}

		// Exercise rulePlan.evaluate with timing disabled to verify it merges
		// pruned.sharedCounts into knownCounts and executes tiny(B) before reach(A, B).
		baseStore := factstore.NewMultiIndexedArrayInMemoryStore()
		for i := range 5 {
			baseStore.Add(ast.NewAtom("tiny", ast.String(fmt.Sprintf("b%d", i))))
		}
		countingBase := newCountingReadStore(baseStore)
		countingShared := newCountingReadStore(sharedStore)
		sharedInput.store = countingShared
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

	t.Run("zero_row_shared_relation_moves_to_front", func(t *testing.T) {
		info, strata, predToStratum := analyzeSnippet(t, `
			Decl edge(A, B) descr [extensional()].
			Decl raw_scope(A, B) descr [extensional()].
			Decl scope(A, B).
			scope(A, B) :- raw_scope(A, B).
			Decl reach(A, B).
			reach(A, B) :- edge(A, B).
			reach(A, C) :- edge(A, B), reach(B, C).
			Decl out(A, B).
			out(A, B) :- scope(A, B), reach(A, B).
		`)
		reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}
		plan := &rulePlan{
			info:          info,
			strata:        strata,
			predToStratum: predToStratum,
		}
		baseCounts := map[ast.PredicateSym]int{
			{Symbol: "edge", Arity: 2}:      10,
			{Symbol: "raw_scope", Arity: 2}: 10,
		}
		input := consumerSharedInput{
			id:         "reach/2",
			store:      factstore.NewMultiIndexedArrayInMemoryStore(),
			predicates: map[ast.PredicateSym]struct{}{reachSym: {}},
			counts:     map[ast.PredicateSym]int{reachSym: 0},
		}
		pruned, ok := pruneConsumerPlan(plan, []consumerSharedInput{input}, DefaultFactLimit, false)
		if !ok {
			t.Fatal("expected pruneConsumerPlan to succeed")
		}
		if got, exists := pruned.sharedCounts[reachSym]; !exists || got != 0 {
			t.Fatalf("pruned.sharedCounts[reach/2] = (%d, %v), want (0, true)", got, exists)
		}
		knownCounts := collectKnownEDBCounts(plan, baseCounts)
		for sym, rows := range pruned.sharedCounts {
			knownCounts[sym] = rows
		}
		planned := planJoinOrder(pruned.info, pruned.predToStratum, knownCounts)
		if !planned.changed {
			t.Fatal("expected 0-row shared relation to move to front")
		}
		if got := clausePremiseStrings(findRuleClause(t, planned.info, "out")); !reflect.DeepEqual(got, []string{"reach(A,B)", "scope(A,B)"}) {
			t.Fatalf("premises = %v, want [reach(A,B) scope(A,B)]", got)
		}
	})

	t.Run("missing_shared_count_remains_unsized", func(t *testing.T) {
		info, strata, predToStratum := analyzeSnippet(t, `
			Decl edge(A, B) descr [extensional()].
			Decl raw_scope(A, B) descr [extensional()].
			Decl scope(A, B).
			scope(A, B) :- raw_scope(A, B).
			Decl reach(A, B).
			reach(A, B) :- edge(A, B).
			reach(A, C) :- edge(A, B), reach(B, C).
			Decl out(A, B).
			out(A, B) :- scope(A, B), reach(A, B).
		`)
		reachSym := ast.PredicateSym{Symbol: "reach", Arity: 2}
		plan := &rulePlan{
			info:          info,
			strata:        strata,
			predToStratum: predToStratum,
		}
		baseCounts := map[ast.PredicateSym]int{
			{Symbol: "edge", Arity: 2}:      10,
			{Symbol: "raw_scope", Arity: 2}: 10,
		}
		input := consumerSharedInput{
			id:         "reach/2",
			store:      factstore.NewMultiIndexedArrayInMemoryStore(),
			predicates: map[ast.PredicateSym]struct{}{reachSym: {}},
			counts:     map[ast.PredicateSym]int{},
		}
		pruned, ok := pruneConsumerPlan(plan, []consumerSharedInput{input}, DefaultFactLimit, false)
		if !ok {
			t.Fatal("expected pruneConsumerPlan to succeed")
		}
		if _, exists := pruned.sharedCounts[reachSym]; exists {
			t.Fatalf("missing key in input.counts must not appear in pruned.sharedCounts: %+v", pruned.sharedCounts)
		}
		knownCounts := collectKnownEDBCounts(plan, baseCounts)
		for sym, rows := range pruned.sharedCounts {
			knownCounts[sym] = rows
		}
		if _, exists := knownCounts[reachSym]; exists {
			t.Fatalf("shared predicate missing from sharedCounts must not default to 0 in knownCounts: %+v", knownCounts)
		}
		planned := planJoinOrder(pruned.info, pruned.predToStratum, knownCounts)
		if planned.changed {
			t.Fatalf("expected unsized shared relation not to move ahead of scope(A, B), got %v",
				clausePremiseStrings(findRuleClause(t, planned.info, "out")))
		}
		if got := clausePremiseStrings(findRuleClause(t, planned.info, "out")); !reflect.DeepEqual(got, []string{"scope(A,B)", "reach(A,B)"}) {
			t.Fatalf("premises = %v, want [scope(A,B) reach(A,B)]", got)
		}
	})
}

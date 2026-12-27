# Lintai evaluation performance and timing reports

**Status** — Implementation proposal, 16 December 2026

**Baseline** — Profiled at `8ab6c7d` (Go 1.27.3, mangle-go v0.7.0). Re-baseline at `ed1eedc` (`main`, including PR #45 type facts) before stage 2.

## 1. Objective

Make the cost of a check visible in one invocation. Reduce the work required to evaluate rules on the same source files, with the same policy. A rule author must be able to identify an expensive join or recursive relation without running each rule in a separate process.

Deliver three engine stages in order, plus author-facing support for recursive rules.

1. Add `lintai check --timings` and a reproducible baseline, including a `GOGC` measurement.
2. Order safe joins using base relation sizes, variable connectivity and Mangle's index behavior. Measure recursive atom order in `backend/typescript/prelude.mg`.
3. Compute identical producer prelude relations once per analysis in the worker pool, gated on stage 1 measurements.
4. Address all-pairs recursive patterns through documentation, a program-analysis warning and an `@lintai/sdk/ts` propagation helper instead of an automatic query rewrite.

Keep the expected gains distinct:

- **Unmodified rule pack (engine stages 1–3).** Improves join order (Rule A, Rule B), prelude recursion order (`backend/typescript/prelude.mg`) and duplicated prelude closures (`ts.calls_reach`, `ts.imports_reach`) with no consumer rule edits.
- **Consumer rule updates (section 7).** The three type rules (Rule C, Rule D, Rule E — 26.9 of 59.4 CPU seconds in the trial, 23.6 CPU seconds saved) improve only when the consumer repository owner edits those rules to the propagation form, optionally using the `@lintai/sdk/ts` helper.

Cross-process caching, incremental evaluation across edits, a general Datalog optimizer, automatic demand-driven recursion and changes to the TypeScript vocabulary are outside this proposal.

## 2. Evidence and current behavior

The installed 0.11.3 binary came from `b7e9a43`. Only documentation changed between that commit and the baseline. A temporary Go build overlay added CPU profile labels, evaluation statistics and a pass to count derived rows. The locked check on a private consumer workspace analyzed 661 files with 27 rules. It took 51.54 s elapsed and peaked at 2,599,192 KiB RSS under concurrent machine load.

| Profile measurement | Sampled CPU seconds |
| --- | ---: |
| Whole process | 140.05 |
| Rule jobs, including instrumentation | 93.5 |
| Mangle evaluation within those jobs | 89.70 |
| Shared fact collection | 15.2 |
| Background garbage collection | 29.02 |

The measurements overlap. In particular, evaluation is part of the rule jobs. The cost of a rule run alone includes extraction and cannot establish its contribution to a full check.

The following experiment changed five rules in a temporary copy. Original and trial rules ran on one 666-file snapshot with five added fixture files, one rule worker and `GOMAXPROCS=4`. All eight planted diagnostics matched after normalizing rule IDs. Six existing fixture cases also passed.

| Rule | Original CPU s | Trial CPU s | Change tested |
| --- | ---: | ---: | --- |
| Rule A | 25.66 | 7.52 | Start at shell scopes and join ambient uses first |
| Rule B | 6.80 | 1.75 | Start with reachable pairs before testing the reverse edge |
| Rule C | 9.80 | 0.99 | Propagate the presence of `any` to parent types |
| Rule D | 7.33 | 1.71 | Propagate forbidden type identities to parents |
| Rule E | 9.80 | 0.62 | Propagate capability and application names to parents |
| **Five jobs** | **59.39** | **12.59** | **79% less sampled CPU for these jobs** |

These are rule rewrite results. They establish opportunities for the engine. They do not predict a whole-check speedup or prove equivalence for arbitrary programs.

### Where work is shared today

- `engine/catalog.go` selects the producer prelude dependencies of each program. `ruleRelationDemand` in `engine/preparation.go` unions the planned base predicates. `engine/engine.go` collects the resulting snapshot before dispatching jobs.
- `internal/tsgo/lintaiapi/relation_operations.go` selects groups of semantic operations. A request for `ts.site_owner` can activate calls and function references even without an explicit request for those relations. `facts/builder.go` discards unrequested rows. Keep this selection and the single collection path. No per-rule extraction or second TypeScript walk.
- `rulePlan.evaluate` in `engine/program.go` creates a private derived store for each job. In the full profile, three jobs each computed 57,530 `ts.calls_reach` rows (4.32 s, 2.91 s and 1.84 s elapsed) and two each computed 47,674 `ts.imports_reach` rows (3.36 s and 2.83 s elapsed). Those wall times overlapped under parallel execution, so stage 1 measurements on the new baseline must confirm the savings before stage 3. Equal counts alone do not establish that relations are interchangeable.
- `runEvaluation` discards the statistics returned by `EvalStratifiedProgramWithStats`. Mangle times each stratum, a group of predicates evaluated together. Several mutually recursive predicates can share one duration.

## 3. Execution contract

Keep the validated logical program and its original dependency set immutable. Use a separate execution plan for each analysis. Retained plans may contain reusable structural information, never prior row counts, selected data-dependent orders, mutable stores or timing records. Recompute choices from the current snapshot. The same rules and facts must produce the same decisions across worker counts and map iteration orders.

Preserve validation before optimization, including integrity checks, unsafe negation, rule declarations and loading errors. Preserve the base demand, fact revision, coverage, eligible anchors, typed rows, report and configuration assertions, `expectNonEmpty`, message order, suppressions and warning/error classification. Never skip a rule because an estimate predicts an empty result. Keep the existing rule-local failure and cancellation behavior.

Keep the logical program for proof generation. Because stages 1–3 keep all logical relations available, `--explain` uses the existing proof path. Compare complete explanations with the reference evaluator. Do not expose generated predicates in findings or proofs.

### Limits and errors

`--fact-limit` is a per-rule resource bound included in the locked policy. Mangle also bounds intermediate solutions and delta stores. Reordering a join can change whether an intermediate reaches that bound.

- Keep all guards active. Apply them to the work of the selected plan. A cheaper plan can complete where an abandoned intermediate previously exceeded the limit. Document this effect in `docs/api.md` and include an explicit before/after limit case in the implementation report.
- Charge a shared relation to every consumer as if that consumer had evaluated it privately, once per distinct dependency. A cache hit cannot grant extra budget. Adding a shared read store to `MergedStore` raises Mangle's `store.EstimateFactCount()` baseline rather than charging those rows to the consumer, so lintai must subtract the consumer's distinct shared rows from its remaining budget before calling `runEvaluation`. Because `runEvaluation` resets any `factLimit <= 0` to `DefaultFactLimit` (5,000,000) — and Mangle fails only when created facts strictly exceed the limit — a remaining budget of zero or less means sharing cannot preserve the consumer's exact limit check. Evaluate that consumer privately from the outset instead of failing immediately or passing `<= 0` to `runEvaluation`.
- If sharing cannot preserve a consumer's limit checks, evaluate privately from the outset. If an optimized evaluation hits a limit, discard the attempt and run the original bounded plan once in a fresh private store. Use that result, including its original error if it fails. Perform this fallback before reporting. Do not repeat JavaScript callbacks, reporting or suppression writes. Do not retry cancellation, integrity failures or unrelated errors.
- Only a complete evaluation may supply diagnostics or suppression coverage. Never publish partial relations. Keep the configured limit, lock format, rule pack and approval inputs unchanged.

## 4. Stage 1 — Timing report

Add a boolean `--timings` in `cmd/lintai/main.go` on the existing check path, including the implicit check command. Support text and JSON diagnostics, locked checks, explanations and suppression operations. Leave other commands and the server protocol unchanged.

```sh
lintai check --rules-lock lintai-rules.lock.json --json --timings >diagnostics.json 2>check.log
```

Emit one line on stderr beginning with `lintai: timings ` followed by a compact JSON object. Keep warnings and the existing `LINTAI_EXTRACT_TIMING=1` line separate. Emit the report after the engine operation returns, including when a rule failed. If execution stops before the engine operation begins, retain the existing error alone. Never change stdout, diagnostic ordering, exit status or approval state because of timing collection.

### Report version 1

Use monotonic elapsed time in integer microseconds. Include the following fields. Present empty collections as arrays. Use `null` for unavailable measurements and zero for completed measurements below timer resolution.

| Field | Meaning |
| --- | --- |
| `version`, `complete`, `total_us` | Schema version 1, whether execution finished all scheduled work, and elapsed time around the engine operation, excluding CLI setup and output |
| `prepare_us`, `collect_us`, `dispatch_us` | Rule preparation through demand calculation, producer collection through indexing, and dispatch through worker completion (including shared jobs in stage 3) |
| `base` | One entry per requested predicate with qualified `name`, `arity` and stored `rows`, including zero rows |
| `rules` | One entry per planned job with `id`, `path`, `status` (completed, failed or cancelled), `elapsed_us`, `evaluation_us` and `strata` |
| `rules[].strata` | Execution-ordered entries with `predicates` (name, arity and rows), `elapsed_us`, `strategy` (original, reordered or shared) and optional `shared_id` (present when `strategy` is `shared`, matching an entry in `shared[].id`) |
| `shared` | Initially empty. Stage 3 adds one entry per shared computation with `id`, `predicates`, `consumers`, `rows` and `elapsed_us` |

Measure a job from worker pickup through reporting and messages. Measure evaluation around the evaluator call. Distinguish a completed run with findings or rule errors from cancellation. Pre-dispatch failures remain in diagnostics. On an evaluator error Mangle can return empty statistics. Retain the outer duration, use an empty stratum list and mark the job failed if the final attempt failed. On a bounded retry, include both attempts in `evaluation_us`, set `fallback_us` to the duration of the reference attempt and report the final attempt's strata. Omit `fallback_us` otherwise.

For example, the following job spent 31 ms evaluating two mutually recursive predicates and 1 ms on other job work.

```json
{
  "id": "example.reach",
  "path": "rules/reach.ts",
  "status": "completed",
  "elapsed_us": 32000,
  "evaluation_us": 31000,
  "strata": [{
    "predicates": [
      {"name": "reachable", "arity": 2, "rows": 120},
      {"name": "via", "arity": 2, "rows": 45}
    ],
    "elapsed_us": 30700,
    "strategy": "original"
  }]
}
```

Use the existing base counts. `MultiIndexedArrayInMemoryStore` exposes only a total count, so when `--timings` is enabled, wrap each job's derived `FactStore` to count successful `Add` calls per predicate. Exclude Mangle's internal generated predicates (`ast.InternalPredicateSuffix`, `"__tmp"`, created for transform clauses) from those counts so generated predicates are never exposed. This gives exact derived row counts with no post-evaluation scan. Never divide a stratum's duration among its predicates or assign a shared extraction duration to each base. Parallel job times overlap. Describe the distinction between elapsed time and CPU samples in the CLI documentation.

Collect data in an operation-local recorder, with one writer per job slot. Merge after workers stop. Sort rules by ID and path, predicates by name and arity, and shared entries and consumers by stable identity. Keep timing data out of diagnostics, session publication, configuration identities, digests and caches. With the flag off, add no fact traversal, synchronization per tuple or retained timing state. Keep raw tuples, source text and rule options out of the report.

## 5. Stage 2 — Join order

Plan after collection, using the current base relation counts and variable connectivity. Evaluation runs as a single `EvalStratifiedProgramWithStats` call, so derived cardinalities from earlier strata are not available during planning; base counts and connectivity are sufficient for both target cases.

Work on analyzed clauses. Do not rewrite source strings. Mangle evaluates positive atoms in written order and only splits transform clauses after analysis. Select a deterministic order for ordinary positive relational atoms with variables and constants:

- Match the cost model to `MultiIndexedArrayInMemoryStore.GetFacts` using only per-predicate base row counts and variable connectivity. The store indexes every argument position, but a lookup uses only the **first** non-variable argument, and Mangle's index maps are unexported so per-position distinct counts are not available. Treat a lookup as indexed when at least one argument is bound (noting that Mangle probes on the first bound position), prefer indexed lookups over full scans, and use base row counts and connectivity to rank candidates. That requires no extra memory during base store construction and handles both target cases.
- Prefer selective starting relations, then indexed lookups with bound arguments. Avoid a Cartesian product when a connected premise can bind the same variables first. Break ties by original position. Retain the original order when costs are unknown and no structural improvement is evident.
- Treat producer base relations, `facts()` relations, predicates with initial facts and shared prelude relations as sized (given exact row counts at planning time; shared prelude relations take their exact row counts from the shared result when a consumer uses a pruned plan, and a shared predicate absent from those counts remains unsized rather than zero). Every other rule-derived relation is unsized.
- At tier 3 (when no unused atom shares a bound variable and none is a sized empty relation), keep an unsized earliest-written atom in place rather than reordering by arity or promoting a sized atom; when the earliest-written atom is sized, pick the sized atom with the lowest estimated cost.
- For a clause whose first atom is unsized, apply the start override to restart from a later sized atom only when its estimated cost is at most one tenth of an earlier sized atom's estimated cost in the greedy order (a tenfold ratio, `estCost * 10 <= maxEDBCost`).
- Re-place `NegAtom` and `Ineq` premises after moving positive atoms. Mangle's analysis already delays each `NegAtom` and `Ineq` until after the atom that binds its variables, and fixes that placement in the analyzed clause. The planner must re-place each one after the positive atoms that bind all its input variables.
- Preserve wildcard and repeated-variable semantics. Keep binding equalities, functions, external predicates including globs, aggregates, transforms and temporal operations in their original evaluation context. Treat unsupported or potentially error-producing operations as barriers. Start with nonrecursive clauses.

### Recursive atom order in `prelude.mg`

Mangle's `makeSingleDeltaRule` leaves the delta atom in its written position. Every recursive clause in `backend/typescript/prelude.mg` currently puts the base or edge atom first (for example `calls(A, B), calls_reach(B, C)`), so each semi-naive round scans the full base relation before probing the delta. Test moving the recursive atom first in `prelude.mg` as a separate hand edit measured with stage 1, and keep it only if the benchmark shows a clear win.

Two required cases use the following logical patterns.

- **Ambient use.** Bind a site from a small use relation and filter its source before looking up its file and reachable modules. The full check had 156 ambient uses and 77,361 sites. In the paired trial the final join fell from 16.54 s to 1.19 ms elapsed.
- **Cycles.** For `source(A), source(B), A != B, reach(A, B), reach(B, A)`, bind the pair through reachability before generating independent combinations of sources. Keep both directed findings for a two-node cycle and exclude self-pairs.

Verify the actual premise order used by Mangle. An altered plan that is reordered again before execution does not satisfy this stage.

## 6. Stage 3 — Shared prelude evaluation

Decide whether to ship this stage from stage 1's clean measurements of duplicated prelude closures on the `ed1eedc` baseline.

Start with the complete producer-defined dependency graphs of `ts.calls_reach` and `ts.imports_reach`. Include their required lower strata, including the stratified import filters. Only share when at least two plans need the same complete computation. Determine eligibility from validated producer ownership, exact definitions and transitive dependencies, namespace, predicate arity, evaluator settings and the current assembled snapshot.

Exclude rule-local definitions, `facts()`, private initial facts, callbacks and any dependency with rule-specific input. Equal names, counts or hashes of displayed rows are insufficient. In particular, private `public_contains` relations remain independent even when both have the same size.

Schedule eligible shared computations as jobs in the existing worker pool, with consumer jobs waiting on the shared results they need. Do not run shared work serially before dispatch. To prevent deadlock in a fixed-size worker pool (including `--rule-workers 1`), enqueue work in strict order:

1. Shared computation jobs, in topological order of their dependencies.
2. Independent rule jobs that use no shared result.
3. Consumer rule jobs.

With this queue order, a consumer only waits on a shared job that was already dequeued and started (or completed) before it. `MergedStore` already takes a list of read-only stores and the base store is already read concurrently, so expose each completed shared store as an immutable read-only store containing only the predicates the consumer originally needed. Remove duplicate evaluation of those clauses in the consumer's physical plan. Keep each rule's private writable store and original coverage.

Enforce the limit accounting from section 3: subtract the consumer's distinct shared rows from its remaining `factLimit`. If the remaining budget is `<= 0`, evaluate that consumer privately from the outset instead of using the shared store or failing immediately. Count shared time once in `shared`, and refer to it by `shared_id` from consumer strata with `elapsed_us: null`. On a shared computation failure, discard the incomplete result and send affected consumers directly to their original private plans unless cancelled. Unrelated jobs can still complete.

Release all new stores at the end of the analysis, including errors and cancellation. Never extend the lifetime of the existing producer snapshot or persist a derived cache across refreshes.

## 7. Recursive all-pairs patterns (authoring support, not an engine rewrite)

Do not build automatic demand-driven recursive rewriting now. In the trial experiment, the three type rules (Rule C, Rule D, Rule E) accounted for 23.6 of the 46.8 CPU seconds saved, and each is a two-line rule edit that matches the propagation form already used in `backend/typescript/prelude.mg` (`type_reaches_unresolved`):

```text
holds_any(T) :- ts.type_kind(T, /any).
holds_any(T) :- public_child(T, C), holds_any(C).
```

Automatic rewriting for two recursive shapes is a partial Datalog optimizer that requires proving semantic equivalence for every use, adds a separate `--explain` path, and changes fact-limit outcomes. Instead, ship three low-risk improvements:

1. **Documentation.** Add a performance section to `docs/rule-design.md` explaining why all-pairs closures (`type_contains`, unrestricted `scoped_reach`) are expensive and showing root-seeded and target-propagated alternatives.
2. **Program-analysis warning.** Warn when a rule defines or uses an unrestricted binary closure and filters only one side across all uses:
   - **Closure definition.** A binary IDB predicate `R(A, B)` whose stratum consists of a base clause `R(A, B) :- Edge(A, B)` (with optional guards on the edge) and a linear recursive clause `R(A, C) :- Edge(A, B), R(B, C)` or `R(A, C) :- R(A, B), Edge(B, C)` without restricting the starting or ending node set inside the recursive definition.
   - **One-sided filter across all uses.** Every external reference to `R(X, Y)` (in other clauses, reported predicates, configuration reports, `expectNonEmpty` or negations) either restricts only one argument to a subset (for example `root(X), R(X, Y)` or `R(X, Y), target(Y)`) or projects out the unrestricted side (for example `holds(X) :- R(X, Y), target(Y)`), with no external use requiring the unrestricted all-pairs relation.
   - **Delivery surface.** Emit the warning in `engine.Result.Warnings`, not as a diagnostic. `lintai check` prints `result.Warnings` to stderr without changing the exit code (`cmd/lintai/main.go:668`), `lintai serve` logs them via `Server.logWarnings` (`server/server.go:300`), and `lintai test-rules` reports them separately without failing a passing suite. A false positive costs a warning, never a wrong verdict.
3. **SDK helper.** Add a helper in `@lintai/sdk/ts` that emits the target-propagation form so rule authors do not copy the all-pairs `type_contains` pattern.

Revisit automatic demand-driven evaluation only if a consumer has rules it cannot edit.

## 8. Verification and delivery

Use self-contained generated workloads in this repository. The private consumer checkout and temporary profile files are optional corroboration. Keep an internal reference execution path for differential tests. Do not add a user-facing optimizer switch.

| Check | Required evidence |
| --- | --- |
| Timing isolation | Compare stdout bytes, diagnostics, status, lock and suppression effects with timing on and off. Verify exact derived row counts from the wrapped store with no scan and with Mangle's `__tmp` internal predicates excluded. Include a failed rule, an empty result, a multi-predicate stratum and parallel jobs. Parse the prefixed line independently of warnings. |
| Join work | Count intermediate candidates or indexed lookups on a sparse graph of increasing size. Verify `NegAtom`/`Ineq` re-placement after reordering and first-bound-column index preference using base row counts and connectivity. The cycle query must avoid enumerating all source pairs. Adding unrelated sites must not multiply ambient join work by the number of reachable pairs. |
| Sharing | With three call consumers and two import consumers, observe one completed computation per eligible closure executed inside the worker pool, including with `--rule-workers 1` (no deadlock). Verify shared rows are subtracted from consumer fact budgets and that a remaining budget `<= 0` falls back to private evaluation (passing when shared rows equal the limit with no extra derived rows, and failing privately when exceeded). Alter a definition or private fact and verify isolation. Change a source, refresh and compare with a fresh session. |
| Recursive authoring support | Test the program-analysis warning on all-pairs-then-filter rules and clean propagation rules, verifying delivery via `result.Warnings` with no exit-code change. Test the `@lintai/sdk/ts` propagation helper on cycles, hidden properties and multiple reasons. |
| Failures | Exercise a low fact limit (including when shared rows equal or exceed the consumer's budget and trigger private evaluation), a failing shared dependency, cancellation and a message error. Verify unaffected rules still report, no partial store survives and no callback or write is repeated. |
| Output parity | Use clean and planted violations. Compare full ordered diagnostics, locations, identities, configuration pointers, explanations, fact revision, coverage and suppression decisions with one and multiple workers. |

Re-baseline on `ed1eedc` before stage 2. As part of the baseline, measure `GOGC=200` and `GOGC=400` against default `GOGC` (no code changes) because background GC used 29 of 140 CPU seconds in the initial profile. For each stage, run the same unmodified rule pack and source snapshot in alternating baseline and candidate order. Use at least five measured pairs after warm-up, with fixed Go version, hardware, worker count and `GOMAXPROCS`. Separate fresh checks from session refreshes. Report median process CPU (user plus system), elapsed time, peak RSS, allocations, input sizes and work counts. Measure normal runs with timing off and report timing overhead separately. Use CPU profiles to explain regressions. Keep hardware-dependent timing thresholds out of unit tests.

Ship a stage only after its structural checks pass and measured work falls on its target workload. Investigate regressions in CPU or peak memory on unaffected workloads before enabling it. Report engine-stage results on the unmodified rule pack separately from the consumer rule-rewrite results (which require consumer repository edits). Document the CLI and resource semantics in `docs/api.md`, add a worked timing example in `docs/examples.md`, add recursive rule guidance in `docs/rule-design.md`, and run the existing Go verification commands.

```sh
go test ./...
go test -race -count=1 ./engine/... ./backend/... ./server/...
```

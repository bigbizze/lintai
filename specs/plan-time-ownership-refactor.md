# Plan-Time Predicate Ownership and Evaluation Core Refactor

**Status:** Proposed follow-up specification, 22 December 2026
**Repository:** `bigbizze/lintai`
**Intended location:** `specs/plan-time-ownership-refactor.md`
**Prerequisites:** PR #56 (Track 2: `RoutedFactStore` and `FunDeps` rejection, reference commit `2d0f657`) and PR #57 (Track 3: catalog-SCC sharing, all-rule `--fact-limit`, `--timings` v2, reference commit `412ef55`) merged onto `main`, along with their pre-merge fixes.
**Scope:** Internal refactor under `engine/` only. No user-visible behavior changes, no CLI/JSON/`--timings` schema changes, and no edits under `internal/tsgo/internal/`. Internal API backwards compatibility is not required.

---

## 1. Objective and Starting Point

Move predicate ownership, rule-versus-catalog partitioning, and static validation from evaluation time to plan time (`prepareProgram`), couple row counts with routed read-only stores, and unify the duplicated stratified evaluation loop shared by catalog SCC units and rules.

This specification is self-contained. It requires access to the repository, not to a prior review or conversation.

Start from `main` after PR #56 and PR #57 have merged and record that commit as your baseline. Source locations and symbol names below refer to PR #57 head `412ef55` as the concrete reference point; line numbers may shift slightly after pre-merge fixes on #56 and #57.

---

## 2. Problem Statement and Verified Code Evidence

PR #56 introduced `RoutedFactStore` with exclusive per-predicate ownership, and PR #57 generalized sharing from two allowlisted closures to an immutable catalog SCC graph (`catalogGraph`). Because Track 3 preserved the earlier boundary where `prepareProgram` does not know about `catalogGraph`, the engine currently splits each rule plan apart and re-validates static invariants on every evaluation.

### 2.1 Rule/catalog split is computed at evaluation time instead of plan time

- `bindProducers` builds an immutable `*catalogGraph` once per session (`engine/catalog.go:142`) and stores it on `producerCatalog.graph`.
- `prepareProgram` (`engine/program.go:116-211`) does not take `*catalogGraph`. It merges `catalogForRule` with the rule unit and runs `mangleanalysis.Analyze` and `mangleanalysis.Stratify` on the combined program.
- On every evaluation run:
  1. `planSharedEvaluations` (`engine/shared_prelude.go:403-495`) scans every clause and premise of every rule's `info.Rules` plus `expectSyms` to rediscover direct catalog unit demand, then closes that set transitively over `unit.unitDeps`.
  2. `rulePlan.evaluate` calls `pruneConsumerPlan` (`engine/program.go:291`, `engine/shared_prelude.go:724-884`) to partition logical strata into shared versus private, strip shared-head clauses, construct a pruned `ProgramInfo` + `physStrata` + `physPredToStratum`, and assemble `mergedStratumMeta`.
- `pruneConsumerPlan` contains three `return false` defensive guards (`:757-759`, `:797-799`, `:843-868`). If any fires, `rulePlan.evaluate` silently falls back to evaluating the full unsplit catalog privately with `catalogRows = 0` (`engine/program.go:282-309`). This contradicts `docs/api.md:351` (which states there is no fallback to private evaluation). None of the three guards can fire on a valid prepared plan:
  - A rule cannot define a clause for a catalog predicate (`checkReservedPredicates`, `engine/program.go:952-988`).
  - `catalogForRule` includes the full dependency closure (`engine/catalog.go:461-479`), so every rule stratum is either all catalog (one SCC unit) or all rule.
  - Direct demand in `planSharedEvaluations` uses the same premise scan as `pruneConsumerPlan:843-868`.
- The same premise-predicate switch (`ast.Atom` / `ast.NegAtom`) is written three times in `engine/shared_prelude.go` (`:157-171`, `:440-453`, `:845-854`), and recursive-stratum detection is written three times (`engine/shared_prelude.go:146,189-191`, `:769,780-782`, and `engine/timings.go:187-204`).

### 2.2 Ownership checks are repeated at evaluation time

- `prepareProgram` already rejects rule clause heads targeting `basePredicates` or `ruleFactCounts` (`engine/program.go:196-204`, plus `info.InitialFacts` once the #56 pre-merge bug fix lands).
- `routedReadSet.validateProgram` (`engine/routed_store.go:148-158`) repeats the head check on every evaluation at three call sites: `engine/program.go:274`, `engine/program.go:298`, and `engine/shared_prelude.go:666`.
- `routedReadSet.addOne` returns a duplicate-owner error checked at `engine/program.go:270`, `engine/program.go:294`, and `engine/shared_prelude.go:659`.
- All evaluation-time failures in `rulePlan.evaluate` return phase `"program_analysis"` (`engine/program.go:271,275,295,299`), confirming they are planning checks running during evaluation.
- In `engine/routed_store_test.go:324-341`, `TestRoutedFactStorePlanningRejectsWritesToRoutedPredicates` has to forge a `rulePlan` literal by hand to reach `validateProgram` because `prepareProgram` cannot produce a violating plan.

### 2.3 Row counts travel outside the routed read set

- `routedReadSet` maps `ast.PredicateSym -> factstore.ReadOnlyFactStore` and tracks only the sum `readOnlyTotal` (`engine/routed_store.go:106-109`). It computes each per-predicate count, adds it to `readOnlyTotal`, and discards it, returning a separate `perPred` map (`:111-121`).
- Callers juggle parallel count maps across `factCounts`, `ruleFactCounts`, `baseCounts`, `knownCounts`, `catalogUnitRun.counts`, `consumerSharedInput.counts`, `prunedConsumerPlan.sharedCounts`, and `predCounts`.
- `collectKnownEDBCounts` (`engine/join_order.go:74-86`) rescans `ruleFacts` using `GetFacts` even though `plan.ruleFactCounts` already has those counts.
- `RoutedFactStore` has nil guards (`engine/routed_store.go:24-26, 29-31, 37-39, 42-44, 52-54, 59-61, 74-76, 87, 130`) that silently treat a nil store as an empty relation. No production caller passes a nil writable store, and treating a nil read-only store as empty is hazardous because a prematurely released dependency store would silently make a negated premise succeed instead of failing.

### 2.4 Duplicated evaluation core and string-based fact-limit classification

- `runCatalogUnit` (`engine/shared_prelude.go:584-722`) and `rulePlan.evaluate` (`engine/program.go:267-393`) run the same stratified evaluation procedure: resolve default `FactLimit`, build routed read set, plan join order, create attempt store, run Mangle, retry once in written order on a fact-limit error, enforce cumulative row budget, and collect row counts.
- Default `FactLimit` fallback (`<= 0 -> DefaultFactLimit`) is repeated in three places (`engine/shared_prelude.go:647-650`, `engine/program.go:277-280`, `engine/program.go:502-504`).
- The two copies already diverge:
  - `runCatalogUnit` checks `rawDerived.EstimateFactCount() > effectiveLimit` inside `evalAttempt` (`engine/shared_prelude.go:683-687`), so exceeding the final row count triggers a pointless retry in written order (`:692-694`). A catalog unit has no transforms (`:149`) and no internal predicates (`:121`), so its final row count cannot change under clause reordering.
  - `rulePlan.evaluate` checks the total budget after the retry decision (`engine/program.go:371-376`), which is the right place.
- `isFactLimitError` (`engine/program.go:263-265`) classifies limit errors by matching the `"fact size limit reached"` prefix. Three lintai-originated checks synthesize errors with that exact prefix (`engine/program.go:319`, `engine/program.go:374`, `engine/shared_prelude.go:685`) only so the prefix test matches.

### 2.5 Unbounded global `catalogGraphCache`

- `catalogGraphCache` (`engine/shared_prelude.go:34-48`) is a process-global `sync.Map` with no eviction.
- `bindProducers` runs once per `engine.Open` (`engine/engine.go:146`), and the session owns `producers.graph`. In CLI runs `engine.Open` runs once per process, so the global cache never hits; in a long-lived `lintai serve` process it retains entries forever and is keyed on full `catalogIdentity` (which includes producer configuration, not just schema/prelude text).

---

## 3. Target Design

Implement the refactor in four parts. All four are internal to `engine/` and preserve external behavior.

### 3.1 Part 1: Plan-Time Ownership and Static Rule/Catalog Split

1. **Remove `catalogGraphCache`.**
   - Delete `catalogGraphCache` and `getOrBuildCatalogGraph` (`engine/shared_prelude.go:34-48`).
   - Call `buildCatalogGraph(sourceUnits, schemaDecls)` directly in `bindProducers` (`engine/catalog.go:142`).
   - Remove the pointer-identity assertion in `engine/catalog_scc_test.go:123-134` (the behavioral sharing test right after it at `:136-169` remains).
   - Note: `generatedRulePlanKey` (`engine/program.go:213-260`) already hashes `producers.identity`, so cached `rulePlan` entries stay aligned with the session's `producers.graph`.

2. **Pass `*catalogGraph` into `prepareProgram`.**
   - Add `graph *catalogGraph` to `prepareProgram` (`engine/program.go:116`) and update its callers (`engine/preparation.go:127`, `evaluateProgram`, and tests). A `nil` or empty graph means no shared units.
   - Extract one helper, e.g. `premisePredicate(premise ast.BaseTerm) (ast.PredicateSym, bool)`, to replace the three duplicated `ast.Atom` / `ast.NegAtom` switches in `engine/shared_prelude.go`.

3. **Compute the static rule/catalog split once inside `prepareProgram`.**
   Store the static split on `rulePlan` alongside the logical plan:
   ```go
   type plannedStratumMeta struct {
       shared       bool
       sharedUnitID string
       recursive    bool
       predicates   []ast.PredicateSym // sorted non-internal predicates when shared == true
       physIdx      int                // index into privateStrata when shared == false
   }

   type privateRulePlan struct {
       info               *mangleanalysis.ProgramInfo
       strata             []mangleanalysis.Nodeset
       predToStratum      map[ast.PredicateSym]int
       recursiveStrata    map[int]bool
       stratumLayout      []plannedStratumMeta
       directUnitIDs      []string // sorted
       transitiveUnitIDs  []string // topological or sorted; used for budget & explain
       sharedPredicates   map[ast.PredicateSym]struct{}
   }
   ```
   - Compute `directUnitIDs` from non-shared rule clauses (`info.Rules` where head is not in `graph.predToUnit`) and `expectSyms`.
   - If `len(directUnitIDs) > 0`:
     - Close `transitiveUnitIDs` upward through `unit.unitDeps`.
     - Collect `sharedPredicates` for all units in `transitiveUnitIDs` that appear in `info.IdbPredicates`.
     - Partition `strata` into shared strata and `privateStrata`, building `privatePredToStratum` and `stratumLayout`.
     - **Fail at `program_analysis` (do not fall back)** if any logical stratum mixes shared and private predicates, or mixes two distinct unit IDs, or if any private clause premise / `expectSym` references a predicate in `sharedPredicates` whose unit is not in `directUnitIDs`.
     - Build `privateInfo` by copying `info`, removing `sharedPredicates` from `IdbPredicates`, adding `sharedPredicates` to `EdbPredicates`, and filtering out clauses whose head is in `sharedPredicates`.
     - Precompute `privateRecursiveStrata := computeRecursiveStrata(privateInfo, privateStrata, privatePredToStratum)`.
   - Keep the logical `plan.info`, `plan.strata`, `plan.predToStratum` on `rulePlan`. They are still required for:
     - `--explain` (`explain(plan.info, store, atom)` at `engine/program.go:487`),
     - `analyzeAllPairsClosures` (`engine/program.go:205`),
     - `hooks.disableSharedPrelude` (the parity test oracle that evaluates the unsplit logical plan).

4. **Simplify `planSharedEvaluations` and `rulePlan.evaluate`.**
   - `planSharedEvaluations` (`engine/shared_prelude.go:403-495`) reads `rule.plan.private.directUnitIDs` and `rule.plan.private.transitiveUnitIDs` directly instead of scanning clauses and recomputing transitive closure.
   - Delete `pruneConsumerPlan` (`engine/shared_prelude.go:724-884`) and `prunedConsumerPlan`.
   - In `rulePlan.evaluate`, when `plan.private != nil` and `len(options.shared) > 0` (i.e. sharing is active and not disabled by `hooks.disableSharedPrelude`):
     - Attach the received shared stores directly to the read set (checking that every required direct unit store is non-nil; return an internal evaluation error if a dependency store is unexpectedly nil rather than silently falling back).
     - Sum `catalogRows` across all transitive unit inputs.
     - Execute `plan.private.info`, `plan.private.strata`, `plan.private.predToStratum`.
     - If `options.timing != nil`, populate `StratumTiming` from `plan.private.stratumLayout` using the runtime per-predicate row counts from `options.shared` (no per-evaluation stratum partitioning).
   - Delete the silent private fallback path (`usedShared` fallback when pruning fails). The only unshared execution path for a rule with catalog dependencies is when `hooks.disableSharedPrelude` is true (or `options.shared == nil` in direct unit tests calling `plan.evaluate` without a scheduler).

5. **Remove evaluation-time `validateProgram`.**
   - Delete `routedReadSet.validateProgram` (`engine/routed_store.go:148-158`) and its three call sites (`engine/program.go:274`, `:298`; `engine/shared_prelude.go:666`).
   - Ensure `prepareProgram` validates both `info.Rules` heads and `info.InitialFacts` predicates against `basePredicates` and `ruleFactCounts`.
   - Update `TestRoutedFactStorePlanningRejectsWritesToRoutedPredicates` (`engine/routed_store_test.go`) to invoke `prepareProgram` directly (covering base rule head, base initial fact, and `facts()` rule head) rather than forging a `rulePlan` struct literal.

### 3.2 Part 2: Store-Coupled Row Counts in `routedReadSet`

1. **Store `{store, rows}` per routed predicate.**
   ```go
   type routedRelation struct {
       store factstore.ReadOnlyFactStore
       rows  int
   }

   type routedReadSet struct {
       readOnly      map[ast.PredicateSym]routedRelation
       readOnlyTotal int
   }
   ```
   - Provide clean registration helpers, e.g. `addSource(store factstore.ReadOnlyFactStore, preds map[ast.PredicateSym]struct{}, counts map[ast.PredicateSym]int) error` (or `addOne`), and a method `knownCounts() map[ast.PredicateSym]int` (or `rows(pred) (int, bool)`).
   - Keep `readOnlyTotal` maintained in O(1) from `routedRelation.rows` and passed to `RoutedFactStore.readOnlyTotal`. Although Mangle v0.7.0 cancels any constant starting estimate (`totalFactLimit = store.EstimateFactCount() + createdFactLimit`), keeping `readOnlyTotal` preserves Track 2 section 4 contract 4 (`EstimateFactCount() == readOnlyTotal + writable.EstimateFactCount()`) and its parity tests at zero runtime cost.
   - Remove the second return value `perPred` from `newRoutedReadSet`.
   - Remove the `baseCounts` and `sharedCounts` intermediate maps in `rulePlan.evaluate` and the duplicate count-copying in `runCatalogUnit` (`engine/shared_prelude.go:659-663`).
   - Update `collectKnownEDBCounts` (`engine/join_order.go:60-93`) to read known counts from `routedReadSet` (which already holds `base`, `ruleFactCounts`, and shared unit counts), eliminating the redundant `GetFacts` scan of `ruleFacts` at `engine/join_order.go:74-86`. Preserve the `info.InitialFacts` count increment (`engine/join_order.go:87-91`).

2. **Remove silent nil-store fallbacks in `RoutedFactStore`.**
   - Remove nil checks on `s.writable` and `ro` in `engine/routed_store.go` (`:24-26, 29-31, 37-39, 42-44, 52-54, 59-61, 74-76, 87, 130`). `routedReadSet.store(writable)` requires a non-nil `writable`, and `addOne` / `addSource` must reject a `nil` `store` with an error (or callers must check before registering).
   - Specifically, in `runCatalogUnit` (`engine/shared_prelude.go:653-665`), check `depStore := dep.loadStore(); if depStore == nil { fail(...); return }` so a prematurely released dependency store can never be misread as an empty relation.
   - Simplify `ListPredicates` (`engine/routed_store.go:80-97`): check `_, ok := s.readOnly[pred]` directly when appending from `s.writable.ListPredicates()` instead of allocating a separate `seen` map.

### 3.3 Part 3: Unified Evaluation Core and Typed Fact-Limit Error

1. **Typed fact-limit error.**
   - Define an internal error type:
     ```go
     type factLimitKind uint8

     const (
         factLimitIntermediate factLimitKind = iota + 1
         factLimitTotal
     )

     type factLimitError struct {
         kind  factLimitKind
         msg   string
     }
     ```
   - Implement `Error() string` returning `e.msg` (preserving the exact `"fact size limit reached ..."` message format so user-visible diagnostics do not change).
   - At the single Mangle boundary in `runEvaluation` (`engine/program.go:495-521`), convert Mangle's fact-limit error into `*factLimitError` (use `factLimitIntermediate` for Mangle's limit errors so written-order retry behavior is preserved for Mangle-raised limits; or distinguish intermediate vs. total if Mangle's error text distinguishes them, and verify with a test before narrowing retry behavior).
   - Construct `&factLimitError{kind: factLimitTotal, msg: fmt.Sprintf("fact size limit reached %d > %d", ...)}` for lintai's pre-private and post-evaluation total-row checks.
   - Replace `isFactLimitError(err)` string-prefix checks with `errors.As` on `*factLimitError`.

2. **One shared stratified evaluation helper.**
   - Extract a single helper (for example `evalStratifiedWithRetry`) called by both `runCatalogUnit` and `rulePlan.evaluate`:
     - Inputs: `ctx context.Context` (may be nil for direct `evaluateProgram` calls), `info`, `strata`, `predToStratum`, `reads routedReadSet`, `initialFacts []ast.Atom`, `factLimit int`, `priorRows int`, `disableJoinReorder bool`, `countRows bool`, `beforeEvaluation func()`.
     - Steps:
       1. Normalize `effectiveLimit` once (`<= 0 -> DefaultFactLimit`).
       2. Check `priorRows > effectiveLimit` before allocating any store; return `*factLimitError{kind: factLimitTotal}` immediately.
       3. Plan join order from `reads` counts (unless `disableJoinReorder`).
       4. Run attempt: build `MultiIndexedArrayInMemoryStore` (wrapped in `countingFactStore` when `countRows` is true), wrap with `reads.store(derived)`, preload `initialFacts`, record `initialWritableRows`, call `runEvaluation`.
       5. If `err != nil && planned.changed && isRetryableFactLimit(err)` and context is not cancelled, retry once with original `info` and record `fallbackDuration`.
       6. If `err == nil`, check `totalRows := priorRows + (rawDerived.EstimateFactCount() - initialWritableRows); if totalRows > effectiveLimit` return `*factLimitError{kind: factLimitTotal}`. Note: this fixes the divergence where `runCatalogUnit` previously checked total rows inside the attempt and triggered a pointless retry.
       7. Return `rawDerived`, `counts`, `stats`, `reorderedStrata`, `fallbackDuration`, `err`.
   - Remove the duplicate `<= 0` default-limit checks in `runCatalogUnit`, `rulePlan.evaluate`, and `runEvaluation`.
   - Remove `countingFactStore.Remove` (`engine/timings.go:257-265`) and its `FactStoreWithRemove` interface assertion (`:245`) if still present after #56 pre-merge fixes (since `RoutedFactStore` has no `Remove` and `FunDeps` are rejected).

### 3.4 Part 4: Clean Up `dispatchRuleJobs` Timing and End-of-Item Duplication (Optional / Scoped)

Only make changes in `engine/engine.go` that simplify without touching the queue-ordering or ref-counting contracts:
- Build `SharedTiming` entries from the completed `catalogUnitRun` slice after `group.Wait()` (store `elapsed` and `totalRows` on `catalogUnitRun`), removing the `timing *SharedTiming` parameter and five `if timing != nil` blocks from `runCatalogUnit`.
- Do **not** alter the `--rule-workers 1` queue order introduced to prevent peak RSS regression on single-consumer-per-closure workloads, and do **not** weaken `onUnitStoreReleased` ref-counting on failure, panic, or cancellation.

---

## 4. Invariants That Must Hold

1. **Zero behavior change on valid workspaces:**
   - Byte-identical stdout and `--json --explain` output compared to baseline on `default`, `small`, `many-small-catalog-helper`, and single-consumer-per-closure workloads at both `--rule-workers 1` and `--rule-workers 4`.
2. **No silent private fallback:**
   - When catalog sharing is active, a consumer rule never silently falls back to private catalog evaluation. Only `hooks.disableSharedPrelude` (test oracle) or direct `plan.evaluate` without shared inputs evaluates the logical plan unshared.
3. **All-rule cumulative `--fact-limit`:**
   - Pre-private `catalogRows > limit` short-circuit, full `limit` passed to Mangle, post-evaluation `catalogRows + privateDerivedRows > limit`, and consumer-count invariance all hold.
4. **Ref-counted store release:**
   - Non-explain consumers hold only direct dependencies (`heldDeps`); `--explain` consumers hold transitive dependencies (`transitiveDeps`).
   - Every unit's store is released exactly once on success, failure, panic, cancellation during wait, and cancellation before dispatch.
5. **`--timings` v2 schema and values:**
   - `shared[]` entries and `rules[].strata[]` entries (`strategy: "shared"`, `shared_id`, `recursive`, `rows`, `elapsed_us: null` on shared strata) match baseline.
6. **Plan cache soundness:**
   - `generatedRulePlanKey` continues to include `producers.identity` so cached plans cannot outlive a catalog change.
7. **No performance regression:**
   - Elapsed time and peak RSS do not regress against post-#57 `main` on `default`, `small`, `many-small-catalog-helper`, and single-consumer-per-closure workloads at `--rule-workers 1` and `4`.
8. **Zero edits under `internal/tsgo/internal/`.**

---

## 5. Non-Goals

- Do not implement Track 4 (`RelationStore`, `BucketCount`/`DistinctCount` selectivity, or upstream Mangle changes).
- Do not implement automatic engine-level demand rewriting of one-sided transitive closures.
- Do not change CLI flags, diagnostic error strings, exit codes, or `--timings` JSON schema.
- Do not modify `packages/sdk/` or `internal/tsgo/`.

---

## 6. Acceptance Criteria and Verification

All of the following must pass before merging:

1. **Build and static checks:**
   - `go vet ./...`
   - `git diff --name-only origin/main -- internal/tsgo/internal/` is empty.
2. **Test suites:**
   - `go test -count=1 ./...`
   - `go test -race -count=1 ./engine/... ./backend/... ./server/...`
3. **Targeted unit tests (new or updated):**
   - `TestRoutedFactStorePlanningRejectsWritesToRoutedPredicates` exercises `prepareProgram` directly (base rule head, base initial fact, and `facts()` rule head) with no forged `rulePlan` literal.
   - A test verifies that `prepareProgram` rejects a mixed shared/private stratum or unrouted shared predicate reference at `program_analysis` time rather than falling back.
   - A test verifies that `runCatalogUnit` fails cleanly if a dependency store is nil instead of reading it as an empty relation.
   - A test verifies that a catalog unit hitting the post-evaluation total row limit does not trigger a written-order retry.
   - Existing parity tests (`catalog_scc_test.go`, `shared_prelude_test.go`, `routed_store_test.go`, `join_order_test.go`, `closure_warning_test.go`) pass without regressions.
4. **Benchmarks:**
   - Run `scripts/perf/measure.mjs` comparing post-#57 `main` (`--baseline-bin`) against this branch (`--candidate-bin`) with at least 5 alternating pairs after warm-up on `default`, `small`, `many-small-catalog-helper`, and a single-consumer-per-closure workload at `--rule-workers 1` and `--rule-workers 4`.
   - Confirm byte-identical stdout and no elapsed or max RSS regression.

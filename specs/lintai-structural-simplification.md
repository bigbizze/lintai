# LintAI Architectural Simplification Specification (v4)

**Status:** Finalized architectural specification, 18 December 2026  
**Baseline:** `main` at `53377eb` (`v0.12.0` — PR #49 including pre-merge fixes `36b57d3`, PR #50, and PR #51 merged), Go 1.27.3, mangle-go v0.7.0  
**Scope:** Structural simplifications first; speculative storage and planner changes strictly gated on profiling the released `v0.12.0` build. Internal API backwards compatibility is not required; user-visible behavior changes are labeled explicitly with upgrade notes.

---

## 1. Execution Order and Scope

Work is split into four tracks, delivered as **one PR per track** (1A, 1B, 1C, 2, 3, and 4 only if triggered), each gated on its own acceptance row in §7. Tracks 1–3 are pure simplification, authoring helpers, hygiene, and generalized catalog sharing. Track 4 is **profile-gated** and does not start until `v0.12.0` + Track 3 is profiled.

| Order | Track (1 PR each) | Scope | Gated on Profile? |
| --- | --- | --- | --- |
| **1** | **Track 1A, 1B, 1C** | TypeScript extractor cleanup (`DemandMask`, scoped state, split `snapshot.go`, direct `observe.Record`), generalized reachability SDK (`reachesFrom`/`reachesTarget`), selective spec archival, portable two-binary benchmark harness | No (refactor, helpers, hygiene) |
| **2** | **Track 2** | Exclusive-ownership `RoutedFactStore` over Mangle's **existing** stores + reject `FunDeps`/merge predicates at `program_analysis` (eliminating `Remove`) | No (prerequisite for Track 3) |
| **3** | **Track 3** | Single-pass catalog-SCC sharing (with ref-counted store release) + full-limit / all-rule cumulative `--fact-limit` post-check + `--timings` v2 | No (simplifies sharing and limits; benchmarked at workers `1` and `4` against `v0.12.0`) |
| **4** | **Track 4** | Custom `RelationStore` (append-only, no `Remove`) + join-planner `BucketCount` / `DistinctCount` selectivity + upstream Mangle delta/UnionFind work | **Yes** — explicit numeric CPU/allocation thresholds (§6) on `v0.12.0` + Track 3 |

---

## 2. Verified Baseline (`main` `53377eb`, `v0.12.0`)

- `engine/` (non-test): `program.go` (1,299), `engine.go` (1,007), `join_order.go` (620, including `startOverrideRatio = 10` at `:419`), `closure_warning.go` (531), `shared_prelude.go` (474, including `sharedCounts` at `:61,:472`), `timings.go` (274).
- `internal/tsgo/lintaiapi/` (non-test): `snapshot.go` (3,639; `Snapshot` has 59 named fields at `:389-460`; `semanticOperations` mixes 21 demand booleans with 7 runtime fields at `:568-601`; `buildSnapshotForGroup` takes variadic `demand ...semanticOperations` with a hidden default at `:995,:1027-1031`), `semantic.go` (1,747), `types.go` (1,328), `ambient.go` (750), `declaration_maps.go` (526), `relation_operations.go` (242).
- `backend/typescript/`: `facts.go` (566), `schema.mg` (1,617 lines, 126 `Decl`s), `prelude.mg` (135 lines, 46 `Decl`s).
- `packages/sdk/src/ts.ts` (289 lines, including `typeReaches` and `predicateNamePattern` at `:3,:87`).
- Mangle v0.7.0: `Constant.Hash()` returns `uint64(c.NumValue)` (`ast/ast.go:875`); internal delta stores are hardcoded at `engine/seminaivebottomup.go:236,310,566`; `.Remove(` is called in exactly one place (`seminaivebottomup.go:487`, for `FunDeps`/merge predicates, unused in lintai); `do` transform outputs are added after the fixed point with no limit check (`seminaivebottomup.go:619-669`).

---

## 3. Track 1 — Refactors, SDK Helpers, and Hygiene

### 3.1 Track 1A: TypeScript Extractor Cleanup

1. **`DemandMask uint64` (all 21 bits preserved):**
   - Replace the 21 boolean flags on `semanticOperations` (`snapshot.go:568-601`) with `type DemandMask uint64` supporting bitwise `|`, `&`, and `has(bit)`.
   - Keep every existing bit and multi-collector group (`relation_operations.go:14-62`), `nil` = `allDemand`, empty non-nil = `0` (module processing, directives, parse errors, and compiler inputs still run per `snapshot.go:1048-1074`), and unknown relation = `allDemand`.
   - Replace the 21-field manual OR loop (`relation_operations.go:199-231`) with `map[string]DemandMask`, keeping `relation_catalog_test.go:12-25` passing.
   - Make `demand DemandMask` a mandatory parameter on `buildSnapshotForGroup` (removing variadic `demand ...semanticOperations` at `snapshot.go:995,1027-1031`).
   - Allow auxiliary extractors (`source_associations.go:243-251`) to set `DemandSourceRecovery` explicitly.
2. **Three-scope extraction state:**
   - `*SharedExtractionState` (shared across ordinary and auxiliary extractors): `sourceDigests`, `extraction` (panic context), `trackingCache`, `trackingPrevious`.
   - `ProgramExtractionState` (owned by one ordinary program; never leaked to auxiliary extractors): `plan`, `owner`, `visits`.
   - Per-file local values: effective `functionRefs` bit (disabled on `.d.ts` files), `ambientFile`, `pendingArguments` (cleared per file, `snapshot.go:1107-1126`).
3. **Split `snapshot.go` along existing lifecycle phases:**
   - Keep one explicit coordinator in `snapshot.go` (~400–500 LOC) calling typed collector files (`extract_functions.go`, `extract_imports.go`, `extract_calls.go`, `extract_sites.go`, `reconcile.go`) with no generic plugin framework.
   - Preserve exact lifecycle invariants: function indexing (requested files with valid owners) vs. walking (primary files, `snapshot.go:1076-1106`); panic context retaining the failing file on panic (`snapshot.go:613-631`); partial sort before `validatedContribution` (`:1198-1199`); exact finalization order (`:840-873`); and distinct tracking rules (`Tracking` rejects conflicts via `reflect.DeepEqual` at `:1482-1491`, while `SourceTracking` at `:1547-1555` and auxiliary source tracking at `source_associations.go:308-315` keep the first entry).
   - Keep typed `Snapshot` reconciliation for all structured families (`Types`, `Declarations`, `Exports`, `SourceBindings`, `Sites`, `keepRetainedSemantics`, etc.).
4. **Direct `observe.Record` and clean `facts.go`:**
   - Replace `lintaiapi.CompilerObservation` (`observations.go`, `resolution_inputs.go:329-370`) with `observe.Record` directly (`observe` depends only on stdlib), move `filepath.Clean` into `resolution_inputs.go`, delete `compilerObservations()` in `backend/typescript/generation.go:55-65`, preserve capture release order (`snapshot.go:718-736`), and update the 7 test files referencing `CompilerObservation`.
   - Split `backend/typescript/facts.go`'s `emitSnapshot` into one emitter per DTO family (keeping signature-description prep and ordinary-before-source-endpoint anchor precedence at `facts.go:30-50,417-431,543-561`). Keep `facts.Builder` as sole owner of final tuple sorting, deduplication, and validation.

### 3.2 Track 1B: Generalized Reachability SDK and Warnings

1. **Add `reachesFrom` and `reachesTarget` to `@lintai/sdk`**, and rewrite `typeReaches` (`packages/sdk/src/ts.ts`) as a thin wrapper over `reachesTarget`:
   - `reachesFrom({ root, edge, out, includeRoot = false, keepRoot = true, carry = [] })`: outputs `out(Root, Node, ...carry)` if `keepRoot`, else `out(Node, ...carry)`. Edge direction: `edge(From, To)`.
   - `reachesTarget({ seed, edge, out, includeSeed = true, carry = [] })`: outputs `out(Node, ...carry)`. Edge direction: `edge(Parent, Child)`.
   - **Three-tier predicate validation** (fixing `packages/sdk/src/ts.ts:3,:87`, which rejects `.` and `__`):
     - Public output (`out`): `^[a-z][a-z0-9_]*$`, no `__`.
     - Public inputs (`root`, `seed`, `edge`): allow qualified names `^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)?$`, no `__`.
     - Internal entry point: accepts trusted internal edges (`out__child`) for `typeReaches`.
     - Reject output/input aliases, duplicate `carry` names, and reserved column names (`Root`, `Node`, `Type`).
   - **Recursive atom first** in generated recursive clauses (`out(...) :- out(...), edge(...)`).
   - **Strict 1+ step (`includeRoot: false` / `includeSeed: false`):** seed via a first-edge clause so nonempty cycles still reach the root/seed (never filter out equal endpoints afterward).
   - Preserve `typeReaches` exact `"public"` vs. `"all"` visibility behavior (children reachable via both a hidden property and a public edge remain visible).
2. **Keep `engine/closure_warning.go` and `ts.type_contains` intact.** Verify `reachesFrom` with `keepRoot: true` does not emit a false warning.

### 3.3 Track 1C: Selective Spec Archival and Portable Benchmark Harness

1. **Selective archival:** Move completed historical implementation logs from `specs/` into `specs/archive/`, keeping active contracts in place (specifically `specs/lintai-owner-context-implementation.md`, linked from `docs/api.md:312` and `todo/semantic-call-provenance.md:3`). Run a link check across all `specs/` and `docs/` cross-references before committing.
2. **Portable two-binary benchmark harness:** Extend `scripts/perf/measure.mjs` (currently macOS `/usr/bin/time -l` single-binary at `:129`) to support both GNU `/usr/bin/time -v` (Linux) and BSD `/usr/bin/time -l` (macOS), `--baseline-bin` vs. `--candidate-bin` alternating pairs (≥ 5 pairs after warm-up, fixed `GOMAXPROCS`, `--rule-workers`, `GOGC`), and three workloads: `testdata/perf`, a small workspace, and a many-small-catalog-helper workload.

---

## 4. Track 2 — Exclusive-Ownership `RoutedFactStore` Over Existing Mangle Stores

**Goal:** Eliminate `MergedStore`'s O(num_stores) linear lookup scan and diamond double-enumeration in preparation for Track 3, **without** writing a new storage engine.

Wrap Mangle's existing `MultiIndexedArrayInMemoryStore` (and `countingFactStore` when `--timings` is enabled) behind one predicate-routed store:

```go
type RoutedFactStore struct {
    readOnly      map[ast.PredicateSym]factstore.ReadOnlyFactStore // disjoint ownership: 1 read store per predicate
    readOnlyTotal int                                              // cached read-only fact count for O(1) EstimateFactCount
    writable      factstore.FactStore                              // rule-private writable store (MultiIndexed or countingFactStore)
}
```

Mandatory contracts:
1. **Reject `FunDeps`/merge predicates at `program_analysis` (deliberate behavior change):** Mangle calls `Remove` in only one place (`engine/seminaivebottomup.go:487`), strictly for functional-dependency merge predicates, which no lintai docs, prelude rules, or tests use (`engine/shared_prelude.go:74` already excludes `len(decl.FunDeps()) > 0`). Reject declarations with `len(decl.FunDeps()) > 0` during `prepareProgram` (matching `checkPureTimeFunctions`), label this as a behavior change in `docs/api.md` and release notes, and **leave `FactStoreWithRemove` / `Remove` out of `RoutedFactStore`** (and out of `RelationStore` if Track 4 ever runs).
2. **Exclusive predicate ownership:** Every producer base predicate, rule `.facts()` predicate, and completed catalog SCC predicate maps to **exactly one** read-only store. Rule-local `InitialFacts`, recursive seeds, private derived predicates, Mangle `__tmp` internal predicates, and external callback materializations live in `writable`. Validate during planning that no physical clause head targets a predicate in `readOnly`.
3. **No invisible writes:** `Add(a)` on a predicate present in `readOnly` returns `false` (never writing a row to `writable` that `GetFacts` cannot see). All other predicates route to `writable`. `Merge(other)` forwards non-routed predicates to `writable`.
4. **Full interface & O(1) count:** Implement `factstore.FactStore` (no `Remove`). `EstimateFactCount()` returns `readOnlyTotal + writable.EstimateFactCount()` in O(1) (including `__tmp` internal predicates for Mangle limit parity). `ListPredicates()` returns the deduplicated union including known-empty allowed base predicates.
5. **Initial facts:** Continue preloading rule-local `InitialFacts` (excluding any predicate owned by a routed catalog unit) into `writable` once per evaluation attempt before calling Mangle (`engine/program.go:360`).
6. **Replaces `restrictedFactStore` and `factstore.NewMergedStore`** on the rule evaluation path while keeping Mangle's battle-tested store internals untouched.

---

## 5. Track 3 — Single-Pass Catalog-SCC Sharing and All-Rule Cumulative `--fact-limit`

**Goal:** Remove the 2-predicate sharing allowlist (`calls_reach`, `imports_reach`), remove `remaining` budget subtraction and private fallback for sharing, close Mangle's `do`-aggregate limit bypass across all rules, and preserve consumer-count invariance.

### 5.1 Single Catalog Stratification and SCC Unit DAG

1. **Analyze and stratify the producer catalog once per `catalogIdentity`** (not per root via `buildSharedJob`, which recomputes overlapping closures like `calls` under `calls_reach`, `calls_or_refs_reach`, and `owner_reaches_*`).
2. **Transitive SCC eligibility:** An SCC is eligible if its clauses and all upstream catalog SCC dependencies pass purity checks (no transforms, no external side effects, no `FunDeps`/merge predicates, no deferred/temporal predicates, no rule-local `.facts()`/`InitialFacts`). Multi-predicate SCCs are indivisible.
3. **One unit per demanded eligible SCC (`consumers >= 1`):**
   - Collect the union of eligible catalog SCCs demanded by **1 or more** planned rules (including transitive positive and negative dependencies, e.g. `import_has_symbols -> !import_has_symbols -> import_runtime -> module_imports -> imports_reach`).
   - Stable `unitID`: sorted qualified `name/arity` list (singleton: `ts.calls_reach/2`; multi-predicate: comma-joined sorted `name/arity`). Keyed within an analysis by `(catalogIdentity, assembled.snapshotID, unitID)`.
   - Each unit holds **only its own defining clauses and IDB predicates** (local stratum index `0`), routes its required base predicates and completed predecessor SCC stores via Track 2's `RoutedFactStore`, and publishes only its own newly derived store upon complete success.

### 5.2 Scheduling, Store Lifetime, Failure Propagation, and Retry Policy

Enqueue in topological order: `catalog SCC units (topological order, tie-broken by unitID) -> independent rules -> consumer rules`. Every terminal path closes `unit.done` (deadlock-free at `--rule-workers 1`).

- **Worker starvation note:** A worker that dequeues a unit or consumer whose predecessor is still running waits on it. Because prelude dependencies form chains and most rules become consumers, benchmark Track 3 at **both** `--rule-workers 1` and `--rule-workers 4`, and upgrade the topological queue to a ready-counter queue if measurements show worker starvation.
- **Reference-counted store release (preventing single-consumer RSS growth):** Do **not** hold every catalog unit's store until the end of the analysis. Initialize an atomic `remainingUsers` counter on each catalog unit at planning time:
  - When `--explain` is **off**: `(direct dependent catalog units) + (rules that directly reference this unit)`. Upstream stores can then be freed as soon as their downstream units complete.
  - When `--explain` is **on**: `(direct dependent catalog units) + (rules that directly or transitively require this unit for explanation)`.
  Decrement the counter on every terminal path of each counted dependent unit and consumer rule (after reporting, `--explain`, failure, or cancellation). When `remainingUsers` reaches `0`, immediately release the unit's `store` pointer while retaining only its compact timing and row-count metadata.

| Event | Catalog Unit | Dependent Units / Consumers |
| --- | --- | --- |
| **Success** | Publish immutable store | Route read-only |
| **Reordered attempt hits limit** | Retry **that unit's own original clause order** once on the same routed inputs | Wait |
| **Original-order attempt hits limit** | Discard partial store; mark `failed` | Skip downstream units; fail consumers in phase `evaluation` |
| **Unexpected error / panic** | Discard partial store; mark `failed` | Skip downstream units; propagate deterministic root-cause error (first failed dep by `unitID`) to consumers in phase `evaluation` |
| **Context cancellation** | Stop scheduling/publishing; mark `cancelled` | Return cancellation normally |

- **Never substitute an empty relation for a failed dependency** (prevents false success on negative dependencies like `!import_has_symbols`).
- Unrelated rules still complete; rejected consumers still get a `ruleOutcome`, `status: "failed"` timing record, provenance, and `rule.release()`.
- **Consumer join-order retry:** On a reordered private limit hit, retry **only the pruned private clauses in their original written order on the same routed catalog inputs** (never re-running unshared `plan.info`). Remove `usedShared` as a retry trigger; only `planned.changed` triggers a retry.

### 5.3 `--fact-limit`: Full Limit per Unit + All-Rule Cumulative Post-Check

1. **Every catalog SCC unit and every rule's private clauses run Mangle with the full `effectiveLimit`** (removing `remaining = effectiveLimit - sharedRows`, the `remaining <= 0` escape hatch, and Mangle's shrunk intermediate-solution cap).
2. **Pre-private short-circuit (for catalog consumers):** Sum live rows across the rule's **distinct transitive catalog SCC dependencies** (`catalogRows`). If `catalogRows > effectiveLimit` (strict `>`), fail the rule immediately in phase `evaluation` without running private clauses (`catalogRows == effectiveLimit` still runs and passes if private derivation adds 0 rows).
3. **Post-evaluation cumulative check (for EVERY rule — both catalog consumers and private-only rules):** Compute `privateDerivedRows` (total live newly derived rows in `writable`, excluding preloaded `InitialFacts`, including aggregate `do`-transform outputs and internal `__tmp` rows). If `catalogRows + privateDerivedRows > effectiveLimit`, discard the attempt and fail the rule in phase `evaluation`.
4. **Explicit behavior change (document + upgrade note):**
   - Closing Mangle's `do`-aggregate limit bypass (`seminaivebottomup.go:619-669`) is a deliberate **behavior change** for all rules using `do` transforms (previously a rule with limit 1 could emit 4 aggregate rows and pass; now it fails cleanly). Document this in `docs/api.md` and release notes.
   - Keep `"lintai-policy-v1"` lock compatibility (the user-facing contract remains per-rule cumulative derived facts). Clarify in `docs/api.md` that `--fact-limit` is a per-rule resource guard that also bounds per-premise intermediate solutions and delta stores during evaluation, not a strict peak-memory ceiling.
   - Consumer-count invariance: given identical materialized inputs, logical program, evaluator settings, and configured limit, changing the number of consumers of an eligible catalog unit never changes a rule's limit outcome.

### 5.4 Sized Prelude Predicates (Join-Order Impact)

Because every demanded eligible catalog SCC is now materialized before consumers plan their private clauses, **every prelude predicate becomes sized** for consumers. Consequently, clauses that start with a prelude predicate (such as `ts.calls_reach`, `ts.imports_reach`, `ts.site_in_fn`, `ts.module_imports`) are no longer protected by the "unsized first atom stays first" rule (`engine/join_order.go:421-451`).

Required work in Track 3:
- Audit and update the required-order table in `engine/join_order_test.go` and join-order documentation in `docs/rule-design.md` and `docs/api.md`.
- Benchmark every rule on `testdata/perf` (specifically checking cycle clauses like `no-cycles`, where sizing a closure previously caused a 16% slowdown) before merging Track 3. Adjust join-planner tie-breaking if newly sized prelude closures regress any target clause.

### 5.5 `--explain` and `--timings` (Version 2)

- **`--explain` (MANDATORY):** Pass the **full logical `plan.info`** and a `RoutedFactStore` routing **every transitively required catalog SCC** (not just direct dependencies), plus base, `.facts()`, and private tables, wrapped in `explanationFactStore` (`engine/program.go:1179-1214`).
- **`--timings` bumped to `"version": 2`:**
  - Bump `version` from `1` to `2` because `shared` changes meaning (now recording every executed catalog SCC unit with `len(consumers) >= 1`), gains `status` (`completed`, `failed`, `skipped`, `cancelled`), and `rules[].strata[]` gains `"recursive": true|false`.
  - Resolve the worker-pickup vs. dependency-wait timer discrepancy (`engine/engine.go:743-751,811-821`) and document exact timing semantics in `docs/api.md`.
  - Update affected tests (`engine/timings_test.go`, `engine/shared_prelude_test.go`).

---

## 6. Track 4 — Profile-Gated Storage, Selectivity, and Mangle Work

**Numeric profile gates (decided before measuring):** Do **not** start Track 4 until Tracks 1–3 are merged and profiled on the released build (`v0.12.0` + Track 3) using the portable benchmark harness on `testdata/perf` and a large representative workspace:

- **Gate for Track 4.1 (`RelationStore`) and 4.2 (Selectivity):** Proceed only if Mangle `factstore` functions meet at least one of these thresholds after Track 3:
  - **CPU:** **≥ 20% of total evaluation CPU samples** measured as **self time** in `factstore` functions plus the Go runtime map/hash/slice functions they call directly — explicitly **excluding** evaluator callback time invoked from inside `GetFacts` (such as `engine.premiseAtom` and unification).
  - **Heap in-use:** **≥ 25% of `inuse_space` bytes** at peak heap sample attributed to `factstore` allocations.
  - **Total allocations:** **≥ 25% of `alloc_space` bytes** over the run attributed to `factstore` allocations.
  Otherwise stop and keep Mangle's store.
- **Gate for Track 4.3 (Mangle evaluator / upstream patch):** Proceed only if **≥ 20% of total evaluation CPU samples** after Track 4.1 (or after Track 3 if 4.1 is skipped) are in `unionfind` functions plus delta-store `factstore` self+map/hash time — split from main-store `factstore` time **by call path from `mangle-go/engine/seminaivebottomup.go`** (since Mangle's delta stores use the same `MultiIndexedArrayInMemoryStore` type as main stores), excluding callback time.

### 6.1 Custom `RelationStore` (Only If Track 4.1 Gate Passes)

Because Track 2 already rejects `FunDeps`/merge predicates at `program_analysis`, `RelationStore` is strictly **append-only** (no `Remove`, no tombstone bitmap, no deletion live-count tracking, and no reentrant deletion during `GetFacts`):
- Flat `[]ast.Atom` storage with `slices.Clone(atom.Args)` on `Add` (ownership safety).
- `dedup` resolved with `Atom.Equals`; `cols[pos][c.Hash()]` separated by `Constant.Equals` (`valueBucket`, never raw `ast.Constant` as Go map keys); `GetFacts` verifies bound constants with `factstore.Matches` and scans only the initial candidate slice length.
- Smallest-bucket probe across all bound `ast.Constant` arguments; insertion-order iteration; eager or `sync.Once`-synchronized lazy column indexing on immutable published stores (pre-allocated slices, never copied by value).
- Replaces `countingFactStore` via `RowCount(pred)`.

### 6.2 Join-Planner Selectivity (Only If Track 4.1 Lands)

If `RelationStore` lands, feed BOTH selectivity statistics into `engine/join_order.go`:
- **Constant selectivity (`BucketCount`):** Use `estimateScaledCost(minBucketRows, boundVarArgs)` (no double-discounting of constants), promoting exact zero buckets to tier 0, while keeping derived-first protection for unsized private relations.
- **Bound-variable selectivity (`RowCount / DistinctCount`):** Use estimated rows-per-probe (`ceil(RowCount / DistinctCount)`) for bound variable positions instead of blind `/ 10` scaling — or drop `DistinctCount` completely if measurements show it does not improve plans.
- Delete the obsolete `firstBoundIsVar` tie-breaker (`engine/join_order.go:488-567,:590`).

### 6.3 Mangle Evaluator (Deferred)

Do not build a second flat-slot evaluator in `lintai`. If `UnionFind` or hardcoded Mangle delta stores (`seminaivebottomup.go:236,310,566`) remain a bottleneck after Track 4.1, prefer a minimal upstream Mangle contribution (or tiny vendored patch) adding `WithDeltaStoreFactory` and lower-allocation substitution handling, verified with full differential parity tests.

---

## 7. Mandatory Verification

Every track runs:
```sh
go test ./...
go test -race -count=1 ./engine/... ./backend/... ./server/...
pnpm --filter @lintai/sdk test   # Track 1B and any SDK change
```

| Track | Mandatory Acceptance Tests |
| --- | --- |
| **1A** | Old-vs.-new `DemandMask` parity for every base relation, unions, empty, `nil`, unknown; auxiliary extractor isolation (`source_associations.go`); `.d.ts` -> runtime `functionRefs` restoration; panic-file retention; `Tracking` (conflict) vs. `SourceTracking` (first-wins); reversed config-group conflicting types (`types_test.go:1170-1205`) and `keepRetainedSemantics`; all 7 `CompilerObservation` tests migrated to `observe.Record`. |
| **1B** | Qualified inputs (`ts.calls`, `ts.type_child`), internal `out__child` via `typeReaches`, reserved/duplicate carry and alias rejection; cycles, self-loops, isolated seeds, multiple roots, strict 1+ step reaching root via cycle, public vs. hidden properties; 1-function fixture emits static closure warning; `reachesFrom` (`keepRoot: true`) emits no false warning. |
| **1C** | Repo-wide link check across `specs/` and `docs/` with `specs/lintai-owner-context-implementation.md` preserved; portable harness verified on Linux (`time -v`) with alternating two-binary runs. |
| **2** | `FunDeps`/merge predicate rejected at `program_analysis` (behavior change documented); exclusive ownership (`Add` on read-only routed predicate returns `false`, planning rejects writes to routed predicates, no `Remove` on router); O(1) `EstimateFactCount` parity including `__tmp`; `ListPredicates` includes known-empty base predicates; `Merge`; preloaded recursive `InitialFacts`; full differential parity with existing `MergedStore` under `-race`. |
| **3** | Single catalog stratification (no duplicate `calls` computation); multi-predicate indivisible SCC; reference-counted store release (store freed as soon as last dependent unit and consumer finish, verified on failure/cancellation paths too); elapsed time and peak RSS do not regress vs. `0.12.0` on a single-consumer-per-closure workload; benchmarked at both `--rule-workers 1` and `4` (verifying no worker starvation); failed negative dependency (`!import_has_symbols`) fails consumer cleanly; deterministic multi-failure error selection; cancellation during wait; 4-to-1 projection with limit 5; **`do`-aggregate exceeding limit 1 fails on BOTH consumer AND private-only rules**; exact boundary (`== limit` passes, `+1` fails); consumer-count invariance (1 vs. N consumers); private join-order retry preserves routed catalog inputs and `shared_id` timings; full nested `--explain` parity (`calls_reach -> calls -> call_edge`, `imports_reach -> module_imports -> import_runtime`, negative deps, multiple proofs, private retry); `--timings` v2 schema; join-order & benchmark parity for newly sized prelude clauses (including `no-cycles`); `--rule-workers 1` and `4` identical output. |
| **4 (if gate passes)** | Profile evidence meeting §6 numeric thresholds; hash collisions (`Number(0)` vs. `Float64(0)`, string vs. byte string, composite constants); `Atom.Args` slice isolation; concurrent `-race` lazy indexing; `BucketCount` + `RowCount/DistinctCount` planner tests; alternating benchmark showing measurable CPU/RSS win over Track 3. |

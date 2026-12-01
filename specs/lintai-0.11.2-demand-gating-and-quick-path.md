# LintAI 0.11.2 implementation specification (Rev 4): demand gating and quick-path tuning

* **Status:** ready for implementation
* **Target release:** `0.11.2`
* **Baseline:** `eb0a4de` (`0.11.1` merged, with `ts-vocabulary/4` landed)
* **Platforms:** Linux and macOS, x64 and arm64. Windows stays out of scope.

Copy this document into the repository as `specs/lintai-0.11.2-demand-gating-and-quick-path.md` before writing code. Bump every package and `rulepack.BuilderVersion` (`internal/rulepack/inputs.go`) to `0.11.2`.

## 0. What changed

### From Rev 3

1. **Added dedicated `functionRefs` flag** (removing the Rev 3 hedge on `fn_ref` / closure collection). `functionRefs` is enabled for `fn_ref` and the site-table relations (`site`, `site_owner`, `site_attribution_unsupported`, `location`), and disabled for plain function relations (`fn`, `fn_kind`, `fn_container`, `fn_exported`, `fn_async`).
2. **Tightened `walkFacts` skip condition** to check `ops.functionRefs` instead of `ops.functions`, so a `ts.module` + `ts.fn` suite skips `walkFacts` completely without running `matchFnRef` on every identifier.
3. **Documented two wiring details for `functionRefs`:**
   * `fn_value_escape`, `fn_value_escape_target`, and `fn_value_escape_unknown` are emitted by `collectEscapingCallbacks` inside `collectCall`, so they require `calls` + `functions` (not `functionRefs`).
   * `matchFnRef` and `createsFunctionValue` → `recordFnRef` in `walkFacts` must be gated by `ops.functionRefs` directly rather than `e.ambientFile != nil`, so demanding `fn_ref` without `ambient` does not drop rows.
4. **Added unit test requirement** verifying that requesting only `ts.module` and `ts.fn` skips `walkFacts` completely (never calling `matchFnRef`).

### From Rev 2

1. **Pinned baseline to `eb0a4de`** (`0.11.1` merged).
2. **Corrected `site` / `site_owner` → `exports` coupling.** `addExportSite` calls `registerSite`, which populates `e.sites` (feeding `ts.site` and `ts.site_owner`). Requesting `site`, `site_owner`, or `site_attribution_unsupported` keeps `exports` enabled.
3. **Reframed expected cold-path impact honestly.** Dropped the overstated "Suite B" savings claims: `exports` cannot be skipped when `site` is demanded, types/signatures are already gated today (`types_ms` is already 0 when undemanded), and skipping `collectCallDeclaration` is bounded by ~1.5–1.6 s CPU (not 2.1 s) because `resolveCallTarget` already populates the checker's per-node resolved-signature cache. The primary cold win (~5–6 s on Zod) is for **import/module/function-only suites (Suite A)** that do not demand `site`, `site_owner`, or `location`.
4. **Multi-fixture oracle + anchor parity.** Replaced the single-workspace oracle requirement with a multi-fixture matrix, a short reviewed exemption list if needed, and anchor/location-support comparison for every entity in a relation's rows.
5. **Fail-safe table default.** Any unmapped or unknown relation name in `operationsForRelations` defaults to enabling all operations at runtime.

## 1. Objectives and non-goals

### Objectives

1. **Strengthen `TestRequestedRelationsMatchFullCollection`** across a multi-fixture matrix so every base relation in `backend/typescript/schema.mg` has at least one row in at least one fixture (subject to a short reviewed exemption list) and both rows and entity anchor/location support are verified before any new gating is added.
2. **Add exhaustive relation-level demand gating in `lintaiapi`:**
   * Gate `walkFacts` families (`imports`, `calls`, `functionRefs`, `typeRefs`, `accesses`, `ambient`, `suspensions`), `functions`, `callDeclarations`, and `exports` from `RequestedRelations`.
   * Split `callDeclarations` (`collectCallDeclaration` / `finalizeCallDeclarationObservations`) from runtime `calls` (`collectCall` / `recordRuntimeCall`).
   * **Expected cold-path impact:**
     * **Suite A (import/boundary-only, or `module`/`fn` suites that do not demand `site`/`site_owner`/`location`):** skips `walkFacts` calls, function refs, call declarations, type refs, ambient, exports, and types (estimated ~5–6 s saved on Zod; verify in the benchmark).
     * **Suites demanding `site`/`site_owner` (including helper-based rules using `scopedCallSites`):** must keep `exports` and site-producing families enabled; only `callDeclarations` (upper bound ~1.5–1.6 s CPU) and already-gated type/signature operations stay off. Measure a `site`-demanding workload with `collectCallDeclaration` disabled before finalizing release notes; if wall-time savings are under 1 s, state the cold-path impact as import/module/function-only suites.
3. **Memoize directory `EvalSymlinks` within a single `observe.Set.Changed` pass** in `observe/validate.go`, cutting warm `observe.Quick` latency for **every** suite without an OS file watcher or weaker freshness.
4. **Produce empirical receipts for `0.12.0` scoping:**
   * Sweep `GOGC` alone on one-shot `lintai check` (never `serve`).
   * Profile the unaccounted ~450 ms inside `finishGeneration` outside `observe.New`/`Union`/`Digest`.
   * Measure Mangle `dispatchRuleJobs` on realistic 15–20 rule suites (Suites A, B, and C) on Zod.

### Not in this release

* **No clause-level demand analysis** and no change to `backend.CollectionRequest` or engine demand computation.
* **No patch to `internal/tsgo/internal/`**—do not patch `getSpellingSuggestionForName` in the vendored checker (`scripts/sync-tsgo.sh` must remain clean).
* **No incremental TypeScript extraction**, no `Program.ReuseProgram`, and no retained `*compiler.Program` state across generations (deferred to `0.12.0`).
* **No entity ID redesign** (`function-v1`, `declaration-v1`, `site-v1` stay unchanged).
* **No OS file watcher** and no TTL/timer shortcuts in `observe`.
* **No schema, prelude, or contract change:** `ts-vocabulary/4`, `lintai-rules-v1`, `lintai-pure-v1`, `lintai.rules-lock/5`, serve protocol `7`, `lintai.toml`, and `@lintai/sdk` are byte-for-byte unchanged.

## 2. Read first

* `backend/typescript/schema.mg` (authoritative list of all `ts-vocabulary/4` base relations).
* `backend/typescript/backend_test.go`: `TestRequestedRelationsMatchFullCollection`.
* `backend/typescript/backend.go`: `Prepare`, `finishGeneration`, `compilerObservations`.
* `internal/tsgo/lintaiapi/snapshot.go`: `semanticOperations`, `operationsForRelations`, `buildSnapshotForGroup`, `indexFunctions`, `walkFunctions`, `walkFacts`, `collectCall`, `recordRuntimeCall`, `collectEscapingCallbacks`, `collectImport`, `collectTypeRef`, `matchFnRef`, `createsFunctionValue`, `recordFnRef`, `collectSemanticExports`, `registerSite`, `keepRetainedSemantics`.
* `internal/tsgo/lintaiapi/semantic.go`: `addExportSite`.
* `internal/tsgo/lintaiapi/call_provenance.go`: `collectCallDeclaration`, `finalizeCallDeclarationObservations`.
* `internal/tsgo/lintaiapi/ambient.go`: `beginAmbientFile`, ambient and global reference collection.
* `observe/validate.go` and `observe/observe.go`: `Set.Changed`, `observe.Resolved`, resolved-path validation.

## 3. Strengthen the demand-gating oracle first

Before changing `operationsForRelations`, expand `TestRequestedRelationsMatchFullCollection` in `backend/typescript/backend_test.go`:

1. **Multi-fixture coverage:** Build a small set of fixtures covering the producer options that cannot coexist in a single workspace (for example: standard `tsconfig` scope for `module_config` and semantic relations, `walk` scope, ambient/`node:*` imports, and applied vs. unapplied `source_links` / declaration maps).
2. **Non-vacuous coverage check:** Assert that **every `BaseRelation` in `backend.Describe().BaseRelations` produces at least one row in full collection (`RequestedRelations: nil`) in at least one fixture**. If any relation cannot realistically be populated in the fixture set, it must be listed in a short, explicit, reviewed exemption map with a one-line reason; any unexempted relation with zero rows across all fixtures fails the test.
3. **Row and anchor parity:** For every `BaseRelation` `R` in each fixture where `R` is non-empty, run collection with `RequestedRelations: []string{R}` and assert:
   * the emitted rows for `R` are **byte-for-byte identical** to the rows for `R` in full collection, and
   * the **anchor / location support** for every entity appearing in `R`'s rows matches full collection identically (so reporting/anchoring cannot silently break when other relations are gated off).

## 4. Exhaustive relation-level demand gating (`lintaiapi`)

### 4.1 Operation flags on `semanticOperations`

Extend `semanticOperations` in `internal/tsgo/lintaiapi/snapshot.go` with fine-grained booleans (all `true` when `RequestedRelations == nil`):

* `functions` (`indexFunctions` + `walkFunctions` function metadata)
* `imports` (`collectImport`)
* `calls` (`collectCall` runtime path: `recordRuntimeCall`, `external_call`, `call_unresolved`, `call_site`, `collectEscapingCallbacks`)
* `callDeclarations` (`collectCallDeclaration` + `finalizeCallDeclarationObservations`; implies `calls` when walking call sites)
* `functionRefs` (`matchFnRef` and `createsFunctionValue` → `recordFnRef` in `walkFacts`)
* `typeRefs` (`collectTypeRef`)
* `accesses` (property/meta access collection in `walkFacts`)
* `ambient` (`beginAmbientFile`, ambient read/write, global reference collection in `walkFacts`)
* `suspensions` (suspension-site collection in `walkFacts`)
* `exports` (`collectSemanticExports`)
* Existing flags retained: `signatures`, `declarationTypes`, `typeStructure`, `sourceRecovery`

### 4.2 Exhaustive schema-backed mapping table

Replace ad-hoc `switch` checks in `operationsForRelations` with a single explicit table (`relationOperations map[string]semanticOperations`) containing **every** base relation declared in `backend/typescript/schema.mg`.

Key soundness rules that the table must uphold (verified by `TestRequestedRelationsMatchFullCollection`):

1. **Fail-safe default:** If `operationsForRelations` encounters an unmapped or unknown relation name at runtime, it **enables all operations** (`allSemanticOperations()`).
2. **Completeness test:** Add `TestRelationOperationsCoversAllBaseRelations` in `backend/typescript/backend_test.go` (or `lintaiapi`) that fails if:
   * any `BaseRelation` in `backend.Describe().BaseRelations` is missing from `relationOperations`, or
   * `relationOperations` contains a key that is not a declared `BaseRelation` in `schema.mg`.
3. **Plain function relations (`fn`, `fn_kind`, `fn_container`, `fn_exported`, `fn_async`):**
   * Enable `functions` only; leave `functionRefs` and all other `walkFacts` flags **off** so `walkFacts` is skipped completely.
4. **Function reference and escape relations:**
   * `fn_ref`: enables `functions` and `functionRefs` (does **not** require `ambient` or `calls`).
   * `fn_value_escape`, `fn_value_escape_target`, `fn_value_escape_unknown`: emitted by `collectEscapingCallbacks` inside `collectCall`, so they enable `functions` and `calls` (not `functionRefs`).
5. **Site-table relations (`site`, `site_owner`, `site_attribution_unsupported`):**
   * Enable all site-producing families **including `exports` and `functionRefs`** (`functions`, `imports`, `calls`, `functionRefs`, `typeRefs`, `accesses`, `ambient`, `suspensions`, `exports`), because `addExportSite` calls `registerSite` and writes into `e.sites`.
   * Do **not** force `callDeclarations`, `signatures`, `declarationTypes`, `typeStructure`, or `sourceRecovery`.
6. **`location`:**
   * Enables all site-producing families (`functions`, `imports`, `calls`, `functionRefs`, `typeRefs`, `accesses`, `ambient`, `suspensions`, `exports`) **plus** `callDeclarations`, `signatures`, `declarationTypes`, and `typeStructure` (matching existing semantics, because type, declaration, and export entities carry locations). Leaves only `sourceRecovery` gated unless demanded.
7. **Declaration relations (`declaration`, `declaration_*`):**
   * Enable both `callDeclarations` and `exports` (since both populate `snap.Declarations`), plus `functions` where `declaration_fn` is needed, and `declarationTypes` / `typeStructure` where declaration types are needed.
8. **Module-only / directive-only / import-only relations:**
   * Keep `calls`, `callDeclarations`, `functionRefs`, `typeRefs`, `accesses`, `ambient`, `suspensions`, `exports`, `signatures`, `declarationTypes`, `typeStructure`, and `sourceRecovery` off.

### 4.3 Gating inside `buildSnapshotForGroup`

* Skip `indexFunctions` when `!ops.functions` (ensure every flag that depends on `functionSyms` / `functionNodes`—such as `calls`, `functionRefs`, `ambient`, `suspensions`, `signatures`—also sets `functions: true` in the table).
* Skip `walkFunctions` when `!ops.functions && !ops.signatures`.
* Skip `walkFacts` entirely when no `walkFacts` sub-family is enabled:
  `!ops.imports && !ops.calls && !ops.functionRefs && !ops.typeRefs && !ops.accesses && !ops.ambient && !ops.suspensions`
  (plain `functions` does **not** trigger `walkFacts`, because `fn`, `fn_kind`, `fn_container`, `fn_exported`, and `fn_async` come solely from `indexFunctions` and `walkFunctions`).
* Inside `walkFacts`:
  * Guard each AST branch (`collectImport`, `collectCall`, `collectTypeRef`, access checks, ambient/global checks, suspension checks) by its flag.
  * Decouple `matchFnRef` (under `ast.IsIdentifier`) and `createsFunctionValue(node)` → `recordFnRef` (under `ast.IsFunctionLike`) from `e.ambientFile != nil`, guarding them directly with `ops.functionRefs` so `fn_ref` works when `ambient` is off.
  * Run `beginAmbientFile` only when `ops.ambient` is true.
* Inside `collectCall`, run `collectCallDeclaration` only when `ops.callDeclarations` is true.
* Skip `collectSemanticExports` when `!ops.exports`.
* Skip `finalizeCallDeclarationObservations` when `!ops.callDeclarations`.

## 5. Directory `EvalSymlinks` memoization (`observe/validate.go`)

### 5.1 Current bottleneck

On Zod, warm no-change `observe.Quick` takes 80–95 ms across ~22,181 records; **54–66 ms (~65%)** is spent in ~4,300 `observe.Resolved` (`filepath.EvalSymlinks`) calls, most of which share parent directories.

### 5.2 Implementation

Inside `observe/validate.go` (called from `Set.Changed(ctx, mode)`), allocate a **pass-local** `resolvedMemo map[string]resolvedEntry` (never persisted across `Changed` calls):

1. When validating an `observe.Resolved` record for `path`:
   * If `path` is already in `resolvedMemo`, reuse its result.
   * Otherwise, split `dir, base := filepath.Split(filepath.Clean(path))`:
     * Resolve `dir` through `resolvedMemo` (calling `filepath.EvalSymlinks(dir)` once per unique directory per pass).
     * If `dir` resolved cleanly to `realDir`, call `os.Lstat(filepath.Join(realDir, base))`:
       * If the leaf is **not** a symlink (`info.Mode()&os.ModeSymlink == 0`), the resolved path is `filepath.Join(realDir, base)` without re-walking ancestor directories.
       * If the leaf **is** a symlink (or `Lstat` fails), fall back to `filepath.EvalSymlinks(path)`.
     * If `dir` did not resolve (missing/error), fall back to `filepath.EvalSymlinks(path)` so error/missing-path semantics stay identical.
   * Store the result in `resolvedMemo[path]`.
2. Both `observe.Quick` and `observe.Full` keep exact freshness: any symlink change on an ancestor directory or leaf file is detected on the next `Changed` call because `resolvedMemo` is discarded when `Changed` returns.

## 6. Pre-`0.12.0` measurements (record in PR description)

Do not ship speculative runtime defaults without measurements. Record all four in the PR description:

1. **`collectCallDeclaration` wall-time check on a `site`-demanding workload:** Time a `site`-demanding workload on Zod with `collectCallDeclaration` enabled vs. disabled. If wall-time savings are under 1 s, describe `0.11.2`'s cold-path speedup strictly as import/module/function-only suites.
2. **`GOGC` sweep (one-shot `lintai check` only):** Measure cold `lintai check` wall time and peak RSS on Zod (light and heavy workloads) at `GOGC=100` (default), `GOGC=200`, and `GOGC=400`, with **no** `GOMEMLIMIT`. Only consider changing the default for one-shot `lintai check` (never `lintai serve`), and only if the wall-time vs. RSS trade-off is clearly favorable.
3. **`finishGeneration` breakdown:** Profile the ~625–754 ms in `backend/typescript/backend.go` `finishGeneration` to identify where the ~450 ms outside `observe.New`/`Union`/`Digest` is spent (`compilerObservations`, `scopeIdentity`, or `sourceDigests`).
4. **Realistic 15–20 rule Mangle evaluation benchmark:** Measure `dispatchRuleJobs` on Zod across three realistic rule suites:
   * **Suite A:** ~15 import/boundary + package/ambient allow-list rules.
   * **Suite B:** Suite A + ~5 call-graph / purity / ambient-use rules (`site_owner`, `calls_or_refs_reach`, `owner_reaches_unresolved`).
   * **Suite C:** Suite B + ~3 export-type / `writer-policy` rules (`module_export`, `call_declaration`, `declaration_member`, `type_contains`).

## 7. Tests and verification gates

### Demand gating (`backend/typescript/` and `internal/tsgo/lintaiapi/`)

* `TestRelationOperationsCoversAllBaseRelations` passes (100% of `schema.mg` base relations mapped, zero extra/stale keys).
* Unit test verifying an unknown relation name in `operationsForRelations` defaults to enabling all operations.
* Strengthened multi-fixture `TestRequestedRelationsMatchFullCollection` passes with non-zero full-collection coverage for every unexempted base relation in `schema.mg` and byte-identical rows + entity anchor/location support.
* Targeted unit tests verifying:
  * Requesting only `ts.module` + `ts.fn` skips `walkFacts` completely (asserting `matchFnRef` is never called) and skips `collectSemanticExports`.
  * Requesting `ts.fn_ref` alone (without `ambient` or `calls`) emits identical `ts.fn_ref` rows to full collection.
  * Requesting `ts.fn_value_escape` alone emits identical rows to full collection.
  * Requesting `ts.call_edge` (without `ts.call_declaration` / `ts.declaration_*` / `ts.location`) skips `collectCallDeclaration` while emitting identical `ts.call_edge` rows.
  * Requesting `ts.site` / `ts.site_owner` preserves all site rows (including export sites and `fn_ref` sites) while still skipping `collectCallDeclaration`.
  * Requesting `ts.location` preserves all entity and site locations (including declarations, exports, and types).

### Symlink memoization (`observe/`)

* Unit tests in `observe/observe_test.go` covering:
  * Multiple `observe.Resolved` records in the same directory (unchanged → `Changed == false`).
  * Leaf file replaced by a symlink or symlink retargeted → `Changed == true`.
  * Ancestor directory replaced by a symlink or retargeted → `Changed == true`.
  * Missing parent directory or broken symlink → matches unmemoized `filepath.EvalSymlinks`.
* Micro-benchmark comparing `Set.Changed(ctx, observe.Quick)` before and after memoization on ~4,000 `observe.Resolved` records.

### Whole-repository gates

* `scripts/sync-tsgo.sh` clean (zero diffs in `internal/tsgo/internal/`).
* `git diff eb0a4de -- backend/typescript/schema.mg backend/typescript/prelude.mg` is empty.
* `go vet $(go list ./... | grep -v /internal/tsgo/internal/)`, `go test -count=1 ./...`, and `go test -race -count=1 ./observe/... ./engine/... ./backend/... ./server/... ./cmd/...` pass.
* `BuilderVersion` matches `packages/lintai/package.json` (`0.11.2`).
* `pnpm build`, all JS package tests, `pnpm smoke:npm`, `pnpm smoke:oxlint`, and `testdata/consumer-module` pass.
* `pnpm bench:g3`: **byte-identical finding and order hashes** to `0.11.1` (`eb0a4de`), with measured before/after numbers for `forced-full-cold` and `singleton-warm`.

## 8. Done when

* All tests and gates in section 7 pass on macOS arm64 and Linux.
* Multi-fixture `TestRequestedRelationsMatchFullCollection` has non-vacuous coverage for every unexempted base relation in `schema.mg` and passes with exhaustive relation-level gating (including anchor/location parity).
* `observe/validate.go` memoizes directory `EvalSymlinks` per `Changed` pass and reduces warm `observe.Quick` latency on Zod with unchanged freshness semantics.
* The PR description records the before/after `pnpm bench:g3` numbers, the `collectCallDeclaration` wall-time check, the `GOGC` sweep, the `finishGeneration` breakdown, and the realistic Suite A/B/C Mangle evaluation timings.
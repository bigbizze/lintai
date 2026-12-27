# LintAI 0.11.1 implementation specification (Rev 2)

- **Status:** implementation record, corrected for linked packages and ambient imports
- **Target release:** 0.11.1
- **Baseline:** `c049d17e4f18d8c8ad2dcc37b2f7852c71399f1a` (`main` after 0.11.0)
- **Platforms:** Linux and macOS, x64 and arm64. Windows stays out of scope.

Bump every package and `rulepack.BuilderVersion` (`internal/rulepack/inputs.go`) to `0.11.1`.

---

## 1. Objectives and non-goals

### Objectives

1. **Fix AST `Name().Text()` panics** on binding-pattern variable declarations (`containerNameForNode`, `expressionFunctionBinding`) and computed declaration names (`declarationTextName`), plus add a panic-recovery boundary in `BuildSnapshot` so an unexpected AST panic returns an error instead of killing `lintai serve`.
2. **Classify resolved ambient and `node:*` imports** via two new base relations (`ts.import_ambient`, `ts.import_ambient_origin`) and one prelude helper (`ts.import_classified`), closing the fail-open gap in package allow-list rules.
3. **Fix `ts.import_package` for `tsconfig` `paths` aliases** so aliases resolving into `node_modules`, including linked packages, report the package name, while nonexternal source outside the workspace and `node_modules` stays unclassified.
4. **Bump the TypeScript producer contract** to `ts-vocabulary/4` and `"typescript-producer-owner-context-2"` in one batch (which changes `catalogIdentity` → `PolicyDigest`, so locked projects get a single re-approval prompt for all semantic changes above).
5. **Align docs, examples, and goldens** for ambient imports, `import_package`, and the runtime `call_unresolved` boundary on factory-returned / destructured closures.

### Not in this release

- **Built-in data producer and rule-created entity locations** (previously deferred from 0.11.0 to 0.11.1) are unscheduled here and remain deferred to a separate specification (`0.11.2+`).
- No interprocedural return-value or destructuring flow analysis in `resolveCallTarget` (deferred until after 0.12.0 incremental extraction design, if ever).
- No change to `mutableFunctionBinding` for object-literal `MethodDeclaration` (`TestGetterReturnedCallablesRemainUnresolved` explicitly asserts `box.method()` resolves to a `call_edge`).
- No `.cts` / `.mts` workspace selection changes (`internal/workspace/files.go`).
- No changes to `internal/tsgo/internal/` (`scripts/sync-tsgo.sh` must remain clean).
- No changes to the rule pack format (`lintai-rules-v1`), rule ABI (`lintai-pure-v1`), lock format (`lintai.rules-lock/5`), serve protocol (`7`), `lintai.toml` schema, or `@lintai/sdk` API.

---

## 2. Read first

- `internal/tsgo/lintaiapi/snapshot.go`: `BuildSnapshot`, `ImportEdge`, `collectImport`, `resolveModuleSpecifier`, `packageNameFromSpecifier`, `externalModule`, `OriginKind*`, `expressionFunctionBinding`, `containerNameForNode`, `propertyNameText`, `mergeSnapshot`, `sortSnapshot`.
- `internal/tsgo/lintaiapi/declaration_maps.go`: `declarationTextName`, `declarationOwnerContext`, `compatibleMappedDeclaration`.
- `internal/tsgo/lintaiapi/facts_test.go`: `TestImportEdgesForEveryForm`, `describeImport`, `TestGetterReturnedCallablesRemainUnresolved`.
- `internal/tsgo/internal/module/types.go`: `ResolvedModule` (`IsExternalLibraryImport`, `PackageId`).
- `backend/typescript/backend.go`: `describe` (stamp and contract string).
- `backend/typescript/schema.mg`: `import_edge` through `import_opaque`, `external_call`.
- `backend/typescript/prelude.mg`: `import_runtime` through `imports_reach`.
- `backend/typescript/facts.go`: `emitSnapshot` import emission loop.
- `backend/typescript/backend_test.go`: `TestRequestedRelationsMatchFullCollection`.
- `cmd/lintai/golden_parity_test.go` and `testdata/golden/`.
- `testdata/fixtures/relation-examples/a2-imports/rules/approved-packages.ts`.
- `docs/api.md` and `docs/examples.md`.

---

## 3. Fix AST `Name().Text()` panics & add extraction recovery

### 3.1 Root causes

1. **`containerNameForNode` (`snapshot.go:3114`):** On `ast.IsVariableDeclaration(parent)`, checks `parent.Name() != nil` without checking `ast.IsIdentifier(parent.Name())`, then calls `parent.Name().Text()`. Panics on `const { a } = { a: () => 1 };` and `const { prototype } = class { m() {} };`.
2. **`expressionFunctionBinding` (`snapshot.go:3050`):** On `ast.IsVariableDeclaration(parent)`, checks `(expression == node || ast.IsIdentifier(parent.Name()))` and then calls `parent.Name().Text()`. When `expression == node`, a binding pattern passes and panics on `const { name } = () => 1;` and `const { length } = function () {};`.
3. **`declarationTextName` (`declaration_maps.go:467`):** Calls `node.Name().Text()` without guarding non-identifier property names (such as computed `[Symbol.iterator]` methods), which can panic inside `declarationOwnerContext` / `compatibleMappedDeclaration`.

### 3.2 Fixes

1. **`containerNameForNode` (`snapshot.go`):** Require `ast.IsIdentifier(parent.Name())` in the `ast.IsVariableDeclaration(parent)` branch.
2. **`expressionFunctionBinding` (`snapshot.go`):** Require `ast.IsIdentifier(parent.Name())` unconditionally in the `ast.IsVariableDeclaration(parent)` branch (drop the `expression == node ||` bypass).
3. **`declarationTextName` (`declaration_maps.go`):** Delegate to `propertyNameText(node.Name().AsNode())` when `ast.IsPropertyName(node.Name().AsNode())`, or return `node.Name().Text()` only for identifier/private-identifier/literal nodes (returning `""` otherwise).
4. **Audit remaining `Name().Text()` call sites in `internal/tsgo/lintaiapi/`:** Check every remaining `.Name().Text()` call across `snapshot.go`, `semantic.go`, `ambient.go`, and `declaration_maps.go` and guard any unguarded call site that can reach a binding pattern or computed property name.
5. **Panic recovery at the extraction boundary (`BuildSnapshot` in `snapshot.go`):** Wrap `buildSnapshotAttempt` in a `defer/recover` that converts an unexpected panic into a returned error naming the panic value and, when available, the file currently being extracted (stored on the active extractor / request context). That prevents a future compiler/AST edge case from crashing a live `lintai serve` process while still failing tests and `lintai check` loudly with exit code 3.

---

## 4. Ambient & `node:*` imports (`ts-vocabulary/4`)

### 4.1 Collector changes (`internal/tsgo/lintaiapi/snapshot.go`)

Add:

```go
type AmbientImportOrigin struct {
	OriginKind string
	Origin     string
}
```

Add two fields to `ImportEdge`:
- `AmbientModule string`
- `AmbientOrigins []AmbientImportOrigin`

In `collectImport`, when `resolveModuleSpecifier` is not resolved, use the checker's symbol lookup on the actual module specifier so that import attributes select the right ambient declaration. If the lookup does not recognize a `require()` expression, use `ResolveExternalModuleName` as a fallback for that form.

1. **Declared module name (`AmbientModule`):**
   - Use `ast.GetNonAugmentationDeclaration(symbol)` and take its string-literal module name. A wildcard module augmented by a relative declaration keeps the wildcard name.
   - **No `symbol.Name()` fallback:** If the non-augmentation declaration is not a string-literal `ModuleDeclaration`, leave `AmbientModule = ""` and `AmbientOrigins = nil` (do not emit `import_ambient`, so a non-ambient file symbol can never leak a quoted absolute path into facts).
   - This produces `"node:fs"`, `"node:fs/promises"`, `"fs"`, `"$app/navigation"`, `"virtual:env"`, and `"*.css"` (the declared pattern for wildcard ambient modules). A re-exported call can name the target's ambient module instead.
2. **Declaring origins (`AmbientOrigins`):**
   - Only populated when `AmbientModule != ""`.
   - For each `decl` in `symbol.Declarations()`:
     - Call `e.externalModule(decl)` (which inspects `decl.Parent` upward, skipping `decl` itself), returning `(/package, "node")`, `(/package, "fwk")`, `(/declaration_file, "src/ambient.d.ts")`, or `(/lib, "lib")`.
     - If `e.externalModule(decl)` returns `("", "")` (e.g., `declare module "x"` inside a regular workspace `.ts` file), resolve `file := ast.GetSourceFileOfNode(decl)` and emit `(OriginKindSourceFile, e.relativePath(normalizeSlash(file.FileName().AsString())))`.
     - Skip empty pairs; never emit `/ambient_module` as a declaring origin.
   - Sort `AmbientOrigins` by `(OriginKind, Origin)` and deduplicate (`slices.Compact`).
3. Keep `Internal = false`, `Unresolved = false`, `Package = ""`, and `ToPath = specifier`.
4. Ensure `sortSnapshot` / `mergeSnapshot` preserve deterministic ordering of `AmbientOrigins`.

### 4.2 Fix `ts.import_package` for `paths` aliases & align with `ts.external_call`

Extract a shared helper in `internal/tsgo/lintaiapi/snapshot.go`:

```go
// packageNameFromNodeModulesPath extracts the npm package name from the last
// "/node_modules/" segment of fileName, normalizing @types/scope__name -> @scope/name
// and @types/name -> name unless keepTypesPrefix is true.
func packageNameFromNodeModulesPath(fileName string, keepTypesPrefix bool, cs tspath.CaseSensitivity) (string, bool)
```

Use it in both `externalModule` (with `keepTypesPrefix = false`, through the shared per-file classification) and `collectImport`. Determine the workspace target by resolving symlinks and testing against the physical workspace root independently of package classification, so `preserveSymlinks` does not change `import_internal` or `ToPath` and an import can be both internal and a package:

1. **Path first (aligned with `externalModule` / `external_call`):** Try `ResolvedFileName`, then `OriginalPath`, each trimmed to the path below the workspace root when inside the workspace, using `packageNameFromNodeModulesPath` (case-aware via `CaseSensitivity`) and retaining `@types/` for direct `@types/` specifiers. Trimming prevents an ancestor `node_modules` directory from counting as a package. `OriginalPath` retains the node_modules link name when resolution follows a symlink. If neither path names a package but the resolved physical file is classified as a `node_modules` package (for example, a workspace symlink pointing into `node_modules`), fall back to the physical `node_modules` package name (retaining `@types/` for direct `@types/` specifiers).
   - Fixes `paths` aliases like `"#pkg": ["./node_modules/realpkg/dist/index.d.ts"]` → `"realpkg"` (not `"#pkg"`).
   - Aligns npm aliases (`"my-alias": "npm:real-pkg"`) with `ts.external_call` when the declaration is under `node_modules`, because both use the last `/node_modules/` directory name.
   - Maps `node_modules/@types/foo` → `"foo"` and `node_modules/@types/scope__pkg` → `"@scope/pkg"`, while keeping `"@types/foo"` when the specifier itself starts with `"@types/"`.
2. **Package identity fallback:** If no node_modules path identifies a package, use the normalized `resolved.PackageId.Name` for a workspace-internal target or an external-library import. For an external-library import with no package ID, use `packageNameFromSpecifier(specifier)`.
3. **External non-package path:** Otherwise (`!resolved.IsExternalLibraryImport` and not under `/node_modules/`—for example `../../shared/x.ts` or a `paths` alias `"@shared/*": ["../shared/*"]` pointing outside the workspace): leave `packageName = ""` so the import remains unclassified (caught by `!ts.import_classified(Site)`).

### 4.3 Schema, prelude, and emission (`backend/typescript/`)

#### `backend/typescript/schema.mg`

1. Update `import_package` doc string:
   `doc("Resolved physical package name, including workspace packages when applicable; ambient module declarations use import_ambient.")`
2. Add two base relations after `import_package`:

```prolog
Decl import_ambient(Site, Module)
  descr [
    extensional(),
    doc("Import resolved to a declared ambient module without physical file resolution. Module is the declared module name (pattern for wildcards). An /ambient_module external_call uses the target declaration's module, which can differ when the imported module re-exports the target, so a name join can miss calls."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Module, "Module")
  ].

Decl import_ambient_origin(Site, OriginKind, Origin)
  descr [
    extensional(),
    doc("Declaring file or package origin of a resolved ambient module; multiple rows may appear under module augmentation."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(OriginKind, "OriginKind"),
    arg_representation(OriginKind, "name"),
    arg_allowed_name(OriginKind, "lib"),
    arg_allowed_name(OriginKind, "package"),
    arg_allowed_name(OriginKind, "declaration_file"),
    arg_allowed_name(OriginKind, "source_file"),
    arg(Origin, "Origin")
  ].
```

#### `backend/typescript/facts.go`

In `emitSnapshot`'s `snapshot.ImportEdges` loop:
- If `edge.AmbientModule != ""`: emit `import_ambient(id, str(edge.AmbientModule))`.
- For each `origin` in `edge.AmbientOrigins`: validate `kind, err := name(origin.OriginKind)` and emit `import_ambient_origin(id, kind, str(origin.Origin))`.

#### `backend/typescript/prelude.mg`

Add `import_classified`:

```prolog
Decl import_classified(Site).
import_classified(Site) :- import_internal(Site).
import_classified(Site) :- import_unresolved(Site).
import_classified(Site) :- import_package(Site, _).
import_classified(Site) :- import_ambient(Site, _).
```

#### `backend/typescript/backend.go`

Bump the producer stamp and contract version in `describe()`:
- Implementation stamp: `"typescript-producer-owner-context-2"`
- Contract version: `"ts-vocabulary/4"`

Because `catalogIdentity` (`engine/catalog.go:147`) hashes the full `ProducerDescription` into `PolicyDigest` (`engine/lock.go:212`), locked repositories must review the upgrade. When retaining their existing inputs, they then run `lintai build-rules` followed by `lintai lock`.

---

## 5. Documentation, examples, and release notes

1. **`docs/api.md`:**
   - Document `ts.import_ambient(Site, Module)`, `ts.import_ambient_origin(Site, OriginKind, Origin)`, and prelude helper `ts.import_classified(Site)`.
   - Under `call_unresolved` and `call_declaration`, document the runtime-resolution boundary for factory-returned and destructured closures (`const { a } = make(); a();` and `const h = make(); h.a();`):
     - `resolveCallTarget` intentionally does not perform interprocedural return-value or points-to analysis, so these sites emit `ts.call_unresolved`.
     - `ts.calls_or_refs_reach` still traverses closures created inside `make()` via `ts.fn_ref`.
     - `ts.call_declaration` + `ts.declaration_fn` is **declaration provenance, not sound runtime target resolution** (it selects only one branch on conditional returns and cannot detect post-creation property mutation).
2. **`docs/examples.md` and `testdata/fixtures/relation-examples/a2-imports/rules/approved-packages.ts`:**
   - Update the approved-packages example and fixture test expectations so it fails closed on ambient/`node:*` imports (`ts.import_ambient`) and unclassified/unresolved imports (`!ts.import_classified(Site)` or `ts.import_unresolved(Site)`).
3. **PR description / GitHub Release notes:**
   - User docs remain present-tense (do not add `CHANGELOG.md` or migration sections to user docs, matching `1ca9107`).
   - Document in the PR description and `v0.11.1` GitHub Release notes:
     - After reviewing the `ts-vocabulary/4` upgrade, locked repos retaining their inputs run `lintai build-rules` then `lintai lock`.
     - `ts.import_package` values change for `tsconfig` `paths` aliases pointing into `node_modules` (now the package directory name); nonexternal source outside the workspace and `node_modules` is unclassified.
     - New relations `ts.import_ambient`, `ts.import_ambient_origin`, and helper `ts.import_classified`.
     - Panic fixes for binding-pattern initializers and computed declaration names.

---

## 6. Tests, goldens, and verification gates

### Panic regressions & recovery (`internal/tsgo/lintaiapi/`)

- Add `TestBindingPatternAndComputedNameDoNotPanic` covering:
  - `export function p() { const { a } = { a: () => 1 }; return a; }`
  - `export function q() { const { nested: { a } } = { nested: { a: () => 1 } }; return a; }`
  - `export function r() { const { prototype } = class { m() {} }; return prototype; }`
  - `export function s() { const { name } = () => 1; return name; }`
  - `export function t() { const { length } = function () {}; return length; }`
  - `export function u() { const [a] = [() => 1]; return a; }`
  - Declaration-map matching on a class with a computed method name (`[Symbol.iterator]() {}`).
- Add a unit test verifying that `BuildSnapshot`'s recovery boundary converts a simulated panic into a returned error without crashing the process.

### Ambient imports & `paths` resolution (`internal/tsgo/lintaiapi/` and `backend/typescript/`)

- Extend `TestImportEdgesForEveryForm` and add `TestAmbientImportsAndPathsPackageResolution` covering:
  - `node:fs`, `node:fs/promises`, `fs`, `fs/promises` (with `@types/node` multi-block `declare module "node:fs"` augmentation) → `import_ambient` with exact module name, deduplicated `import_ambient_origin(Site, /package, "node")`, no `import_package`, no `import_unresolved`.
  - All import forms: static, `import type`, re-export, dynamic `import()`, `import = require(...)`, `require(...)`.
  - Local `src/ambient.d.ts` declaring `"server-only"`, `"$app/navigation"`, `"virtual:foo"`, and wildcard `"*.css"` → `import_ambient(Site, "*.css")` for `./x.module.css`, `import_ambient_origin(Site, /declaration_file, "src/ambient.d.ts")`.
  - Regular workspace `.ts` file with `declare module "inline:mod"` → `import_ambient_origin(Site, /source_file, "src/...")`.
  - Augmentation across two files (`@types/fwk` + `src/ambient.d.ts`) → one `import_ambient` row, two sorted `import_ambient_origin` rows.
  - `tsconfig` `paths` alias `"#pkg": ["./node_modules/realpkg/dist/index.d.ts"]` → `import_package(Site, "realpkg")`.
  - `tsconfig` `paths` alias `"@shared/*": ["../shared/*"]` resolving outside the workspace and `node_modules` → **no** `import_package`, **no** `import_internal`, **no** `import_ambient`, **no** `import_unresolved`, and `!ts.import_classified(Site)` holds.
  - npm alias in `node_modules/my-alias/package.json` (`"name": "real-pkg"`) → `import_package` and `external_call` report the same package name (`"my-alias"`).
  - `@types/foo` and `@types/scope__pkg` → `import_package` emits `"foo"` / `"@scope/pkg"`; direct `import type * as T from "@types/foo"` preserves `"@types/foo"`.
  - `import_ambient` joins cleanly with `ts.external_call(CallSite, /ambient_module, Module, _)` in an end-to-end Mangle rule test.
- `TestRequestedRelationsMatchFullCollection` in `backend/typescript/backend_test.go` passes with both new base relations included and verified under single-relation demand.

### Golden files (`testdata/golden/`)

- Run `LINTAI_UPDATE_GOLDEN=1 go test ./cmd/lintai -run TestGoldenParity` if any golden in `testdata/golden/` changes, and inspect every line of the diff (`git diff testdata/golden/`) to confirm only intentional `import_ambient` / `import_ambient_origin` / `import_package` changes appear.

### Whole-repository gates

- `scripts/sync-tsgo.sh` clean (no diffs in `internal/tsgo/internal/`).
- `go vet $(go list ./... | grep -v /internal/tsgo/internal/)`, `go test -count=1 ./...`, and `go test -race -count=1 ./engine/... ./backend/... ./server/... ./cmd/...` pass.
- `BuilderVersion` matches `packages/lintai/package.json` (`0.11.1`).
- `pnpm build`, all JS package tests, `pnpm smoke:npm`, `pnpm smoke:oxlint`, and `testdata/consumer-module` pass.
- `pnpm bench:g3` passes all finding/order hashes with no regression.

---

## 7. Done when

- All tests, golden reviews, and gates in section 6 pass on macOS arm64 and Linux.
- `containerNameForNode`, `expressionFunctionBinding`, and `declarationTextName` no longer panic on binding-pattern initializers or computed names, and `BuildSnapshot` recovers unexpected panics cleanly.
- `ts.import_ambient`, `ts.import_ambient_origin`, `ts.import_classified`, and the `paths` `import_package` fixes ship under `ts-vocabulary/4` (`typescript-producer-owner-context-2`).
- `docs/api.md`, `docs/examples.md`, and `a2-imports/rules/approved-packages.ts` reflect the new import relations and document the factory-closure `call_unresolved` boundary accurately.

# Bundle fact producer in lintai

Status: proposed prototype (1-2 day spike). Baseline: lintai 0.14.0 (`7110d24`), esbuild `v0.25.12`.

---

## 1. Problem and goal

LintAI's TypeScript producer (`ts.*`) analyzes workspace source files and stops at `node_modules`. That leaves two blind spots:

1. **Client bundle isolation:** Source-level import rules cannot distinguish a server-only or restricted module that survives bundling and tree-shaking into a browser artifact from an import that is completely tree-shaken out.
2. **Third-party `node_modules` capabilities:** `ts.owner_calls_package` and `ts.external_call` stop at package boundaries, requiring a manually maintained package-capability table to detect `fetch`, `Date.now()`, `Math.random()`, `process.env`, or Node built-ins hidden inside npm dependencies.

**Goal:** Build a prototype Go `backend.Producer` under namespace `bundle` that invokes `esbuild` in-process (`github.com/evanw/esbuild/pkg/api`, already in `go.mod`), scans the post-tree-shaking JS output with `internal/tsgo`'s parser and source-map decoder, and composes with `backend/typescript` in `engine.Open(...)` to enforce:

1. Browser bundle isolation (proving restricted workspace or server-only files do not survive into a client bundle), and
2. Real `node_modules` and transitive ambient detection for targeted pure modules.

### Scope and non-goals for this prototype

- **Browser targets only:** Prototype targets `Platform: api.PlatformBrowser`. `node` targets (including module-bound `node:crypto`/`node:perf_hooks`/`node:process`/`node:timers` imports), `neutral` targets, custom `Aliases`, and custom browser ambient extensions (`XMLHttpRequest`, `WebSocket`, `localStorage`, `sessionStorage`, `indexedDB`) are deferred until after the spike proves out.
- **No Datalog reachability closure:** With `Splitting: false` and one output per entry point, `esbuild` already computes exact post-tree-shaking reachability from each `EntryFile`. Keying output and ambient facts directly by `(Target, EntryFile, InputFile, ...)` avoids Datalog transitive-closure blowup and 0-byte re-export barrel breaks (`index.js` re-export files that contribute 0 bytes to the output).
- **Scaling boundary of one-entry-per-file:** This design targets whole-app entry points (for client isolation) and focused pure-module sets (tens to low hundreds of files, such as `packages/shared/src/utils/**`). Per-file `node_modules` attribution across thousands of files in a single app is out of scope; if needed later, use LintAI's 2-arity `imports_reach/2` virtual closure over `module_imports/2` with one producer namespace per target, retaining 0-byte re-export files as intermediate hops.
- **No CFG, dominator, or data-flow analysis:** Path-sensitive ordering and value-flow checks (such as proving a check dominates a write) belong to a separate prototype.
- **No live-editor incremental reuse:** `ReusableFromObservations` stays `false` for the spike; CLI / CI driver execution comes first.
- **No dynamic `import(expr)`, `require(expr)`, `globalThis[expr]`, `eval`, or `new Worker(new URL(...))` resolution.**

---

## 2. Read first

- `backend/backend.go`: `Producer`, `CollectionRequest`, `Generation`, `GenerationMetadata`.
- `facts/catalog.go`, `facts/schema_catalog.go`, `facts/builder.go`: `ProducerDescription`, `arg_representation`, `arg_allowed_name`, `arg_role`, `normalizedPath`.
- `engine/catalog.go`, `engine/rules.go`: `engine.Open`, `captureGenerationMetadata`, `rulepack.WithOperationPack`.
- `internal/canonical/canonical.go`: allowed primitive types in `EffectiveConfiguration` and `GenerationMetadata.Scope`.
- `internal/ambient/ambient.go`: `Builtin()` `(Source, Capability)` registry.
- `internal/tsgo/lintaiapi/ambient.go`: `globalObjectNames`, `isAmbientCandidatePosition`, zero-argument `new Date()` matching.
- `internal/tsgo/internal/sourcemap/decoder.go` and `internal/tsgo/internal/ast/positionmap.go`: V3 VLQ source-map decoding and UTF-8-byte to UTF-16-column conversion.
- `internal/rulepack/build.go` and `testdata/consumer-module/main.go`: external multi-producer session wiring and in-memory rule pack compilation.

---

## 3. Architecture and deliverables

LintAI `0.14.0+` binds multiple independent `backend.Producer` instances in one session:

```go
tsProducer := typescript.New(tsOpts)
bundleProducer := bundle.New(bundleOpts)
session, err := engine.Open(engine.Config{WorkspaceRoot: workspaceRoot}, tsProducer, bundleProducer)
```

Rules join `bundle.*` and `ts.*` on normalized workspace-relative paths without changing `backend/typescript`.

### Dependencies
Zero new Go dependencies are required:
- `github.com/evanw/esbuild/pkg/api` (`v0.25.12`, already in `go.mod`) for in-process bundling, tree-shaking, metafile generation, and external source maps.
- `internal/tsgo` parser, binder, UTF-8-to-UTF-16 position map, and `internal/tsgo/internal/sourcemap` V3 VLQ decoder. Do **not** use `github.com/go-sourcemap/sourcemap`: its `pushValue()` drops `(line 1, col 0)` mappings and duplicates previous-file coordinates onto unmapped bundler helper lines, which silently misattributes ambients to the previous file in the bundle.
- `internal/ambient.Builtin()` for canonical `(Source, Capability)` definitions.

### Implementation deliverables
1. **`internal/tsgo/lintaiapi` JS bundle scan and source-map helpers:** Export a narrow helper from `lintaiapi` (since `internal/tsgo/internal/*` is not directly importable from `backend/bundle`) that:
   - parses emitted ES2022 JS and binds lexical scopes using the vendored `tsgo` parser/binder,
   - scans for `internal/ambient.Builtin()` global references/calls with UTF-8 byte offsets converted to 0-based UTF-16 `(line, column)`, and
   - decodes V3 `.js.map` mappings via `internal/tsgo/internal/sourcemap.DecodeMappings`.
2. **`backend/bundle` producer:** Implements `backend.Producer` under namespace `"bundle"`.
3. **Standalone spike driver (`cmd/lintai-bundle-spike`):** `cmd/lintai/main.go` currently allows only `lintai.typescript`, and `engine.Open` never builds `.lintai/rules.json`. The spike driver:
   - reads target config from a dedicated spike config file (never adding `[producers.bundle]` to `lintai.toml`, which `cmd/lintai` rejects),
   - compiles external rule `.ts` files via `rulepack.Compile` (using a rule directory that resolves `@lintai/sdk`) and attaches the compiled pack via `rulepack.WithOperationPack(ctx, pack)`,
   - sets `engine.Config{Explain: true}` when `--explain` is passed, and
   - runs `session.Check(ctx)` or `session.Facts(ctx, ...)` without writing to the target workspace.

---

## 4. Producer configuration

```go
type Target struct {
	Name        string            // Stable target ID, e.g. "web-app", "shared-utils"
	EntryPoints []string          // Workspace-relative file paths (globs expanded before New)
	MainFields  []string          // Optional override; defaults to browser order (e.g. ["browser", "module", "main"])
	Format      string            // "esm" (default) | "cjs"
	External    []string          // Optional external package patterns
	Loaders     map[string]string // Merged over default LoaderEmpty asset stubs (e.g. {".js": "jsx"})
	Define      map[string]string // Merged over production defaults
	Tsconfig    string            // Optional tsconfig path relative to workspace root
}

type Options struct {
	Targets            []Target
	ReportTypeofGuards bool // Default false: skip `typeof <ambient>` feature checks unless true
	ReportNodeEnvReads bool // Default false: skip `process.env.NODE_ENV` reads unless true
}
```

### Configuration validation
- Reject empty `Target.Name`, duplicate `Target.Name`, empty `EntryPoints`, or two entry points in the same target that resolve to the same output path (for example `src/a.ts` and `src/a.tsx` in the same directory).
- Apply production `Define` defaults unless overridden by `target.Define`:
  - `"process.env.NODE_ENV": "\"production\""`
  - `"import.meta.env.DEV": "false"`
  - `"import.meta.env.PROD": "true"`
  Without these defines, `esbuild` bundles development builds (such as `react-dom.development.js`) and retains dev-only branches.

---

## 5. Extraction pipeline

For each configured `Target`:

### Step 1: In-process `esbuild.Build` with two plugins
Call `api.Build` with:
- `AbsWorkingDir: request.WorkspaceRoot` (canonical physical directory from `engine.Open`)
- `Outbase: request.WorkspaceRoot`
- `Outdir: filepath.Join(request.WorkspaceRoot, ".lintai-bundle-virtual-out")` (virtual path; required by `esbuild` when `Sourcemap` is `api.SourceMapExternal` even with `Write: false`)
- `EntryPoints: target.EntryPoints`
- `Platform: api.PlatformBrowser`
- `MainFields: target.MainFields` (when non-empty; note `["browser", "module", "jsnext:main", "jsnext", "main"]` can be configured to match Vite/Rollup resolution where needed)
- `Format: api.FormatESModule` (default)
- `Target: api.ES2022`
- `Bundle: true`
- `Write: false`
- `Metafile: true`
- `TreeShaking: api.TreeShakingTrue`
- `Splitting: false` (one `.js` + `.js.map` output per entry point)
- `Sourcemap: api.SourceMapExternal`
- `SourcesContent: api.SourcesContentExclude`
- `MinifySyntax: true`, `MinifyIdentifiers: false`, `MinifyWhitespace: false` (`MinifySyntax: true` folds dead `if (false)` and `NODE_ENV === "development"` branches while preserving global identifiers and readable output)
- Default `api.LoaderEmpty` stubs for non-JS assets (`.css`, `.scss`, `.sass`, `.less`, `.svg`, `.png`, `.jpg`, `.jpeg`, `.gif`, `.webp`, `.avif`, `.ico`, `.woff`, `.woff2`, `.ttf`, `.otf`, `.eot`), merged with `target.Loaders`.

**Plugin 1: `strip-input-sourcemaps` (`OnLoad` on all `.js`, `.mjs`, `.cjs` files)**
- Scope to **all** loaded `.js`, `.mjs`, and `.cjs` files (not only `node_modules`), because workspace symlinks resolve to `packages/*/dist/*.js` files that also carry `sourceMappingURL` pragmas pointing to `src/*.ts` files absent from `output.Inputs`.
- Strip both `#` and legacy `@` single-line (`//# sourceMappingURL=...`) and block (`/*# sourceMappingURL=... */`) pragmas.
- If a file has no pragma, return empty `api.OnLoadResult{}` (`Contents: nil`) so `esbuild` loads it natively with zero extra allocation.
- If stripped, return `Contents: &stripped` with `Loader: api.LoaderDefault` so configured extension loaders (such as `.js -> jsx`) still apply.

**Plugin 2: `stub-node-builtins` (`OnResolve` + `OnLoad`)**
- In `OnResolve`:
  1. If `args.PluginData` carries the plugin's recursion-guard sentinel, return empty `api.OnResolveResult{}` immediately.
  2. Delegate to `build.Resolve(args.Path, ...)` first with the recursion guard set, preserving `ResolveDir`, `Importer`, `Kind`, and `Namespace`.
  3. Only if native browser resolution fails (`len(res.Errors) > 0`) **and** `args.Path` is a Node built-in (`node:*` or a bare Node built-in module name), intercept it. This preserves installed browser polyfills (`events`, `buffer`, `url`, etc.) and `package.json` `"browser": { "fs": false }` disable mappings.
  4. Resolve each intercepted import to a distinct per-`(Importer, CanonicalBuiltin)` virtual path in namespace `lintai-node-builtin` with `SideEffects: api.SideEffectsFalse`, recording `stubKey -> { ImporterFile, Specifier }` in memory (where `Specifier` is normalized without a leading `node:` prefix, e.g. `"fs"`, `"fs/promises"`, `"child_process"`).
- In `OnLoad` (namespace `lintai-node-builtin`):
  - Return `Contents: ptr("module.exports = {};")` with `Loader: api.LoaderJS`. Using CommonJS avoids ESM named-export build errors (`import { readFileSync } from "node:fs"`) while allowing `esbuild` to tree-shake unused imports (`bytesInOutput == 0`) and retain live ones (`bytesInOutput > 0`).

**Failure handling:**
- Any remaining `esbuild` build error fails `Prepare` closed rather than emitting a partial snapshot.

### Step 2: Metafile normalization and output indexing
Parse `result.Metafile` JSON and index `result.OutputFiles` (whose `Path` is absolute) against `meta.Outputs` (whose keys are relative to `AbsWorkingDir`) by canonicalizing both relative to `request.WorkspaceRoot`.

For each output in `meta.Outputs` that has an `entryPoint`:
- Normalize `EntryFile` to a clean workspace-relative forward-slash path.
- For each `(rawInput, stats)` in `output.Inputs` where `stats.BytesInOutput > 0`:
  - **Virtual built-in stub (`lintai-node-builtin:<stubKey>`):** Look up `{ ImporterFile, Specifier }` from Plugin 2's table and emit:
    - `node_builtin_use(Target, EntryFile, ImporterFile, Specifier)`
    - `input_ambient(Target, EntryFile, ImporterFile, /node_builtin, /import)`
    Do not emit the stub itself as a `/workspace` or `/package` input.
  - **Other virtual inputs:** Classify inputs with an `esbuild` namespace prefix such as `(disabled):...`, `dataurl:...`, or `<runtime>` as `Kind = /virtual`.
  - **Filesystem inputs:** Strip any trailing `?query` or `#hash` suffix (`esbuild` `IgnoredSuffix`, e.g. `.svg?react`) before normalizing the file path lexically with forward slashes relative to `request.WorkspaceRoot`.
    - If the normalized path contains a `node_modules/` segment anywhere (handling both `node_modules/pkg/...` and worktree paths like `../repo/node_modules/pkg/...`), classify as `Kind = /package` and extract `Pkg` from the last `node_modules/` segment (preserving `@scope/name`).
    - Otherwise classify as `Kind = /workspace`.
  - Emit `output_input(Target, EntryFile, InputFile, Bytes)`, `input_kind(Target, InputFile, Kind)`, and (for `/package`) `input_package(Target, InputFile, Pkg)`.
- **Surviving external imports only:** From `output.Imports` (not `meta.Inputs[*].Imports`, where `esbuild` marks erased type-only TypeScript imports as `external: true`), for each `imp` with `imp.External`:
  - Map `imp.Kind` (`"import-statement"` -> `/import`, `"require-call"` -> `/require`, `"dynamic-import"` -> `/dynamic`, other -> `/other`).
  - Emit `output_external_import(Target, EntryFile, imp.Path, Kind)`.

### Step 3: Post-tree-shaking ambient scan and source-map attribution
For each entry output `.js` and its paired `.js.map` in `result.OutputFiles`:

1. **Parse and bind:** Parse the emitted `.js` with `internal/tsgo`'s JS parser and bind lexical scopes (handling hoisted `var` and `function` declarations, `let`/`const`, `class`, parameters, `catch`, object/array destructuring, and surviving external `import` bindings).
2. **Walk candidate positions:** Reuse `isAmbientCandidatePosition`-style checks to exclude non-reference positions (property names on non-global objects like `obj.fetch`, object literal keys `{ fetch: x }`, class member names, and labels).
3. **Match `internal/ambient.Builtin()`:**
   - Check bare global identifiers and member accesses on `window`, `globalThis`, `self`, and `global` (matching `globalObjectNames` in `internal/tsgo/lintaiapi/ambient.go`).
   - Enforce `Matcher.Form` and `Matcher.ArgCount` strictly: `new Date()` (`FormConstruct`, `ArgCount == 0`) matches `(/clock, /construct_now)`, while `new Date(value)` with arguments does **not** match. `Date()` (`FormCall`) matches `(/clock, /construct_now)` regardless of argument count.
   - Canonical built-in `(Source, Capability)` examples from `internal/ambient.Builtin()`:
     - `(/clock, /now)`, `(/clock, /construct_now)`
     - `(/env, /read)`
     - `(/random, /number)`, `(/random, /uuid)`, `(/random, /bytes)`
     - `(/crypto, /subtle)`
     - `(/network, /fetch)`
     - `(/timer, /schedule)`
     - `(/process, /cwd)`, `(/process, /argv)`
   - Skip any `typeof <target>` unary expression (including member chains like `typeof process.env` and `typeof window.fetch`; note `MinifySyntax: true` rewrites `typeof x !== "undefined"` to `typeof x < "u"`, so matching the `typeof` unary node itself handles both forms) unless `ReportTypeofGuards` is `true`.
   - Skip `process.env.NODE_ENV` reads unless `ReportNodeEnvReads` is `true`.
4. **Source-map attribution via `internal/tsgo/internal/sourcemap`:**
   - Decode `.js.map` mappings once via `sourcemap.DecodeMappings`.
   - Normalize each `"sources"` entry in `.js.map`: for file entries, run `url.PathUnescape`, resolve relative to `filepath.Dir(outputMap.Path)`, strip any `?query`/`#hash` suffix, and normalize to `filepath.ToSlash(filepath.Rel(request.WorkspaceRoot, absPath))`.
   - For each ambient match, convert its UTF-8 byte offset in the emitted `.js` to 0-based UTF-16 `(genLine, genCol)` using `tsgo`'s `positionmap`.
   - Find the mapping segment on the **exact same** `genLine` with the greatest `GeneratedCharacter <= genCol`.
   - If no same-line segment exists or `!mapping.IsSourceMapping()` (1-field unmapped bundler glue such as `__esm` / `__commonJS`), treat as bundler runtime glue and skip (never fall back to a previous line or previous file).
   - Otherwise resolve `InputFile = normalizedSources[mapping.SourceIndex]`:
     - If `InputFile` is present in `output.Inputs`: emit `input_ambient(Target, EntryFile, InputFile, Source, Capability)`.
     - Otherwise: emit `non_input_ambient(Target, EntryFile, InputFile, Source, Capability)`.

---

## 6. Fact schema (`bundle` namespace)

All declarations omit the `bundle.` prefix; the engine qualifies them as `bundle.*`. Every `name` argument declares `arg_representation(..., "name")` and `arg_allowed_name(...)` matching `@lintai/sdk` `dl.name()` syntax (`^[a-z][a-z0-9_]*$`). Every integer argument declares `arg_representation(..., "integer")`.

`InputFile` intentionally omits `arg_role(..., "path")` because `/virtual` entries (such as `(disabled):...` or `<runtime>`) do not satisfy `facts/builder.go`'s `normalizedPath` check; `lintai.glob` operates on plain strings regardless of `arg_role`. `EntryFile` and `ImporterFile` keep `arg_role(..., "path")`.

```mangle
Decl target(Target, Platform)
  descr [
    extensional(),
    doc("A configured bundle target and its platform."),
    arg(Target, "Target"),
    arg(Platform, "Platform"),
    arg_representation(Platform, "name"),
    arg_allowed_name(Platform, "browser")
  ].

Decl entry(Target, EntryFile)
  descr [
    extensional(),
    doc("An entry point file for a bundle target."),
    arg(Target, "Target"),
    arg(EntryFile, "EntryFile"),
    arg_role(EntryFile, "path")
  ].

Decl output_input(Target, EntryFile, InputFile, Bytes)
  descr [
    extensional(),
    doc("InputFile contributed Bytes (> 0) to the tree-shaken bundle output for EntryFile."),
    arg(Target, "Target"),
    arg(EntryFile, "EntryFile"),
    arg_role(EntryFile, "path"),
    arg(InputFile, "InputFile"),
    arg(Bytes, "Bytes"),
    arg_representation(Bytes, "integer")
  ].

Decl input_kind(Target, InputFile, Kind)
  descr [
    extensional(),
    doc("Classification of a retained InputFile."),
    arg(Target, "Target"),
    arg(InputFile, "InputFile"),
    arg(Kind, "Kind"),
    arg_representation(Kind, "name"),
    arg_allowed_name(Kind, "workspace"),
    arg_allowed_name(Kind, "package"),
    arg_allowed_name(Kind, "virtual")
  ].

Decl input_package(Target, InputFile, Pkg)
  descr [
    extensional(),
    doc("npm package name for a /package input (e.g. \"date-fns\" or \"@scope/pkg\")."),
    arg(Target, "Target"),
    arg(InputFile, "InputFile"),
    arg(Pkg, "Pkg")
  ].

Decl output_external_import(Target, EntryFile, Specifier, Kind)
  descr [
    extensional(),
    doc("Runtime import surviving in EntryFile's emitted bundle output that remained external."),
    arg(Target, "Target"),
    arg(EntryFile, "EntryFile"),
    arg_role(EntryFile, "path"),
    arg(Specifier, "Specifier"),
    arg(Kind, "Kind"),
    arg_representation(Kind, "name"),
    arg_allowed_name(Kind, "import"),
    arg_allowed_name(Kind, "require"),
    arg_allowed_name(Kind, "dynamic"),
    arg_allowed_name(Kind, "other")
  ].

Decl node_builtin_use(Target, EntryFile, ImporterFile, Specifier)
  descr [
    extensional(),
    doc("Node built-in module imported by ImporterFile that survived tree-shaking in EntryFile's browser bundle."),
    arg(Target, "Target"),
    arg(EntryFile, "EntryFile"),
    arg_role(EntryFile, "path"),
    arg(ImporterFile, "ImporterFile"),
    arg_role(ImporterFile, "path"),
    arg(Specifier, "Specifier")
  ].

Decl input_ambient(Target, EntryFile, InputFile, Source, Capability)
  descr [
    extensional(),
    doc("Ambient/capability use surviving tree-shaking in EntryFile's bundle, attributed to InputFile."),
    arg(Target, "Target"),
    arg(EntryFile, "EntryFile"),
    arg_role(EntryFile, "path"),
    arg(InputFile, "InputFile"),
    arg(Source, "Source"),
    arg_representation(Source, "name"),
    arg(Capability, "Capability"),
    arg_representation(Capability, "name")
  ].

Decl non_input_ambient(Target, EntryFile, MappedSource, Source, Capability)
  descr [
    extensional(),
    doc("Ambient use whose decoded source-map target did not match any InputFile in EntryFile's output."),
    arg(Target, "Target"),
    arg(EntryFile, "EntryFile"),
    arg_role(EntryFile, "path"),
    arg(MappedSource, "MappedSource"),
    arg(Source, "Source"),
    arg_representation(Source, "name"),
    arg(Capability, "Capability"),
    arg_representation(Capability, "name")
  ].
```

Closed `arg_allowed_name` entries for `Source` and `Capability` are generated from `internal/ambient.Builtin()` plus `(/node_builtin, /import)`.

### Example rules joining `bundle.*` with `ts.*`

Both rules anchor on `EntryModule` (so `ts` does not need to index forbidden server directories or built `dist/` files) and join `ts.module_path` inside their `expectNonEmpty` predicate so an empty cross-producer join fails loudly.

**Rule 1: Client-bundle isolation**
```mangle
Decl checked_entry(EntryModule, Target, EntryFile).
checked_entry(EntryModule, Target, EntryFile) :-
  bundle.target(Target, /browser),
  bundle.entry(Target, EntryFile),
  ts.module(EntryModule),
  ts.module_path(EntryModule, EntryFile).

Decl violation(EntryModule, ForbiddenFile, Target).
violation(EntryModule, ForbiddenFile, Target) :-
  checked_entry(EntryModule, Target, EntryFile),
  bundle.output_input(Target, EntryFile, ForbiddenFile, _),
  lintai.glob(ForbiddenFile, "apps/server/**").
```
Require `.expectNonEmpty("checked_entry")`.

**Rule 2: Real `node_modules` and transitive purity for pure utility files**
```mangle
Decl checked_pure(EntryModule, EntryFile).
checked_pure(EntryModule, EntryFile) :-
  bundle.entry("shared-utils", EntryFile),
  ts.module(EntryModule),
  ts.module_path(EntryModule, EntryFile),
  lintai.glob(EntryFile, "packages/shared/src/utils/**").

Decl violation(EntryModule, InputFile, Source, Capability).
violation(EntryModule, InputFile, Source, Capability) :-
  checked_pure(EntryModule, EntryFile),
  bundle.input_ambient("shared-utils", EntryFile, InputFile, Source, Capability).
```
Require `.expectNonEmpty("checked_pure")`. Join `bundle.input_package("shared-utils", InputFile, Pkg)` to scope findings to third-party npm packages only, or query `bundle.node_builtin_use("shared-utils", EntryFile, ImporterFile, Specifier)` for exact Node built-in specifiers.

---

## 7. LintAI `0.14.0+` producer contract

- **`Describe()`:**
  - `Namespace: "bundle"`
  - `ImplementationID: "lintai.bundle"`
  - `ImplementationStamp`: version/build stamp for the producer + esbuild version
  - `ContractVersion: "bundle-v1"`
  - `EffectiveConfiguration`: normalized strictly to canonical JSON primitives (`map[string]any`, `[]any`, `[]string`, `bool`, `string`) per `internal/canonical` (no Go structs or `map[string]string`).
- **`GenerationMetadata`:**
  - `InputRevision`: SHA-256 over sorted `(Target, EntryFile, output_js_sha256, output_map_sha256, metafile_sha256)` tuples.
  - `Scope`: canonical JSON map listing selected targets and entry points.
  - `AnalyzedFiles`, `SourceDigests`, `Documents`: empty (`nil`). Reporting anchors come from `ts.*` entities (`ts.module`, `ts.fn`) so `bundle` never interferes with `ts` suppression coverage or claims `node_modules` files as workspace coverage.
  - `ReusableFromObservations`: `false`.
- **Demand gating:** Handled by the LintAI engine; unused producers are not prepared.

---

## 8. Known limitations

1. **Inlined constants and TypeScript enums:** `esbuild` inlines small constants and TS enums across modules, omitting the defining file from `output.Inputs` even though its value appears in the bundle. `output_input` guarantees surviving module/code isolation, not non-inlining of compile-time constants.
2. **CommonJS packages are not tree-shaken internally:** ESM packages tree-shake to used exports; CommonJS packages (such as `moment` and `lodash`) are retained whole, so any ambient call anywhere inside a retained CommonJS module is reported.
3. **Aliased globals:** `const g = globalThis; g.fetch()`, `const { now } = Date`, and `const D = Date; D.now()` survive bundling and are not caught by identifier-based JS AST scanning (unlike `ts.*`, which resolves member aliases through the type checker).
4. **Workspace package `dist/` outputs:** In yarn/pnpm workspaces where an app imports `@scope/pkg` via its built `dist/index.js`, the app bundle retains `packages/pkg/dist/index.js` (not `packages/pkg/src/**`), and `dist/` must be built beforehand. Target `packages/pkg/src/**` directly when auditing package sources.
5. **Workers and dynamic code loading:** `new Worker(new URL(...))`, computed `import(expr)`, `globalThis[expr]`, and `eval` are not followed.
6. **Bundler parity with Vite/Rollup:** `esbuild` can resolve `mainFields` slightly differently from Vite/Rollup (for example `jsnext:main`) and does not run custom Vite plugins.

---

## 9. Validation plan and exit criteria

### A. Deterministic synthetic fixture suite (Go `testing`)
All fixtures assert exact diagnostics (with `.expectNonEmpty(...)`) and byte-identical output across two runs:

1. **Client isolation hit:** `apps/web/src/app.ts` transitively imports `apps/server/src/db.ts` through `packages/shared/src/barrel.ts` -> violation anchored on `apps/web/src/app.ts` with `ForbiddenFile = "apps/server/src/db.ts"` even when `ts` excludes `apps/server/**`.
2. **Client isolation tree-shaken pass:** `apps/web/src/app.ts` imports a pure helper from `barrel.ts` that also re-exports `db.ts` (`sideEffects: false`) -> `db.ts` has 0 bytes -> 0 violations.
3. **Enum/constant inlining (documented limitation):** `apps/web/src/app.ts` imports a string enum/constant from `apps/server/src/const.ts` -> pins that `const.ts` is omitted from `output_input`.
4. **ESM vs. CommonJS `node_modules` tree-shaking:**
   - ESM `mixed-esm-pkg` exporting pure `add` + unused `fetchStuff` -> `add` only -> 0 violations.
   - ESM `sneaky-pkg` calling `Date.now()` and `window.fetch()` -> reported with `Pkg = "sneaky-pkg"`, `(/clock, /now)` and `(/network, /fetch)`.
   - CJS `mixed-cjs-pkg` exporting pure `add` + unused `fetchStuff` -> flagged (pins CJS whole-module behavior).
5. **Pure re-export barrel package:** `src/pure/dates.ts` imports through a 0-byte re-export `node_modules/barrel-pkg/index.js` to a leaf calling `Date.now()` -> violation reported.
6. **Type-only imports:** `import type { Stats } from "node:fs"` and `import type { FC } from "react"` -> 0 `output_external_import` rows and 0 ambient violations.
7. **Shipped source maps (`node_modules` and symlinked workspace `dist/`):** Both a package file and a symlinked `packages/pkg/dist/index.js` shipping `//# sourceMappingURL=index.js.map` pointing to `src/orig.ts` -> stripped -> attributed to the real `InputFile`, 0 `non_input_ambient` rows.
8. **Line 1 column 0 attribution:** Input file starting at byte 0 (`Date.now()`) after another bundled module -> attributed to the second module (not misattributed to the previous file), plus non-ASCII characters before an ambient call on the same line (verifies UTF-8-to-UTF-16 column conversion).
9. **Dead branches and dev defines:** `if (false) { fetch("/dev"); }` and `if (process.env.NODE_ENV === "development") { fetch("/dev"); }` -> folded -> 0 violations.
10. **Two entries sharing a file:** `entryA.ts` imports pure `add`, `entryB.ts` imports `now` from shared `util.ts` -> only `entryB.ts` gets `(/clock, /now)`.
11. **Node built-in in browser target and `"browser": false`:**
    - Live `import { readFileSync } from "node:fs"` from two different importers -> build succeeds; each importer gets its own `node_builtin_use` + `input_ambient` row with `input_package` join intact.
    - Dead `import { readFileSync } from "node:fs"` -> 0 violations.
    - Package with `"browser": { "fs": false }` -> resolved as `(disabled):...`, 0 `node_builtin_use` violations.
12. **Date constructor arity, shadowing, guards, and aliased globals:**
    - `new Date(0)` and `new Date("2026-01-01")` -> 0 violations; `new Date()` and `Date()` -> `(/clock, /construct_now)`.
    - Hoisted `function fetch() {}`, external `import fetch from "cross-fetch"`, `typeof process !== "undefined"`, `typeof window.fetch` -> 0 violations; `globalThis.fetch()`, `self.fetch()` -> `(/network, /fetch)`.
    - Aliased `const D = Date; D.now()` -> pinned as documented miss.

### B. Representative monorepo validation (measured outside CI)
Validate on a real multi-package TypeScript + React/Vite monorepo:
1. **Browser app target:** Single app entrypoint with `.js -> jsx`, asset stubs, production defines.
   - Verify 0 build errors, 0 parse diagnostics, 0 `non_input_ambient` rows.
   - Plant a temporary forbidden server import to verify Rule 1 fires, then confirm clean baseline.
   - **Vite/Rollup parity check:** Compare retained first-party workspace modules in `esbuild` output against Vite's production build metafile; list every difference. Exit gate: **0** retained first-party modules present in Vite's production build may be missing from `esbuild`'s `output_input`.
2. **Pure utility package target:** All `packages/<shared>/src/utils/**/*.ts` files as entries in one target.
   - Verify known clock/ambient positives fire on the right files, known pure files produce 0 false positives, and runtime stays under 1 second warm.

### C. Go / No-Go criteria
The spike **succeeds** if:
- All 12 synthetic fixture tests pass with `.expectNonEmpty(...)` and byte-identical output across repeated runs.
- On the representative monorepo (warm cache, `ts` producer scoped to the client app + shared packages):
  - `bundle` producer runs cleanly with 0 `non_input_ambient` rows,
  - pure-utility multi-entry target (50+ files) completes in **<= 1 second** warm,
  - whole-app `bundle` producer time is measured directly via the Go API (target **<= 3-4 seconds** warm; **<= 10 seconds** total with scoped `ts`), and
  - Vite parity check reports **0** missing first-party modules.
- `--explain` produces valid proofs for joined `ts + bundle` violations.

The spike **pivots** if:
- Vite parity fails (missing first-party modules due to Vite-specific plugins) -> pivot to consuming Vite/Rollup's own build output + metafile + source maps instead of running `esbuild`.
- CommonJS whole-module retention causes unacceptable noise on real pure-module audits -> pivot to function-level call-graph filtering on the bundled JS.

# Bundle fact producer in lintai

Status: proposed prototype (2-4 day spike). Baseline: lintai 0.14.0 (`601cbaf`), esbuild `v0.25.12`.

---

## 1. Problem and goal

LintAI's TypeScript producer (`ts.*`) analyzes workspace source files and stops at `node_modules`. That leaves two blind spots:

1. **Client bundle isolation:** Source-level import rules cannot distinguish a server-only or restricted module that survives bundling and tree-shaking into a browser artifact from an import that is completely tree-shaken out.
2. **Third-party `node_modules` capabilities:** `ts.owner_calls_package` and `ts.external_call` stop at package boundaries, requiring a manually maintained package-capability table to detect host access hidden inside npm dependencies.

**Goal:** Build a prototype Go `backend.Producer` that reads bundled JavaScript, and compose it with `backend/typescript` in `engine.Open(...)` to enforce:

1. **Browser bundle isolation.** Restricted workspace files are not in the artifact that the project ships. Isolation is a property of that artifact, so the facts come from the project's own build, through a manifest that the build writes (section 4).
2. **Purity of chosen source files, including their dependencies.** No shipped artifact exists for such a file, so the producer bundles it in-process with `github.com/evanw/esbuild/pkg/api` (already in `go.mod`). This is the only use of in-process esbuild in the producer.

The two kinds of target are called **manifest targets** and **analysis targets**. Both feed one scanner and one fact schema.

The scanner does not search for a list of known impure APIs. Bundled code reaches the outside world in three ways: an identifier that nothing in the bundle defines, an import left external, and dynamic code. The scanner reports all three, and a rule permits the language's own globals through an allowed list.

### Scope and non-goals for this prototype

- **Browser targets only.** Results hold for the analysed platform. A browser target resolves browser builds of packages, which can differ from what runs on a server. A clean browser result says nothing about the same source file on Node. `node` and `neutral` targets are deferred.
- **No re-creation of the project's build.** The producer never bundles an application to decide what it ships, and it does not compare bundlers.
- **No Datalog reachability closure.** The producer computes in Go which entries reach each output (section 4). Input files are facts about outputs, so re-export files that contribute 0 bytes do not break a path.
- **Scaling boundary of analysis targets:** One output per entry file targets focused pure-module sets (tens to low hundreds of files, such as `packages/shared/src/utils/**`). Per-file attribution across thousands of files is out of scope.
- **No CFG, dominator, or data-flow analysis.** The scanner reports a global used as a value; it does not follow the value.
- **No live-editor incremental reuse:** `ReusableFromObservations` stays `false` for the spike; CLI / CI driver execution comes first.
- **No resolution of dynamic code.** `eval`, `Function` and `import(expr)` are reported, not evaluated. Code inside `new Worker(new URL(...))` is not scanned (section 9).

---

## 2. Read first

- `backend/backend.go`: `Producer`, `CollectionRequest`, `Generation`, `GenerationMetadata`.
- `facts/catalog.go`, `facts/schema_catalog.go`, `facts/builder.go`: `Schema.Prelude`, `DescribeSchema`, `arg_representation`, `arg_allowed_name`, `arg_role`, `normalizedPath`.
- `engine/catalog.go`, `engine/program.go`, `engine/rules.go`: `engine.Open`, `bindProducers`, `catalogForRule`, `checkReservedPredicates`, `rulepack.WithOperationPack`.
- `engine/external_backend_test.go`: a non-`ts` producer that ships a prelude helper used by a rule.
- `backend/typescript/options.go`: `Options.Namespace` and its default.
- `internal/canonical/canonical.go`: allowed primitive types in `EffectiveConfiguration` and `GenerationMetadata.Scope`.
- `internal/ambient/ambient.go`: `Builtin()` `(Source, Capability)` registry.
- `internal/tsgo/lintaiapi/ambient.go`: `globalObjectNames`, `isAmbientCandidatePosition`, `memberParent`, zero-argument `new Date()` matching.
- `internal/tsgo/internal/binder/nameresolver.go`: `NameResolver.Resolve` and its treatment of the locals of a file that is not a module.
- `internal/tsgo/internal/sourcemap/decoder.go` and `internal/tsgo/internal/ast/positionmap.go`: V3 VLQ source-map decoding and UTF-8-byte to UTF-16-column conversion.
- `internal/rulepack/build.go` and `testdata/consumer-module/main.go`: external multi-producer session wiring and in-memory rule pack compilation.
- ECMA-262, "The Global Object" and Annex B.2.1: the source of the allowed list.

---

## 3. Architecture and deliverables

LintAI `0.14.0+` binds multiple independent `backend.Producer` instances in one session:

```go
tsProducer := typescript.New(tsOpts)
bundleProducer := bundle.New(bundleOpts)
session, err := engine.Open(engine.Config{WorkspaceRoot: workspaceRoot}, tsProducer, bundleProducer)
```

Rules join the two namespaces on normalized workspace-relative paths without changing `backend/typescript`. The examples in this document use the namespace `bundle`; the namespace is configuration (section 5).

```text
project build + adapter ──> manifest + artifacts on disk ──> verify ──┐
                                                                      ├─> scanner ─> facts
chosen source files ──> in-process esbuild ──> converter ─────────────┘
```

Both paths produce the same in-memory value: a decoded manifest plus the bytes of each output and its source map. Everything after that point is shared and does not know which path was used.

### Dependencies
Zero new Go dependencies are required:
- `github.com/evanw/esbuild/pkg/api` (`v0.25.12`, already in `go.mod`) for analysis targets and test fixtures.
- `internal/tsgo` parser, binder, UTF-8-to-UTF-16 position map, and `internal/tsgo/internal/sourcemap` V3 VLQ decoder. Do **not** use `github.com/go-sourcemap/sourcemap`: its `pushValue()` drops `(line 1, col 0)` mappings and duplicates previous-file coordinates onto unmapped bundler helper lines, which silently misattributes accesses to the previous file in the bundle.
- `internal/ambient.Builtin()` for canonical `(Source, Capability)` names.

The Rollup/Vite adapter uses only Node built-in modules.

### Implementation deliverables
1. **`internal/tsgo/lintaiapi` JS bundle scan and source-map helpers:** Export a narrow helper from `lintaiapi` (since `internal/tsgo/internal/*` is not directly importable from `backend/bundle`) that:
   - parses emitted JS and binds lexical scopes using the vendored `tsgo` parser/binder,
   - returns host accesses, import specifiers and non-literal `import()` calls with UTF-8 byte offsets converted to 0-based UTF-16 `(line, column)`, and
   - decodes V3 `.js.map` mappings via `internal/tsgo/internal/sourcemap.DecodeMappings`.
2. **`backend/bundle/manifest`:** The manifest types, the strict decoder, the verification of section 4, and the converter from an esbuild metafile.
3. **`backend/bundle` producer:** Implements `backend.Producer` for both kinds of target.
4. **`adapters/rollup/lintai-bundle-manifest.mjs`:** One plugin file that works in Rollup and Vite. It is outside `packages/*`, so the pnpm workspace and lockfile do not change.
5. **Standalone spike driver (`cmd/lintai-bundle-spike`):** `cmd/lintai/main.go` currently allows only `lintai.typescript`, and `engine.Open` never builds `.lintai/rules.json`. The spike driver:
   - reads target config from a dedicated spike config file (never adding a bundle producer to `lintai.toml`, which `cmd/lintai` rejects),
   - compiles external rule `.ts` files via `rulepack.Compile` (using a rule directory that resolves `@lintai/sdk`) and attaches the compiled pack via `rulepack.WithOperationPack(ctx, pack)`,
   - sets `engine.Config{Explain: true}` when `--explain` is passed,
   - runs `session.Check(ctx)` or `session.Facts(ctx, ...)` without writing to the target workspace, and
   - has a separate `convert-esbuild` subcommand that writes a manifest from an esbuild metafile to a path given on the command line.

Do not change `cmd/lintai` or `lintai.toml`.

---

## 4. The build manifest

LintAI owns this format. One file describes one build of one target.

### Format, version 1

```json
{
  "format": "lintai-bundle-manifest",
  "version": 1,
  "tool": { "name": "rollup", "version": "4.71.1" },
  "target": "web-app",
  "platform": "browser",
  "outDir": "apps/web/dist",
  "inputs": [
    { "file": "apps/web/src/main.ts", "sha256": "<64 hex digits>" },
    { "file": "packages/shared/src/add.ts", "sha256": "<64 hex digits>" }
  ],
  "outputs": [
    {
      "file": "apps/web/dist/assets/main-a1b2.js",
      "sha256": "<64 hex digits>",
      "format": "esm",
      "sourceMap": { "file": "apps/web/dist/assets/main-a1b2.js.map", "sha256": "<64 hex digits>" },
      "entryFiles": ["apps/web/src/main.ts"],
      "modules": [
        { "file": "packages/shared/src/add.ts", "bytes": 27 },
        { "file": "apps/web/src/main.ts", "bytes": 31 },
        { "id": "virtual:vite/preload-helper.js", "bytes": 3740 }
      ],
      "chunkImports": [{ "file": "apps/web/dist/assets/lazy-c3d4.js", "kind": "dynamic" }],
      "externalImports": [{ "specifier": "some-package", "kind": "import", "importers": ["apps/web/src/main.ts"] }]
    }
  ],
  "opaqueOutputs": [{ "file": "apps/web/dist/assets/worker-e5f6.js", "sha256": "<64 hex digits>" }]
}
```

- **Paths** are relative to the workspace root, with forward slashes. `modules[].file`, `inputs[].file` and `importers[]` may start with `../`, because a package store can be outside the workspace. `outDir`, `outputs[].file`, `sourceMap.file`, `opaqueOutputs[].file` and `entryFiles[]` must be inside the workspace.
- **`inputs`** lists every file on disk that the bundler loaded, including files that tree-shaking later removed, and the bundler's configuration files when the adapter can list them. It exists only to detect staleness.
- **`modules`** is the bundler's own list for that output. A module that is a file on disk has `file`; a module that the bundler or a plugin generated has `id`. Exactly one of the two is present.
- **`bytes`** is the bundler's own count. The meaning differs: Rollup's `renderedLength` is measured before minification, and esbuild's `bytesInOutput` after it. Compare counts only inside one manifest.
- **`entryFiles`** lists the source files for which this output is the entry. It is empty for a shared or lazily loaded output. The producer, not the adapter, adds the entries that reach such an output: it follows `chunkImports` of every kind from each entry output. One Go implementation then serves all adapters. An output that no entry reaches fails verification, because no rule could anchor a finding on it.
- **`externalImports`** lists imports that the output leaves to the host. `kind` is `import`, `require`, `dynamic` or `other`. `importers` holds the modules that contain the import. It may be empty: Rollup also adds a bare import of an external to a chunk that imports it only through another chunk.
- **`opaqueOutputs`** lists JavaScript files that the build emits without a module list, such as a worker bundle or a copied file. They are not scanned. The producer reports them as facts (section 7) so that a rule can reject them.
- `format` is `esm`, `cjs`, `iife` or `umd`.

The decoder rejects an unknown field, an unknown version, a duplicate output, a duplicate module in one output, and a path that is not normalized. There is no support for older versions. Change `version` whenever the meaning of a field changes.

### The module list comes from the bundler, not from the source map

Do not derive `modules` from the source map's `sources`. A minifier that runs after the bundler can remove every mapping of a file whose code it inlined. Reproduced with Rollup 4.71.1 and terser 5.51.4:

```js
// dep.js
export function f(a, b) { return a + b }
// main.js
import { f } from "./dep.js"; console.log(f(globalThis.x, 1));
```

- Emitted code: `console.log(globalThis.x+1);`
- Rollup's `chunk.modules`: `dep.js` (33 bytes) and `main.js` (32 bytes)
- Source map `sources`: `main.js` only

The code of `dep.js` is in the artifact and the source map does not name the file. The effect depends on the function and the minifier. In the same test a function that returned `n * 2` stayed in `sources`, and Vite 8.4.6 with its default minifier kept `dep.js` in `sources` for the function above.

### Adapters

An adapter copies what the bundler knows into the manifest. It does not classify files and it does not decide whether a rule passes.

**Rollup and Vite (`adapters/rollup/lintai-bundle-manifest.mjs`, in the spike).** Options: `workspaceRoot`, `target`, `platform`, `manifestFile`, and `opaque` (globs under the output directory for files that the build copies). `platform` is declared by the project; a Rollup build does not record it.
- Register it first in the plugin list, with `enforce: "pre"` for Vite.
- In a `load` hook with `order: "pre"`, hash the file and return `null`. The hash is taken before the bundler reads the file, so an edit between the two reads makes the manifest stale instead of hiding the edit. `load` stops at the first plugin that returns content; a plugin that runs earlier and does so hides the module from the adapter. In that case the module has no digest. The adapter must then fail the build and say that it must be first.
- In Vite's `configResolved` hook, add `configFileDependencies` to `inputs`. For Rollup, take the configuration files from an option.
- In `writeBundle` with `order: "post"`, read each output and map from disk and hash those bytes. Do not hash `chunk.code`, because a plugin can change the file on disk.
- Take `modules` from `chunk.modules` and `renderedLength`. For an id, remove a leading `\0` and any `?query` or `#hash`. If the result is an existing file, use its path and add together the byte counts of ids that name the same file. Otherwise write the id, with a leading `\0` replaced by `virtual:`.
- Split `chunk.imports` and `chunk.dynamicImports` into `chunkImports` (names that are keys of the bundle object) and `externalImports` (all others).
- Derive `importers` from `this.getModuleInfo(id).importedIds` and `dynamicallyImportedIds` for the modules of the chunk. Do not use `getModuleInfo(external).importers`: it is empty in Vite 8.4.6. The graph is recorded before tree-shaking, so a listed importer can be one whose own use was removed.
- For an entry chunk, use `facadeModuleId`. In Vite it is often an HTML file, which has no `ts.*` entity. Replace an HTML entry with the script modules that it imports, following generated ids until a file is found. Fail the build if there is none.
- Put every other emitted `.js`, `.mjs` or `.cjs` asset in `opaqueOutputs`. Vite emits a worker bundle in this form.
- Fail the build if a chunk has no source map file. Set `build.sourcemap: "hidden"` (Vite) or `output.sourcemap: "hidden"` (Rollup): the map is on disk and the output has no reference to it.
- Reject a `manifestFile` inside the output directory, so that a deployment does not ship it. Write the manifest last. Fail in watch mode.

**esbuild metafile converter (Go, in the spike).** Input: the metafile, the declared entry points, the source maps and the emitted files.
- With `Splitting: true`, esbuild sets `entryPoint` on lazily loaded chunks as well. Set `entryFiles` only for outputs whose `entryPoint` is one of the declared entries.
- `modules` is every item of `outputs[].inputs`; `chunkImports` and `externalImports` are the items of `outputs[].imports` without and with `external: true`. Remove duplicates: esbuild can list the same external more than once.
- Take external imports from `outputs[].imports` only, not from `inputs[].imports`, where esbuild marks erased type-only TypeScript imports as `external: true`. Use `inputs[].imports` only to find the importers of an external that the output does list.
- The metafile has no digests. The converter hashes the files when it runs and checks `outputs[].bytes` against each emitted file. Run it in the same command as the build. A source edit between the build and the conversion is not detected.

**webpack (not in the spike).** The needed data is in `stats.toJson` with `chunks`, `chunkModules`, `nestedModules` and unlimited module space: `chunks[].files`, `chunks[].modules[].nameForCondition` and `size`. Flatten the nested `modules` of a concatenated module, or its members are lost.

### Verification

The producer verifies a manifest target during `Prepare`, before it emits any fact. Each condition below is an error that names the target and the file. There is no option to continue.

1. The manifest is missing, cannot be decoded, or has an unknown version.
2. Its `target` or `platform` is not the configured one.
3. An output, source map, opaque output or input is missing, or its SHA-256 digest differs from the manifest. Read each output and map once, and scan the same bytes that were hashed.
4. `outDir` contains a `.js`, `.mjs` or `.cjs` file that no manifest configured for that directory lists as an output or an opaque output. This finds a file from an earlier build and a file that the bundler did not report. The build must empty its output directory first.
5. An output does not parse, its source map cannot be decoded, or `chunkImports` names an output that is not in the manifest.
6. The scanned output contains a literal import specifier that is neither an `externalImports` specifier nor a path that resolves to a `chunkImports` file. The reverse is allowed, because some formats load chunks without an import statement.
7. No entry reaches an output, or `outputs` is empty.

An edited, renamed or deleted input makes the manifest stale through condition 3. The following changes are **not** detected, because no recorded file changes: a new file that would change module resolution, an environment variable, and a command-line flag of the build. In CI, run the build and lintai in the same job.

---

## 5. Producer configuration

```go
type Target struct {
	Name     string          // Stable target ID, e.g. "web-app", "shared-utils"
	Platform string          // "browser"
	Manifest string          // Workspace-relative manifest path (manifest target)
	Analysis *AnalysisTarget // In-process bundling of source files (analysis target)
}

type AnalysisTarget struct {
	EntryPoints []string          // Workspace-relative file paths (globs expanded before New)
	MainFields  []string          // Optional override; defaults to esbuild's browser order
	Format      string            // "esm" (default) | "cjs"
	External    []string          // Optional external package patterns
	Loaders     map[string]string // Merged over default LoaderEmpty asset stubs (e.g. {".js": "jsx"})
	Define      map[string]string // Merged over production defaults
	Tsconfig    string            // Optional tsconfig path relative to workspace root
}

type Options struct {
	Namespace string // Default "bundle" when empty
	Targets   []Target
}
```

`Namespace` works as in `backend/typescript`: the library has a default for an empty value, and the driver takes the value from the key of the producer's table in its configuration file (`[producers.<namespace>]` in the spike config). Schema and prelude use unqualified names, so no other part of the producer depends on the namespace. Two bundle producers can be in one session if their namespaces differ.

### Configuration validation
- Reject an empty or duplicate `Target.Name`, a `Platform` other than `browser`, and a target that does not have exactly one of `Manifest` and `Analysis`.
- For an analysis target, reject empty `EntryPoints` and two entry points that resolve to the same output path (for example `src/a.ts` and `src/a.tsx` in the same directory).
- For an analysis target, apply production `Define` defaults unless overridden:
  - `"process.env.NODE_ENV": "\"production\""`
  - `"import.meta.env.DEV": "false"`
  - `"import.meta.env.PROD": "true"`

  Without these defines, `esbuild` bundles development builds (such as `react-dom.development.js`) and retains dev-only branches.

There are no options for `typeof` guards or `NODE_ENV` reads. The first is a clause of the allowed list (section 7). The second is removed by the defines; a read that remains is reported.

---

## 6. Extraction pipeline

### Step 1: Obtain the manifest and artifacts

**Manifest target:** decode and verify (section 4). Do not run a bundler.

**Analysis target:** call `api.Build` with:
- `AbsWorkingDir: request.WorkspaceRoot` (canonical physical directory from `engine.Open`)
- `Outbase: request.WorkspaceRoot`
- `Outdir: filepath.Join(request.WorkspaceRoot, ".lintai-bundle-virtual-out")` (virtual path; required by `esbuild` when `Sourcemap` is `api.SourceMapExternal` even with `Write: false`)
- `EntryPoints: analysis.EntryPoints`
- `Platform: api.PlatformBrowser`
- `MainFields: analysis.MainFields` (when non-empty)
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
- Default `api.LoaderEmpty` stubs for non-JS assets (`.css`, `.scss`, `.sass`, `.less`, `.svg`, `.png`, `.jpg`, `.jpeg`, `.gif`, `.webp`, `.avif`, `.ico`, `.woff`, `.woff2`, `.ttf`, `.otf`, `.eot`), merged with `analysis.Loaders`.

Pass the result through the converter of section 4. The files exist only in memory, so the checks of files on disk do not apply. The build runs during `Prepare`, so its result cannot be stale.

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
  4. Resolve each intercepted import to a distinct per-`(Importer, Kind, CanonicalBuiltin)` virtual path in namespace `lintai-node-builtin` with `SideEffects: api.SideEffectsFalse`, recording `stubKey -> { ImporterFile, Specifier, Kind }` in memory. `Specifier` always has the `node:` prefix, e.g. `"node:fs"`, `"node:fs/promises"`.
- In `OnLoad` (namespace `lintai-node-builtin`):
  - Return `Contents: ptr("module.exports = {};")` with `Loader: api.LoaderJS`. Using CommonJS avoids ESM named-export build errors (`import { readFileSync } from "node:fs"`) while allowing `esbuild` to tree-shake unused imports (`bytesInOutput == 0`) and retain live ones (`bytesInOutput > 0`).
- After the build, turn each stub with `bytesInOutput > 0` into an `externalImports` item with the recorded importer, and remove the stub from `modules`. A Node built-in and an external package then have the same facts.

**Failure handling:** Any remaining `esbuild` build error fails `Prepare` closed rather than emitting a partial snapshot.

### Step 2: Output and input facts

For each output:
- Emit `output` and one `output_entry` row for each entry that reaches it.
- For each module with `bytes > 0`, emit `output_input` and `input_kind`:
  - A module with `id`, and an esbuild input with a namespace prefix such as `(disabled):...`, `dataurl:...`, or `<runtime>`, is `/virtual`.
  - For a file, strip any trailing `?query` or `#hash` suffix (`esbuild` `IgnoredSuffix`, e.g. `.svg?react`). If the path contains a `node_modules/` segment anywhere (handling both `node_modules/pkg/...` and worktree paths like `../repo/node_modules/pkg/...`), it is `/package`; extract `Pkg` from the last `node_modules/` segment (preserving `@scope/name`) and emit `input_package`.
  - Any other file is `/workspace`.
- For each external import, emit one `external_import` row for each importer, or one row with importer `<unmapped>` if the list is empty.
- For each opaque output, emit `opaque_output`.

### Step 3: Scan for host access

Parse each output with `internal/tsgo`'s JS parser and bind lexical scopes. Parse diagnostics fail `Prepare`.

**Find identifiers that nothing in the bundle defines.** Start from `isAmbientCandidatePosition`, which excludes property names, object literal keys, class member names and labels. Then resolve each candidate with the binder's `NameResolver`.
- `NameResolver` does not search the top-level locals of a file that has no import or export. Set its `Globals` to `file.Locals`. Without this, every top-level name in such an output is reported as a host access.
- Exclude the `meta` of `import.meta` and the `target` of `new.target`; `isAmbientCandidatePosition` accepts them.
- `arguments`, function and class names, parameters, `catch` bindings, hoisted declarations, destructured names and import bindings resolve and are not reported.

**Emit `host_access(Target, OutputFile, InputFile, Name, Member, Form)`.** `Name` is the free identifier. `Member` is the statically known property read from it, or `""`. `Form` is one of:

| Form | Meaning |
|---|---|
| `/reference` | The global is used as a bare value: `const D = Date`, `f(window)`, `{ Date }` |
| `/member` | A property with a static name is used: `Date.now`, `Math["max"]`; `Member` is set |
| `/computed` | A property with a non-literal name is used: `window[key]` |
| `/call` | The global is called: `fetch(url)`, `Date()` |
| `/construct` | `new` with a first argument that is not a spread: `new Date(0)` |
| `/construct_empty` | `new` without arguments, or with a spread first: `new Date()`, `new Date`, `new Date(...args)` |
| `/typeof` | The direct operand of `typeof`: `typeof process` |
| `/instanceof` | The right operand of `instanceof`: `x instanceof Date` |
| `/write` | The global, or a property chain that starts at it, is assigned, updated or deleted: `fetch = f`, `Array.prototype.x = f` |

- **Global objects.** For `globalThis`, `window`, `self` and `global` (`globalObjectNames`), a static member is the global itself: `window.fetch(u)` is `("fetch", "", /call)`, and `globalThis.window.Date.now()` is `("Date", "now", /member)`. Apply this repeatedly. A global object used as a value or with a non-literal member keeps its own name: `("window", "", /reference)` or `("window", "", /computed)`. This finds `const g = globalThis; g.fetch()` at the place where the alias is made.
- **Destructuring.** `const { now } = Date` is `("Date", "now", /member)`. If every key is static and there is no rest element, emit one row for each key, and apply the global object rule to the keys of a global object. Otherwise emit `/reference`.
- **`typeof`.** `typeof window.fetch` is `("fetch", "", /typeof)`. `typeof process.env` is `("process", "env", /member)`, because it reads a property of a host object. `MinifySyntax: true` rewrites `typeof x !== "undefined"` to `typeof x < "u"`; match the `typeof` node itself.
- **`import.meta`** is supplied by the host. Report it as `Name = "import.meta"` with the same member and form rules.
- **Top-level `this`.** In an output whose format is not `esm`, `this` outside a non-arrow function and outside a class is `("globalThis", "", /reference)`.

**Report dynamic code.** `eval` and `Function` are free identifiers and are already in `host_access`. Emit `dynamic_import(Target, OutputFile, InputFile)` for each `import(...)` whose argument is not a string literal or a template without substitutions. esbuild's metafile does not list such an import.

**Map names for messages.** For each distinct `(Name, Member, Form)`, emit `host_capability` for each matching entry of `ambient.Builtin()`. `FormReference` matches every form except `/typeof` and `/instanceof`; `FormCall` matches `/call`; `FormConstruct` with `ArgCount == 0` matches `/construct_empty`. An access with no match has no row. This relation never decides whether an access is a finding.

### Step 4: Source-map attribution

- Decode the `.js.map` mappings once via `sourcemap.DecodeMappings`.
- Normalize each `"sources"` entry: for file entries, run `url.PathUnescape`, resolve relative to the directory of the map file and to `sourceRoot` if present, strip any `?query`/`#hash` suffix, and normalize to `filepath.ToSlash(filepath.Rel(request.WorkspaceRoot, absPath))`.
- Convert the UTF-8 byte offset of the access in the emitted `.js` to 0-based UTF-16 `(genLine, genCol)` using `tsgo`'s `positionmap`.
- Find the mapping segment on the **exact same** `genLine` with the greatest `GeneratedCharacter <= genCol`. Never fall back to a previous line.
- If there is no such segment or `!mapping.IsSourceMapping()` (1-field unmapped bundler glue such as `__esm` / `__commonJS`), set `InputFile` to `<unmapped>`. Emit the row. Do not skip it.
- Otherwise `InputFile = normalizedSources[mapping.SourceIndex]`. If that file is not in the output's module list, emit the row and also emit `unlisted_source(Target, OutputFile, InputFile)`.

The source map only labels an access. A wrong or missing mapping changes `InputFile`; it never removes a row.

External import statements have no mapping in Rollup or Vite output, which is why their importers come from the manifest.

---

## 7. Fact schema and allowed list

All declarations omit the namespace; the engine qualifies them. Every argument of a base relation needs an `arg(...)` item, or the declaration is rejected. Every `name` argument declares `arg_representation(..., "name")` and `arg_allowed_name(...)` matching `@lintai/sdk` `dl.name()` syntax (`^[a-z][a-z0-9_]*$`). Every integer argument declares `arg_representation(..., "integer")`.

`InputFile`, `ImporterFile` and `SourceFile` intentionally omit `arg_role(..., "path")`, because generated ids and `<unmapped>` do not satisfy `facts/builder.go`'s `normalizedPath` check; `lintai.glob` operates on plain strings regardless of `arg_role`. `OutputFile` and `EntryFile` have the path role.

`OutputFile` is the key, because a real build splits code. `EntryFile` is the anchor: it is a source file that `ts.module_path` knows. For an analysis target, `OutputFile` is the virtual output path and each output has one entry.

### Base relations

```mangle
Decl target(Target, Kind, Platform)
  descr [
    extensional(),
    doc("A configured target, how its artifact is obtained, and the platform for which results hold."),
    arg(Target, "Target"),
    arg(Kind, "Kind"),
    arg_representation(Kind, "name"),
    arg_allowed_name(Kind, "manifest"),
    arg_allowed_name(Kind, "analysis"),
    arg(Platform, "Platform"),
    arg_representation(Platform, "name"),
    arg_allowed_name(Platform, "browser")
  ].

Decl output(Target, OutputFile, Bytes)
  descr [
    extensional(),
    doc("A scanned JavaScript output and its size."),
    arg(Target, "Target"),
    arg(OutputFile, "OutputFile"),
    arg_role(OutputFile, "path"),
    arg(Bytes, "Bytes"),
    arg_representation(Bytes, "integer")
  ].

Decl output_entry(Target, OutputFile, EntryFile)
  descr [
    extensional(),
    doc("EntryFile loads OutputFile directly, or through static or dynamic imports of other outputs."),
    arg(Target, "Target"),
    arg(OutputFile, "OutputFile"),
    arg_role(OutputFile, "path"),
    arg(EntryFile, "EntryFile"),
    arg_role(EntryFile, "path")
  ].

Decl output_input(Target, OutputFile, InputFile, Bytes)
  descr [
    extensional(),
    doc("The bundler lists InputFile in OutputFile with Bytes (> 0). The unit of Bytes depends on the bundler."),
    arg(Target, "Target"),
    arg(OutputFile, "OutputFile"),
    arg_role(OutputFile, "path"),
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

Decl opaque_output(Target, OutputFile)
  descr [
    extensional(),
    doc("A JavaScript file that the build emitted without a module list. It was not scanned."),
    arg(Target, "Target"),
    arg(OutputFile, "OutputFile"),
    arg_role(OutputFile, "path")
  ].

Decl host_access(Target, OutputFile, InputFile, Name, Member, Form)
  descr [
    extensional(),
    doc("Use of an identifier that nothing in the bundle defines. Member is empty unless Form is /member or a write to a member."),
    arg(Target, "Target"),
    arg(OutputFile, "OutputFile"),
    arg_role(OutputFile, "path"),
    arg(InputFile, "InputFile"),
    arg(Name, "Name"),
    arg(Member, "Member"),
    arg(Form, "Form"),
    arg_representation(Form, "name"),
    arg_allowed_name(Form, "reference"),
    arg_allowed_name(Form, "member"),
    arg_allowed_name(Form, "computed"),
    arg_allowed_name(Form, "call"),
    arg_allowed_name(Form, "construct"),
    arg_allowed_name(Form, "construct_empty"),
    arg_allowed_name(Form, "typeof"),
    arg_allowed_name(Form, "instanceof"),
    arg_allowed_name(Form, "write")
  ].

Decl host_capability(Name, Member, Form, Source, Capability)
  descr [
    extensional(),
    doc("Registry name of an observed access, for messages. An access without a row is still an access."),
    arg(Name, "Name"),
    arg(Member, "Member"),
    arg(Form, "Form"),
    arg_representation(Form, "name"),
    arg(Source, "Source"),
    arg_representation(Source, "name"),
    arg(Capability, "Capability"),
    arg_representation(Capability, "name")
  ].

Decl external_import(Target, OutputFile, ImporterFile, Specifier, Kind)
  descr [
    extensional(),
    doc("An import that OutputFile leaves to the host, including a Node built-in that has no browser build."),
    arg(Target, "Target"),
    arg(OutputFile, "OutputFile"),
    arg_role(OutputFile, "path"),
    arg(ImporterFile, "ImporterFile"),
    arg(Specifier, "Specifier"),
    arg(Kind, "Kind"),
    arg_representation(Kind, "name"),
    arg_allowed_name(Kind, "import"),
    arg_allowed_name(Kind, "require"),
    arg_allowed_name(Kind, "dynamic"),
    arg_allowed_name(Kind, "other")
  ].

Decl dynamic_import(Target, OutputFile, InputFile)
  descr [
    extensional(),
    doc("An import() whose argument is not a literal."),
    arg(Target, "Target"),
    arg(OutputFile, "OutputFile"),
    arg_role(OutputFile, "path"),
    arg(InputFile, "InputFile")
  ].

Decl unlisted_source(Target, OutputFile, SourceFile)
  descr [
    extensional(),
    doc("The source map attributes a host access to a file that the bundler does not list in OutputFile."),
    arg(Target, "Target"),
    arg(OutputFile, "OutputFile"),
    arg_role(OutputFile, "path"),
    arg(SourceFile, "SourceFile")
  ].
```

Generate the `arg_allowed_name` entries for `Form` in `host_capability` from the same list as `host_access`, and those for `Source` and `Capability` from `internal/ambient.Builtin()`.

### Prelude: the allowed list

A producer in any namespace can ship a prelude. `facts.DescribeSchema` accepts `Schema.Prelude` for any namespace, and `bindProducers` parses and qualifies it without a special case for `ts`. Nothing is missing. Three rules of the current engine affect the text:

- A rule cannot add a clause to a prelude predicate. The engine rejects it with `cannot redefine base relation`. A rule extends the list with its own predicate (below).
- `_` is not allowed in a negated atom.
- Put a space between a name constant and the final period of a prelude clause (`/write .`). Without it the parser reads the period as part of the constant.

```mangle
Decl allowed_global(Name).
allowed_global("undefined"). allowed_global("NaN"). allowed_global("Infinity").
allowed_global("isFinite"). allowed_global("isNaN"). allowed_global("parseFloat"). allowed_global("parseInt").
allowed_global("decodeURI"). allowed_global("decodeURIComponent").
allowed_global("encodeURI"). allowed_global("encodeURIComponent").
allowed_global("escape"). allowed_global("unescape").
allowed_global("Object"). allowed_global("Array"). allowed_global("String"). allowed_global("Number").
allowed_global("Boolean"). allowed_global("BigInt"). allowed_global("Symbol"). allowed_global("RegExp").
allowed_global("Map"). allowed_global("Set"). allowed_global("WeakMap"). allowed_global("WeakSet").
allowed_global("Iterator"). allowed_global("Promise"). allowed_global("Proxy").
allowed_global("Reflect"). allowed_global("JSON").
allowed_global("ArrayBuffer"). allowed_global("DataView").
allowed_global("Int8Array"). allowed_global("Uint8Array"). allowed_global("Uint8ClampedArray").
allowed_global("Int16Array"). allowed_global("Uint16Array").
allowed_global("Int32Array"). allowed_global("Uint32Array").
allowed_global("BigInt64Array"). allowed_global("BigUint64Array").
allowed_global("Float16Array"). allowed_global("Float32Array"). allowed_global("Float64Array").
allowed_global("Error"). allowed_global("AggregateError"). allowed_global("EvalError").
allowed_global("RangeError"). allowed_global("ReferenceError"). allowed_global("SyntaxError").
allowed_global("TypeError"). allowed_global("URIError").

Decl allowed_member(Name, Member).
allowed_member("Date", "UTC"). allowed_member("Date", "parse").
allowed_member("Math", "E"). allowed_member("Math", "LN10"). allowed_member("Math", "LN2").
allowed_member("Math", "LOG10E"). allowed_member("Math", "LOG2E"). allowed_member("Math", "PI").
allowed_member("Math", "SQRT1_2"). allowed_member("Math", "SQRT2").
allowed_member("Math", "abs"). allowed_member("Math", "acos"). allowed_member("Math", "acosh").
allowed_member("Math", "asin"). allowed_member("Math", "asinh"). allowed_member("Math", "atan").
allowed_member("Math", "atan2"). allowed_member("Math", "atanh"). allowed_member("Math", "cbrt").
allowed_member("Math", "ceil"). allowed_member("Math", "clz32"). allowed_member("Math", "cos").
allowed_member("Math", "cosh"). allowed_member("Math", "exp"). allowed_member("Math", "expm1").
allowed_member("Math", "f16round"). allowed_member("Math", "floor"). allowed_member("Math", "fround").
allowed_member("Math", "hypot"). allowed_member("Math", "imul"). allowed_member("Math", "log").
allowed_member("Math", "log10"). allowed_member("Math", "log1p"). allowed_member("Math", "log2").
allowed_member("Math", "max"). allowed_member("Math", "min"). allowed_member("Math", "pow").
allowed_member("Math", "round"). allowed_member("Math", "sign"). allowed_member("Math", "sin").
allowed_member("Math", "sinh"). allowed_member("Math", "sqrt"). allowed_member("Math", "sumPrecise").
allowed_member("Math", "tan"). allowed_member("Math", "tanh"). allowed_member("Math", "trunc").

Decl allowed_access(Name, Member, Form).
allowed_access(Name, Member, Form) :-
  host_access(_, _, _, Name, Member, Form), allowed_global(Name), Form != /write .
allowed_access(Name, Member, /member) :-
  host_access(_, _, _, Name, Member, /member), allowed_member(Name, Member).
allowed_access("Date", "", /construct) :- host_access(_, _, _, "Date", "", /construct).
allowed_access("Date", "", /instanceof) :- host_access(_, _, _, "Date", "", /instanceof).
allowed_access(Name, Member, /typeof) :- host_access(_, _, _, Name, Member, /typeof).

Decl dynamic_code(Target, OutputFile, InputFile, Kind).
dynamic_code(Target, OutputFile, InputFile, /eval) :-
  host_access(Target, OutputFile, InputFile, "eval", _, Form), Form != /typeof .
dynamic_code(Target, OutputFile, InputFile, /function) :-
  host_access(Target, OutputFile, InputFile, "Function", _, Form), Form != /typeof .
dynamic_code(Target, OutputFile, InputFile, /import) :-
  dynamic_import(Target, OutputFile, InputFile).

Decl has_capability(Name, Member, Form).
has_capability(Name, Member, Form) :- host_capability(Name, Member, Form, _, _).

Decl access_capability(Name, Member, Form, Source, Capability).
access_capability(Name, Member, Form, Source, Capability) :-
  host_capability(Name, Member, Form, Source, Capability).
access_capability(Name, Member, Form, /unmapped, /unmapped) :-
  host_access(_, _, _, Name, Member, Form), !has_capability(Name, Member, Form).
```

The names come from the ECMA-262 global object (the ECMAScript 2027 draft, clause "The Global Object") plus `escape` and `unescape` from Annex B, which compute a string from a string. `Date` and `Math` are not in `allowed_global`, because they have impure members. Their pure members are listed one by one, so a member that a later edition adds is a finding until someone reviews it. A bare `Date` or `Math` is a finding, which covers `const D = Date` and `Reflect.construct(Date, [])`.

These names are not allowed:

| Excluded | Reason |
|---|---|
| `eval`, `Function` | They run code that the scanner cannot see. That code has access to every global. |
| `Math.random` | Returns a different value on each call. |
| `Date.now`, `new Date()`, `Date()` | They read the clock. `Date(value)` ignores its argument and also reads the clock. `new Date(...args)` can have no arguments. |
| `WeakRef`, `FinalizationRegistry` | They make the time of garbage collection visible to the program. `WeakMap` and `WeakSet` do not, so they are allowed. |
| `Intl` | It is defined by ECMA-402, not ECMA-262. Results depend on the host's default locale, time zone and locale data. |
| `globalThis` | It gives access to every global. The scanner reports a static member of it under the member's own name. |
| `SharedArrayBuffer`, `Atomics` | They exchange data with other threads, and `Atomics.wait` blocks. |
| `import.meta` | ECMA-262 defines the syntax, and the host supplies the properties. |
| Every other name | Not a property of the ECMA-262 global object: `fetch`, `XMLHttpRequest`, `WebSocket`, `localStorage`, `document`, `console`, `process`, `setTimeout`, `queueMicrotask`, `WebAssembly`. |

Three forms need a decision:
- `/write` is never allowed, not even for `Array` or `Object`. A write to a global changes state that other code sees.
- `/typeof` is allowed for every name. It tests whether a global exists and does not use it. A rule that must also reject environment detection matches `host_access(..., /typeof)` directly.
- `/instanceof` is allowed only for names on the list and for `Date`.

### Example rules joining `bundle.*` with `ts.*`

All rules anchor on `EntryModule` (so `ts` does not need to index forbidden server directories or built `dist/` files) and join `ts.module_path` inside their `expectNonEmpty` predicate so an empty cross-producer join fails loudly.

**Rule 1: Client-bundle isolation**
```mangle
Decl checked_entry(EntryModule, Target, EntryFile).
checked_entry(EntryModule, Target, EntryFile) :-
  bundle.target(Target, /manifest, /browser),
  bundle.output_entry(Target, _, EntryFile),
  ts.module(EntryModule),
  ts.module_path(EntryModule, EntryFile).

Decl violation(EntryModule, ForbiddenFile, OutputFile, Target).
violation(EntryModule, ForbiddenFile, OutputFile, Target) :-
  checked_entry(EntryModule, Target, EntryFile),
  bundle.output_entry(Target, OutputFile, EntryFile),
  bundle.output_input(Target, OutputFile, ForbiddenFile, _),
  lintai.glob(ForbiddenFile, "apps/server/**").
```
Require `.expectNonEmpty("checked_entry")`.

**Rule 2: Complete coverage of the artifact**

Rule 1 cannot see an output that was not scanned, and cannot report on an entry that `ts` does not index. Use this rule with it:
```mangle
Decl checked_entry(EntryModule, Target).
checked_entry(EntryModule, Target) :-
  bundle.target(Target, /manifest, /browser),
  bundle.output_entry(Target, _, EntryFile),
  ts.module(EntryModule),
  ts.module_path(EntryModule, EntryFile).

Decl indexed(File).
indexed(File) :- ts.module(Module), ts.module_path(Module, File).

Decl violation(EntryModule, Target, Problem, File).
violation(EntryModule, Target, "output was not scanned", File) :-
  checked_entry(EntryModule, Target),
  bundle.opaque_output(Target, File).
violation(EntryModule, Target, "entry is not in ts", File) :-
  checked_entry(EntryModule, Target),
  bundle.output_entry(Target, _, File),
  !indexed(File).
```
Require `.expectNonEmpty("checked_entry")`. A project that accepts a specific opaque output excludes it in the rule by path.

**Rule 3: Purity of utility files and their dependencies**

Anything that is not on the allowed list is a violation.
```mangle
Decl checked_pure(EntryModule, OutputFile).
checked_pure(EntryModule, OutputFile) :-
  bundle.output_entry("shared-utils", OutputFile, EntryFile),
  ts.module(EntryModule),
  ts.module_path(EntryModule, EntryFile),
  lintai.glob(EntryFile, "packages/shared/src/utils/**").

Decl permitted(Name, Member, Form).
permitted(Name, Member, Form) :- bundle.allowed_access(Name, Member, Form).

Decl violation(EntryModule, InputFile, Access, Detail).
violation(EntryModule, InputFile, Name, Member) :-
  checked_pure(EntryModule, OutputFile),
  bundle.host_access("shared-utils", OutputFile, InputFile, Name, Member, Form),
  !permitted(Name, Member, Form).
violation(EntryModule, ImporterFile, "external import", Specifier) :-
  checked_pure(EntryModule, OutputFile),
  bundle.external_import("shared-utils", OutputFile, ImporterFile, Specifier, _).
violation(EntryModule, InputFile, "dynamic import", "") :-
  checked_pure(EntryModule, OutputFile),
  bundle.dynamic_import("shared-utils", OutputFile, InputFile).
```
Require `.expectNonEmpty("checked_pure")`.

To extend the list, add clauses to the rule's own predicate:
```mangle
permitted("console", Member, Form) :- bundle.host_access(_, _, _, "console", Member, Form).
```
To make the rule stricter, replace the first `permitted` clause. To put registry names in a message, join `bundle.access_capability(Name, Member, Form, Source, Capability)`. It has a row for every access, with `(/unmapped, /unmapped)` when the registry has no name. Join `bundle.input_package("shared-utils", InputFile, Pkg)` to select findings in npm packages only; that join also removes accesses with `InputFile = "<unmapped>"`, so do not use it in a rule that must fail closed.

---

## 8. LintAI `0.14.0+` producer contract

- **`Describe()`:**
  - `Namespace`: `Options.Namespace`
  - `ImplementationID: "lintai.bundle"`
  - `ImplementationStamp`: version/build stamp for the producer + esbuild version
  - `ContractVersion: "bundle-v1"`
  - `EffectiveConfiguration`: normalized strictly to canonical JSON primitives (`map[string]any`, `[]any`, `[]string`, `bool`, `string`) per `internal/canonical` (no Go structs or `map[string]string`).
- **`GenerationMetadata`:**
  - `InputRevision`: SHA-256 over sorted `(Target, OutputFile, output_js_sha256, output_map_sha256)` tuples and one `(Target, manifest_sha256)` tuple per target. For an analysis target, hash the metafile in place of the manifest.
  - `Scope`: canonical JSON map listing selected targets, their kinds, and their manifest path or entry points.
  - `AnalyzedFiles`, `SourceDigests`, `Documents`: empty (`nil`). Reporting anchors come from `ts.*` entities (`ts.module`, `ts.fn`) so this producer never interferes with `ts` suppression coverage or claims `node_modules` files as workspace coverage.
  - `ReusableFromObservations`: `false`.
- **Demand gating:** Handled by the LintAI engine; unused producers are not prepared.

---

## 9. Known limitations

1. **Inlined constants and TypeScript enums:** A bundler can copy a constant into another file and drop the file that defines it. For manifest targets the behaviour is the bundler's own. For analysis targets, esbuild 0.25.12 with `MinifySyntax: true` inlines `null`, `undefined`, booleans, integers, other numbers of at most 8 characters, and strings of at most 3 characters. It inlines numeric and string enum members of any length. The defining file then leaves the output's input list. Longer string constants are not inlined and their file stays. `output_input` proves that a module's code is absent, not that its constant values are absent.
2. **Functions inlined by esbuild:** esbuild also inlines an empty function and a function that only returns its argument, and removes their file from its own input list. A manifest converted from an esbuild metafile has the same gap. The inlined code of such a function has no host access of its own.
3. **CommonJS packages are not tree-shaken internally:** ESM packages tree-shake to used exports; CommonJS packages (such as `moment` and `lodash`) are retained whole, so any host access anywhere inside a retained CommonJS module is reported. Reporting every free identifier makes this larger than a match on known APIs would.
4. **Access without a global name:** `fn.constructor("code")` reaches `Function` through a property of an ordinary value and is not reported. In an output that is not an ES module, `this` in a plain call of a non-strict function is the global object; only top-level `this` is reported.
5. **Host state read through values:** `date.getHours()`, `new Date(2026, 0, 1)`, `Date.parse` of a string without an offset, `toLocaleString()` and `localeCompare()` use the host's time zone or locale. `error.stack` can contain file paths. The scanner has no types and does not report these.
6. **Attribution after inlining:** When a minifier inlines a function, an access in it can be attributed to the file that called it. The access is still reported.
7. **Workspace package `dist/` outputs:** In yarn/pnpm workspaces where an app imports `@scope/pkg` via its built `dist/index.js`, the app bundle retains `packages/pkg/dist/index.js` (not `packages/pkg/src/**`), and `dist/` must be built beforehand. A forbidden path pattern must include the `dist/` path. Target `packages/pkg/src/**` directly when auditing package sources.
8. **Code outside the outputs:** A worker bundle is an opaque output for a manifest target. An analysis target does not follow `new Worker(new URL(...))`, but reports `Worker`, `URL` and `import.meta`. Inline scripts in HTML that the bundler does not process, and scripts loaded from other origins, are not covered. Assets replaced by `LoaderEmpty` are not scanned.
9. **Platform:** Results hold for the analysed platform (section 1).
10. **Undetected build inputs:** Section 4 lists the changes that verification does not detect.

---

## 10. Validation plan and exit criteria

### A. Deterministic synthetic fixture suite (Go `testing`)

The Go tests must not need Node or a Node bundler. Fixtures build with in-process esbuild, write the outputs to a temporary directory, and produce the manifest through the converter. All fixtures assert exact diagnostics (with `.expectNonEmpty(...)`) and byte-identical output across two runs. Fixtures 1-3 and 13-18 use manifest targets; the others use analysis targets.

1. **Client isolation hit:** `apps/web/src/app.ts` transitively imports `apps/server/src/db.ts` through `packages/shared/src/barrel.ts` -> violation anchored on `apps/web/src/app.ts` with `ForbiddenFile = "apps/server/src/db.ts"` even when `ts` excludes `apps/server/**`.
2. **Client isolation tree-shaken pass:** `apps/web/src/app.ts` imports a pure helper from `barrel.ts` that also re-exports `db.ts` (`sideEffects: false`) -> `db.ts` has 0 bytes -> 0 violations.
3. **Enum/constant inlining (documented limitation):** With `MinifySyntax: true`, `apps/web/src/app.ts` imports values from `apps/server/src/const.ts`. A numeric constant, a string enum member and the constant `"abc"` -> `const.ts` is absent from `output_input`. The constant `"abcd"` -> `const.ts` is present.
4. **ESM vs. CommonJS `node_modules` tree-shaking:**
   - ESM `mixed-esm-pkg` exporting pure `add` + unused `fetchStuff` -> `add` only -> 0 violations.
   - ESM `sneaky-pkg` calling `Date.now()` and `window.fetch()` -> reported with `Pkg = "sneaky-pkg"`, `("Date", "now")` and `("fetch", "")`, mapped to `(/clock, /now)` and `(/network, /fetch)`.
   - CJS `mixed-cjs-pkg` exporting pure `add` + unused `fetchStuff` -> flagged (pins CJS whole-module behavior).
5. **Pure re-export barrel package:** `src/pure/dates.ts` imports through a 0-byte re-export `node_modules/barrel-pkg/index.js` to a leaf calling `Date.now()` -> violation reported.
6. **Type-only imports:** `import type { Stats } from "node:fs"` and `import type { FC } from "react"` -> 0 `external_import` rows and 0 violations.
7. **Shipped source maps (`node_modules` and symlinked workspace `dist/`):** Both a package file and a symlinked `packages/pkg/dist/index.js` shipping `//# sourceMappingURL=index.js.map` pointing to `src/orig.ts` -> stripped -> attributed to the real `InputFile`, 0 `unlisted_source` rows.
8. **Line 1 column 0 attribution:** Input file starting at byte 0 (`Date.now()`) after another bundled module -> attributed to the second module (not misattributed to the previous file), plus non-ASCII characters before an access on the same line (verifies UTF-8-to-UTF-16 column conversion).
9. **Dead branches and dev defines:** `if (false) { fetch("/dev"); }` and `if (process.env.NODE_ENV === "development") { fetch("/dev"); }` -> folded -> 0 violations.
10. **Two entries sharing a file:** `entryA.ts` imports pure `add`, `entryB.ts` imports `now` from shared `util.ts` -> only `entryB.ts` gets `("Date", "now")`.
11. **Node built-in in browser target and `"browser": false`:**
    - Live `import { readFileSync } from "node:fs"` from two different importers -> build succeeds; each importer gets its own `external_import` row with the `input_package` join intact.
    - Dead `import { readFileSync } from "node:fs"` -> 0 violations.
    - Package with `"browser": { "fs": false }` -> resolved as `(disabled):...`, 0 `external_import` rows.
12. **Forms, shadowing and guards:** a table test on `host_access` rows and Rule 3 results.
    - `new Date(0)`, `x instanceof Date`, `Math.max(1, 2)`, `const { max } = Math`, `new Map()` -> 0 violations.
    - `new Date()`, `new Date`, `new Date(...args)`, `Date()`, `Math.random()`, `Math[key]`, `new Intl.NumberFormat()`, `new WeakRef(x)`, `Array.prototype.x = f` -> 1 violation each.
    - **Aliased `Date`:** `const D = Date; D.now()` -> `("Date", "", /reference)`. `const { now } = Date` -> `("Date", "now", /member)`. `const g = globalThis; g.fetch()` -> `("globalThis", "", /reference)`. Each is a violation.
    - Hoisted `function fetch() {}`, `{ fetch: 1 }`, `o.fetch`, a parameter named `fetch` -> 0 rows. `typeof process !== "undefined"` and `typeof window.fetch` -> `/typeof` rows, 0 violations.
    - The same names at the top level of an output without imports or exports -> 0 rows for names that the output defines.
    - `eval("1")`, `new Function("return 1")` and `import(url)` -> 1 violation and one `dynamic_code` row each.
    - **`XMLHttpRequest` in a dependency:** a CommonJS package that calls `new XMLHttpRequest()` -> violation with that package's `InputFile`, although neither the scanner nor the registry names it, and `access_capability` gives `(/unmapped, /unmapped)`.
    - A rule that adds a `permitted` clause for `console` -> `console.log` passes and `fetch` is still reported.
13. **Function inlined by the minifier:** `apps/server/src/id.ts` exports `function f(a) { return a }`, and the app calls it. Bundle with esbuild without minification and take the module list from that metafile. Then minify the output with `api.Transform`, with the first map inline as its input map, as a build that minifies after bundling does. Assert first that no mapping of the final map points to `id.ts`. -> Rule 1 reports `id.ts`.
14. **Stale manifest:** Build once and assert that the check passes. Then, one at a time from a fresh copy: edit an input, delete an input that tree-shaking removed, edit an output, delete a map, add an unlisted `.js` file to `outDir`, set an unknown `version`, change `target`, and add an import to an output and update its digest. -> each fails `Prepare` with an error that names the file or field, and no fact is emitted.
15. **Code-split build:** Two entries share a chunk, and one entry loads a third module with `import("./lazy")` (`Splitting: true`). The lazily loaded module imports a forbidden file. -> the forbidden file is in the lazy output, `output_entry` gives only the entry that loads it, and the violation is anchored on that entry. The shared chunk has both entries.
16. **Opaque output:** A manifest with an `opaqueOutputs` item -> Rule 2 reports it. An entry that `ts` excludes -> Rule 2 reports it.
17. **Unmapped and unlisted attribution:** Remove the mappings of a line that contains `fetch()` -> the row remains with `InputFile = "<unmapped>"`. Point them to a file that is not in `modules` -> the row remains and `unlisted_source` has one row.
18. **Namespace:** Run fixtures 1 and 4 with namespace `artifact` and rules that use `artifact.*` -> the same findings.

### B. Representative repository validation (measured outside CI)
Use a real multi-package TypeScript repository with a Vite browser application. Do not record its name in this repository.
1. **Manifest target:**
   - Add the adapter to the project's own build and run that build. It produces a manifest that passes verification with 0 `unlisted_source` rows. List each opaque output.
   - Check that the clean baseline has no Rule 1 finding.
   - Plant a temporary import of a forbidden server file, run the project's build again, and check that Rule 1 reports it. Do the same with an import that is reached only through a lazily loaded chunk.
   - Change a source file without a build and check that the run fails as stale.
   - Remove the planted imports, run the build again, and check that the baseline is clean.
2. **Pure utility package analysis target:** All `packages/<shared>/src/utils/**/*.ts` files as entries in one target.
   - Verify that known clock and host access positives fire on the right files. Review every other finding and record whether it is a real host access. Record how many names the rule had to permit.

### C. Go / No-Go criteria
The spike **succeeds** if:
- All 18 synthetic fixture tests pass with `.expectNonEmpty(...)` and byte-identical output across repeated runs, on a machine without Node bundlers.
- On the representative repository (warm cache, `ts` producer scoped to the client app + shared packages):
  - the project's real build produces a manifest, a planted forbidden import is reported, and the clean baseline has no finding,
  - verification and scan of the application's outputs complete in **<= 3-4 seconds**, excluding the project's build (**<= 10 seconds** total with scoped `ts`), and
  - the pure-utility multi-entry target (50+ files) completes in **<= 1 second** warm.
- `--explain` produces valid proofs for joined `ts` + bundle violations.

The spike **pivots** if:
- CommonJS whole-module retention, or library code that tests for its environment, causes unacceptable noise on real pure-module audits -> pivot to function-level call-graph filtering on the bundled JS.
- The adapter cannot obtain a digest or an entry file for the modules of the representative build because of its plugins -> move that data from the plugin to a wrapper around the build command, and keep the manifest format.

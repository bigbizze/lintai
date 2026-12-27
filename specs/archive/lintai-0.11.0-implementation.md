# LintAI 0.11.0 implementation specification (Rev 5)

- **Status:** ready for implementation
- **Target release:** 0.11.0
- **Baseline:** 0.10.0 (`c350d6a7d9cd2c4fd23a5cae6117c728a53b5b57`)
- **Platforms:** Linux and macOS, x64 and arm64. Windows stays out of scope.

You are working in a clone of `bigbizze/lintai` at the baseline commit. Bump every package to 0.11.0.

## 0. What changed

### From Rev 4

1. `createCapturedLintaiPlugin(capture)` is covered (section 5.5). The workspace result and the capture now carry the rule list, so the captured plugin registers every `lintai/<id>` without starting a process.
2. `lintai rules` loads `lintai.toml` as optional, and `rulepack.Ensure` has defined behaviour when `[rules].entries` is absent (sections 5.3 and 7.1).
3. Rejecting the ID `analysis` is an explicit change in the SDK and in the Go runtime (section 5.2).
4. The sidecar's `builder` value has a defined source (section 7.2).
5. `engine/rules.go` function name corrected to `openRuleCatalog`.

### From Rev 3

1. Automatic rebuild is placed in the CLI layer and runs before the session decides whether to reuse its cached result (section 7). Rev 3 placed it "before loading the pack", which the cached path never reaches.
2. The helper contracts now state how predicate names are validated, how internal predicates are named, and the exact reason strings (section 4).
3. `typeReachIssues` is removed. `ts.type_reaches_incomplete(Type)` is already one atom in the prelude, so there is no boilerplate to remove.
4. No prelude changes ship in 0.11.0. Every helper is scoped by the caller's predicate in each clause.
5. `lintai rules --json` reports each rule's severity from `lintai.toml`, and `configs.all` uses it (section 5.3). This removes the default disagreement between the editor and `lintai check`.
6. The new `kind` field on a finding uses the existing diagnostic kind strings (section 6).
7. The data producer and rule-created entity locations move to a separate 0.11.1 specification (section 11).
8. The benchmark gate has a number, the read-only workspace case is defined, and the CI matrix is spelled out.

## 1. Objectives and non-goals

### Objectives

1. Cut the fail-closed boilerplate in rules with helpers in a new `@lintai/sdk/ts` entry point, built on the existing `rule(id).version().facts().program().report().message()` API.
2. Restore one host rule per lintai rule (`lintai/<id>`) plus `lintai/analysis` in the ESLint and Oxlint plugins.
3. Rebuild the rule pack automatically in unlocked mode.
4. Make the bulk-lint configuration hard to get wrong, and widen the Node and ESLint ranges.

### Not in this release

- Incremental TypeScript extraction, a language server and unsaved-buffer analysis. Extraction re-runs over the whole workspace on any change; that needs its own design first (0.12.0).
- An operating-system file watcher, and tuning of the no-change validation path.
- Per-file severity overrides in `lintai.toml`. Suppression allowances already cover exceptions for `lintai check`.
- New prelude relations, new base relations, or any change to the `ts.` vocabulary.
- The built-in data producer and rule-created entity locations (section 11).
- A second external producer, Windows, and a 1.0 freeze.

### Unchanged contracts

The pack format (`lintai-rules-v1`), the rule ABI (`lintai-pure-v1`), the lock format (`lintai.rules-lock/5`), the `lintai.toml` schema and the SDK's existing exports do not change. The serve protocol goes from 6 to 7.

## 2. Read first

- `testdata/call-provenance/writer-policy.ts` and `TestDeclaredWriterCapabilityPolicy` in `engine/engine_test.go`.
- `packages/sdk/src/index.ts`: `dlTag`, `formatValue`, `name`, `Fragment`, `ruleIdPattern`.
- `packages/client/src/plugin.ts`: `createRules`, `createLintaiRules`, the `visits` map, `openSession`, `LintaiCapture`, and the capture path used by `createLintaiSession`.
- `createCapturedLintaiPlugin` in `packages/eslint-plugin/src/index.ts` and `packages/oxlint-plugin/src/index.ts`, and its callers in `benchmarks/g3/host.mjs` and `scripts/smoke-npm-install.mjs`.
- `runtime/runtime.go`: `ValidateRuleID`. `internal/workspace`: `ResolveConfigPath`, `LoadWorkspaceConfig`.
- The 0.9.1 host plugins, which already had the target model: `git show v0.9.1:packages/eslint-plugin/src/index.ts`, `git show v0.9.1:packages/oxlint-plugin/src/index.ts`, and `loadRuleIds` in `git show v0.9.1:packages/client/src/client.ts`.
- `cmd/lintai/main.go`: `runBuildRules`, `runRules`, `runOnce`, `projectFlags.open`, `serveSession.configure`, `RefreshFile`, `RefreshAll`.
- `internal/rulepack/build.go`: `Build`, `compile` (the esbuild call already sets `Metafile: true`).
- `engine/engine.go`: `refresh` and `check`, for the order in which a session validates observations and reuses its published result. `engine/rules.go`: `openRuleCatalog`, `ListRules`, `ListedRule`. `engine.FilesResult`.
- `server/server.go`: `ProtocolVersion`, `Finding`, and the two places that build findings. `packages/client/src/client.ts`: `protocolVersion` and the response validation.
- `observe/observe.go`: `Record`, `New`, `Set.Changed`.

## 3. Behaviours this release must keep or restore

Each item has a test in section 10. If a design choice during implementation would remove one of these, stop and ask the owner. Do not decide it yourself.

1. In unlocked mode, editing a rule file or a file it statically imports takes effect on the next `lintai check` and on the next editor request, with no manual command.
2. On a fresh checkout in unlocked mode, ESLint and Oxlint load and lint without a manual build step.
3. A team can set `"error"`, `"warn"` or `"off"` for one lintai rule, for all files or for a `files` glob, in the ESLint or Oxlint configuration.
4. An inline disable comment for `lintai/<id>` silences that rule only.
5. Disabling a `lintai/<id>` rule never hides an analysis failure, a rule execution error or an unused suppression.
6. With a rules lock, nothing is rebuilt, and a missing or mismatched pack is rejected before any rule code runs.
7. `lintai check` and `lintai serve` never start a Node process.
8. A rule written against the 0.10.0 SDK and `ts.` vocabulary runs unchanged and produces the same findings. The one exception is a rule whose ID is `analysis` (section 5.2).

## 4. Fail-closed helpers: `@lintai/sdk/ts`

### 4.1 Problem

`writer-policy.ts` is 62 lines. About 31 are plumbing: resolving an exported declaration across six ways the evidence can be missing, and collecting call sites with four ways the declared callee can be unknown. Three lines are the policy. Authors either copy this plumbing or leave it out, and a rule that leaves it out passes when evidence is missing.

### 4.2 Package layout

- Add `packages/sdk/src/ts.ts` and the export map entry `"./ts"` in `packages/sdk/package.json` (types and default, like `"."`).
- The module imports only from `./index.js`. It uses no Node API, because esbuild bundles it into the pack and the pack runs in Goja.
- Each helper returns a frozen `Fragment`. Build the fragment text inside `ts.ts`; do not add a public way to turn an arbitrary string into a fragment.

### 4.3 Rules common to all helpers

- **Predicate names.** Every option that names a predicate is a string matching `^[a-z][a-z0-9_]*$` and must not contain `__`. A helper throws `TypeError` naming the option otherwise. `dl` renders an interpolated string as a quoted constant, so helpers must write these names into the fragment text directly, after validation.
- **Internal predicates.** A helper names its internal predicates `<output>__<suffix>`, where `<output>` is the helper's primary output option. The double underscore is reserved for helpers. Two calls with the same output name produce a duplicate `Decl`, which the engine already reports at program analysis. Before writing the helpers, confirm with a one-line engine test that Mangle accepts `__` inside a predicate name; no 0.10.0 code uses one. If it does not, use `_x_` as the reserved separator everywhere this document says `__`.
- **Declarations.** A helper emits a `Decl` for every predicate it defines. The caller declares the predicates it passes in.
- **Scope in every clause.** No clause may range over the whole workspace. Each clause that reads a `ts.` relation also contains the caller's scope or input predicate, placed first in the body.
- **Reason values.** Export resolution uses the fixed strings listed below. Call declaration issues pass through the producer's reason names as strings, and use a fixed fallback for missing evidence.

### 4.4 `resolveExportedDecl(options)`

Options: `entries` (caller predicate, arity 2: file, exported name), `space` (a `Name`, `dl.name("type")` or `dl.name("value")`), `kinds` (a non-empty array of `Name`, for example `dl.name("interface")`), `target`, `issue`, `uncertain` (predicate names to define).

Generated program, with `T` for `target`, `I` for `issue`, `U` for `uncertain`, `E` for `entries`:

```
Decl T__binding(Export).
T__binding(X) :- E(F, N), ts.module_path(M, F), ts.module_export(X, M, N, <space>).
Decl T__bound(File, Name).
T__bound(F, N) :- E(F, N), ts.module_path(M, F), ts.module_export(_, M, N, <space>).
Decl T__has_target(Export).
T__has_target(X) :- T__binding(X), ts.export_target(X, _).
Decl T(Declaration).
T(D) :- T__binding(X), ts.export_target(X, D), ts.declaration(D, _, <kind>).      # one clause per kind
Decl I(Reason).
I("missing export") :- E(F, N), !T__bound(F, N).
I("export inventory incomplete") :- E(F, _), ts.module_path(M, F), ts.module_exports_incomplete(M, _).
I("export incomplete") :- T__binding(X), ts.export_incomplete(X, _).
I("missing export target") :- T__binding(X), !T__has_target(X).
I("missing or unsupported declaration") :- T__binding(X), ts.export_target(X, D), !T(D).
I("declaration incomplete") :- T(D), ts.declaration_metadata_incomplete(D, _).
Decl U().
U() :- I(_).
```

Two differences from the hand-written rule are intended:

- "Missing export" is checked per entry (`T__bound`). The hand-written rule uses one global flag, so with two entries a missing one goes unnoticed when the other resolves.
- The last two reasons say "declaration" where the hand-written rule says "owner", because the helper is not specific to that rule.

### 4.5 `scopedCallSites(options)`

Options: `scope` (caller predicate, arity 1: file), `out` (predicate to define, arity 2: site, file).

```
Decl O(Site, File).
O(S, F) :- SC(F), ts.site(S, F), ts.call_site(S).
```

Select all supported invocations in the scoped files, including module-level calls and calls in instance field initializers that have no ordinary function owner. Exclude function-valued argument sites that are not invocations.

### 4.6 `callDeclarationIssues(options)`

Options: `sites` (predicate of arity 2: site, file, normally the output of `scopedCallSites`), `issue` (predicate to define, arity 3: site, file, reason).

```
Decl I__declared(Site).
I__declared(S) :- SI(S, _), ts.call_declaration(S, _).
Decl I__incomplete(Site).
I__incomplete(S) :- SI(S, _), ts.call_declaration_incomplete(S, _).
Decl I(Site, File, Reason).
I(S, F, Reason) :- SI(S, F), ts.call_declaration_incomplete(S, R), Reason = fn:string:replace(fn:name:to_string(R), "/", "", 1).
I(S, F, "missing declaration") :- SI(S, F), !I__declared(S), !I__incomplete(S).
```

The helper passes through every incompleteness reason with only its leading slash removed. The current producer emits `unresolved`, `synthetic` and `unsupported`. A behavioral test also exercises a future reason and the `missing declaration` fallback.

### 4.7 The ported rule

Keep the hand-written rule as `testdata/call-provenance/writer-policy-manual.ts`, selecting the same scoped invocations and passing through incompleteness reasons. Replace `testdata/call-provenance/writer-policy.ts` with:

```ts
import { dl, rule } from "@lintai/sdk";
import { callDeclarationIssues, resolveExportedDecl, scopedCallSites } from "@lintai/sdk/ts";

export default rule("arch.no-writer-write")
	.version(1)
	.facts(() => ({
		policy_scope: [["calls.ts"]],
		owner_entry: [["contracts.ts", "PublicWriter"]],
	}))
	.program(dl`
		Decl policy_scope(File) descr [extensional()].
		Decl owner_entry(File, Name) descr [extensional()].

		${resolveExportedDecl({
			entries: "owner_entry",
			space: dl.name("type"),
			kinds: [dl.name("interface"), dl.name("class")],
			target: "owner",
			issue: "selection_issue",
			uncertain: "selection_uncertain",
		})}
		${scopedCallSites({ scope: "policy_scope", out: "selected" })}
		${callDeclarationIssues({ sites: "selected", issue: "signature_issue" })}

		Decl forbidden(Site).
		forbidden(S) :- selected(S, _), !selection_uncertain(), ts.call_declaration(S, D),
			ts.declaration_member(D, O, "write"), owner(O).
		Decl indeterminate(Anchor, File, Reason).
		indeterminate(S, F, Reason) :- signature_issue(S, F, Reason).
		indeterminate(M, F, Reason) :- policy_scope(F), ts.module_path(M, F), selection_issue(Reason).
	`)
	.report("forbidden", "indeterminate")
	.message((row, ctx) =>
		ctx.assertion_id === "forbidden"
			? "Forbidden member: Writer.write"
			: `Cannot establish Writer.write policy: ${row.Reason}`,
	);
```

The fixture uses a concrete `Writer` class and calls its `write` method from an instance field initializer without an attributable owner. The helper and manual rules both report the located violation.

### 4.8 Documentation

Add a "Fail-closed helpers" subsection to `docs/api.md` under "Rule module shape and caveats": the three helpers, their options, the predicates each defines, the reason strings and the `__` naming rule. Port one example in `docs/examples.md` that resolves an export or collects call sites.

## 5. Host rules: `lintai/<id>` and `lintai/analysis`

### 5.1 Who decides severity

- `[rule."<id>"]` in `lintai.toml` stays the only Go-side severity and options key. `severity = "off"` means the rule is not evaluated by `check` or by `serve`, as in 0.10.0.
- For rules that are evaluated, the ESLint or Oxlint configuration decides whether a finding is shown as an error or a warning, for which files, and whether an inline comment disables it. The plugin never reads `lintai.toml`.
- `lintai check` reports at the `lintai.toml` severity and knows nothing about the host configuration. Exceptions for `lintai check` go through suppression allowances.

State the remaining difference in `docs/api.md` under "Linter rules": per-file overrides and inline disables written for ESLint or Oxlint do not affect `lintai check`. A team that wants one result in CI and the editor runs the host linter in CI with `createCLILintaiPlugin`.

### 5.2 Registered rules

Remove `lintai/error` and `lintai/warning` from both plugins. Start from the 0.9.1 plugin code. Register:

1. `lintai/<id>` for each rule in the listing (section 5.3), in ID order.
2. `lintai/analysis`, always.
3. The authoring rules, as today.

Keep the existing `visits` map so that one file visit makes one request however many rules are enabled.

`lintai/<id>` reports a finding when its `ruleId` equals the ID, its `kind` is `architecture_violation`, and the file's saved text matches (the existing mismatch rule for ranged findings stays).

`lintai/analysis` reports:

- every workspace problem, repeated on every file as today;
- the unsaved-file notice;
- every finding whose `kind` is not `architecture_violation`, including kinds the plugin does not know;
- every `architecture_violation` whose `ruleId` has no registered host rule, with the suffix " (restart the linter to configure this rule separately)";
- a restart notice when the initial listing had errors and registration was incomplete. The current analysis owns the actual rule errors; do not repeat the initial listing errors.

Reserved IDs:

- **`analysis`.** 0.10.0 accepts it: `rule()` in `packages/sdk/src/index.ts` checks only `ruleIdPattern`, and `runtime.ValidateRuleID` checks only `RuleIDPattern`. Reject it in both places with a message that says the ID is reserved for the host rule `lintai/analysis`. The Go check is required so that a pack built without the SDK cannot carry the ID.
- **Authoring rule names.** Go does not know them. If a pack rule's ID equals an authoring rule's name, the plugin does not register a host rule for it, reports its findings through `lintai/analysis`, and adds a problem that names the collision.

### 5.3 Rule listing at plugin creation

When `createLintaiPlugin` is called and `enabled !== false`, the plugin runs `lintai rules --json --workspace-root <root>` once, synchronously, and adds `--rules-lock <path>` when the `rulesLock` option is set.

Changes to `lintai rules`:

- It loads the workspace configuration the way `check` and `serve` do: `workspace.ResolveConfigPath(physical, cwd, "")` and `LoadWorkspaceConfig` with the returned `optional` flag, which is true for the default path. A missing `lintai.toml` is not an error. Do not copy `runBuildRules`, which requires the file.
- It adds `"severity": "error" | "warning" | "off"` to each rule in the JSON output: the value of `[rule."<id>"].severity`, default `error`, also when there is no `lintai.toml`. `engine.ListRules` stays free of policy; add the field in the command.
- Without `--rules-lock` it uses the automatic rebuild of section 7 before listing.
- With `--rules-lock` it never rebuilds. It reads the selected lock and compares its pack digest with the exact bytes read for listing before inspecting any entry. A missing, invalid or mismatched lock fails the listing. `check` and `serve` enforce the full lock, including policy and suppression allowances, before analysis.

Plugin behaviour:

- `configs.all` sets `lintai/analysis` to `"error"` and each `lintai/<id>` to `"error"`, `"warn"` or `"off"` according to the listed severity. Rules set to `off` are still registered, so a configuration that names them does not fail.
- Fresh checkout, unlocked: the listing builds the pack, so every `lintai/<id>` exists when the configuration is evaluated.
- Locked with no pack on disk: `createLintaiPlugin` throws an error that says to run `lintai build-rules`, then retry with the existing lock. A configuration that names `lintai/<id>` would otherwise fail with the host's unknown-rule error, which says nothing useful.
- Any failure of the listing command or validation of its output: throw the original error during plugin creation, before host configuration or overrides can produce an unknown-rule error.
- An incomplete listing still registers entries with a listed severity. An entry in `errors` has no host rule. Report current analysis errors and a separate notice to restart the linter after fixing them; do not keep stale listing errors. A configuration naming an unregistered rule can fail with the host's unknown-rule error until the restart.
- `enabled: false`: the plugin does not run the binary and registers only `lintai/analysis` (inert) and the authoring rules. Document that a configuration naming `lintai/<id>` must be applied only when the plugin is enabled.
- The listing is read once. A severity changed in `lintai.toml` reaches `configs.all` after the linter restarts. `serve` itself re-reads `lintai.toml` on each request, so a rule set to `off` stops being evaluated immediately.

### 5.4 Rule IDs that contain `/`

`ruleIdPattern` allows `/`. ESLint resolves an unscoped plugin's rule by splitting at the first `/`, so `lintai/arch/no-foo` is expected to resolve; Oxlint is unverified. Add a packed smoke test in each plugin for an ID containing `/` that checks configuration lookup, a severity override and an inline disable. If either host fails, remove `/` from `ruleIdPattern` and add a migration note. Record the outcome in the changelog either way.

### 5.5 `createCapturedLintaiPlugin(capture)`

Both plugins export `createCapturedLintaiPlugin(capture)`, whose contract is that it never starts a lintai process. In 0.10.0 that holds because it registers only the two fixed rules. A capture lists findings, so it does not name rules that had no findings or that are set to `off`. With per-rule host rules, a configuration naming such a rule would fail with the host's unknown-rule error.

Carry the rule list on the capture:

- `LintaiCapture` gains `readonly rules: readonly { id: string; severity: "error" | "warning" | "off" }[]`, frozen like the rest of the capture, filled from the workspace result (section 6).
- `createCapturedLintaiPlugin(capture)` registers `lintai/<id>` for every entry of `capture.rules`, registers `lintai/analysis`, and builds `configs.all` from the severities by the mapping of section 5.3. It starts no process and reads no file.
- A failed capture has an empty `rules` list. The plugin then registers only `lintai/analysis` and the authoring rules, and reports the capture's problems there.
- A partial capture can omit rules that failed to load. A host configuration naming one of them can fail with an unknown-rule error; after repair, create a new capture and plugin to register it.
- Routing, the collision rule for authoring names and the orphan rule of section 5.2 apply unchanged.

`createLintaiPlugin` and `createCLILintaiPlugin` keep using the listing command of section 5.3, because they must know the rule IDs when the configuration is evaluated, which is before any capture exists.

## 6. Serve protocol 7

Set `server.ProtocolVersion` and the client's `protocolVersion` to 7. Add one field to `server.Finding`:

```go
Kind string `json:"kind"` // diagnostics.Kind: "architecture_violation", "rule_execution_error" or "unused_suppression"
```

Use the existing `diagnostics.Kind` strings, which `lintai check --json` already prints as `diagnostic_kind`. The field is required. The client rejects a finding without a string `kind` and passes unknown values through, so that the plugin routes them to `lintai/analysis`.

The reason for the field: an unused-suppression diagnostic carries the suppressed rule's ID and a location. Without `kind` it would be reported under `lintai/<id>` and could be silenced there.

Add the rule list to `server.WorkspaceResult`:

```go
Rules []RuleStatus `json:"rules"` // every rule of the analysed pack, sorted by ID

type RuleStatus struct {
    ID       string `json:"id"`
    Severity string `json:"severity"` // "error", "warning" or "off"
}
```

- The list comes from the analysis itself, not from a second read of the pack. Add `Rules` to `engine.FilesResult`, filled from the rule catalog the run prepared and the session's `Config.Rule`, and kept in the published result so that a reused result returns the same list.
- It holds every pack entry that has a valid, unique ID, whatever its severity and whether or not its evaluation succeeded. An entry that failed before its ID was known is not listed; its error is already a workspace problem.
- The field is required and may be empty. The client validates it and copies it to `LintaiCapture.rules`.
- `DocumentResult` does not change.

No other protocol change. Update the protocol description in `docs/api.md`.

## 7. Automatic rule-pack rebuild in unlocked mode

### 7.1 Where it runs

Add `rulepack.Ensure(ctx, root, entries, mode)` in `internal/rulepack`. It returns after making sure the workspace's published `.lintai/rules.json` is current, rebuilding when needed. Call it only when no rules lock is selected, from:

- `runOnce` (the `check` path), before the session is opened, with `observe.Full`, except for an explicit configuration that declares entries;
- `runRules`, before listing, with `observe.Full`;
- every `serveSession` operation (`RefreshFile`, `RefreshAll`), after `configure` has the current configuration and before the call is passed to the engine session, with `observe.Quick`.

The serve placement matters. `Session.refresh` can return its cached result when the published observations are unchanged, and the pack observation covers the pack file, not rule sources. `Ensure` must therefore run before the session is asked anything. When it rebuilds to different pack bytes, the session re-runs through its normal path. Identical pack bytes permit reuse only when the publication is eligible and all other observations still hold. In particular, a rule source that is also an analyzed source can invalidate the result.

An operation consuming the published pack carries the exact-byte digest prepared or validated for it to the engine, including a prebuilt pack with no sidecar or configured entries. A different pack observed on reopening fails the operation rather than running the wrong rules. A cached result is reused only if its pack identity matches the prepared one as well as satisfying its observations. `engine.Open` callers that are not the CLI do not get automatic rebuild; say so in `docs/go-api.md`.

Which entries `Ensure` receives:

- With no explicit config, `check` passes the `Entries` of the workspace-root configuration. With `--config <file>` and an entries list, it compiles those entries into an operation-local in-memory pack and leaves both published files untouched. If that configuration has no entries key, it consumes the published pack. In 0.10.0 `check --config` used whatever pack was on disk. `serve`, `rules` and `build-rules` use the workspace-root `lintai.toml`. Document this under the `--config` flag.
- `serve` passes `s.config.Entries`; `rules` passes the entries of the configuration it loaded (section 5.3).

When `entries` is `nil`, which means there is no `lintai.toml` or it has no `[rules].entries` key:

- If `.lintai/rules.json` exists, `Ensure` hashes its bytes for this operation without reading the sidecar, judging freshness or rebuilding. A workspace with a prebuilt pack and no configured entries keeps working as in 0.10.0.
- If the pack is missing, `Ensure` returns the error `Build` already gives for `nil` entries ("configure [rules].entries in lintai.toml ..."). The engine's own message for a missing pack says to run `lintai build-rules`, which would then fail with that same error.

An empty list (`entries = []`) is not `nil`: `Ensure` treats it like any other list and builds an empty pack.

### 7.2 The sidecar

`rulepack.Build` writes `.lintai/rules.inputs.json` after the published pack. An operation-local pack writes neither file:

```json
{
  "format": "lintai-rules-inputs-v1",
  "builder": "<lintai version>",
  "abi": "lintai-pure-v1",
  "entries": ["lintai-rules/arch.ts"],
  "pack": "sha256:<digest of .lintai/rules.json>",
  "inputs": [{ "path": "lintai-rules/arch.ts", "sha256": "<hex>" }]
}
```

- `builder` is the constant `rulepack.BuilderVersion`. Add it to `internal/rulepack` with the value `"0.11.0"`. There is no version constant in the Go code today. Add a Go test that reads `packages/lintai/package.json` and fails when its `version` differs from the constant, so the two are bumped together. Its purpose is to rebuild after an upgrade of the binary, whose bundler version or options may differ.
- `entries` is the sorted `[rules].entries` list.
- `inputs` is the union of the `Inputs` keys of every entry's esbuild metafile, sorted and deduplicated, with the content digest read at build time. A path under the workspace root is workspace-relative with `/` separators; any other path is absolute.
- Write the pack first, then the sidecar, each with `atomicfile.Write`. A crash between the two leaves a sidecar whose `pack` digest does not match, which counts as stale.
- The sidecar is local. It is not part of the pack digest or the lock, and locked mode never reads it. `lintai build-rules` writes it too. Tell users to add it to `.gitignore`.

### 7.3 When the pack is stale

`Ensure` rebuilds when any of these holds:

- the sidecar is missing, unreadable, or has another `format`, `builder` or `abi`;
- `entries` differs from the sorted configured entries;
- the pack is missing or its digest differs from `pack`;
- an input is missing or its content changed. Build an `observe.Set` of `Content` records from `inputs` and use `Changed` with the given mode. In `serve`, keep that set for the life of the `serveSession` so that later `Quick` validations use the stat hints.

Known limit, to document in `docs/trust.md`: a change that alters module resolution without changing any recorded input is not detected. Examples are adding `helper.ts` beside an imported `helper.js`, or editing a `package.json` `exports` map. `lintai build-rules` always rebuilds.

### 7.4 Failures

- **Build error.** `Build` already writes nothing until every entry compiles, so the previous pack and sidecar stay. `Ensure` returns the build error. `check` and `rules` print it and exit 3. `serve` returns it as the operation's error, which the plugin shows through `lintai/analysis`. Do not analyse with the previous pack after a failed rebuild.
- **Read-only workspace.** If a published pack needs a rebuild and the write fails, return an error that names the path. If the pack is current, nothing is written. Explicit configurations with entries compile their own operation-local pack without writing either published file.
- **Concurrent rebuilds.** The plugin's listing, `serve` and a terminal `check` can rebuild at the same time. Each write is an atomic replacement. Operations opening a published pack check its exact-byte digest against the one they prepared; if a different pack appears, fail and allow a retry. Operation-local packs are independent of those writes.

### 7.5 Locked mode and `lintai lock`

- With a rules lock, `check`, `serve` and `rules` never call `Ensure` and never read the sidecar. All three verify the pack digest before running rule code. `check` and `serve` also verify the policy digest and suppression allowances before analysis.
- `lintai lock` does not rebuild. If a sidecar exists and section 7.3 says the pack is stale, `lintai lock` fails and says to run `lintai build-rules` first, so that a stale pack cannot be approved by accident. With no sidecar it approves the pack on disk, as today.
- `lintai build-rules` remains the explicit command for CI.

## 8. Host ergonomics and runtime ranges

- **`createCLILintaiPlugin(options)`.** Export it from both plugins. It is `createLintaiPlugin({ ...options, operation: "invocation" })`.
- **Bulk warning in live mode.** In `packages/client/src/plugin.ts`, when `operation` is `"live"` and more than 25 distinct documents are served within 5 seconds, write one warning to stderr that recommends `createCLILintaiPlugin`. Write it at most once per plugin instance. `LINTAI_SILENCE_HINTS=1` disables it.
- **Node range.** Set `engines.node` to `>=22.0.0` in every package and remove the `<27` cap. `.node-version` stays as the development version.
- **ESLint range.** Set the `eslint` peer range of `@lintai/eslint-plugin` to `^9.0.0 || ^10.0.0`.
- **If the audit finds a real dependency** on a newer Node or ESLint API, keep the higher floor for that package and state the API in the changelog. Outside tests, the 0.10.0 JS packages import only the core modules `child_process`, `crypto`, `events`, `fs`, `module`, `os`, `path`, `stream` and `url`, so none is expected.
- **CI.** Add a matrix leg that runs the JS package tests and both smoke tests on Node 22 with ESLint 9, beside the existing leg on the `.node-version` Node with ESLint 10.

## 9. Breaking changes and migration

Create `CHANGELOG.md` at the repository root with a 0.11.0 entry, and add a "Migrating from 0.10.0" subsection to `docs/api.md`:

1. **Host rule names.** `lintai/error` and `lintai/warning` are gone. Use `lintai.configs.all`, or name `lintai/<id>` rules and keep `"lintai/analysis": "error"`. Replace inline disables of the two old rules with the specific `lintai/<id>`.
2. **Serve protocol 7.** Direct clients send `protocolVersion: 7` and read `kind` on each finding.
3. **Automatic rebuild.** In unlocked mode a manual `lintai build-rules` is no longer needed. Add `.lintai/rules.inputs.json` to `.gitignore`. Locked workflows are unchanged.
4. **`lintai rules --json`.** Each rule has a new `severity` field.
5. **Workspace result and captures.** `diagnostics/workspace` returns a required `rules` array, and `LintaiCapture` has a `rules` property. Code that constructs either by hand must add it.
6. **Reserved rule ID.** A rule may no longer be named `analysis`.
7. **`lintai check --config <file>`.** In unlocked mode the file's `[rules].entries` are compiled into an operation-local pack, leaving the published pack and sidecar untouched.
8. **Reason text.** Only for rules ported to the helpers: two reasons read "declaration" where a hand-written rule may have said something else.
9. **Rule IDs with `/`.** Only if section 5.4 required removing `/`.
10. **Node and ESLint ranges.** Node 22 and ESLint 9 are supported again.

## 10. Tests and gates

### Helpers

- `packages/sdk/src/ts.test.ts`: exact generated text for each helper; `TypeError` for an invalid predicate name, a name containing `__`, an empty `kinds` array and a non-`Name` `space`.
- `TestDeclaredWriterCapabilityPolicy` runs both `writer-policy.ts` and `writer-policy-manual.ts` on every fixture. The two must produce findings with the same rule, assertion, file and range. Messages must be equal except for the two reasons renamed in section 4.4. A concrete instance-field call must produce a located forbidden finding.
- A fixture with two `owner_entry` rows, one of which does not exist, reports "missing export" with the helper version.
- The behavioral tests of section 4.6 cover current and future incompleteness reasons and the missing-declaration fallback.
- Behaviour 8: existing rule fixtures and golden files pass, apart from the writer fixture and reference changes described above.

### Host rules

In the client and real ESLint tests, a complete listing failure throws its original error during configuration, including when a later override names a rule. A partial listing reports current analysis errors once, stops reporting them after repair, and retains restart guidance for its incomplete registration. An embedder using a partial capture can configure an omitted rule after creating a new capture and plugin. Exercise the bulk-hint threshold and plugin wiring with a fake clock and an isolated `LINTAI_SILENCE_HINTS` environment.

In both `pnpm smoke:npm` and `pnpm smoke:oxlint`:

- Fresh checkout with no `.lintai` directory: the configuration loads, the pack is built, and `lintai/<id>` findings are reported (behaviour 2).
- A `files` override sets one `lintai/<id>` to `"warn"` and another to `"off"`; an inline disable for `lintai/<id>` silences that rule only (behaviours 3 and 4).
- With every `lintai/<id>` set to `"off"`, an unused suppression, a rule execution error and a workspace problem are still reported under `lintai/analysis` (behaviour 5).
- A rule added to the pack after plugin creation is reported under `lintai/analysis` with the restart suffix.
- A rule with `severity = "warning"` in `lintai.toml` is `"warn"` in `configs.all`; a rule with `severity = "off"` is registered and reports nothing.
- An ID containing `/` (section 5.4).
- One request per file with 20 host rules enabled, asserted by counting requests.
- `createCapturedLintaiPlugin(capture)`: a configuration that names a rule with no findings and a rule set to `off` loads without an unknown-rule error; `configs.all` follows the capture's severities; no lintai process is started, asserted by creating the plugin after the session is disposed and with a `binary` path that does not exist. `benchmarks/g3/host.mjs` and `scripts/smoke-npm-install.mjs` are updated for the new rule names and still pass.
- `rule("analysis")` throws in the SDK, and a hand-built pack whose entry declares the ID `analysis` is rejected by the Go runtime.
- `diagnostics/workspace` returns `rules` sorted by ID, including a rule with no findings, a rule set to `off` and a rule whose evaluation failed; a reused result returns the same list.

### Automatic rebuild

- Unlocked `check`: editing a rule file changes the findings on the next run with no build command; editing a statically imported JSON file does the same (behaviour 1).
- Unlocked `serve`: after a first request, edit a rule file only and request again; the findings change. This is the case Rev 3's placement would have missed.
- A rule edit that does not change the bundled output leaves the pack bytes unchanged. With the rule excluded from analyzed sources and all other reuse conditions satisfied, count actual publications and verify that the prior result is reused.
- A rule that fails to compile: `check` exits 3 with the build error, the previous pack is untouched, and no findings from the previous pack are printed.
- Sidecar missing, sidecar with another `builder`, pack deleted, entry added to `[rules].entries`: each triggers a rebuild.
- No `lintai.toml` and a prebuilt pack: `check`, `serve` and `rules --json` work, write nothing, and `rules --json` reports every severity as `error`.
- No `[rules].entries` and no pack: `check` fails with the "configure [rules].entries" error.
- `entries = []`: an empty pack is built and `check` succeeds with zero rules.
- `check --config other.toml` compiles that file's entries without changing the published pack or sidecar. Cover a prebuilt default, an alternate empty pack, a return to the default and listing, and a replacement between preparation and actual check consumption.
- The `BuilderVersion` test of section 7.2.
- Read-only workspace with a current pack succeeds; with a stale pack it fails with the path in the message.
- Locked `check`, `serve` and `rules`: a stale sidecar and an edited rule cause no write, and a pack that does not match the lock is rejected before any rule code runs (behaviour 6).
- Locked listing accepts matching bytes and rejects a missing or invalid selected lock, byte-only changes, malformed packs and unapproved entries that throw on initialization. A pack mismatch takes precedence over inspection errors. A matching listing can succeed with a changed policy or widened suppression allowance, which locked analysis rejects.
- `lintai lock` refuses when the sidecar shows a stale pack.
- Behaviour 7: `scripts/smoke-npm-install.mjs` already checks an approved pack with no Node on `PATH`. Add the unlocked case beside it: with no Node on `PATH`, edit a rule file and run `lintai check`; the pack is rebuilt and the findings change.

### Whole-repository gates

- `go test -count=1 ./...` and `go test -race ./...` pass on Linux and macOS arm64.
- `pnpm bench:g3`: finding hashes are identical to the baseline, and the median wall time of `forced-full-cold` and of `singleton-warm` is within 5% of a baseline measured on the same machine in the same session. Record both sets of numbers in the pull request.
- CI is green on the full matrix, including the Node 22 with ESLint 9 leg.

## 11. Deferred to a 0.11.1 specification

Two items from Rev 3 are not specified well enough to implement and are removed from this release. A 0.11.1 specification must answer the following before either starts.

**Built-in data producer.** How arrays and nested objects map to relations; how value types are represented; size and depth limits and what a file over the limit produces; how a rule relates a data file to the `ts.module` entities under its directory, which the main use case (package boundaries from `package.json`) needs; whether demand can skip unread sources.

**Rule-created entity locations.** The name and shape of the anchor relation; how the engine tells a rule-owned entity from a producer-owned one; what happens with several targets; how an invalid anchor is reported.

## 12. Done when

- Every test in section 10 passes and each behaviour in section 3 has a named test.
- The pack format, rule ABI, lock format, `lintai.toml` schema, `ts.` vocabulary and prelude are byte-for-byte or semantically unchanged, and `git diff v0.10.0 -- backend/typescript/schema.mg backend/typescript/prelude.mg` is empty.
- `CHANGELOG.md` exists and the migration subsection is in `docs/api.md`.
- `docs/api.md`, `docs/install.md`, `docs/trust.md`, `docs/go-api.md` and the README describe automatic rebuild, the host rule names and the helpers, and no longer tell users to run `lintai build-rules` after each edit in unlocked mode.

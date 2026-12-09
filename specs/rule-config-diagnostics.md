# LintAI rule configuration findings specification

* **Status:** proposal
* **Baseline:** `7776dc9` (`0.11.2` merged)
* **Contract change:** a new builder method `.reportConfig()` and rule metadata field `reportConfigPredicates`; a new diagnostic kind `rule_configuration_error` with exit status 2; a `config_entry` field on diagnostics; `resolveExportedDecl` entries, targets and issues gain an `Entry` column; configuration and load errors get a location in `lintai.toml`.
* **Platforms:** Linux and macOS, x64 and arm64. Windows stays out of scope.

## 1. Problem and objectives

The motivating case is the npm package `semantic-values`. It ships four lintai rules in `lint/`. `docs/LINT.md` tells users to configure them in `lintai.toml`. The rule `semantic.writes-through-operations` (`lint/writes-through-operations.ts`) takes a list of write functions and write methods in its `writes` option. `docs/LINT.md` line 45 promises that an entry that cannot be found fails the run: "That way, renaming a write function can't quietly switch the rule off for it." Line 47 says the same for a missing type or member.

The rule keeps that promise only by accident. It reports `unresolved(Reason)` when an entry cannot be resolved (lines 58-63). The first argument of a reported predicate must be a producer entity with a location (`docs/api.md` line 70), so lintai 0.11.2 fails with:

```text
error [semantic.writes-through-operations/default] anchor "missing member" of unresolved("missing member") has no eligible producer-owned location
```

Three problems follow.

1. **A rule cannot report a problem in its own configuration as a finding.** The only outcome is a generic `rule_execution_error` with phase `report`. The message names the Datalog row, not the configuration. The documented workaround anchors the problem at a source module in the policy scope (`docs/api.md` line 218, `indeterminate(M, F, Reason) :- policy_scope(F), ts.module_path(M, F), selection_issue(Reason)`). That puts a configuration problem at line 1 of an unrelated file. It also fails open: when no scoped file is a module, the join has no row, the rule has no other finding, and the check passes.
2. **`resolveExportedDecl` issue rows do not say which entry failed.** The helper defines `issue(Reason)` only (`packages/sdk/src/ts.ts` lines 138-146). With several `writes` entries, the user cannot tell which one is wrong.
3. **Rule errors do not say which option or `lintai.toml` entry caused them.** A `config.parse` failure, a load failure, a duplicate rule ID and an unknown `[rule."<id>"]` table all produce a diagnostic with no location (`engine/engine.go` lines 780-797). A Zod failure arrives as one message string.

### Objectives

1. A rule can report a row whose anchor is an entry of its own options. The engine reports it as a configuration finding.
2. A configuration finding has a location in `lintai.toml`: the entry when the engine can find it, otherwise the closest enclosing value, the `options` key or the rule's table.
3. Configuration findings always have severity `error`, a distinct kind, exit status 2, and no suppression. They remove the rule's authority to prune suppressions. They never disable the rule.
4. The SDK helper `resolveExportedDecl` carries the entry through its target and issue rows.
5. Configuration-phase rule errors, load errors, duplicate IDs and unknown rule tables are located in `lintai.toml`. A `config.parse` failure that lists issues gives one located error per issue.
6. Fail closed in every combination of old and new SDK and engine (section 13).

### Not in this proposal

* No change to producer anchors, `ts.location` or the `AnchorSupport` contract (`facts/catalog.go` lines 75-79).
* No locations inside rule source files. A rule that reads hard-coded data, such as `testdata/call-provenance/writer-policy.ts`, keeps its current reporting.
* No new SDK helper for globs that match no file. See section 15, question 2.
* No change to the exit status of existing `rule_execution_error` diagnostics. A `config.parse` failure still exits 3. See section 15, question 1.
* No change to `scopedCallSites` or `callDeclarationIssues` (section 4.10).

## 2. Read first

* `engine/program.go`: `prepareProgram` (line 150), `generatedRulePlanKey` (line 230), `rulePlan.evaluate` (line 280), the eligible-anchor check (lines 301-338), `validateSuppressionPolicies` (line 496).
* `engine/engine.go`: `analyzeWithEvidence` (line 400), `assembleSeverity` (line 530), `runPreparedRule` (line 639), `unknownPolicyRules` (line 720), `compareDiagnostics` (line 741), `errorDiagnostic` (line 783).
* `engine/preparation.go`: `classifyRuleIDs` (line 17), `generateRulePrograms` (line 68).
* `engine/publication.go`: `newPublishedResult` (line 115), `project` (line 200).
* `engine/suppressions.go`: `collectGroups` (line 190), `covered` (line 249), `applySuppressions` (line 267), `blockingRuleErrors` (line 412).
* `engine/lock.go`: `policyDigest` (line 189).
* `engine/rules.go`: `ListedRule` (line 20), `ListRules` (line 154).
* `diagnostics/types.go`: `Kind` and `Diagnostic`.
* `runtime/runtime.go`: `RuleMetadata` (line 36), `inVM` (line 93), `decodeRuleMetadata` (line 116), `Configure` (line 375).
* `internal/workspace/config.go`: `RulePolicy` (line 30), `LoadWorkspaceConfig` (line 43), `decodeWorkspaceTOML` (line 120).
* `cmd/lintai/main.go`: exit codes (lines 29-34), `serveSession.configure` (line 268), `projectFlags.open` (line 567), text output (lines 666-674), `diagnosticsOutcome` (line 684).
* `server/server.go`: `Finding` (line 101), `findings` (line 250), `problemStrings` (line 265).
* `packages/sdk/src/index.ts`: `RuleDefinition` (line 178). `packages/sdk/src/ts.ts`: `resolveExportedDecl` (line 117).
* `docs/api.md`: builder methods (line 58), the anchor (line 68), config (line 89), fail-closed helpers (line 103), rule severity and exit codes (`#rule-severity`), diagnostic shape (`#diagnostic-shape-and-caveats`).
* `docs/go-api.md`: refresh methods and the serve protocol.
* `specs/lintai-refactor-implementation-r6.md` sections 4.4 (reporting support), 4.7 (tracking keys), 10.4 (reporting and failures), 12.1 to 12.6 (suppressions, lock, exit status).

## 3. Current behaviour that the design depends on

### 3.1 Anchors and the report phase

`rulePlan.evaluate` builds the set of eligible anchors from the producer anchors of the rule's required base relations (`program.go` lines 301-311). For each row of each reported predicate, the first argument must be in that set, or the rule fails with phase `report` (lines 330-338). This is the r6 rule: "A reported predicate's first argument must be an eligible entity with a location; otherwise the rule has a report error" (r6 section 4.4). A string constant built by the rule is never eligible. The check runs before any message, so one bad row fails the whole rule (r6 section 10.4).

`catalogForRule` finds the base relations that the rule needs from the premises of every clause of the rule and from the reported and `expectNonEmpty` predicates, which it uses as extra roots (`program.go` line 172, `catalog.go` lines 448-458).

### 3.2 Rule errors

`errorDiagnostic` builds every rule error with assertion `default`, kind `rule_execution_error`, severity `error`, a phase and no location (`engine.go` lines 783-797). The phases that come from configuration are:

* `load`: the entry failed to initialize. The message starts with the entry path (`preparation.go` line 71).
* `config`, duplicate ID: one error for each entry with the ID (`preparation.go` lines 33-44).
* `config`, parser failure: `rule.loaded.Configure` returned an error (`preparation.go` lines 82-86).
* `config`, unknown table: `[rule."<id>"]` names no loaded rule (`engine.go` lines 720-733).

`inVM` turns a JavaScript exception into `errors.New(ex.Error())` (`runtime.go` lines 108-112). A Zod 3 `ZodError` message is a JSON dump of its `issues` array, so the path of each issue survives only as text inside that dump.

### 3.3 `lintai.toml` has no positions

`decodeWorkspaceTOML` decodes with `github.com/BurntSushi/toml` v1.6.0 into `map[string]RulePolicy` (`config.go` lines 120-210). `RulePolicy.Options` is a plain `map[string]any` (line 32). The decoder keeps key positions in private fields only, and its public `MetaData` methods (`IsDefined`, `Type`, `Keys`, `Undecoded`) return none. Nothing in lintai today knows where a rule's table, its `options` key or an array element is in the file.

The policy digest of the rules lock reads `Config.Rule` only (`lock.go` line 189). Positions that are kept outside `Config.Rule` do not change lock approval.

### 3.4 `resolveExportedDecl`

The helper reads `entries(File, Name)`, defines `target(Declaration)`, `issue(Reason)` and `uncertain()`, and checks each entry on its own (`ts.ts` lines 117-148). The issue row has no column that identifies the entry. `scopedCallSites` and `callDeclarationIssues` report call sites, which are producer entities with locations (`ts.ts` lines 154-185).

### 3.5 Suppressions and pruning

Only error-severity `architecture_violation` diagnostics with a location are suppression candidates (`suppressions.go` line 197). `assembleSeverity` gives pruning authority to completed rules with severity `error` (`engine.go` lines 530-536), and `covered` reads that set (`suppressions.go` lines 249-258). `blockingRuleErrors` blocks a suppression write when a selected rule, or any rule for `--suppress-all` and `--prune-suppressions`, has a `rule_execution_error` (`suppressions.go` lines 412-428).

### 3.6 Publication and host display

`newPublishedResult` puts a diagnostic with a location in the group of its file and a diagnostic without one in the workspace problems (`publication.go` lines 124-129). A `rule_execution_error` makes the result non-reusable, so the next refresh runs again (lines 121-123). The server sends workspace problems as strings and skips located items in `problemStrings` (`server.go` lines 265-282). The host plugins repeat each problem on every file through `lintai/analysis` (`docs/api.md`, "Linter rules"). A host never lints `lintai.toml`, so a diagnostic in the `lintai.toml` group would not appear in an editor.

### 3.7 Freshness

The CLI records the content digest of `lintai.toml` (`config.go` lines 86-88). `serve` validates those observations on each request and opens a new session when they change (`main.go` lines 277-307). An engine session binds `Config` once at `Open` (`docs/go-api.md`). A compiled plan is cached by a key over the generated program, facts, reported and expected predicates and suppression declarations (`program.go` lines 230-278).

### 3.8 Exit status

`diagnosticsOutcome` counts `rule_execution_error` diagnostics (exit 3) and error-severity violations (exit 1), with exit 3 first (`main.go` lines 684-703). Exit 2 is "Invalid arguments, configuration, saved format or suppression policy" (`docs/api.md`, "Rule severity").

## 4. Public contract

### 4.1 `.reportConfig(...predicates)`

Add one builder method. The row for the table in `docs/api.md` line 58:

| Method | Phase | Required | Contract |
|---|---|---|---|
| `.reportConfig(...predicates)` | — | no | One or more predicates defined in the program whose rows are problems in this rule's options. Each one needs a `Decl`. The first argument is the entry: an option pointer string (section 4.2). Each row is one `rule_configuration_error`. |

Rules:

* A configuration predicate is reported like a `.report()` predicate. It needs a `Decl` that names its arguments. `message(row, ctx)` runs for each row with `ctx.assertion_id` set to the predicate name. `--explain` attaches the proof.
* A configuration predicate does not need producer anchor support. Its first argument is not looked up in the anchor index.
* A predicate must not be passed to both `.report()` and `.reportConfig()`. Loading the rule fails with phase `load`.
* `.suppression()` must not name a configuration predicate. Program analysis fails with "configuration predicate %q cannot have a suppression declaration".
* Rule metadata keeps every reported predicate in `reportPredicates`: first the `.report()` predicates, then the `.reportConfig()` predicates, each in call order. `reportConfigPredicates` lists the configuration predicates. Section 13.2 gives the reason. `.report()` and `.reportConfig()` can be called in either order; each replaces only its own list.
* A rule still needs at least one reported predicate. A rule with only `.reportConfig()` is valid.

### 4.2 Option pointers

The entry is a string in JSON Pointer syntax (RFC 6901) into the rule's raw options object: the value of `options` in `[rule."<id>"]`, as decoded from `lintai.toml`. `""` is the whole options object. `"/writes/1"` is the second element of `writes`. `"/writes/1/member"` is its `member` key.

Add a function to `@lintai/sdk`:

```ts
/** Returns the JSON pointer of an option value: optionPointer("writes", 1) is "/writes/1". */
export function optionPointer(...segments: readonly (string | number)[]): string;
```

A string segment is escaped (`~` to `~0`, then `/` to `~1`). A number segment must be a non-negative safe integer; anything else throws a `TypeError`. No segments returns `""`.

At report time the engine validates the first argument of each configuration row:

* It must be a string constant. A name, number or other value fails the rule with phase `report`: "entry %s of %s is not an option pointer string".
* It must be `""` or start with `/`, and every `~` must be followed by `0` or `1`. Otherwise the rule fails with phase `report`: "entry %q of %s is not a valid option pointer".
* It does not need to name a value that exists. A value that `config.parse` supplied as a default has no text in `lintai.toml`. Section 4.3 gives the location in that case.

The pointer refers to the raw options, not to `env`. For parsers that keep the order of arrays and the names of keys (Zod objects, arrays, defaults and unions without transforms), the two paths are equal. A parser that filters, sorts or renames must carry the raw index into `env` itself. The `docs/api.md` "Config" section states this.

Rows with equal values are one row after Datalog duplicate elimination. Two rows with the same entry and different other columns are two findings.

### 4.3 Location in `lintai.toml`

The engine resolves a pointer to a range in the configuration file that the operation read. It uses the first of these that exists:

1. The value at the full pointer, inside `options`.
2. The value at the longest prefix of the pointer that exists, inside `options`. For example `/exemptGlobs/0` when `exemptGlobs` was supplied by a parser default resolves to `options` itself.
3. The key-value or table that defines `options` for the rule.
4. The table that defines the rule: the `[rule."<id>"]` header if there is one. Otherwise the first subtable header (`[rule."<id>".options]` or deeper) or dotted key that creates `rule."<id>"`.
5. Nothing. The diagnostic has no location. This happens when the rule has no table, when no `lintai.toml` exists, and for a Go caller that supplies no locations (section 5.2).

The range covers the whole value text: the full inline table, string, array or subtable header. Lines and columns are one-based. Columns count UTF-16 code units and the end column is exclusive, the same convention as `utf16Column` in `internal/tsgo/lintaiapi/snapshot.go` line 3341. The file name is the reporting name of the configuration file relative to the workspace root (`reportingName`, `publication.go` line 174), so `lintai.toml` at the root is `lintai.toml` and `--config ../shared/lintai.toml` is `../shared/lintai.toml`.

The location is presentation only. A missing or imprecise location never removes the finding, changes its severity or changes the exit status.

### 4.4 Diagnostic shape

Add the kind `rule_configuration_error`. For the configuration of section 11:

```json
{
  "rule_id": "semantic.writes-through-operations",
  "assertion_id": "unresolved",
  "diagnostic_kind": "rule_configuration_error",
  "severity": "error",
  "message": "This configured write cannot be resolved to an exported function, interface or class declaration: missing export",
  "source_location": {
    "file": "lintai.toml",
    "startLine": 8,
    "startColumn": 3,
    "endLine": 8,
    "endColumn": 68
  },
  "config_entry": {
    "pointer": "/writes/1"
  },
  "provenance": {
    "fact_revision": "sha256:...",
    "rule_version": 4,
    "producer_namespaces": ["ts"]
  }
}
```

Fields:

* `diagnostic_kind`: `rule_configuration_error`.
* `severity`: always `error`, whatever the rule's configured severity. This matches rule errors (`engine.go` lines 780-782: "so a broken rule cannot pass silently"). A rule with `severity = "warning"` and an unresolvable entry is still not enforcing that entry.
* `assertion_id`: the configuration predicate.
* `message`: the result of `message()`, unchanged.
* `source_location`: section 4.3. Absent when no location exists.
* `entity_identity`: absent. There is no producer anchor.
* `config_entry.pointer`: the entry, as reported. Present even when it is `""`.
* `phase`: absent. This is a finding, not an execution failure.
* `explanation`: with `--explain`, as for violations.

The CLI text line adds the entry at the end:

```text
lintai.toml:8:3: error [semantic.writes-through-operations/unresolved] This configured write cannot be resolved to an exported function, interface or class declaration: missing export (option /writes/1)
```

The suffix is `(options)` for the pointer `""`, and `(option <pointer>)` otherwise.

### 4.5 Exit status

| Code | Meaning |
|---|---|
| 0 | No error diagnostics. |
| 1 | At least one error-severity violation or unused suppression remains, and no configuration finding or execution failure took priority. |
| 2 | Invalid arguments, configuration, saved format or suppression policy, including `suppression_policy_mismatch`, or at least one `rule_configuration_error` and no execution failure. |
| 3 | Integrity or rule execution failure, producer failure or cancellation. Other findings may still be in the output. |

Priority is 3, then 2, then 1. A configuration finding means that the rule could not establish its policy for an entry. That is invalid configuration, which exit 2 already means. A script that reads exit 1 as "the code has violations to fix" does not get a configuration problem. The summary line for exit 2 is "lintai: %d configuration errors and %d violations". For exit 3 it stays "lintai: %d rule errors and %d violations" when there is no configuration finding, and is "lintai: %d rule errors, %d configuration errors and %d violations" when there is one. The violation count never includes configuration findings.

Exit 2 now also occurs when the run produced output. With `--json`, the diagnostics are on standard output as for exits 1 and 3.

### 4.6 Suppressions, baselines and the lock

* **Not suppressible.** A configuration finding is never a suppression candidate. It is not recorded by `--suppress-all` or `--suppress-rule`, and no saved allowance matches it. Suppressing it would hide the fact that an entry is not enforced. Fix the entry or remove it.
* **No pruning authority.** A rule with at least one configuration finding has incomplete evidence for the entries that failed. It gets no coverage for unused-suppression reports and pruning, as a failed rule does (r6 section 12.4). Saved allowances still apply to its violations.
* **Writes are blocked.** A configuration finding blocks suppression writes in the same cases as a rule error: a selected rule for `--suppress-rule`, and any rule for `--suppress-all` and `--prune-suppressions`. The existing warning "lintai did not update %s because selected rules failed" is printed.
* **Lock.** No change. Locations are not part of `Config.Rule`, so the policy digest does not change. `.reportConfig()` is in the bundled rule code, so the pack digest covers it.

### 4.7 Located rule errors

These errors keep kind `rule_execution_error`, severity `error`, their phase and exit status 3. They gain a location and, where an option caused them, `config_entry`:

| Error | Location | `config_entry.pointer` |
|---|---|---|
| `config.parse` threw a value with an issue list (below) | One error per issue, at the issue path (section 4.3) | The issue path |
| `config.parse` threw anything else, returned a Promise or returned data that is not JSON | The `options` value, or the rule table | `""` |
| `load` | The element of `[rules].entries` whose text equals the entry path, or the `entries` key | absent |
| Duplicate rule ID (`config`) | The element of `[rules].entries` of each conflicting entry | absent |
| Unknown rule table (`config`) | The `[rule."<id>"]` table | absent |

An issue list is a thrown object with a non-empty `issues` array in which every item has a string `message` and a `path` array of strings and non-negative safe integers. This is the shape of a Zod 3 and Zod 4 `ZodError`, and of any custom `parse()` that throws `{ issues: [{ path, message }, ...] }`. It is not the shape of a Standard Schema failure result, which is returned instead of thrown, can omit `path` and can use `{ key }` path segments. The engine sorts the issues by pointer and then by message, removes exact duplicates, and gives each error the message `option <pointer>: <issue message>`, or `options: <issue message>` for an empty path. If `issues` is empty or any item has another shape, the engine reports the whole failure as one error, as today.

Errors in the phases `program`, `program_parse`, `program_analysis`, `evaluation`, `premise`, `report` and `message` keep no location. Their cause is rule code or producer evidence, not an option. Program analysis can fail on `.facts()` tuples built from options, but the engine cannot tell which option produced a tuple.

### 4.8 Host display

Every `rule_configuration_error` and every `rule_execution_error` is a workspace problem, with or without a location. `RefreshFile`, `RefreshAll` and `Result.DiagnosticsFor` never put them in a document group, including the group of `lintai.toml`. The host plugins already repeat workspace problems on every linted file through `lintai/analysis`, so a host override of `lintai/<id>` cannot hide them.

`problemStrings` formats them as:

```text
lintai.toml:8:3: [semantic.writes-through-operations/unresolved] This configured write cannot be resolved ...: missing export (option /writes/1)
[lintai] lintai.toml:4:1: rule semantic.writes-through-operations could not run (phase config): option /writes/0/name: Required
```

The location prefix is absent when there is no location. For a rule error the prefix comes after `[lintai] `, so that `problemsForHost` in `packages/client/src/plugin.ts` (lines 380-384) still removes the leading `[lintai] ` before it adds its own workspace prefix. A configuration finding ends with the suffix of section 4.4. The serve protocol shape does not change, so the protocol version stays 7. `docs/go-api.md` lists the new kind for Go callers that read `FilesResult.WorkspaceProblems`.

### 4.9 `resolveExportedDecl`

The options keep their names. Three predicates gain an `Entry` column:

| Option | Value |
|---|---|
| `entries` | Your predicate with three arguments: an entry, a file and an exported name. Use `optionPointer()` for the entry when the row comes from an option. |
| `target` | Name of the predicate to define for the resolved declarations, with the entry that resolved to each. |
| `issue` | Name of the predicate to define for the reasons, with the entry that each reason applies to. |

The helper defines:

| Predicate | Arguments | Holds for |
|---|---|---|
| `<target>` | `Entry, Declaration` | A declaration of one of `kinds` that the entry resolves to. |
| `<issue>` | `Entry, Reason` | Each reason that applies to the entry. |
| `<uncertain>` | none | At least one `<issue>` row exists. |
| `<target>__binding` | `Entry, Export` | The export bindings that the entries name. |
| `<target>__bound` | `Entry, File, Name` | The entry rows that have a binding. |
| `<target>__has_target` | `Export` | The bindings that have a known target. |

The reasons do not change. Each one is now reported for the entry it applies to. "export inventory incomplete" was reported once for any entry before; it is now reported for each entry in the affected module.

The fragment, with `<space>` and one `<target>` clause for each kind:

```prolog
Decl <target>__binding(Entry, Export).
<target>__binding(E, X) :- <entries>(E, F, N), ts.module_path(M, F), ts.module_export(X, M, N, /<space>).
Decl <target>__bound(Entry, File, Name).
<target>__bound(E, F, N) :- <entries>(E, F, N), ts.module_path(M, F), ts.module_export(_, M, N, /<space>).
Decl <target>__has_target(Export).
<target>__has_target(X) :- <target>__binding(_, X), ts.export_target(X, _).
Decl <target>(Entry, Declaration).
<target>(E, D) :- <target>__binding(E, X), ts.export_target(X, D), ts.declaration(D, _, /<kind>).
Decl <issue>(Entry, Reason).
<issue>(E, "missing export") :- <entries>(E, F, N), !<target>__bound(E, F, N).
<issue>(E, "export inventory incomplete") :- <entries>(E, F, _), ts.module_path(M, F), ts.module_exports_incomplete(M, _).
<issue>(E, "export incomplete") :- <target>__binding(E, X), ts.export_incomplete(X, _).
<issue>(E, "missing export target") :- <target>__binding(E, X), !<target>__has_target(X).
<issue>(E, "missing or unsupported declaration") :- <target>__binding(E, X), ts.export_target(X, D), !<target>(E, D).
<issue>(E, "declaration incomplete") :- <target>(E, D), ts.declaration_metadata_incomplete(D, _).
Decl <uncertain>().
<uncertain>() :- <issue>(_, _).
```

`<target>__bound` keeps the file and name of the old clause (`ts.ts` line 130) and adds the entry, so "missing export" is still checked for each `<entries>` row on its own. A key on the entry alone would fail open: when two rows share an entry and only one resolves, the entry would count as bound and the other row would report nothing. Every clause that reads a `ts.` relation still reads `<entries>` or a predicate derived only from it first, so the scope rule of `docs/api.md` line 119 still holds.

The entry is any value. Two `<entries>` rows with the same entry are one entry for reporting: their issues are reported for that entry, but each row is still checked. A rule that reads hard-coded entries can use a label.

### 4.10 Helpers that do not change

* `scopedCallSites` defines `out(Site, File)`. Its rows are producer sites.
* `callDeclarationIssues` defines `issue(Site, File, Reason)`. Each row is anchored at a call site with a producer location, and the site is the subject of the problem. The scope predicate that selects the sites can come from options, but a site is not one entry of it. A rule that needs to say that a scope entry matched nothing needs a different check (section 15, question 2).

### 4.11 `lintai rules --json`

Each listed rule gains `"reportConfig": [...]`, always present, in call order. `report` lists every reported predicate, as in rule metadata (section 4.1).

## 5. Engine changes

### 5.1 `diagnostics/types.go`

```go
// KindRuleConfigurationError is a row of a configuration predicate: a problem
// in the rule's own options. Its severity is always error and it is never
// suppressed.
KindRuleConfigurationError Kind = "rule_configuration_error"

// ConfigEntry names the option that a diagnostic is about.
type ConfigEntry struct {
	Pointer string `json:"pointer"`
}
```

Add ``ConfigEntry *ConfigEntry `json:"config_entry,omitempty"` `` to `Diagnostic` after `EntityIdentity`. `cloneDiagnostics` (`engine.go` line 371) copies it. `compareDiagnostics` (line 741) compares the pointer after the anchor and before the phase.

### 5.2 Configuration locations

Add to `engine.Config`:

```go
// ConfigLocations locates rule tables, options and entries in the workspace
// configuration file. The zero value locates nothing; findings are then
// reported without a location.
ConfigLocations ConfigLocations
```

`type ConfigLocations = workspace.ConfigLocations` (section 7). `normalizeConfig` (`publication.go` line 66) keeps the value as is; it is immutable. It is not part of `Config.Rule`, the lock policy digest or any plan key. Go callers outside this module cannot build one, because `internal/workspace` is internal; their configuration findings and errors have no location but are otherwise the same.

### 5.3 Preparation

* `runtime.RuleMetadata` gains `ReportConfig []string` (section 6).
* `prepareProgram` receives `reportConfig`. It looks up the `Decl` of each name in the same way as for `report`. `rulePlan` gains `configSyms map[ast.PredicateSym]struct{}`. Configuration predicates are already in `report`, so `catalogForRule` already uses them as roots.
* `validateSuppressionPolicies` (line 496) rejects a declaration whose assertion is a configuration predicate.
* `generatedRulePlanKey` adds `reportConfig` to the record and changes the tag from `"rule-plan-v1"` to `"rule-plan-v2"`. A plan prepared for a rule that reported a predicate as a violation must not be reused when the same program reports it as configuration.

### 5.4 Report phase

In `rulePlan.evaluate` (lines 313-378), for a row of a configuration predicate:

1. Check arity at least 1, as today.
2. Validate the first argument as in section 4.2, before the typed tuple and message steps.
3. Skip the eligible-anchor check and the `by` columns.
4. Append a `violation` with `config: true` and `pointer` set, and an empty `anchor` and `location`.

Row ordering, typed tuples and explanation do not change (r6 section 10.4). Rows of all reported predicates stay in one ordered pass, so the first failure is the same in every run.

### 5.5 `runPreparedRule`

For a `violation` with `config: true` (`engine.go` lines 652-667), build the diagnostic with kind `rule_configuration_error`, severity `error`, no `EntityIdentity`, `ConfigEntry{Pointer: item.pointer}`, and the location from `options.ConfigLocations.Option(ruleID, pointer)`, with the file name made by `reportingName`. The locations value is read-only, so concurrent rule jobs can read it (r6 section 10.5.2). `ruleOutcome` gains `configFindings int`.

### 5.6 Severity, suppressions and blocking

* `runInfo` gains `configFindings map[string]struct{}`: the rules with `configFindings > 0`.
* `assembleSeverity` (line 530) does not add a rule in `configFindings` to `run.evaluated`, so `covered` returns false for it. It sets severity only on `architecture_violation`, as today.
* `collectGroups` (`suppressions.go` line 197) already selects `architecture_violation` only. No change.
* `blockingRuleErrors` (line 412) counts `rule_configuration_error` as well as `rule_execution_error`.

### 5.7 Publication

`newPublishedResult` (`publication.go` lines 115-133) adds a diagnostic to `index.unlocated` when its location is nil, or its kind is `rule_execution_error` or `rule_configuration_error`. Rename the field to `workspace` and update the comment on `FilesResult` (line 33): "workspace problems: diagnostics without a location, rule errors and configuration findings". A configuration finding does not make a result non-reusable (section 10).

### 5.8 Located rule errors

`errorDiagnostic` gains an optional location and entry. The callers in section 4.7 pass them:

* `generateRulePrograms` (`preparation.go` lines 70-72 and 82-86): load errors get `Entry(rule.path)`; configuration errors get one diagnostic per issue (section 6) with `Option(id, pointer)`.
* `classifyRuleIDs` (line 42): `Entry(rule.path)` for each conflicting entry. It takes only `catalog` today, so it gains a `ConfigLocations` parameter, and `ruleRecord.addError` (`preparation.go` line 14) gains the optional location.
* `unknownPolicyRules` (`engine.go` line 730): `RuleTable(id)`.

`errorDiagnostic` callers in `runPreparedRule`, `allowanceDiagnostics`, `unknownSuppressRules` (`suppressions.go` line 440) and the integrity paths pass no location.

## 6. Runtime changes (`runtime/runtime.go`)

* `RuleMetadata` gains `ReportConfig []string`. `decodeRuleMetadata` reads `reportConfigPredicates` with `stringList` after `reportPredicates` (line 174). It fails the load when a name in `ReportConfig` is not in `Report` ("reportConfig() predicate %q is not reported"), appears twice in `ReportConfig`, or appears more than once in `Report` ("predicate %q is passed to both report() and reportConfig()"). The last check is needed because the SDK concatenates the two lists (section 8): `.report("a").reportConfig("a")` gives `reportPredicates` `["a", "a"]` and `reportConfigPredicates` `["a"]`. `decodeRuleMetadata` does not check `Report` for duplicates today, so without this check the duplicate fails only later, in `validateSuppressionPolicies` with phase `program_analysis`. The SDK keeps both lists consistent otherwise, so the other errors come only from a hand-made bundle.
* `Configure` (line 375): when `parseConfig` fails with a `*goja.Exception`, read the thrown value inside the same `inVM` call, before `inVM` detaches the message. If it is an issue list with at least one issue (section 4.7), return:

```go
// ConfigIssuesError is a config.parse failure that lists its issues.
type ConfigIssuesError struct {
	Message string        // the thrown message, as today
	Issues  []ConfigIssue // sorted by pointer, then message; no duplicates
}

type ConfigIssue struct {
	Pointer string // JSON pointer built from the issue path
	Message string
}
```

`Error()` returns `Message`, so code that only prints the error is unchanged. `Issues` is never empty: a thrown `issues: []` gives a plain error, so `generateRulePrograms` always reports at least one diagnostic for a failed parse. Reading `issues` can run rule getters, so it stays inside `inVM`, under the interrupt of the operation context.

## 7. Configuration locator (`internal/workspace`)

Add `locations.go`:

```go
// Range is a one-based range with UTF-16 columns and an exclusive end column.
type Range struct{ StartLine, StartColumn, EndLine, EndColumn int }

// ConfigLocations is an immutable index of positions in one lintai.toml file.
type ConfigLocations struct {
	File string // path of the file that was read, under its physical directory; empty when nothing is indexed
	// unexported maps
}

func (l ConfigLocations) Entry(entry string) (Range, bool)
func (l ConfigLocations) RuleTable(id string) (Range, bool)
func (l ConfigLocations) Option(id, pointer string) (Range, bool)
```

`Option` applies the order of section 4.3. `RuleTable` applies step 4 of section 4.3, so a rule defined only by `[rule."<id>".options]` still has a range. `Entry` matches the exact text of a `[rules].entries` element and falls back to the `entries` key.

`File` is the absolute path of the file with its directory resolved by `workspace.PhysicalPath`, the same resolution as the workspace root, and its own base name. `LoadWorkspaceConfig` can receive a path through a symbolic link that `RebasePath` leaves unchanged, for example `--config ../shared/lintai.toml` from `/tmp/x` on macOS, where the workspace root is `/private/tmp/x`. Without the resolution, `reportingName` would give `../../../tmp/shared/lintai.toml` instead of `../shared/lintai.toml`. The base name is not resolved, so a `lintai.toml` that is itself a link keeps its own name.

`LoadWorkspaceConfig` builds the index from the same bytes that it decodes (line 77) and stores it in `WorkspaceConfig.Locations`. It indexes only `[rules].entries` and the `rule` tables. Supported forms: `[rule."<id>"]` headers, `[rule."<id>".options]` subtables and deeper subtables, dotted keys (`rule."<id>".options.x = ...`), inline tables, inline and multi-line arrays, and arrays of inline tables. Keys are decoded before they are matched, so `"a/b"` matches the pointer segment `a~1b`. An array of tables (`[[...]]`) inside options is not supported: `BurntSushi/toml` decodes it to `[]map[string]any`, which `canonical.detach` rejects (`internal/canonical/canonical.go` lines 30-76), so `LoadWorkspaceConfig` fails on it today. This proposal does not change that.

Positions come from the `unstable` parser of `github.com/pelletier/go-toml/v2`, which exposes byte ranges of keys and values. `BurntSushi/toml` stays the only decoder. The index converts byte offsets to UTF-16 columns. If the position parser fails on a file that `BurntSushi/toml` accepted, the index is empty and `LoadWorkspaceConfig` still succeeds: locations are presentation, and section 4.3 step 5 applies. A leading UTF-8 byte order mark is removed before positions are computed. Pin the version; the tests in section 12.3 check the behaviour that lintai relies on. Section 15, question 3 records the choice of dependency.

## 8. SDK changes (`packages/sdk`)

* `index.ts`: add `optionPointer` (section 4.2). Add `reportConfigPredicates?: readonly string[]` to `RuleSpec` and `RuleDefinition`. Keep the `.report()` predicates in a private `ordinaryReportPredicates` field. `reportPredicates` is the concatenation of the two lists, so that `.report()` called after `.reportConfig()` keeps the configuration predicates.

```ts
reportConfig(...predicates: string[]): RuleDefinition<Env> {
	return new RuleDefinition({ ...this.spec, reportConfigPredicates: predicates });
}
```

* `ts.ts`: change `resolveExportedDecl` to the fragment of section 4.9. Update the option comments: `entries` "A predicate that you declare with three arguments: entry, file and exported name"; `target` "The helper defines `target(Entry, Declaration)`"; `issue` "The helper defines `issue(Entry, Reason)`".
* `README.md`: one sentence after the fail-closed helpers paragraph: "Report a problem in the rule's own options with `.reportConfig()`; see the rule authoring reference."
* `package.json`: version per section 14.

## 9. CLI, server and documentation

* `cmd/lintai/main.go`:
  * `projectFlags.open` (line 582) and `serveSession.configure` (line 301) pass `config.Locations` as `ConfigLocations`.
  * `diagnosticsOutcome` (line 684) counts `rule_configuration_error` and returns exit 2 when there is no rule error. Exit 3 still wins.
  * Text output (line 672) appends the suffix of section 4.4 for `rule_configuration_error`.
  * `listedRule` and `engine.ListedRule` (`rules.go` line 20) gain ``ReportConfig []string `json:"reportConfig"` ``.
* `server/server.go`: `problemStrings` (line 265) formats located workspace problems with the prefix of section 4.8 instead of skipping them, puts the prefix after `[lintai] ` for rule errors, and appends the `(option <pointer>)` or `(options)` suffix of section 4.4 for `rule_configuration_error`. `findings` needs no change, because the two kinds never reach a document group.
* `packages/client`, `packages/eslint-plugin`, `packages/oxlint-plugin`: no code change. Problems are strings. Add one host test (section 12.6).
* `docs/api.md`:
  * Builder methods table: add `.reportConfig()`.
  * "The anchor": add "The first argument of a `.reportConfig()` predicate is an option pointer instead. See [Configuration findings](#configuration-findings)."
  * New section "Configuration findings" after "Config": sections 4.2 to 4.7 in user terms.
  * "Config": the pointer refers to raw options (section 4.2).
  * "Fail-closed helpers": the tables of section 4.9. Update the example (section 13.3).
  * Exit code table: section 4.5. "Linter rules": configuration findings are reported through `lintai/analysis`.
  * "Diagnostic shape": the new kind, `config_entry`, and located rule errors.
  * Bulk suppressions: "Configuration findings are never suppressed and block writes as rule errors do."
* `docs/go-api.md`: `Config.ConfigLocations`, the new kind in workspace problems, and that `DiagnosticsFor` never returns rule errors or configuration findings.
* `docs/examples.md`: a new section "52. Report a configuration entry that cannot be resolved" with the rule of section 12.5. Sections 1 to 51 exist. Section 18 (lines 860-870) describes `owner_entry` with two arguments, `owner(Declaration)`, `selection_issue(Reason)` and `owner(O)`: update it to the arities of section 13.3.

## 10. Freshness, caching and identity

* **Inputs.** A configuration finding is a function of the pack, the rule options and producer facts. The pack and the facts are observed as for violations. The options and the locations come from the same bytes of `lintai.toml`. The CLI observes those bytes (`config.go` lines 86-88), and `serve` opens a new session when they change (`main.go` lines 277-307). No new observation kind is needed.
* **Reuse.** Unlike a rule error, a configuration finding does not make the publication non-reusable. A refresh with unchanged observations returns the same finding. A source edit that adds the missing export changes producer observations and causes a new analysis.
* **Plans.** The plan key includes `reportConfig` (section 5.3). Locations are not in the key, because the engine applies them after evaluation (section 5.5). A change that moves an entry in `lintai.toml` without changing its value changes the finding's location and nothing else.
* **Identity.** A configuration finding has no analysis entity ID and no tracking key. It is not in any suppression group, so r6 section 12.1 needs no change.
* **Determinism.** Rows are ordered by typed tuple before reporting (r6 section 10.4). `compareDiagnostics` orders by location, then rule, assertion, anchor, pointer, phase and message. `TestRelationExamples` runs each family twice and requires equal output.

## 11. Example: `semantic-values`

`lintai.toml`:

```toml
[rules]
entries = ["node_modules/semantic-values/lint/writes-through-operations.ts"]

[rule."semantic.writes-through-operations".options]
operationGlobs = ["src/payments/**"]
writes = [
  { file = "src/db/client.ts", name = "insert" },
  { file = "src/db/client.ts", type = "Wrties", member = "insert" },
]
```

`src/db/client.ts` exports `insert` and an interface `Writes` with a method `insert`. The second entry has a typo in its type name.

`lint/writes-through-operations.ts` after migration:

```ts
import { z } from 'zod';
import { dl, optionPointer, rule } from '@lintai/sdk';
import { resolveExportedDecl } from '@lintai/sdk/ts';
import { globRows, globs } from './globs.ts';

export const config = z.object({
  writes: z.array(z.union([
    z.object({ file: z.string().min(1), name: z.string().min(1) }).strict(),
    z.object({ file: z.string().min(1), type: z.string().min(1), member: z.string().min(1) }).strict(),
  ])).min(1),
  operationGlobs: globs,
});

type Write = z.infer<typeof config>['writes'][number];
const entries = (writes: readonly Write[]) => writes.map((write, index) => ({ entry: optionPointer('writes', index), write }));

export default rule<z.infer<typeof config>>('semantic.writes-through-operations')
  .version(4)
  .facts(({ env }) => ({
    write_decl: entries(env.writes).flatMap(({ entry, write }) => 'name' in write ? [[entry, write.file, write.name]] : []),
    write_owner_decl: entries(env.writes).flatMap(({ entry, write }) => 'member' in write ? [[entry, write.file, write.type]] : []),
    write_member: entries(env.writes).flatMap(({ entry, write }) => 'member' in write ? [[entry, write.member]] : []),
    operation_glob: globRows(env.operationGlobs),
  }))
  .program(dl`
    Decl write_decl(Entry, File, Name) descr [extensional()].
    Decl write_owner_decl(Entry, File, Type) descr [extensional()].
    Decl write_member(Entry, Member) descr [extensional()].
    Decl operation_glob(Pattern) descr [extensional()].
    Decl allowed(File).
    allowed(File) :- ts.site(_, File), operation_glob(Pattern), lintai.glob(File, Pattern).
    ${resolveExportedDecl({
      entries: 'write_decl',
      space: dl.name('value'),
      kinds: [dl.name('function')],
      target: 'write_function',
      issue: 'write_issue',
      uncertain: 'write_uncertain',
    })}
    ${resolveExportedDecl({
      entries: 'write_owner_decl',
      space: dl.name('type'),
      kinds: [dl.name('interface'), dl.name('class')],
      target: 'write_owner',
      issue: 'write_owner_issue',
      uncertain: 'write_owner_uncertain',
    })}
    Decl write_target(Declaration).
    write_target(D) :- write_function(_, D).
    write_target(M) :- write_owner(E, Owner), write_member(E, Name), ts.declaration_member(M, Owner, Name).
    Decl violation(Site, File).
    violation(Site, File) :-
      ts.call_declaration(Site, Target), write_target(Target), ts.site(Site, File), !allowed(File).
    Decl unresolved(Entry, Reason).
    unresolved(E, Reason) :- write_issue(E, Reason).
    unresolved(E, Reason) :- write_owner_issue(E, Reason).
  `)
  .report('violation')
  .reportConfig('unresolved')
  .message((row, ctx) => ctx.assertion_id === 'unresolved'
    ? `This configured write cannot be resolved to an exported function, interface or class declaration: ${row.Reason}`
    : `${row.File} calls a configured write outside the operation modules`);
```

Behaviour:

* The first entry resolves. Calls to `insert` outside `src/payments/**` are `violation` rows with source locations, as today.
* The second entry names the type `Wrties`, which `src/db/client.ts` does not export. The rule reports one `rule_configuration_error` with the reason `missing export` at `lintai.toml:8:3` with pointer `/writes/1` (section 4.4). The violations of the first entry are still reported. The run exits 2.
* Before this change, the same configuration failed the whole rule with phase `report`, reported no violations, and exited 3.
* The member join is now per entry. The old clause joined `write_member(Type, Name)` by type name, so two entries for types with the same name in different files shared their members.
* The rule does not check that a configured member exists. `ts.declaration_member` has rows only for members that an observed call site resolves to (`internal/tsgo/lintaiapi/call_provenance.go` lines 202-220, `backend/typescript/facts.go` lines 201-203). A "missing member" clause over it would report a correct member that no file calls, for example `member = "insert"` before any code calls `Writes.insert()`. An entry with a wrong member name matches no call, so it forbids nothing and is not reported. Section 15, question 6 records the producer relation that a member check needs.
* Renaming the export `insert` in `src/db/client.ts` reports `missing export` at `lintai.toml:7:3` with pointer `/writes/0`.
* `docs/LINT.md` changes "the run fails" to "lintai reports the entry in `lintai.toml` as a configuration error and the run fails with exit code 2". It removes the promise of line 47 for a missing member until question 6 of section 15 is resolved.

## 12. Tests

### 12.1 SDK (`packages/sdk/src`)

* `ts.test.ts`: update "resolveExportedDecl generates the program of the specification" to the fragment of section 4.9. The test compares the exact text, so it protects the arity and the reason clauses. "resolveExportedDecl writes every option into the program" and "resolveExportedDecl writes one clause for each distinct kind, in order" also assert lines with the old arities; update their expected lines.
* `index.test.ts`:
  * `optionPointer("a/b", "c~d", 0)` is `"/a~1b/c~0d/0"`, and `optionPointer()` is `""`. `-1`, `1.5`, `NaN` and `2 ** 53` throw a `TypeError`.
  * `.reportConfig("c").report("v")` and `.report("v").reportConfig("c")` both give `reportPredicates` `["v", "c"]` and `reportConfigPredicates` `["c"]`. This protects the old-engine behaviour of section 13.2.

### 12.2 Runtime (`runtime/runtime_test.go`)

* Extend `TestPureConfiguration` with three parsers: one that throws `{ message: "x", issues: [{ path: ["writes", 1, "member"], message: "Required" }, { path: [], message: "Bad" }] }`, which gives a `*ConfigIssuesError` with pointers `""` and `/writes/1/member` in that order; one whose issue path contains a negative number, and one that throws `{ message: "bad", issues: [] }`, which each give a plain error; and one whose `issues` getter calls `Date.now()`, which gives the pure-runtime error and no panic.
* Extend `TestInspectPureBundle`: a bundle with `reportConfigPredicates: ["c"]` and `reportPredicates: ["v"]` fails to load with "is not reported", and a bundle with `reportPredicates: ["a", "a"]` and `reportConfigPredicates: ["a"]` fails to load with "is passed to both report() and reportConfig()".

### 12.3 Locator (`internal/workspace/config_test.go`)

Add `TestConfigLocations`, one table-driven case per form of section 7. Each case asserts the range of `Option`, `RuleTable` and `Entry`:

1. `[rule."a"]` with `options = { writes = [{ file = "x", name = "y" }] }` on one line: `/writes/0` and `/writes/0/name`.
2. `[rule."a".options]` with a multi-line `writes` array: each element on its own line.
3. Dotted keys at top level: `rule."a".options.globs = ["x"]`.
4. A key `"a/b"` and a key `"c~d"`: pointers `/a~1b` and `/c~0d`.
5. A line with non-ASCII text before the value (`"é😀" = 1, x = 2`): UTF-16 columns.
6. A pointer to a missing key, a missing index and a pointer under a string value: the longest existing prefix.
7. A rule with a table and no `options`: the table. A rule defined only by `[rule."a".options]`: `RuleTable` gives that header. A rule with no table: no range.
8. `[rules].entries` with two elements: each element; an unknown entry: the `entries` key.
9. A file reached through a symbolic link to its parent directory: `File` is under the physical directory and keeps its base name.
10. A file that the decoder accepts and the position parser rejects (if one exists for the pinned versions): `LoadWorkspaceConfig` succeeds and every lookup returns no range.

### 12.4 Engine (`engine`)

* `TestRuleErrorPhases` (`engine_test.go` line 23): keep `anchor-without-location`, so an ordinary `.report()` predicate with a string anchor still fails. Add `config-entry-not-string` (first argument a name constant) and `config-entry-not-pointer` (`"writes/0"`), both phase `report`.
* New `TestRuleConfigurationFindings` in `engine_test.go`. One rule with `.report("violation")` and `.reportConfig("problem")`, run with `ConfigLocations` from a test `lintai.toml`:
  * a `problem` row for `/items/1` gives kind `rule_configuration_error`, severity `error`, the range of the second element, pointer `/items/1`, no `EntityIdentity`, and an explanation with `Explain`;
  * the `violation` rows of the same rule are still reported;
  * with `severity = "warning"`, the violations are warnings and the configuration finding is still an error;
  * with a zero `ConfigLocations`, the finding has no location and is still reported;
  * `FilesResult.WorkspaceProblems` contains the finding, and no `FileGroup` does.
* `TestSuppressionPolicyValidation` (`suppression_contract_test.go` line 501): `.suppression("problem")` on a configuration predicate fails with `program_analysis`.
* `TestSuppressionPolicyValidationOnPlanReuse` (line 534): a rule whose generated program is unchanged and whose predicate moves from `.report()` to `.reportConfig()` does not reuse the old plan.
* New `TestConfigurationFindingsAndSuppressions` in `suppression_contract_test.go`:
  * `UpdateSuppressions{All: true}` with a configuration finding writes nothing and returns the warning;
  * an allowance for a violation of that rule still suppresses it;
  * an allowance with a count above the current violations is not reported as unused, and `Prune` does not lower it.
* Located rule errors: a new engine test with `ConfigLocations` from a test `lintai.toml` that has a broken entry, two entries with the same rule ID, an unknown rule table defined only by `[rule."<id>".options]`, and a `config.parse` Zod case with two issues. It asserts the ranges of section 4.7 and two `config` errors at the issue entries. No existing test checks these errors with a `lintai.toml`: `TestRulesCommand` writes none, and `TestMixedRuleOutcomes` runs without one.
* `TestMixedRuleOutcomes` (`staged_preparation_test.go` line 18): its `fixture.config` rule throws `'invalid options'`, so its error gains `"config_entry": { "pointer": "" }` (section 4.7). Update `engine/testdata/mixed-rule-diagnostics.json` for that one diagnostic. The other diagnostics of the golden do not change.
* `TestDeclaredWriterCapabilityPolicy` (`engine_test.go` line 175): the case "second owner entry does not exist" replaces an `owner_entry` text that must occur once in each rule file (lines 244-252). After section 13.3 the two files have different texts, so the test chooses the text by rule file. In `writer-policy.ts` it adds the row `["PublicWriter", "contracts.ts", "MissingWriter"]`, with the same label as the first row, so the case proves that each row is checked on its own even when rows share an entry (section 4.9). `writer-policy-manual.ts` keeps its two-column replacement.

### 12.5 Relation example family

Add `testdata/fixtures/relation-examples/config-findings/`:

* `rules/writes-through-operations.ts`: the rule of section 11 with the ID `arch.writes-through-operations` and two changes:
  * It does not import `./globs.ts`. `operationGlobs` is `z.array(z.string().min(1))` and the facts use `env.operationGlobs.map((glob) => [glob])`. `testpack.Build` builds every `rules/*.ts` file as a rule entry, so a helper file cannot be in `rules/`, and the block in `docs/examples.md` must stand alone.
  * It binds the program to a constant and calls `.program(policy)`, as the `docs/api.md` example does. `TestDocumentedProgramsDeclareTheirRelations` (`engine/docs_test.go`) reads only `.program(dl...)` blocks, and its pattern for an interpolation stops at the first `}`, so it cannot read a `resolveExportedDecl({ ... })` call inside such a block.
* `workspace/lintai.toml`: `[rule."arch.writes-through-operations".options]` with a resolvable function entry, a member entry whose `type` names an exported type alias (`missing or unsupported declaration`), a function entry whose export does not exist (`missing export`), and `operationGlobs = ["src/payments/**"]`. No `[rules]` table, so `testpack.Build` supplies the pack.
* `workspace/src/db/client.ts`, `workspace/src/payments/pay.ts` (an allowed call) and `workspace/src/app/violation.ts` (a forbidden call).

In `TestRelationExamples` (`cmd/lintai/main_test.go` line 82), accept `rule_configuration_error` items in addition to violations and keep failing on `rule_execution_error`. `runJSON` (line 306) requires exit 1 today; give each family an expected exit code, `exitUsage` for `config-findings` and `exitViolations` for the others. The family expects one violation in `src/app/violation.ts` and two configuration findings at their lines in `lintai.toml`. Add the rule source to `docs/examples.md` as one exact block.

### 12.6 CLI, server and hosts

* `TestExitCodes` (`cmd/lintai/main_test.go` line 318): a workspace with one configuration finding and one violation exits 2. With an added rule error it exits 3.
* Text output: one line with the `(option /writes/1)` suffix, and `(options)` for `""`.
* `server/server_test.go` `TestServeReportsRulesAndKindsOfARealAnalysis` (line 133): a configuration finding appears in `problems` of `diagnostics/document` for an unrelated file, with its location prefix, and in no `findings`.
* `packages/client/src/host-rules.test.ts`: a problem string with a location prefix is reported through `lintai/analysis` on a linted file while `lintai/<id>` is off.
* `TestRulesCommand` (`cmd/lintai/main_test.go` line 632): add `reportConfig` to the check that metadata arrays are JSON arrays, and assert the call order for one rule that calls `.reportConfig()`.

### 12.7 Gates

* `go vet $(go list ./... | grep -v /internal/tsgo/internal/)`, `go test -count=1 ./...` and `go test -race -count=1 ./observe/... ./engine/... ./backend/... ./server/... ./cmd/...` pass.
* `pnpm build`, all JS package tests, `pnpm smoke:npm`, `pnpm smoke:oxlint` and `testdata/consumer-module` pass.
* `go test ./cmd/lintai -run TestGoldenParity` shows no diff. The golden fixtures have no configuration predicates and no located rule errors. `engine/testdata/mixed-rule-diagnostics.json` changes only as section 12.4 states.
* `pnpm bench:g3`: finding and order hashes are equal to `7776dc9`.

## 13. Migration and compatibility

### 13.1 `resolveExportedDecl` callers

The change breaks every caller, and every break is loud:

* A rule that declares `entries` with two arguments fails program analysis. With mangle-go v0.7.0, `prepareProgram` reports: `predicate entries called with 3 arguments, but available arities are: [2]` (phase `program_analysis`; checked against this baseline while writing this spec).
* A rule that reads `issue(Reason)` or `target(D)` with one argument fails the same way, because the helper now declares two.

To migrate: add an entry column to the `entries` facts (`optionPointer(...)` for rows from options, any label otherwise), read `target(_, D)` and `issue(E, Reason)`, and report configuration problems with `.reportConfig()`.

### 13.2 Old engine with a new SDK

A pack is built and run by the installed CLI, but the SDK comes from the workspace. A user can upgrade `@lintai/sdk` and keep `@lintai/cli` 0.11.2. The 0.11.2 runtime ignores unknown metadata (`runtime.go` lines 116-190). If `.reportConfig()` wrote only `reportConfigPredicates`, the old engine would never read the configuration predicate, and the rule would pass when an entry is broken. That is the failure this feature exists to prevent.

So `reportPredicates` contains the configuration predicates too (section 4.1). The 0.11.2 engine reports them as ordinary predicates. With no rows, nothing changes. With rows, it fails the rule with phase `report` and the existing anchor message, exactly as the `semantic-values` rule does today. The check still fails.

The new SDK's `resolveExportedDecl` on the old engine works: it only emits Datalog text.

### 13.3 Old SDK with a new engine

* A rule built with an old SDK has no `reportConfigPredicates`. It runs unchanged.
* An old SDK has no `.reportConfig()` or `optionPointer`. A rule that calls them fails at build (missing export) or load (`reportConfig is not a function`), with exit 3.
* `testdata/call-provenance/writer-policy.ts` and the `docs/api.md` example change only their arities: `owner_entry(Entry, File, Name)` with the label `"PublicWriter"`, `owner(_, O)`, and `indeterminate(M, F, Reason) :- policy_scope(F), ts.module_path(M, F), selection_issue(_, Reason)`. They read hard-coded data, so the module anchor stays. The example text says why and points to configuration findings for rules that read entries from options. `docs/examples.md` section 18 changes in the same way (section 9). `writer-policy-manual.ts` does not change, so the equivalence test keeps working after the test change of section 12.4.

### 13.4 Output consumers

* JSON consumers that switch on `diagnostic_kind` see a new value. The serve protocol already requires clients to pass unknown kinds through (`docs/go-api.md`, serve protocol).
* Consumers that treat exit 2 as "no output" must read the output when it exits 2.
* `rule_execution_error` diagnostics of section 4.7 now have `source_location`. A consumer that used "no location" to detect a rule error must use `diagnostic_kind`.

## 14. Versioning and release

* Release all ten publishable packages together, because `scripts/publish-npm.mjs` requires one version for all of them: `@lintai/sdk`, `@lintai/authoring-rules`, `@lintai/client`, `@lintai/eslint-plugin`, `@lintai/oxlint-plugin`, the four platform packages and `@lintai/cli`. `docs/LINT.md` of `semantic-values` then requires the new version.
* No producer contract change and no rule ABI change (`internal/rulepack/build.go` line 23). The metadata field is additive and section 13.2 covers old engines.
* Locked repositories must rebuild and re-approve only if their rules change (`lintai build-rules`, `lintai lock`). A lintai upgrade alone does not change `lintai.toml` or the policy digest.
* Release notes: `.reportConfig()`, `optionPointer()`, the new kind and exit status, the `resolveExportedDecl` migration, located configuration errors, and the per-entry member fix in the `semantic-values` example.
* Outside this repository: `semantic-values` migrates `lint/writes-through-operations.ts` (section 11), bumps its version, and updates `docs/LINT.md`.

## 15. Open questions

1. **Exit status of `config.parse` failures.** They stay `rule_execution_error` with exit 3 (section 4.7). A failed parse is also invalid configuration, so exit 2 would be consistent with section 4.5. This proposal keeps 3 because the rule did not run at all, and a change would alter the meaning of an existing exit code.
2. **Globs that match nothing.** `definitionGlobs = ["src/domian/**"]` matches no file, so `semantic.definitions` forbids nothing and passes silently. A helper such as `unmatchedGlobs({ entries, issue })` could report `issue(Entry, "no matching module")` with this feature. It is left out to keep this change to the three reported problems.
3. **Position parser dependency.** Section 7 adds `pelletier/go-toml/v2` for positions only. The alternative is a small lexer in `internal/workspace` that finds keys and array elements. It avoids a dependency, but it must handle every TOML string form and comment correctly. The dependency is the smaller risk.
4. **A "missing module" reason.** `resolveExportedDecl` reports "missing export" when the file of an entry is not a module. A separate reason would tell a wrong `file` from a wrong `name`. It changes the reason set, so it is a separate decision.
5. **Configuration findings in rules with severity `warning`.** Section 4.4 makes them errors. If a team wants a warning-level rule to stay non-blocking with a broken entry, the alternative is to follow the rule severity. This proposal does not, because the finding means the rule is not enforcing that entry at all.
6. **A relation for declared members.** `ts.declaration_member` lists only members at observed call sites, so a rule cannot tell a member that does not exist from one that no file calls (section 11). A producer relation that lists the named members of an exported interface or class would let `semantic.writes-through-operations` report a wrong `member` as a configuration finding. It changes the producer contract, so it is a separate proposal.

## 16. Done when

* All tests and gates in section 12 pass on macOS arm64 and Linux.
* The `config-findings` family reports its planted violation and its two configuration findings at their `lintai.toml` lines, with exit 2.
* In a `semantic-values` workspace with the migrated rule of section 11, a `writes` entry whose export does not exist reports a `rule_configuration_error` at that entry, and the violations of the other entries are still reported.
* `docs/api.md`, `docs/go-api.md`, `docs/examples.md` and the SDK README describe `.reportConfig()`, `optionPointer()`, the diagnostic shape, the exit status and the helper migration.

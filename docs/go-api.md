# Go API

The `engine` package provides a retained analysis session. Construct producer instances with their own settings, open a session with its configuration, and close it when finished. The configuration is bound once; every operation uses it:

```go
import (
    "context"

    "github.com/bigbizze/lintai/backend/typescript"
    "github.com/bigbizze/lintai/engine"
)

func check(ctx context.Context, workspaceRoot string) error {
    producer := typescript.New(typescript.Options{Files: typescript.FileScopeTsconfig})
    session, err := engine.Open(engine.Config{
        WorkspaceRoot: workspaceRoot,
        RuleWorkers:   2,
    }, producer)
    if err != nil {
        _ = producer.Close()
        return err
    }
    defer session.Close()

    result, err := session.Check(ctx)
    if err != nil {
        return err
    }
    _ = result.DiagnosticsFor("src/example.ts")
    return nil
}
```

Opening validates and binds each producer description once. The caller owns all supplied producers until construction succeeds. A successful session closes each bound producer once.

`Open` resolves `WorkspaceRoot` once to its physical directory, in its on-disk letter case on macOS. It returns the resolution error when the root does not exist or does not resolve to a directory. Every operation of the session (`Check`, `UpdateSuppressions`, `RefreshFile`, `RefreshAll`, `ApproveRules` and `Facts`) reads the rule pack, rules lock and suppressions file through that directory, writes the suppressions file and rules lock there, and passes it to producers as `CollectionRequest.WorkspaceRoot`. A relative `RulesLock` or `SuppressionsLocation` is based at it, and an absolute one under the given `WorkspaceRoot` is moved onto it. A session does not follow a moved link: an operation that started on a directory finishes on it, and a caller opens a new session to use another directory. Resolve the workspace path before reading workspace configuration, and read it through the same directory, as the CLI does. Producer observations decide whether a published result is still fresh; they do not select the workspace.

`RefreshFile(ctx, file)` returns one document and `RefreshAll(ctx)` returns every analyzed or diagnostic-bearing document in name order. Both return a `FilesResult` with `FileGroup` values (`File`, `SourceDigest` and `Diagnostics`), workspace problems, the fact revision, `PhysicalRoot`, the session's directory, and `Rules`. `Rules` lists a `RuleStatus` (`ID` and `Severity`, which is `error`, `warning` or `off`) for every pack entry that has a valid ID that no other entry uses, sorted by ID. It includes a rule with no findings, a rule set to `off` and a rule whose evaluation failed. It is empty when the session did not analyze the pack, for example when a rules lock rejects it. A reused result returns the same list. A group is named relative to the physical root inside it and by its clean absolute path outside it. Native diagnostic locations, `Result.AnalyzedFiles` and saved allowances use a clean workspace-relative name even for external documents, with a clean absolute path when a relative one cannot be expressed. Names use forward slashes. For `/work/A`, an external `/work/shared/rules.sql` is grouped under that absolute path and reported as `../shared/rules.sql`. `RefreshFile` and `Result.DiagnosticsFor` accept the group name or the document's absolute physical path. Because the root and the TypeScript documents use the on-disk spelling, a workspace path typed in another letter case on a case-insensitive volume names the same documents. `DiagnosticsFor` reads the index its result already holds. Rule execution errors (`rule_execution_error`) and configuration findings (`rule_configuration_error`) are always workspace problems, with or without a location: `DiagnosticsFor`, `RefreshFile` and `RefreshAll` never put them in a document group, including the group of `lintai.toml`. `Config.ConfigLocations` gives these diagnostics a location in `lintai.toml`. The CLI fills it from the `lintai.toml` that it reads through the session's directory. A Go caller outside this module cannot build one, because the type comes from an internal package, so its rule errors and configuration findings have no location; they are otherwise the same. A configuration finding always carries its option pointer in `ConfigEntry`. An empty digest means source identity is unavailable. A producer can supply `GenerationMetadata.SourceDigests` keyed by filename, using lowercase hexadecimal SHA-256 of the UTF-8 encoding of the analyzed logical text with one leading BOM removed. File projections use that captured identity even after a disk edit.

`Check` reads the published pack and validates producer inputs in Full mode. Each actual analysis initializes a fresh VM per inspected rule. Eligible rules parse configuration, generate their program and facts, and render messages in that VM. The session can retain a complete immutable compiled plan for a matching key, the current fact index and one completed publication.

The refresh methods are read-only. Each call validates once, and all its projections come from the same completed result. Returned results are detached from the retained publication. An empty list still validates and can return workspace problems. A later call validates again. Both validate the published result's observations in Quick mode and, when all eligible inputs remain unchanged, return the requested groups and unlocated workspace problems without starting rule or producer work. Otherwise they perform analysis with Quick reuse checks. Results with rule execution errors are displayed but retried on the next refresh. A failed or canceled request makes `Current` unavailable; `Current` and `Result.DiagnosticsFor` read completed data without refreshing it. `Close` is idempotent, cancels and joins active work, and prevents further requests.

A publication records the inputs used during analysis. Concurrent edits can yield different versions of different inputs within a single publication. The next validating request checks the captured observations. Edit application sources directly.

The `engine` package reads the published pack and never rebuilds it. In unlocked mode, the `lintai` command rebuilds `.lintai/rules.json` before it uses a session; see [Automatic rebuild](api.md#automatic-rebuild). A program that calls `engine.Open` does not get this. After a rule or its static data changes, run `lintai build-rules` to publish the change before the next check.

`RuleWorkers` bounds independent rule evaluations: zero uses `GOMAXPROCS`, one runs sequentially, and a larger value permits that many active jobs. Negative values fail. Changing only this setting does not invalidate reusable work.

A producer implements `backend.Producer`: `Describe` supplies its stable namespace, schema, implementation identity and immutable effective configuration. `Prepare` receives the workspace directory, the exact requested base predicates and an observation mode, then returns a frozen generation. `Metadata` provides a nonempty producer-owned revision, JSON-shaped scope, analyzed files and captured `observe.Set`. `Emit` resolves relation handles on a `facts.Builder`, adds rows using producer-local entity keys, and supplies reporting anchors. Resolving a requested relation records successful production even when it has no rows. The builder validates and qualifies keys, rows and support before publishing store-ready facts. `Close` releases producer resources. See `testdata/consumer-module` for an external implementation.

The engine keeps four things apart. The revision with the requested relations decides reuse; a non-file producer, such as the inventory in `testdata/consumer-module`, needs no paths, digests or observations. The document is the file a reported name came from: a file-backed producer that reached a file through a symlink records the canonical absolute path of the file it read in `GenerationMetadata.Documents`, keyed by the name it reports, and the engine replaces the declared name with the document's name in analyzed files, digests and finding locations. The engine resolves these names lexically against the bound workspace, without another filesystem lookup. Equivalent relative and absolute names identify the same document even without a declaration. Declarations are scoped to one producer; equal declarations coalesce, while conflicting destinations for the same normalized name fail the generation. Two producers that report one document share one group and keep their own ranges, and two producers that claim different text for one document fail the operation. A source digest verifies only the ranges of the producer that captured it. Analyzed files are each producer's coverage for suppression pruning; a dependency location that is not an analyzed file is not coverage, and another producer's coverage cannot prune an owner's allowance. Reporting normalization does not rewrite rule facts or tracking data.

`Prepare` may reuse a generation when its captured inputs and exact demand are unchanged. A generation must emit its own frozen snapshot even after a later preparation. For a fixed description, request, revision and scope, its rows, reporting support, analyzed files and documents must be identical. Revisions may be opaque non-file tokens. `ReusableFromObservations` is false by default: set it only when observations cover every mutable input; an explicitly reusable empty set promises immutable inputs. The engine captures metadata once and composes the validated producer catalog, exact requested relations, revision and scope into the fact identity; an unchanged composed identity skips emission. An observation digest alone does not establish that these other inputs match.

The TypeScript producer accepts `typescript.Options`, including `Files`, `Excludes`, and `SourceLinks`, at construction. Its input revision is the workspace-normalized digest of the combined compiler and source-selection observations, including compiler configuration, content, resolution probes and directory membership. Effective settings belong to the producer descriptor, while selected candidates, exact and primary files, dependencies, contexts and mode belong to the generation scope; both participate separately in the composed fact identity. The producer validates its observations on a fresh check, including dependencies that are not primary files. `Result.AnalyzedFiles` is coverage. A caller that resolves producer configuration must replace affected producer instances when effective settings change. The CLI server owns configuration observations and does this before file requests and forced checks.

The public `observe` package represents captured content, filesystem operation results, directory listings, link targets, resolved paths and environment values. `observe.New` validates and detaches records; `Records` returns copies, `Union` retains conflicting expectations, and `Digest` creates an I/O-free, workspace-relative identity. `Changed(ctx, observe.Full)` reads and hashes every content record it accepts. `Quick` can reuse a certified size and modification-time hint outside a two-second racy window; a same-size edit with a deliberately restored modification time can therefore be missed until a Full check. The pack observation records the digest of the exact bytes read by the operation. A successful live hash comparison can renew a private hint without changing the observation identity.

`Session.Facts` prepares and emits selected base relations without running rules; the `facts` command uses this path. The separate module in `testdata/consumer-module` demonstrates importing the TypeScript producer and session from another Go module.

## Suppressions and rule integrity

`Check` applies the workspace suppressions file to complete raw outcomes. `Config.SuppressionsLocation` selects the file. `UpdateSuppressions` records (`All`, `Rules`) or prunes (`Prune`) allowances once. `Result.Diagnostics` contains presented findings and `Suppressed` contains suppressed findings. `UnusedSuppressions`, `SuppressionsPath`, and `SuppressionsWritten` describe the policy result. Reading a result never replays writes.

Allowance and approved entry names are interpreted relative to the session workspace even when the files holding them are elsewhere. Equivalent relative and absolute names share a limit; duplicate entries for the same document, rule and assertion are invalid. Explicit recording, pruning and approval write the deterministic reporting name, while checks and refreshes are read-only.

Set `Config.RulesLock` to enforce the approved pack bytes, effective policy and suppression ceiling before any rule is initialized. Go callers approve deliberately with `session.ApproveRules(ctx, target)`. It binds the destination once, refuses a target that names the rule pack or the suppressions file, including through a linked directory before the target exists, refuses to overwrite a file that is not a rules lock, writes the lock in one guarded replacement that fails when the target or the suppressions file changed, and returns the pack and policy digests after the write. The native build, approval, inspection and analysis paths run without Node. See the [trust model](trust.md).

`engine.ListRules` inspects the published pack without enforcing a lock. For a lock-verified listing, use `lintai rules --rules-lock <path>`; it compares the selected lock digest with the exact pack bytes before inspection. Analysis enforces the full lock.

## Serve protocol

`lintai serve` processes Content-Length framed JSON-RPC requests sequentially. Initialize with `{"protocolVersion":7,"workspaceRoot":"/project"}`. Both peers require version 7; an older version is rejected before analysis. A successful initialize resolves and binds an existing physical directory without analyzing it. A second initialize on the same connection is rejected, and a failed first initialize leaves the connection unbound. Each analysis request validates the saved configuration and publication in the bound directory. Malformed configuration is a recoverable analysis error; repair it and request again on the same connection. To select a different workspace, close the connection and initialize a new one.

A client that already resolved an alias may send the selected physical path as `workspaceRoot` and the original absolute spelling as optional `workspaceAlias`. The alias only rebases absolute settings under that spelling; it never selects the workspace. A reconnect sends the same bound root and alias.

Call `diagnostics/document` with `{"file":"/physical/project/src/example.ts"}` for one document, or `diagnostics/workspace` with `{}` for every document. A file is the document's absolute physical path or its name under the physical root. The results have these shapes:

```ts
type Finding = {
  ruleId: string; assertionId: string; severity: "error" | "warning";
  kind: "architecture_violation" | "rule_execution_error" | "unused_suppression";
  message: string; range?: [number, number, number, number];
};
type DocumentResult = {
  problems: string[]; sourceDigest: string; findings: Finding[];
};
type RuleStatus = { id: string; severity: "error" | "warning" | "off" };
type WorkspaceResult = {
  problems: string[]; physicalRoot: string; rules: RuleStatus[];
  files: Array<{ file: string; sourceDigest: string; findings: Finding[] }>;
};
```

A range is start line, start column, end line, end column, one-based in UTF-16 units. `kind` is the diagnostic kind that `lintai check --json` prints as `diagnostic_kind`. It is required. A client rejects a finding without a string `kind` and passes values that it does not know through, so that a plugin can report them through `lintai/analysis`. The kind tells a violation of a rule from a rule execution error and from an unused suppression, which carries the ID of the suppressed rule and a location. `rules` lists every rule of the analyzed pack that has a valid, unique ID, sorted by ID, with the severity from `lintai.toml`. It includes a rule with no findings, a rule set to `off` and a rule whose evaluation failed. An entry that failed before its ID was known is not listed, and its error is a workspace problem. The array is required and can be empty. `DocumentResult` has no `rules`. The workspace result's `physicalRoot` is the session's directory; a grouped file is relative to it inside it and absolute outside it. An empty digest means source identity is unavailable. The digest is lowercase hex SHA-256 over the analyzed logical text encoded in UTF-8 after removing one leading BOM. Native and Go diagnostics keep fact revisions, producers, anchors and explanations; the host payload omits them. Rule execution errors and configuration findings are always in `problems`, never in `findings`. A located one starts with `file:line:column: `, after the `[lintai] ` of a rule error, and a configuration finding ends with ` (options)` or ` (option <pointer>)`.

A custom `server.Analyzer` implements `RefreshFile`, `RefreshAll` and `Close`, returning an `engine.FilesResult`; `RefreshFile` returns the document as its first group. Its `server.AnalyzerFactory` binds the workspace and returns the analyzer or an error at initialization. A recoverable analysis failure returns JSON-RPC error `-32010`. `shutdown` responds with `{}` and closes the session.

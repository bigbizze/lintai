# Rule fixture tests

**Status:** implementation proposal. **Baseline:** `89315b3`. No change to `check`, the SDK, the lock format, or the TypeScript vocabulary.

## Problem and acceptance criterion

A capability rule scoped to a list of files can pass after a new file is added outside that list. `expectNonEmpty` proves that a premise matched something, not that the rule covered the new file. A test that checks only the rule ID or process exit code has another failure mode: an ill-typed call can produce `indeterminate` instead of the intended `forbidden` finding. Both can have error severity.

Give rule authors one command that tests the real rule on a clean example and on a planted violation. Require the expected rule, assertion and file, and fail on extra findings. Do not install a plant in the author's source tree, publish a pack, or read or update approvals. This tests rule behavior on declared examples. It is neither a workspace audit nor a replacement for a locked CI check.

## Author interface

`lintai test-rules --suite <suite.json> [--workspace-root <root>]`. The suite argument is required and relative to the invocation directory unless absolute. The workspace defaults to the invocation directory. One invocation tests one rule entry from that workspace; use separate suites for separate rules. No implicit discovery, snapshot updates, lock flags, or forwarded `check` flags.

Example suite (the assertion names are defined by the consumer's rule):

```json
{
  "entry": "lintai-rules/github-write-capability.ts",
  "rule_id": "arch.github-write-capability",
  "base": "base",
  "cases": [
    {"name": "read-only", "analyze": ["src/shell/reader.ts"], "expect": []},
    {"name": "new-shell-file", "overlay": "plants/write", "analyze": ["src/shell/new-adapter.ts"], "expect": [
      {"assertion_id": "forbidden", "file": "src/shell/new-adapter.ts"}
    ]}
  ]
}
```

`base` and `overlay` name directories relative to the suite file. Each contains only directories and regular files named `<destination-name>.fixture`. Copy each file's bytes unchanged, stripping exactly one trailing `.fixture` from its name. For example, `plants/write/src/shell/new-adapter.ts.fixture` becomes `src/shell/new-adapter.ts`. This makes the logical path match the production glob without putting a live TypeScript plant in the repository. Include the base sources, `tsconfig.json.fixture`, and any local declaration or package stubs needed to resolve the call. There is no implicit copy of application files, dependency installation or link to the project's `node_modules`.

Each case starts with the same base. The overlay may add or replace individual files; it cannot delete them or replace a directory with a file. Require a nonempty case list, unique nonempty case names and an explicit `expect` array (empty means no findings). Require at least one positive expectation per suite so a disabled or ineffective rule cannot pass a clean-only suite. Reject unknown fields, missing required values and invalid paths before analysis. Expectations use canonical slash-separated paths relative to the case root, never host paths. Repeating an expectation means that many findings are required.

`analyze` is a required, nonempty list of distinct primary file paths for the case. It is an assertion against `Result.AnalyzedFiles`, **not** an instruction to include these paths in analysis. A missing path is a test mismatch even in a clean case. Never use `--source` to force the assertion to pass. A selected file can still be missed by a rule's own glob; the positive case tests that separate failure mode.

Parse exactly one UTF-8 JSON object. Reject duplicate keys, incorrect key case, `null` in place of a value, and trailing JSON. Validate the rule ID using the runtime's ID rules. Resolve the manifest to a physical regular file and use its physical parent as the suite directory. Base and overlay roots must be distinct, non-overlapping subdirectories of that directory. For package stubs, document how to include the fixture's `node_modules` directory in version control despite normal ignore rules. The stubs describe the fixture, not the live application's current interfaces.

## Two roots, one rule

1. From the physical author workspace, load `lintai.toml`. `entry` must be one of its configured `[rules].entries`. Compile **only that entry**, once, with `internal/rulepack.Compile` against the original root so its actual imports resolve. Do not call `ensureRulePack`, publish `.lintai` artifacts, or fall back to an old pack. The entry must declare exactly `rule_id`, and its effective severity must not be `off`.
2. For each case, materialize an independent, ordinary filesystem workspace in a private temporary directory outside the author tree and suite tree. Use rooted file operations. Reject symlinks, special files, nonlocal paths, file/directory conflicts and paths that collide on the host filesystem. Reject input directories that escape the suite directory. Never symlink or hard-link writable fixture files. Remove temporary files on success, failure and handled cancellation. Abrupt process termination may leave temporary files, not changes in the repository.
3. Use production rule options, severity, producer namespaces, file modes and workspace scope settings. Resolve workspace-relative **analysis** inputs against the case root; never silently resolve a missing case input against the author root. Require relative workspace analysis paths in this mode. The suite cannot override rule options to make a test pass. Reject fixture destinations that supply `lintai.toml`, a workspace suppression file, rules lock or `.lintai` artifacts at their reserved root locations. No suppression recording or filtering. Do not copy author approvals or suppressions. Run only trusted fixtures; using a temporary root is not a sandbox for the TypeScript compiler.
4. Use the normal producer, engine and runtime, not a mock evaluator. Open a fresh session per case, pass the immutable bytes with `rulepack.WithOperationPack`, call `Check`, inspect the structured result, and close the session. Reuse `cmd/lintai/main.go` project-settings logic where applicable, separating configuration loading from binding the analysis root. Do not build by invoking `check` in the author workspace or parse rendered CLI text. Do not use the production check exit code as a test oracle: expected error-severity findings are successful test evidence.

**Configuration binding.** Require the author's config file (not the missing-config fallback) and exact entry path membership. Pass only the tested ID's policy to `engine.Config.Rule`, or no policy if the ID has no override. Passing all policies to a one-entry pack causes `unknownPolicyRules` to report the other IDs as errors. Reject a disabled rule as invalid setup. Use `engine.ListRules` with the operation pack to verify metadata once: report load errors before comparing IDs. A successfully loaded but different ID is a suite configuration error. This single-entry test cannot detect a duplicate ID in a different production entry.

Validate configured exact sources and source-link file paths before constructing producer options. Reject absolute paths, volume prefixes, backslashes and `..` components; never rebase these inputs to the author root. Each case must supply the inherited exact sources, source-link JSON and its referenced configs when configured, even if the tested rule does not query them. Name the missing input and case in the error. The runner must not silently relax production scope to fit a smaller fixture.

**Filesystem boundaries.** Check the physical temp parent before creating files; refuse a `TMPDIR` inside the workspace or suite. Validate destination components after removing `.fixture` from regular filenames: an empty name, `.` or `..` is invalid. Reject file/directory conflicts in either direction. Across both layers reject distinct spellings of a path component that collide under NFC normalization and Unicode case folding; check the reserved root names with the same comparison. Only an exact path match can replace a base file. Bind cleanup to handled interrupt and termination signals. Compiler resolution is not hermetic: TypeScript can consult ancestor packages or explicit paths in tsconfigs. Use a clean temp parent in CI, provide local stubs, and set `compilerOptions.types` to `[]` if the fixture needs no ambient packages.

## Results and failures

For each `architecture_violation`, compare `(rule_id, assertion_id, source_location.file)` as a **multiset**. Supply the suite's `rule_id` for each expectation. Include warning-severity violations. Match exactly, including duplicates, on the complete case result; do not filter to expected files. Both `assertion_id` and `file` must be nonempty strings. The engine anchors violations: an actual violation without a location is a run error, not a match. Messages, proof text, line numbers and fact revisions do not participate. Two causes of `indeterminate` at the same path cannot be distinguished unless the rule reports separate assertion IDs.

Report cases in manifest order. For a mismatch, print the case name and sorted missing and unexpected tuples with counts. Thus substituting `indeterminate` for `forbidden` prints both the missing and unexpected assertion. For a rule execution error, print the case, rule ID, phase and message. Never allow an execution error (including a failed `expectNonEmpty`) to satisfy an expectation. Report engine warnings separately. This command does not run `tsc`; a passing fixture is not a type-check certificate.

Exit `0` only if all cases match; `1` for a missing analyzed path or missing/unexpected findings; `2` for invalid command, manifest, author config or fixture setup; `3` for compilation, metadata load, analysis or cancellation. Classify errors surfaced by `Session.Check` (including invalid compiler configuration) as analysis failures, not plain CLI usage errors. Fail closed with `3` on unexpected diagnostic kinds or nonempty suppression results. Validate setup before evaluation. After a case mismatch or analysis failure, continue independent cases unless cancelled; `3` takes precedence over `1`. Attribute warnings and producer logs to their case. Document a CI example that runs the suite **and** the normal locked check.

## Implementation checks

- Extend `cmd/lintai`'s real CLI tests using the planted-violation pattern in `TestFixtureRulesReportPlantedViolations`. Use a typed capability interface, a clean consumer and a new in-scope call site. The exact `forbidden` assertion must pass. Narrow the rule scope to the old file list: the command must identify the missing finding even though the scope still matches the clean file.
- Change the fixture so the same rule emits `indeterminate` at the same path; require exit `1` and both differences. Exercise an extra warning or duplicate finding so set comparison and error-only filtering would fail. A premise error must give `3`, including in a case with `expect: []`.
- Include an unrelated configured rule and prove its policy neither runs nor breaks this suite. Exclude the clean case's intended file while leaving another primary file in scope; the clean case must fail its `analyze` assertion.
- Run with an existing worktree change, published pack, sidecar, suppression file and lock. Verify that source files and approval artifacts are unchanged on success and failure, a production suppression cannot hide the plant, and a second case never sees the first case's overlay. Verify an out-of-root link is rejected without modifying its target.
- Document the command, file layout and exit codes in `docs/api.md`, with a runnable clean/plant example linked from the SDK README. Verify the example with the real command. Keep manifest parsing and materialization in the CLI layer; do not add test-only branches to the evaluator or a new producer fact.

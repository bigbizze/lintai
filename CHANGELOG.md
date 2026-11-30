# Changelog

## 0.11.0

This release restores one ESLint and Oxlint rule for each lintai rule, rebuilds the rule pack automatically, adds fail-closed helpers for rule authors, and widens the supported Node and ESLint ranges.

The pack format (`lintai-rules-v1`), the rule ABI (`lintai-pure-v1`), the lock format (`lintai.rules-lock/5`), the `lintai.toml` schema, the `ts.` vocabulary and the prelude are unchanged. A rule written for 0.10.0 runs unchanged and produces the same findings. The one exception is a rule whose ID is `analysis`.

See [Migrating from 0.10.0](docs/api.md#migrating-from-0100) for the steps to take.

### Breaking changes

- **Host rule names.** The ESLint and Oxlint plugins no longer register `lintai/error` and `lintai/warning`. They register `lintai/<id>` for each rule in the pack and `lintai/analysis` for everything else. Use `lintai.configs.all`, or name the rules you want. Replace an inline disable of `lintai/error` or `lintai/warning` with a disable of the specific `lintai/<id>` rule.
- **Serve protocol 7.** `lintai serve` and `@lintai/client` use protocol version 7. Each finding has a required `kind` field, and the `diagnostics/workspace` result has a required `rules` array. Direct clients must send `protocolVersion: 7`.
- **Captures.** `LintaiCapture` has a new `rules` property. Code that builds a capture by hand must add it.
- **Reserved rule ID.** A rule can no longer be named `analysis`. The SDK and the Go runtime both reject the ID. The ID is reserved for the host rule `lintai/analysis`.
- **`lintai rules --json`.** Each rule has a new `severity` field.
- **`lintai check --config <file>`.** In unlocked mode, `check` rebuilds the rule pack for the entries in that file.
- **Node and ESLint ranges.** `engines.node` is `>=22.0.0` in every package. The `<27` cap is removed. The `@lintai/eslint-plugin` peer range for `eslint` is `^9.0.0 || ^10.0.0`. 0.10.0 required Node 26 and ESLint 10.

### Added

- **Fail-closed helpers.** The new entry point `@lintai/sdk/ts` exports `resolveExportedDecl`, `scopedCallSites` and `callDeclarationIssues`. Each returns a fragment for a `dl` template. They remove the code that makes a rule report missing evidence instead of passing. See [Fail-closed helpers](docs/api.md#fail-closed-helpers).
- **One host rule for each lintai rule.** Set `lintai/<id>` to `"error"`, `"warn"` or `"off"`, for all files or for a `files` glob. An inline disable silences that rule only. Disabling a `lintai/<id>` rule never hides an analysis failure, a rule execution error or an unused suppression. These are reported through `lintai/analysis`.
- **Severity from `lintai.toml`.** `configs.all` starts each `lintai/<id>` rule at the severity set in `[rule."<id>"]`, so the editor and `lintai check` agree by default.
- **Automatic rule-pack rebuild.** In unlocked mode, `lintai check`, `lintai serve` and `lintai rules` rebuild `.lintai/rules.json` when a rule source, a static import or a package dependency changed. A fresh checkout needs no build step, and the ESLint and Oxlint plugins load without one. A failed build stops the command and does not use the previous pack. Locked mode never rebuilds. Add `.lintai/rules.inputs.json` to `.gitignore`.
- **`createCLILintaiPlugin(options)`.** Both plugins export it. It is `createLintaiPlugin({ ...options, operation: "invocation" })`. Use it to lint a whole project in one command.
- **Bulk warning.** A plugin in `"live"` mode writes one warning to stderr when it serves more than 25 distinct documents within 5 seconds. The warning recommends `createCLILintaiPlugin`. It appears at most once for each plugin instance. Set `LINTAI_SILENCE_HINTS=1` to turn it off.
- **Captured plugins register every rule.** `createCapturedLintaiPlugin(capture)` registers `lintai/<id>` for each entry in `capture.rules`, including rules with no findings and rules set to `off`. It still starts no process.
- **`lintai rules --rules-lock <path>`.** With a lock, `lintai rules` lists the pack on disk and never rebuilds.

### Changed

- **Host plugin startup.** A failed rule listing now throws its original error while the host configuration loads. When a listing has individual rule errors, the plugin reports current analysis errors and advises a restart to complete rule registration.
- **`lintai lock`.** If `.lintai/rules.inputs.json` exists and shows that the pack is stale, `lintai lock` fails and tells you to run `lintai build-rules`. A stale pack cannot be approved by accident.
- **Locked mode.** `check`, `serve` and `rules` with a rules lock never rebuild and never read the sidecar. Verification before any rule code runs is unchanged.
- **Reason text.** Only for a rule ported to the helpers: two reasons say "declaration" where a hand-written rule may have said "owner".
- **Captured plugins report the capture problems.** `createCapturedLintaiPlugin(capture)` reports each entry of `capture.problems` through `lintai/analysis` on every visit. 0.10.0 reported none on a visit. `capture.problems` still holds the same list, also when no file is visited. A tool that shows `capture.problems` and the lint results of the files now shows each problem in both.
- **CI.** The workflow has a leg that runs the JavaScript package tests and both installed-host smoke tests on Node 22 with ESLint 9, beside the legs on the Node version in `.node-version` with ESLint 10.

### Fixed

- **Node 22.** When the `lintai` binary could not start, the transport called `kill()` on a child with no process ID. On Node 22 that sends SIGTERM to the whole process group of the host. The transport and the Linux relay now skip the call.

### Compatibility

- **Rule IDs that contain `/`.** An ID such as `arch/no-foo` still works. ESLint 9.0.0, 9.39.5, 10.15.0 and 10.16.0, and Oxlint 1.90.0 and 1.95.0, resolved `lintai/arch/no-foo` in the configuration, applied a severity override from a `files` glob and honored an inline disable. `ruleIdPattern` is unchanged.
- **Runtime floors.** An audit of the published JavaScript packages found no use of a Node API newer than Node 22.0.0 and no use of an ESLint API newer than ESLint 9.0.0. Outside tests, the packages import only the core modules `child_process`, `crypto`, `fs`, `module`, `path`, `stream` and `url`. Every package keeps the floor `>=22.0.0`.
- **Host requirements.** The floor of each host adds to the floor of lintai. ESLint 10 and `@typescript-eslint/parser` 8.74 need Node 22.13 or later on the 22 line, and Oxlint 1.90.0 needs Node 22.12 or later. ESLint 9 runs on Node 22.0.0 and later. The `--concurrency` option of ESLint exists from ESLint 9.34.

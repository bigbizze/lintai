# LintAI

LintAI lets you write and enforce rules about how your TypeScript code is allowed to use the rest of your codebase.

TypeScript can tell you whether a function accepts the value you passed to it. It usually cannot tell you whether that function belongs in this part of your application.

For example, a calculation might call a helper that calls another helper that reads the current time. Every call can be valid TypeScript, while the calculation now produces different answers depending on when it runs. A rule that only looks for `Date.now()` in the calculation's file will miss it.

LintAI lets you write a rule that follows those calls and reports the dependency where it matters.

The same idea applies to other rules a team might otherwise keep in a document or an `AGENTS.md` file:

- Shared contracts must not expose database or server framework types, including through re-exports.
- Code in one layer must not import code from a forbidden layer.
- Calculations must not depend on the clock, random numbers, environment variables or network calls through helpers.
- Code given a read/write interface may read from it, but must not call its declared write operation.

Humans and AI agents both make changes that look reasonable in one file but break assumptions elsewhere. Writing those assumptions down helps. Making them executable gives you a check you can run on every change.

LintAI runs from the command line, in CI, or through ESLint and oxlint. It does not use an AI model to decide whether code passes. You write the rules; it checks the facts it can extract from the code.

## What it can check

LintAI uses the TypeScript compiler to collect imports, functions, calls, exports and types across a workspace. Rules can combine those facts and follow relationships across files.

### Calls through helpers

Suppose a price calculation calls `getDiscount()`, which calls `isPromotionActive()`, which reads `Date.now()`.

A lintai rule can report that the calculation depends on the clock even though the calculation never mentions `Date`. The [purity examples](docs/examples.md) show how to follow calls, include function values such as callbacks, and report calls whose targets cannot be resolved.

Following a function reference is a conservative policy: passing a callback means the code depends on that function, but does not prove it will run.

### Types exposed by a package

A shared package might re-export a type from another file, which re-exports it from somewhere else. A rule can start at the package's public entry point, follow those exports, and check the represented type structure for forbidden declarations.

That lets you check whether shared contracts expose a database type without banning every use of that type elsewhere. Types are identified by their declarations, not just by names such as `Result` or `Client`.

When generated declarations are involved, lintai keeps what the compiler checked. Declaration maps and configured source links can add evidence about the original source without silently replacing the checked type.

### Which interface operation a call uses

Consider these declarations:

```ts
interface Reader {
  read(): string;
}

interface Writer {
  write(value: string): void;
}

interface Logger {
  write(message: string): void;
}

declare const store: Reader & Writer;
declare const logger: Logger;

store.read();          // A read-only policy allows this.
store.write("value"); // It rejects the declared Writer.write operation.
logger.write("hello"); // This is a different declaration, despite the same name.
```

A rule can match the member declaration selected by the compiler. It does not need to ban every method named `write`, or reject every use of a value whose type includes `Writer`.

This tells you which declared operation the call uses. It does **not** establish which implementation runs at runtime. See the [working Writer policy](testdata/call-provenance/writer-policy.ts) and its [example and expected results](docs/examples.md#18-forbid-a-declared-capability-member).

## Where it fits

Keep your type checker, tests and existing linters. LintAI is useful when a rule needs relationships across files, declarations or call chains.

For formatting, unused variables, or a simple banned import, an existing linter rule is usually enough. Custom ESLint rules can also use type information. LintAI provides a shared set of workspace facts so each rule does not have to implement its own compiler traversal and cross-file analysis.

Rules are TypeScript files containing small [Datalog](https://codeberg.org/TauCeti/mangle-go) queries. Datalog lets a rule say which combinations of facts constitute a violation, including recursive relationships such as “calls something that eventually reads the clock.” You will need to learn some of that syntax to write rules; the example below is a starting point.

LintAI builds rule entries and their static dependencies into a rule pack, and rebuilds the pack when a rule changes. Each execution reads the pack and gives each rule a fresh pure JavaScript runtime.

## Try it

The npm launcher and host adapters require Node 22 or later. They support ESLint 9 and 10, and Linux and macOS on x64 and arm64. You do not need Go to use them. ESLint 10 and Oxlint need a later 22.x release; see the [requirements](docs/install.md#requirements-and-caveats).

```sh
pnpm add -D @lintai/cli @lintai/sdk
```

Create this file:

```ts
// lintai-rules/no-service-imports.ts
import { dl, rule } from "@lintai/sdk";

export default rule("arch.no-service-imports")
  .version(1)
  .program(dl`
    Decl violation(Imp, From, To).
    violation(Imp, From, To) :-
      ts.import_edge(Imp, From, To, _), ts.import_internal(Imp),
      lintai.glob(From, "src/pure/**"), lintai.glob(To, "src/services/**").
  `)
  .report("violation")
  .message((row) => `Pure module ${row.From} must not import ${row.To}`);
```

This rule reports an import when its source is under `src/pure/` and its destination is under `src/services/`. `Imp` identifies the import so the diagnostic points to it. `From` and `To` are file paths; `_` ignores a field this rule does not need. The conditions after `:-` must all hold for a violation to be reported.

Declare the entry in `lintai.toml` at the workspace root.

```toml
[rules]
entries = ["lintai-rules/no-service-imports.ts"]
```

```sh
pnpm exec lintai check
```

**There is no build step.** In unlocked mode, `lintai check` builds `.lintai/rules.json` and rebuilds it when you edit a rule or an imported dependency. Add `.lintai/rules.inputs.json` to `.gitignore`. Plant a violation to confirm the rule produces an error and exit code 1. For locked CI, run `lintai build-rules`, approve the reviewed build with `lintai lock` and commit its lock. CI runs `lintai build-rules && lintai check --rules-lock lintai-rules.lock.json`.

To inspect the import facts behind this example:

```sh
pnpm exec lintai facts --workspace-root . --relation ts.import_edge --relation ts.import_internal
```

`lintai schema` prints the configured producer catalog under its namespace bindings, along with `lintai` helpers. The [examples](docs/examples.md) cover call chains, public types, suspension syntax, required imports and more.

A rule that reads evidence from the compiler must report when the evidence is missing. The [fail-closed helpers](docs/api.md#fail-closed-helpers) in `@lintai/sdk/ts` write that code for exported declarations and call sites.

## Use it in your editor

For ESLint, install the plugin:

```sh
pnpm add -D @lintai/eslint-plugin eslint @typescript-eslint/parser@^8.73.0
```

Then add it to your flat config:

```js
// eslint.config.mjs
import { createLintaiPlugin } from "@lintai/eslint-plugin";
import tsParser from "@typescript-eslint/parser";

const lintai = createLintaiPlugin({ workspaceRoot: import.meta.dirname });

export default [
  {
    files: ["src/**/*.ts", "src/**/*.tsx"],
    languageOptions: { parser: tsParser },
    ...lintai.configs.all,
  },
];
```

The plugin registers one rule for each lintai rule, named `lintai/<id>`, and `lintai/analysis` for analysis failures and notices. `lintai.configs.all` enables them. The starting level of each `lintai/<id>` rule is its severity in `lintai.toml`. Set a rule to `"error"`, `"warn"` or `"off"` in the ESLint or Oxlint configuration, for all files or for a `files` glob. An inline comment such as `// eslint-disable-next-line lintai/<id>` silences that rule only. An edit to a rule takes effect on the next editor request. Restart the linter after you add a rule or change a severity. For a command that lints the whole project, create the plugin with `createCLILintaiPlugin`. See the [host configurations and bulk commands](docs/api.md#linter-rules).

## What a passing result means

A passing result means the enabled rules found no reportable violations in the evidence they checked. It is not a general proof that the program is correct.

Some calls cannot be resolved. Some type structures are not expanded. Different correctly owned roots can still produce different views of a shared type. LintAI exposes incomplete, missing or conflicting evidence where supported, and strict rules must explicitly report those cases instead of treating missing facts as approval. The [rule examples](docs/examples.md) show both violations and cases where a policy cannot be established.

A selected file has one compiler owner. LintAI starts at its nearest `tsconfig.json` within the workspace, uses that config when the file is an original root, otherwise follows references in order to the first matching root and falls back to the nearest config. Files without a config use a synthetic program. In `tsconfig` mode files missing from the chosen program are excluded; `walk` mode analyzes them with a synthetic fallback. Scope output shows the selected config, effective owner and known root memberships. Overlap is useful evidence for review, but does not by itself mean that configurations disagree.

Calls use the caller's owner, and a function's whole signature comes from its own file's owner. Derived types and declarations use the requesting root's context, so a shared type or declaration can still have conflicting evidence. Source links and declaration maps contribute separate correspondence metadata; they do not replace ordinary facts. See [snapshot scope and source associations](docs/api.md#snapshot-scope) for paths and reporting support.

Original root membership, effective ownership and import visibility are different facts. For eligible modules, `module_config` records original-root membership using the bounded inventory built from the selected files' nearest configs and their reference closures; it does not include files visible only through imports. Public config values share one normalized path format, so owner-to-`config_adjusted` and source-entry-to-`source_config_adjusted` joins use the same value.

Function signatures are whole observations; `fn_signature_unresolved` is a helper derived from `fn_signature` and `signature_incomplete`. `declaration_fn` is a direct optional link to a retained implementation. Ordinary metadata, call-declaration and source-endpoint uncertainty use separate reason sets; the [API reference](docs/api.md#base-relations-and-caveats) lists the exact values. Source-only endpoints may have optional reporting anchors but no queryable `location` row.

A few boundaries matter when choosing a policy:

- A declared call target does not prove the runtime implementation, authorization or validation behavior.
- Suspension facts describe `await`, `for await` and `await using` syntax. They do not prove that code is synchronous or find every promise-returning operation.
- LintAI does not analyze implementations inside `node_modules`.
- Extraction uses a bundled TypeScript 7 compiler. Its view can differ from your project's TypeScript version; see [compiler compatibility](docs/install.md).
- Repository rules are checks for contributors, not protection against someone who can change both the code and its enforcement. See the [trust model](docs/trust.md).

## Adopt one rule at a time

You do not need to fix every existing violation before adopting a rule. Run your normal lintai command with `--suppress-all` to record existing error violations in `lintai-suppressions.json`, then commit that file. Later runs can report new violations while you work through the existing ones.

After fixing violations, use `--prune-suppressions` to remove stale entries. Review changes to the suppression file as you would changes to a rule. See [bulk suppressions](docs/api.md#bulk-suppressions) for details.

## Further reading

- [Installation](docs/install.md): package setup, platform support and building from source.
- [Rule examples](docs/examples.md): practical policies and their limits.
- [Rule design](docs/rule-design.md): regimes and anti-patterns for permanent rules, quarantines and syntax checks.
- [API reference](docs/api.md): facts, rule configuration, CLI options and linter integrations.
- [Go API](docs/go-api.md): embedding lintai and adding backends.
- [Trust model](docs/trust.md): rule execution and enforcement boundaries.

## Contributing

Source builds require Go 1.27.3 or later, Node 22 or later and pnpm.

```sh
pnpm install
go build ./cmd/lintai
pnpm build
go test ./...
```

For packaging smoke tests, run `pnpm build:dist` followed by `pnpm smoke:npm`.

The CLI lives in `cmd/lintai/`, TypeScript extraction in `internal/tsgo/lintaiapi/`, and the SDK and linter integrations in `packages/`. The TypeScript compiler is included in the repository; see [upgrading TypeScript](docs/upgrading-typescript.md) for how it is maintained.

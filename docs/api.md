# API and Caveats

## Bulk suppressions

The CLI automatically reads workspace-root `lintai-suppressions.json` in the `lintai.suppressions/4` format. Use `--suppress-all` or repeatable `--suppress-rule <id>` to record current errors, `--prune-suppressions` to lower stale counts, and `--suppressions-location <path>` to override the file. Unused entries are reported when a completed rule has the owning producer's coverage of the document. Recording and pruning flags are mutually exclusive. Relative locations resolve from the workspace root. `lintai lock --suppressions-location <path>` approves the allowances at that location.

Allowance filenames use the reporting document's clean, forward-slash name relative to the workspace, including `..` for an external document. If a relative path cannot be expressed across volumes, they use the clean absolute name. This is independent of where the suppression or lock file is stored. Equivalent relative and absolute names share one allowance and one approval ceiling. Entries that resolve to the same document, rule and assertion are invalid rather than combined. Checks and refreshes leave the file unchanged; recording and pruning write the deterministic spelling, and approval writes it into the lock. Pruning needs coverage of that document from the producer that owns the allowance and from a completed rule that uses that producer. Another producer's coverage alone cannot retire it.

Both plugin factories and `@lintai/client` accept `suppressionsLocation?: string`. Serve initialization uses the same parameter name. Hosts report unused entries through `lintai/analysis`. A stale entry has JSON diagnostic kind `unused_suppression`. Rule errors take exit priority (3); violations and unused suppressions exit 1. Invalid saved policy exits 2 without an enforced lock; locked checks report it as an integrity error with exit 3. Configuration findings are never suppressed and block writes as rule errors do.

Go embedders bind policy and producers to a session with `engine.Open(engine.Config{...}, producers...)`. `engine.Config` holds the workspace root, rule policy, fact limit, worker and explanation settings, lock selection, and `SuppressionsLocation`. `Session.Check` and refresh methods read suppressions without writing them. To deliberately record or prune allowances, call `Session.UpdateSuppressions(ctx, engine.SuppressionUpdate{...})`: set `All: true` to record every error-severity violation, `Rules: []string{"rule.id"}` to record selected rules, or `Prune: true` to lower stale counts. The request applies only to that operation; `All` and `Rules` are mutually exclusive, and neither can be combined with `Prune`. `engine.Result` exposes `Suppressed`, `UnusedSuppressions`, `SuppressionsPath`, and `SuppressionsWritten`. See the bulk suppressions section above for grouping, recording and lock approval.

This page documents lintai's current rule-authoring and integration surface.

## Rule module shape and caveats

A rule entry has a default rule export and an optional named `config` export. Declare entry paths in the workspace-root `lintai.toml`. Use relative, POSIX-style paths to actual files. Import helpers and static policy data from those entries.

```toml
[rules]
entries = ["lintai-rules/pure-no-effects.ts"]

[rule."arch.pure-no-effects"]
severity = "warning"
options = { pureDir = "src/domain" }
```

In unlocked mode, `lintai check`, `lintai serve` and `lintai rules` publish `.lintai/rules.json` for you. They rebuild it when a rule source, a static import, static JSON or a package dependency changed, so an edit takes effect on the next check or the next editor request with no build command. See [Automatic rebuild](#automatic-rebuild). `lintai build-rules` builds the pack on request and is the command for CI. An explicit `entries = []` builds an empty pack. A missing entry is an error. A configuration without `[rules].entries` keeps using a pack that is already on disk and fails when there is none.

The rule ID must match `^[a-z0-9][a-z0-9._/-]*$`. The ID `analysis` is reserved for the host rule `lintai/analysis`; the SDK and the Go runtime reject it. Give every entry a unique ID. Duplicate IDs produce a configuration diagnostic for each conflicting entry. The per-rule configuration table uses the semantic ID. The host adapters use the same ID in the name of the host rule, `lintai/<id>`, and in diagnostic messages.

A rule is a Datalog program in the [Mangle](https://codeberg.org/TauCeti/mangle-go) dialect. The program runs over facts that LintAI extracts from the workspace. The rule names one or more predicates whose rows are violations.

```ts
import { dl, rule } from "@lintai/sdk";
import { z } from "zod";

export const config = z.object({ pureDir: z.string().default("src/pure") });

export default rule<z.infer<typeof config>>("arch.pure-no-effects")
	.version(1)
	.program(({ env }) => dl`
		Decl reaches_suspension(Fn).
		reaches_suspension(Fn) :- ts.fn_suspends(Fn).
		reaches_suspension(Fn) :- ts.site_owner(Site, Fn), ts.call_edge(Site, Callee), !ts.site_attribution_unknown(Site), reaches_suspension(Callee).

		Decl violation(Fn, Name).
		violation(Fn, Name) :-
			ts.fn(Fn, File, Name), lintai.glob(File, ${`${env.pureDir}/**`}),
			ts.site_owner(Site, Fn), ts.call_edge(Site, Callee), !ts.site_attribution_unknown(Site), reaches_suspension(Callee).
	`)
	.report("violation")
	.message((row) => `Pure function ${row.Name} calls code with suspension syntax`);
```

### Builder methods

| Method | Phase | Required | Contract |
|---|---|---|---|
| `.version(n)` | — | yes | Rule version, a positive integer. It appears in diagnostic provenance. An invalid or missing version produces a load error. |
| `.facts(fn)` | pure | no | Receives `{ env }`. Returns `Record<string, Array<Array<string \| number \| Name>>>`: extra extensional relations for this rule. Declare each relation in the program with `descr [extensional()]`. Each tuple must match the declared arity. Booleans are not allowed; use the presence of a fact. The callback must be synchronous; returning a Promise is a rule error. |
| `.program(p)` | pure | yes | A `dl` fragment, or a function `({ env }) => Fragment`. |
| `.report(...predicates)` | — | yes | One or more predicates defined in the program. Each one needs a `Decl` that names its arguments. Each row is one violation. The first argument is the anchor. |
| `.reportConfig(...predicates)` | — | no | One or more predicates defined in the program whose rows are problems in this rule's options. Each one needs a `Decl`. The first argument is the entry: an option pointer string. Each row is one `rule_configuration_error`. See [Configuration findings](#configuration-findings). |
| `.suppression(assertion, { by: [...] })` | — | no | Select stable non-anchor column names whose typed values distinguish suppression groups for this reported predicate. No declaration or `{}` selects none. |
| `.expectNonEmpty(...predicates)` | — | no | After evaluation, each listed predicate (base, prelude or rule-defined) must have at least one fact. If one is empty, the rule reports a `rule_execution_error` with phase `premise` and no violations. Use this to catch a glob or layer table that stopped matching. |
| `.message(fn)` | pure | yes | Receives `(row, ctx)`. `row` is keyed by the argument names in the reported predicate's `Decl`. Reading a key that is not an argument name throws, and the error lists the argument names. `ctx.assertion_id` is the reported predicate's name. Must synchronously return a string; a Promise or other value is a rule error. |

### The anchor

The first argument of a reported predicate is the anchor. It must be an entity ID with eligible producer-supplied location support from a base relation required by the rule. The producer location supplies the diagnostic range. A nonlocatable or ineligible anchor causes a `rule_execution_error` with phase `report`. The first argument of a `.reportConfig()` predicate is an option pointer instead. See [Configuration findings](#configuration-findings).

An anchor also has one producer-supplied tracking key or a null key. The key groups recorded allowances across ordinary edits; it is separate from the analysis entity ID. `.suppression("violation", { by: ["ForbiddenSource"] })` selects typed values from named columns of the reported predicate. Each assertion may have one declaration. Unknown fields, predicates, duplicate or missing column names, and selecting the anchor column fail program analysis. Names, strings, integers and finite floats are distinct typed values. Use stable classifications, not presentation text.

### `dl` and values

- `dl` is a tagged template. It returns a `Fragment` (`{ __lintaiKind: "fragment", text }`).
- An interpolated `string` becomes an escaped Mangle string constant.
- An interpolated finite `number` becomes a number constant.
- `dl.name("clock")` returns a `Name`. Interpolated, it becomes the name constant `/clock`. The value must match `^[a-z][a-z0-9_]*(/[a-z0-9_]+)*$`. `Name` values are also allowed in `.facts()` tuples.
- An interpolated `Fragment` is inserted unchanged. Use this to share rule text from an ordinary TypeScript module.
- Any other value (array, object, boolean, `undefined`, non-finite number) throws. The rule then reports a `rule_execution_error` with phase `program`.

Values in the `message()` row:

- string constants become JS strings
- number constants become JS numbers
- name constants become strings with their leading slash, for example `"/clock"`

### Config

```ts
import { z } from "zod";

export const config = z.object({
	apiDir: z.string().default("src/api"),
});
```

The engine passes the rule's configured options object to `config.parse(value)`. A synchronous Zod schema can validate fields, supply defaults and transform them. The result must be finite, acyclic JSON data. A thrown error, Promise or unrepresentable result yields a configuration diagnostic. Omitting the parser passes the raw options through. The engine deeply freezes a detached copy as `env`.

An option pointer refers to the raw options, not to `env`. For parsers that keep the order of arrays and the names of keys (Zod objects, arrays, defaults and unions without transforms), the two paths are equal. A parser that filters, sorts or renames must carry the raw index into `env` itself.

Initialization, parsing, facts, program generation and message callbacks all run in the pure JavaScript runtime. Rules can import pure packages, relative modules and static JSON at build time. Live data about the application comes from a fact producer with explicit inputs and scope.

### Configuration findings

A rule can report a problem in its own options, such as an entry that names an export that does not exist. Pass the predicate to `.reportConfig()` instead of `.report()`. Each row is one `rule_configuration_error` at the entry in `lintai.toml`.

```ts
import { dl, optionPointer, rule } from "@lintai/sdk";

// Each configured layer glob must match at least one module.
export default rule<{ layers: string[] }>("arch.layer-globs-match")
	.version(1)
	.facts(({ env }) => ({
		layer_glob: env.layers.map((glob, index) => [optionPointer("layers", index), glob]),
	}))
	.program(dl`
		Decl layer_glob(Entry, Pattern) descr [extensional()].
		Decl matched(Entry).
		matched(Entry) :- layer_glob(Entry, Pattern), ts.module_path(_, File), lintai.glob(File, Pattern).
		Decl unmatched(Entry, Pattern).
		unmatched(Entry, Pattern) :- layer_glob(Entry, Pattern), !matched(Entry).
	`)
	.reportConfig("unmatched")
	.message((row) => `The layer glob ${row.Pattern} matches no module`);
```

With `layers = ["src/domain/**", "src/domian/**"]`, the second glob is reported at `lintai.toml` with the entry `/layers/1`. [Example 57](examples.md#57-report-a-configuration-entry-that-cannot-be-resolved) resolves configured exports with `resolveExportedDecl` and reports the entries that cannot be resolved.

- **The entry.** The first argument of a configuration predicate is a string in JSON Pointer syntax (RFC 6901) into the rule's raw options object: the value of `options` in `[rule."<id>"]`. `""` is the whole options object, `"/writes/1"` is the second element of `writes`, and `"/writes/1/member"` is its `member` key. `optionPointer("writes", 1)` from `@lintai/sdk` builds `"/writes/1"`. It escapes `~` as `~0` and `/` as `~1` in a string segment, accepts a non-negative safe integer as an index, and throws a `TypeError` for any other segment. A first argument that is not a string fails the rule with phase `report` ("entry ... is not an option pointer string"). A string that is not `""`, does not start with `/`, or has a `~` that is not followed by `0` or `1` fails the rule with phase `report` ("entry ... is not a valid option pointer"). The pointer does not need to name a value that exists.
- **No anchor support.** The entry is not looked up in the producer anchor index, so a configuration predicate does not need a located producer entity. `message(row, ctx)` runs for each row with `ctx.assertion_id` set to the predicate name, and `--explain` attaches the proof, as for violations.
- **Rules of use.** A predicate must not be passed to both `.report()` and `.reportConfig()`; loading the rule fails with phase `load`. `.suppression()` must not name a configuration predicate; program analysis fails. A rule with only `.reportConfig()` is valid. Rule metadata lists every reported predicate in `reportPredicates`, the `.report()` predicates first, and the configuration predicates in `reportConfigPredicates`, so a lintai CLI that does not know configuration predicates still fails the rule when one has a row.
- **Location.** lintai resolves the pointer to a range in the `lintai.toml` that the run read. It uses the value at the pointer; otherwise the value at the longest prefix of the pointer that exists, such as `options` itself for a value that `config.parse` supplied as a default; otherwise the key-value or table that defines `options`; otherwise the `[rule."<id>"]` table or the first subtable header or dotted key that creates it. When none exists, for example when the rule has no table, the finding has no location. The location never changes whether the finding is reported, its severity or the exit status.
- **Severity and exit status.** A configuration finding always has severity `error`, whatever the rule's severity, because the rule is not enforcing that entry at all. A run with a configuration finding and no rule error exits 2. Violations of the same rule are still reported.
- **Suppressions.** A configuration finding is never suppressed and is not recorded by `--suppress-all` or `--suppress-rule`. It blocks suppression writes as a rule error does, and the rule gets no authority to report or prune unused allowances. Saved allowances still apply to its violations. Fix or remove the entry.
- **Display.** Text output ends the line with `(option <pointer>)`, or `(options)` for `""`. Hosts report configuration findings through `lintai/analysis` on every linted file.

Rows with equal values are one row. Two rows with the same entry and different other columns are two findings.

Errors from configuration are also located in `lintai.toml`. They keep kind `rule_execution_error`, their phase and exit status 3:

| Error | Location | `config_entry.pointer` |
|---|---|---|
| `config.parse` threw an issue list | One error per issue, at the issue path, with the message `option <pointer>: <message>` or `options: <message>` | The issue path |
| `config.parse` threw anything else, returned a Promise or returned data that is not JSON | The `options` value, or the rule table | `""` |
| `load` | The element of `[rules].entries` whose text is the entry path, or the `entries` key | absent |
| Duplicate rule ID (`config`) | The element of `[rules].entries` of each conflicting entry | absent |
| Unknown rule table (`config`) | The `[rule."<id>"]` table | absent |

An issue list is a thrown object with a non-empty `issues` array in which every item has a string `message` and a `path` array of strings and non-negative safe integers. A Zod 3 or Zod 4 `ZodError` has this shape. The engine sorts the issues by pointer and then by message and removes exact duplicates. Any other thrown value is reported as one error.

### Fail-closed helpers

A rule that reads `ts.` relations must report when the evidence is missing. A rule that does not check for missing evidence passes when the compiler could not resolve an export or a call target. The entry point `@lintai/sdk/ts` has three helpers that write these checks. Each helper takes an options object and returns a frozen `Fragment`. Insert the fragment in a `dl` template with `${...}`.

```ts
import { callDeclarationIssues, resolveExportedDecl, scopedCallSites } from "@lintai/sdk/ts";
```

The module uses no Node API, because the pack runs in the pure runtime. The helpers add nothing to the prelude and do not change the `ts.` vocabulary.

These rules apply to all three helpers:

- **Options.** Pass one options object. Every option is required. A helper throws a `TypeError` that names the option when a value is not valid.
- **Predicate names.** An option that names a predicate, including a predicate that you pass in, takes a string that matches `^[a-z][a-z0-9_]*$` and does not contain `__`. The helper writes the name into the fragment text itself, because `dl` renders an interpolated string as a quoted constant.
- **Internal predicates.** A helper names each predicate that only it uses `<output>__<suffix>`, where `<output>` is its main output option. The double underscore is reserved for helpers, so do not use `__` in your own predicate names. Two calls with the same output name define the same predicate twice, and program analysis reports a duplicate `Decl`.
- **Declarations.** A helper writes a `Decl` for each predicate that it defines. You declare the predicates that you pass in.
- **Scope.** No clause ranges over the whole workspace. Each clause that reads a `ts.` relation also reads the predicate that you pass in, first in its body.
- **Reasons.** Export resolution uses the fixed reason strings below. Call declaration issues pass through producer reasons as strings and use a fixed fallback for missing evidence.

#### `resolveExportedDecl(options)`

Resolves named exports to declarations and reports each way that the evidence can be missing.

| Option | Value |
|---|---|
| `entries` | Your predicate with three arguments: an entry, a file and an exported name. It has one row for each export to resolve. Use `optionPointer()` for the entry when the row comes from an option. |
| `space` | `dl.name("type")` or `dl.name("value")`: the export space to look in. Any other value throws. |
| `kinds` | A non-empty array of `Name`, for example `[dl.name("interface"), dl.name("class")]`: the declaration kinds that are acceptable. |
| `target` | Name of the predicate to define for the resolved declarations, with the entry that resolved to each. |
| `issue` | Name of the predicate to define for the reasons, with the entry that each reason applies to. |
| `uncertain` | Name of the predicate to define that holds when `issue` has a row. |

The helper defines these predicates:

| Predicate | Arguments | Holds for |
|---|---|---|
| `<target>` | `Entry, Declaration` | A declaration of one of `kinds` that the entry resolves to. |
| `<issue>` | `Entry, Reason` | Each reason below that applies to the entry. |
| `<uncertain>` | none | At least one `<issue>` row exists. |
| `<target>__binding` | `Entry, Export` | The export bindings that the entries name. |
| `<target>__bound` | `Entry, File, Name` | The entry rows that have a binding. |
| `<target>__has_target` | `Export` | The bindings that have a known target. |

The entry is any value. Two `entries` rows with the same entry are one entry for reporting: their issues are reported for that entry, but each row is still checked. A rule that reads hard-coded entries can use a label. A rule that reads its entries from options can report the issues with `.reportConfig()` (see [Configuration findings](#configuration-findings)).

The reasons in `<issue>`:

| Reason | Meaning |
|---|---|
| `"missing export"` | An entry names an export that the module does not have in `space`. The helper checks each entry on its own. |
| `"export inventory incomplete"` | The list of exports of the module is incomplete. It is reported for each entry in that module. |
| `"export incomplete"` | The evidence for an export binding is incomplete. |
| `"missing export target"` | An export binding has no known target declaration. |
| `"missing or unsupported declaration"` | An export has a target, but it is not a declaration of one of `kinds`. |
| `"declaration incomplete"` | The metadata of a resolved declaration is incomplete. |

#### `scopedCallSites(options)`

Collects the call sites in the files that you name. It does not collect every call site in the workspace first.

| Option | Value |
|---|---|
| `scope` | Your predicate with one argument: a file. |
| `out` | Name of the predicate to define. |

`<out>(Site, File)` holds for each supported invocation in a scoped file. It includes module-level calls and calls in instance field initializers even when no owner can be attributed. Function-valued argument sites that are not invocations are excluded.

#### `callDeclarationIssues(options)`

Reports the call sites whose declaration is not known.

| Option | Value |
|---|---|
| `sites` | Your predicate with two arguments: a site and a file. Normally this is the `out` predicate of `scopedCallSites`. |
| `issue` | Name of the predicate to define. |

The helper defines `<issue>(Site, File, Reason)`. It also defines `<issue>__declared(Site)` and `<issue>__incomplete(Site)` for its own use. The reasons:

| Reason | Meaning |
|---|---|
| Producer reason, such as `"unresolved"`, `"synthetic"` or `"unsupported"` | The site has `ts.call_declaration_incomplete` with that name. The helper converts the name to a string and removes its leading slash. |
| `"missing declaration"` | The site has neither `ts.call_declaration` nor `ts.call_declaration_incomplete`. |

The helper passes through all incompleteness reasons, including reasons added by a future producer.

#### Example

This rule forbids calls to the declared `write` member of `PublicWriter` in `calls.ts`. It reports a separate row when it cannot establish the policy. The rule reads hard-coded entries, so it labels its one entry `"PublicWriter"` and reports a selection issue at each module in its policy scope. A rule that reads its entries from options reports them as [configuration findings](#configuration-findings) instead.

```ts
import { dl, rule } from "@lintai/sdk";
import { callDeclarationIssues, resolveExportedDecl, scopedCallSites } from "@lintai/sdk/ts";

const owners = resolveExportedDecl({
	entries: "owner_entry",
	space: dl.name("type"),
	kinds: [dl.name("interface"), dl.name("class")],
	target: "owner",
	issue: "selection_issue",
	uncertain: "selection_uncertain",
});
const calls = scopedCallSites({ scope: "policy_scope", out: "selected" });
const signatures = callDeclarationIssues({ sites: "selected", issue: "signature_issue" });

const policy = dl`
	Decl policy_scope(File) descr [extensional()].
	Decl owner_entry(Entry, File, Name) descr [extensional()].

	${owners}
	${calls}
	${signatures}

	Decl forbidden(Site).
	forbidden(S) :- selected(S, _), !selection_uncertain(), ts.call_declaration(S, D),
		ts.declaration_member(D, O, "write"), owner(_, O).
	Decl indeterminate(Anchor, File, Reason).
	indeterminate(S, F, Reason) :- signature_issue(S, F, Reason).
	indeterminate(M, F, Reason) :- policy_scope(F), ts.module_path(M, F), selection_issue(_, Reason).
`;

export default rule("arch.no-writer-write")
	.version(1)
	.facts(() => ({
		policy_scope: [["calls.ts"]],
		owner_entry: [["PublicWriter", "contracts.ts", "PublicWriter"]],
	}))
	.program(policy)
	.report("forbidden", "indeterminate")
	.message((row, ctx) =>
		ctx.assertion_id === "forbidden"
			? "Forbidden member: Writer.write"
			: `Cannot establish Writer.write policy: ${row.Reason}`,
	);
```

The [examples](examples.md#18-forbid-a-declared-capability-member) show the same policy with its expected results. A rule written by hand for the same job can differ from the helpers in two ways. `resolveExportedDecl` checks "missing export" for each entry, while a hand-written rule with one flag for all entries can miss a missing entry when another entry resolves. The last two reasons of `resolveExportedDecl` say "declaration" where a hand-written rule for owners may say "owner".

### Reachability helpers

`@lintai/sdk` exports `reachesFrom(options)` and `reachesTarget(options)` so rules can write root-seeded or target-propagated reachability over any binary edge predicate without building an all-pairs closure. Both helpers take one options object and return a frozen `Fragment`. Output predicate names (`out`) must match `^[a-z][a-z0-9_]*$` without `__`. Input predicate names (`root`, `seed`, `edge`) may be qualified (`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)?$`) without `__`. `out` must not match an input predicate name. Any invalid option throws a `TypeError` naming the option.

#### `reachesFrom(options)`

Generates root-seeded forward reachability over `edge(From, To)`.

| Option | Required | Value |
|---|---|---|
| `root` | yes | Predicate whose first argument is a root node, followed by any columns named in `carry`. |
| `edge` | yes | Binary edge predicate `edge(From, To)`, for example `"ts.calls"`. |
| `out` | yes | Name of the predicate to define: `<out>(Root, Node, ...carry)` when `keepRoot` is `true`, or `<out>(Node, ...carry)` when `keepRoot` is `false`. |
| `includeRoot` | no | Boolean, `false` by default. When `false`, seeds via a first edge so strict 1+ step reachability still reaches a root on a nonempty cycle; when `true`, includes 0-step root rows. |
| `keepRoot` | no | Boolean, `true` by default. Keeps the `Root` column in `<out>` when `true`, or projects to reachable nodes when `false`. |
| `carry` | no | Array of extra column names carried from `root` to `out`. Defaults to `[]`. Each name must match `^[A-Z][A-Za-z0-9_]*$`, must not repeat, and must not be `"Root"`, `"Node"`, or `"Type"`. |

```ts
import { reachesFrom } from "@lintai/sdk";

const fromEntry = reachesFrom({
	root: "entry",
	edge: "ts.calls",
	out: "from_entry",
});
```

#### `reachesTarget(options)`

Generates target-propagated backward reachability over `edge(Parent, Child)`.

| Option | Required | Value |
|---|---|---|
| `seed` | yes | Predicate whose first argument is a target node, followed by any columns named in `carry`. |
| `edge` | yes | Binary edge predicate `edge(Parent, Child)`, for example `"ts.type_child"` or `"ts.calls"`. |
| `out` | yes | Name of the predicate to define: `<out>(Node, ...carry)`. |
| `includeSeed` | no | Boolean, `true` by default. When `true`, includes 0-step seed rows; when `false`, seeds via a first incoming edge so strict 1+ step reachability still reaches a seed on a nonempty cycle. |
| `carry` | no | Array of extra column names carried from `seed` to `out`. Defaults to `[]`. Each name must match `^[A-Z][A-Za-z0-9_]*$`, must not repeat, and must not be `"Root"`, `"Node"`, or `"Type"`. |

```ts
import { reachesTarget } from "@lintai/sdk";

const callsBad = reachesTarget({
	seed: "bad_fn",
	edge: "ts.calls",
	out: "calls_bad",
	includeSeed: false,
});
```

### Type propagation helper

`@lintai/sdk/ts` also exports `typeReaches(options)` as a thin TypeScript-specific wrapper over `reachesTarget`. It propagates a target seed backward through the type graph, which needs far fewer rows than keeping all `(type, descendant)` endpoint pairs and by default skips `/private` and `/protected` class properties. It uses the same validation rules as `reachesTarget`: `out` must match `^[a-z][a-z0-9_]*$` without `__`, `seed` may be qualified without `__`, `out` must not match `seed`, and invalid options throw a `TypeError` naming the option.

#### `typeReaches(options)`

Propagates a target `seed` predicate backward through the TypeScript type graph and returns a frozen `Fragment`.

| Option | Required | Value |
|---|---|---|
| `seed` | yes | Your predicate whose first argument is a type, followed by any columns named in `carry`. |
| `out` | yes | Name of the predicate to define: `<out>(Type, ...carry)`. |
| `properties` | no | `"public"` (default) or `"all"`. `"public"` traverses `ts.type_child_public` (type arguments, union/intersection members, function-type parameters and returns, and properties without `ts.type_prop_visibility`, skipping `/private` and `/protected` class properties). `"all"` traverses `ts.type_child`, including non-public class properties. |
| `carry` | no | Array of extra column names carried from `seed` to `out`, for example `["Reason"]` or `["Capability", "App"]`. Defaults to `[]` for unary `<out>(Type)`. Each name must match `^[A-Z][A-Za-z0-9_]*$`, must not be `"Root"`, `"Node"`, or `"Type"`, and must not repeat. |

The helper defines `<out>(Type, ...carry)`. Cyclic types terminate at the Datalog fixpoint, and multiple seed rows on the same or different descendant types propagate all matching carried values to enclosing types.

```ts
import { dl, rule } from "@lintai/sdk";
import { typeReaches } from "@lintai/sdk/ts";

const reachesForbidden = typeReaches({
	seed: "forbidden_seed",
	out: "reaches_forbidden",
	carry: ["Reason"],
});

const policy = dl`
	Decl forbidden_seed(Type, Reason).
	forbidden_seed(T, "any") :- ts.type_kind(T, /any).
	forbidden_seed(T, "DbClient") :- ts.type_named(T, _, "DbClient").

	${reachesForbidden}

	Decl violation(Fn, Reason).
	violation(Fn, Reason) :-
		ts.fn_signature(Fn, Sig), ts.signature_param(Sig, _, T),
		reaches_forbidden(T, Reason).
`;

export default rule("arch.no-forbidden-contract-types")
	.version(1)
	.program(policy)
	.report("violation")
	.message((row) => `Signature exposes forbidden type (${row.Reason})`);
```

## Execution model and caveats

1. In locked mode, the engine verifies the published pack, ABI, effective policy and suppression allowances before initializing any entry. Each entry initializes in its own runtime. The engine checks IDs and metadata, then parses the options of each enabled rule.
2. `facts()` and `program()` run in Goja. Errors use phase `program`.
3. Go parses the prelude and the program. Parse errors use phase `program_parse`.
4. Go analyzes and stratifies the program, with the base relations and the `facts()` relations as extensional predicates. Errors use phase `program_analysis`. This includes: a redefined base or prelude predicate, a `.report()` or `.expectNonEmpty()` name that does not exist, a reported predicate without `Decl`, a `facts()` relation without an `extensional()` declaration, a wrong tuple arity, unsafe negation, a producer prelude clause or fact whose head is a base relation (deliberate behavior change: base relations are read-only during evaluation), and `Decl` descriptors that declare functional dependencies (`fundep`) or merge predicates (`merge`) (deliberate behavior change: LintAI rejects `fundep`/`merge` declarations at `program_analysis` instead of supporting in-place fact removal during evaluation). Once per compiled rule program, analysis also checks for unrestricted binary transitive closures whose external uses all filter only one side or project out an unrestricted side. That warning is suppressed for any catalog closure that the rule's plan selects for virtual evaluation; it stays for private closures and for closures that keep shared materialization. Any remaining match is added to `engine.Result.Warnings` (never a diagnostic and never an exit-code change; printed to stderr by `lintai check`, logged by `lintai serve`, and reported separately by `lintai test-rules`). See [Performance: avoid all-pairs closures](rule-design.md#performance-avoid-all-pairs-closures).
5. mangle-go evaluates the program with semi-naive bottom-up evaluation in deterministic order. Each rule reads the shared base facts and its own `facts()` tuples, and writes derived facts to its own store, so derived facts never leak between rules. Errors use phase `evaluation`. This includes reaching the fact limit.
6. `expectNonEmpty` predicates are checked. Errors use phase `premise`.
7. Each row of each reported predicate becomes a diagnostic. Anchor errors use phase `report`.
8. `message()` runs for each row. Errors use phase `message`.

A failing rule contributes only its error diagnostic. Other rules still run. Diagnostics are sorted by file, start line, start column, rule id, assertion id and anchor, so the output is identical across runs.

The engine analyzes and stratifies the producer catalog once per session and schedules one shared catalog unit per demanded eligible strongly connected component (SCC) used by one or more planned rules, including transitive positive and negative dependencies and indivisible multi-predicate SCCs. Eligibility requires validated producer ownership and pure relational clauses with no transforms, external side effects, `fundep`/`merge` declarations, deferred/temporal/moded predicates, or rule-local `facts()`/initial facts. Each materialized unit evaluates only its own SCC clauses over routed base relations and completed upstream catalog units via `RoutedFactStore`, and publishes an immutable read-only store on complete success. Store lifetimes are reference-counted: each unit's store or graph is released as soon as all direct dependent catalog units and consumer rules finish (retaining transitive dependencies through explanation when `--explain` is enabled), including on failure or cancellation; nothing is cached across refreshes. On a catalog unit failure (fact-limit error, unexpected error, or panic), its partial store is discarded, downstream units are skipped, and affected consumer rules fail cleanly in phase `evaluation` with the deterministic root-cause error (first failed dependency by unit ID) without substituting an empty relation or falling back to private evaluation; unrelated rules still complete.

Four TypeScript catalog closures support virtual evaluation by default:

- `ts.imports_reach` over `ts.module_imports`
- `ts.calls_reach` over `ts.calls`
- `ts.calls_or_refs_reach` over the union of `ts.calls` and `ts.references`
- `ts.type_contains` over `ts.type_child`

For a virtual closure, the engine computes the underlying edge relation completely and builds one shared immutable forward and reverse adjacency graph per run and closure instead of materializing all reachable pairs. Each eligible rule answers lookups on demand through a per-attempt memoized view over that graph.

Selection is decided independently per compiled rule and per closure; adding or removing another rule never changes strategy, warnings, or budget for this rule. A rule keeps shared materialization for a closure when any of the following holds:

- Any use of the closure in the rule lacks a safe endpoint binding. A lookup qualifies when an endpoint is a constant, is already bound by an earlier premise, or can be bound by a positive ordinary atom in the same reorderable segment without crossing a barrier (such as `lintai.glob`, an equality with a function call, or a fixed-order recursive or transform clause). A lone unbound scan keeps shared materialization. An `expectNonEmpty`-only read stays virtual and checks whether any edge exists without traversing.
- The rule reports the closure directly.
- Another catalog unit depends on the closure.
- A direct or indirect downstream reduction can observe row order (including `fn:collect` and unknown reducers). Row-local transforms and order-independent reducers (such as `fn:count`, `fn:sum`, `fn:min`, and `fn:max`) keep virtual evaluation.

When virtual and materialized consumers of the same closure coexist in one run, they share the edge relation and schedule separate virtual (`virtual:<unit>`) and materialized (`<unit>`) shared units.

`--fact-limit` (`L`, default 5,000,000, preserving `"lintai-policy-v1"` lock compatibility) is a per-rule resource guard that bounds per-premise intermediate solutions, derived rows, and virtual memoized pairs; it is not a strict peak-memory or CPU ceiling. Every materialized catalog SCC unit and every rule's private clauses run Mangle with the full effective limit `L`.

For each evaluation attempt of a rule, let:

- `C` be the sum of live rows across distinct transitive materialized catalog SCC dependencies. Virtual graph units contribute no fixed closure rows to `C`.
- `D` be the count of live newly derived rows in the rule's private writable store, excluding preloaded initial facts and including `do`-transform outputs and internal `__tmp` rows.
- `M` be the count of distinct `(closure, source, target)` pairs discovered and memoized across the rule's virtual closures during that attempt.

During virtual lookups, every distinct `(closure, source, target)` pair discovered by forward, reverse, unbound, or membership searches is charged once per attempt. This includes direct edge hits and pairs discovered during a failed membership query. Pairs are deduplicated across directions within one attempt, and repeated reads of a completed search do no new traversal.

Before running private clauses, the engine rejects `C > L` in phase `evaluation` (`C == L` still runs). During memo insertion and in the final check after evaluation, `C + D + M <= L` must hold (`C + D + M == L` passes; `C + D + M > L` discards the attempt and fails in phase `evaluation`). Explicit behavior change: closing Mangle's `do`-aggregate limit bypass means rules using `do` transforms whose derived output exceeds `--fact-limit` now fail cleanly in phase `evaluation` rather than passing.

Reordering safe joins from current base and materialized catalog counts can reduce intermediate work. If a reordered materialized catalog unit hits `--fact-limit`, that unit retries its own written clause order once on the same routed inputs. For a rule's private clauses, if join reordering changed at least one clause and the context is still live, the engine allows one written-order retry with a fresh attempt and fresh budget when the reordered attempt hits a Mangle evaluation fact limit, virtual graph budget exhaustion, or a final-check excess with `M > 0`. No retry happens for preflight `C > L` rejection, a purely materialized final excess (`M == 0`), or cancellation. Changing the number of rules sharing a catalog unit never changes any rule's limit outcome.

Virtual evaluation can change budget outcomes compared to materializing all pairs. Charging only demanded pairs lets rules that previously exceeded `--fact-limit` pass. A different join order or intermediate search can also cost more and hit `--fact-limit`. Because Mangle iterates Go maps during join evaluation, probe order is not fixed across identical runs. As a result, `edges_inspected` and `cache_hits` can vary slightly between identical runs, and the charged pair count `M` can in principle vary for the same reason.

With `--explain`, evaluation strategy, budget, warnings, diagnostics, and exit status stay the same as without `--explain`. Proof search runs over the completed edge inputs and a separate read-only view of each virtual graph. Proof lookups never increase evaluation `M`, `graph_attempts`, `shared[].rows`, or derived fact counts. For each rule, proof memo pairs and buffered graph rows together are limited to `--fact-limit` (`L`), separately from evaluation and shared across all diagnostics of that rule. When a rule reaches that proof budget while explaining a diagnostic, lintai discards the incomplete proof and sets `explanation` to the ground goal line followed by `[partial: graph proof budget exceeded]`. The diagnostic, verdict, and exit status do not change.

Initialization, parsing and callbacks for a rule share state during its execution. The next actual analysis starts with fresh module state. Metadata listing drops each runtime after reading its declarations. When the producer catalog, generated program, typed facts and relevant declarations match, the engine can reuse the compiled Datalog plan.

## Base relations and caveats

`lintai schema` reads the configured producer descriptions without collecting source facts. Rule programs use qualified names such as `ts.fn` or `app.fn`, according to the producer's configured namespace; `lintai.glob` belongs to the engine. Entity IDs are producer-owned strings and are distinct from file paths. A module ID is `ts:module:<file>`, not the file path. Location and tracking support are supplied by the producer for eligible anchors.

Source syntax has one `ts.site` identity and either one `ts.site_owner` or unsupported-attribution evidence. Type assertion expressions are sites. A call's classification is evidence about that site. Each call argument before the first spread argument uses its own site. A direct callback argument is not an invocation. Each function has at most one whole signature from its file’s owner; join through `ts.fn_signature` before reading parameters and returns. The `fn_signature_unresolved` helper follows signature incompleteness. Different owned roots can still expose conflicting views of a shared type or declaration type.

The tables below are the Appendix A base contract. `E!` and `E?` are owned entities with required or optional location support; `E` is query-only, `P` is a path, `S` a string, `N` a name constant, `I` an integer and `L` a literal value. The owner-context contract in [the implementation specification](../specs/lintai-owner-context-implementation.md) defines populations and cardinalities.

For each selected file, lintai finds the nearest ancestor named exactly `tsconfig.json`, stopping at the workspace root. It selects that config when its original parsed roots include the file; otherwise it traverses existing project references depth first in resolver order, with cycle protection, and selects the first matching root, falling back to the nearest config. Missing references are skipped and tracked; a malformed existing config reached during selection is an error. With no nearest config it uses the initial synthetic program. Exact source roots are added after ownership selection. In `tsconfig` mode a file absent from its selected program is excluded; `walk` mode prepares a synthetic fallback for it. The compiler owner is fixed before collection. Calls resolve in the caller's owner and a function's signature comes from its own owner. Derived types and declarations retain the requesting root's context; shared canonical IDs can therefore have real `/conflict` type evidence.

`module_config` describes original root membership for eligible modules, using the union of nearest configs and their reference closures across all selected candidates. It does not mean import visibility. `module_owner_config` identifies the effective real owner; no row means a synthetic owner. `module_multi_config` is a conservative overlap test, not evidence of semantic disagreement. Config values use one normalized representation: workspace-relative paths inside the workspace and normalized absolute paths outside it, with the same filesystem case and slash policy across ownership, adjustments, source entries and scope. This supports joins from `module_owner_config` to ordinary `config_adjusted`, and from `source_entry_tsconfig` to correspondence-only `source_config_adjusted`. Scope output shows selected and effective owners and all known root configs for each candidate.

Source correspondence is a separate domain: automatic declaration maps use parser recovery, while configured source links use their own planned compiler contexts. `source_endpoint` describes checked and source endpoints, while ordinary `declaration` and `location` rows remain rooted in ordinary collection. Source-only endpoints can have optional reporting anchors but no queryable `location` row. Source links and declaration maps cannot change ordinary facts or ordinary support when ordinary inputs are unchanged. Full correspondence is gathered when any correspondence relation is demanded, then the requested subset is projected. An explicitly configured links document is validated on the first nonempty collection even when correspondence is not demanded.

The correspondence partition consists of `declaration_source_candidate`, `declaration_source`, `declaration_source_outcome`, all `source_entry*` and `source_binding*` relations, `source_endpoint`, `source_endpoint_incomplete` and `source_config_adjusted`. All other bases, including `declaration*`, `location`, `ambient_source` and `config_adjusted`, are ordinary. Endpoint metadata is published only for IDs referenced by retained `source_binding_checked_decl` and `source_binding_source_decl` rows, either declaration position in retained `declaration_source_candidate` and `declaration_source` rows, or checked declaration IDs in retained `declaration_source_outcome` rows. The whole metadata tuple is chosen deterministically; `/unsupported` or `/conflict` remains explicit. An endpoint shared by both domains keeps its ordinary reporting support, including an explicit null tracking value. Config values are paths, not entities, and have no reporting anchors.

The `declaration_fn` relation is a direct link to a retained implementation. Its absence does not establish that an implementation does not exist. Overload declarations remain distinct. Each collected function has at most one whole signature, including its parameter marks and return. `fn_signature_unresolved` is a helper derived from `fn_signature` and `signature_incomplete`; request its bases when using `facts --relation`.

`declaration_initializer_fn` links a `const` variable declaration to the function that is its direct initializer. Unlike `declaration_fn`, its population is closed: a variable declaration in a primary file that can hold a function has a link or `declaration_initializer_fn_incomplete` evidence. To find calls to an exported arrow function, join `ts.call_declaration(Site, D)`, `ts.declaration_fn(D, Fn)` and `ts.declaration_initializer_fn(Variable, Fn)`. When the variable has a type annotation, `call_declaration` selects the signature in the annotation, so also join `ts.call_edge(Site, Fn)` and `ts.declaration_initializer_fn(Variable, Fn)`.

### A.1 Source identity and lexical evidence

| Predicate | Ordered arguments | Meaning |
|---|---|---|
| `ts.module/1` | `Module:E!` | One entity per selected primary file. |
| `ts.module_path/2` | `Module:E!, File:P` | The primary module’s canonical file path. |
| `ts.module_config/2` | `Module:E!, Config:P` | Original root membership in the bounded ordinary config inventory. |
| `ts.module_owner_config/2` | `Module:E!, Config:P` | Effective real config owner; absent for synthetic ownership. |
| `ts.fn/3` | `Fn:E!, File:P, Name:S` | Collected implementation/ownership function in a primary file; display name is not identity. |
| `ts.fn_kind/2` | `Fn:E!, Kind:N` | One syntax kind: /function, /function_expression, /arrow_function, /method, /constructor, /get_accessor or /set_accessor. |
| `ts.fn_container/2` | `Fn:E!, Name:S` | Known containing class/object display name; absent when unnamed. |
| `ts.fn_exported/1` | `Fn:E!` | Syntactically exported collected function. |
| `ts.fn_async/1` | `Fn:E!` | Function has the async modifier; this is not a statement about every promise-returning function. |
| `ts.fn_owner/2` | `Fn:E!, Owner:E!` | Unique representable lexical/execution owner of the function's creation: collected function or primary module. Same attribution as `site_owner`. |
| `ts.fn_attribution_unsupported/2` | `Fn:E!, Reason:N` | No representable owner for the function's creation; /instance_construction or /unsupported_context. |
| `ts.site/2` | `Site:E!, File:P` | Primary syntax-event population defined in section 7.2, including type assertion expressions and call arguments. |
| `ts.site_owner/2` | `Site:E!, Owner:E!` | Unique representable lexical/execution owner: collected function or primary module. |
| `ts.site_attribution_unsupported/2` | `Site:E!, Reason:N` | No representable owner; /instance_construction or /unsupported_context. |
| `ts.suspension_site/2` | `Site:E!, Kind:N` | Ordinary /await, /for_await or /await_using syntax; not proof of execution. |
| `ts.meta_access/2` | `Site:E!, AccessPath:S` | Observed import.meta member-access path. |
| `ts.ambient_source/2` | `Source:N, Capability:N` | Registered ambient-source/capability pair, independent of observed use. |
| `ts.ambient_use/3` | `Site:E!, Source:N, Capability:N` | Use matching a registered ambient source. File/owner are obtained from source-site relations. |
| `ts.ambient_key/2` | `Site:E!, Key:S` | Static key used by an ambient read/write. |
| `ts.ambient_dynamic/1` | `Site:E!` | Ambient key is dynamic or the relevant ambient object escapes. |
| `ts.ambient_write/1` | `Site:E!` | Ambient use assigns to or deletes a keyed member. |
| `ts.global_ref/2` | `Site:E!, Name:S` | Value reference to the resolved global binding; same-spelled local variables do not qualify. |
| `ts.module_directive/2` | `Site:E!, Text:S` | Directive-prologue string in a primary module; no quotation marks in Text. |
| `ts.module_parse_error/2` | `Site:E!, Message:S` | First syntax diagnostic for a primary file. Other source facts can be incomplete while it exists. |
| `ts.config_adjusted/3` | `Config:P, Option:S, Action:N` | Option adaptation for ordinary planned contexts only; /removed, /rewritten or /replaced. |

### A.2 Imports and source type references

| Predicate | Ordered arguments | Meaning |
|---|---|---|
| `ts.import_edge/4` | `Site:E!, From:P, To:S, Specifier:S` | String-literal module reference. From is source path; To is resolved workspace path for internal edges, otherwise specifier/origin data. To is never a module entity ID. |
| `ts.import_form/2` | `Site:E!, Form:N` | /static, /reexport, /dynamic, /require, /import_equals or /import_type. |
| `ts.import_internal/1` | `Site:E!` | Resolves to a workspace file outside node_modules; target need not be a primary module. |
| `ts.import_unresolved/1` | `Site:E!` | No resolved file or declared module under an observed context; not a missing collection result. |
| `ts.import_package/2` | `Site:E!, Package:S` | Resolved physical package name, including workspace packages when applicable; ambient module declarations use `import_ambient`. |
| `ts.import_ambient/2` | `Site:E!, Module:S` | Declared ambient module name when no physical file resolves the import; wildcard declarations use the declared pattern. An `/ambient_module` `external_call` uses the target declaration's module, which can differ when the imported module re-exports the target, so a name join can miss calls. |
| `ts.import_ambient_origin/3` | `Site:E!, OriginKind:N, Origin:S` | Declaring file or package of an ambient module. OriginKind is `/lib`, `/package`, `/declaration_file` or `/source_file`; augmentation can produce multiple rows. |
| `ts.import_type_only/1` | `Site:E!` | Reference is exclusively type-oriented under the defined syntax classification. |
| `ts.import_retained/1` | `Site:E!` | All-type named bindings whose statement is retained as a runtime load by verbatimModuleSyntax. |
| `ts.import_symbol/3` | `Site:E!, Name:S, Kind:N` | Introduced binding; Kind is /default, /namespace or /named. Side-effect imports have no binding rows. |
| `ts.import_symbol_type_only/2` | `Site:E!, Name:S` | Named binding uses the type modifier. |
| `ts.import_opaque/1` | `Site:E!` | Dynamic import/require with a nonliteral specifier; no invented resolved edge. |
| `ts.type_ref/2` | `Site:E!, Name:S` | Supported source type-reference syntax; not the expanded type graph. |
| `ts.type_ref_target/2` | `Site:E!, TargetFile:P` | Known workspace file declaring the referenced type. |

For imports resolved into `node_modules` (below the workspace root, or anywhere in a path outside it), `import_package` uses the directory name from the resolved path, the original path for a followed symlink, or the physical target path when a workspace symlink points into `node_modules`. This includes `tsconfig` paths aliases and preserves npm alias names when the compiler's file path keeps the alias directory. `import_internal` classifies the resolved target by its physical path regardless of `preserveSymlinks`, so a linked workspace target can have both `import_internal` and `import_package` evidence. Package names under `@types` are normalized to the underlying package name unless the import itself starts with `@types/`. A nonexternal source outside the workspace with no `node_modules` path has no package, internal, ambient or unresolved classification, even if the resolution carries a package ID. Ambient imports, including `node:*` modules resolved through declarations, have their own module name and declaring origins rather than an `import_package` row.

### A.3 Invocation, provenance and function-value evidence

| Predicate | Ordered arguments | Meaning |
|---|---|---|
| `ts.call_site/1` | `Site:E!` | Every supported primary call/new/tagged-template invocation; does not include an argument merely because it is callable. |
| `ts.call_edge/2` | `Site:E!, Callee:E!` | Observed call to a collected implementation. Caller is site_owner, not part of this row. |
| `ts.external_call/4` | `Site:E!, OriginKind:N, Origin:S, Name:S` | Observed external declared target; origin kinds are defined in section 9.1. |
| `ts.call_unresolved/1` | `Site:E!` | An observed invocation cannot be followed to a retained implementation or supported external target. |
| `ts.call_declaration/2` | `Site:E!, Declaration:E?` | Concrete signature declaration selected by a checked context, independent of runtime implementation resolution. |
| `ts.call_declaration_incomplete/2` | `Site:E!, Reason:N` | Selected declaration/member evidence is /unresolved, /synthetic or /unsupported. |
| `ts.call_arg/3` | `Site:E!, Position:I, Arg:E!` | Argument at a known 0-based argument position of a call site. Arg is the syntax of the argument, with its own site. Positions at and after a spread argument are not published. |
| `ts.call_args_incomplete/2` | `Site:E!, Reason:N` | The argument list is not fully represented: /spread (a spread argument exists) or /unsupported (tagged template). |
| `ts.param_ref/3` | `Site:E!, Fn:E!, Position:I` | The argument at Site, without parentheses and type-only wrappers, is a plain identifier bound to the parameter at Position of collected function Fn. A binding, not a value claim; see `param_assigned`. |
| `ts.param_ref_unsupported/2` | `Site:E!, Reason:N` | The argument is a plain identifier that can hold a parameter value, but lintai does not track it: /alias, /destructured, /unresolved or /unsupported. |
| `ts.param_assigned/2` | `Fn:E!, Position:I` | The parameter at Position of Fn is the target of an assignment somewhere in its file, including from nested functions, its name is bound again by another parameter or a body-level function declaration, or Fn (or a nested function) contains a direct `eval` call or `with` statement. |
| `ts.declaration_member/3` | `Declaration:E?, OwnerDeclaration:E?, Name:S` | Supported lexical named member and declaring owner, including a direct member of a type alias whose right side is an object literal type (parentheses allowed). Nested literals and union or intersection constituents do not acquire the alias as owner. Check `ts.call_declaration_incomplete` before relying on a missing association. This is not a claim about the receiver’s runtime implementation. |
| `ts.fn_ref/2` | `Site:E!, Target:E!` | Collected function used as a value. It is not necessarily invoked. Owner comes from site_owner. |
| `ts.fn_value_escape/2` | `Site:E!, Kind:N` | Supported direct function-valued argument to external/unresolved invocation; only /argument exists. |
| `ts.fn_value_escape_target/2` | `Site:E!, Target:E!` | Definite collected implementation identified in a transfer observation. |
| `ts.fn_value_escape_unknown/1` | `Site:E!` | At least one transfer observation could not establish a definite collected implementation. |
| `ts.param_call/3` | `Site:E!, Fn:E!, Index:I` | Unresolved invocation whose callee is eligible parameter Index of Fn. The site keeps its `call_unresolved` row. Index excludes a `this` parameter. |
| `ts.param_escape/3` | `Site:E!, Fn:E!, Index:I` | Function-valued argument transfer (`fn_value_escape`) whose value is eligible parameter Index of Fn. |
| `ts.call_arg_fn/3` | `Site:E!, Index:I, Ref:E!` | At `call_edge` Site, runtime argument Index is a definite collected function. Ref is the `fn_ref` site of that argument, with the attribution of Site. |
| `ts.call_arg_param/4` | `Site:E!, Index:I, Fn:E!, ParamIndex:I` | At `call_edge` Site, runtime argument Index is eligible parameter ParamIndex of Fn, which encloses the call. |
| `ts.call_arg_none/2` | `Site:E!, Index:I` | At `call_edge` Site, runtime argument Index is absent, `null`, `void <expression>` or the global `undefined`. |

Runtime call resolution does not follow interprocedural return values or perform points-to analysis. For example, given a factory `make()` that returns an object containing a closure, both `const { a } = make(); a();` and `const h = make(); h.a();` leave the calls to `a` unresolved and emit `ts.call_unresolved`. `ts.calls_or_refs_reach` can still traverse `ts.fn_ref` edges for closures created or referenced inside `make()`; reachability through a reference does not prove that a closure runs. `call_arg`, `param_ref` and `fn_owner` are syntactic and lexical evidence. They do not follow values through variables, properties, returns or calls. A nested function is not proof of execution.

A parameter is eligible when it is a plain identifier with no default value, is not a rest or `this` parameter, is not rebound by another parameter or a body-level function declaration, and its function and nested functions do not assign it, use `arguments` or `with`, or call `eval`. A parameter used inside a nested closure is eligible only when every closure between the use and the parameter's function is a function literal that is invoked or passed as an argument where it is created. A method of a returned object therefore keeps only its `call_unresolved` row. Calls through a property of a parameter (`opts.onDone()`), through `.call`, `.apply` or `.bind`, with `new` or as a tag have no `param_call` row.

Argument rows describe each fixed parameter slot of the `call_edge` target, before any rest parameter. A slot with a default value, a slot at or after a spread argument, and an argument that is not one of the three forms above have no row. Tagged template calls have no argument rows.

Use `ts.param_ref` (with `ts.call_arg`) for general argument-binding rules across any call site, including external and unresolved calls; `ts.param_ref` records the lexical identifier binding without filtering out reassigned parameters, defaults, rest parameters, or escaped closures, so join `ts.param_assigned` (and `ts.param_ref_unsupported` / `ts.call_args_incomplete`) when the rule needs sound value claims. Use `ts.call_arg_param` (with `ts.param_call`, `ts.param_escape`, `ts.call_arg_fn`, and `ts.call_arg_none`) for callback-binding rules at `ts.call_edge` sites: `ts.call_arg_param` is pre-filtered for parameter eligibility and same-invocation closure sharing.

> If `good()` calls `apply(pure)` and `bad()` calls `apply(Date.now)`, the unknown argument affects `bad`, not `good`. A forwarded parameter transfers the obligation to its caller. `apply` itself remains conditional.

`ts.call_declaration` joined with `ts.declaration_fn` describes declaration provenance, not sound runtime target resolution. A conditional return can cause the checker to select only one branch, and the declaration cannot account for mutation of an object's properties after it is created.

### A.4 Function-signature observations

| Predicate | Ordered arguments | Meaning |
|---|---|---|
| `ts.fn_signature/2` | `Fn:E!, Signature:E!` | Whole observed signature belonging to that collected function. |
| `ts.signature_arity/2` | `Signature:E!, Count:I` | Number of parameter slots, including unresolved slots. |
| `ts.signature_param/3` | `Signature:E!, Position:I, Type:E?` | Known parameter type at a slot in that signature observation. |
| `ts.signature_param_optional/2` | `Signature:E!, Position:I` | The slot is known optional in that observation. |
| `ts.signature_param_rest/2` | `Signature:E!, Position:I` | The slot is known to be a rest parameter. |
| `ts.signature_returns/2` | `Signature:E!, Type:E?` | Known return type of that observation. |
| `ts.signature_complete/1` | `Signature:E!` | All signature slots, marks and return were established; structural type completeness is separate. |
| `ts.signature_incomplete/2` | `Signature:E!, Reason:N` | Whole observation is /unresolved; never coexists with signature_complete for the same ID. |
| `ts.fn_signature_omitted/1` | `Fn:E!` | Fixed ownership-only omission policy, not selective-work omission. |

### A.5 Structural type facts

| Predicate | Ordered arguments | Meaning |
|---|---|---|
| `ts.type_kind/2` | `Type:E?, Kind:N` | Exactly one kind per published type; vocabulary follows section 7.4 and the list after this inventory. |
| `ts.type_named/3` | `Type:E?, Origin:S, Name:S` | Named type metadata; arguments and declaration identity distinguish instantiations. Text is not an identity key by itself. |
| `ts.type_origin_kind/2` | `Type:E?, Kind:N` | /lib, /package, /ambient_module, /declaration_file or /source_file. |
| `ts.type_arg/3` | `Type:E?, Position:I, Argument:E?` | Named type argument or tuple element. Does not include the checker’s synthetic this argument. |
| `ts.type_arg_optional/2` | `Type:E?, Position:I` | Optional tuple element. |
| `ts.type_arg_rest/2` | `Type:E?, Position:I` | Rest tuple element. |
| `ts.type_readonly/1` | `Type:E?` | Readonly tuple; a readonly array is represented by its named library type. |
| `ts.type_member/2` | `Type:E?, Member:E?` | Unordered union/intersection membership. |
| `ts.type_literal/3` | `Type:E?, Kind:N, Value:L` | Literal kind /string, /number, /bigint or /boolean plus payload. A bigint decimal string is not confused with an ordinary string literal. |
| `ts.type_param_name/2` | `Type:E?, Name:S` | Descriptive type-parameter name; declaration identity distinguishes parameters. |
| `ts.type_prop/3` | `Type:E?, Name:S, PropertyType:E?` | Property of an anonymous object type, a supported mapped type, or of a class or interface with no type parameters or arguments whose declarations are all in workspace source. Method properties are listed for anonymous and supported mapped object types; omitted members are marked in type_incomplete. |
| `ts.type_prop_optional/2` | `Type:E?, Name:S` | Known optional property in represented structure. |
| `ts.type_prop_readonly/2` | `Type:E?, Name:S` | Known readonly property in represented structure. |
| `ts.type_prop_visibility/3` | `Type:E?, Name:S, Visibility:N` | Visibility of a non-public class property in represented structure: /private or /protected. Absent for public properties and interface or anonymous object properties. |
| `ts.type_sig_param/3` | `Type:E?, Position:I, ParameterType:E?` | Parameter of a represented structural /function type, not a function-declaration signature observation. |
| `ts.type_sig_param_optional/2` | `Type:E?, Position:I` | Known optional structural function-type parameter. |
| `ts.type_sig_param_rest/2` | `Type:E?, Position:I` | Known rest structural function-type parameter. |
| `ts.type_sig_returns/2` | `Type:E?, ReturnType:E?` | Return of a represented structural /function type. A function type marked /conflict in `ts.type_incomplete` may have no return row. |
| `ts.type_incomplete/2` | `Type:E?, Reason:N` | /truncated, /unsupported, /signatures, /constraint, /conflict, /members_omitted, /methods_omitted, /external_members or /unresolved. A class or interface has at most one of the three member-omission reasons; see below. |
| `ts.type_display/2` | `Type:E?, Text:S` | Canonical presentation candidate under section 7.4; not a supported semantic matcher. |

Origin kinds classify a file by its resolved physical path. A `node_modules` segment counts only below the workspace root (or anywhere in a path outside it). A link to a workspace package's source is `/source_file` with its physical workspace path, regardless of `preserveSymlinks`. A package name comes from the compiler's `node_modules` path before lintai resolves symlinks (falling back to the resolved physical path if needed); this preserves npm alias directories and `preserveSymlinks` links, while pnpm symlinks followed by TypeScript report the resolved `node_modules` package directory name.

Mapped types can expose properties only when declared in workspace source or the default library. The checker must identify an object or intersection with no unresolved bases as the source of the `keyof` domain. This includes homomorphic mappings such as `Partial<A>` and utilities such as `Pick` and `Omit`. The checker supplies effective property types, optionality and readonly status after substitution. For example, `Pick<Partial<A>, "save">` preserves optionality and `Required<Partial<A>>` removes it.

Dependency mappings, `Record` and literal-key mappings yield `/unsupported`. Expansion requires 1–128 string or number literal keys and a matching property count. Deferred or open domains, symbol keys and key remapping are unsupported. A checker error can instead give `/unresolved`. An oversized key union on an otherwise eligible mapping yields `/truncated` with no partial list. The cap limits emitted members per mapping, not checker resolution time. Expansion can also push an enclosing type past the 16-level depth bound and make it `/truncated`.

Property types have their own kind and completeness. A type parameter remains `/type_param` and `keyof T` for an unresolved generic parameter remains `/other` with `/unsupported`. Only interpret a missing optional flag as required for a listed property. Before inferring absence, require a complete object and check `ts.type_incomplete` separately for every type traversed. One limit remains when a key argument comes from another type. In `Pick<Good, keyof Bad>`, the checker can silently drop keys from an unresolved base of `Bad` before extraction, even when `Good` is complete.

A class or interface type gets `ts.type_prop` rows when it has no type parameters of its own or from an enclosing declaration, it is not specialized with type arguments (including the checker's implicit `this` argument), it is not an enum, and every declaration of its symbol is in a workspace source file. A declaration in the default library, in a dependency, in a declaration file, or inside a `declare module` or `declare global` block prevents expansion. File ownership is decided after resolving symlinks, so a dependency link to a workspace package's source counts as workspace source. The rows list instance data properties and accessors, including `private`, `protected`, optional and `readonly` members, with inherited members from base types; non-public class members also get `ts.type_prop_visibility` with `/private` or `/protected`. If the type or any class or interface that it inherits from (directly, through a type reference, through an intersection, or through a mapped type or type alias) has an `extends` clause whose base does not resolve, the resolved properties are still listed and `/members_omitted` is recorded. Methods, static members and members with private (`#name`) or `unique symbol` names are not listed for these types. Anonymous object types still list method properties. A type alias that the checker erases is classified under the name of its target; an alias that the checker keeps is named after the alias and classified from its target.

A class or interface type has at most one of these `ts.type_incomplete` reasons:

| Reason | Meaning |
|---|---|
| `/methods_omitted` | An expanded type omitted methods, but no data properties or accessors. A type with only methods has no property rows. |
| `/members_omitted` | The type omitted a data property or accessor, inherited from an unresolved base, or its members are not listed and not every declaration is in the default library or a dependency. This covers generic workspace types, workspace declaration files, augmented types, unresolved base chains and private-name fields. |
| `/external_members` | Members are not listed, and every declaration is in the default library or a dependency file. This describes origin, not completeness: a dependency interface can inherit a workspace property through a workspace augmentation of its base. |

`/unresolved` marks an error type that the checker could not resolve (a missing name, module or member). It has kind `/other`, no structure, and display `unresolved`. Every unresolved type shares one type ID, distinct from `/any`.

`/signatures` is independent of these reasons. A truncated type keeps `/members_omitted` or `/external_members` beside `/truncated`. Observations that disagree merge to `/conflict` alone, with no property rows.

#### Known limits of the type relations

- Generic classes and interfaces stay unlisted. In `interface Envelope<T> { approval: Approved; payload: T }`, `Envelope<string>` keeps `/members_omitted`, so a strict rule reports "cannot tell" for it.
- Per-type cost is not bounded. The rules above bound which types are expanded, not the cost of one type. A single declared property with a very large mapped or conditional type can still be slow to key.
- `type_contains` is slower on type-heavy code, because expanded types make the graph denser.

### A.6 Declaration metadata and optional evidence

| Predicate | Ordered arguments | Meaning |
|---|---|---|
| `ts.declaration/3` | `Declaration:E?, Name:S, Kind:N` | Ordinary declaration metadata in the initiating root context, with one canonical whole observation. |
| `ts.declaration_origin/3` | `Declaration:E?, OriginKind:N, Origin:S` | Descriptive origin; never substitutes an assumed source path for a checked declaration. |
| `ts.declaration_metadata_incomplete/2` | `Declaration:E?, Reason:N` | Identity-associated metadata is /unsupported or /conflict; no type/map claim. |
| `ts.declaration_type_subject/2` | `Declaration:E?, Space:N` | Attempted exported-declaration type domain; /type or /value. |
| `ts.declaration_type/3` | `Declaration:E?, Space:N, Type:E?` | Known type association for a declaration-type subject. |
| `ts.declaration_type_incomplete/3` | `Declaration:E?, Space:N, Reason:N` | Subject-specific /unresolved, /unsupported or /conflict evidence. |
| `ts.declaration_fn/2` | `Declaration:E?, Fn:E!` | Observed direct correspondence to a collected implementation. |
| `ts.declaration_initializer_fn/2` | `Declaration:E?, Fn:E!` | Variable declaration in a primary file whose binding is `const`-like and whose initializer, without parentheses and `satisfies`, is the collected function Fn. |
| `ts.declaration_initializer_fn_incomplete/2` | `Declaration:E?, Reason:N` | Variable declaration in a primary file that can hold a function value that is not linked: /call, /reference, /assertion, /mutable or /unsupported. |

### A.7 Export evidence

| Predicate | Ordered arguments | Meaning |
|---|---|---|
| `ts.module_export/4` | `Export:E!, Module:E!, Name:S, Space:N` | Public binding of a primary module in /type or /value space; module is an entity, not a path. |
| `ts.export_target/2` | `Export:E!, Declaration:E?` | Known endpoint of a binding; overload/merged endpoints form a set, not pairwise identities. |
| `ts.export_via/2` | `Export:E!, Site:E?` | Syntax site contributing to the binding; a dependency site can have a physical location without being primary. |
| `ts.export_reexport/5` | `Export:E!, Site:E?, SourceModule:P, SourceName:S, Space:N` | Immediate binding-specific re-export. SourceModule remains canonical path data; `*` marks star/namespace names. |
| `ts.export_incomplete/2` | `Export:E!, Reason:N` | Binding target evidence is /unresolved, /unsupported or /conflict; known positives remain. |
| `ts.module_exports_incomplete/2` | `Module:E!, Reason:N` | Public-name inventory is /unresolved or /unsupported; propagates through wildcard-export dependencies. |

### A.8 Source correspondence

| Predicate | Ordered arguments | Meaning |
|---|---|---|
| `ts.declaration_source_candidate/3` | `Checked:E?, Source:E?, Method:N` | Validated map candidate; /declaration_map. Ambiguity retains candidates. |
| `ts.declaration_source/3` | `Checked:E?, Source:E?, Method:N` | Unique nonconflicting precise map link; identities stay distinct. |
| `ts.declaration_source_outcome/2` | `Checked:E?, Outcome:N` | Terminal failed/uncertain requested map attempt; outcome vocabulary follows below. |
| `ts.source_endpoint/5` | `Declaration:E?, Name:S, Kind:N, OriginKind:N, Origin:S` | Whole metadata for a retained correspondence endpoint. |
| `ts.source_endpoint_incomplete/2` | `Declaration:E?, Reason:N` | Endpoint metadata is /unsupported or /conflict. |
| `ts.source_config_adjusted/3` | `Config:P, Option:S, Action:N` | Source-correspondence context adaptation: /removed, /rewritten or /replaced. |
| `ts.source_entry/3` | `Entry:E, CheckedEntry:P, SourceEntry:P` | Validated configured source-links entry. No fabricated source range for this configuration entity. |
| `ts.source_entry_tsconfig/2` | `Entry:E, Config:P` | Explicit source configuration chosen for the entry. |
| `ts.source_entry_applied/1` | `Entry:E` | The checked entry matched an analyzed compiler input and its binding attempts were considered. |
| `ts.source_entry_unapplied/1` | `Entry:E` | The valid checked entry matched no analyzed compiler input; exactly one applied/unapplied state after reconciliation. |
| `ts.source_entry_incomplete/2` | `Entry:E, Reason:N` | Optional source program/inventory is /unresolved or /unsupported. |
| `ts.source_binding_attempt/5` | `Binding:E, Entry:E, CheckedFile:P, Name:S, Space:N` | Attempt to associate a checked public binding, in /type or /value space. |
| `ts.source_binding/5` | `Binding:E, SourceFile:P, SourceName:S, Space:N, Method:N` | Configured binding correspondence by /source_entry; does not assert declaration identity or build freshness. |
| `ts.source_binding_checked_decl/2` | `Binding:E, Declaration:E?` | Member of the independently observed checked declaration set. |
| `ts.source_binding_source_decl/2` | `Binding:E, Declaration:E?` | Member of the independently observed source declaration set. |
| `ts.source_binding_incomplete/2` | `Binding:E, Reason:N` | Association is /unresolved, /unsupported or /conflict; positives do not erase uncertainty. |

### A.9 Explicit location queries

| Predicate | Ordered arguments | Meaning |
|---|---|---|
| `ts.location/6` | `Entity:E!, File:P, StartLine:I, StartColumn:I, EndLine:I, EndColumn:I` | Physically locatable ordinary entities in the full configured TypeScript domain. Source-only correspondence endpoints use independent optional anchors, not this relation. No implicit request during reporting. |

### A.10 Type assertions

| Predicate | Ordered arguments | Meaning |
|---|---|---|
| `ts.type_assertion/2` | `Site:E!, Form:N` | One row per assertion expression in a primary file. Form is /as, /angle_bracket, /non_null, /satisfies, /jsdoc_type or /jsdoc_satisfies. |
| `ts.type_assertion_const/1` | `Site:E!` | The assertion is a const assertion (`as const`, `<const>`, JSDoc `@type {const}`). It has no type rows. |
| `ts.type_assertion_target/2` | `Site:E!, Type:E?` | Known asserted type: the written type, the `satisfies` constraint, or the non-null result type. |
| `ts.type_assertion_source/2` | `Site:E!, Type:E?` | Known type of the operand at that location, before the assertion. |
| `ts.type_assertion_operand/2` | `Site:E!, Inner:E!` | The operand of Site, after parentheses are removed, is the assertion site Inner. |

An assertion is `x as T`, `<T>x`, `x!`, `x satisfies T`, or a JSDoc `@type` or `@satisfies` cast in a JavaScript file. A declaration annotation such as `/** @type {T} */ const x = y;` is not an assertion. A JSDoc cast is located at the range of its operand. Its site ID is still distinct from the operand's site ID. Target and source rows join the `ts.type_*` graph by type ID. An unresolved target or source is published as the shared `/other` type entity with `ts.type_incomplete(T, /unresolved)` (and display `unresolved`), never `/any`; rules can check `ts.type_reaches_unresolved(T)`. When the checker returns no type for a part, that target or source row is omitted. Structural limits of a target or source type are in `ts.type_incomplete`. The operand link does not follow variables: in `const u = x as unknown; u as T` the two assertions have no `ts.type_assertion_operand` row.

Types are rooted in function-signature observations, exported-declaration type subjects and type assertion targets and sources. Structural limits appear in `ts.type_incomplete`; display text is for review, not semantic matching. Declaration metadata, declaration-type associations, direct function links and source-map outcomes have separate uncertainty relations. Source associations preserve checked and source identities rather than asserting build freshness.

## Prelude and caveats

These helpers derive from base facts and inherit their reporting support. Except for the unbound-call helpers, they do not turn unknown callback transfer into an unresolved invocation.

| Helper | Meaning |
|---|---|
| `ts.module_multi_config(Module)` | The module is an original root of two known inventory configs. |
| `ts.fn_signature_unresolved(Fn)` | Its signature has incomplete evidence. |
| `ts.site_in_fn(Site, Fn)` | `site_owner` whose owner is in `fn`. |
| `ts.site_at_module(Site, Module)` | `site_owner` whose owner is in `module`. |
| `ts.site_attribution_unknown(Site)` | Has a `site_attribution_unsupported` reason. |
| `ts.fn_within(Inner, Outer)` | Inner is Outer or is created inside Outer, directly or through other functions; the chain stops at a module owner and at unsupported attribution. |
| `ts.site_within_fn(Site, Fn)` | Fn owns Site, or owns a function that owns Site, at any depth. Lexical, not proof of execution. |
| `ts.fn_awaits(Fn)` | Function owns an ordinary `/await` site. |
| `ts.fn_suspends(Fn)` | Function owns any supported suspension kind. |
| `ts.module_has_suspension(File)` | File contains a suspension site at any ownership scope. |
| `ts.import_has_symbols(Imp)` | Import has at least one introduced binding. |
| `ts.import_runtime(Imp)` | Non-type-only side-effect/no-binding load, a value binding, or a retained all-type statement. |
| `ts.import_classified(Site)` | Import has `import_internal`, `import_unresolved`, `import_package` or `import_ambient` evidence. Unresolved imports are classified and must be checked separately by a fail-closed rule. |
| `ts.module_imports(From, To)` | Runtime source/target path-or-specifier pairs from import evidence; these arguments are data, not IDs. |
| `ts.imports_reach(From, To)` | One-or-more-step transitive closure of `module_imports`. |
| `ts.export_from(Site, SourceModule, Name)` | Immediate source-side path and name from a binding-specific re-export. |
| `ts.calls(Owner, Callee)` | `site_owner(Site, Owner)` joined with `call_edge(Site, Callee)`. |
| `ts.references(Owner, Target)` | `site_owner(Site, Owner)` joined with `fn_ref(Site, Target)`. |
| `ts.calls_reach(Owner, Callee)` | One-or-more-step closure of `calls`. |
| `ts.calls_or_refs_reach(Owner, Target)` | One-or-more-step closure of the union of calls and function-value references. |
| `ts.owner_uses_ambient(Owner, Source)` | Direct ambient use with a represented site owner. Owner may be a function or module. |
| `ts.owner_reaches_ambient(Owner, Source)` | Direct use or propagation backward over calls only. |
| `ts.owner_reaches_ambient_strict(Owner, Source)` | Direct use or propagation backward over calls and function-value references. |
| `ts.module_uses_ambient(File, Source)` | An ambient site in that file, including sites with unsupported attribution. |
| `ts.module_reaches_ambient(File, Source)` | Direct file use or propagation backward over runtime module imports. |
| `ts.owner_has_unresolved_call(Owner)` | Owner of an actual unresolved invocation, not of a callback event alone. |
| `ts.owner_reaches_unresolved(Owner)` | Direct unresolved invocation or propagation backward over calls and references. |
| `ts.module_has_unresolved_call(File)` | File of an unresolved invocation, using `site`, not the broad `location` relation. |
| `ts.call_arg_bound(Site, Index)` | Argument Index at Site has a `call_arg_fn`, `call_arg_param` or `call_arg_none` row. |
| `ts.param_call_site(Site)` | Site has a `param_call` row. |
| `ts.param_escape_site(Site)` | Site has a `param_escape` row. |
| `ts.param_obligation(Owner, Fn, Index)` | Running Owner, within an invocation of Fn, may call whatever was passed to Fn as argument Index. It comes from a parameter call or transfer, propagates through calls and references to closures nested in Fn, and moves to a caller that forwards its own parameter. |
| `ts.owner_has_unbound_call(Owner)` | Owner contains an invocation or transfer whose function cannot be established: an unresolved call that is not a parameter call; an unknown function-value transfer that is not a parameter transfer; a call that leaves an obligated argument unbound; a call or reference to a closure carrying Fn's obligation from outside Fn; or any value use of a function with its own obligation, including passing it as a callback and a function referencing itself. |
| `ts.owner_reaches_unbound_call(Owner)` | `owner_has_unbound_call` or propagation backward over calls and references. |
| `ts.owner_has_param_obligation(Owner)` | Owner has a `param_obligation`: its result depends on an argument. |
| `ts.owner_calls_package(Owner, Package)` | Direct external invocation with origin kind `/package` and a represented owner. |
| `ts.module_calls_package(File, Package)` | File of a direct `/package` external invocation. |
| `ts.type_child(Type, Child)` | Union of represented type argument/member/property/function-signature child edges. |
| `ts.type_prop_hidden(Type, Name)` | Property `Name` on `Type` has a `type_prop_visibility` row (`/private` or `/protected`). |
| `ts.type_child_public(Type, Child)` | Like `type_child`, but skips class properties recorded in `type_prop_visibility` (`/private` and `/protected`). |
| `ts.type_contains(Type, Inner)` | One-or-more-step closure of type_child; respects the producer's explicit structural limits. |
| `ts.type_reaches_incomplete(Type)` | The type itself or a represented descendant has type-incomplete evidence. |
| `ts.type_contents_unknown(Type)` | The type has a `type_incomplete` reason other than `/methods_omitted`. |
| `ts.type_reaches_unknown_contents(Type)` | The type itself or a represented descendant has `type_contents_unknown`: some reachable type might hold a value that the type graph does not show. |
| `ts.type_reaches_unresolved(Type)` | The type itself or a represented descendant has `type_incomplete(T, /unresolved)`. |
| `ts.type_assertion_cast(Site)` | Non-const `/as`, `/angle_bracket` or `/jsdoc_type` assertion: the forms that replace the operand type with a written type without an assignability check. |
| `ts.type_is_promise(Type)` | Named `Promise` with origin kind `/lib`, not a same-spelled ambient module/type. |
| `ts.signature_returns_awaited(Signature, Type)` | One library-Promise layer removed from that signature's return, otherwise that return itself. |


All-pairs closures may be quadratic; target-oriented helpers propagate backward instead.

A strict rule that asks whether a parameter type `P` holds a value of type `X` reports a finding when `ts.type_contains(P, X)` holds, and reports "cannot tell" when `ts.type_reaches_unknown_contents(P)` holds and `ts.type_contains(P, X)` does not. A positive match takes precedence: `Approved[]` reaches `Approved` through its type argument although the members of `Array` are external. The predicate interprets recorded omissions; it does not certify that the checker models every TypeScript construct. `type_reaches_incomplete` still counts every reason.

`owner_reaches_unbound_call` is the per-caller form of `owner_reaches_unresolved`. A parameter call is unresolved inside its function, but a caller that binds the argument at a `call_edge` does not inherit it: the binding guarantees an `fn_ref` from the caller to the bound function, so strict helpers that follow references, such as `owner_reaches_ambient_strict`, attribute what that function reaches to the caller.

> If `good()` calls `apply(pure)` and `bad()` calls `apply(Date.now)`, the unknown argument affects `bad`, not `good`. A forwarded parameter transfers the obligation to its caller. `apply` itself remains conditional.

`owner_reaches_unbound_call` also reports unknown function values passed to external code (`fn_value_escape_unknown`), which `owner_reaches_unresolved` does not. Existing helpers, including `owner_reaches_unresolved`, are unchanged.

A strict rule that required `!ts.owner_reaches_unresolved(O)` should require `!ts.owner_reaches_unbound_call(O)` instead. For an unconditional claim about the function itself, also require `!ts.owner_has_param_obligation(O)` or report a separate conditional finding. This applies to internal functions too when their callers are outside the files the rule selects. A binding assumes lintai's static call target model; it does not account for method replacement or overrides at runtime. An absent or nullish argument discharges only the callback dependency: the call can still throw, and a `void` operand can still have effects.

## Ambient sources and caveats

An ambient source records where code uses a value that comes from the process environment instead of from its inputs. A source is data: a named group of matchers. Each matcher describes a path from a global root through member accesses, and the syntactic form that counts as a use.

```go
type Form string // "reference", "call" or "construct"

type KeyPolicy string // "none" or "member"

type ModuleBinding struct {
	Specifier string   // "node:process"
	Export    string   // "default", or a named export such as "env"
	Path      []string // the member path, relative to Root, that this binding stands for
}

type Matcher struct {
	Capability string
	Root       string   // global identifier, for example "Date"
	Path       []string // member path after Root
	Modules    []ModuleBinding
	Form       Form
	ArgCount   *int // for "call" and "construct": exact argument count; nil means any
	Key        KeyPolicy
}

type Source struct {
	ID          string // becomes a name constant: /clock
	Description string
	Matchers    []Matcher
}
```

Matching rules:

1. **Root.** An identifier named `Root` matches when its symbol is not declared in a non-declaration source file. Globals from `lib.*.d.ts` or `@types/*` match, and so do unresolved identifiers. A local binding with the same name (`const Date = ...`, a parameter named `process`) does not match. `globalThis.Root` and `window.Root` also match.
2. **Aliases.** A member access, an element access with a string key, a destructured property or a destructuring-assignment property also matches when the type checker resolves it to the member at the end of `Path`. This finds `const p = process; p.env.X`, `const D = Date; D.now()`, `const { now } = Date`, `const { random } = Math`, `Date["now"]` and `const { randomUUID } = c` for `import * as c from "node:crypto"`. A local object with a member of the same name does not match. The alias itself (`const c = crypto`) is not an ambient use; `global_ref` records it. Names computed at runtime, for example `globalThis["pro" + "cess"]`, do not match.
3. **Module bindings.** An import binding that matches a `Modules` entry (`import process from "node:process"`, `import { env } from "node:process"`, `import * as p from "node:process"` then `p.env`) stands for `Root` followed by the entry's `Path`. The checker resolves uses of the binding.
4. **Member path.** Each step is `.name`, `?.name` or `["name"]`. Parentheses and non-null assertions are transparent.
5. **Form.** `reference` matches every occurrence of the full path. `call` and `construct` match only the callee or the `new` target, with `ArgCount` checked when set.
6. **Key** (`member` only). `.K`, `?.K`, `["K"]` and `"K" in path` give key `K`. `[expr]` with a non-literal `expr` gives a dynamic site. A destructuring declaration or assignment gives one site per named property, and one more dynamic site for a rest element. Any other use of the object (argument, spread, assignment, return) gives one dynamic site.
7. **Write.** When the keyed member is the target of an assignment, a compound assignment or `delete`, the site also has `ambient_write`.
8. **One site per use.** When matchers overlap, only the matcher with the longest `Path` records a site. `process.env.FOO` is one `env` site.
9. **Site identity.** Each use belongs to a producer-owned source site; its range covers the matched expression, including the key access.
10. **Scope.** Every primary file is scanned, including module scope and class field initializers.

### Built-in sources

`clock`:

| Capability | Root | Path | Form | ArgCount | Modules |
|---|---|---|---|---|---|
| `now` | `Date` | `["now"]` | reference | — | — |
| `now` | `performance` | `["now"]` | reference | — | `node:perf_hooks` and `perf_hooks`, export `performance`, path `[]` |
| `construct_now` | `Date` | `[]` | construct | 0 | — |
| `construct_now` | `Date` | `[]` | call | any | — |

`new Date(x)` with arguments is not a use. `Date(...)` without `new` returns the current time, so it is a use.

`env`:

| Capability | Root | Path | Form | Key | Modules |
|---|---|---|---|---|---|
| `read` | `process` | `["env"]` | reference | member | `node:process` and `process`: export `default` with path `[]`, export `env` with path `["env"]` |

Capability `read` covers reads and writes. `ambient_write` marks a write.

`random`:

| Capability | Root | Path | Form | Modules |
|---|---|---|---|---|
| `number` | `Math` | `["random"]` | reference | — |
| `number` | `crypto` | `["randomInt"]` | reference | `node:crypto` and `crypto`: export `default` with path `[]`, export `randomInt` with path `["randomInt"]` |
| `uuid` | `crypto` | `["randomUUID"]` | reference | the same, for `randomUUID` |
| `bytes` | `crypto` | `["getRandomValues"]`, `["randomBytes"]`, `["randomFillSync"]` | reference | the same, for each name |

`crypto`:

| Capability | Root | Path | Form | Modules |
|---|---|---|---|---|
| `subtle` | `crypto` | `["subtle"]` | reference | `node:crypto` and `crypto`: export `default` with path `[]`, export `subtle` with path `["subtle"]` |

`network`:

| Capability | Root | Path | Form | Modules |
|---|---|---|---|---|
| `fetch` | `fetch` | `[]` | reference | — |

`timer`:

| Capability | Root | Path | Form | Modules |
|---|---|---|---|---|
| `schedule` | `setTimeout`, `setInterval`, `setImmediate` | `[]` | reference | `node:timers` and `timers`: the export with the same name, path `[]` |
| `schedule` | `queueMicrotask` | `[]` | reference | — |

`process`:

| Capability | Root | Path | Form | Modules |
|---|---|---|---|---|
| `cwd` | `process` | `["cwd"]` | reference | `node:process` and `process`: export `default` with path `[]`, export `cwd` with path `["cwd"]` |
| `argv` | `process` | `["argv"]` | reference | the same, for `argv` |

All four use key policy `none`. A namespace import (`import * as c from "node:crypto"`, then `c.randomUUID`) also matches.

Caveats:

- this release registers only the built-in sources. To add a source, change `internal/ambient/ambient.go`.
- `import.meta` accesses use `meta_access`, not the ambient-source contract

## CLI reference and caveats

```sh
lintai [flags]
lintai check [flags]
lintai build-rules [--workspace-root <dir>]
lintai schema [--workspace-root <dir>] [--config <file>]
lintai facts [--workspace-root <dir>] [--config <file>] [--exclude <glob>]... [--source <file>]... [--files tsconfig|walk] [--source-links <file>] [--relation <name>]...
lintai scope --explain [--json] [--workspace-root <dir>] [--config <file>] [--exclude <glob>]... [--source <file>]... [--files tsconfig|walk] [--source-links <file>]
lintai lock [--workspace-root <dir>] [--lock-file <path>] [--suppressions-location <path>]
lintai rules [--workspace-root <dir>] [--rules-lock <path>] [--json]
lintai test-rules --suite <suite.json> [--workspace-root <dir>]
lintai serve
```

`lintai build-rules` always builds the pack from the entries in the workspace-root `lintai.toml`. It writes `.lintai/rules.json` and then `.lintai/rules.inputs.json`. Use it in CI and to publish a pack for approval. In unlocked mode the other commands rebuild the pack when it is stale. See [Automatic rebuild](#automatic-rebuild).

`lintai lock` creates the lock file or replaces an existing lintai rules lock. A lock is recognized by its `lintai.rules-lock/` format field. The command refuses to overwrite any other existing file. It also refuses a lock file that names the rule pack or the suppressions file through links, and rejects approval when either reserved location is a dangling symlink. `lintai lock` does not rebuild the pack. If `.lintai/rules.inputs.json` exists and shows that the pack is stale, the command fails and tells you to run `lintai build-rules` first, so that you cannot approve a stale pack by accident. Without that file it approves the pack that is on disk.

`lintai rules` lists the rules and the settings each one declares. It initializes each packed entry to read its declarations and discards the runtime. Configuration parsing, callbacks and analysis run during checks. Without `--json`, it prints one `<id> <path>` line per rule and sends errors to stderr. With `--json`, it prints:

```json
{
	"rules": [{
		"id": "arch.no-service-imports",
		"path": "lintai-rules/no-service-imports.ts",
		"version": 1,
		"severity": "error",
		"report": ["violation"],
		"reportConfig": [],
		"expectNonEmpty": []
	}],
	"errors": [
		{ "path": "lintai-rules/broken.ts", "message": "..." },
		{ "path": "lintai-rules/dup-a.ts", "id": "arch.dup", "message": "rule id \"arch.dup\" is used by more than one rule file ..." }
	]
}
```

`version`, `report`, `reportConfig` and `expectNonEmpty` come from the loaded rule. `report` lists every reported predicate: the `.report()` predicates, then the `.reportConfig()` predicates. `reportConfig` lists the configuration predicates. The arrays are always present, including an empty `reportConfig` or `expectNonEmpty`, and preserve the declaration order from the rule. `severity` is `error`, `warning` or `off`: the value of `[rule."<id>"].severity` in `lintai.toml`, `error` by default. It is `error` for every rule when there is no `lintai.toml`. `rules` is sorted by id, then by path. Paths are relative to the workspace root.

`lintai rules` reads `lintai.toml` as an optional file, as `check` and `serve` do. A missing file is not an error when a pack is already on disk. Without `--rules-lock`, the command makes sure that the pack is current before it lists the rules; with no `lintai.toml` and no pack, it fails with the "configure [rules].entries" error. See [Automatic rebuild](#automatic-rebuild). With `--rules-lock <path>`, it never rebuilds and verifies that the selected lock approves the exact pack bytes before inspecting any rule. Listing does not check the effective policy or suppression ceiling; `check` and `serve` enforce the full lock before analysis.

An entry that fails to initialize, has an invalid shape, or shares an ID with another entry appears in `errors`. An error includes the ID when available. A planted violation in a test workspace can verify that the rule detects the intended behavior.

`lintai` and `lintai check` use the same analysis flags:

- `--workspace-root`
- `--config <file>`: choose a `lintai.toml` file, relative to the invocation directory. See [Snapshot scope](#snapshot-scope). In unlocked mode, when the file declares `[rules].entries`, `check` compiles those entries into a pack for that operation in memory. It leaves the workspace's published pack and sidecar untouched. With no entries key, it uses the published pack. `serve`, `rules` and `build-rules` use the workspace-root `lintai.toml`.
- `--exclude`: a glob, relative to the workspace root, of files to leave out of the snapshot unless explicitly selected. Repeat the flag for more globs.
- `--source <file>`: add an exact source file, relative to the workspace root or an absolute path inside it. Repeat the flag for more files.
- `--files`: `tsconfig` or `walk`; absent configuration defaults to `tsconfig`. See [Snapshot scope](#snapshot-scope).
- `--source-links <file>`: an optional JSON file of source entries; a relative path is based at the workspace root. See "Source links".
- `--json`
- `--explain`: with `--json`, attach `explanation` to each violation. For virtual closures, proof memo pairs and buffered rows share a separate per-rule budget equal to `--fact-limit`; exceeding it replaces that explanation with the goal line followed by `[partial: graph proof budget exceeded]` without changing diagnostics or exit status.
- `--timings`: emit one `lintai: timings <json>` timing report line on stderr after the engine operation returns. See [Timing report](#timing-report).
- `--fact-limit`: the per-rule fact budget `L` (default 5,000,000). Enforces `C + D + M <= L`, where `C` is transitive materialized catalog rows, `D` is private derived rows, and `M` is distinct virtual graph pairs memoized in the attempt.

  The engine may reorder joins in nonrecursive clauses using current base, `.facts()`, and materialized catalog-unit counts, variable connectivity, and virtual graph lookup patterns. See [How lintai orders joins](rule-design.md#how-lintai-orders-joins). Join planning depends only on the rule and the facts, not on other planned rules or the worker count. A cheaper plan or virtual evaluation can let a rule pass within `--fact-limit` where it previously failed; a different join order can also cost more. If a reordered materialized catalog unit hits `--fact-limit`, that unit retries its own clauses once in written order on the same routed inputs. If a rule's reordered private clauses hit a Mangle fact limit, virtual graph budget exhaustion, or a final-check excess with `M > 0`, the engine discards the attempt and retries those pruned private clauses once in written order with a fresh budget, without repeating JavaScript callbacks or suppression writes.
- `--rule-workers N`: maximum concurrent rule jobs; `0` (the default) uses `GOMAXPROCS`, and `1` runs jobs sequentially
- `--rules-lock <path>`: a rules lock file, relative to the workspace root, that `lintai lock` wrote. See "Rules lock".
- `--suppress-all`, `--suppress-rule <id>`: record all or selected rules' current error findings. Repeat `--suppress-rule` for more rules.
- `--prune-suppressions`: reduce unused allowances within completed rules' primary coverage.
- `--suppressions-location <path>`: choose a suppressions file relative to the workspace root.

Example:

```sh
pnpm exec lintai check --json --explain
```

`lintai schema` prints each configured producer's declarations and prelude under its namespace, followed by the engine helper declarations. It accepts `--workspace-root` and `--config`.

`lintai facts` builds the snapshot and prints its base facts in Mangle syntax, sorted. It accepts the scope flags shown above. Use `--relation` one or more times with qualified names to print only those relations:

```sh
pnpm exec lintai facts --workspace-root . --relation ts.ambient_use --relation ts.ambient_key
```

`lintai scope --explain` prints the selected paths, compiler eligibility, configurations and pruned boundaries for each producer; `--json` emits the explanation as JSON. Its sorted `compilerFiles` records include the selected config before availability checking, the effective configured or synthetic owner, eligibility and the bounded original-root membership list, including for excluded files. `configurations` contains the real selected and owner configs, not a synthetic sentinel or inventory-only configs. It accepts `--source-links` but does not read that file when explaining scope. `lintai serve` uses JSON-RPC initialization rather than analysis CLI flags. Its protocol, version 7, is described in the [Go API](go-api.md#serve-protocol).

Commands resolve the workspace to an existing physical directory before reading `lintai.toml`. An enabled host plugin, explicit JavaScript session or direct JavaScript client makes the same selection when constructed; a raw `lintai serve` connection selects it during successful initialization. The selected pathname stays in use until that command, plugin, session or connection closes, including after a transport reconnect. The rule pack, rules lock, suppressions file and producers use it. A missing root or a root that is not a directory is an error. Absolute paths under the supplied workspace spelling, including supported source, source-link and policy paths, are rebased onto the selected directory; relative options and external paths keep their usual meanings.

If `current` points to A when a session opens and later points to B, the session continues using A. Close it and create a new session or plugin to select B; editor users can reopen the workspace or reload the plugin. Changes inside A, including saved configuration, source dependencies, suppressions and newly built rule packs, remain visible on later refreshes. A configuration change can replace the internal engine, and a malformed configuration can be repaired without reopening the session. The binding is to a canonical pathname; an error using that pathname is reported rather than falling back to the original alias.

Findings are grouped by document. A file-backed producer can declare the canonical physical path it captured when it read a reported file through an alias. The engine uses that declaration and lexical path operations to name its anchors, coverage and digests without looking up the file again. Relative and equivalent absolute names identify the same document even without a declaration. Two producers reporting one document share its group. The TypeScript producer reads each source through its physical path and declares that path in its on-disk spelling, also when an import names the file in another letter case. It reports an error when it cannot establish that spelling. Lintai never lowercases paths or requires a reporting-only producer to look up a file. Rule-visible facts and tracking data retain the producer's values.

Host file groups use a clean forward-slash name relative to the workspace for documents inside it and a clean absolute name for external documents. Native diagnostics and saved allowances instead use a workspace-relative name even outside it, with an absolute name only when a relative path is unavailable. For workspace `/work/A`, `/work/A/catalog/items.sql` is `catalog/items.sql` in both, while `/work/shared/rules.sql` is `/work/shared/rules.sql` in a host group and `../shared/rules.sql` in native output and allowances.

### Snapshot scope

By default, lintai reads `lintai.toml` at the workspace root if it exists; it does not search parent directories. `--config` selects a file explicitly, and that file must exist. Relative scope paths and all globs are based at the workspace root.

```toml
[workspace]
exclude = ["src/generated/**"]
include = ["dist/contracts/**"]
sources = ["types/contracts.d.ts"]

[producers.ts]
files = "tsconfig" # or "walk"
source_links = "source-links.json" # optional; the file must exist
```

The workspace `include` patterns restore eligible source files excluded by built-in defaults or workspace `exclude`; they are not a whitelist and do not add `.d.ts` files. Invocation `--exclude` takes priority over those patterns. Exact `sources` and `--source` take priority over all of these exclusions and are added to the compiler roots even in `tsconfig` mode. Exact sources must be existing regular `.ts`, `.tsx`, `.js`, `.jsx` or `.d.ts` files inside the workspace; `.git` is never eligible. The walk does not follow symlinks, while exact paths may resolve through symlinks that stay inside the workspace and outside `.git`. Findings for such a file belong to the resolved file.

`--files` and `--source-links` override their configured producer values. With multiple TypeScript producers those scalar CLI overrides are ambiguous and rejected; configure each producer instead. Workspace settings and repeatable `--exclude` and `--source` apply to each producer.

lintai first walks the workspace root:

- it finds every `.ts`, `.tsx`, `.js` and `.jsx` file, except `.d.ts` files
- by default it skips `node_modules`, `dist` and directories whose names start with a dot, for example `.next`; `include` or exact sources can restore them, except `.git`
- it skips paths matched by workspace or invocation exclusions, subject to the precedence above

Then `--files` selects the walked files that become modules:

- `tsconfig` (default without a configured producer value): a selected file under a `tsconfig.json` is a module only if the compiler includes it, or it is an exact source. A compiled file can import another file even when the tsconfig's `exclude` matches it. For a solution-style `tsconfig.json` (`"files": []` with `references`), lintai uses the referenced `tsconfig` files. A selected file with no `tsconfig.json` above it in the workspace is a module.
- `walk`: every selected file is a module. A file that its `tsconfig.json` does not compile is analyzed with default compiler options.

A `tsconfig.json` that includes generated files, for example `.next/types/**/*.ts`, does not by itself add files excluded by the workspace selector. Use workspace `include` or exact sources to select them, and `--exclude` to remove other files from the primary scope. Excluded files may still be read by the compiler as dependencies.

Source links:

Some workspace packages are imported through generated `.d.ts` files and have no declaration maps, so lintai cannot tell which source file belongs to the generated one. `--source-links` names a JSON file that tells it. The source side is analyzed in its own selected program even if the consumer can see that file. Version 1 of the file looks like this:

```json
{
  "version": 1,
  "entries": [
    {
      "checkedEntry": "packages/contracts/dist/index.d.ts",
      "sourceEntry": "packages/contracts/src/index.ts",
      "sourceTsconfig": "packages/contracts/tsconfig.json"
    }
  ]
}
```

`checkedEntry` is the file that the checker actually resolved, usually a generated `.d.ts` file. It is a path, not a package name or import specifier, so a package subpath needs its own entry. `sourceEntry` is the source file that should export the same names. `sourceTsconfig` is optional: set it when more than one tsconfig compiles the source file, so that lintai knows which one to use. It must name an existing JSON file in the workspace whose original roots include the source. Without an explicit selector, lintai searches the nearest config and its references for a source root, accepting multiple candidates only when their effective settings and roots agree. The document has only `version` and `entries`, entries have only these three fields, and lintai rejects any other field. lintai does not expand wildcards or search parent directories.

All paths in the file are relative to the workspace root, not to the current directory, and must stay inside the workspace, so absolute paths are rejected. A relative `--source-links` path is also resolved from the workspace root. With no option, or with an empty `entries` array, nothing happens, and identical entries are merged.

lintai treats a broken file as a configuration error and exits with code 2. That covers a file it cannot read or parse, an unsupported version, a missing or wrong-typed field, a bad path, a `sourceTsconfig` that does not exist, and two different entries for one checked file. The server returns the same problem as an analysis error. Problems found while lintai analyzes a valid entry do not stop the run. If no program uses the checked file, the entry gets `source_entry_unapplied`. If the source file, its tsconfig or a matching export is missing, lintai keeps the checked facts and adds incomplete facts. The facts are described in [Source associations](#source-associations). The rules lock does not cover this file or other compiler inputs.

### Automatic rebuild

In unlocked mode, lintai makes sure that `.lintai/rules.json` is current before it uses the pack. The `lintai` command does this itself and starts no Node process.

- `lintai check` prepares its pack before it opens the analysis session. An explicit configuration with an entries list gets an operation-local pack.
- `lintai rules` does it before it lists the rules.
- `lintai serve` does it on every request, before the request goes to the analysis session. An edit to a rule file takes effect on the next editor request. If a rebuild gives the same pack bytes, the session can reuse its cached result when its other inputs and reuse conditions also remain valid. A rule source that is also an analyzed source can still invalidate the result.
- `lintai build-rules` always rebuilds.

With a rules lock, `check`, `serve` and `rules` never rebuild the pack and never read the sidecar file. All three verify the pack digest before running rule code. `check` and `serve` also verify the effective policy and suppression allowances before analysis.

Each build of the workspace's published pack writes `.lintai/rules.inputs.json` after the pack. The file records the lintai version that built the pack, the rule ABI, the sorted entries, the SHA-256 digest of the pack and the SHA-256 digest of every file that the build read. The file is local. It is not part of the pack digest or the lock. Add it to `.gitignore`. An unlocked check with an explicit `--config` and an entries list compiles a separate operation-local pack and writes neither published file.

lintai rebuilds the pack when any of these is true:

- the sidecar file is missing or unreadable, or it has a different format, lintai version or ABI;
- the entries in the sidecar differ from the sorted `[rules].entries`;
- the pack is missing, or its digest differs from the digest in the sidecar;
- a file that the build read is missing or has different content.

A change that alters module resolution without changing a file that the build read is not detected. See [what the automatic rebuild does not detect](trust.md#what-the-automatic-rebuild-does-not-detect). Run `lintai build-rules` after such a change.

Failures:

- **Build error.** The build writes nothing until every entry compiles, so the previous pack stays on disk. The command does not use it. `check` and `rules` print the error and exit with code 3. `serve` returns the error for the request, and the host plugin shows it through `lintai/analysis`.
- **Read-only workspace.** When a published pack needs rebuilding and lintai cannot write it, the command fails and names the path. A current pack needs no write. An explicit configuration with entries uses an operation-local pack and does not need to write the published pack.
- **Concurrent rebuilds.** The rule listing of a plugin, `serve` and a `check` in a terminal can rebuild at the same time. Each published file is replaced in one step. Each unlocked operation binds the exact bytes it prepared or validated; if a different published pack is seen when it is opened, the operation fails and can be retried. Explicit configurations with entries use their own in-memory pack.

Without a `lintai.toml`, or with no `[rules].entries` key, lintai does not rebuild. A pack that is already on disk keeps working, and lintai does not read the sidecar. With no pack, the command fails with the error "configure [rules].entries in lintai.toml" and exit code 2. `entries = []` is an empty list, not a missing key, so lintai builds an empty pack for the selected configuration.

`check --config <file>` compiles the file's entries into an operation-local pack when the entries key is present. `serve`, `rules` and `build-rules` use the workspace-root `lintai.toml` and its published pack.

The `engine` package does not rebuild. See the [Go API](go-api.md).

### Rules lock

Build the pack with `lintai build-rules`, review the rule and policy changes, and run `lintai lock` to approve them. The command writes `lintai-rules.lock.json`. In CI, run `lintai build-rules && lintai check --rules-lock lintai-rules.lock.json`. With a lock, `check`, `serve` and `rules` never rebuild the pack. Listing rejects a missing, invalid or mismatched lock before inspecting rules. Analysis also rejects an unapproved policy or suppression ceiling before initializing rules. The [trust model](trust.md) describes which changes require renewed approval.

### Rule severity

Configure `severity` and `options` under `[rule."<semantic-id>"]` in `lintai.toml`. The defaults are `error` and `{}`. An unknown ID is a configuration error. The `warning` level reports violations without failing a clean check. The `off` level skips configuration parsing and execution callbacks after metadata and ID validation, and `check` and `serve` do not evaluate the rule. Rule failures have severity `error`.

This table is the only place where the Go side reads severity and options. The ESLint and Oxlint plugins use the severity as the starting level of each host rule. See [Linter rules](#linter-rules).

Exit codes:

| Code | Meaning |
|---|---|
| 0 | No error diagnostics. |
| 1 | At least one error-severity violation or unused suppression remains, and no configuration finding or execution failure took priority. |
| 2 | Invalid arguments, configuration, saved format or suppression policy, including `suppression_policy_mismatch`, or at least one `rule_configuration_error` and no execution failure. |
| 3 | Integrity or rule execution failure, producer failure or cancellation. Other findings may still be in the output. |

Priority is 3, then 2, then 1. A configuration finding means that a rule could not establish its policy for an entry, which is invalid configuration. Exit 2 can therefore come with output: with `--json`, the diagnostics are on standard output as for exits 1 and 3. The summary line for exit 2 is `lintai: <n> configuration errors and <n> violations`. With a rule error it is `lintai: <n> rule errors, <n> configuration errors and <n> violations`. The violation count never includes configuration findings. A `config.parse` failure is still a rule error with exit 3.

### Timing report

Pass `--timings` to `lintai` or `lintai check` to print one timing report line on stderr after the engine operation returns. It works with text and `--json` diagnostics, `--explain`, `--rules-lock`, and suppression flags. Other subcommands and `lintai serve` do not accept `--timings`.

```sh
lintai check --rules-lock lintai-rules.lock.json --json --timings >diagnostics.json 2>check.log
```

The line starts with `lintai: timings ` followed by a compact JSON object. Warnings, suppression write notices, exit summaries, and the `LINTAI_EXTRACT_TIMING=1` line stay separate on stderr, so parsers can match the `lintai: timings ` prefix directly. The line is still emitted when a rule fails. If execution stops before the engine operation starts (for example on invalid flags, a broken `lintai.toml`, or a failed pack rebuild), lintai prints only the existing error. Enabling `--timings` does not change stdout, diagnostics, exit status, lock checks, or suppression writes.

Report version 3 uses monotonic elapsed time in integer microseconds. Empty collections are JSON arrays (`[]`). Unavailable measurements and non-materialized virtual row counts are `null`, while completed measurements below timer resolution are `0`.

| Field | Meaning |
|---|---|
| `version` | Report schema version (`3`). |
| `complete` | `true` when the engine operation finished all scheduled work (including runs with violations or rule errors); `false` on cancellation or an engine-level error. |
| `total_us` | Monotonic elapsed microseconds around the engine operation, excluding CLI setup and output formatting. |
| `prepare_us` | Rule preparation through relation demand calculation, or `null` if preparation did not run. |
| `collect_us` | Producer fact collection through base store indexing, or `null` if collection did not run. |
| `dispatch_us` | Dispatch through worker completion (including catalog SCC units and virtual graph builds), or `null` if dispatch did not run. |
| `base` | Requested base predicates sorted by `name` then `arity`, each with `name`, `arity`, and integer stored `rows` (including zero). |
| `rules` | Planned rule jobs sorted by `id` then `path`. Each entry has `id`, `path`, `status` (`completed`, `failed`, or `cancelled`), `elapsed_us` (monotonic elapsed microseconds from after catalog-unit dependencies become ready through evaluation, reporting, explanation, and message formatting, excluding worker-queue and dependency-wait time; `null` if cancelled before starting), `evaluation_us` (around rule evaluation, including pre-private limit short-circuit and any join-order retry; `null` if cancelled or failed before evaluation such as on a failed catalog dependency), optional `explain_us` (omitted without `--explain` or when the rule did not reach the report phase; otherwise monotonic elapsed microseconds spent in explanation across the rule's rows, included in `elapsed_us` and separate from `evaluation_us`, retained on report-phase or message-phase failure), optional `fallback_us` (omitted normally; set to the elapsed microseconds of the written-order retry attempt when a reordered attempt hits `--fact-limit` and retries in written order on the same routed inputs), `strata`, optional `graph_attempts`, optional `proof_graphs`, and optional `partial_graph_proofs`. Pre-dispatch failures remain in diagnostics and are not listed here. |
| `rules[].strata` | Evaluated strata from the final attempt in execution order, or `[]` when evaluation failed or the job was cancelled. Each entry has `predicates` (sorted by `name` then `arity`, each with `name`, `arity`, and `rows`: an exact derived integer for ordinary and materialized shared predicates, or `null` for virtual predicates, excluding Mangle's internal `__tmp` predicates), `elapsed_us` (`null` when `strategy` is `"shared"` or `"virtual"`), `strategy` (`"reordered"` when the join planner changed at least one clause in the stratum, `"original"` otherwise, `"shared"` for materialized catalog units, or `"virtual"` for virtual graph closures), optional `shared_id` (present when `strategy` is `"shared"` or `"virtual"`, matching an entry in `shared[].id`), and `recursive` (`true` when the stratum is self-recursive or mutually recursive, `false` otherwise). On a private retry, materialized shared strata keep `strategy: "shared"`, virtual strata keep `strategy: "virtual"` with their distinct `shared_id`, and retried private strata report `strategy: "original"`. |
| `rules[].graph_attempts` | Omitted when a rule uses no virtual closures or did not start a virtual evaluation attempt (for example on preflight rejection or a failed catalog dependency). Otherwise an array of attempts in execution order, including discarded first attempts when a rule retries and failed or cancelled attempts. Each entry has `status` (`completed`, `failed`, or `cancelled`), `discarded` (`true` when the attempt failed, was cancelled, or was discarded for retry; `false` otherwise), and `graphs` sorted by predicate `name`. Each graph entry has `name` (qualified predicate name), lookup counts by bound pattern (`membership`, `forward`, `reverse`, `unbound`), `memo_pairs` (distinct pairs memoized for this closure in this attempt, not counted again in `shared[].rows`), `traversals`, `edges_inspected`, and `cache_hits`. Because Mangle's join probe order is not fixed, `edges_inspected` and `cache_hits` can vary slightly between identical runs, and `memo_pairs` (the budget charge) can in principle vary for the same reason. |
| `rules[].proof_graphs` | Omitted without `--explain`, when the rule has no virtual closures, or when the rule did not reach the report phase. Otherwise an array sorted by predicate `name` with the same per-graph fields as `rules[].graph_attempts[].graphs`, aggregated across all proofs of the rule and retained if the rule fails in the report or message phase. Proof memo pairs are never counted in `shared[].rows`, `rules[].graph_attempts`, or derived fact counts. |
| `rules[].partial_graph_proofs` | Omitted without `--explain`, when the rule has no virtual closures, or when the rule did not reach the report phase. Otherwise the integer count of diagnostics for the rule whose explanation exceeded the per-rule graph proof budget and emitted `[partial: graph proof budget exceeded]` (`0` when all proofs stayed within budget), retained if the rule fails in the report or message phase. |
| `shared` | Scheduled catalog SCC units and virtual graph units (each demanded by one or more planned rules) sorted by `id`, or `[]` when none were scheduled. Each entry has `id` (sorted comma-joined qualified `name/arity` list for materialized units, or `"virtual:<name/arity>"` for virtual graph units), `status` (`completed`, `failed`, `skipped`, or `cancelled`), `predicates` (sorted by `name` then `arity`, each with `name`, `arity`, and `rows`: integer derived rows for materialized units, zero when not completed, or `null` for virtual units), `consumers` (sorted rule IDs demanding the unit directly or transitively), `rows` (total distinct derived rows across `predicates` for materialized units, zero when not completed, or `null` for virtual units), optional `edges` (present on completed virtual units: number of deduplicated directed edges in the graph; omitted on ordinary units), optional `build_us` (present on completed virtual units: microseconds spent building the adjacency index; omitted on ordinary units), and `elapsed_us` (monotonic elapsed microseconds of the unit's own execution after its upstream catalog dependencies become ready, excluding wait time, or `null` when `skipped` or `cancelled`). |

Every duration in the report is monotonic elapsed wall time, not a CPU sample. With `--rule-workers` greater than 1 (or the default `0`, which uses `GOMAXPROCS`), parallel rule jobs overlap in wall time, so the sum of `rules[].elapsed_us` can exceed `dispatch_us` and `total_us`, and contention or garbage collection can lengthen a job's elapsed duration without increasing its own CPU work. A multi-predicate stratum (such as mutually recursive predicates) reports one combined `elapsed_us` for the whole stratum rather than splitting time across predicates.

### Rule fixture tests

```sh
lintai test-rules --suite <suite.json> [--workspace-root <dir>]
```

`lintai test-rules` runs one real rule on small example workspaces that you declare: a clean example and one or more planted violations. A case passes only when the rule reports exactly the expected findings. Use it to prove that a rule finds a violation in a new file, and that an ill-typed call does not give `indeterminate` instead of the finding that you intended.

The command does not change your source tree, publish a pack, or read or update the rules lock or suppressions. It tests the rule on the declared examples only. It is not an audit of the workspace and does not replace a locked `check` in CI.

- `--suite`: the suite manifest, relative to the invocation directory. It is required.
- `--workspace-root`: the workspace that contains `lintai.toml` and the rule entry. The default is the invocation directory.

One invocation tests one rule entry. Use a separate suite for each rule. There is no discovery, no snapshot update and no lock flag, and `check` flags are not accepted.

#### Suite manifest

The manifest is one JSON object. The command rejects unknown fields, duplicate keys, keys in a different letter case, `null` values, invalid UTF-8 and data after the object.

| Field | Meaning |
|---|---|
| `entry` | The rule entry, exactly as it appears in `[rules].entries`. |
| `rule_id` | The ID that the entry declares. |
| `base` | The directory of base fixture files, relative to the manifest. |
| `cases` | A nonempty array of cases. |
| `cases[].name` | A nonempty name, unique in the suite. |
| `cases[].overlay` | Optional. A directory of fixture files that the case adds to the base, relative to the manifest. |
| `cases[].analyze` | A nonempty list of distinct files that the run must analyze as primary files. |
| `cases[].expect` | The expected findings: objects with `assertion_id` and `file`. An empty array means no findings. Repeat an object to require that many findings. |

At least one case in the suite must expect a finding, so that a rule that reports nothing cannot pass. Paths in `analyze` and `file` are relative to the case root and use `/`, for example `src/shell/new-adapter.ts`. The `base` and overlay directories must be different directories under the manifest's directory, and one must not contain another. The command resolves the manifest through links to its physical file and uses that file's directory.

`analyze` is a check of the result, not a way to add files. The run uses the production scope from `lintai.toml`. A listed file that the run does not analyze is a failure, also in a clean case. This catches a fixture that the production scope does not select. A selected file can still be outside the rule's own glob; the planted case tests that.

#### Fixture files

A base or overlay directory contains only directories and regular files. Each file name ends in `.fixture`. The command copies the bytes of each file into the case and removes one `.fixture` from its name, so `plants/write/src/shell/new-adapter.ts.fixture` becomes `src/shell/new-adapter.ts`. The live TypeScript checks of your repository do not see the plant, and the case path matches the production globs.

Include everything that the case needs: the sources, `tsconfig.json.fixture`, and local declarations or package stubs that the compiler needs to resolve the calls. The command does not copy application files, install dependencies or link to your `node_modules`. Stubs describe the fixture, not the current interfaces of the application.

A package stub is a `node_modules` directory inside the fixture. A typical `.gitignore` ignores every `node_modules` directory. Add a negation after that line, for example `!rule-tests/**/node_modules/`, and check it with `git check-ignore -v <path>`. Alternatively, add the files with `git add -f`.

Each case starts from the base. The overlay adds files or replaces a base file at the exact same path. It cannot delete a file or put a file where the base has a directory. The command rejects these before it runs any case:

- a link, a special file, or a file name without `.fixture`;
- a destination name that is empty, `.` or `..`, or that contains `\`;
- a path that is a file in one place and a directory in another;
- two spellings of a path that are equal after NFC normalization and Unicode case folding, also across the base and the overlay;
- a fixture `lintai.toml`, `lintai-suppressions.json`, `lintai-rules.lock.json` or `.lintai` at the case root, compared in the same way;
- a directory name with `..`, or a directory that is not inside the manifest's directory.

#### How a case runs

1. The command reads the workspace-root `lintai.toml`. The file must exist and `[rules].entries` must list `entry`. It compiles only that entry, once, in memory, against the workspace so that its imports resolve. It writes nothing under `.lintai` and never uses a published pack. The entry must declare `rule_id`, and its severity must not be `off`.
2. For each case, it writes the base and the overlay into a new private directory in the system temporary directory. `TMPDIR` must not be inside the workspace or the suite directory. The command removes the directory after the case, also after a failure or an interrupt. A process that is killed can leave the directory, but never changes the repository.
3. It analyzes the case root with the production settings: the options and severity of the tested rule, producers, file modes and `[workspace]` scope. It passes only the tested rule's `[rule."<id>"]` table, so the tables of other rules do not apply. It does not copy or apply suppressions.
4. It opens a new analysis session for each case and closes it after the case.

`[workspace].sources` and `source_links` must be relative paths without `\` or `..`. Each case must supply the exact sources, the source-links file and each `sourceTsconfig` that it names, also when the rule does not use them. The error names the case and the missing file.

Compiler resolution is not hermetic. TypeScript can read packages in a parent directory of the temporary directory, and a tsconfig can name an explicit path. Use a clean temporary directory in CI, provide local stubs, and set `compilerOptions.types` to `[]` when the fixture needs no ambient packages. Run only fixtures that you trust: the temporary directory is not a sandbox for the compiler.

#### Results

The command compares the `architecture_violation` findings of each case with its `expect` list. It compares `(rule_id, assertion_id, file)` as a multiset over the full result: a duplicate finding counts, warning-severity findings count, and findings in files that the case does not name count. Messages, proof text, lines and fact revisions do not count. When two causes give `indeterminate` at the same file, they are not different unless the rule reports different assertion IDs.

The command prints one line per case in manifest order: `PASS`, `FAIL` or `ERROR` and the case name. For a failure, it prints each file that the run did not analyze and the sorted missing and unexpected findings with their counts. A rule that reports `indeterminate` instead of `forbidden` prints both lines:

```text
FAIL "new-shell-file"
  missing 1: arch.github-write-capability/forbidden src/shell/new-adapter.ts
  unexpected 1: arch.github-write-capability/indeterminate src/shell/new-adapter.ts
```

A rule execution error, including a failed `expectNonEmpty`, makes the case an `ERROR` and prints the rule ID, phase and message. A `rule_configuration_error`, for example a configured export that the fixture does not declare, also makes the case an `ERROR` with exit code 3 and prints the rule ID, assertion ID, message and the failing option, for example `(option /writes/1)`. An error never satisfies an expectation, also in a case with `"expect": []`. Warnings and producer messages go to stderr with the case name. The command does not run `tsc`; a passing case does not prove that the fixture type-checks.

| Code | Meaning |
|---|---|
| 0 | Every case passed. |
| 1 | A case did not analyze a listed file, or has missing or unexpected findings. |
| 2 | Invalid arguments, manifest, `lintai.toml` or fixture files. The command checks these before it runs a case. |
| 3 | The entry does not compile, its metadata does not load, an analysis or rule fails, the result contains a diagnostic kind or suppression that a test cannot use, or the run was cancelled. |

After a failed or broken case the command continues with the next case. Code 3 takes precedence over code 1.

#### Example

This rule forbids calls to a `write` member from `src/shell`.

`lintai-rules/github-write-capability.ts`:

```ts
import { dl, rule } from "@lintai/sdk";

export default rule("arch.github-write-capability")
	.version(1)
	.program(dl`
		Decl shell_call(Site, File).
		shell_call(Site, File) :- ts.site(Site, File), lintai.glob(File, "src/shell/**"), ts.call_site(Site).
		Decl forbidden(Site, File).
		forbidden(Site, File) :- shell_call(Site, File), ts.call_declaration(Site, Declaration),
			ts.declaration_member(Declaration, _, "write").
		Decl indeterminate(Site, File, Reason).
		indeterminate(Site, File, Reason) :- shell_call(Site, File),
			ts.call_declaration_incomplete(Site, Reason).
	`)
	.report("forbidden", "indeterminate")
	.expectNonEmpty("shell_call")
	.message((_row, ctx) =>
		ctx.assertion_id === "forbidden"
			? "Shell code must not call write on the GitHub capability"
			: "Cannot determine the declared member of this shell call",
	);
```

`lintai.toml`:

```toml
[rules]
entries = ["lintai-rules/github-write-capability.ts"]
```

`rule-tests/github-write/suite.json`:

```json
{
	"entry": "lintai-rules/github-write-capability.ts",
	"rule_id": "arch.github-write-capability",
	"base": "base",
	"cases": [
		{ "name": "read-only", "analyze": ["src/shell/reader.ts"], "expect": [] },
		{
			"name": "new-shell-file",
			"overlay": "plants/write",
			"analyze": ["src/shell/new-adapter.ts"],
			"expect": [{ "assertion_id": "forbidden", "file": "src/shell/new-adapter.ts" }]
		}
	]
}
```

`rule-tests/github-write/base/tsconfig.json.fixture`:

```json
{
	"compilerOptions": { "strict": true, "module": "preserve", "moduleResolution": "bundler", "types": [] },
	"include": ["src"]
}
```

`rule-tests/github-write/base/src/github.ts.fixture`:

```ts
export interface GitHub {
	read(path: string): string;
	write(path: string, body: string): void;
}
```

`rule-tests/github-write/base/src/shell/reader.ts.fixture`:

```ts
import type { GitHub } from "../github";

export function show(github: GitHub): string {
	return github.read("README.md");
}
```

`rule-tests/github-write/plants/write/src/shell/new-adapter.ts.fixture`:

```ts
import type { GitHub } from "../github";

export function publish(github: GitHub): void {
	github.write("CHANGELOG.md", "release");
}
```

Run the suite:

```sh
pnpm exec lintai test-rules --suite rule-tests/github-write/suite.json
```

```text
PASS "read-only"
PASS "new-shell-file"
lintai test-rules: 2 cases passed
```

In CI, run the suite and the normal locked check:

```sh
pnpm exec lintai test-rules --suite rule-tests/github-write/suite.json
pnpm exec lintai build-rules && pnpm exec lintai check --rules-lock lintai-rules.lock.json
```

## Linter rules

The ESLint and Oxlint plugins register one host rule for each lintai rule and one rule for everything else. The `configs.all` preset enables them.

| Host rule | Reports |
|---|---|
| `lintai/<id>` | The violations of one lintai rule. The plugin registers one host rule for each rule in the pack, in ID order. The rule `arch.no-async` has the host rule `lintai/arch.no-async`. |
| `lintai/analysis` | Everything else. The list below names each kind of report. |

Each violation message starts with `[rule-id/assertion-id]`. The authoring rules in `configs.authoring` are separate.

`lintai/analysis` reports:

- every workspace problem, for example a failed analysis, an integrity error, a malformed `lintai.toml`, a rule error or a configuration finding. A problem with a location in `lintai.toml` starts with that location. The plugin repeats each problem on every file that the host lints, so a file-local disable cannot hide it;
- the notice to save a file, when the host text differs from the saved file;
- every finding that is not a violation: a rule execution error, an unused suppression and any kind of finding that the plugin does not know;
- a violation of a rule that has no host rule, for example a rule that was added to the pack after the plugin was created. The message ends with " (restart the linter to configure this rule separately)";
- a notice to restart the linter if errors in the initial rule listing left registration incomplete. The current analysis reports the actual rule errors.

A configuration or an inline disable for `lintai/<id>` affects that rule only. It never hides an analysis failure, a rule execution error or an unused suppression. `configs.all` sets `lintai/analysis` to `"error"`. A host override or inline disable of `lintai/analysis` hides all of the reports above.

### Who decides severity

- `[rule."<id>"]` in `lintai.toml` is the only place where the Go side reads severity and options. When a rule has `severity = "off"`, `lintai check` and `lintai serve` do not evaluate it.

  ```toml
  [rule."arch.legacy-imports"]
  severity = "warning"
  ```

- For a rule that is evaluated, the ESLint or Oxlint configuration decides whether a finding is shown as an error or a warning, for which files, and whether an inline comment disables it. The plugin never reads `lintai.toml`.
- `configs.all` starts each `lintai/<id>` at the level that matches its severity in `lintai.toml`: `error` gives `"error"`, `warning` gives `"warn"` and `off` gives `"off"`. A later configuration object can change the level for all files or for a `files` glob.

`lintai check` reports at the severity in `lintai.toml` and does not read the host configuration. A per-file override or an inline disable that you wrote for ESLint or Oxlint does not change the result of `lintai check`. Use suppression allowances for exceptions that `lintai check` must honor. To get one result in CI and in the editor, run the host linter in CI with `createCLILintaiPlugin`.

### Rule listing

A host must know the rule names when it reads the configuration, which is before it lints any file. When `createLintaiPlugin` runs and `enabled` is not `false`, the plugin runs `lintai rules --json --workspace-root <root>` once and waits for it. It adds `--rules-lock <path>` when you set the `rulesLock` option.

- **Unlocked.** The listing rebuilds a missing or stale pack first, so a fresh checkout needs no build step.
- **Locked.** The listing never rebuilds and checks the selected lock against the exact pack bytes before inspecting rules. Analysis checks the full lock, including policy and suppression allowances. When there is no pack on disk, `createLintaiPlugin` throws an error that tells you to run `lintai build-rules`, then retry with the existing lock.
- **Listing failure.** If the command fails or returns an invalid listing, plugin creation throws the original error while the host configuration is loading. A host rule override therefore cannot hide the cause behind an unknown-rule error.
- **Incomplete listing.** A listing can succeed while individual entries fail to load. The plugin registers the rules that have a listed severity and reports that registration was incomplete through `lintai/analysis`. Each analysis reports its own current errors, without repeating the initial listing errors. Fix the errors and restart the linter or the editor's language server to register the remaining rules. Until then, a configuration that names an unregistered rule can fail with the host's unknown-rule error, even after the rule loads successfully.
- **`enabled: false`.** The plugin does not run the binary. It registers an inert `lintai/analysis` and the authoring rules, and `configs.all` sets `lintai/analysis` to `"off"`. Apply a configuration that names `lintai/<id>` only when the plugin is enabled. Otherwise the host fails with an unknown-rule error.

The plugin reads the listing once. A rule that is `off` stays registered, so a configuration that names it does not fail. A severity that you change in `lintai.toml` reaches `configs.all` after you restart the linter. A rule that you add to the pack is reported through `lintai/analysis` until you restart. `lintai serve` reads `lintai.toml` on each request, so a rule that you set to `off` stops running at once.

A rule ID can contain `/`. ESLint and Oxlint resolve `lintai/arch/no-foo` for the rule `arch/no-foo` in the configuration, in a severity override and in an inline disable.

Two names are reserved. The ID `analysis` is reserved for `lintai/analysis`, and the SDK and the Go runtime reject it. When the ID of a pack rule equals the name of an authoring rule, the plugin registers no host rule for it, `lintai/analysis` reports its findings, and the plugin adds a problem that names the collision.

In unlocked mode, a rule edit takes effect on the next editor request, with no build command. See [Automatic rebuild](#automatic-rebuild). A locked project needs explicit approval for the new pack bytes. A built pack with zero entries still validates. For authoring-only or intentionally disabled integration, use `createLintaiPlugin({ enabled: false })`. This registers no `lintai/<id>` rule, retains `configs.authoring` and starts no child.

### ESLint plugin reference and caveats

Install the adapter, CLI, SDK and your parser. The plugin supports ESLint 9 and ESLint 10 and needs Node 22 or later. ESLint 10 needs Node 22.13 or later. Use one plugin instance for the workspace in `eslint.config.mjs`.

```js
import { createCLILintaiPlugin, createLintaiPlugin } from "@lintai/eslint-plugin";
import tsParser from "@typescript-eslint/parser";

const create =
  process.env.LINTAI_HOST_OPERATION === "invocation" ? createCLILintaiPlugin : createLintaiPlugin;
const lintai = create({ workspaceRoot: import.meta.dirname });

export default [
  {
    files: ["src/**/*.ts", "src/**/*.tsx"],
    languageOptions: { parser: tsParser },
    ...lintai.configs.all,
  },
  { files: ["src/legacy/**/*.ts"], rules: { "lintai/arch.legacy-imports": "off" } },
];
```

The second configuration object turns one rule off for the files that match its glob. A comment silences one rule on one line, for example `// eslint-disable-next-line lintai/arch.legacy-imports`.

Run the whole-project host command in one worker and disable the file-result cache. An imported file or a policy change can affect otherwise unchanged targets. The command needs no build step in unlocked mode.

```sh
LINTAI_HOST_OPERATION=invocation pnpm exec eslint --no-cache --concurrency off src
```

The `--concurrency` option and the `concurrency` option of the `ESLint` class exist from ESLint 9.34. Before that version, ESLint lints in one thread, so omit them.

### Oxlint plugin reference and caveats

Install `@lintai/oxlint-plugin`, `@lintai/cli`, `@lintai/sdk` and `oxlint`. Oxlint 1.90.0 needs Node 22.12 or later. Export one plugin instance from `lintai.oxlint.mjs`.

```js
import { createCLILintaiPlugin, createLintaiPlugin } from "@lintai/oxlint-plugin";

const create =
  process.env.LINTAI_HOST_OPERATION === "invocation" ? createCLILintaiPlugin : createLintaiPlugin;
export default create({ workspaceRoot: import.meta.dirname });
```

Load the module in `oxlint.config.ts` and enable the rules that the plugin registers.

```ts
import { defineConfig } from "oxlint";
import lintai from "./lintai.oxlint.mjs";

export default defineConfig({
  jsPlugins: ["./lintai.oxlint.mjs"],
  rules: lintai.configs.all.rules,
  overrides: [{ files: ["src/legacy/**/*.ts"], rules: { "lintai/arch.legacy-imports": "off" } }],
});
```

Oxlint 1.90.0 shares its JS plugin across native lint workers and runs this command with no file-result cache. On Linux the active plugin starts a small helper before Oxlint reserves its worker address space. It can start a new Go child after a transport failure.

```sh
LINTAI_HOST_OPERATION=invocation pnpm exec oxlint -c oxlint.config.ts src
```

### Programmatic captures

Both adapters default to `operation: "live"`. A live visit resolves the host file to its canonical physical path, validates the saved workspace once and receives the findings of that document with the workspace problems. All host rules use that response, so one visit makes one request however many rules are enabled. For a raw CLI command, `operation: "invocation"` captures the whole workspace on its first visit and looks up each later visit in that capture. `createCLILintaiPlugin(options)` is `createLintaiPlugin({ ...options, operation: "invocation" })`. A raw plugin presents workspace problems, identifying the bound workspace, through `lintai/analysis` on each enabled visit, alongside valid document findings. A file-local disable cannot hide the problem on a second enabled file. An embedder reusing a host process across commands should create a fresh invocation instance per command and call `dispose()` when done.

In `"live"` mode, a plugin that serves more than 25 distinct documents within 5 seconds writes one warning to stderr that recommends `createCLILintaiPlugin`. It writes the warning at most once for each plugin instance. Set `LINTAI_SILENCE_HINTS=1` to turn it off.

An in-process embedder creates a session, captures the workspace once, binds a plugin to the capture and lints the files it chooses. A capture is a detached, read-only result: it holds the workspace problems, every analyzed or diagnostic-bearing document, and `rules`, the list of the rules of the analyzed pack with their severities. It owns no process or connection. `capture.problems` exposes the workspace problems directly, also when the operation visits no file, so the embedder presents them once for the operation. The captured plugin registers `lintai/<id>` for every entry of `capture.rules`, including rules with no findings and rules set to `off`, and `lintai/analysis`. It builds `configs.all` from the severities in the capture. A failed capture has an empty `rules` list, so the plugin registers only `lintai/analysis` and the authoring rules. A partial capture can also omit rules that failed to load. A host configuration naming an omitted rule can fail with an unknown-rule error; after fixing the problem, create a new capture and plugin before naming it. The captured plugin displays matching document findings and save notices. On every visit it also reports each entry of `capture.problems` through `lintai/analysis`. `dispose()` stops new captures; completed captures remain usable after disposal, later captures and reconnects. A bound plugin never starts a Go process and reads no file.

```js
import { ESLint } from "eslint";
import { createCapturedLintaiPlugin } from "@lintai/eslint-plugin";

export async function lintSavedFiles(session, hostCwd, filenames) {
  const capture = session.capture();
  if (filenames.length === 0) return { results: [], problems: capture.problems };

  const plugin = createCapturedLintaiPlugin(capture);
  const eslint = new ESLint({
    cwd: hostCwd,
    overrideConfigFile: true,
    overrideConfig: [{ files: ["**/*.js"], ...plugin.configs.all }],
    cache: false,
    concurrency: "off",
  });
  return { results: await eslint.lintFiles(filenames), problems: capture.problems };
}
```

The `concurrency` option exists from ESLint 9.34. Remove that line for an earlier ESLint 9 version.

Create the session with `createLintaiSession({ workspaceRoot })` and dispose it when finished. If its workspace alias now names a different project, dispose it and create a new session to select that project. Present the returned `problems` once for the operation, including when `filenames` is empty. Each linted file also reports the same problems through `lintai/analysis`, so do not count those repeats in the file results as new problems.

Rule failures and recoverable configuration or analysis errors, including malformed TOML, appear in `capture.problems`, even with no documents or host visits. A failed analysis can have no files, while a partial result retains findings from successful rules. A broken connection, incompatible protocol or malformed response throws. `@lintai/oxlint-plugin` exports the same `createLintaiSession` and `createCapturedLintaiPlugin`.

A visit shows findings for the document observed when the callback runs and the text the host supplies. The adapter resolves the host filename, relative to the host's working directory, to its canonical physical path with `fs.realpathSync.native` and looks it up in the capture. This also finds an external document actually analyzed by the workspace. If a symlinked root later points elsewhere, a host file that now resolves into the new directory has no findings in the old capture, even when its bytes are identical. A file that does not exist on disk cannot be identified and gets the save/rerun notice instead of findings. Files added after a capture join the next operation. A session or rule factory copies its options when it opens. Native server startup remains lazy; reconnects use the bound directory.

The adapter then compares the host text with the captured SHA-256 digest of the analyzed logical text, encoded as UTF-8 with exactly one leading BOM removed and line endings preserved. The digest comes from the producer that owns the reported ranges. A matching earlier buffer can display findings after the saved file changes. A mismatch, or ranges without a digest, produces a save/rerun notice through `lintai/analysis` instead of ranged findings. ESLint 9.5 and later, and ESLint 10, strip two leading BOMs from the buffer they expose to plugins. ESLint 9.0 to 9.4 keep the second BOM. A saved file that starts with two BOMs therefore gets the source-mismatch notice in ESLint 9.5 and later and in ESLint 10. A raw live transport failure surfaces on that visit and a later visit can reconnect; an invocation presents its failure on subsequent visits, and a new invocation can reconnect.

A raw host that visits zero files has nowhere to display workspace failures. For enforcement, CI can run `lintai build-rules && lintai check --rules-lock lintai-rules.lock.json`. The native check reports workspace failures even with zero host callbacks.

The factories accept `binary`, `workspaceRoot`, `ruleWorkers`, `factLimit`, `rulesLock` and `suppressionsLocation` alongside `operation` and `enabled`. `createCLILintaiPlugin` always uses `operation: "invocation"`. Paths in the saved workspace policy resolve in Go. The independent `configs.authoring` preset checks rule modules.

## Diagnostic shape and caveats

CLI `--json` output emits diagnostics like:

```json
[
  {
    "rule_id": "arch.no-service-imports",
    "assertion_id": "violation",
    "diagnostic_kind": "architecture_violation",
    "severity": "error",
    "message": "Pure module src/pure/a.ts must not import src/services/b.ts",
    "source_location": {
      "file": "src/pure/a.ts",
      "startLine": 1,
      "startColumn": 20,
      "endLine": 1,
      "endColumn": 42
    },
    "entity_identity": {
      "semantic_key": "ts:site:..."
    },
    "provenance": {
      "fact_revision": "sha256:abc123",
      "rule_version": 1,
      "producer_namespaces": ["ts"]
    },
    "explanation": [
      "violation(\"ts:site:...\",\"src/pure/a.ts\",\"src/services/b.ts\")",
      "ts.import_edge(\"ts:site:...\",\"src/pure/a.ts\",\"src/services/b.ts\",\"../services/b\")",
      "ts.import_internal(\"ts:site:...\")",
      "lintai.glob(\"src/pure/a.ts\",\"src/pure/**\")",
      "lintai.glob(\"src/services/b.ts\",\"src/services/**\")"
    ]
  }
]
```

Fields:

- `rule_id`
- `assertion_id`: the reported predicate, or `default` for execution errors
- `diagnostic_kind`: `architecture_violation`, `rule_execution_error`, `rule_configuration_error`, or `unused_suppression`
- `severity`: always `error` for `rule_execution_error` and `rule_configuration_error`
- `message`
- `source_location`: for a `rule_configuration_error` and a located rule error, a range in the configuration file, named relative to the workspace root, for example `lintai.toml`
- `entity_identity.semantic_key`: the producer's analysis anchor ID, not the cross-edit suppression tracking key; absent for a `rule_configuration_error`
- `config_entry.pointer`: the option pointer that a `rule_configuration_error` or a rule error from `config.parse` is about; present even when it is `""`
- `provenance`: `fact_revision` identifies the composed producer facts, with the rule version and producer namespaces
- `phase`: for execution errors, one of `load`, `config`, `integrity`, `program`, `program_parse`, `program_analysis`, `evaluation`, `premise`, `report`, `message`; absent for a `rule_configuration_error`
- `explanation`: with `--explain`, the proof of the violation or configuration finding as ground atoms in depth-first order; `!atom` marks a negated premise that holds because the atom is absent

A configuration finding of [example 57](examples.md#57-report-a-configuration-entry-that-cannot-be-resolved):

```json
{
  "rule_id": "arch.writes-through-operations",
  "assertion_id": "unresolved",
  "diagnostic_kind": "rule_configuration_error",
  "severity": "error",
  "message": "This configured write cannot be resolved to an exported function, interface or class declaration: missing export",
  "source_location": {
    "file": "lintai.toml",
    "startLine": 6,
    "startColumn": 3,
    "endLine": 6,
    "endColumn": 49
  },
  "config_entry": {
    "pointer": "/writes/2"
  },
  "provenance": {
    "fact_revision": "sha256:...",
    "rule_version": 1,
    "producer_namespaces": ["ts"]
  }
}
```

Diagnostic caveats:

- rule failures surface as `rule_execution_error` diagnostics instead of stopping the whole run
- `load` errors, duplicate rule IDs, unknown `[rule."<id>"]` tables and `config.parse` failures have a location in `lintai.toml` when lintai can find one. Use `diagnostic_kind`, not the absence of a location, to recognize a rule error
- a Go caller outside this module cannot build `engine.ConfigLocations`, so its configuration findings and errors have no location but are otherwise the same

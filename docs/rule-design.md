# Rule Design Regimes and Anti-Patterns

A rule set stays useful only if ordinary code changes do not need rule changes. This page describes three regimes for repository rules: permanent rules, temporary quarantines, and checks that belong in a syntax linter. Each regime has its own anti-patterns.

## Permanent rules: zero marginal touch

A permanent rule has zero marginal touch. A new feature that follows the architecture needs no edit to the rule. It also needs no new exception and no new row in a hand-kept list of files, helpers, functions or call sites. An edit to a permanent rule is correct only when the architecture itself changes, for example a new layer, a new capability or a new trust boundary.

To get this property, index the rule on architectural facts only:

- **Layers.** Directory globs, such as `src/core/**` or `src/server/**`, with `lintai.glob`.
- **Entrypoints.** Exports that a framework or a host calls, such as the default export of `page.tsx` or the `GET` export of `route.ts`. Use `ts.module_export` and `ts.export_target`.
- **Capability interfaces.** Types that grant an operation, such as a write interface that only the write path receives. Use `ts.type_named`, `ts.call_declaration` and `ts.declaration_origin`.
- **Brands and mints.** Branded value types and the few functions that can create them.

A new file in a layer, a new entrypoint or a new caller of a capability then becomes subject to the rule automatically.

Test a permanent rule with three kinds of [fixture cases](api.md#rule-fixture-tests): a planted violation, a near miss that must pass, and one compliant extension (for example, a new feature file that uses the capability correctly) that passes with no rule edit. Use `.expectNonEmpty()` on the predicates that select the layer, entrypoint or capability. Then a renamed type or a moved directory makes the rule fail instead of report nothing.

Anti-patterns:

- A rule that names internal helpers, feature files or call sites. Each new feature then needs a rule edit, and a renamed helper silently leaves the rule.
- A permanent list of the current correct files. A layer glob with an explicit fallback for unclassified files does the same work without the list.
- A permanent exception for one file. If the file is correct, the rule is wrong; if the file is wrong, the exception is a quarantine (see below).
- A rule that claims a property that the facts cannot show. For example, "this entrypoint never writes" when calls through function values are unresolved. State the limit in the rule header and let review own the rest.

## Temporary quarantines: self-pruning

A quarantine allows existing violations while a named task removes them. It must only shrink. Use these parts:

1. **An extensional table.** Put one row per allowed violation in `.facts()`, with the narrowest stable identity (for example file, owner function and target). Where the identity is not stable, use a count per group and fail when the count goes up. State the weaker guarantee in a comment: a substitution inside a group is not detected.
2. **No new violations.** The rule reports every violation that no row covers, and every group whose count is more than its row allows.
3. **Self-pruning.** A `used` predicate and an `unused` predicate. `.reportConfig("unused")` makes each row that allows nothing a `rule_configuration_error`. The change that removes a violation must then also remove its row.
4. **A named removal task.** Put a task or document reference in a comment above the table, and in a column that the configuration message prints.
5. **Removal.** When the table is empty, delete the table, the rule logic that reads it and its tests.

```ts
import { dl, optionPointer, rule } from "@lintai/sdk";

// QUARANTINE(replaced-by: TASK-123). Existing calls only.
const existing = [["src/legacy/report.ts", "renderReport"]];

export default rule("arch.no-direct-clock")
	.version(1)
	.facts(() => ({
		allowed: existing.map((row, i) => [optionPointer("existing", i), ...row, "TASK-123"]),
	}))
	.program(dl`
		Decl allowed(Entry, File, Owner, Task) descr [extensional()].
		Decl call(Site, File, Owner).
		call(S, File, Owner) :-
			ts.external_call(S, /lib, _, "DateConstructor.now"), ts.site(S, File),
			ts.site_owner(S, F), ts.fn(F, File, Owner).
		Decl excused(File, Owner).
		excused(File, Owner) :- allowed(_, File, Owner, _).
		Decl violation(Site, File, Owner).
		violation(S, File, Owner) :- call(S, File, Owner), !excused(File, Owner).
		Decl used(Entry).
		used(E) :- allowed(E, File, Owner, _), call(_, File, Owner).
		Decl unused(Entry, File, Owner, Task).
		unused(E, File, Owner, T) :- allowed(E, File, Owner, T), !used(E).
	`)
	.report("violation")
	.reportConfig("unused")
	.expectNonEmpty("allowed")
	.message((row) => ("Task" in row ? `Remove the stale allowance for ${row.File} ${row.Owner} (${row.Task})` : `${row.File}: ${row.Owner} reads the clock directly`));
```

A fixture case fails with `ERROR` on any configuration finding. A fixture workspace does not contain the quarantined files, so each row would be unused there. Put the pruning check in a separate rule, or give the quarantined rule fixtures that contain every row.

Anti-patterns:

- An allowance that can grow, for example a ban per import specifier when the file already imports the name: the file can then add more calls.
- A quarantine with no `.reportConfig()`. Stale rows stay and later admit new violations at the same place.
- A quarantine with no removal task. It becomes a permanent exception.
- An "exception framework": a general mechanism to add exceptions to any rule. Each quarantine is local to one rule and is deleted when it is empty.
- Making a check pass by a weaker rule, a wider glob or a new row without naming the policy change.

## Token and literal checks belong in a syntax linter

lintai facts describe semantics: modules, imports, calls, declarations and types. They do not describe every token. For example, there is no fact for the literal value of a call argument, and a call through a function value is `ts.call_unresolved`.

Put these checks in Oxlint or ESLint, which see every token and syntax form:

- String or number literal values, such as reserved identifiers, event names or HTTP methods.
- Spelling and syntax forms, such as a template-literal import specifier, `export *`, or a hook passed as a value.
- Counts of a literal per file, with a baseline that only goes down.

Use lintai for the semantic half (who calls what, which layer imports which, which type grants which operation) and a syntax rule for the forms that lintai does not resolve. Document which tool covers which form. A syntax-linter disable comment can silence its half, so make your baseline or review process count these comments.

Anti-patterns:

- A lintai rule that tries to match literal text through `ts.type_literal` or a rule-specific fact producer when a syntax rule can match the token.
- A permanent lintai rule that lists literal values. A list of values is an inventory; it needs an edit for each new value.

## Performance: avoid all-pairs closures

Mangle evaluates rules bottom-up. When a rule defines its own unrestricted binary transitive closure (such as a custom `scoped_reach(A, B)` or `public_child` closure over an unfiltered edge relation), the engine materializes every reachable pair across the whole graph before later clauses filter the result.

The four TypeScript catalog closures (`ts.imports_reach`, `ts.calls_reach`, `ts.calls_or_refs_reach`, and `ts.type_contains`) are different for bounded lookups. When every use of one of these closures in a rule has a safe endpoint binding and no downstream order-sensitive reduction blocks it, lintai answers lookups on demand over a shared adjacency graph instead of computing all pairs.

All-pairs materialization still happens in two cases:

- **Private closures.** Any rule-defined unrestricted binary closure materializes every reachable pair.
- **Unbound or ineligible catalog uses.** A rule that scans a catalog closure with both endpoints unbound, places a barrier (such as `lintai.glob`) before the binder, reports the closure directly, or feeds it into an order-sensitive reduction (such as `fn:collect`) keeps shared materialization and computes all pairs.

On a workspace with `N` nodes in the type or call graph, a materialized closure can store up to `N * N` rows, even if the rule only checks a small set of entrypoints or targets. Expanded workspace types make the type graph dense, so all-pairs closures over `ts.type_child` or a custom `public_child` relation are a common source of high CPU time and memory use.

Even when a bounded lookup of a catalog closure runs virtually, propagating a property or reason needs far fewer rows than keeping all `(source, target)` endpoint pairs. Propagating a property stores at most one row per reachable node (and carried column) rather than every endpoint pair, and it also supports custom filtered edges such as `ts.type_child_public`.

Replace an all-pairs-then-filter pattern with one of two one-sided forms:

### Target-propagated recursion (backward from targets)

When a rule asks whether a node reaches a target set (such as `any`, a forbidden type, or an ambient call), start at the targets and walk edges backward one step at a time:

```mangle
Decl holds_any(Type).
holds_any(T) :- ts.type_kind(T, /any).
holds_any(T) :- holds_any(C), ts.type_child(T, C).

Decl violation(Fn).
violation(Fn) :- ts.fn_signature(Fn, Sig), ts.signature_param(Sig, _, T), holds_any(T).
```

This stores at most one row per type that can reach `any`, instead of every `(parent, descendant)` pair in the workspace. When the rule needs to report which target or reason was reached, carry the extra columns along with the node:

```mangle
Decl forbidden_seed(Type, Reason).
forbidden_seed(T, "DbClient") :- ts.type_named(T, _, "DbClient").

Decl reaches_forbidden(Type, Reason).
reaches_forbidden(T, R) :- forbidden_seed(T, R).
reaches_forbidden(T, R) :- reaches_forbidden(C, R), ts.type_child(T, C).
```

For general graphs, use `reachesTarget` from `@lintai/sdk` (pass `includeSeed: false` for strict 1+ step reachability). For TypeScript type graphs, use `typeReaches` from `@lintai/sdk/ts` instead of writing a closure by hand. By default it skips `/private` and `/protected` class properties (`ts.type_prop_visibility`) and supports extra carried columns such as `["Reason"]`:

```ts
import { dl, rule } from "@lintai/sdk";
import { typeReaches } from "@lintai/sdk/ts";

const reachesAny = typeReaches({ seed: "is_any", out: "reaches_any" });
```

Target propagation includes the seed itself (zero or more edges). If a rule requires at least one edge, join one step first at the use site, for example `ts.calls(Fn, Callee), reaches_target(Callee)`.

### Root-seeded recursion (forward from roots)

When a rule starts from a small set of roots (such as entrypoints or shell scopes) and needs the nodes reachable from them, seed the base clause with the root predicate instead of computing an unrestricted `scoped_reach(A, B)` first:

```mangle
Decl reachable(Node).
reachable(R) :- shell_root(R).
reachable(Next) :- reachable(Curr), ts.calls(Curr, Next).
```

If the rule also needs to remember which root reached each node, keep the root in the first column and still seed the base clause with `shell_root(R)`:

```mangle
Decl root_reaches(Root, Node).
root_reaches(R, Next) :- shell_root(R), ts.calls(R, Next).
root_reaches(R, Next) :- root_reaches(R, Curr), ts.calls(Curr, Next).
```

Seeding by `shell_root(R)` limits derived rows to `|roots| * reachable` instead of all pairs across the whole call graph. You can generate either form with `reachesFrom` from `@lintai/sdk` (`keepRoot: true` and `includeRoot: false` by default).

### When an all-pairs closure is needed

Use an unrestricted binary closure only when a rule genuinely needs both ends unrestricted, such as cycle detection (`reach(A, B), reach(B, A), A != B`) or reporting arbitrary pairs.

When a rule defines or uses an unrestricted binary closure whose external uses all filter only one side or project out an unrestricted side, lintai emits a warning in `engine.Result.Warnings` naming the rule and predicate. Lintai suppresses this warning only for a catalog closure that the rule's plan selects for virtual evaluation. The warning still fires for unsupported private closures and for rules that keep shared materialization for a catalog closure. `lintai check` prints warnings to stderr without changing the exit code, `lintai serve` logs them, and `lintai test-rules` reports them separately without failing a passing suite. The decision is per rule and per closure, independent of other rules in the run.

### How lintai orders joins

When you write a non-recursive clause, you can rely on these ordering rules:

- lintai reorders the positive atoms of a non-recursive clause. It never changes results.
- It does not move atoms across an external predicate such as `lintai.glob`, an equality that calls a function, an aggregate or a transform.
- Base relations, `facts()` relations, and every demanded materialized eligible catalog relation (such as `ts.calls`, `ts.site_in_fn`, `ts.module_imports`, and any catalog closure that kept shared materialization) are materialized before consumer rules plan their private clauses, so all of them are sized relations. Rule-local derived relations, ineligible prelude relations, and virtual catalog closures (`ts.imports_reach`, `ts.calls_reach`, `ts.calls_or_refs_reach`, and `ts.type_contains` when selected for virtual evaluation) have unknown cardinality.
- For a virtual catalog closure, the planner prefers a connected ordinary atom that binds an endpoint before an unbound graph scan, even when the closure is written first. When costs tie, it prefers a membership check (both endpoints bound) over a one-bound traversal.
- Otherwise, if the first atom is an unsized rule-local derived relation, the clause starts there. There are two exceptions: an empty sized relation or a 0-arity relation still moves to the front, and when the order from that start joins a sized relation and later a sized relation with at most one tenth of its estimated cost (row count, divided by 10 per constant argument), the clause starts from the smaller one.
- If the first atom is a sized relation (a base relation, a `facts()` relation, or a materialized catalog relation), the clause starts from the smallest sized relation in the clause.
- After the start, lintai follows shared variables and evaluates an atom whose arguments are all bound before one that binds new variables. Among fully bound atoms, lintai prefers the check with more bound arguments even when comparing a sized prelude relation against an unsized rule-local relation.
- To pin the start yourself, write a rule-local derived relation first. When a base relation with a constant argument is the selective one, write it first, for example `ts.type_kind(Inner, /any), contains(T, Inner)`.

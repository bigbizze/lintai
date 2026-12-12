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
- A permanent list of the current correct files ("operations inventory"). A layer glob with an explicit fallback for unclassified files does the same work without the list.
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

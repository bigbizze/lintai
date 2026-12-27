# lintai: changes to make before merging the evaluation performance work

**Status**: implementation specification, 18 December 2026

**Applies to**: PR #49 at head `ffeff77`, based on `main` `ed1eedc`

## Read first

- `engine/join_order.go`: `orderPositives`, `runGreedyOrder`, `pickNextCandidate`, `measureStep`, `compareStepMetrics`
- `engine/program.go`: `rulePlan.evaluate`
- `engine/shared_prelude.go`: `pruneConsumerPlan`, `prunedConsumerPlan`
- `engine/closure_warning.go` and `engine/closure_warning_test.go`
- `docs/rule-design.md`, section "Performance: avoid all-pairs closures"
- `docs/trust.md`, the paragraph that begins "When a lintai upgrade changes the approved producer or policy"
- `specs/lintai-evaluation-performance.md`, sections 1, 2, 5 and 7

## Scope

Six changes (across sections 1 and 3 to 7; section 2 records a deliberate no-op). Section 1 is a defect in the join planner and must be fixed before the merge. Sections 3 to 7 are small. None of them changes a diagnostic, a limit result or the timing report format.

Verification uses the tests in this repository and the generated workload in `testdata/perf`. No consumer workspace is part of it.

## Terms

A positive atom is **sized** when the planner has an exact row count for its predicate at planning time. Today that is a producer base relation, a `facts()` relation, or a predicate with initial facts. Section 3 adds shared prelude relations. Every other atom is **unsized**: a relation that the job derives itself.

## 1. Planner: keep an unsized first atom in place

### Defect

Section 5 of the main spec says: "Retain the original order when costs are unknown and no structural improvement is evident." The planner does not do this. When the first atom the author wrote is unsized, `pickNextCandidate` does two things at the start of the clause:

- it prefers unsized atoms over sized atoms, whatever the sized counts are;
- among unsized atoms, it picks the one with the fewest unbound argument positions.

Column count says nothing about row count. For this clause, with `scope` and `flagged` derived:

```
out(F) :- scope(F, File), link(F, S), param(S, T), flagged(T).
```

the current plan is `flagged(T), param(S, T), link(F, S), scope(F, File)`. The author started from `scope`; the plan starts from `flagged` because it has one column.

The existing test `unknown_costs_and_ties_retain_original_order` does not catch this, because its two derived relations have the same arity.

### Change 1a: an unsized atom that is written first stays first

In `pickNextCandidate`, when the best tier is 3 (no unused atom shares a bound variable, and none is sized with zero rows), look at the earliest-written unused atom of that tier:

- if it is unsized, pick it;
- if it is sized, pick the sized atom with the lowest estimated cost, as now.

The scan already visits candidates in written order, and `preferKnown` already records whether the first candidate found at the best tier is sized. So the edit is one condition: when `bestTier == 3` and `preferKnown` is false, do not replace `best`.

Tiers 0, 1 and 2 are unchanged. So are barriers, filter placement and the exclusion of recursive clauses.

### Change 1b: the start override needs a tenfold difference

`orderPositives` has an override for a clause whose first atom is unsized. It walks the greedy order and, when a sized atom comes after a sized atom with a higher estimated cost, restarts the order from the cheaper one. Today this runs only when the greedy order kept the first atom first. After change 1a that is every such clause, and the current test (`m.estCost < maxEDBCost`) would move the start for two relations of similar size. That would bring the defect back in a different form.

Require a tenfold difference:

```go
const startOverrideRatio = 10

if maxEDBCost >= 0 && m.estCost*startOverrideRatio <= maxEDBCost {
```

Ten is the step that `estimateScaledCost` already uses for one bound argument.

This override is a heuristic. The planner has row counts but no per-column statistics, so it cannot rank the two plans. The rule is kept because it is what makes the "ambient use" case of the main spec work when the author writes a derived relation first.

### Required orders

I ran the current ordering functions with the two edits above on these inputs. The "planned" column is their output. Negations and inequalities are omitted; their placement does not change.

| # | Written order | Row counts (others unsized) | Planned order |
| --- | --- | --- | --- |
| 1 | `scope(F, File), link(F, S), param(S, T), flagged(T)` | `link` 9,000; `param` 14,000 | unchanged |
| 2 | same | `link` 9,000; `param` 5,000 | unchanged |
| 3 | same | `link` 9,000; `param` 900 | `param(S, T), flagged(T), link(F, S), scope(F, File)` |
| 4 | `wide(X, File, Layer), narrow(X)` | none | unchanged |
| 5 | `reach(Shell, File), site(Site, File), use(Site, Source, _)` | `site` 43; `use` 3 | `use(Site, Source, _), site(Site, File), reach(Shell, File)` |
| 6 | same | `site` 23; `use` 3 | unchanged |
| 7 | `site(Site, File), reach(Shell, File), use(Site, Source, _)` | `site` 43; `use` 3 | `use(Site, Source, _), site(Site, File), reach(Shell, File)` |
| 8 | `source(A), source(B), reach(A, B), reach(B, A)` | none | `source(A), reach(A, B), reach(B, A), source(B)` |
| 9 | `wide(X, File, Layer), empty(X)` | `empty` 0 | `empty(X), wide(X, File, Layer)` |
| 10 | `contains(T, Inner), kind(Inner, /any)` | `kind` 60,000 | unchanged |
| 11 | `closure(A, B), tiny(B)` | `tiny` 5 | unchanged |

Rows 1, 2, 4 and 6 differ from the current head. The others are the same as today.

### Tests

In `engine/join_order_test.go`:

- Add rows 1 to 4, 6 and 9 to 11 as table cases that call `planJoinOrder` and compare the premise order.
- Extend `unknown_costs_and_ties_retain_original_order` with row 4, so that two unsized atoms of different arity are covered.
- In `TestJoinOrderAmbientUseUnrelatedSitesDoNotMultiplyWork`, the small fixture has 23 `site` rows and 3 `ambient_use` rows. That is below the tenfold ratio, so the `reach_first` case would no longer be reordered. Change the small fixture from 20 to 40 unrelated sites. Keep every assertion.
- `TestJoinOrderDifferentialParity` and `TestJoinOrderFactLimitPassesAndFallsBackOnce` must pass without edits.

On the generated workload, the `violation` clause of `perf.domain-no-any-type` is no longer reordered. `perf.shell-ambient` and `perf.no-cycles` are reordered as before.

## 2. A base atom with a constant after a derived atom: no planner change

For `contains(T, Inner), kind(Inner, /any)` (row 10), starting from `kind(Inner, /any)` would avoid a scan of `contains`. Do not add a planner rule for it. The planner knows how many rows `kind` has but not how many of them have `/any` in that column, and it does not know the size of `contains`. A rule that moved the constant-bound atom first would be wrong whenever the derived relation is the small one.

The author controls this case by writing the base atom first. Then the first atom is sized and the existing rule applies. Section 7 of this document adds that advice to the rule design guide.

## 3. Give the planner the row counts of shared relations

When a consumer reads a shared prelude relation, lintai has its exact row count (`sharedResult.counts`). `rulePlan.evaluate` builds the planner's counts from the logical program only, where the shared predicate is derived, so the planner treats it as unsized.

Change:

1. Add `sharedCounts map[ast.PredicateSym]int` to `prunedConsumerPlan`. In `pruneConsumerPlan`, populate `predCounts` only when the key is present in `input.counts` (`if n, ok := input.counts[sym]; ok { predCounts[sym] = n; sharedRows += n }`), and return `predCounts` in `sharedCounts`. Without that guard, Go's zero value turns a missing key in `input.counts` into `0` in `sharedCounts`.
2. In `rulePlan.evaluate`, after `collectKnownEDBCounts`, copy `sharedCounts` into the planner's counts when the pruned plan is in use.

```go
knownCounts := collectKnownEDBCounts(plan, baseCounts)
for sym, rows := range sharedCounts {
	knownCounts[sym] = rows
}
```

Keep building the base of this map from `plan.info`, not from the pruned program. In the pruned program a shared predicate is extensional, and `collectKnownEDBCountsFromInfo` gives every extensional predicate without a count the value 0. A shared relation must never receive that default: the planner would treat it as empty and move it to the front.

A consequence to state in `docs/api.md`: a clause can get a different join order when its closure is shared than when the rule evaluates it privately. The diagnostics are the same in both cases. The choice depends on the set of planned rules and the facts, not on the worker count, so the determinism rule of the main spec holds.

When a reordered or shared attempt hits a fact limit, the existing fallback to the private plan applies unchanged.

### Tests

- Unit test in `engine/shared_prelude_test.go`: a program with a derived binary closure `reach` and an extensional `tiny`, and the clause `out(A, B) :- reach(A, B), tiny(B)`. Prune the plan with a shared input that supplies `reach` with 500 rows; `tiny` has 5 rows. With `sharedCounts` passed, the planned order is `tiny(B), reach(A, B)`. Without a shared input, the order is unchanged (row 11).
- A shared relation with 0 rows is planned as sized with zero rows. A shared predicate that is missing from `sharedCounts` is unsized, not zero.
- `TestSharedPreludeOutputParityWithReferencePath` must pass without edits.

## 4. The closure warning does not depend on sharing

A rule that uses `ts.calls_reach` or `ts.imports_reach` on one side only gets the one-sided closure warning, even when stage 3 shares that closure between rules. Keep this. Sharing computes all pairs once for several rules. Propagation from the filtered side does not compute the pairs at all, so the advice in the warning is still correct, and `docs/examples.md` section 16 already gives the same advice for these relations.

The warning is derived from the rule's logical program in `prepareProgram`, so it is already independent of sharing. Record that as a requirement:

- Test in `engine/closure_warning_test.go`: one session with a single rule that uses `ts.calls_reach` on one side, and one session with two such rules, where the timing report shows a `shared` entry for `ts.calls_reach/2`. The warning for the first rule has the same text in both sessions, and the second session has one warning per rule.
- Add one sentence to the last paragraph of "When an all-pairs closure is needed" in `docs/rule-design.md`: the warning is the same whether or not lintai shared the closure between rules, because sharing computes the pairs once and propagation does not compute them.

No change to `engine/closure_warning.go`.

## 5. Upgrade note

The edit to `backend/typescript/prelude.mg` changes the producer catalog identity. That identity is part of the policy digest, so after upgrading, a locked check fails with:

```
effective lint policy changed; review and run lintai lock
```

`docs/trust.md` already gives the procedure. Nothing in the PR tells a user that this release triggers it.

Add a section "Upgrade notes" to the PR description with this text, and copy it into the release notes of the first version that contains this change:

> This release reorders the recursive clauses of the TypeScript prelude. Results do not change, but the producer identity does. A workspace with a rules lock must run `lintai build-rules` and then `lintai lock` after upgrading, as described in `docs/trust.md`. Until then, `lintai check --rules-lock` reports that the effective lint policy changed.
>
> New in this release: `lintai check --timings`, the `typeReaches` helper in `@lintai/sdk/ts`, and a warning on stderr for a rule that builds an all-pairs closure and uses one side of it.

Do not change version numbers in this PR. The owner numbers the release.

## 6. Remove project-specific labels from the committed spec

`specs/lintai-evaluation-performance.md` identifies the private workspace that the first profile was taken on. Commit `ed1eedc` removed labels of this kind from the repository. Do the same here:

- Section 2, the sentence that begins "The locked": replace the consumer's name and revision with "a private consumer workspace". Keep the file count, rule count and measurements.
- Section 2, the table of the rule rewrite experiment: replace the five rule IDs in the first column with `Rule A` to `Rule E`. Keep the numbers and the "Change tested" column.
- Sections 1 and 7 repeat some of those rule IDs. Replace them with the same letters.

After the edit, no file in the repository names a consumer project, a consumer revision or a consumer rule ID. The rule names under `testdata/perf` belong to this repository and stay.

## 7. Documentation

`docs/rule-design.md`, under "Performance: avoid all-pairs closures", add a subsection "How lintai orders joins" that states what an author can rely on:

- lintai reorders the positive atoms of a non-recursive clause. It never changes results.
- It does not move atoms across an external predicate such as `lintai.glob`, an equality that calls a function, an aggregate or a transform.
- If the first atom is a relation that the rule derives, the clause starts there. The exceptions: an empty sized relation or a 0-arity relation still moves to the front, and when the order from that start joins a sized relation (base, `facts()`, or shared prelude) and later a sized relation with at most one tenth of its estimated cost (row count, divided by 10 per constant argument), the clause starts from the smaller one.
- If the first atom is a base relation, a `facts()` relation or a shared prelude closure, the clause starts from the smallest such relation in it.
- After the start, lintai follows shared variables and evaluates an atom whose arguments are all bound before one that binds new variables.
- To choose the start yourself, write a derived relation first. When a base relation with a constant argument is the selective one, write it first, for example `ts.type_kind(Inner, /any), contains(T, Inner)`.

`docs/api.md`: after the sentence "The engine may reorder joins in nonrecursive clauses using current base relation counts and variable connectivity", add a link to that subsection and the sentence from section 3 about shared closures.

`specs/lintai-evaluation-performance.md`, section 5: add changes 1a and 1b to the list of ordering rules, and state that shared relations are sized.

## Done when

1. The new and changed tests of sections 1, 3 and 4 pass, with no edits to the differential parity tests.
2. `go test ./...` and `go test -race -count=1 ./engine/... ./backend/... ./server/...` pass.
3. The `ci` workflow passes on the final head of PR #49, including the macOS job that `lintai-required` depends on.
4. `scripts/perf/measure.mjs` has been run on the generated workload for `ffeff77` and the final head, with the same settings as the posted final measurements. The medians for process CPU, elapsed time and peak RSS are posted on the PR. Output is byte-identical between the two heads. Investigate before merging if any median is more than 5% worse (note that `perf.domain-no-any-type` stops flipping `holds_any(Type)` ahead of `domain_param_type(Fn, Name, Type)` after section 1, which can cause a small shift on that rule if `holds_any` is smaller than `domain_param_type` in the generated fixture).
5. The PR description has the "Upgrade notes" section.
6. The spec file has no project-specific label.

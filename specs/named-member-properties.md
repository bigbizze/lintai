# LintAI named member properties specification

* **Status:** proposal
* **Baseline:** `8b9fd37`
* **Contract change:** part 1 none; part 2 moves `ts-vocabulary/4` to the next vocabulary version. `specs/type-assertion-facts.md` and `specs/argument-binding-facts.md` also propose a vocabulary bump; the proposal that merges later takes the next number.
* **Evidence:** `lintai-named-member-measurements-2026-12-08.md` (round 1) and `lintai-named-member-round2-2026-12-08.md` (round 2), both measured on `8b9fd37`. Part 2 uses E's non-generic expansion policy. The stricter origin check and the omission-reason split need separate validation.
* **Platforms:** Linux and macOS, x64 and arm64. Windows stays out of scope.

This spec has two parts, delivered as two pull requests in order:

1. A bug fix on its own: conflicted type facts must not emit structure rows with empty values.
2. The feature: property rows for non-generic workspace classes and interfaces, and a split of the omission reasons.

Part 1 must merge first, because part 2 makes conflicts more frequent.

## Part 1: no structure rows from conflicted type facts

### Problem

When two observations of one type ID disagree, `mergeTypeFact` (`internal/tsgo/lintaiapi/types.go`) keeps the kind but drops the structure and marks the fact `/conflict`. `emitSnapshot` in `backend/typescript/facts.go` then writes `ts.type_sig_returns(id, "")` for any fact of kind `function`, without checking that the fact still has a return type. The validator rejects the empty entity, and the run fails.

Round 2 reproduced this on unmodified `main`: a one-line function type alias, shared by programs with strict and loose null checking, made both full fact collection and a request for the return relation alone exit 2. Neither Zod nor member expansion was necessary. The observations must have the same ID and disagree on structure; different display text alone does not trigger the failure.

### Change

In the type-fact emission in `backend/typescript/facts.go`, emit a structure row only from a field the fact actually has:

* `ts.type_sig_returns` only when `SigReturns != ""`.
* `ts.type_param_name` only when `ParamName != ""`.
* `ts.type_sig_param` and the parameter marks from `SigParams` and `SigMarks` as now. They are already empty after a conflict.

Then check every other kind-conditioned emission for the same pattern and apply the same rule. Do not change `mergeTypeFact`: keeping the kind is useful, and `/conflict` already tells rules that the structure is missing.

Update the `ts.type_sig_returns` description in `docs/api.md` to say that a function type marked `/conflict` may have no return row.

### Tests

* The round 2 reproduction as a fixture in `backend/typescript/backend_test.go`: two tsconfig groups, strict and loose null checking, sharing a file with `export type F = (x: string | null) => string | null;` used in a signature in each group. Full collection and a request for `ts.type_sig_returns` alone both succeed. The function type has `type_incomplete(T, /conflict)`, kind `function` and no `type_sig_returns` row.
* The same check for a type parameter whose observations conflict, if a fixture can produce one. If none can, say so in the pull request.
* `pnpm bench:g3` finding and order hashes are unchanged.

This part changes no vocabulary and no relation. Release it as a patch.

## Part 2: property rows for non-generic workspace classes and interfaces

### Problem

`ts.type_prop` lists properties of anonymous object types only. A named class or interface gets its name and type arguments and is marked `/members_omitted`. So `ts.type_contains` finds `Approved` in `{ approval: Approved }` but not in `interface SubmitRequest { approval: Approved }`, the common form in application code. Rules that ask whether a parameter type holds a value of some type, such as `semantic.mint-confirmed` in `semantic-values`, pass silently on that form.

### What the measurements decided

* **Expanding every instantiation is not viable.** Round 1 variant A took Zod extraction from 2.8 s to 88 s and peak RSS from 1.7 GiB to 24.7 GiB, and the run then failed validation.
* **Non-generic expansion is cheap.** Variant E, with the limits below, completed and validated on Zod (2.9 s against a 3.0 s baseline) and on both application repositories, and lost no existing type ID.
* **Expanding declared generic types adds little on the measured gap.** Variant D linked each instantiation to its declared type. Of the 682 Zod parameter positions that reached only workspace-declared omitted types at baseline, D cleared 179 and E cleared 177. D required a new relation and failed validation on Zod. Its higher rule-evaluation time was measured only after suppressing invalid return rows. D is out of scope here.

### Which types get property rows

A class or interface type gets property rows when all of these hold:

1. **It has no type parameters or arguments.** Require zero own and enclosing parameters on the underlying declared type. For a reference, also require `len(e.checker.GetTypeArguments(t)) == 0`, before the key builder drops a trailing `this` argument. A declared class with `self: this` can qualify. A reference specialized with a `this` argument cannot.
2. **Every declaration of the underlying symbol is in workspace source.** Check the containing file of each declaration and its enclosing syntax separately; `declarationOrigin` alone is not an eligibility test. Exclude default library files, dependencies, declaration files, and declarations inside ambient module or `declare global` blocks. Resolve symlinks before testing file ownership: a dependency link to a workspace package's own source counts as workspace, regardless of `preserveSymlinks`. An installed dependency does not count as workspace merely because its `node_modules` directory is inside the checkout. If ownership cannot be established, do not expand. The same file classification drives `declarationOrigin`, type locations, `type_ref_target`, external-call classification and `import_internal`, so these facts never disagree with member eligibility.
3. **It is not an enum.** Enums keep their current treatment.

Decide eligibility and omission reason from the underlying target even when `shape.named` is already set by an alias. Preserve alias metadata supplied by the checker. If the checker erases the alias, use the target name; do not reconstruct an alias from a use site.

### Which members are listed

Use `e.checker.GetPropertiesOfType(t)`, as `anonymousObjectShape` does. It returns the instance members, including inherited ones with the base's type arguments applied.

* **Include:** data properties and accessors, including `private`, `protected`, optional and `readonly` members. A getter/setter pair is one property. A property with a function type is a property. Non-public class properties also emit `ts.type_prop_visibility(Type, Name, /private)` or `ts.type_prop_visibility(Type, Name, /protected)`; public class properties, interface properties and anonymous object properties emit no `type_prop_visibility` row.
* **Skip on named types:** methods and names for which `isInternalSymbolName` is true. If a skipped instance field or accessor has an internal name (for example `#approval` or a `unique symbol` key), record `/members_omitted` even if methods were also skipped. Static members do not belong to the instance.
* **Per property:** apply the same `RemoveMissingOrUndefinedType` for optional members, and the same optional and readonly marks, as `anonymousObjectShape`.
* **Signatures:** Emit `ts.type_index(Type, KeyType, ValueType)` for each distinct index pair on expanded objects. Both types are children in the full and public walks. Omitted call or construct signatures still add `/signatures`.
* **Unresolved bases:** if the type or any class or interface that it inherits from (directly, through a type reference, through an intersection, or through a mapped type or type alias) has an `extends` clause whose base does not resolve, list the properties that resolve and record `/members_omitted`. The checker drops an unresolved base, so its members cannot be listed. `class X extends null` is valid and does not count as an unresolved base.

Share the property type and mark extraction with `anonymousObjectShape`, not the named-type method filter. Preserve existing anonymous rows and keys: `{ run(): number }` must keep its `run` property and remain distinct from `{}`.

There is no per-type property cap. Round 1 found no workspace class or interface on Zod with more than 62 eligible properties. Section "Known limits" records what this leaves open.

### Identity

Type IDs do not change. A named type's key is built from its declaration IDs and type arguments, not its members, so adding properties changes no key. Round 2 confirmed that every baseline type ID was retained under E.

For the same type ID, different property names, target IDs or omission reasons can cause `/conflict` through `mergeTypeFact`. Identical property rows are not sufficient for agreement: an inherited method in just one program can change the reason. On Zod, E produced 89 conflicts; neither application repository had any. Round 2 found both test-module augmentations and different library declaration sets in cross-program disagreements. Changing program ownership is out of scope.

### Incomplete reasons

A class or interface type has **at most one** member-omission reason per observation:

| Reason | Meaning |
|---|---|
| `/methods_omitted` | An expanded type omitted methods but no data properties or accessors. A method-only type emits zero property rows. |
| `/members_omitted` | An expanded type omitted a data property or accessor, or an unexpanded type is not known to be wholly external. This includes generic workspace types, workspace declaration files and mixed-origin declarations. |
| `/external_members` | Members are not listed and every declaration of the underlying symbol is in a default library or dependency file. This describes origin, not completeness. |

An expanded type with no skipped members has none of the three. `/signatures` is independent. On truncation, emit `/truncated`, no structure rows, and preserve `/members_omitted` or `/external_members` if already established; do not claim only methods are missing. On structural conflict the merged reason is `/conflict`, not the reasons from either observation.

Classify ambient module declarations by their containing files: a block in a dependency file is external; an identical block in a workspace file is not. A wholly external derived interface can inherit a workspace property through an augmentation of its base without changing its own declaration set. Strict rules must therefore treat `/external_members` as unknown when there is no positive match. No proof of completeness for external containers is required or assumed.

Enums and the other reasons keep their current meaning. `/unresolved` marks an error type that the checker could not resolve (a missing name, module or member); it has kind `/other`, no structure, and display `unresolved`.

Add `/methods_omitted`, `/external_members` and `/unresolved` to the `Reason` argument of `ts.type_incomplete` in `backend/typescript/schema.mg`, and the constants next to `IncompleteMembersOmitted` in `types.go`.

### Prelude

Add after `type_reaches_incomplete` in `backend/typescript/prelude.mg`:

```
Decl type_contents_unknown(Type).
type_contents_unknown(T) :- type_incomplete(T, R), R != /methods_omitted.
Decl type_reaches_unknown_contents(Type).
type_reaches_unknown_contents(T) :- type_contents_unknown(T).
type_reaches_unknown_contents(T) :- type_child(T, C), type_reaches_unknown_contents(C).
Decl type_reaches_unresolved(Type).
type_reaches_unresolved(T) :- type_incomplete(T, /unresolved).
type_reaches_unresolved(T) :- type_child(T, C), type_reaches_unresolved(C).
```

For a rule about stored data (not omitted methods), a positive match takes precedence over an omission. For example, `Approved[]` reaches `Approved` through its argument even though the array's external members are unknown. When there is no match, report “cannot tell” if `type_reaches_unknown_contents(P)` holds. This predicate interprets recorded omissions; it does not certify that the checker models every TypeScript construct.

`type_reaches_incomplete` is unchanged and still counts every reason.

### Demand gating

`type_prop`, `type_prop_optional`, `type_prop_readonly`, `type_prop_visibility` and `type_incomplete` map to `typeOperations` in `relation_operations.go`. Property types of expanded types must be retained by `keepReachableTypes` through `Props`, as anonymous properties are. Confirm this rather than assuming it.

### Documentation

* **`docs/api.md` and schema descriptions:** document named-type eligibility and that the method filter is for named types only. Update `ts.type_incomplete` with the three reasons. Add the two predicates and the strict-rule pattern to the API prelude table.
* **Release notes:** list the property rows for named types, the reasons and the new predicates.
* **Known limits:** add the section below to the documentation of the type relations.

### Known limits

* **Generic classes and interfaces stay unlisted.** A fixed-type property of a generic interface is not visible: `interface Envelope<T> { approval: Approved; payload: T }` used as `Envelope<string>` keeps `/members_omitted`, so a strict rule reports "cannot tell" for it. Round 2's variant D would cover this case and can be added later without undoing this change.
* **Per-type cost is not bounded.** The limits bound which types are expanded, not the cost of one type. A single declared property with a very large mapped or conditional type can still be slow to key.
* **`type_contains` is slower on type-heavy code.** On Zod its evaluation went from 0.7 s to 1.4 s, because the graph is denser. On both application repositories it did not change.

### Tests

**Extraction (`internal/tsgo/lintaiapi`).** Assert the emitted rows. Use strict null checking for these five signatures:

```ts
interface Approved { readonly approved: true }
interface SubmitRequest { approval: Approved }
function a(p?: Approved) {}
function b(p: Approved | null) {}
function c(input: { approval: Approved }) {}
function d(items: Approved[]) {}
function e(input: SubmitRequest) {}
```

1. All five reach `Approved` through `type_contains`; `e` does so through `type_prop(SubmitRequest, "approval", Approved)`.
2. `Box<Approved>`: reaches `Approved` through the type argument. `Box` has no property rows and keeps `/members_omitted`.
3. `Envelope<string>`: no property rows, `/members_omitted`.
4. `class Derived extends Base<Approved>`, where `Derived` is not generic: has `inherited: Approved`. `class Derived2<T> extends Base<Approved>`: not expanded.
5. List TypeScript `private`, `protected`, optional, `readonly`, getter and function-typed properties with their correct marks. Omit static members and methods on the instance. A method-only interface gets `/methods_omitted` with zero property rows. In separate fixtures put the only `Approved` in a `#approval` field and in a `[key]: Approved` property with a `unique symbol` key. Both get `/members_omitted`, including when the class also declares a method.
6. An interface with only data properties: property rows and no incomplete reason.
7. An interface with an index signature, one with a call signature, and one with both plus properties. Expect index rows for the first and third, `/signatures` for the second and third, and property rows for the third.
8. The declared class with `self: this` has a property edge to its own ID. In the eligibility test, two apparent references specialized with different trailing `this` arguments must both be ineligible, even if they have the same ID.
9. Mutually recursive `interface A { b: B }` and `interface B { a: A }`: both expanded, extraction terminates.
10. A workspace interface augmented from a package's `declare module` block, a workspace interface declared in a `.d.ts` file, and a workspace `declare global { interface Window { app: App } }`: none expanded, all `/members_omitted`.
11. `Array<Approved>` and `Promise<Approved>`: `/external_members`, and `Approved` reachable through the argument.
12. For `type Alias = SubmitRequest`, assert expansion under the target name when the checker erases the alias. Separately use an alias for which the checker retains alias metadata (for example a named array alias): retain that name but classify omissions using the underlying target.
13. A class declared inside a generic function: not expanded, because of the outer type parameter.

14. Put identical ambient module declarations in separate fixtures under `node_modules` and in a workspace source file. Neither is expanded; expect `/external_members` and `/members_omitted`, respectively. A symlink to a workspace package must have the same classification as its physical path.
15. In a package, declare `interface Base {}` and `interface Request extends Base {}`. In workspace source, augment only `Base` with `approval: Approved`. `Request` remains `/external_members`; the strict rule must report “cannot tell”, not absence.

**Prelude.** On in-memory facts, require `type_reaches_unknown_contents` for a type with a non-method omission reason and for a type that reaches one through `type_child`, and not for a methods-only type. A positive `type_contains` match through a type argument takes precedence in the strict rule. The extraction and conflict tests cover which TypeScript types get which reason.

Update the existing extraction and engine opacity tests, the `a5-structural-types` fixture and `docs/examples.md` together. Keep a negative case that is known not to contain the target and a separate generic or declaration-file case that must report “cannot tell”. Do not remove the opacity assertions to make the suite pass.

**Identity and determinism.**

* Every type ID present at baseline is present with the same ID, on the fixtures and on the Zod G3 fixture with a type-demanding rule.
* Reversed file order gives identical type facts.
* The multi-fixture `TestRequestedRelationsMatchFullCollection` has rows for `/methods_omitted` and `/external_members`, and single-relation demand gives identical rows and anchors.

**Conflict.** Share `class Derived extends Base {}` between two groups. Add a data property to the workspace `Base` in only one group via module augmentation. In each group alone, assert the same `Derived` ID and different inherited property lists. In the combined result assert `/conflict` and no property rows for `Derived`. Keep the separate part 1 function-alias fixture for the invalid return row.

### Measurements to record in the pull request

Measure on the same machine as the baseline, in the same session:

* **Zod G3 fixture with a type-demanding rule:** extraction time, peak RSS, retained types, `type_prop` rows, conflict count, and Mangle time for `type_contains` over signature parameters. Fail the change if extraction is more than 10% slower or peak RSS more than 30% higher than baseline. Round 2 measured −3% and +18%.
* **One application repository:** the same numbers.
* **`pnpm bench:g3`:** finding and order hashes identical to the baseline. The G3 rules do not demand type structure.

### Whole-repository gates

* `scripts/sync-tsgo.sh` clean.
* `go vet $(go list ./... | grep -v /internal/tsgo/internal/)`, `go test -count=1 ./...` and `go test -race -count=1 ./engine/... ./backend/... ./server/... ./cmd/...` pass.
* `BuilderVersion` matches `packages/lintai/package.json`, and the producer stamp and vocabulary version are bumped in `backend/typescript/backend.go`.
* `pnpm build`, all JS package tests, `pnpm smoke:npm`, `pnpm smoke:oxlint` and `testdata/consumer-module` pass.
* Golden files: run `LINTAI_UPDATE_GOLDEN=1 go test ./cmd/lintai -run TestGoldenParity`. Allow expected property rows, marks, omission changes and facts or locations for types newly reachable through those properties. Trace each new entity to an expected edge. Reject unrelated changes and changes to existing anonymous method rows or IDs.

## Done when

* Part 1 is merged and released, and the reproduction test passes on `main`.
* Part 2's tests and gates pass on macOS arm64 and Linux, and the measurements are recorded in its pull request.
* `docs/api.md` and the release notes describe the three reasons, the new prelude predicates and the known limits.

# LintAI named member properties specification

* **Status:** proposal
* **Baseline:** `8b9fd37`
* **Contract change:** part 1 none; part 2 moves `ts-vocabulary/4` to the next vocabulary version. `specs/type-assertion-facts.md` and `specs/argument-binding-facts.md` also propose a vocabulary bump; the proposal that merges later takes the next number.
* **Evidence:** `lintai-named-member-measurements-2026-12-08.md` (round 1) and `lintai-named-member-round2-2026-12-08.md` (round 2), both measured on `8b9fd37`. This spec implements round 2's variant E.
* **Platforms:** Linux and macOS, x64 and arm64. Windows stays out of scope.

Copy this document into the repository as `specs/named-member-properties.md` before writing code.

This spec has two parts, delivered as two pull requests in order:

1. A bug fix on its own: conflicted type facts must not emit structure rows with empty values.
2. The feature: property rows for non-generic workspace classes and interfaces, and a split of the omission reasons.

Part 1 must merge first, because part 2 makes conflicts more frequent.

## Part 1: no structure rows from conflicted type facts

### Problem

When two observations of one type ID disagree, `mergeTypeFact` (`internal/tsgo/lintaiapi/types.go`) keeps the kind but drops the structure and marks the fact `/conflict`. `emitSnapshot` in `backend/typescript/facts.go` then writes `ts.type_sig_returns(id, "")` for any fact of kind `function`, without checking that the fact still has a return type. The validator rejects the empty entity, and the run fails.

Round 2 reproduced this on unmodified `main`: a one-line function type alias, shared by a program with `strictNullChecks: true` and one with `strictNullChecks: false`, makes `lintai facts` and `lintai check` exit 2. Neither Zod nor member expansion is needed. In practice, any function type that two tsconfig groups see differently triggers it.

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
* **Expanding declared generic types adds little.** Variant D gave rows to declared generic types such as `Box<T>`, with a link from each instantiation. It cleared 179 of Zod's 682 affected parameter positions against E's 177, at a higher rule-evaluation cost, and needed a new relation. It is out of scope here.

### Which types get property rows

A class or interface type gets property rows when all of these hold:

1. **It has no type parameters.** The underlying declared type has no type parameters of its own (`AsInterfaceType().TypeParameters()` is empty) and none from an enclosing declaration (`OuterTypeParameters()` is empty). It is not a reference with type arguments, apart from the checker's implicit `this` argument.
2. **It is declared only in workspace source files.** Every declaration of its symbol has origin kind `source_file` from `declarationOrigin`. A type with any declaration in a declaration file, a package, the default library or an ambient module block does not qualify. This includes a workspace interface that a package augments, and a workspace `.d.ts` file.
3. **It is not an enum.** Enums keep their current treatment.

Decide eligibility from the underlying class or interface declaration, also when a type alias names the type. In `structureShape`, the class-or-interface branch currently returns early when `shape.named` is already set by an alias. Change it so an eligible type gets property rows in both paths, and keeps the alias name when there is one.

### Which members are listed

Use `e.checker.GetPropertiesOfType(t)`, as `anonymousObjectShape` does. It returns the instance members, including inherited ones with the base's type arguments applied.

* **Include:** data properties and accessors, including `private`, `protected`, optional and `readonly` members. A getter/setter pair is one property. A property with a function type is a property.
* **Skip:** names for which `isInternalSymbolName` is true, which is the existing filter, and any symbol with `ast.SymbolFlagsMethod`.
* **Per property:** apply the same `RemoveMissingOrUndefinedType` for optional members, and the same optional and readonly marks, as `anonymousObjectShape`.
* **Signatures:** if the type has call, construct or index signatures, add `/signatures`, as `anonymousObjectShape` does. Do not list them.

Factor out the property loop of `anonymousObjectShape` and call it from both places, so that anonymous and named types cannot drift apart.

There is no per-type property cap. Round 1 found no workspace class or interface on Zod with more than 62 eligible properties. Section "Known limits" records what this leaves open.

### Identity

Type IDs do not change. A named type's key is built from its declaration IDs and type arguments, not its members, so adding properties changes no key. Round 2 confirmed that every baseline type ID was retained under E.

Two observations of an expanded type that list different properties merge to `/conflict` through the existing `mergeTypeFact`. On Zod, E produced 89 such conflicts, all across tsconfig groups. They come from test files that augment Zod's classes, and from groups with different `lib` settings, which give `Array` and other library types different identities. Both application repositories had none. Removing these conflicts means observing each type only in the program that owns its file; that is a separate change.

### Incomplete reasons

A class or interface type has exactly one of these reasons:

| Reason | Meaning |
|---|---|
| `/methods_omitted` | The type has property rows, and it has methods that are not listed. |
| `/members_omitted` | Members are not listed, and at least one declaration is in the workspace. This covers generic workspace classes and interfaces, workspace `.d.ts` files, and library or package types that a workspace file augments. A rule cannot tell what the type holds. |
| `/external_members` | Members are not listed, and every declaration is in the default library or in a package under `node_modules`. |

An expanded type with no methods has none of the three.

For `/external_members`, "outside the workspace" means origin kind `lib` or `package`. A workspace package that resolves through a symlink to a workspace path counts as workspace. An ambient module block in a workspace file counts as workspace.

The reason `/external_members` exists is that an external type cannot name a workspace type except through a type argument, which `type_arg` already represents. `Approved[]` reaches `Approved` through `Array`'s argument, and `Array`'s unlisted members are not an unknown for a rule that asks whether the parameter holds `Approved`. An augmentation that adds a workspace declaration moves the type to `/members_omitted`, which keeps this sound.

Enums and the other reasons keep their current meaning.

Add `/methods_omitted` and `/external_members` to the `Reason` argument of `ts.type_incomplete` in `backend/typescript/schema.mg`, and the constants next to `IncompleteMembersOmitted` in `types.go`.

### Prelude

Add after `type_reaches_incomplete` in `backend/typescript/prelude.mg`:

```
Decl type_contents_unknown(Type).
type_contents_unknown(T) :- type_incomplete(T, R), R != /methods_omitted, R != /external_members.
Decl type_reaches_unknown_contents(Type).
type_reaches_unknown_contents(T) :- type_contents_unknown(T).
type_reaches_unknown_contents(T) :- type_child(T, C), type_reaches_unknown_contents(C).
```

`type_reaches_unknown_contents(T)` holds when some type reachable from `T` might contain a value that the type graph does not show. A strict rule that asks "does this parameter hold X" reports a finding when `type_contains(P, X)` holds. It reports "cannot tell" when `type_reaches_unknown_contents(P)` holds and `type_contains(P, X)` does not.

`type_reaches_incomplete` is unchanged and still counts every reason.

### Demand gating

No new relation. `type_prop`, `type_prop_optional`, `type_prop_readonly` and `type_incomplete` already map to `typeOperations` in `relation_operations.go`. Property types of expanded types must be retained by `keepReachableTypes` through `Props`, as anonymous properties are. Confirm this rather than assuming it.

### Documentation

* **`docs/api.md`:** update `ts.type_prop` to "Property of an anonymous object type, or of a non-generic class or interface declared only in workspace source files. Methods are not listed." Update `ts.type_incomplete` with the three reasons and their meanings. Add `type_contents_unknown` and `type_reaches_unknown_contents` to the prelude table, with the strict-rule pattern above.
* **Changelog:** list the property rows for named types, the three reasons and the new prelude predicates.
* **Known limits:** add the section below to the documentation of the type relations.

### Known limits

* **Generic classes and interfaces stay unlisted.** A fixed-type property of a generic interface is not visible: `interface Envelope<T> { approval: Approved; payload: T }` used as `Envelope<string>` keeps `/members_omitted`, so a strict rule reports "cannot tell" for it. Round 2's variant D would cover this case and can be added later without undoing this change.
* **Per-type cost is not bounded.** The limits bound which types are expanded, not the cost of one type. A single declared property with a very large mapped or conditional type can still be slow to key.
* **`type_contains` is slower on type-heavy code.** On Zod its evaluation went from 0.7 s to 1.4 s, because the graph is denser. On both application repositories it did not change.

### Tests

**Extraction (`internal/tsgo/lintaiapi`).** Use the round 2 fixtures and assert exact rows:

1. Functions `a` to `e` from round 1: all five reach `Approved` through `type_contains`, `e` through `type_prop(SubmitRequest, "approval", Approved)`.
2. `Box<Approved>`: reaches `Approved` through the type argument. `Box` has no property rows and keeps `/members_omitted`.
3. `Envelope<string>`: no property rows, `/members_omitted`.
4. `class Derived extends Base<Approved>`, where `Derived` is not generic: has `inherited: Approved`. `class Derived2<T> extends Base<Approved>`: not expanded.
5. A class with `private`, `protected`, `#private`, `static`, optional, `readonly`, a getter, a function-typed property and a method. Listed: the private, protected, optional, readonly, getter and function-typed members, with the correct marks. Not listed: `#private`, `static` and the method. The type has `/methods_omitted`, not `/members_omitted`.
6. An interface with only data properties: property rows and no incomplete reason.
7. An interface with an index signature, one with a call signature, and one with both plus properties: `/signatures`, plus property rows where there are properties.
8. A class with a property `self: this`.
9. Mutually recursive `interface A { b: B }` and `interface B { a: A }`: both expanded, extraction terminates.
10. A workspace interface augmented from a package's `declare module` block, a workspace interface declared in a `.d.ts` file, and a workspace `declare global { interface Window { app: App } }`: none expanded, all `/members_omitted`.
11. `Array<Approved>` and `Promise<Approved>`: `/external_members`, and `Approved` reachable through the argument.
12. A type alias naming an eligible interface: expanded, with the alias name kept.
13. A class declared inside a generic function: not expanded, because of the outer type parameter.

**Prelude.** `type_reaches_unknown_contents` holds for the parameters of `Envelope<string>`, the `.d.ts` interface, the `Window` case and a conflicted type. It does not hold for `SubmitRequest`, `Approved[]`, `Promise<Approved>`, or a class with methods but no other omission.

**Identity and determinism.**

* Every type ID present at baseline is present with the same ID, on the fixtures and on the Zod G3 fixture with a type-demanding rule.
* Reversed file order gives identical type facts.
* The multi-fixture `TestRequestedRelationsMatchFullCollection` has rows for `/methods_omitted` and `/external_members`, and single-relation demand gives identical rows and anchors.

**Conflict.** A fixture with two tsconfig groups, where one includes a file that augments a workspace class with an extra property and the other does not: the class is `/conflict`, with no property rows and no invalid row. This depends on part 1.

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
* Golden files: regenerate with `LINTAI_UPDATE_GOLDEN=1`, and confirm by reviewing the diff that it only adds property rows, adds or changes incomplete reasons, and changes nothing else.

## Done when

* Part 1 is merged and released, and the reproduction test passes on `main`.
* Part 2's tests and gates pass on macOS arm64 and Linux, and the measurements are recorded in its pull request.
* `docs/api.md` and the changelog describe the three reasons, the new prelude predicates and the known limits.

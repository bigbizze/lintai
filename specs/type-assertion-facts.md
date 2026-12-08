# LintAI type assertion facts specification

* **Status:** proposal
* **Baseline:** `7776dc9` (`0.11.2` merged)
* **Contract change:** `ts-vocabulary/4` to `ts-vocabulary/5`
* **Platforms:** Linux and macOS, x64 and arm64. Windows stays out of scope.

## 1. Problem and objectives

The TypeScript producer has no fact for type assertions. A rule cannot find `x as T`, `<T>x`, `x!` or `x satisfies T`, so no rule can report a cast.

The motivating case is the npm package `semantic-values`. It brands data values only at the type level. In `src/semantic.ts`, `Brand<T, Id>` is `ReadonlyData<T> & Nominal<T, Id, "brand">`, `Mint<T, Id>` is `Nominal<T, Id, "mint">`, and `Nominal` is a non-exported type alias. The cast `'usr_b2' as unknown as UserId` in `fixtures/agent-mistakes/mistakes/cast.ts` compiles, runs and writes. `docs/LINT.md` and the fixture README record that no lintai 0.11.2 rule can report it. A rule of the form "no assertion whose target type contains a `semantic-values` `Nominal`, outside the definition modules" needs assertion facts that join to the existing `ts.type_*` graph.

Generic rules need the same facts:

* no `as any`;
* no `as unknown as T` double casts;
* no assertion to a named domain type outside the domain.

### Objectives

1. Publish one site per assertion expression in a primary file, with its syntax form.
2. Link the asserted (target) type and the operand (source) type to the existing `ts.type_*` entities by type ID.
3. Make unresolved target and source types explicit. Do not publish an unresolved type as `/any`.
4. Link an assertion to the assertion that is its direct operand, so a rule can find double casts.
5. Keep the demand-gating invariant of `0.11.2`: the rows of a relation requested alone are equal to its rows in full collection, with equal anchor support.

### Not in this proposal

* No data-flow analysis. `const u = x as unknown; u as T` is two unrelated assertions.
* No change to how the type graph classifies error types outside assertions (see section 13, question 3).
* No new entity ID scheme. Assertion sites use `site-v1`.
* No patch to `internal/tsgo/internal/`. `scripts/sync-tsgo.sh` must stay clean.

## 2. Read first

* `backend/typescript/schema.mg`: base relations and reporting roles.
* `backend/typescript/prelude.mg`: `type_child`, `type_contains`, `type_reaches_incomplete`.
* `backend/typescript/facts.go`: `emitSnapshot`, the site loop (line 115), `typeFacts` (line 486).
* `internal/tsgo/lintaiapi/snapshot.go`: `walkFacts` (line 1618), `callSourceFor` (line 2066), `collectTypeRef` (line 2784), `buildSnapshotForGroup` (line 975), `buildSnapshotAttempt` (line 662), `mergeSnapshot` (line 1423), `sortSnapshot` (line 1504).
* `internal/tsgo/lintaiapi/source_sites.go`: `sourceNodeID` (line 19), `registerSite` (line 35).
* `internal/tsgo/lintaiapi/types.go`: `emitFunctionType` (line 161), `typeLocation` (line 315), `keywordTypeKinds` (line 531), `classifyType` (line 550), `keepReachableTypes` (line 926).
* `internal/tsgo/lintaiapi/relation_operations.go`: `relationOperations`, `operationsForRelations`, `needsWalkFacts`.
* `internal/tsgo/lintaiapi/semantic.go`: `addDeclaration` (line 702), as the model for explicit type uncertainty.
* `internal/tsgo/internal/checker/checker.go`: `errorType` and `unresolvedType` (lines 1015-1016), `checkNonNullAssertion` (line 10867), `checkSatisfiesExpression` (line 10989), `checkAssertion` (line 12540), `isErrorType` (line 27260).
* `internal/tsgo/internal/parser/reparser.go`: JSDoc cast reparsing (lines 384-393, 402-458, `makeNewCast` at 682); `parser/jsdoc.go` line 100 (reparse runs only in JavaScript files).
* `specs/lintai-refactor-implementation-r6.md` sections 7.2 (site population), 7.4 (type roots) and 7.7 (demand).
* `specs/lintai-0.11.2-implementation.md` sections 3 and 4 (demand oracle and gating table).

## 3. Current behaviour that the design depends on

### 3.1 Sites

`registerSite` gives a syntax node the ID `site:` plus the hash of `site-v1`, the canonical file, the syntax kind name and the token span (`source_sites.go:19-33`). It records the owner from `callSourceFor` and a null tracking key (`trackNull`, `tracking.go:212`). `emitSnapshot` publishes `ts.site`, `ts.site_owner` or `ts.site_attribution_unsupported`, and the `ts.location` row and anchor for every registered site (`facts.go:115-124`). A new family that calls `registerSite` gets site rows, owner attribution and anchor support with no other work.

Because the kind name is part of the ID, an assertion node and its operand get different IDs even when their spans are equal. This matters for JSDoc casts (section 5.2).

### 3.2 Types and type roots

A type ID is the hash of a canonical key (`typeID`, `types.go:336`). The same checker type gets the same ID from every root and in every group. `emitFunctionType` records the facts of a type and of every type that it reaches, and returns the ID. When `typeStructure` is off, it returns the ID only (`types.go:168-170`).

Types are published only when a root reaches them. Today the roots are function signature parameters and returns and exported declaration types (`keepReachableTypes`, `types.go:924-966`, called at `snapshot.go:775` in `tsconfig` mode). Section 7.4 of the r6 spec defines the same population. A type that only an assertion mentions is therefore not published today, so this proposal must add assertion roots.

A type has location support only when it is a named type declared in a workspace source file (`typeLocation`, `types.go:315`). The schema marks types `arg_report_support(Type, "optional")`.

### 3.3 Error types look like `any`

The checker represents an unresolved type with intrinsic types that have the `Any` flag: `errorType` ("error") and `unresolvedType` ("unresolved") (`checker.go:1015-1016`). Its own `isErrorType` also treats an `Any` type with an alias as an error type (`checker.go:27260`). `classifyType` checks `keywordTypeKinds` first, so it publishes all of these as `/any` (`types.go:531-556`). The demand oracle records the effect for signatures: "The checker normally supplies even unresolved annotations as error types" (`demand_oracle_test.go:76-81`).

For assertions this is not acceptable. A rule "no `as any`" would report `x as Missing`, and a fail-closed Brand rule could not tell a missing target from a real `any`. Section 6.3 defines explicit detection.

### 3.4 Demand

`operationsForRelations` combines the private operation flags of each requested relation. An unknown name enables all operations (`relation_operations.go`). The comment above the table says: "Type rows need both signature and exported-declaration roots so that their structure and locations do not depend on which root first exposed a type." Section 7.7 of the r6 spec says: "A request for globally enumerable type facts must collect every defined ordinary type root." `TestRequestedRelationsMatchFullCollection` and `TestRelationOperationsCoversAllBaseRelations` enforce the table.

### 3.5 JSDoc casts in JavaScript files

In a JavaScript file only (`parser/jsdoc.go:100`), the parser rewrites JSDoc casts into ordinary assertion nodes:

* `/** @type {T} */ (x)` and `/** @type {T} */ return x;` become an `AsExpression` whose type node is a reparsed clone (`reparser.go:384-393`).
* `/** @satisfies {T} */` on a variable statement, variable declaration, property, shorthand property, return statement, parenthesized expression, export assignment or JS assignment statement (`exports.x = ...`, `this.x = ...`) becomes a `SatisfiesExpression` (`reparser.go:402-458`).

`makeNewCast` gives the new node the span of its operand (`reparser.go:682-691`). The cloned type node has `ast.NodeFlagsReparsed`. The checker uses that flag to tell a JSDoc cast from a source cast (`checker.go:12576`). `walkFacts` already visits these nodes, because the reparsed node replaces the operand as the child of its parent.

### 3.6 Freshness

A generation is reused only when the sorted relation list is equal and its observations have not changed (`backend.go:180-195`, `generation.go:17-20`). Compiler observations come from `Snapshot.CompilerInputs`, which record every file that the compiler read (unioned with workspace scope observations in `generation.go:69-73`). Assertion facts read only primary source text and checker types of the same program.

## 4. Public contract

### 4.1 New base relations

Add a section "A.10 Type assertions" to `docs/api.md`:

| Predicate | Ordered arguments | Meaning |
|---|---|---|
| `ts.type_assertion/2` | `Site:E!, Form:N` | One row per assertion expression in a primary file. Form is /as, /angle_bracket, /non_null, /satisfies, /jsdoc_type or /jsdoc_satisfies. |
| `ts.type_assertion_const/1` | `Site:E!` | The assertion is a const assertion (`as const`, `<const>`, JSDoc `@type {const}`). It has no type rows. |
| `ts.type_assertion_target/2` | `Site:E!, Type:E?` | Known asserted type: the written type, the `satisfies` constraint, or the non-null result type. |
| `ts.type_assertion_source/2` | `Site:E!, Type:E?` | Known type of the operand at that location, before the assertion. |
| `ts.type_assertion_incomplete/3` | `Site:E!, Part:N, Reason:N` | Part /target or /source is /unresolved or /unsupported. A known target row can remain when only part of the written type is unresolved. |
| `ts.type_assertion_operand/2` | `Site:E!, Inner:E!` | The operand of Site, after parentheses are removed, is the assertion site Inner. |

Cardinality:

* Each assertion site has exactly one `type_assertion` row.
* `type_assertion_const` occurs only with Form /as, /angle_bracket or /jsdoc_type.
* A const site has no `type_assertion_target`, `type_assertion_source` or `type_assertion_incomplete` rows.
* A non-const site has at most one target row, at most one source row, and at most one incomplete row per part. When the target row is absent, a `type_assertion_incomplete(Site, /target, _)` row exists. The same applies to the source.
* A site has at most one `type_assertion_operand` row. Inner is distinct from Site and always has a `type_assertion` row.
* Every assertion site has a `ts.site` row and either `ts.site_owner` or `ts.site_attribution_unsupported`, through the existing site table.

### 4.2 `backend/typescript/schema.mg`

Add after `type_ref_target`:

```prolog
Decl type_assertion(Site, Form)
  descr [
    extensional(),
    doc("Assertion expression in a primary file; /as, /angle_bracket, /non_null, /satisfies, /jsdoc_type or /jsdoc_satisfies."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Form, "Form"),
    arg_representation(Form, "name"),
    arg_allowed_name(Form, "as"),
    arg_allowed_name(Form, "angle_bracket"),
    arg_allowed_name(Form, "non_null"),
    arg_allowed_name(Form, "satisfies"),
    arg_allowed_name(Form, "jsdoc_type"),
    arg_allowed_name(Form, "jsdoc_satisfies")
  ].

Decl type_assertion_const(Site)
  descr [
    extensional(),
    doc("Const assertion; it has no target, source or incomplete rows."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required")
  ].

Decl type_assertion_target(Site, Type)
  descr [
    extensional(),
    doc("Known asserted type: written type, satisfies constraint or non-null result."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional")
  ].

Decl type_assertion_source(Site, Type)
  descr [
    extensional(),
    doc("Known operand type at the assertion, before the assertion applies."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional")
  ].

Decl type_assertion_incomplete(Site, Part, Reason)
  descr [
    extensional(),
    doc("Target or source type evidence is /unresolved or /unsupported; a known target can remain."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Part, "Part"),
    arg_representation(Part, "name"),
    arg_allowed_name(Part, "target"),
    arg_allowed_name(Part, "source"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "unresolved"),
    arg_allowed_name(Reason, "unsupported")
  ].

Decl type_assertion_operand(Site, Inner)
  descr [
    extensional(),
    doc("The operand of Site, without parentheses, is the assertion site Inner."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Inner, "Inner"),
    arg_role(Inner, "entity"),
    arg_report_support(Inner, "required")
  ].
```

Both `Site` and `Inner` are sites, so their support is required. A type is located only when it is a named workspace source type (section 3.2), so `Type` support is optional, as in `signature_param` and `declaration_type`.

### 4.3 `backend/typescript/prelude.mg`

Add one helper:

```prolog
Decl type_assertion_cast(Site).
type_assertion_cast(Site) :- type_assertion(Site, /as), !type_assertion_const(Site).
type_assertion_cast(Site) :- type_assertion(Site, /angle_bracket), !type_assertion_const(Site).
type_assertion_cast(Site) :- type_assertion(Site, /jsdoc_type), !type_assertion_const(Site).
```

`type_assertion_cast` holds for the forms that replace the operand type with a written type without an assignability check. `satisfies` checks assignability and keeps the operand type. `x!` removes `null` and `undefined` only. A const assertion writes no type. Rules that forbid casts use this helper. Rules that need another set join `type_assertion` directly.

### 4.4 Documentation text that changes

* In `docs/api.md` (lines 257 and 284) and `backend/typescript/schema.mg` (line 107), the paragraph "Source syntax has one `ts.site` identity..." and the `ts.site` doc string refer to the site population. State that assertion expressions are sites.
* Add `ts.type_assertion_cast(Site)` to the prelude table.
* The sentence "Types are rooted in function-signature observations and exported-declaration type subjects" becomes "... exported-declaration type subjects and type assertion targets and sources."

## 5. Syntax forms and classification

`walkFacts` classifies a node with these rules. The first matching row wins.

| Node | Condition | Form | Target | Source |
|---|---|---|---|---|
| `AsExpression` | `node.Type() != nil && node.Type().Flags & ast.NodeFlagsReparsed != 0` | /jsdoc_type | `GetTypeFromTypeNode(node.Type())` | `GetTypeAtLocation(node.Expression())` |
| `AsExpression` | otherwise | /as | `GetTypeFromTypeNode(node.Type())` | `GetTypeAtLocation(node.Expression())` |
| `TypeAssertionExpression` | always | /angle_bracket | `GetTypeFromTypeNode(node.Type())` | `GetTypeAtLocation(node.Expression())` |
| `SatisfiesExpression` | `node.Type() != nil && node.Type().Flags & ast.NodeFlagsReparsed != 0` | /jsdoc_satisfies | `GetTypeFromTypeNode(node.Type())` | `GetTypeAtLocation(node.Expression())` |
| `SatisfiesExpression` | otherwise | /satisfies | `GetTypeFromTypeNode(node.Type())` | `GetTypeAtLocation(node.Expression())` |
| `NonNullExpression` | always, including optional chains such as `a?.b!` | /non_null | `GetTypeAtLocation(node)` | `GetTypeAtLocation(node.Expression())` |

For a non-const `as` or angle-bracket assertion, `GetTypeAtLocation(node)` returns the same type as `GetTypeFromTypeNode(node.Type())`, because `checkAssertion` returns the type from the type node (`checker.go:12565`). Use `GetTypeFromTypeNode` so that the target and the partial unresolved check in section 6.3 read the same type node.

`GetTypeAtLocation` on the operand gives the flow-narrowed type at that location. That is the type the assertion acts on.

### 5.1 Const assertions

`ast.IsConstAssertion(node)` is true for an `AsExpression` or `TypeAssertionExpression` whose type node is the bare reference `const` (`ast/utilities.go:2596`). It also matches a reparsed JSDoc `@type {const}` cast, because that cast is an `AsExpression`.

For a const assertion, publish `type_assertion` with its form and `type_assertion_const`. Do not resolve or publish target or source types. The reasons:

* The asserted type is not written. It is the literal type of the operand (`checkAssertion` returns `getRegularTypeOfLiteralType(exprType)`, `checker.go:12560`). A rule about written target types cannot match it.
* Const assertions are common on large configuration and route tables. Their literal object types would add many type rows for no known rule.

A rule that wants to forbid `as const` reads `ts.type_assertion_const` directly. Section 13 lists this as an open decision.

### 5.2 JavaScript files and JSDoc

JavaScript files are in scope: `internal/workspace/files.go` selects `.js` and `.jsx`, and the synthetic config sets `allowJs: true` and `checkJs: false` (`syntheticConfig`, `snapshot.go:1299`). `checkJs` does not affect `GetTypeAtLocation` or `GetTypeFromTypeNode`.

* `/** @type {T} */ (x)` and `/** @type {T} */ return x;` are /jsdoc_type sites.
* `/** @satisfies {T} */` in the places listed in section 3.5 is a /jsdoc_satisfies site.
* `/** @type {T} */ const x = y;` is a declaration annotation, not a cast. The parser does not create an assertion node for it, and it has no row.
* A JSDoc cast has the span of its operand (section 3.5). Its location and diagnostic range are the operand range, not the comment. The ID is still distinct from the operand's site ID because the kind name differs. For `/** @type {T} */ (f())`, the call site and the assertion site have equal ranges and different IDs.

TypeScript-only syntax in a JavaScript file (`x as T`, `x satisfies T`, `x!`) produces a JS-syntax diagnostic in the parser (`checkJSSyntax`, `parser.go:6855-6860`), not a parse error in `file.Diagnostics()`. The parser still builds the node, so it is classified by the same table. In `.jsx` and `.tsx` files, `<T>x` is parsed as JSX, not as `TypeAssertionExpression` (`parser.go:5155-5161`).

### 5.3 Nested and double assertions

Compute the operand link with `ast.SkipParentheses(node.Expression())` (`ast/utilities.go:880`). If the result is one of the four assertion kinds, compute `operandID := e.sourceNodeID("site", "site-v1", operand)`. When `operandID != ""` and `operandID != key`, publish `type_assertion_operand(Site, Inner)`. `walkFacts` registers Inner when it visits that child, so the ID always has a site row.

The `operandID != key` guard prevents a self-loop when a reparsed JSDoc cast wraps an assertion of the same AST kind with the exact same span (for example two `@type` tags in one comment `/** @type {A} @type {B} */ (x)`, or JS `/** @type {A} */ (x as B)`). Under `site-v1`, both nodes share one ID and `mergeByEntityID` keeps the outer observation visited first.

| Source | Sites | Operand rows |
|---|---|---|
| `'a' as unknown as UserId` | outer `as UserId`, inner `as unknown` | (outer, inner) |
| `(x as unknown) as T` | outer, inner | (outer, inner) |
| `<T><unknown>x` | outer, inner | (outer, inner) |
| `x! as T` | outer /as, inner /non_null | (outer, inner) |
| `(x satisfies A) as B` | outer /as, inner /satisfies | (outer, inner) |
| JS `/** @type {T} */ (/** @type {unknown} */ (x))` | outer, inner /jsdoc_type | (outer, inner) |
| `f(x as A) as B` | outer, inner | none: the operand is a call |

When the inner assertion is a non-const `/as`, `/angle_bracket`, `/jsdoc_type` or `/non_null` with a resolved target, the source type of the outer assertion equals the target type of the inner assertion, with the same type ID. When the inner assertion is `/satisfies` or `/jsdoc_satisfies`, the inner expression keeps the operand type (`checker.go:10998`), so the outer source type is the type of the inner operand, not the `satisfies` constraint. When the inner assertion is const, it has no target row, while the outer source is the literal type of the const expression.

### 5.4 Syntax that is not an assertion

* The definite assignment mark `let x!: T` and `x!: T` on a class property. These are declaration modifiers, not `NonNullExpression` nodes.
* Type predicates and assertion signatures (`x is T`, `asserts x is T`).
* Generic call type arguments (`f<T>(x)`).
* Annotated declarations (`const x: T = y`).

## 6. Target and source types

### 6.1 Linking to `ts.type_*`

Resolve each checker type with `e.emitFunctionType(t, origin)` (`types.go:161`), with the origin of the walk. This gives:

* the same canonical type ID that signatures and declaration types use, so `type_assertion_target(S, T)` joins `ts.type_kind`, `ts.type_named`, `ts.type_child`, `ts.type_contains` and the rest;
* type facts for the type and its represented children when `typeStructure` is on;
* the existing depth truncation, `/other`, `/members_omitted` and `/conflict` behaviour. A truncated or unsupported target type is a known target. Its limits are in `ts.type_incomplete` on the type entity, not in `type_assertion_incomplete`. Rules use `ts.type_reaches_incomplete(T)` for them.

### 6.2 New type roots

Add assertion targets and sources to the type roots:

* In `keepReachableTypes` (`types.go:926`), visit `Target` and `Source` of every retained `TypeAssertion`, after the signature and declaration loops.
* Update the type-roots sentence in `docs/api.md` (section 4.4 above).

New roots can add type rows and can add structure observations for an existing type ID from another owner context. If those observations disagree, the existing merge publishes `/conflict` for that type (`mergeTypeFact`, `types.go:1005`). This is truthful evidence and needs no special handling, but it can change results of existing rules that read `type_incomplete`. Section 11.5 requires a check.

### 6.3 Unresolved and unsupported types

Add one helper in `lintaiapi` that matches the checker's error types without patching the vendored checker:

```go
// unresolvedType matches the checker's error and unresolved intrinsic types
// and its isErrorType alias rule. classifyType publishes them as /any.
func unresolvedType(t *checker.Type) bool {
	if t.Flags()&checker.TypeFlagsAny == 0 {
		return false
	}
	if t.Alias() != nil {
		return true
	}
	name := t.AsIntrinsicType().IntrinsicName()
	return name == "error" || name == "unresolved"
}
```

Apply it as follows:

| Case | Result |
|---|---|
| Target or source checker type is nil | No row for that part. `type_assertion_incomplete(Site, Part, /unsupported)`. |
| Target type is unresolved, for example `x as Missing` | No target row. `type_assertion_incomplete(Site, /target, /unresolved)`. |
| Target type resolves, but a type reference inside the type node is unresolved, for example `x as Box<Missing>` | Target row. Also `type_assertion_incomplete(Site, /target, /unresolved)`. |
| Source type is unresolved, for example `missingName as T` | No source row. `type_assertion_incomplete(Site, /source, /unresolved)`. |
| `x as any` | Target row with `type_kind /any`. No incomplete row. |

For the partial case, walk the target type node and call `GetTypeFromTypeNode` on each descendant `TypeReference`, `TypeQuery`, `ImportType`, `IndexedAccessType` and `ThisType` node. If any result is unresolved, add the incomplete row. (Const assertions do not enter this path; a bare `const` inside a non-const type node such as `Box<const>` is an unresolved type reference.) A source type has no type node, so an unresolved part inside a resolved source type is not detected. That is the same limit that signatures have today (section 13, question 3).

/non_null has no type node. Its target is unresolved when its operand is unresolved, so both parts get a row.

Sort and deduplicate the incomplete rows by part and reason, as `sortedAmbientOrigins` (`snapshot.go:1529`) does.

## 7. Extraction changes (`internal/tsgo/lintaiapi`)

### 7.1 Snapshot

Add to `snapshot.go`:

```go
// TypeAssertion is one assertion expression in a primary file.
type TypeAssertion struct {
	EntityID    string
	SemanticKey string
	FilePath    string
	Form        string
	Const       bool
	// Target and Source are type IDs, or "" when the type is not known.
	Target     string
	Source     string
	Incomplete []TypeAssertionUncertainty
	// Operand is the site ID of the assertion that is the operand, or "".
	Operand string
	Range   SourceLocation
}

type TypeAssertionUncertainty struct{ Part, Reason string }
```

Add `TypeAssertions []TypeAssertion` to `Snapshot` and `typeAssertions []TypeAssertion` to `extractor`. In `buildSnapshotForGroup`, copy it into the partial snapshot. In `mergeSnapshot`, use `mergeByEntityID` as for `TypeRefs`. In `sortSnapshot`, sort by `SemanticKey`. A primary file has one owner, so one site has one observation.

### 7.2 Collection

In `walkFacts` (`snapshot.go:1618`), after the type-reference and call switch, add:

```go
if e.operations.assertions && isTypeAssertionNode(node) {
	e.collectTypeAssertion(node, currentFunction, origin)
}
```

`isTypeAssertionNode` is true for `AsExpression`, `TypeAssertionExpression`, `SatisfiesExpression` and `NonNullExpression`. Place this as its own `if` block, matching the `suspensions`, `accesses`, `imports` and `functionRefs` guards in `walkFacts`.

`collectTypeAssertion` follows `collectTypeRef` (`snapshot.go:2784`):

1. Call `e.validateOrigin(origin, "collectTypeAssertion", node)`. Return when the file is not primary.
2. Classify the form and the const flag (section 5).
3. Register the site: `key := e.registerSite(node, e.callSourceFor(node, owner))`. Owner attribution is the same as for other sites, including instance field initializers and `/unsupported_context`.
4. Compute the operand link (section 5.3).
5. When `e.operations.assertionTypes` is on and the site is not const, resolve the target and source (sections 5 and 6) under `origin`. Add the time to `e.timing.types`. Increment a new `assertionTypes` counter in `semanticOperationVisits` so tests can check that the work is skipped.
6. Append the `TypeAssertion`.

### 7.3 Emission (`backend/typescript/facts.go`)

After the `TypeRefs` loop:

```go
for _, item := range snapshot.TypeAssertions {
	id := str(item.SemanticKey)
	form, err := name(item.Form)
	if err != nil {
		return err
	}
	b.output.Add(b.relations["type_assertion"], id, form)
	if item.Const {
		b.output.Add(b.relations["type_assertion_const"], id)
	}
	if item.Target != "" {
		b.output.Add(b.relations["type_assertion_target"], id, str(item.Target))
	}
	if item.Source != "" {
		b.output.Add(b.relations["type_assertion_source"], id, str(item.Source))
	}
	for _, uncertainty := range item.Incomplete {
		part, err := name(uncertainty.Part)
		if err != nil {
			return err
		}
		reason, err := name(uncertainty.Reason)
		if err != nil {
			return err
		}
		b.output.Add(b.relations["type_assertion_incomplete"], id, part, reason)
	}
	if item.Operand != "" {
		b.output.Add(b.relations["type_assertion_operand"], id, str(item.Operand))
	}
}
```

The site table supplies the location and anchor of the site. Do not add a second location call.

## 8. Demand gating

### 8.1 New operation flags

Add two flags to `semanticOperations` and set both in `allSemanticOperations`:

* `assertions`: walk assertion nodes, register their sites, and record form, const flag and operand link. It needs `functions` for owner attribution, as `typeRefs` does.
* `assertionTypes`: resolve target and source types and their uncertainty. It implies `assertions`.

Update `operationsForRelations` to combine both flags, and `needsWalkFacts` to include `assertions`.

### 8.2 Table entries

| Relation or group | Operations |
|---|---|
| `type_assertion`, `type_assertion_const`, `type_assertion_operand` | `{functions, assertions}` |
| `type_assertion_incomplete` | `{functions, assertions, assertionTypes}` |
| `type_assertion_target`, `type_assertion_source` | `typeOperations` |
| `typeOperations` | add `assertions`, `assertionTypes` |
| `declarationTypeOperations` | add `assertions`, `assertionTypes` |
| `locationOperations` | add `assertions`, `assertionTypes` |
| `siteOperations` | add `assertions` |

The reasons:

* `type_assertion_target` and `type_assertion_source` rows contain type entities. Their anchor support comes from `typeFacts`, which needs `typeStructure`. `typeOperations` already has it.
* Every group that sets `typeStructure` must collect every type root (r6 section 7.7). Without assertion roots, `ts.type_kind` requested alone would miss types that only an assertion reaches, and the demand oracle would fail. After this change, the rule is: an entry with `typeStructure` also has `assertionTypes`.
* `type_assertion_incomplete` needs type resolution but no type facts. `emitFunctionType` returns IDs without facts when `typeStructure` is off.
* `ts.site` rows now include assertion sites, so `siteOperations` needs `assertions`. It does not need `assertionTypes`.
* `ts.location` covers sites and located types, so it needs both.

### 8.3 Cost

Two existing costs change:

* Suites that demand any `ts.type_*`, `signature_param`, `signature_returns`, `declaration_type*` or `location` relation now run `walkFacts` with `assertions` and resolve two types per non-const assertion. Before, a type-only suite could skip `walkFacts`.
* Suites that demand `ts.site` or `ts.site_owner` publish more site rows. `x!` is frequent in strict TypeScript code.

Suites that demand only module, function, import or call relations do not change. Section 11.5 requires measurements.

## 9. Freshness, identity and tracking

* **Inputs.** Assertion facts read primary source text and checker types of the program that the generation already built. Every file the compiler reads is already in `Snapshot.CompilerInputs` and validated by `observe.Set.Changed` (`generation.go:17-20`). No new observation kind is needed.
* **Reuse.** A generation is reused only for an equal relation list (`backend.go:184`). A rule pack that adds assertion relations causes one new extraction, as any other demand change does.
* **Site identity.** Assertion sites use `site-v1` (`source_sites.go:19`). An edit that moves an assertion changes its ID, as for any other site.
* **Tracking.** `registerSite` calls `trackNull`, so assertion anchors have a null tracking key and a description with a source preview, as other sites have. `BuildSnapshotReusingTracking` needs no change.
* **Type identity.** Type IDs are canonical keys. The same type from an assertion and from a signature has one ID.
* **Ownership.** Each primary file is walked once, under its effective owner (`buildSnapshotForGroup`, `snapshot.go:1084-1102`). Assertion types are resolved in that owner's checker, as calls are.

## 10. Example rule programs

### 10.1 `semantic-values` brand casts

This rule reports a cast whose target type contains a `semantic-values` `Nominal`, in a file outside the definition modules. The `contains_brand` closure follows `type_child` backward from the brand types, so it does not build the all-pairs closure.

In `semantic-values`, `UserId` is `Brand<string, typeof userIdIdentity>`, which expands to `string & Nominal<string, typeof userIdIdentity, "brand">`, perhaps under an alias name. The intersection member `Nominal<...>` is a named type with origin `"semantic-values"` and origin kind `/package` when the package is in `node_modules` (`externalModule`, `snapshot.go:2617`). Different brands are different instantiations and have different type IDs.

```ts
import { z } from "zod";
import { dl, rule } from "@lintai/sdk";

export const config = z.object({ definitionGlobs: z.array(z.string().min(1)).min(1) });

export default rule<z.infer<typeof config>>("semantic.no-brand-casts")
	.version(1)
	.facts(({ env }) => ({ definition_glob: env.definitionGlobs.map((pattern) => [pattern]) }))
	.program(dl`
		Decl definition_glob(Pattern) descr [extensional()].
		Decl allowed(File).
		allowed(File) :- ts.site(_, File), definition_glob(Pattern), lintai.glob(File, Pattern).

		Decl brand(Type).
		brand(T) :- ts.type_named(T, "semantic-values", "Nominal"), ts.type_origin_kind(T, /package).
		Decl contains_brand(Type, Brand).
		contains_brand(T, T) :- brand(T).
		contains_brand(T, B) :- ts.type_child(T, C), contains_brand(C, B).

		Decl scoped(Site, File).
		scoped(Site, File) :- ts.type_assertion_cast(Site), ts.site(Site, File), !allowed(File).
		Decl source_brand(Site, Brand).
		source_brand(Site, B) :- ts.type_assertion_source(Site, S), contains_brand(S, B).

		Decl violation(Site, File).
		violation(Site, File) :- scoped(Site, File), ts.type_assertion_target(Site, T),
			contains_brand(T, B), !source_brand(Site, B).
		Decl indeterminate(Site, File, Reason).
		indeterminate(Site, File, Reason) :- scoped(Site, File),
			ts.type_assertion_incomplete(Site, /target, Reason).
	`)
	.report("violation", "indeterminate")
	.expectNonEmpty("brand")
	.message((row, ctx) => ctx.assertion_id === "violation"
		? `${row.File} casts a value to a semantic type outside the definition modules`
		: `Cannot read the target type of this cast (${row.Reason})`);
```

Behaviour:

* `'usr_b2' as unknown as UserId` reports the outer assertion. Its target contains the brand. Its source is `unknown`, which does not.
* `'usr_a1' as UserId` reports.
* `maybeId as UserId`, where `maybeId: UserId | undefined`, does not report, because the source type already contains the same brand. This allows narrowing casts from unions that include the brand; it also means casts from the non-branded branch of such a union (for example `undefined` when typed as `UserId | undefined`, or a number when typed as `UserId | number`) are not reported.
* `maybeId!` does not report. /non_null is not in `type_assertion_cast`.
* `value satisfies UserId` does not report. `satisfies` cannot create a brand.
* `fn as (input: string) => UserId` reports, because `type_child` follows function returns. Such a cast also creates brand values without the producer.
* `x as UserIdTypo` reports `indeterminate` with `/unresolved`.
* `.expectNonEmpty("brand")` fails with a premise error if no brand type is in the type graph, for example after `semantic-values` renames `Nominal`. Exported definitions such as `export type UserId` put the brand in the graph through their declaration types.

A stricter variant adds `indeterminate` rows for targets that satisfy `ts.type_reaches_incomplete(T)`. That variant also reports casts to library classes with omitted members, so it is not the default.

### 10.2 No `as any`

```ts
import { dl, rule } from "@lintai/sdk";

// Casts to any switch off type checking for the value.
export default rule("arch.no-as-any")
	.version(1)
	.program(dl`
		Decl violation(Site).
		violation(Site) :- ts.type_assertion_cast(Site), ts.type_assertion_target(Site, T),
			ts.type_kind(T, /any).
	`)
	.report("violation")
	.message(() => "Do not assert a value to any");
```

`x as Missing` does not report, because an unresolved target has no row (section 6.3). JS `/** @type {any} */ (x)` reports.

### 10.3 No `as unknown as T`

```ts
import { dl, rule } from "@lintai/sdk";

// A cast through unknown or any hides an incompatible conversion.
export default rule("arch.no-double-cast")
	.version(1)
	.program(dl`
		Decl top(Type).
		top(T) :- ts.type_kind(T, /unknown).
		top(T) :- ts.type_kind(T, /any).
		Decl violation(Site).
		violation(Outer) :- ts.type_assertion_cast(Outer), ts.type_assertion_operand(Outer, Inner),
			ts.type_assertion_cast(Inner), ts.type_assertion_target(Inner, T), top(T).
	`)
	.report("violation")
	.message(() => "Do not cast through unknown or any");
```

The anchor is the outer assertion, so the diagnostic range covers the whole expression. A cast through a variable (`const u = x as unknown; u as T`) is not reported. A rule that wants that case can report every cast whose source has `type_kind /unknown`, at the cost of reporting casts of `unknown` inputs such as parsed JSON.

### 10.4 No assertion to a domain type outside the domain

```ts
import { dl, rule } from "@lintai/sdk";

// Only domain code may assert a value to a domain type.
export default rule("arch.domain-type-casts")
	.version(1)
	.program(dl`
		Decl domain_type(Type, Name).
		domain_type(T, Name) :- ts.type_named(T, Origin, Name), ts.type_origin_kind(T, /source_file),
			lintai.glob(Origin, "src/domain/**").
		Decl violation(Site, Name).
		violation(Site, Name) :- ts.type_assertion_cast(Site), ts.site(Site, File),
			!lintai.glob(File, "src/domain/**"), ts.type_assertion_target(Site, T), domain_type(T, Name).
	`)
	.report("violation")
	.message((row) => `Only domain code may assert a value to ${row.Name}`);
```

This matches the target type itself. To also match `as Order[]` or `as Order | null`, replace the last premise with a backward closure over `ts.type_child`, as in 10.1.

## 11. Tests

### 11.1 Extraction (`internal/tsgo/lintaiapi`)

Add `assertions_test.go`, using the helpers of `types_test.go` and `facts_test.go`. One case per behaviour:

1. **Forms.** `x as T`, `<T>x`, `x!`, `a?.b!`, `x satisfies T`, JS `/** @type {T} */ (x)`, JS `/** @type {T} */ return x;` and JS `/** @satisfies {T} */ const v = {...}` give exactly one row each, with the forms of section 5. JS `/** @type {T} */ const x = y;` gives no row.
2. **Const.** `[1, 2] as const`, `<const>{ a: 1 }` and JS `/** @type {const} */ ([1])` give `type_assertion_const` and no target, source or incomplete rows.
3. **Any versus unresolved.** `x as any` has a target with `type_kind /any` and no incomplete row. `x as Missing` has no target row and `/target /unresolved`. `x as Box<Missing>` and `x as Box<User["missing"]>` have a target row and `/target /unresolved`. `missingName as T` has no source row and `/source /unresolved`. `missingName!` has neither target nor source row, and both `/target /unresolved` and `/source /unresolved`. This protects section 6.3 against a change to `classifyType` or the checker's error types.
4. **Nesting.** Each row of the table in section 5.3 gives the listed operand rows. For `'a' as unknown as T`, the outer source ID equals the inner target ID. For `(x satisfies A) as B`, the outer source ID is the type of `x`, not `A`. For JS `/** @type {A} @type {B} */ (x)`, there is no self-loop in `type_assertion_operand`.
5. **Ownership.** An assertion at module level is owned by the module. One in a function is owned by the function. One in an instance field initializer of a class with no constructor has `/instance_construction`.
6. **JSDoc site identity.** `/** @type {T} */ (f())` gives a call site and an assertion site with equal ranges and different IDs. Only the call site has `call_site`.
7. **Type join.** For `export type UserId = ...` and `x as UserId` in another file, the target ID equals the `declaration_type` type ID of the exported alias.
8. **Roots.** In `tsconfig` mode, a type that only an assertion reaches stays in `Snapshot.Types` after `keepReachableTypes`.
9. **Brand.** A workspace with `node_modules/semantic-values/index.d.ts` that declares a non-exported `Nominal` and exported `Brand` and `Mint` as in `src/semantic.ts`, and `'usr_a1' as UserId`. The target reaches a type with `type_named(T, "semantic-values", "Nominal")` and `type_origin_kind(T, /package)`. This pins how the pinned checker presents `Brand<string, Id>`.

### 11.2 Demand

* `TestRelationOperationsCoversAllBaseRelations` (`internal/tsgo/lintaiapi/relation_catalog_test.go`) passes with the six new keys.
* Update `TestUnknownRelationEnablesAllOperations` (`internal/tsgo/lintaiapi/relation_operations_test.go`) to check `ops.assertions && ops.assertionTypes`.
* Add to `internal/tsgo/lintaiapi/relation_operations_test.go` (in `package lintaiapi`, which has access to `relationOperations`): every `relationOperations` entry with `typeStructure` also has `assertionTypes`, and every entry with `assertionTypes` has `assertions`. This protects the root rule of section 8.2 against later edits to the table.
* Extend `TestDemandSkipsCollectors` (`internal/tsgo/lintaiapi/relation_operations_test.go`): add a non-const assertion to its `main.ts` fixture and assert `visits.assertionTypes > 0` and `len(full.TypeAssertions) > 0` in full collection; then check:
  * `"module"` and `"fn"` alone: the `assertionTypes` counter stays 0 and `walkFacts` is not called.
  * `"type_assertion"` alone: assertion sites are collected and the `assertionTypes` counter stays 0.
* Extend the `src/main.ts` workspace in `testDemandOracleFixtures` (`backend/typescript/demand_oracle_test.go`) so that full collection populates every new relation: an `as` cast to a type not reachable from any function signature or exported declaration (to verify assertion type-root parity), a nested `as unknown as` cast, a const assertion, a non-null assertion, `satisfies`, and `value as MissingType` for `type_assertion_incomplete`. The existing row and anchor parity checks then cover the new relations, `ts.site`, `ts.location` and every `ts.type_*` relation with assertion roots. Do not add exemptions.

### 11.3 Relation examples

Add family `a10-type-assertions` under `testdata/fixtures/relation-examples/`, with the four rules of section 10 in `rules/`:

* `workspace/tsconfig.json` with `strict`, `allowJs` and `"include": ["src"]` (so `src/legacy/cast.js` is included in `tsconfig` mode).
* `workspace/lintai.toml` with `[rule."semantic.no-brand-casts"]` and `options = { definitionGlobs = ["src/semantic/**"] }` (no `[rules]` table, so `testpack.Build` supplies the pack while `semantic.no-brand-casts` receives its required `definitionGlobs` option).
* `workspace/node_modules/semantic-values/` with `package.json` and a minimal `index.d.ts` (as in 11.1 case 9). `a2-imports` already commits a fixture `node_modules`.
* `src/semantic/user-id.ts` defines `UserId` and contains an allowed `UserId` cast. Keeping `UserId` outside `src/domain/` prevents `arch.domain-type-casts` from reporting `maybeId as UserId` in `src/app/allowed.ts`.
* `src/domain/order.ts` defines `Order` and contains an allowed `Order` cast.
* `src/app/allowed.ts` contains `maybeId!`, `value satisfies Order`, `{ a: 1 } as const` and `maybeId as UserId` from `UserId | undefined`.
* `src/app/violation.ts` contains `'usr_a1' as UserId`, `'usr_b2' as unknown as UserId`, `x as any` and `x as Order`.
* `src/app/incomplete.ts` contains `x as UserIdTypo`.
* `src/legacy/cast.js` contains `/** @type {any} */ (input)`.

Add the family to `TestRelationExamples` (`cmd/lintai/main_test.go`) with the planted violations by file and line. Add each rule source as one exact block to `docs/examples.md`, and add the rule paths to `docSources` in `engine/docs_test.go`.

### 11.4 Goldens

Run `go test ./cmd/lintai -run TestGoldenParity`. If any golden in `testdata/golden/` (`workspace-facts.txt`, `npm-smoke-facts-tsconfig.txt`, `npm-smoke-facts-walk.txt`, `workspace-diagnostics.json`) changes, regenerate with `LINTAI_UPDATE_GOLDEN=1 go test ./cmd/lintai -run TestGoldenParity` and review that the only changes are new assertion rows, new assertion sites and their locations, and types that assertion roots add. (The current golden fixtures contain no assertions, so zero diffs are expected.)

### 11.5 Whole-repository gates and measurements

* Zero diffs in `internal/tsgo/internal/` and no new patches in `internal/tsgo/patches/` (`scripts/sync-tsgo.sh` stays clean).
* `go vet $(go list ./... | grep -v /internal/tsgo/internal/)`, `go test -count=1 ./...` and `go test -race -count=1 ./observe/... ./engine/... ./backend/... ./server/... ./cmd/...` pass.
* `pnpm build`, all JS package tests, `pnpm smoke:npm`, `pnpm smoke:oxlint` and `testdata/consumer-module` pass.
* `pnpm bench:g3`: finding and order hashes are equal to `7776dc9`. If a hash changes, the PR names the rule and shows the new type evidence (for example a new `/conflict`) that caused it.
* Record in the PR description, on Zod: the number of assertion sites by form; cold `lintai check` time for Suites A, B and C of the 0.11.2 spec before and after; and the number of type rows before and after for Suite C.

## 12. Versioning and release

* In `backend/typescript/backend.go` `describe()`, change the contract version to `"ts-vocabulary/5"` and bump the implementation stamp (`"typescript-producer-owner-context-2"` to `"typescript-producer-owner-context-3"`).
* The producer description is part of the catalog identity, so locked repositories must review the upgrade, then run `lintai build-rules` and `lintai lock`, as for `ts-vocabulary/4` in the 0.11.1 spec section 4.3.
* Release notes: the six relations, the helper, the new `ts.site` population, the new type roots, and the measured cost.
* Outside this repository: `semantic-values` can then ship `lint/no-brand-casts.ts` (section 10.1), and update `docs/LINT.md` and the agent-mistake fixture README, which now say that no rule can report casts.

## 13. Open questions

1. **Const assertions have no type rows.** Section 5.1 gives the reasons. If a rule needs the type of a const literal, add the rows later as an additive change. The alternative is to publish them now and accept the extra type rows.
2. **One family for four kinds of syntax.** `satisfies` and `x!` are not casts, but they share the target and source shape, and a single family lets rules choose with `Form`. The alternative is separate relations per kind.
3. **Error types elsewhere stay `/any`.** Signature parameters, returns and declaration types still publish unresolved types as `/any` (section 3.3). This proposal handles only assertions. A follow-up could publish `type_incomplete(T, /unresolved)` for error types. That needs its own decision, because error types currently share the ID of `any`.
4. **Type-root cost.** Section 8.2 adds assertion roots to every group with `typeStructure`, so type-only suites now walk source files. This follows the r6 rule that a type request collects every root. If the measured cost is too high, the alternative is a separate type population for assertions, but that breaks the join with the existing `ts.type_*` entities that this proposal exists to provide.
5. **JSDoc cast range.** A JSDoc cast is reported at its operand range (section 5.2). Covering the comment needs a range that no current site uses.
6. **Target release.** This is a contract change (`ts-vocabulary/5`). The release number is not set here.

## 14. Done when

* All tests and gates in section 11 pass on macOS arm64 and Linux.
* The demand oracle covers every new relation with no exemption and passes with row and anchor parity.
* The `a10-type-assertions` family reports the planted violations of the four example rules, including the `semantic-values` brand case and `as unknown as T`.
* `docs/api.md`, `docs/examples.md` and the prelude table describe the new relations and helper.
* The PR description records the measurements of section 11.5.

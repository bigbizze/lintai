# LintAI argument binding facts specification

* **Status:** proposal
* **Baseline:** `7776dc9` (`0.11.2` merged)
* **Contract change:** `ts-vocabulary/4` to the next vocabulary version. `specs/type-assertion-facts.md` also proposes `ts-vocabulary/5`. The proposal that merges second takes the next number (section 14).
* **Platforms:** Linux and macOS, x64 and arm64. Windows stays out of scope.

## 1. Problem and objectives

The TypeScript producer publishes call sites, call targets and function signatures. It does not publish the arguments of a call. It also does not publish which function contains another function. Two kinds of rule fail because of this.

The motivating case is the npm package `semantic-values`. Its rule `semantic.mint-confirmed` (`lint/mint-confirmed.ts`) reports a function that has a `Mint` parameter and does not call `confirm` or `covers` in its body. `confirm(value, subject)` and `covers(value, subject)` are members of `MintDefinition` in `src/semantic.ts`. With lintai 0.11.2 facts the rule has two limits, which `docs/LINT.md` records:

1. **The rule cannot tell which parameter a call confirms.** A function that takes two mints passes when it confirms one of them. A function passes when it confirms a different value, for example `Approved.confirm(loadOther(), subject)`. The rule needs the arguments of the `confirm` call, and it needs to know that argument 0 is a reference to a specific parameter.
2. **A call in a nested callback does not count.** In `items.map(item => Approved.confirm(p, item))`, the `confirm` call site is owned by the arrow function, not by the outer function. The rule reports the outer function. `ts.fn_container` does not help. It is a display name joined with dots, a string and not an entity. It skips unnamed function expressions and arrow functions, and it is absent for positional functions such as callbacks.

Other rules need the same facts:

* "An operation must call `authorize` with its own actor parameter, not with a constant or another value."
* "A handler must pass its request parameter to the audit call."
* "A function that receives a transaction must pass it to every repository call that it makes."

A third gap is in declaration facts. The `semantic-values` rule `semantic.writes-through-operations` (`lint/writes-through-operations.ts`) resolves each configured write with `resolveExportedDecl` and kinds `[function]`. Then it joins `ts.call_declaration(Site, Target)` to that target. For `export const insert = () => ...` and `export const insert = function () {...}`, the export target is the variable declaration, with kind `/variable`. `call_declaration` selects the declaration of the arrow function or function expression, not the variable. So the rule rejects these writes today with "missing or unsupported declaration". `ts.declaration_fn` already links some variable declarations to their initializer function (section 3.7). But it has no incompleteness evidence, it links a `let` binding that a later statement assigns again, and its absence does not tell `memo(fn)` from a value that is not a function. A rule cannot report a wrapped write as uncertain, so it must report it as missing or skip it.

### Objectives

1. Publish the arguments of each call site, with their positions, as sites. Make the positions that are not known explicit.
2. Link an argument that is a plain identifier to the parameter that the identifier refers to, by function and position.
3. Mark aliases and destructured parameters as unsupported. Do not omit them without evidence.
4. Mark parameters that the function body assigns, so a rule does not treat a reassigned binding as the original value.
5. Publish the function or module that owns each collected function, with the same attribution rules as `ts.site_owner`.
6. Link an exported `const` variable declaration to the collected function that is its direct initializer. Give explicit evidence when the variable can hold a function that lintai does not link.
7. Keep the demand-gating invariant of `0.11.2`: the rows of a relation requested alone are equal to its rows in full collection, with equal anchor support.

### Non-goals

* **No points-to analysis.** lintai does not compute which values a variable, property or return value can hold.
* **No alias analysis.** `const m = p; confirm(m)` is marked unsupported. lintai does not follow the initializer of `m`.
* **No data flow through calls, returns, properties or containers.** `confirm(ctx.mint)`, `confirm(get(p))` and `confirm(pair[0])` have argument rows but no parameter binding.
* **No execution claims.** A function nested in another function is not proof that it runs. A callback that is never called still has an owner.
* **No `arguments` object analysis.** In non-strict JavaScript, writes through `arguments[i]` change parameters. This proposal does not detect them.
* **No value tracking for variable initializers.** lintai does not follow `export const insert = memo(fn)`, `export const insert = impl`, `export const insert = cond ? a : b` or a later `insert = other`. These get incomplete rows, not links (section 8).
* **No initializer rows for other export forms.** `export default () => ...` is an `/export_expression` declaration, and CommonJS `exports.insert = fn` is a `/property` declaration. Neither is a variable declaration, so neither gets rows.
* No new entity ID scheme. Argument sites use `site-v1`.
* No patch to `internal/tsgo/internal/`. `scripts/sync-tsgo.sh` must stay clean.

## 2. Read first

* `backend/typescript/schema.mg`: base relations and reporting roles, in particular `site_owner`, `site_attribution_unsupported`, `signature_param` and `fn_value_escape`.
* `backend/typescript/prelude.mg`: `site_in_fn`, `calls`, `references`.
* `backend/typescript/facts.go`: `emitSnapshot`, the function loop (line 74), the site loop (line 115), the call and escape loops (lines 173-197).
* `internal/tsgo/lintaiapi/snapshot.go`: `semanticOperations` (line 496), `indexFunctions` (line 1589), `walkFacts` (line 1618), `instanceInitializerOwner` (line 1710), `classConstructorOwner` (line 1723), `functionSyntax` (line 1784), `collectFunction` (line 1831), `callSourceFor` (line 2066), `collectCall` (line 2116), `recordRuntimeCall` (line 2126), `collectEscapingCallbacks` (line 2206), `createsFunctionValue` (line 2258), `matchFnRef` (line 2428), `functionTypes` (line 2843), `mergeSnapshot` (line 1423), `sortSnapshot` (line 1504), `mergeByEntityID` (line 1557), and `expressionFunctionBinding` (line 3205).
* `internal/tsgo/lintaiapi/semantic.go`: `collectSemanticExports` (line 310), `addDeclarationMetadata` (line 625), `addDeclaration` (line 702), `linkDeclarationFunction` (line 759), `declarationKind` (line 1236).
* `packages/sdk/src/ts.ts`: `resolveExportedDecl` (line 117).
* `internal/tsgo/lintaiapi/source_sites.go`: `sourceNodeID` (line 19), `registerSite` (line 35).
* `internal/tsgo/lintaiapi/relation_operations.go`: `relationOperations`, `operationsForRelations`, `needsWalkFacts`.
* `internal/tsgo/internal/ast/utilities.go`: `IsAssignmentTarget` and `GetAssignmentTarget` (lines 229-275), `OEKSatisfies` (line 831), `OEKAll` (line 836), `SkipOuterExpressions` (line 868), `GetRootDeclaration` (line 1224), `IsVarConstLike` (line 1317), `IsThisParameter` (line 1422).
* `internal/tsgo/internal/checker/checker.go`: `GetNonNullableType` (line 19116), `GetSymbolAtLocation` (line 32249). `checker/exports.go`: `GetSignaturesOfType` (line 189), `GetTypeOfSymbol` (line 197). `checker/services.go`: `GetShorthandAssignmentValueSymbol` (line 502). `checker/flow.go`: `isSymbolAssigned` (line 2663), which is not exported.
* `specs/lintai-refactor-implementation-r6.md` sections 3.4 (identity), 3.5 (one lexical-owner relation), 7.2 (site population), 7.7 (demand) and 9 (invocations and callbacks).
* `specs/archive/lintai-0.11.2-implementation.md` sections 3 and 4 (demand oracle and gating table).
* `specs/type-assertion-facts.md`: a proposal in the same series. Section 14 of this document covers the overlap.

## 3. Current behaviour that the design depends on

### 3.1 Sites and owners

`registerSite` gives a syntax node the ID `site:` plus the hash of `site-v1`, the canonical file, the syntax kind name and the token span (`source_sites.go:19-33`). It records the owner that `callSourceFor` computes and a null tracking key. `emitSnapshot` publishes `ts.site`, either `ts.site_owner` or `ts.site_attribution_unsupported`, and the `ts.location` row and anchor of every registered site (`facts.go:115-124`). Two registrations of one ID with different owners set `siteConflict`, which fails the extraction.

`walkFacts` carries the current owner as a `functionState`. The owner of a node is:

* the function whose body or parameter list contains it (`snapshot.go:1696-1699`);
* for a parameter decorator, the function that contains the decorated function (`decoratorOwner`);
* for a non-static class field initializer, the single constructor with a body, or `/instance_construction` when the class has no constructor, or `/unsupported_context` (`instanceInitializerOwner`, `classConstructorOwner`);
* the module when no function contains it.

`callSourceFor` turns that state into a function key, a module key or an unsupported reason (`snapshot.go:2066-2081`). Section 3.5 of the r6 spec requires this one attribution for every source event.

### 3.2 Call sites and argument sites

`walkFacts` calls `collectCall` for every call, `new` and tagged-template expression, except `import()` and `require()` (`snapshot.go:1671`). `recordRuntimeCall` registers the call site and publishes exactly one of `call_edge`, `external_call` or `call_unresolved`. `ts.call_site` is the union of these three.

`collectEscapingCallbacks` already registers argument nodes as sites, but only for function-valued arguments of external or unresolved calls (`snapshot.go:2206-2245`). It calls `registerSite(argument, source)` with the raw argument node and the owner of the call. This proposal registers every argument in the same way, so an argument that is also a callback has one site ID with both kinds of evidence.

Because the kind name and span define the ID, an argument site can be equal to another site:

* In `f(g())`, the argument site of `f` is the call site of `g`.
* In `accept(helper)`, the argument site is the `fn_ref` site of `helper` (`matchFnRef` uses the identifier node).
* In `items.map(x => work(x))`, the argument site is the `fn_ref` site of the arrow (`recordFnRef` uses the function node).
* In `use(import("./a"))` and `use(require("./a"))`, the argument site is the import site that `collectImport` registers (`snapshot.go:1650-1659`). `collectImport` gives that site a `module_reference` tracking key, not a null key (`snapshot.go:1923-1924`, `trackImport` in `tracking.go:194-201`).

Section 3.4 of the r6 spec allows one site ID with several kinds of evidence.

### 3.3 No relation gives function nesting

* `ts.fn_container(Fn, Name)` is a display name (`containerNameForNode`, `snapshot.go:3253-3285`). It joins with dots the names of the enclosing named classes, function declarations, methods, constructors, and object literals or class expressions that initialize a named variable or property. It is a string and not an entity. It skips unnamed function expressions and arrow functions, and a positional function such as a callback has no container name (`snapshot.go:1821`).
* `ts.references(Outer, Inner)` holds when `Outer` owns an `fn_ref` site to `Inner`. `createsFunctionValue` creates such a site for an inline function expression, arrow function or object-literal method (`snapshot.go:2258-2270`). This is not nesting. A nested function declaration, an immediately invoked function, and a class method in a class declared inside a function have no creation reference. A reference to a module-level function, as in `items.map(check)`, has a row but is not nesting.

### 3.4 Parameter positions

`functionTypes` skips a leading `this` parameter and numbers the other parameters from 0 (`snapshot.go:2851-2861`). `signature_param(Signature, Position, Type)` uses these positions (`facts.go:95-98`). This proposal uses the same numbering, so a parameter position joins `signature_param` directly.

### 3.5 Assignment information in the checker

The checker records whether a parameter is assigned (`isSymbolAssigned`, `flow.go:2663`). The function is not exported, and this proposal does not patch the checker. Section 6.3 computes the same evidence with an AST walk.

### 3.6 Demand

`operationsForRelations` combines the private operation flags of each requested relation. An unknown name enables all operations. `needsWalkFacts` decides if `walkFacts` runs (`relation_operations.go:189`, used at `snapshot.go:1084`). Plain function relations do not run `walkFacts`. `TestRequestedRelationsMatchFullCollection` and `TestRelationOperationsCoversAllBaseRelations` enforce the table.

### 3.7 Exported variables and `declaration_fn`

`collectSemanticExports` calls `addDeclaration` for each export target. For `export const insert = () => ...`, the target node is the `VariableDeclaration`, and `declarationKind` gives it `/variable`. `addDeclaration` looks up the node in `functionNodes` and `functionKeys`. `indexFunctions` registers every lookup node of a function. `expressionFunctionBinding` makes the parent `VariableDeclaration` a lookup node, also through parentheses, `as`, `satisfies` and `!` (`functionSyntax`, `snapshot.go:1807-1818`). So `declaration_fn(Variable, Fn)` is already published for these forms. `TestDeclarationFunctionRequiresDirectCorrespondence` (`internal/tsgo/lintaiapi/semantic_exports_test.go:758`) protects the direct case. In 0.11.2, `/variable` declaration rows come only from export targets. `call_declaration` always selects a function-like node or a signature, never a variable.

A probe at the baseline, with `src/ops.ts` exporting each form and `src/use.ts` calling each export, gives:

| Export | `declaration_fn` of the variable | `call_declaration` of the call | `call_edge` of the call |
|---|---|---|---|
| `const arrow = (x) => x + 1` | the arrow | the arrow | the arrow |
| `const expr = function (x) {...}` | the function expression | the function expression | the function expression |
| `const paren = ((x) => x)` | the arrow | the arrow | the arrow |
| `const sat = ((x) => x) satisfies F` | the arrow | the arrow | the arrow |
| `const cast = ((x) => x) as F` | the arrow | the call signature in `F` | the arrow |
| `const wrapped = memo((x) => x)` | none | the inner arrow | none; `call_unresolved` |
| `let later = (x) => x; later = (x) => x * 2` | the first arrow | the first arrow | none; `call_unresolved` |

The probe has no type-annotated variable. For `export const insert: Write = (row) => db.put(row)`, the type of the symbol is the annotation, so the checker resolves `insert(row)` to the signature in `Write`, as for `cast`. `collectCallDeclaration` then selects that signature (`call_provenance.go:51-60`), which has no `functionNodes` record. `resolveCallTarget` resolves the `const` binding itself through `certainBindingTarget` (`snapshot.go:2515-2564`), so `call_edge` selects the arrow.

Three problems follow:

* `declaration_fn` is an optional link with no incompleteness relation (r6 spec section 7.3). Its absence does not tell `wrapped` from `export const LIMIT = 1`.
* `declaration_fn` links `later` to its first initializer, although the binding changes.
* For `cast` and for a type-annotated variable, `call_declaration` selects the signature of the asserted or annotated type, not the function. A join from `call_declaration` through `declaration_fn` misses the call. `call_edge` reaches the function.

## 4. Public contract

### 4.1 New base relations

Add to section "A.1 Source identity and lexical evidence" in `docs/api.md`, after `ts.fn_async`:

| Predicate | Ordered arguments | Meaning |
|---|---|---|
| `ts.fn_owner/2` | `Fn:E!, Owner:E!` | Unique representable lexical/execution owner of the function's creation: collected function or primary module. Same attribution as `site_owner`. |
| `ts.fn_attribution_unsupported/2` | `Fn:E!, Reason:N` | No representable owner for the function's creation; /instance_construction or /unsupported_context. |

Add to section "A.3 Invocation, provenance and function-value evidence", after `ts.call_declaration_incomplete`:

| Predicate | Ordered arguments | Meaning |
|---|---|---|
| `ts.call_arg/3` | `Site:E!, Position:I, Arg:E!` | Argument at a known 0-based argument position of a call site. Arg is the syntax of the argument, with its own site. Positions at and after a spread argument are not published. |
| `ts.call_args_incomplete/2` | `Site:E!, Reason:N` | The argument list is not fully represented: /spread (a spread argument exists) or /unsupported (tagged template). |
| `ts.param_ref/3` | `Site:E!, Fn:E!, Position:I` | The argument at Site, without parentheses and type-only wrappers, is a plain identifier bound to the parameter at Position of collected function Fn. A binding, not a value claim; see `param_assigned`. |
| `ts.param_ref_unsupported/2` | `Site:E!, Reason:N` | The argument is a plain identifier that can hold a parameter value, but lintai does not track it: /alias, /destructured, /unresolved or /unsupported. |
| `ts.param_assigned/2` | `Fn:E!, Position:I` | The parameter at Position of Fn is the target of an assignment somewhere in its file, including from nested functions, its name is bound again by another parameter or a body-level function declaration, or Fn (or a nested function) contains a direct `eval` call or `with` statement. |

Add to section "A.6 Declaration metadata and optional evidence", after `ts.declaration_fn`:

| Predicate | Ordered arguments | Meaning |
|---|---|---|
| `ts.declaration_initializer_fn/2` | `Declaration:E?, Fn:E!` | Variable declaration in a primary file whose binding is `const`-like and whose initializer, without parentheses and `satisfies`, is the collected function Fn. |
| `ts.declaration_initializer_fn_incomplete/2` | `Declaration:E?, Reason:N` | Variable declaration in a primary file that can hold a function value that is not linked: /call, /reference, /assertion, /mutable or /unsupported. |

Cardinality:

* Each `ts.fn` has exactly one `fn_owner` row, or exactly one `fn_attribution_unsupported` row and no owner. Owner is never Fn itself.
* For each call site that is not a tagged template, `call_arg` has one row for each argument before the first spread argument. Positions are `0..n-1` with no gaps. A call with no arguments, including `new C` without parentheses, has no rows and no incomplete row.
* A call site with a spread argument has one `call_args_incomplete(Site, /spread)` row. A tagged-template site has one `call_args_incomplete(Site, /unsupported)` row and no `call_arg` rows.
* Every `Site` of `call_arg` and `call_args_incomplete` has a `ts.call_site` row.
* Every `Arg` has a `ts.site` row and the same `site_owner` or `site_attribution_unsupported` as its call site.
* `param_ref` and `param_ref_unsupported` rows exist only for `Arg` sites of `call_arg`. An `Arg` has at most one `param_ref` row or at most one `param_ref_unsupported` row, never both.
* In `param_ref(Site, Fn, Position)` and `param_assigned(Fn, Position)`, Fn has a `ts.fn` row, and Position is less than the number of parameters of Fn, without `this`. When Fn has a signature observation, Position is a valid `signature_param` position of it.
* No row of `param_ref` or `param_ref_unsupported` means that the argument is not a plain identifier, or that it is bound to something that cannot hold a parameter value of a running function (section 6.2). It does not mean that the argument value is unrelated to every parameter.
* The population of `declaration_initializer_fn` and `declaration_initializer_fn_incomplete` is every `ts.declaration(D, _, /variable)` row whose syntax node is a `VariableDeclaration` or `BindingElement` in a primary file. Each such D has exactly one `declaration_initializer_fn` row, or exactly one `declaration_initializer_fn_incomplete` row, or neither. Never both.
* Neither row for a D in the population means that the initializer, without parentheses and `satisfies`, is not a function expression or arrow function, and that the checked type of the variable is not callable: it has no call signature, it is not `any` or `unknown`, and it is not a type without signatures that is assignable to the global `Function` type (section 8.2). A declaration outside the population has no rows, and that says nothing.
* In `declaration_initializer_fn(D, Fn)`, Fn has a `ts.fn` row and `ts.declaration_fn(D, Fn)` also holds.

### 4.2 `backend/typescript/schema.mg`

Add after `fn_async`:

```prolog
Decl fn_owner(Fn, Owner)
  descr [
    extensional(),
    doc("Unique representable lexical/execution owner of the function's creation: collected function or primary module."),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(Owner, "Owner"),
    arg_role(Owner, "entity"),
    arg_report_support(Owner, "required")
  ].

Decl fn_attribution_unsupported(Fn, Reason)
  descr [
    extensional(),
    doc("No representable owner for the function's creation; /instance_construction or /unsupported_context."),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "instance_construction"),
    arg_allowed_name(Reason, "unsupported_context")
  ].
```

Add after `call_declaration_incomplete`:

```prolog
Decl call_arg(Site, Position, Arg)
  descr [
    extensional(),
    doc("Argument at a known 0-based position of a call site; positions at and after a spread are not published."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Position, "Position"),
    arg_representation(Position, "integer"),
    arg(Arg, "Arg"),
    arg_role(Arg, "entity"),
    arg_report_support(Arg, "required")
  ].

Decl call_args_incomplete(Site, Reason)
  descr [
    extensional(),
    doc("Argument list is not fully represented: /spread or /unsupported."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "spread"),
    arg_allowed_name(Reason, "unsupported")
  ].

Decl param_ref(Site, Fn, Position)
  descr [
    extensional(),
    doc("Argument is a plain identifier bound to the parameter at Position of Fn; a binding, not a value claim."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(Position, "Position"),
    arg_representation(Position, "integer")
  ].

Decl param_ref_unsupported(Site, Reason)
  descr [
    extensional(),
    doc("Argument identifier can hold a parameter value that is not tracked: /alias, /destructured, /unresolved or /unsupported."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "alias"),
    arg_allowed_name(Reason, "destructured"),
    arg_allowed_name(Reason, "unresolved"),
    arg_allowed_name(Reason, "unsupported")
  ].

Decl param_assigned(Fn, Position)
  descr [
    extensional(),
    doc("The parameter at Position of Fn is an assignment target somewhere in its file."),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(Position, "Position"),
    arg_representation(Position, "integer")
  ].
```

Add after `declaration_fn`:

```prolog
Decl declaration_initializer_fn(Declaration, Fn)
  descr [
    extensional(),
    doc("Const-like variable declaration whose direct initializer, without parentheses and satisfies, is the collected function."),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional"),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required")
  ].

Decl declaration_initializer_fn_incomplete(Declaration, Reason)
  descr [
    extensional(),
    doc("Variable declaration can hold a function value that is not linked: /call, /reference, /assertion, /mutable or /unsupported."),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "call"),
    arg_allowed_name(Reason, "reference"),
    arg_allowed_name(Reason, "assertion"),
    arg_allowed_name(Reason, "mutable"),
    arg_allowed_name(Reason, "unsupported")
  ].
```

`Site`, `Arg` and `Fn` are sites or collected functions, which always have locations, so their support is required. `Owner` is a function or a primary module, as in `site_owner`. `Declaration` has optional support, as in every other `declaration*` relation.

### 4.3 `backend/typescript/prelude.mg`

Add two helpers after `site_attribution_unknown`:

```prolog
Decl fn_within(Inner, Outer).
fn_within(F, F) :- fn(F, _, _).
fn_within(Inner, Outer) :- fn_owner(Inner, Mid), fn(Mid, _, _), fn_within(Mid, Outer).
Decl site_within_fn(Site, Fn).
site_within_fn(Site, Fn) :- site_owner(Site, Inner), fn_within(Inner, Fn).
```

`fn_within(Inner, Outer)` holds when Inner is Outer or is created inside Outer, directly or through other functions. The chain stops at a module owner and at unsupported attribution.

`site_within_fn(Site, Fn)` holds when Fn owns Site, or owns a function that owns Site, at any depth.

### 4.4 Documentation text that changes

* In `docs/api.md` (line 257), replace "A direct callback argument uses its own site and is not an invocation." with "Each call argument before the first spread argument uses its own site. A direct callback argument is not an invocation." The `ts.site` doc string in `backend/typescript/schema.mg` (line 107) points to section 7.2 of the r6 spec and does not change.
* In `docs/api.md` section A.3, the paragraph after the table gains: "`call_arg`, `param_ref` and `fn_owner` are syntactic and lexical evidence. They do not follow values through variables, properties, returns or calls. A nested function is not proof of execution."
* Add `ts.fn_within(Inner, Outer)` and `ts.site_within_fn(Site, Fn)` to the prelude table.
* In `docs/api.md`, after the `declaration_fn` paragraph (line 269), add: "`declaration_initializer_fn` links a `const` variable declaration to the function that is its direct initializer. Unlike `declaration_fn`, its population is closed: a variable declaration in a primary file that can hold a function has a link or `declaration_initializer_fn_incomplete` evidence. To find calls to an exported arrow function, join `ts.call_declaration(Site, D)`, `ts.declaration_fn(D, Fn)` and `ts.declaration_initializer_fn(Variable, Fn)`. When the variable has a type annotation, `call_declaration` selects the signature in the annotation, so also join `ts.call_edge(Site, Fn)` and `ts.declaration_initializer_fn(Variable, Fn)`."
* In section 7.2 of the r6 spec, the `ts.site` population list gains "call arguments".

## 5. Call arguments

### 5.1 Population

For each call site that `recordRuntimeCall` registers, classify the call with the first matching row:

| Call | Rows |
|---|---|
| `TaggedTemplateExpression` | `call_args_incomplete(Site, /unsupported)`. No `call_arg` rows. |
| Call or `new` with no argument list or an empty list | None. |
| Call or `new` with arguments | For each argument `a` at index `i` in `node.Arguments()`: if `ast.IsSpreadElement(a)`, publish `call_args_incomplete(Site, /spread)` and stop. Otherwise register `Arg := registerSite(a, source)` with the source of the call, and publish `call_arg(Site, i, Arg)`. |

This covers optional calls (`a?.b(x)`, `f?.(x)`), `super(x)`, calls in decorators and calls in class field initializers. `import()` and `require()` are not call sites and have no rows.

`Position` is the argument index. It is equal to the parameter position of the callee for arguments before the first spread. The callee can still bind an argument to a rest parameter. A rule reads the callee signature or declaration for that. The `this` argument of `f.call(thisArg, x)` is argument 0 of a call to `Function.call`, not of `f`.

### 5.2 Site identity of arguments

`Arg` is the site of the raw argument node, including parentheses and type-only wrappers. For `confirm((p as Approved), s)`, `Arg` is the site of the parenthesized expression. This keeps the diagnostic range on the whole argument and makes the ID equal to the `fn_value_escape` site of the same argument (section 3.2). Interpretation skips the wrappers (section 6.1), as section 9.3 of the r6 spec requires: "Strip parentheses and type-only wrappers for interpretation while keeping a deterministic source anchor."

The argument site and the call site have the same owner because both use the source of the call. `registerSite` detects any disagreement as a conflict (section 3.1).

An argument node that is itself a literal import call is also an import site (section 3.2). In full collection, `collectImport` replaces the null tracking key of that site with a `module_reference` key. So that the key does not depend on `imports` demand, `collectCallArguments` gives such an argument the same key itself. When `ast.IsImportCall(a)` and its first argument is string-literal-like, it calls `e.trackImport(Arg, a, ImportFormDynamic, specifier)`. When `ast.IsRequireCall(a, true)`, it calls `e.trackImport(Arg, a, ImportFormRequire, specifier)`. `specifier` is the `Text()` of the first argument of `a`, as in `collectImport`. This is syntax only and needs no module resolution. `putTracking` keeps the first non-null key, so full collection gives the same key in either order. A parenthesized argument such as `use((import("./a")))` has a different site and keeps the null key.

## 6. Parameter bindings

### 6.1 Resolution

For each `call_arg(Site, Position, Arg)` row, compute `value := ast.SkipOuterExpressions(argument, ast.OEKAll)`. `OEKAll` removes parentheses, `as` and angle-bracket assertions, `satisfies`, non-null assertions, partially emitted expressions and instantiation expressions (`ast/utilities.go:826-836`). In JavaScript files, JSDoc casts are `AsExpression` nodes inside parentheses (`IsJSDocTypeAssertion`, `ast/utilities.go:810-815`) and are removed too.

If `value` is not an `Identifier`, publish nothing. Otherwise, resolve `symbol := checker.GetSymbolAtLocation(value)` and classify it with the first matching row:

| Binding | Example | Result |
|---|---|---|
| `symbol == nil` | `confirm(missing, s)` | `param_ref_unsupported(Arg, /unresolved)` |
| `symbol.ValueDeclaration() == nil` | `f(undefined)`, an imported binding | None. |
| A `Parameter` with an `Identifier` name, whose function node has a `functionNodes` record and a body | `function f(p) { g(p) }` | `param_ref(Arg, Fn, Position)` |
| A `Parameter` with an `Identifier` name, otherwise | none expected | `param_ref_unsupported(Arg, /unsupported)` |
| A `BindingElement` whose `ast.GetRootDeclaration` is a `Parameter` | `function f({ m }) { g(m) }`, `function f([m]) { g(m) }` | `param_ref_unsupported(Arg, /destructured)` |
| A `VariableDeclaration`, or a `BindingElement` whose root is one, that is inside a function-like node | `const m = p; g(m)`, `for (const x of xs) g(x)`, `catch (e) { g(e) }` | `param_ref_unsupported(Arg, /alias)` |
| A `VariableDeclaration`, or a `BindingElement` whose root is one, that is not inside a function-like node, is not ambient, and for which `ast.IsVarConstLike(root)` is false | `let current; ... g(current)`, a `let` in a top-level block or in `namespace N { ... }` | `param_ref_unsupported(Arg, /alias)` |
| Any other declaration | `const` outside a function, an ambient `declare var` such as `Math`, `JSON` or `process`, function, class, enum, namespace | None. |

A declaration is ambient when `root.Flags & ast.NodeFlagsAmbient` is not zero. The parser sets this flag on every node in a declaration file and on every node under a `declare` modifier (`ast/nodeflags.go:44`).

`Fn` is the `SemanticKey` of the `functionNodes` record of the parameter's parent node. `Position` is the index of the parameter in `node.Parameters()` without a leading `this` parameter (section 3.4). A rest parameter has its own position. A constructor parameter property (`constructor(private actor: Actor)`) is a parameter, so a plain `actor` reference in the constructor resolves to it. `this.actor` is a property access and has no row.

The parameter can belong to any function that encloses the call. In `function f(p) { items.map(x => confirm(p, x)) }`, the result is `param_ref(Arg, f, 0)`, while the call site is owned by the arrow function. Shadowing follows the checker: in `function f(a) { return (a) => g(a) }`, the argument binds to the arrow's parameter.

### 6.2 Why the unsupported classes are drawn here

`/alias` and `/destructured` mark identifiers that can hold a parameter value of a running function, where lintai does not follow the value:

* A variable inside a function can be initialized or assigned from a parameter.
* A `let` or `var` outside every function, including one in a top-level block or a namespace, can be assigned from a parameter by any function in its scope.
* A destructured binding holds a part of a parameter, not the whole parameter.

A `const` outside every function is initialized once when its scope runs, so it cannot hold a parameter value of a function call. A function, class, enum or namespace declaration is not a parameter value. An imported binding has no value declaration in its own file. An ambient `var`, such as the global `Math`, `JSON` or `process` from a declaration file, is provided by the environment, and lintai treats it as it treats an imported binding. Without this exclusion, `Approved.confirm(Math, s)` and every other use of a global as an argument would be `/alias`. These get no row. This is the line between "unsupported" and "not a parameter". A rule that wants to treat imported bindings as unknown can join `ts.import_symbol` itself.

`/unresolved` keeps an unresolved name from looking like a non-parameter. `/unsupported` exists so that a parameter without a collected function is visible. Section 13.1 checks that no fixture produces it.

### 6.3 Parameter assignments

When a parameter relation is requested, `walkFunctions` checks each `Identifier` node whose name is a parameter name of an enclosing function:

1. Let `target` be the node. While `target.Parent` is an outer expression of kind `OEKAll` and `target.Parent.Expression() == target`, set `target = target.Parent`. This is the loop that `functionSyntax` uses (`snapshot.go:1809`). It covers `(p as T) = x`, which `ast.GetAssignmentTarget` does not follow through an `AsExpression`.
2. If `ast.IsAssignmentTarget(target)` is false, stop. `GetAssignmentTarget` covers `=`, compound assignments, `++`, `--`, array and object destructuring assignments, and `for-in` and `for-of` heads (`ast/utilities.go:235-275`).
3. Resolve the symbol. For the name of a `ShorthandPropertyAssignment` in a destructuring assignment, use `checker.GetShorthandAssignmentValueSymbol(parent)`, as `matchFnRef` does. Otherwise use `checker.GetSymbolAtLocation(node)`.
4. If the value declaration is a `Parameter` with an `Identifier` name and a collected function, publish `param_assigned(Fn, Position)`.

A `var` declaration in the function body with the same name as a parameter also assigns the parameter. The binder merges the `var` into the parameter's symbol and keeps the `Parameter` as its value declaration (`binder.go:2562-2571`), so section 6.1 binds later references to the parameter. `ast.IsAssignmentTarget` is false for the name of a `VariableDeclaration` or `BindingElement`, so the steps above do not see these writes. Therefore, when the `Identifier` is the name of a `VariableDeclaration` or `BindingElement`, apply step 3 with `checker.GetSymbolAtLocation(node)` and step 4, but only when the root declaration (`ast.GetRootDeclaration`) is a `VariableDeclaration` that has an initializer or is the variable of a `ForInStatement` or `ForOfStatement`. Examples: `var p = other`, `var [p] = xs`, `var { p } = obj` and `for (var p of xs)`. `var p;` without an initializer does not change the value and gives no row.

A name that the parameter list binds more than once (`function f(a, a)`, `function f(a, { a })`), or that a function declaration directly in the body binds again, leaves the checker one symbol for several bindings. Publish `param_assigned(Fn, Position)` for every identifier parameter with that name. `param_ref` still names the parameter that the checker resolves.

Assignments in nested functions count. This matches the checker's own rule, which treats an assignment in a nested function as an assignment at an unknown time (`flow.go`, comment at line 2696). `param_assigned` is a fact about the parameter, not about a position in the body. A rule that needs "assigned before this call" is out of scope.

A direct `eval` call (a `CallExpression` whose callee, after `ast.SkipOuterExpressions(..., ast.OEKAll)`, is an identifier named `eval`) or a `with` statement in `Fn` or a nested function can assign or shadow any parameter binding in scope. Publish `param_assigned(Fn, Position)` for every non-`this` parameter of every enclosing function on the stack. Uses of the `arguments` object stay excluded from `param_assigned` (section 1, non-goals), although the shared parameter index still tracks `arguments` separately for callback-binding eligibility.

## 7. Function owners

### 7.1 Collection

In `collectFunction` during `walkFunctions`, compute `source := e.callSourceFor(node, currentFunction)`, where `currentFunction` comes from the same `childFunctionOwner` chain as `walkFacts`, and store the owner or reason on the `Function` record. `currentFunction` at that point is the owner of the node itself, not of its body. Publish:

* `fn_owner(Fn, Owner)`, where Owner is `source.key` for a function and `module:<path>` for a module, as `registerSite` computes it (`source_sites.go:44-47`);
* `fn_attribution_unsupported(Fn, source.reason)` when `source.reason` is not empty.

`walkFunctions` visits each primary file once, so every `ts.fn` row gets exactly one owner observation.

### 7.2 Results

Because the owner comes from the same state and the same function as site ownership, `fn_owner(F, O)` equals `site_owner(S, O)` for a site S at the node of F. For an inline function value, S is its `fn_ref` creation site. Section 13.1 tests this equality.

| Source | Owner of the inner function |
|---|---|
| `function outer() { function inner() {} }` | `outer` |
| `function outer() { items.map(x => work(x)) }` | `outer` |
| `function outer() { (() => work())() }` | `outer` |
| `function outer() { class C { m() {} } }` | `outer` for `C.m` |
| `function outer() { return { m() {} } }` | `outer` for the object method |
| `function outer(cb = () => work()) {}` | `outer`, because a parameter default runs in the function |
| `class C { m() { return () => work() } }` at module scope | module for `C.m`; `C.m` for the arrow |
| `class C { constructor() {} h = () => work() }` | the constructor |
| `class C { h = () => work() }` | none; `fn_attribution_unsupported(h, /instance_construction)` |
| `function top() {}` at module scope | module |

The ownership is lexical and describes where a function value is created. It does not say that the function runs, or when.

## 8. Variable initializers

### 8.1 Population

`addDeclaration` is the only path that creates `/variable` declarations (section 3.7). When the `declarationInitializers` operation is on, and the declaration node is a `VariableDeclaration` or `BindingElement` in a primary file (`e.plan.ownedPath(file)`), `addDeclaration` classifies the node after the existing `linkDeclarationFunction` block. A declaration that more than one root exports is classified in each root. The classification is syntactic except for the type test in step 1 below, and step 1 never applies to a function value. So two roots can differ only when one root gives a reason and the other gives no row. The merged result is the reason. Equal observations deduplicate.

### 8.2 Classification

Let `init` be the initializer of a `VariableDeclaration`, and `value := ast.SkipOuterExpressions(init, ast.OEKParentheses|ast.OEKSatisfies)`. `value` is nil when there is no initializer. For a `BindingElement`, `value` is nil, because its initializer is a default value. A function value is a `value` that is a `FunctionExpression` or `ArrowFunction`.

The variable is callable when one of these is true:

* the declaration has no symbol (`node.Symbol()`), or `checker.GetTypeOfSymbol` returns nil for it;
* the type has the `any` or `unknown` flag;
* `checker.GetNonNullableType(type)` has at least one call signature (`checker.GetSignaturesOfType(type, checker.SignatureKindCall)`);
* `checker.GetNonNullableType(type)` is not `never`, has no call signatures and no construct signatures (`checker.SignatureKindConstruct`), and is assignable to the global `Function` type. Get that type with `checker.GetDeclaredTypeOfSymbol(checker.GetGlobalSymbol("Function", ast.SymbolFlagsType, nil))` and test with `checker.IsTypeAssignableTo` (`checker/exports.go:101`, `193`, `423`). This follows `isUntypedFunctionCall` (`checker.go:10172-10176`), which makes the checker accept calls of `Function` and `CallableFunction` values. The construct-signature test keeps `export const Repo = class {}` not callable.

For a union type, test each member with the last two conditions.

Call the checker only when `value` is not a function value. The link itself needs no checker work.

Apply the first matching step:

| Step | Condition | Example | Result |
|---|---|---|---|
| 1 | `value` is not a function value, and the variable is not callable | `export const LIMIT = 1`, `export const Repo = class {}` | None |
| 2 | `ast.IsVarConstLike(node)` is false | `export let insert = () => ...`, `export var insert = memo(fn)` | `/mutable` |
| 3 | The node is a `BindingElement` | `export const { insert } = repo` | `/reference` |
| 4 | `value` is nil | `export declare const insert: Write` | `/unsupported` |
| 5 | `value` is a function value with a `functionNodes` record | `export const insert = () => ...`, `= function () {...}`, `= (() => ...)`, `= (() => ...) satisfies Write` | `declaration_initializer_fn(D, Fn)` |
| 6 | `value` is a function value without a record | none expected | `/unsupported` |
| 7 | `value` is an `AsExpression`, `TypeAssertionExpression` or `NonNullExpression` | `= (() => ...) as Write`, `= <Write>(() => ...)`, JS `= /** @type {Write} */ (() => ...)` | `/assertion` |
| 8 | `value` is a `CallExpression`, `NewExpression` or `TaggedTemplateExpression` | `= memo(() => ...)`, `= wrap(impl)` | `/call` |
| 9 | `value` is an `Identifier`, `PropertyAccessExpression` or `ElementAccessExpression` | `= impl`, `= repo.insert` | `/reference` |
| 10 | Otherwise | `= flag ? a : b`, `= a ?? b` | `/unsupported` |

`Fn` is the `SemanticKey` of the `functionNodes` record of `value`. The function is always collected, because `functionNodes` holds only functions of owned files.

### 8.3 Decisions

* **Parentheses and `satisfies` are skipped.** They do not change the value or its type. When the variable has no type annotation, `call_declaration` of a call to the variable selects the function itself (section 3.7), so the `call_declaration` join in section 12.4 works.
* **A type annotation does not prevent the link.** In `export const insert: Write = (row) => ...`, the value is the function, and the checker checks that the function is assignable to `Write`. But `call_declaration` selects the signature in `Write`, not the function (section 3.7). A rule must also join `ts.call_edge(Site, Fn)` with `declaration_initializer_fn(D, Fn)`, as section 12.4 does.
* **`as`, angle-bracket assertions and `!` are `/assertion`.** The value is the function at run time, but the checker selects declarations from the asserted type, and `call_declaration` cannot reach the function (section 3.7). An assertion can also claim a type that is not related to the function, as in `as unknown as Write`. A rule that wants these variables can join `ts.declaration_fn(D, Fn)` with `ts.call_edge`.
* **Wrapping calls are `/call`.** `memo(fn)` can return `fn`, a new function, or a value that calls `fn` later. lintai does not follow the return value (section 1, non-goals).
* **`let` and `var` are `/mutable`.** Another statement in the module can assign a different function. Imports are read-only, so only the declaring module can assign it. lintai does not walk the module to find such assignments. A `let` that is never assigned again is still `/mutable`.
* **One reason per declaration.** The steps stop at the first match, so a declaration has at most one incomplete row.

### 8.4 Why a new relation

The link of step 5 is equal to a `declaration_fn` row that exists today (section 3.7). The new relation exists because its contract is different:

* Its population is closed (section 4.1). No row of either relation means "not a function value". The r6 spec defines `declaration_fn` as an optional link whose absence proves nothing, with no incompleteness relation.
* It does not link `let` and `var` bindings or assertions. Removing these rows from `declaration_fn` would change an existing relation that `docs/examples.md` (line 1599) already reads.

## 9. Extraction changes (`internal/tsgo/lintaiapi`)

### 9.1 Snapshot

Add to `snapshot.go`:

```go
// CallArgument is one argument of a call site at a known position.
type CallArgument struct {
	Call     string
	Position int
	Site     string
}

type CallArgumentsIncomplete struct{ Call, Reason string }

// ParameterReference is an argument identifier bound to a parameter.
type ParameterReference struct {
	Site     string
	Function string
	Position int
}

type ParameterReferenceUnsupported struct{ Site, Reason string }

type ParameterAssignment struct {
	Function string
	Position int
}
```

Add `Owner` and `UnsupportedReason` fields to `Function` for the lexical owner of the creation of a collected function. Add the slices `CallArguments`, `CallArgumentsIncomplete`, `ParameterReferences`, `ParameterReferencesUnsupported` and `ParameterAssignments` to `Snapshot`, and matching fields to `extractor`. In `buildSnapshotForGroup`, copy them into the partial snapshot. In `mergeSnapshot`, deduplicate with `mergeByEntityID`. The keys are `Call`+`Position` for `CallArguments`, `Call`+`Reason` for `CallArgumentsIncomplete`, `Site` for `ParameterReferences`, `Site` for `ParameterReferencesUnsupported` and `Function`+`Position` for `ParameterAssignments`. A primary file has one owner, so one key has one observation. In `sortSnapshot`, sort by the same keys. Compare the string fields with `strings.Compare` and `Position` with `cmp.Compare`, so that position 10 sorts after position 2.

Add two fields to `DeclarationFact` (`snapshot.go:113`):

```go
	Initializer           string // collected function of a direct variable initializer
	InitializerIncomplete string // one reason of section 8.2
```

Declarations already merge by ID. Merge the new fields as `Function` is merged: equal values deduplicate. A different non-empty `Initializer` or `InitializerIncomplete` for one ID is an internal invariant error, as in `linkDeclarationFunction`.

### 9.2 Collection

In `collectCall` (`snapshot.go:2116`), after `recordRuntimeCall`:

```go
site := e.recordRuntimeCall(source, node)
if e.operations.arguments && site != "" {
	e.collectCallArguments(source, site, node)
}
```

`collectCallArguments` applies sections 5.1 and 5.2, including the import tracking key of section 5.2. For each published argument, when `e.operations.parameterBindings` is on, it calls `e.bindArgument(argumentSite, argument)`, which applies section 6.1.

In `walkFunctions`, when `needsParameterIndex()` is true (`parameterBindings || parameterUses || argumentBindings`), build the shared parameter index: push/pop each function body and its identifier parameter names, mark rebound parameters, check writes and initialized `var` bindings for names in scope, and mark dynamic functions (`with`, `arguments`, `eval`). After `walkFunctions` finishes, when `e.operations.parameterBindings` is on, emit `ParameterAssignment` rows from the index through `parameterOf`.

In `walkFunctions`, track `currentFunction` through the shared `newFunctionState` and `childFunctionOwner` helpers, and in `collectFunction`, populate `record.Owner` or `record.UnsupportedReason` from `e.callSourceFor(node, currentFunction)`.

In `addDeclaration` (`semantic.go:702`), after the `linkDeclarationFunction` block and before the `declarationTypes` check:

```go
if e.operations.declarationInitializers {
	e.classifyDeclarationInitializer(origin, fact, node)
}
```

`classifyDeclarationInitializer` returns at once unless the node is a `VariableDeclaration` or `BindingElement` in a primary file. It applies section 8.2. It does not run inside `walkFacts`, so `needsWalkFacts` does not change for it.

Each new collector calls `e.validateOrigin` first. The `walkFacts` collectors pass the node as `direct`, as `collectSuspension` does. `classifyDeclarationInitializer` passes `nil`, as `addDeclarationMetadata` and `addDeclarationType` do (`semantic.go:626`, `semantic.go:770`), because a re-export such as `export { insert } from "./store"` gives it a node in another file than `origin.rootFile`, and a direct check would set `e.originError`. Add `parameterBindings`, `parameterIndex` and `declarationInitializers` counters to `semanticOperationVisits`. Increment `parameterBindings` for each symbol lookup in `bindArgument`, `parameterIndex` for each primary file indexed during `walkFunctions`, and `declarationInitializers` for each declaration that `classifyDeclarationInitializer` classifies.

### 9.3 Emission (`backend/typescript/facts.go`)

In the function loop, emit `fn_attribution_unsupported` when `UnsupportedReason` is set, or `fn_owner` otherwise. After the `fn_value_escape` loop:

```go
for _, item := range snapshot.CallArguments {
	b.output.Add(b.relations["call_arg"], str(item.Call), facts.Number(int64(item.Position)), str(item.Site))
}
for _, item := range snapshot.CallArgumentsIncomplete {
	reason, err := name(item.Reason)
	if err != nil {
		return err
	}
	b.output.Add(b.relations["call_args_incomplete"], str(item.Call), reason)
}
for _, item := range snapshot.ParameterReferences {
	b.output.Add(b.relations["param_ref"], str(item.Site), str(item.Function), facts.Number(int64(item.Position)))
}
for _, item := range snapshot.ParameterReferencesUnsupported {
	reason, err := name(item.Reason)
	if err != nil {
		return err
	}
	b.output.Add(b.relations["param_ref_unsupported"], str(item.Site), reason)
}
for _, item := range snapshot.ParameterAssignments {
	b.output.Add(b.relations["param_assigned"], str(item.Function), facts.Number(int64(item.Position)))
}
```

In the declaration loop, after the `declaration_fn` row (`facts.go:273-275`):

```go
if item.Initializer != "" {
	b.output.Add(b.relations["declaration_initializer_fn"], id, str(item.Initializer))
}
if item.InitializerIncomplete != "" {
	reason, err := name(item.InitializerIncomplete)
	if err != nil {
		return err
	}
	b.output.Add(b.relations["declaration_initializer_fn_incomplete"], id, reason)
}
```

The site table supplies locations for argument sites. The function loop supplies locations for functions. The declaration loop supplies locations for declarations. Do not add location calls.

## 10. Demand gating

### 10.1 New operation flags

Add three flags to `semanticOperations` and set them in `allSemanticOperations`:

* `arguments`: register argument sites and record `call_arg` and `call_args_incomplete`. It runs inside `collectCall`, so it needs `calls` and `functions`.
* `parameterBindings`: resolve argument identifiers (section 6.1) when `arguments` is on, and record parameter assignments (section 6.3). It needs `functions` for `functionNodes`.
* `declarationInitializers`: classify variable declarations (section 8). It runs inside `addDeclaration`. `/variable` declarations come only from export targets (section 3.7), so it needs `exports`, and `functions` for `functionNodes`. It does not need `calls` or `callDeclarations`.

Update `operationsForRelations` to combine the three flags. Update `needsWalkFacts` to include `arguments`. `parameterBindings` and `declarationInitializers` do not need `walkFacts` (`param_ref` and `param_ref_unsupported` still run `walkFacts` through `calls` and `arguments`).

### 10.2 Table entries

| Relation or group | Operations |
|---|---|
| `call_arg`, `call_args_incomplete` | `{functions, calls, arguments}` |
| `param_ref`, `param_ref_unsupported` | `{functions, calls, arguments, parameterBindings}` |
| `param_assigned` | `{functions, parameterBindings}` |
| `fn_owner`, `fn_attribution_unsupported` | `{functions}` |
| `declaration_initializer_fn`, `declaration_initializer_fn_incomplete` | `{functions, exports, declarationInitializers}` |
| `siteOperations` | add `arguments` |
| `locationOperations` | add `arguments` |

The reasons:

* `call_arg` rows exist only for call sites. The `calls` family registers call sites and supplies their anchor support.
* Symbol lookups are the expensive part of bindings. A separate `parameterBindings` flag keeps `call_arg` alone free of them.
* `param_assigned` reads assignment targets, not calls. It does not need `calls` or `arguments`.
* `ts.site` rows now include argument sites, so `siteOperations` needs `arguments`. `ts.location` covers sites, so it needs `arguments` too. Neither needs `parameterBindings`, because it adds no sites and no located entities.
* `fn` and the other plain function relations do not change. They still skip `walkFacts`.
* The initializer relations do not use `declarationOperations`. That group sets `calls`, and `needsWalkFacts` is true whenever `calls` is on (`relation_operations.go:189-192`), so it would run `walkFacts`. Their rows exist only for `/variable` declarations, and `collectSemanticExports` creates all of these through `addDeclaration` (`semantic.go:361`). `collectCallDeclaration` never creates one (section 3.7). So `{functions, exports}` gives the same `Declaration` IDs and anchor support as full collection, without `walkFacts`. The separate `declarationInitializers` flag keeps the type test of section 8.2 out of suites that request only `declaration` or `declaration_fn`, for example every rule that uses `resolveExportedDecl`.

### 10.3 Cost

* Suites that demand `ts.site`, `ts.site_owner`, `ts.location` or a prelude helper built on them (`ts.calls`, `ts.references`, `ts.calls_reach` and others) now register one site per argument. On typical code this is more than one extra site per call site. Sites are hashes and map entries, with no checker work.
* `param_ref` adds one `GetSymbolAtLocation` call per identifier argument. `param_assigned` adds one per assignment-target identifier that names a parameter of an enclosing function, and does not run `walkFacts`.
* `fn_owner` does no checker work and does not run `walkFacts`.
* `declaration_initializer_fn` does no checker work for a variable whose initializer is a function value. For every other exported variable in a primary file it adds one `GetTypeOfSymbol` call and up to two `GetSignaturesOfType` calls and one `IsTypeAssignableTo` call per union member, per root that exports it. It does not run `walkFacts`. The checker caches the type of a symbol, and `declaration_type` already asks for the same type when `declarationTypes` is on.

Suites that demand only module, function, import, type or declaration relations do not change. Section 13.5 requires measurements.

## 11. Freshness, identity and tracking

* **Inputs.** The new facts read primary source text and checker symbols of the program that the generation already built. Every file that the compiler reads is already in `Snapshot.CompilerInputs`. No new observation kind is needed.
* **Reuse.** A generation is reused only for an equal relation list (`backend.go:184`). A rule pack that adds these relations causes one new extraction, as any other demand change does.
* **Site identity.** Argument sites use `site-v1`. An edit that moves an argument changes its ID, as for any other site. Argument positions are data, not part of the ID.
* **Tracking.** `registerSite` calls `trackNull`, so argument anchors have a null tracking key and a source preview, as other sites have. The exception is an argument that is a literal `import("...")` or `require("...")` call. Its site is also an import site and carries the `module_reference` tracking key of that import, with or without `imports` demand (section 5.2). `fn_owner` and `param_assigned` anchor on functions, which already have tracking support. The initializer relations anchor on declarations and functions, which also have tracking support.
* **Ownership.** Each primary file is walked once under its effective owner. Symbols are resolved in that owner's checker, as calls are. A parameter and every reference to it are in the same file, so `param_ref` never crosses owners. Variable initializers are classified in the root that exports the declaration, as `declaration_type` is. The type test of section 8.2 uses that root's checker.

## 12. Example rule programs

### 12.1 `semantic.mint-confirmed`, minimal change

This keeps the current meaning, "the function calls `confirm` or `covers` somewhere in its body", and counts calls in nested functions. It replaces `ts.site_owner(Site, Fn)` with `ts.site_within_fn(Site, Fn)`:

```ts
checks(Fn) :-
  ts.site_within_fn(Site, Fn), ts.call_declaration(Site, Member),
  ts.declaration_member(Member, Owner, "confirm"), ts.declaration_origin(Owner, /package, "semantic-values").
```

The `covers` clause changes in the same way. `items.map(item => Approved.confirm(p, item))` then counts for the outer function.

### 12.2 `semantic.mint-confirmed`, per parameter

This version checks each mint parameter. A parameter is confirmed when a `confirm` or `covers` call passes that parameter as argument 0. The call can be in the function or in a nested function, because `param_ref` names the function that declares the parameter. `site_within_fn` limits the unknown evidence to calls inside the function.

```ts
import { z } from 'zod';
import { dl, rule } from '@lintai/sdk';
import { globRows } from './globs.ts';

export const config = z.object({ exemptGlobs: z.array(z.string().min(1)).default([]) });

export default rule<z.infer<typeof config>>('semantic.mint-confirmed')
  .version(2)
  .facts(({ env }) => ({ exempt_glob: globRows(env.exemptGlobs) }))
  .program(dl`
    Decl exempt_glob(Pattern) descr [extensional()].
    Decl exempt(File).
    exempt(File) :- ts.fn(_, File, _), exempt_glob(Pattern), lintai.glob(File, Pattern).
    Decl mint_type(Type).
    mint_type(Type) :- ts.type_named(Type, "semantic-values", "Mint").

    Decl check_member(Member).
    check_member(Member) :- ts.declaration_member(Member, Owner, "confirm"),
      ts.declaration_origin(Owner, /package, "semantic-values").
    check_member(Member) :- ts.declaration_member(Member, Owner, "covers"),
      ts.declaration_origin(Owner, /package, "semantic-values").
    Decl check_call(Site).
    check_call(Site) :- ts.call_declaration(Site, Member), check_member(Member).

    Decl mint_param(Fn, File, Name, Position).
    mint_param(Fn, File, Name, Position) :- ts.fn(Fn, File, Name), ts.fn_signature(Fn, Signature),
      ts.signature_param(Signature, Position, Type), mint_type(Type), !exempt(File).

    Decl confirmed(Fn, Position).
    confirmed(Fn, Position) :- check_call(Site), ts.call_arg(Site, 0, Arg), ts.param_ref(Arg, Fn, Position).

    Decl unknown_check(Fn).
    unknown_check(Fn) :- check_call(Site), ts.site_within_fn(Site, Fn), ts.call_arg(Site, 0, Arg),
      ts.param_ref_unsupported(Arg, _).
    unknown_check(Fn) :- check_call(Site), ts.site_within_fn(Site, Fn), ts.call_args_incomplete(Site, _).

    Decl violation(Fn, File, Name, Position).
    violation(Fn, File, Name, Position) :- mint_param(Fn, File, Name, Position),
      !confirmed(Fn, Position), !ts.param_assigned(Fn, Position), !unknown_check(Fn).
    Decl indeterminate(Fn, File, Name, Position).
    indeterminate(Fn, File, Name, Position) :- mint_param(Fn, File, Name, Position),
      !confirmed(Fn, Position), unknown_check(Fn).
    indeterminate(Fn, File, Name, Position) :- mint_param(Fn, File, Name, Position),
      ts.param_assigned(Fn, Position).
  `)
  .report('violation', 'indeterminate')
  .message((row, ctx) => ctx.assertion_id === 'violation'
    ? `${row.Name} in ${row.File} never confirms the mint in parameter ${row.Position}`
    : `Cannot tell if ${row.Name} in ${row.File} confirms the mint in parameter ${row.Position}`);
```

Behaviour on the `semantic-values` agent-mistake fixture and on new cases:

* `submitPayment` in `src/payments/submit-payment.ts` calls `AuthorizedPayment.confirm(authorized, {...})`. Argument 0 is a `param_ref` to position 0. No report.
* `describeRefund` in `mistakes/unconfirmed-evidence.ts` reads the mint and never confirms it. Violation at position 0.
* `function f(a: Approved, b: Approved) { Approved.confirm(a, s) }`: violation at position 1 only. Today the rule passes.
* `Approved.confirm(loadOther(), s)` in a function with a mint parameter: argument 0 is a call, with no binding. Violation. Today the rule passes.
* `items.map(item => Approved.confirm(p, item))`: confirmed. Today the rule reports.
* `Approved.confirm(p as Approved, s)` and `Approved.confirm(p!, s)`: confirmed (section 6.1).
* `const m = p; Approved.confirm(m, s)`: indeterminate with `/alias` evidence.
* `p = other; Approved.confirm(p, s)`: indeterminate, because `param_assigned` holds.
* `Approved.confirm(...args)`: indeterminate, because of `/spread`.
* `function f({ approval }: { approval: Approved })`: no mint parameter, because the parameter type is an object. This limit of the current rule does not change.
* `return () => Approved.confirm(p, s)`: confirmed, although the closure may never run. Credit is lexical (section 1, non-goals).

### 12.3 Operations must authorize their own actor

This rule applies to exported functions in `src/operations/**` that have a parameter of the workspace type `Actor` from `src/auth/**`. Each call to `authorize` from `src/auth/authorize.ts` inside such a function must pass that actor parameter as argument 0. A constant actor, a property of another object or a value from a call is a violation. An alias, a destructured actor or a reassigned actor is indeterminate.

```ts
import { dl, rule } from "@lintai/sdk";

// An operation authorizes with the actor that called it, not with another value.
export default rule("arch.authorize-own-actor-strict")
	.version(1)
	.program(dl`
		Decl operation(Fn).
		operation(Fn) :- ts.fn(Fn, File, _), ts.fn_exported(Fn), lintai.glob(File, "src/operations/**").
		Decl actor_type(Type).
		actor_type(T) :- ts.type_named(T, Origin, "Actor"), ts.type_origin_kind(T, /source_file),
			lintai.glob(Origin, "src/auth/**").
		Decl actor_param(Fn, Position).
		actor_param(Fn, P) :- operation(Fn), ts.fn_signature(Fn, Signature),
			ts.signature_param(Signature, P, T), actor_type(T).

		Decl authorize_call(Site, Op).
		authorize_call(Site, Op) :- ts.call_edge(Site, Callee), ts.fn(Callee, "src/auth/authorize.ts", "authorize"),
			ts.site_within_fn(Site, Op), actor_param(Op, _).

		Decl own_actor(Site).
		own_actor(Site) :- authorize_call(Site, Op), ts.call_arg(Site, 0, Arg), ts.param_ref(Arg, Op, P),
			actor_param(Op, P), !ts.param_assigned(Op, P).
		Decl unknown_actor(Site).
		unknown_actor(Site) :- authorize_call(Site, _), ts.call_arg(Site, 0, Arg), ts.param_ref_unsupported(Arg, _).
		unknown_actor(Site) :- authorize_call(Site, _), ts.call_args_incomplete(Site, _).
		unknown_actor(Site) :- authorize_call(Site, Op), ts.call_arg(Site, 0, Arg), ts.param_ref(Arg, Op, P),
			actor_param(Op, P), ts.param_assigned(Op, P).

		Decl violation(Site).
		violation(Site) :- authorize_call(Site, _), !own_actor(Site), !unknown_actor(Site).
		Decl indeterminate(Site).
		indeterminate(Site) :- unknown_actor(Site), !own_actor(Site).
	`)
	.report("violation", "indeterminate")
	.expectNonEmpty("actor_type")
	.message((_row, ctx) => ctx.assertion_id === "violation"
		? "Pass the operation's own actor parameter to authorize"
		: "Cannot tell which actor this authorize call uses");
```

Behaviour:

* `export function refund(actor: Actor, id: string) { authorize(actor, "refund") }`: no report.
* `authorize(SYSTEM_ACTOR, "refund")` with a module-scope `const SYSTEM_ACTOR`: violation.
* `authorize(ctx.actor, "refund")`: violation. The rule asks for the parameter itself.
* `authorize(loadActor(), "refund")`: violation.
* `export function refund({ actor }: Request)`: no `Actor` parameter, so not an operation in this rule. A variant can add `/destructured` operations.
* `const who = actor; authorize(who, "refund")`: indeterminate.
* `jobs.forEach(job => authorize(actor, job.kind))`: no report. The arrow owns the call. `site_within_fn` links it to the operation, and `param_ref` links the argument to the operation's parameter.
* `authorize(...args)`: indeterminate.
* An operation with no `authorize` call has no rows. A separate rule can require one, with `site_within_fn`.

### 12.4 `semantic.writes-through-operations` with arrow exports

`lint/writes-through-operations.ts` in `semantic-values` (version 3) resolves a configured write with kinds `[function]` and reports `ts.call_declaration(Site, Target), write_target(Target)` outside the operation modules. Version 4 also accepts a `/variable` target. It finds calls through the function that the variable is initialized with, and it reports variables that it cannot link. The `config`, `facts`, the second `resolveExportedDecl` call and the member clauses do not change.

```ts
export default rule<z.infer<typeof config>>('semantic.writes-through-operations')
  .version(4)
  .facts(({ env }) => ({
    write_decl: functionWrites(env.writes),
    write_owner_decl: memberWrites(env.writes).map(write => [write.file, write.type]),
    write_member: memberWrites(env.writes).map(write => [write.type, write.member]),
    operation_glob: globRows(env.operationGlobs),
  }))
  .program(dl`
    Decl write_decl(File, Name) descr [extensional()].
    Decl write_owner_decl(File, Type) descr [extensional()].
    Decl write_member(Type, Member) descr [extensional()].
    Decl operation_glob(Pattern) descr [extensional()].
    Decl allowed(File).
    allowed(File) :- ts.site(_, File), operation_glob(Pattern), lintai.glob(File, Pattern).
    ${resolveExportedDecl({
      entries: 'write_decl',
      space: dl.name('value'),
      kinds: [dl.name('function'), dl.name('variable')],
      target: 'write_target',
      issue: 'write_issue',
      uncertain: 'write_uncertain',
    })}
    ${resolveExportedDecl({
      entries: 'write_owner_decl',
      space: dl.name('type'),
      kinds: [dl.name('interface'), dl.name('class')],
      target: 'write_owner',
      issue: 'write_owner_issue',
      uncertain: 'write_owner_uncertain',
    })}
    write_target(Member) :-
      write_owner(Owner), ts.declaration(Owner, Type, _), write_member(Type, Name),
      ts.declaration_member(Member, Owner, Name).
    Decl write_member_found(Type, Name).
    write_member_found(Type, Name) :-
      write_owner(Owner), ts.declaration(Owner, Type, _), write_member(Type, Name), ts.declaration_member(_, Owner, Name).

    Decl write_variable(Declaration).
    write_variable(D) :- write_target(D), ts.declaration(D, _, /variable).
    Decl write_variable_module(Declaration, Module).
    write_variable_module(D, M) :- write_decl(File, Name), ts.module_path(M, File),
      ts.module_export(X, M, Name, /value), ts.export_target(X, D), write_variable(D).
    Decl write_fn(Fn).
    write_fn(Fn) :- write_variable(D), ts.declaration_initializer_fn(D, Fn).
    Decl write_variable_classified(Declaration).
    write_variable_classified(D) :- write_variable(D), ts.declaration_initializer_fn(D, _).
    write_variable_classified(D) :- write_variable(D), ts.declaration_initializer_fn_incomplete(D, _).

    Decl violation(Site, File).
    violation(Site, File) :-
      ts.call_declaration(Site, Target), write_target(Target), ts.site(Site, File), !allowed(File).
    violation(Site, File) :-
      ts.call_declaration(Site, Target), ts.declaration_fn(Target, Fn), write_fn(Fn),
      ts.site(Site, File), !allowed(File).
    violation(Site, File) :-
      ts.call_edge(Site, Fn), write_fn(Fn), ts.site(Site, File), !allowed(File).
    Decl unresolved(Module, Reason).
    unresolved(M, Reason) :- write_decl(File, _), ts.module_path(M, File), write_issue(Reason).
    unresolved(M, Reason) :- write_owner_decl(File, _), ts.module_path(M, File), write_owner_issue(Reason).
    unresolved(M, "missing member") :- write_owner_decl(File, Type), ts.module_path(M, File),
      write_owner(Owner), ts.declaration(Owner, Type, _), write_member(Type, Name), !write_member_found(Type, Name).
    unresolved(M, "unsupported variable initializer") :- write_variable_module(D, M), ts.declaration_initializer_fn_incomplete(D, _).
    unresolved(M, "variable is not a function") :- write_variable_module(D, M), !write_variable_classified(D).
  `)
  .report('violation', 'unresolved')
  .message(row => "Reason" in row
    ? `A configured write could not be resolved to an exported function, function variable, interface or class declaration: ${row["Reason"]}`
    : `${row.File} calls a configured write outside the operation modules`);
```

`call_declaration` of `insert(row)` selects the arrow function's declaration. `declaration_fn` links that declaration to the arrow, and `declaration_initializer_fn` links the exported variable to the same arrow. A `/variable` target never matches the first `violation` clause, because `call_declaration` never selects a variable (section 3.7). The third `violation` clause covers a type-annotated variable, where `call_declaration` selects the signature in the annotation and `call_edge` selects the arrow (sections 3.7 and 8.3). The second clause still covers a local `const f = insert; f(row)`, which has no `call_edge`.

The first argument of a reported predicate must be a located entity (`docs/api.md`, "The anchor"). `write_issue` and `write_owner_issue` have only a reason, and a `Declaration` has optional location support. So `unresolved` anchors on the module of the configured entry, as the `indeterminate` example in `docs/api.md` does with `ts.module_path`. `write_variable_module` finds that module for a variable target.

Behaviour, for a write configured as `{ file: "src/store.ts", name: "insert" }` and operation globs `src/operations/**`:

* `export const insert = (row: Row) => db.put(row)`, called from `src/routes/save.ts`: violation. Today the rule reports "missing or unsupported declaration" and no violation.
* `export const insert = function (row: Row) {...}`, `export const insert = ((row: Row) => db.put(row)) satisfies Write` and `export const insert: Write = (row) => db.put(row)`: the same violation.
* The same call from `src/operations/save.ts`: no report.
* `const put = (row: Row) => db.put(row); export { put as insert }`: the export target is the variable `put`, so calls to `insert` are violations.
* `export const insert = memo((row: Row) => db.put(row))`, `export const insert = ((row: Row) => db.put(row)) as Write` and `export let insert = ...`: "unsupported variable initializer" with `/call`, `/assertion` and `/mutable` evidence. The rule does not miss these writes without a report.
* `export const insert = 10`: "variable is not a function". Today the rule reports "missing or unsupported declaration".
* `export const insert: Function = wrap(fn)`: "unsupported variable initializer" with `/call` evidence, because a `Function` value is callable (section 8.2).
* `export function insert(row: Row) {...}`: no change.

## 13. Tests

### 13.1 Extraction (`internal/tsgo/lintaiapi`)

Add `arguments_test.go`, using the helpers of `facts_test.go` and `snapshot_test.go`. One case per behaviour:

1. **Positions.** `f(a, b, c)` gives positions 0, 1 and 2. `new C(a)` gives position 0. `f()` and `new C` give no rows and no incomplete row. `a?.b(x)`, `f?.(x)` and `super(x)` give position 0.
2. **Spread and tagged templates.** `f(a, ...xs, b)` gives position 0 only, and `/spread`. `f(...xs)` gives no rows and `/spread`. ``tag`a${x}` `` gives `/unsupported` and no rows.
3. **Site identity.** In `accept(helper)`, the `Arg` ID equals the `fn_ref` site and the `fn_value_escape` site. In `f(g())`, the `Arg` ID equals the call site of `g`. In `f((p as T))`, the `Arg` range covers the parentheses. In `use(import("./a"))` and `use(require("./a"))`, the `Arg` ID equals the import site, and its tracking key is the same `module_reference` key when only `call_arg` is requested as in full collection.
4. **Argument owners.** An argument has the owner of its call. In a field initializer of a class with no constructor, the argument has `/instance_construction`. In a parameter decorator, the argument has the decorator owner.
5. **Bindings.** `function f(this: X, a, b) { g(b) }` gives `param_ref(Arg, f, 1)`. `g((a))`, `g(a as T)`, `g(<T>a)`, `g(a!)` and `g(a satisfies T)` give `param_ref`. A rest parameter gives its own position. A constructor parameter property binds. A reference to an outer parameter in a nested arrow binds to the outer function. A shadowing inner parameter binds to the inner function. JS `g(/** @type {T} */ (a))` binds.
6. **Unsupported and absent.** `const m = a; g(m)`, `for (const x of xs) g(x)` and `catch (e) { g(e) }` inside a function, and module-scope `let current; g(current)`, a `let` in a top-level `if` block and a `let` in `namespace N { ... }` give `/alias`. `function f({ m }) { g(m) }` and `function f([m]) { g(m) }` give `/destructured`. `g(missing)` gives `/unresolved`. Module-scope `const LIMIT = 1; g(LIMIT)`, an imported binding, `g(Math)`, `g(process)` with `declare var process` in a fixture `.d.ts`, `declare var flag` in a `.ts` file with `g(flag)`, `g(undefined)`, `g(a.b)`, `g(a ?? b)` and `g(helper)` for a function declaration give no binding row. No fixture gives `/unsupported`.
7. **Assignments.** `a = x`, `a += 1`, `a++`, `--a`, `[a] = xs`, `({ a } = o)`, `({ k: a } = o)`, `for (a of xs)`, `(a as T) = x`, an assignment in a nested callback, `var a = x`, `var [a] = xs`, `var { a } = o`, `for (var a of xs)` and a body-level `function a() {}` in `f` each give `param_assigned(f, 0)`. A duplicate parameter name (`function dup(a, a) { g(a); }`) gives `param_ref(dup, 0)` and `param_assigned(dup, 0)`. Reads only, a property write `a.k = x`, `var a;` without an initializer, and an assignment to a shadowing local give no row.
8. **Function owners.** Each row of the table in section 7.2 gives the listed owner or reason. Every `ts.fn` row has exactly one `fn_owner` row, or exactly one `fn_attribution_unsupported` row and no owner.
9. **Owner equality.** For every collected inline function value F with an `fn_ref` creation site S, `fn_owner(F)` equals `site_owner(S)`. This protects section 7.2 against a change to one of the two owner paths.
10. **Signature join.** For `function f(a: string, b: Approved) { confirm(b, s) }`, the `param_ref` position equals the `signature_param` position whose type is `Approved`.

Add `TestDeclarationInitializerClassification` to `semantic_exports_test.go`, next to `TestDeclarationFunctionRequiresDirectCorrespondence`, which already tests the `declaration_fn` link of `export const callback = () => 1`:

11. **Variable initializers.** Each example of the table in section 8.2 gives the listed result. For every linked declaration, `Initializer` equals `Function`, so `declaration_fn` and `declaration_initializer_fn` agree. This protects section 4.1 against a change to one of the two lookup paths. `export var insert = 10` and `export const C = class {}` give no row. `export const insert: any = load()` gives `/call`, because `any` counts as callable. `export const insert: Function = wrap(fn)` and `export const insert: CallableFunction = wrap(fn)` give `/call`. `export const insert: Write = (row) => db.put(row)` gives the link. A re-export `export { insert } from "./store"` of a linked variable gives the link with no origin error.

### 13.2 Demand

* `TestRelationOperationsCoversAllBaseRelations` (`internal/tsgo/lintaiapi/relation_catalog_test.go`) passes with the nine new keys.
* Update `TestUnknownRelationEnablesAllOperations` (`internal/tsgo/lintaiapi/relation_operations_test.go`) to check `ops.arguments && ops.parameterBindings && ops.declarationInitializers`.
* Add to `internal/tsgo/lintaiapi/relation_operations_test.go`: every `relationOperations` entry with `arguments` also has `calls` and `functions`, and every entry with `parameterBindings` also has `functions`. Every entry with `declarationInitializers` also has `functions` and `exports`, has neither `calls` nor `callDeclarations`, and is one of the two initializer relations. The entries `site`, `site_owner`, `site_attribution_unsupported` and `location` have `arguments`. This protects the table in section 10.2 against later edits.
* Extend `TestDemandSkipsCollectors` (`internal/tsgo/lintaiapi/relation_operations_test.go`) with calls that have identifier arguments, an assignment to a parameter, a nested function, an exported arrow variable and an exported `memo(fn)` variable. Assert that full collection has nonzero `parameterBindings` and `declarationInitializers` counters and nonempty new slices and fields. Then check:
  * `"module"` and `"fn"` alone: `walkFacts` is not called.
  * `"call_edge"` alone: no argument sites are registered, so `len(snap.Sites)` is smaller than in full collection.
  * `"call_arg"` alone: the `parameterBindings` counter stays 0.
  * `"fn_owner"` alone: `walkFacts` is not called, no call sites are collected, and all `semanticOperationVisits` counters stay 0.
  * `"param_assigned"` alone: `walkFacts` is not called, `parameterIndex` is nonzero, and no call sites and no argument sites are collected.
  * `"declaration"` and `"declaration_fn"` alone: the `declarationInitializers` counter stays 0.
  * `"declaration_initializer_fn"` alone: `walkFacts` is not called, and the counter is nonzero.
  * `"location"`: `locationOperations` does not have `declarationInitializers`, so the `Initializer` and `InitializerIncomplete` fields stay empty. Change the existing `reflect.DeepEqual(snap.Declarations, full.Declarations)` check to compare the declarations after it clears these two fields in a copy of `full.Declarations`. The other fields must still be equal.
* Extend the `src/main.ts` workspace in `testDemandOracleFixtures` (`backend/typescript/demand_oracle_test.go`) so that full collection populates every new relation: a call with a spread argument, a tagged template, an argument bound to a parameter, an alias argument, a destructured-parameter argument, a missing-name argument, a call with a literal `import("...")` argument and one with a literal `require("...")` argument, an assignment to a parameter, a nested arrow, a field arrow in `Container` (which has no constructor) for `fn_attribution_unsupported`, an exported `const` arrow for `declaration_initializer_fn`, and an exported `const` initialized with a call that returns a function for `declaration_initializer_fn_incomplete`. `export const anonymous` is a `number[]` and gives no initializer row. The existing row and anchor parity checks then cover the new relations, `ts.site` and `ts.location`. `param_ref_unsupported` with `/unsupported` is not required, because any reason fills the relation. Do not add exemptions.

### 13.3 Relation examples

Add family `a3-argument-bindings` under `testdata/fixtures/relation-examples/`, with the rules of sections 12.2, 12.3 and 12.4 in `rules/`:

* `workspace/tsconfig.json` with `strict` and `"include": ["src"]`.
* `workspace/node_modules/semantic-values/` with `package.json` and a minimal `index.d.ts` that declares `Nominal`, `Mint` and `MintDefinition` with `confirm` and `covers`, as in `src/semantic.ts` of `semantic-values`. `a2-imports` already commits a fixture `node_modules`.
* `src/auth/approved.ts` declares `Approved` as a `MintDefinition`.
* `src/mints/confirmed.ts`: a direct confirm, a confirm in a `map` callback, and a confirm through `as`.
* `src/mints/violation.ts`: a function with two mints that confirms one, and a function that confirms another value.
* `src/mints/indeterminate.ts`: an alias, a reassigned parameter and a spread call.
* `src/auth/actor.ts`, `src/auth/authorize.ts` and `src/operations/*.ts` for each case listed in section 12.3.
* `src/store.ts`, `src/routes/*.ts` and `src/operations/*.ts` for the cases listed in section 12.4: an arrow, a function expression, a `satisfies` export and a type-annotated `const` arrow that are called outside `src/operations/**`, and a `memo(fn)` export. Relation-example rules take no config, so the fixture copy of the rule replaces `config` and the `.facts` callback with constant rows: one `write_decl` row for each export in `src/store.ts`, and the glob `src/operations/**`.

The fixture copies of the rules also change in two more ways:

* The fixture copy of the rule in section 12.2 removes `config`, the `./globs.ts` import, the `.facts` callback, `exempt_glob` and `exempt`, and the `!exempt(File)` condition. The family has no exempt files.
* The fixture copy of the rule in section 12.4 binds the program to a `const`, for example ``const program = dl`...`;``, and passes it as `.program(program)`, as the helper example in `docs/api.md` (lines 205-227) does. `TestDocumentedProgramsDeclareTheirRelations` (`engine/docs_test.go`) reads only ``.program(dl`...`)`` blocks. Its `${...}` pattern stops at the first `}`, so the nested braces of `${resolveExportedDecl({ ... })}` leave text that does not parse. The test also requires a `Decl` for `write_target`, which the helper emits at run time.

Add the family to `TestRelationExamples` (`cmd/lintai/main_test.go`) with the planted violations, indeterminate rows and unresolved rows by file and line. Add each rule source as one exact block to `docs/examples.md`, and add the rule paths to `docSources` in `engine/docs_test.go`.

### 13.4 Goldens

`TestGoldenParity` (`cmd/lintai/golden_parity_test.go`) checks three fact goldens. All three will change:

* `testdata/golden/workspace-facts.txt` contains `ts.site`, `ts.site_owner` and `ts.location` rows, and its fixture has calls with arguments and seven `/variable` declarations.
* `testdata/golden/npm-smoke-facts-tsconfig.txt` and `testdata/golden/npm-smoke-facts-walk.txt` each have 12 `ts.call_site` rows and 7 `ts.fn` rows, so they gain argument rows and `fn_owner` rows. They have no `/variable` declarations.

Regenerate with `LINTAI_UPDATE_GOLDEN=1 go test ./cmd/lintai -run TestGoldenParity` and review that the only changes are:

* new argument sites with their `ts.site`, `ts.site_owner` and `ts.location` rows;
* new `call_arg`, `call_args_incomplete`, `param_ref`, `param_ref_unsupported`, `param_assigned`, `fn_owner`, `fn_attribution_unsupported`, `declaration_initializer_fn` and `declaration_initializer_fn_incomplete` rows.

No existing row may change or disappear. `workspace-diagnostics.json` must not change, because no existing rule reads the new relations.

### 13.5 Whole-repository gates and measurements

* Zero diffs in `internal/tsgo/internal/` and no new patches in `internal/tsgo/patches/` (`scripts/sync-tsgo.sh` stays clean).
* `go vet $(go list ./... | grep -v /internal/tsgo/internal/)`, `go test -count=1 ./...` and `go test -race -count=1 ./observe/... ./engine/... ./backend/... ./server/... ./cmd/...` pass.
* `pnpm build`, all JS package tests, `pnpm smoke:npm`, `pnpm smoke:oxlint` and `testdata/consumer-module` pass.
* `pnpm bench:g3`: finding and order hashes are equal to `7776dc9`.
* Record in the PR description, on Zod: the number of `ts.site` rows before and after; the number of `call_arg`, `param_ref` and `param_ref_unsupported` rows by reason; the number of `declaration_initializer_fn` rows and `declaration_initializer_fn_incomplete` rows by reason; cold `lintai check` time and peak RSS for Suites A, B and C of the 0.11.2 spec before and after.

## 14. Versioning and release

* In `backend/typescript/backend.go` `describe()` (line 90), change the contract version from `"ts-vocabulary/4"` to the next version, and bump the implementation stamp `"typescript-producer-owner-context-2"`. If `specs/type-assertion-facts.md` merges first, this proposal uses `ts-vocabulary/6` and the stamp after it. The two proposals change disjoint relations, flags and fixtures. The only shared edits are the `siteOperations` and `locationOperations` groups, `needsWalkFacts`, the site population sentence in `docs/api.md`, and the `src/main.ts` demand-oracle fixture. The second merge adds both sets of changes to these.
* The producer description is part of the catalog identity, so locked repositories must review the upgrade, then run `lintai build-rules` and `lintai lock`, as for `ts-vocabulary/4` in the 0.11.1 spec section 4.3.
* Release notes: the nine relations, the two helpers, the new `ts.site` population, and the measured cost.
* Outside this repository: `semantic-values` can then ship `lint/mint-confirmed.ts` version 2 (section 12.2). It then removes two limits from `docs/LINT.md`: "A function that takes two mints passes if it calls `confirm` or `covers` once" and "The `confirm` call must be in the function's own body". It adds the new indeterminate cases. It can also ship `lint/writes-through-operations.ts` version 4 (section 12.4), which accepts `const` arrow and function-expression exports as writes.

## 15. Open questions

1. **Argument sites in every site request.** Section 10.3 adds one site per argument to every suite that demands `ts.site` or `ts.site_owner`, including suites that use only `ts.calls`. The alternative is to publish arguments as `(Call, Position)` pairs with no site. That alternative breaks the joins with `fn_ref`, `fn_value_escape`, `call_site` and type assertions (section 3.2), and leaves `param_ref` without its own anchor. If the measured cost is too high, a second option is a separate site population for arguments, published only on argument demand. That needs a change to the r6 rule that `ts.site` is one population.
2. **Where `/alias` stops.** Section 6.2 gives no row for module-scope `const` bindings and imported bindings. An imported `let` is a live binding that another module can assign from a parameter. Marking every imported binding `/alias` is more cautious, but it would make most arguments in real code indeterminate.
3. **Lexical credit.** `fn_within` and `param_ref` credit a call in a closure that may never run. A rule that wants "the callback is passed directly to a call" can join `fn_ref` and `call_arg`. This proposal does not add an execution relation.
4. **Granularity of `param_assigned`.** It is a fact about the parameter, not an event with a site. A rule cannot report the assignment or tell an assignment after the call from one before it. An event relation `param_assignment(Site, Fn, Position)` is an additive change if a rule needs it.
5. **`param_ref` outside call arguments.** The population is call arguments only. Return values, property initializers and `new` targets are not covered. Extending the population is additive, but it changes the size of the relation for existing rules.
6. **Initializer link through `declaration_fn` only.** Section 8.4 keeps `declaration_initializer_fn` as a separate relation, and its positive rows repeat `declaration_fn` rows. The alternative is to add only `declaration_initializer_fn_incomplete`, and to state that `declaration_fn` is the link for variable declarations. That needs `declaration_fn` to drop its rows for `let`, `var` and assertions, which changes an existing relation, and the r6 rule that `declaration_fn` has no incompleteness relation. This proposal recommends the separate relation.
7. **Assertions.** Section 8.3 makes `as` and `!` initializers `/assertion`. If real code exports many `const insert = ((row) => ...) as Write`, a later change can link them and document that rules must use `call_edge` for these calls, because `call_declaration` selects the asserted type.
8. **Other export forms.** `export default () => ...` and CommonJS `exports.insert = fn` have no initializer rows (section 1, non-goals). A rule that configures such a write still gets "missing or unsupported declaration" from `resolveExportedDecl`. Adding these forms is additive.
9. **Target release.** This is a contract change. The release number is not set here.

## 16. Done when

* All tests and gates in section 13 pass on macOS arm64 and Linux.
* The demand oracle covers every new relation with no exemption and passes with row and anchor parity.
* The `a3-argument-bindings` family reports the planted violations, indeterminate rows and unresolved rows of the three example rules.
* `docs/api.md`, `docs/examples.md` and the prelude table describe the new relations and helpers.
* The PR description records the measurements of section 13.5.

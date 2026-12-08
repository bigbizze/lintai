# LintAI 0.11.3 implementation specification: callback parameter bindings

- **Status:** ready for implementation
- **Target release:** 0.11.3 (the owner may renumber; this release changes the TypeScript vocabulary)
- **Baseline:** `7776dc9` (`main` after 0.11.2)
- **Platforms:** Linux and macOS, x64 and arm64. Windows stays out of scope.

At implementation time, bump the release packages and `rulepack.BuilderVersion` (`internal/rulepack/inputs.go`) together. The version numbers below assume this change ships against the stated baseline. The type-assertion proposal (PR #39) also targets `ts-vocabulary/5` and producer stamp `-3`. Use those identifiers for both changes only if they first ship together. If one ships first, the second must advance the published contract and stamp again.

## 1. Problem

A function that calls one of its own parameters records that call as `ts.call_unresolved`, because the callee is whatever the caller passed:

```ts
function apply(f: () => number) { return f(); }        // f() is call_unresolved
function caller() { return apply(readConfig); }       // passes a known function
```

The strict predicate `ts.owner_reaches_unresolved` then holds for `apply`, which is correct, and also for `caller`, through `calls(caller, apply)`. At `caller`'s call site the argument is known, so this finding is avoidable. In code that uses higher-order helpers (retry, memoize, wrappers, `forEach`/`then` with a callback parameter), most strict purity findings come from this.

## 2. What this release does

It records which parameter an unresolved call or transfer uses and what each workspace call site passes. `ts.owner_reaches_unbound_call` reports an owner when a reachable site leaves an obligation unbound. Two callers of the same helper can have different results. Forwarding an eligible parameter transfers the obligation; `ts.owner_has_param_obligation` identifies owners whose result depends on an argument.

Everything else is unchanged:

- **Existing relations:** a parameter call keeps its `ts.call_unresolved` row, and all existing base relations emit exactly the rows they emit at the baseline.
- **Existing predicates:** `ts.owner_reaches_unresolved`, `ts.calls_reach`, `ts.calls_or_refs_reach` and the ambient predicates are unchanged. Rules opt in by switching to the new predicate.

### Not in this release

- Callbacks reached through a property of a parameter (`opts.onDone()`), through a variable or field, through `.call`/`.apply`/`.bind`, or invoked with `new` or as a tag.
- Parameters with a default value, destructured parameters and rest parameters.
- Interprocedural flow of return values. A function returned from a call stays unknown.
- Any change to `ts.owner_reaches_unresolved` or other existing predicates.
- Any patch to `internal/tsgo/internal/` (`scripts/sync-tsgo.sh` stays clean).
- Changes to the rule pack format, rule ABI, lock format, serve protocol, `lintai.toml` or `@lintai/sdk`.

## 3. Read first

- `internal/tsgo/lintaiapi/snapshot.go`: function indexing, call and reference extraction, `keepModuleFiles`, `mergeSnapshot` and `sortSnapshot`. For `registerSite` and `sourceNodeID`, see `internal/tsgo/lintaiapi/source_sites.go`.
- `internal/tsgo/lintaiapi/relation_operations.go`: `relationOperations` and the operation groups.
- `backend/typescript/schema.mg`: `call_unresolved`, `fn_ref`, `fn_value_escape*`, `signature_param` (integer argument style).
- `backend/typescript/prelude.mg`: `calls`, `references`, `owner_has_unresolved_call`, `owner_reaches_unresolved`, `owner_reaches_ambient_strict`.
- `backend/typescript/facts.go`: the call, escape and `fn_ref` emission loops.
- `backend/typescript/backend.go`: `describe` (stamp and contract version).
- `internal/tsgo/lintaiapi/facts_test.go`: `TestStrictReachabilityFacts`, `TestWrappedFunctionBindings`, `TestGetterReturnedCallablesRemainUnresolved`.
- `backend/typescript/backend_test.go`: `TestRequestedRelationsMatchFullCollection`. See `internal/tsgo/lintaiapi/relation_catalog_test.go` for `TestRelationOperationsCoversAllBaseRelations`.
- `testdata/fixtures/relation-examples/a3-invocations/rules/security-callbacks-strict.ts`.

## 4. Extraction

### 4.1 Eligible parameters

A parameter `p` of a collected function `F` (that is, `e.functionNodes[F] != nil`) is eligible when all of these hold:

1. Its name is an identifier, not a binding pattern. Require exactly one declaration on the symbol without following aliases. Apply this test to calls, transfers and forwarding.
2. It has no initializer and no `...`.
3. It is not a TypeScript `this` parameter.
4. Reject writes to the parameter in `F` and its nested functions. Use `ast.IsAssignmentTarget` and resolve shorthand property names with `GetShorthandAssignmentValueSymbol`. Check type-only wrappers around assignment targets too. Include compound assignments, updates, shorthand and rest destructuring, and `for…in/of` targets.
5. Reject `with`, any identifier `arguments`, and calls whose callee is named `eval` after stripping outer expressions. These conservative exclusions also apply in nested functions.

Do not use the checker's private `isSymbolAssigned`. Compute eligibility with one walk of `F`'s subtree that collects the assigned parameter symbols and the dynamic-scope exclusions. Cache it per `F`, and run it only when a requested fact needs a parameter of `F`.

The runtime index of a parameter is its position among `F`'s parameters, not counting a `this` parameter.

`F` is the function that declares the parameter, found from the symbol's declaration. It may differ from the site's owner: in `xs.map(x => f(x))` inside `F`, the owner is the arrow function and `F` declares `f`.

### 4.2 `param_call`

In `recordRuntimeCall`, when the call is recorded as unresolved, also emit `param_call(Site, F, Index)` when:

- the node is a `CallExpression`, including an optional call `f?.()`, and not a `new` or tagged template;
- the callee, after `ast.SkipOuterExpressions(…, ast.OEKAll)`, is an identifier whose symbol, without alias resolution, has exactly one declaration, and that declaration is an eligible parameter of `F` (section 4.1);
- the site's owner is `F` or a collected function nested in `F`. If the owner is unsupported, a module, or not nested in `F`, emit nothing.

The site keeps its `call_unresolved` row.

### 4.3 `param_escape`

In `collectEscapingCallbacks`, when an argument's value is an identifier whose symbol is an eligible parameter of `F`, and the call's owner is `F` or nested in `F`, emit `param_escape(ArgSite, F, Index)` beside the existing `fn_value_escape` and `fn_value_escape_unknown` rows. This covers `xs.forEach(f)`, `p.then(f)` and `setTimeout(f)` where `f` is a parameter.

### 4.4 Argument bindings at resolved call sites

In `recordRuntimeCall`, when a `call_edge` is recorded to target `T`, record one binding per runtime argument position `i` of `T`. Do this only for `CallExpression`, `NewExpression` and `super(…)` calls. Tagged templates get no bindings.

Let `args` be the call's arguments. Iterate over fixed runtime parameters, stopping before a rest slot. Do not classify defaulted slots: an absent value can execute their initializer.

- **Spread:** if a spread element appears at a position at or before `i`, emit nothing for `i` and any later position.
- **Absent:** if `i >= len(args)`, emit `call_arg_none(Site, i)`.
- Otherwise let `v = ast.SkipOuterExpressions(args[i], ast.OEKAll)`, then:
  - **Null or undefined:** if `v` is `null`, `void <expression>`, or an identifier resolving to the global `undefined`, emit `call_arg_none(Site, i)`.
  - **Forwarded parameter:** if `v` is an identifier whose symbol is an eligible parameter `j` of a collected function `P`, and the call's owner is `P` or nested in `P`, emit `call_arg_param(Site, i, P, j)`.
  - **Known function:** if `v` is an inline function expression or arrow function with a collected record, or an identifier or property access whose `certainBindingTarget` is non-nil, record a candidate `(Site, i, RefSiteID, Target)`. `RefSiteID` is `e.sourceNodeID("site", "site-v1", refNode)`, where `refNode` is the node `matchFnRef` or `createsFunctionValue` would pass to `recordFnRef` for this argument.
  - **Anything else:** emit nothing for `i`.

Keep the actual function-like implementation node on the descriptor in `indexFunctions`, not a lookup alias. The parameter list must also be available for functions owned by another config group. For global `undefined`, use `e.checker.IsUndefinedSymbol`; a shadowing variable is not evidence of absence.

After `walkFacts` has finished a file, keep a candidate only if its `FnRef` matches both the reference site ID and target, and both sites have the same attribution (owner or unsupported reason). Drop other candidates. Thus a binding on an owned call also has a reference from that owner.

### 4.5 `fn_encloses`

Emit `fn_encloses(Outer, Inner)` for the immediate enclosing function execution context when both functions are collected. Match `walkFacts` ownership for bodies and parameters: decorators and computed member names execute in the surrounding context, not in the method body. Do not skip an uncollected execution context. Use this same chain for parameter calls, escapes and forwarding.

Lexical enclosure does not prove two closures share an invocation: `other.run()` inside `make(f, other)` can invoke a method from an earlier `make`. For captured parameters, emit parameter evidence only if every intervening closure is a fresh inline function literal invoked directly or passed directly as a callback at its creation site. Otherwise retain ordinary unresolved-call or unknown-transfer evidence and omit forwarding bindings. In particular, a returned method capturing `f` stays unbound. This restriction does not change enclosure rows.

### 4.6 Snapshot, merge and order

Add the new facts to `Snapshot`, sort by all fields and deduplicate full tuples as for `FunctionEscapes` and `FnRefs`. Do not deduplicate argument rows by site alone. In `keepModuleFiles`, retain enclosure rows only for retained functions; parameter rows only for retained functions and matching unresolved-call or unknown-escape evidence; and argument rows only for surviving call edges and their surviving referenced entities. A demoted edge must lose all bindings. Register no new sites, tracking rows or locations.

## 5. Schema (`backend/typescript/schema.mg`)

Add after `fn_value_escape_unknown`:

```
Decl fn_encloses(Outer, Inner)
  descr [
    extensional(),
    doc("Inner is a collected function whose nearest enclosing function-like node is the collected function Outer."),
    arg(Outer, "Outer"),
    arg_role(Outer, "entity"),
    arg_report_support(Outer, "required"),
    arg(Inner, "Inner"),
    arg_role(Inner, "entity"),
    arg_report_support(Inner, "required")
  ].

Decl param_call(Site, Fn, Index)
  descr [
    extensional(),
    doc("Unresolved invocation whose callee is eligible parameter Index of Fn. The site also has call_unresolved. Index excludes a this parameter."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(Index, "Index"),
    arg_representation(Index, "integer")
  ].

Decl param_escape(Site, Fn, Index)
  descr [
    extensional(),
    doc("Function-valued argument transfer (fn_value_escape) whose value is eligible parameter Index of Fn."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(Index, "Index"),
    arg_representation(Index, "integer")
  ].

Decl call_arg_fn(Site, Index, Ref)
  descr [
    extensional(),
    doc("At call_edge Site, runtime argument Index is a definite collected function. Ref is the fn_ref site of that argument."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Index, "Index"),
    arg_representation(Index, "integer"),
    arg(Ref, "Ref"),
    arg_role(Ref, "entity"),
    arg_report_support(Ref, "required")
  ].

Decl call_arg_param(Site, Index, Fn, ParamIndex)
  descr [
    extensional(),
    doc("At call_edge Site, runtime argument Index is eligible parameter ParamIndex of Fn, which encloses the call."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Index, "Index"),
    arg_representation(Index, "integer"),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(ParamIndex, "ParamIndex"),
    arg_representation(ParamIndex, "integer")
  ].

Decl call_arg_none(Site, Index)
  descr [
    extensional(),
    doc("At call_edge Site, runtime argument Index is absent, null or undefined."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Index, "Index"),
    arg_representation(Index, "integer")
  ].
```

Emit them in `backend/typescript/facts.go` next to the `fn_value_escape` loop.

In `backend/typescript/backend.go`, bump the implementation stamp to `typescript-producer-owner-context-3` and the contract version to `ts-vocabulary/5`.

## 6. Prelude (`backend/typescript/prelude.mg`)

Add after `module_has_unresolved_call`:

```
Decl fn_within(Inner, Outer).
fn_within(F, F) :- fn(F, _, _).
fn_within(I, O) :- fn_encloses(M, I), fn_within(M, O).

Decl call_arg_bound(Site, Index).
call_arg_bound(S, I) :- call_arg_fn(S, I, _).
call_arg_bound(S, I) :- call_arg_param(S, I, _, _).
call_arg_bound(S, I) :- call_arg_none(S, I).

Decl param_call_site(Site).
param_call_site(S) :- param_call(S, _, _).
Decl param_escape_site(Site).
param_escape_site(S) :- param_escape(S, _, _).

Decl param_obligation(Owner, Fn, Index).
param_obligation(O, F, I) :- param_call(S, F, I), site_owner(S, O).
param_obligation(O, F, I) :- param_escape(S, F, I), site_owner(S, O).
param_obligation(O, F, I) :- param_obligation(T, F, I), T != F, call_edge(S, T), site_owner(S, O), fn_within(O, F).
param_obligation(O, F, I) :- param_obligation(T, F, I), T != F, fn_ref(S, T), site_owner(S, O), fn_within(O, F).
param_obligation(O, P, J) :- param_obligation(F, F, I), call_edge(S, F), call_arg_param(S, I, P, J), site_owner(S, O).

Decl owner_has_unbound_call(Owner).
owner_has_unbound_call(O) :- call_unresolved(S), !param_call_site(S), site_owner(S, O).
owner_has_unbound_call(O) :- fn_value_escape_unknown(S), !param_escape_site(S), site_owner(S, O).
owner_has_unbound_call(O) :- param_obligation(F, F, I), call_edge(S, F), !call_arg_bound(S, I), site_owner(S, O).
owner_has_unbound_call(O) :- param_obligation(T, F, _), T != F, call_edge(S, T), site_owner(S, O), !fn_within(O, F).
owner_has_unbound_call(O) :- param_obligation(T, F, _), T != F, fn_ref(S, T), site_owner(S, O), !fn_within(O, F).
owner_has_unbound_call(O) :- param_obligation(F, F, _), fn_ref(S, F), site_owner(S, O).

Decl owner_reaches_unbound_call(Owner).
owner_reaches_unbound_call(O) :- owner_has_unbound_call(O).
owner_reaches_unbound_call(O) :- calls(O, T), owner_reaches_unbound_call(T).
owner_reaches_unbound_call(O) :- references(O, T), owner_reaches_unbound_call(T).

Decl owner_has_param_obligation(Owner).
owner_has_param_obligation(O) :- param_obligation(O, _, _).
```

Keep the atom order shown: each body starts from the smallest relation. Run `go test ./engine/...` to confirm the program stratifies.

### 6.1 Meaning

`param_obligation(O, F, I)`: running `O`, within an invocation of `F`, may call whatever was passed to `F` as argument `I`. A parameter call contributes it directly. It also propagates:

- through calls and references to closures subject to the ownership and capture restrictions in section 4.5;
- through forwarding: when `O` passes its own parameter to a function with an obligation.

`owner_has_unbound_call(O)`: `O` contains an invocation or transfer whose function cannot be established. The six rules cover, in order:

1. an unresolved call that is not a parameter call;
2. an unknown function-value transfer that is not a parameter transfer;
3. a call to `F` that leaves an obligated argument unbound;
4. a call to a closure carrying `F`'s obligation from outside `F`, such as a method of an object that `F` returned;
5. a reference to such a closure from outside `F`;
6. any use of an obligated function as a value, where its arguments will come from a caller lintai does not see. This includes passing it as a callback and `F` referencing itself.

Rule 2 makes the new predicate stricter than `owner_reaches_unresolved`, which ignores unknown transfers. Document this.

### 6.2 Why discharging is sound

When `X` calls `F` at site `S` and binds argument `I` to a known function `T`, the parameter call inside that invocation of `F` calls `T`. Section 4.4 guarantees `fn_ref(Ref, T)` owned by `X` at that argument, so `references(X, T)` holds. The strict predicates that follow references (`owner_reaches_unbound_call`, `owner_reaches_ambient_strict`, `calls_or_refs_reach`) therefore attribute everything `T` reaches to `X`.

If `T` itself has an obligation, the arguments the parameter call passes to `T` are unknown, and rule 6 reports `X`.

This argument assumes the extractor's existing static target model; it does not prove method dispatch against runtime replacement or overrides. An absent or nullish value discharges only the callback dependency: the call can still throw, and a `void` operand can still have effects. Relaxing the write or capture restrictions requires a soundness review.

### 6.3 How rules use it

A strict rule that previously required `!ts.owner_reaches_unresolved(O)` should require:

- `!ts.owner_reaches_unbound_call(O)`;
- and, for an unconditional claim about the function itself, also `!ts.owner_has_param_obligation(O)`, or a separate conditional finding. This applies even to internal functions when callers fall outside the rule's selected files.

## 7. Demand gating (`relation_operations.go`)

Add the new relations to `relationOperations`:

| Relation | Operations |
|---|---|
| `fn_encloses` | `functionOperations` |
| `param_call` | `callOperations` |
| `param_escape` | `callOperations` |
| `call_arg_param` | `callOperations` |
| `call_arg_none` | `callOperations` |
| `call_arg_fn` | `callOperations` plus `functionRefs: true` (the post-pass in section 4.4 needs `fn_ref` collection) |

The table lists prerequisites. Add explicit demand flags for the new work, including operation union and full collection. Existing relation requests must not start eligibility scans or allocate binding candidates. Gate both candidate collection and validation on demand for `call_arg_fn`. `fn_encloses` alone must not start `walkFacts`.

## 8. Documentation

### `docs/api.md`

- Add the six base relations and the prelude predicates of section 6, with the meanings from sections 6.1 and 6.3.
- In the invocation and prelude sections, add this distinction:

  > If `good()` calls `apply(pure)` and `bad()` calls `apply(Date.now)`, the unknown argument affects `bad`, not `good`. A forwarded parameter transfers the obligation to its caller. `apply` itself remains conditional.

- State that `owner_reaches_unbound_call` also reports unknown function values passed to external code (`fn_value_escape_unknown`), which `owner_reaches_unresolved` does not.

### `docs/examples.md`

Add a strict purity example built on `owner_reaches_unbound_call` and `owner_reaches_ambient_strict`. It reports exported functions with a parameter obligation separately.

### Release notes

Describe the new vocabulary, relations and predicates in the release notes. State that existing relations and predicates are unchanged.

## 9. Tests

### Extraction (`internal/tsgo/lintaiapi/facts_test.go`)

Add `TestCallbackParameterBindings`, with one fixture per case and exact rows asserted:

1. `apply(f){ return f(); }` called as `apply(pure)`, `apply(() => 1)` and `apply(obj.method)` (method on an object literal or class): one `param_call`, and one `call_arg_fn` per call site whose `Ref` is an existing `fn_ref` site with the right target.
2. `apply()`, `apply(undefined)`, `apply(null)` and `apply(void 0)`: `call_arg_none`.
3. `apply(Date.now)`, `apply(letBound)`, `apply(cond ? a : b)`, `apply(make())`, and `apply(...fns)` (including a spread before a bound position): no binding for that position.
4. Forwarding `retry(fn){ return apply(fn); }`: `call_arg_param(S, 0, retry, 0)`.
5. Ineligible parameters produce no `param_call`, and the site keeps `call_unresolved`:
   - assigned in the body, in a nested closure, by destructuring assignment, with `++`, or as a `for…of` target;
   - default value, destructured, or rest;
   - the function uses `arguments` or `eval`.
6. A `this` parameter shifts the index: `function g(this: X, f) { f(); }` gives index 0.
7. Nested closure `xs.map(x => f(x))`: `param_call(S, F, 0)` with the arrow as site owner, and `fn_encloses(F, arrow)`.
8. Escapes `xs.forEach(f)`, `p.then(f)`, `setTimeout(f)`: `param_escape`.
9. Not parameter calls: `new f()`, a tagged template `` f`x` ``, `f.call(null)`, `opts.cb()`.
10. Tagged template calls to a workspace function: no bindings.
11. An arrow in a computed method name belongs to the surrounding execution context. A returned method from another invocation cannot discharge a captured obligation.
12. Cover shorthand and rest destructuring writes, wrapped `eval`, sloppy JS `with`, shadowed `undefined`, and omitted rest slots. None may produce a false binding.

### Prelude (`engine/engine_test.go`)

Use the engine harness in `TestStrictRulesTreatUncertainCalleesAsIndeterminate` to execute the prelude and compare results by owner. `TestStrictReachabilityFacts` tests the extractor snapshot; it does not evaluate rules.

For each case, assert `owner_reaches_unbound_call`, `owner_has_param_obligation`, and the unchanged `owner_reaches_unresolved`:

1. `caller` passes a pure collected function: `caller` is clean, `apply` has an obligation, and `owner_reaches_unresolved(caller)` still holds.
2. `caller` passes a collected function that reads the clock: `owner_reaches_ambient_strict(caller, …)` holds.
3. `caller` passes `Date.now` or a `let`-bound function: `caller` reaches an unbound call.
4. Forwarding chain: a clean caller of `retry` is clean; a caller passing an unknown value to `retry` is unbound.
5. Nested closure: `apply2(f){ return [1].map(x => f(x)); }` called with a pure function is clean.
6. Escaping closure: `make(f){ return { run() { f(); } }; }`, and an outside function calling `make(pure).run()`, or calling `.run` on an object it got some other way: unbound.
7. Value use of a function with an obligation: `arr.map(apply)`, `setTimeout(apply)`, `apply.call(null, pure)`, `apply2(apply)`, and `apply` passing itself to `setTimeout` inside its own body: unbound.
8. Recursion: `apply(f){ if (x) apply(f); f(); }` terminates, and a clean caller stays clean.
9. A function with two parameter calls, one bound and one absent: clean. One bound and one unknown: unbound.
10. An unknown function value passed to external code (`xs.forEach(letBound)`): unbound by the new predicate, unchanged for `owner_reaches_unresolved`.

Check that every `call_arg_fn(S, I, Ref)` has a matching `fn_ref(Ref, T)` with the same owner or unsupported attribution reason as `S`. Include an unsupported instance field initializer and a cross-file `TsconfigFiles` case with a demoted call edge.

### Demand and parity

- `TestRelationOperationsCoversAllBaseRelations` passes with the six new relations.
- Extend `backend/typescript/demand_oracle_test.go` so `TestRequestedRelationsMatchFullCollection` has at least one row per new relation, with identical single-relation rows and anchors. In `TestDemandSkipsCollectors`, check that old relation requests skip the new work and enclosure alone skips `walkFacts`.
- `cmd/lintai` golden files: existing relations are byte-identical to the baseline. Regenerate with `LINTAI_UPDATE_GOLDEN=1` and review the diff to confirm it only adds rows of the new relations.

### Whole-repository gates

- On a clean checkout, run `scripts/sync-tsgo.sh "$(sed -n 's/^commit: //p' internal/tsgo/VERSION)"` and verify no changes.
- `go vet $(go list ./... | grep -v /internal/tsgo/internal/)`, `go test -count=1 ./...` and `go test -race -count=1 ./observe/... ./engine/... ./backend/... ./server/... ./cmd/...` pass.
- `BuilderVersion` matches `packages/lintai/package.json` (`0.11.3`).
- `pnpm build`, all JS package tests, `pnpm smoke:npm`, `pnpm smoke:oxlint` and `testdata/consumer-module` pass.
- `pnpm bench:g3`: finding and order hashes identical to `7776dc9`. This suite requests functions and modules; it does not measure callback extraction. Separately run `LINTAI_EXTRACT_TIMING=1 <binary> facts --workspace-root <pinned-zod-workspace>` in full collection, discarding stdout. Alternate baseline and candidate binaries for five fresh processes each on the same machine. Record both median `walk_ms` values and require the candidate to be within 3% of baseline.

## 10. Done when

- Every test in section 9 passes on macOS arm64 and Linux.
- Existing base relations and prelude predicates produce the same rows as at `7776dc9`.
- `docs/api.md`, `docs/examples.md` and the release notes describe the new relations and predicates, and the strict-rule guidance in section 6.3.

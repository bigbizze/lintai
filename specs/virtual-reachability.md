# Virtual reachability in lintai

Status — proposed. Baseline — lintai 0.13.1 (`b300420`), Mangle v0.7.0.

## 1. Decision

Answer strict transitive closure queries through the existing read-only fact
router. Keep the logical clauses for analysis and proof search. Compute the
ordinary edge relation completely, including its errors. Traverse only when a
consumer reads the closure. A rule such as

```prolog
violation(A, B) :- entrypoint(A), ts.calls_reach(A, B).
```

can then search from each entrypoint. An unrestricted query still asks for all
pairs. A graph with N vertices can have N² reachable pairs.

Do not infer seeds from consumer expressions, move guards into recursion,
generate a second logical program or introduce another retry. (The direction
aliases in §3 change only which endpoint a lookup searches from.) PR #62 showed
that restricting the logical relation can hide a failing expression or expose
one after negation. Every lookup here must answer the full relation for its
actual arguments. Keep Mangle unmodified. Verify the integration before
enabling it by default.

## 2. Delivery and eligibility

### Prototype decision

Does repeating searches across rules cost more than we save by avoiding
the full shared closure? Test only `ts.calls_reach` behind an internal
`testHooks` switch. Keep ordinary evaluation as the control. No public switch.

- Include the shared graph, per-attempt memoization, registration bypass,
  consumer routing, planner classification and orders in §4, limits, abort
  and retry in §5, and internal counters for the §7 comparison.
- Exclude the other three closures, public timing v3, proof budgeting and
  its marker, warning changes, SDK work and private closure recognition.
  Run both benchmark variants without explanations. The test hook leaves
  explain runs on the ordinary path. Production behavior stays unchanged.
- Run §7 excluding proof and stage 2 checks. Publish the comparison before
  proceeding. A selective win alone cannot justify broad-consumer regressions.

### Production stages

Deliver one PR per stage. Enable only after the applicable §7 gates pass.

1. Implement the graph store, planning, accounting, explanations and timing
   for the TypeScript catalog's `ts.imports_reach`, `ts.calls_reach`,
   `ts.calls_or_refs_reach` and `ts.type_contains`. Check the definitions as
   well as the names. Match the names under each configured producer
   namespace, not only `ts`. Use `module_imports`, `calls`, the union of `calls`
   and `references`, and `type_child` respectively. For the union use the
   existing four clauses in `backend/typescript/prelude.mg`. Verify exactly
   one base and matching recursive step per named input, with the same
   orientation. Merge duplicate edges in the index. No extra catalog rows,
   prelude edit or producer identity change. Keep the fact-limit option,
   default and policy digest inputs. Document changed budget outcomes in §5.
2. **Deferred.** Require a measured private-rule case that benefits beyond
   existing propagation helpers and a separate decision after stage 1.
   Extend the same recognizer to private rules. Add
   `transitiveClosure({edge, out})` to `@lintai/sdk` using its existing name
   and alias checks. Emit a declaration and the first two clauses below.
   Handwritten equivalents have identical eligibility. No new syntax or SDK
   metadata. Update warnings and authoring guidance in the same PR.

For a single edge accept one base clause and one of the two recursive clauses, modulo
variable names and clause order. The edge must be the same ordinary positive
binary predicate throughout. Require distinct named variables in each role.

```prolog
reach(A, B) :- edge(A, B).
reach(A, C) :- edge(A, B), reach(B, C).
reach(A, C) :- reach(A, B), edge(B, C).
```

Check the analyzed logical program before physical planning. Require a plain
declaration, a singleton recursive strongly connected component (SCC), no
initial closure facts, and a completed, materialized edge dependency. Exclude
extra terms, transforms, temporal or special predicates, virtual edges, mutual
recursion and direct reporting of the closure. Answer `expectNonEmpty` for
a virtual closure from the presence of any edge, without traversing it.
Determine catalog eligibility from the full catalog graph at plan time.
Keep ordinary evaluation if another catalog unit depends on the closure.
Determine consumer eligibility independently per compiled rule before
warning collection. Adding or removing another rule must never change
strategy, warnings or budget for this rule.

Use the binding test in §4 for each rule and closure. A rule that needs an
unbound scan keeps the shared materialized relation for that symbol.

Mangle's ordinary store iterates Go maps. Deterministic predicate order
does not guarantee stable aggregate input order. A different enumeration
can still change a verdict by changing an observed list or floating reduction.
Keep ordinary evaluation when a downstream reduction, direct or indirect,
can observe row order (including `fn:collect` and unknown reducers). Allow
row-local transforms and proven order-independent reductions such as count
when §4 permits them. This limits new observable changes without promising
that existing order-sensitive rules are deterministic.

If ordinary and virtual consumers coexist, share the edge input and schedule
distinct ordinary and graph unit variants only as needed, with separate
internal IDs, dependency holds and counts. Each rule binds exactly one
variant per symbol. For the initial prototype, exercise this coexistence
before public activation. For an unsupported
shape, keep the existing evaluator and warning analysis. Never switch
strategies after a traversal error.

## 3. Ownership and lookup

- Preserve logical analysis, stratification, fact demand and proof clauses.
  In the physical evaluation inputs remove the eligible closure's defining
  stratum and treat its symbol as a read-only input. Remap affected stratum
  indexes and keep the edge producer scheduled. Ensure Mangle never derives,
  preloads or writes that symbol. In stage 2 construct the private index
  lazily on first read after the edge stratum finishes, using the current
  attempt's writable or routed edge store. Prove this order in a focused test.
- In stage 1 use the existing catalog job and dependency order. Build immutable
  forward and reverse adjacency once per run and closure from the completed
  edge store. Copy the required data before releasing the upstream dependency.
  Publish the graph through the existing unit lifetime management. Hold
  transitive proof inputs for explain as today. Release graphs after their
  last user, including on failure or cancellation. Share only immutable data.
- Distinguish known counts, missing materialized counts and virtual relations
  in `engine/routed_store.go`. Virtual registration bypasses the `addOne` scan.
  Never use zero as a cardinality estimate. List each predicate once. Route
  both `Contains` and `GetFacts` to the same implementation. Bind per-attempt
  graph views in a private overlay. The router currently shares the read map.
  Never mutate it for retries, siblings or explanations. Keep planning,
  timing, merging and registration free of implicit all-pairs scans.

| Arguments at lookup | Operation |
| --- | --- |
| Both bound | Choose direction as below, check that direction's completed search, then adjacency, then search in that direction |
| Source bound | Enumerate forward from that source |
| Target bound | Enumerate backward from that target |
| Neither bound | Iterate distinct sources in stable order and enumerate forward |

For membership, reject a missing outgoing source or incoming target immediately.
The store has no clause context for two runtime constants, so choose the search
direction per use from the premise order of the attempt, before its
first lookup, and again for the written order on a retry. For each use, positive
or negated, with both endpoints bound, a constant endpoint wins, then the
endpoint whose binding premise has the smaller known row estimate, then the
endpoint bound by the earlier premise. When all uses with a preference agree,
give the closure's view that direction. When they disagree, rename those
premises in a private copy of the attempt's program to one alias per direction.
All aliases of a closure read the same view, memo and budget. The aliases exist
only during evaluation: do not list them as predicates, and restore the logical
names in evaluation errors. Reports, proofs and timings use the logical program.
When no use has a preference, and for a use without one in a rule whose other
uses disagree, choose per lookup using the smaller starting degree, breaking
ties in favor of reverse for right recursion and forward for left recursion.
Check only that direction's completed search (not the opposite
direction or the pair memo) before adjacency and traversal, so the set of
charged pairs depends only on the set of lookups and not on probe order. On a
direct hit account for the pair once. Test the reverse check in
`entry(A), reach(A,B), reach(B,A)` on a chain. Cache hits may avoid work
only within the same attempt. Keep proof caches separate.

Use iterative, cycle-safe traversal. Complete a selected source or target
search and memoize it for the attempt. Never cache an incomplete search as complete. Skip
absent roots without growing an unbounded negative cache. Start from immediate
neighbors. Include the start only through a nonempty cycle or self-loop. Emit
each pair once, with original argument order, Mangle equality and deterministic
ordering. Preserve unification for repeated variables and wildcards. Use
compact vertex IDs interned with Mangle hash and equality checks. Raw Go
struct equality fails for separately allocated composite values. Honor callback stop errors immediately, including Mangle's
successful early exit for negation. Support nested reads from proof callbacks.

## 4. Join planning

### Select the relation before dispatch

At plan time inspect every use of the closure outside its definition in
the analyzed rule. A lookup qualifies if an endpoint is constant, already
bound by an earlier premise, or can be bound by a positive ordinary atom
in the same reorderable segment before the lookup. Track named variables
only. Wildcards, repeated unbound variables, negation and filters cannot
supply a binding. A graph atom with an established binding can supply a
binding for the next graph atom. Require an actual feasible ordering, so
two unbound graph atoms cannot justify each other.

For fixed-order clauses (including recursive and transform clauses) check
only the written prefix. Never move a binder through a barrier. Preserve
bindings established before a barrier when the planner can prove them.
If any use lacks a safe binding, route that rule's entire symbol to the
shared materialized variant. This includes a lone unbound closure. Keep
expect-only reads eligible via the edge test in §2. The decision is
independent of row counts. A legal but broad binder can still be expensive.

### Order eligible lookups

In `engine/join_order.go` classify a graph lookup by the four patterns above
using constants and variables bound at that step. Prefer a connected ordinary
atom that binds an endpoint before an unbound graph scan, even when the graph
is first and has unknown cardinality. Apply this before the existing unknown
first-atom preference. Prefer membership over one-bound traversal when other
costs tie. Omit virtual predicates from `collectKnownEDBCounts`. Apply graph
ranking in candidate selection before the mixed known/unknown count shortcut
in `pickNextCandidate`. Consider the connected component of potential binders
so a selective two-hop binder can win. Prefer cheap ordinary indexed filters
to uncached graph searches at equal connectivity. Retain stable written-order ties and avoid unrelated cross products.
In a premise segment with a positive graph lookup, treat an atom whose arguments are all constants as fully bound,
so that it runs once before traversals and unrelated scans.
Do not assume a bound endpoint always makes traversal cheap.

When the next atom is the first graph lookup of a segment, it has one bound
endpoint, and its other endpoint feeds a second graph lookup, first place an
ordinary atom that binds the far endpoint of the second lookup. The second
lookup is then a membership check with one search per far endpoint, not one
search per middle vertex. After the binder is placed, the original first lookup
must run before any other lookup that enumerates vertices. Otherwise the second
lookup can run first, enumerate every vertex that reaches the far endpoint, and
pass each one to the first lookup. Ordinary atoms and membership checks keep
their rank and can still run before the first lookup.

Do this only when the binder has a known estimate of at most 10 rows, because it
multiplies the rows that reach the lookups. A binder with an unknown count keeps
its ordinary rank. On generated graphs with 10 binder rows this reduced
evaluation from 480 ms to 10 ms when the middle vertices had long tails. The
row limit does not bound the size of each search. When the root reached 2
functions and 9 of the 10 sinks had 20,000 callers each, evaluation increased
from 0.15 ms to 8 ms and from 3 to 180,003 charged pairs. The extra pairs can
make a rule exceed a low fact limit.

Constrain candidate selection to maintain the feasible order above. Preserve
barriers, binding requirements, negation and filter placement. A graph lookup
must never evaluate consumer expressions. Keep unbound graph enumeration
available for proof reads, store tests and the existing written-order retry
when the original order requests it. Count retry scans separately.

### Required order fixtures

Each row is an independent clause body. Numbers are materialized predicate
row counts. `derived` is a private predicate of unknown size. `reach` has
unknown cardinality in the virtual variant. V means virtual and M means
shared materialization. For M the ordinary planner applies.

| Written premises | Counts | Required first attempt |
| --- | --- | --- |
| `reach(A,B), sink(B)` | sink 2 | V · `sink(B), reach(A,B)` |
| `sink(B), reach(A,B)` | sink 2 | V · `sink(B), reach(A,B)` |
| `derived(A), reach(A,B)` | derived unknown | V · `derived(A), reach(A,B)` |
| `reach(A,B), derived(A)` | derived unknown | V · `derived(A), reach(A,B)` |
| `reach(A,B), other(X), sink(B)` | other 1, sink 2 | V · `sink(B), reach(A,B), other(X)` |
| `reach(A,B), owner(S,B), use(S)` | owner 50,000, use 2 | V · `use(S), owner(S,B), reach(A,B)` |
| `root(A), reach(A,B), exported(A)` | root 2, exported 500 | V · `root(A), exported(A), reach(A,B)` |
| `root(A), reach(A,B), reach(B,A)` | root 1 | V · written order, then membership on the second lookup |
| `root(A), reach(A,B), reach(B,C), sink(C)` | root 1, sink 2 | V · `root(A), sink(C), reach(A,B), reach(B,C)` |
| `root(A), sink(C), reach(A,B), reach(B,C)` | root 1, sink 5,000 | V · `root(A), reach(A,B), reach(B,C), sink(C)` |
| `reach("a",B)` | none | V · written order |
| `reach(A,B), other(X)` | other 1 | M · no endpoint binder |
| `reach(A,B), lintai.glob(A,"*"), sink(B)` | sink 2 | M · written order, barrier blocks sink |
| `reach(A,B), seen(A)` in a recursive clause for `seen` | seen unknown | M · written order |
| `seen(A), reach(A,B)` in a recursive clause for `seen` | seen unknown | V · written order |

## 5. Limits, failures and cancellation

Use the existing per-rule `--fact-limit` L. One private attempt owns all its
memo state. Charge each distinct (closure, source, target) discovered once,
including work for failed membership queries. Direct hits are single known
pairs and do not establish search completion. Deduplicate across forward,
reverse and unrestricted searches. Keep separate completion markers per
direction. Repeated reads of a completed search do no further traversal.
An empty search must have bounded overhead. Counts and outcomes must be
independent of other rules, worker scheduling and timing collection.

Let C be the existing distinct transitive materialized catalog cost, D the
private writable count less preloaded facts and M the distinct memo count.
Virtual catalog units contribute no fixed closure rows. Reject C > L before
evaluation. Enforce C + D + M > L during memo insertion and in the existing
final check, including transform outputs. Equality passes. Use overflow-safe
arithmetic, including a preflight check for Mangle's initial estimate plus L.
Add M to the router's estimate above its fixed read-only and
writable totals so Mangle sees attempt growth from its initial baseline.
Preserve its full L intermediate and delta checks. Its periodic checks alone
cannot stop one large lookup. The guard limits facts, not total CPU or bytes.
Dense graphs can cause many repeated edge inspections across distinct roots.
Record that work. Do not add a second public option.

Mangle's positive premise ignores the lookup return error
(`engine/premise.go` in v0.7.0). Returning an error alone allows later
expressions to run on incomplete data. Abort synchronous evaluation immediately
with a private typed panic on graph limit, cancellation or internal failure.
Recover only this type specially at `runEvaluation`, preserving the original
error and its limit classification. Keep existing unexpected-panic handling.
Verify same-goroutine propagation and cleanup. Outside controlled evaluation
and proof boundaries use ordinary errors. Propagate cancellation
through graph construction, adjacency scans and enumeration. Distinguish
callback control flow from internal failure. Discard all partial results on
failure. Decide retry once after each attempt's cumulative check. With changed
join order and live context allow one written-order retry for existing Mangle
evaluation limits, graph budget exhaustion, or final excess with M > 0.
M depends on join order. For example, C=100, D=20 and L=150 fail with M=40
but pass with M=5. Use a fresh attempt and budget. No retry for invariant
preflight rejection, purely materialized final excess or cancellation.
Report fallback only for an actual retry.

Charging demanded pairs can let previously failing rules pass. Different
intermediate joins can also cost more. Compare outcomes against
ordinary evaluation and investigate every pass-to-fail change before release.

## 6. Explanations and reporting

Use the existing logical proof search with the completed edge inputs and a
separate read view over the same graphs. Keep evaluation strategy, budget,
diagnostics and exit status identical with and without `--explain`. Proof
lookups never increase M. Support grounded negation through `Contains`.
Preserve stable proofs. Detect loss of useful proofs in tests because
`explain` can silently return the goal alone.

Proof search follows written order. The existing explanation adapter collects
and sorts all matches using the whole-atom comparator and tie breaks for
virtual reads just as for ordinary reads. Prefer reverse membership searches
for right-recursive proofs and forward for left-recursive proofs. Mangle can
keep enumerating after finding enough solutions. Bound proof-only memo pairs
per rule by L independently of evaluation; the rows the adapter collects for
one lookup are a subset of those memoized pairs. Reuse completed searches
within that allowance.
On exhaustion abort to a typed recovery boundary around provenance, including
from boolean `Contains`. Discard the entire affected proof. Return the ground
goal followed by the literal line `[partial: graph proof budget exceeded]`
in the explanation string array. Document the marker. Never assert absence
on an incomplete search. Keep Mangle's existing depth behavior separate.
Keep cancellation effective.

Add a versioned timing contract (v3) in `docs/api.md`. Distinguish graph build
time and edge counts from per-rule lookup counts by pattern, memo pairs,
traversals, inspected edges and cache hits. Separate proof work and discarded
attempts. Report virtual predicate and shared aggregate `rows` as null.
Use `strategy: "virtual"` and a distinct `shared_id` for graph entries.
Put `edges` on the shared entry; `elapsed_us` is the index build time for a
virtual unit. Add `rules[].graph_attempts` in execution order with `status`
and `graphs` sorted by predicate.
Each graph has `name`, `membership`, `forward`, `reverse`, `unbound` lookup
counts, `memo_pairs`, `traversals`, `edges_inspected` and `cache_hits`.
Retain counters on failure. Record proof work separately as `proof_graphs`
with the same counters, plus rule-level `explain_us` and `partial_graph_proofs`.
Do not count memo pairs again
as shared rows. Keep output deterministic apart from timing values.

Suppress the all-pairs warning only for closures selected for virtual
evaluation. Keep guidance for expensive unbound uses and for
`reachesFrom`, `reachesTarget` and `typeReaches`. Propagating a property or
reason can require far fewer rows than retaining all endpoint identities.

## 7. Acceptance

Use only repository fixtures and generated workloads. Keep an ordinary
materialization control in the test harness for the same logical program.
Use 0.13.1 as the release baseline. No consumer
repository is required.

| Area | Required evidence |
| --- | --- |
| Semantics | Differential answers on cyclic, disconnected and dense graphs for all four patterns, repeated variables, duplicates, positive and negative uses, failed edge expressions and guarded division. Compare actual violations and errors, including nonempty reports. |
| Ownership | No traversal during registration or unused graph reads. A graph survives upstream release. Add and remove ordinary, virtual and expect-only siblings across refreshes. Check routing for collection and count. Race-test shared use, retries, cancellation and cleanup. |
| Planning | Verify §4 orders and actual lookup patterns. A rule with both selective and unbound uses reads one shared materialization. Two unbound consumers share one build and perform zero private searches. |
| Limits | Exercise L−1, L and L+1, failed membership across many sources, reverse overlap, catalog-only overflow, intermediate limits and a successful retry. An oversized single lookup stops before retaining the excess pair. |
| Proofs | Compare deterministic witnesses for cycles, long paths and negation. Exercise unbound proof reads and exhausted proof allowance. No verdict change or false absence. |
| Stage 2 | Both recursive forms and SDK output use the same path. A named filtered edge works. An extra guard, mutual dependency or directly reported closure takes the ordinary path. |

Extend `testdata/perf` with an isolated selective root query and its reversed
written order. Include a target query, repeated misses, overlapping dense
searches and a full enumeration control. Measure 1, 4 and 16 broad consumers
of one closure with binders that select nearly all sources. Verify that they
actually use the virtual variant. Separately run the same consumer counts
without binders and verify shared materialization. Include a chain with reverse membership, constant lookups, two graph
atoms and a selective multi-hop binder. Run the existing generated suite
unchanged as a separate control. Use the same machine, toolchain, input,
limit and worker settings (1 and 4). Warm up once and alternate at least five
measured runs per variant. Publish median process CPU, elapsed time, peak RSS,
graph counters and rule outcomes with commands and input sizes.

Require zero unbound first-attempt scans for the reorderable selective cases,
fewer charged pairs than full closure and lower median CPU on the isolated
selective workload at both worker settings. Stop before stage 1 if any
median CPU or RSS regression exceeds 10% against the ordinary control
on the original suite, broad consumer matrix or full-enumeration control.
Resolve the regression and rerun the comparison before proceeding. If repeated
traversals dominate, assess sharing immutable completed searches with
independent logical charges before adding more caching. Retain the simpler ordinary
path if the prototype cannot meet correctness or resource requirements.

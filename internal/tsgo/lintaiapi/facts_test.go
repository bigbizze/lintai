package lintaiapi

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const strictConfig = `{
  "compilerOptions": {
    "target": "es2022",
    "module": "preserve",
    "moduleResolution": "bundler",
    "strict": true,
    "noEmit": true,
    "baseUrl": ".",
    "paths": { "@/*": ["src/*"] }
  },
  "include": ["src/**/*.ts"]
}
`

func buildTestSnapshot(t *testing.T, files map[string]string) *Snapshot {
	t.Helper()
	root := t.TempDir()
	if _, ok := files["tsconfig.json"]; !ok {
		files["tsconfig.json"] = strictConfig
	}
	paths := writeWorkspace(t, root, files)
	snapshot, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: paths})
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func describeImport(edge ImportEdge) string {
	text := fmt.Sprintf("%s %s -> %s %s", edge.FromPath, edge.Specifier, edge.ToPath, edge.Form)
	if edge.Internal {
		text += " internal"
	}
	if edge.Unresolved {
		text += " unresolved"
	}
	if edge.Package != "" {
		text += " package=" + edge.Package
	}
	if edge.AmbientModule != "" {
		text += fmt.Sprintf(" ambient=%s origins=%v", edge.AmbientModule, edge.AmbientOrigins)
	}
	if edge.IsTypeOnly {
		text += " type"
	}
	return text
}

// Every import form makes an edge. An edge records its form, whether it
// resolves to a workspace source file, whether it resolves at all, and
// the package name when physical resolution supplies package evidence. Ambient
// modules resolve without being labeled as packages. Before this, only import
// declarations made edges, and an import that resolved into node_modules
// was marked internal.
func TestImportEdgesForEveryForm(t *testing.T) {
	snapshot := buildTestSnapshot(t, map[string]string{
		"node_modules/pkg/package.json": `{ "name": "pkg", "version": "1.0.0", "types": "index.d.ts" }`,
		"node_modules/pkg/index.d.ts":   "export declare function run(): void;\n",
		"node_modules/pkg/sub.d.ts":     "export declare const sub: number;\n",
		"src/types.d.ts":                "declare module \"virtual:env\" { export const mode: string; export function read(): string; }\n",
		"src/b.ts":                      "export const b = 1;\nexport type B = number;\n",
		"src/a.ts": `import { b } from "./b";
import type { B } from "./b";
import { run } from "pkg";
import { sub } from "pkg/sub";
import { mode, read } from "virtual:env";
import { missing } from "./missing";
import { alias } from "@/typo";
export * from "./b";
export { b as renamed } from "./b";
export type { B as BType } from "./b";
import eq = require("./b");
const required = require("./b");
export async function lazy() { return import("./b"); }
export type Lazy = typeof import("./b");
export const used = [b, run, sub, mode, missing, alias, eq, required] as unknown as B;
read();
`,
	})
	got := make([]string, 0, len(snapshot.ImportEdges))
	for _, edge := range snapshot.ImportEdges {
		got = append(got, describeImport(edge))
	}
	want := []string{
		"src/a.ts ./b -> src/b.ts static internal",
		"src/a.ts ./b -> src/b.ts static internal type",
		"src/a.ts ./b -> src/b.ts reexport internal",
		"src/a.ts ./b -> src/b.ts reexport internal",
		"src/a.ts ./b -> src/b.ts reexport internal type",
		"src/a.ts ./b -> src/b.ts import_equals internal",
		"src/a.ts ./b -> src/b.ts require internal",
		"src/a.ts ./b -> src/b.ts dynamic internal",
		"src/a.ts ./b -> src/b.ts import_type internal type",
		"src/a.ts ./missing -> ./missing static unresolved",
		"src/a.ts @/typo -> @/typo static unresolved",
		"src/a.ts pkg -> pkg static package=pkg",
		"src/a.ts pkg/sub -> pkg/sub static package=pkg",
		"src/a.ts virtual:env -> virtual:env static ambient=virtual:env origins=[{declaration_file src/types.d.ts}]",
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("import edges differ:\ngot:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !slices.ContainsFunc(snapshot.ExternalCalls, func(call ExternalCall) bool {
		return call.OriginKind == OriginKindAmbientModule && call.Module == "virtual:env" && call.Name == "read"
	}) {
		t.Fatalf("ambient module call lost its origin: %+v", snapshot.ExternalCalls)
	}
}

// A method call links only to the declaration that the checker resolves.
// seen.add() on a Set and ids.text() on a parameter must not link to the
// local functions add and text. Module-scope calls and calls in anonymous
// default exports have a caller. Calls to declarations outside the
// workspace sources are external calls.
func TestCallEdgesFollowTheResolvedSignature(t *testing.T) {
	snapshot := buildTestSnapshot(t, map[string]string{
		"src/a.ts": `function add(value: number): number {
  return Date.now() + value;
}
const text = (value: number): string => String(value);
export function collect(values: number[]): Set<number> {
  const seen = new Set<number>();
  for (const value of values) seen.add(value);
  return seen;
}
export function show(ids: { text(id: string): string }, id: string): string {
  return ids.text(id);
}
export function direct(): string {
  return text(add(1));
}
export function parse(raw: string): unknown {
  return JSON.parse(raw);
}
class Box {
  open(): number { return add(2); }
  handler = () => this.open();
  get size(): number { return add(5); }
  [Symbol.iterator] = () => add(6);
}
export const box = new Box();
add(3);
export default () => add(4);
`,
	})
	calls := make([]string, 0)
	for _, edge := range snapshot.CallEdges {
		from := edge.FromName
		if edge.FromModule {
			from = "<module>"
		}
		calls = append(calls, fmt.Sprintf("%s -> %s", from, edge.ToName))
	}
	slices.Sort(calls)
	wantCalls := []string{
		"<module> -> add",
		"Box.[Symbol.iterator] -> add",
		"Box.handler -> Box.open",
		"Box.open -> add",
		"Box.size -> add",
		"default -> add",
		"direct -> add",
		"direct -> text",
	}
	if !slices.Equal(calls, wantCalls) {
		t.Fatalf("call edges differ:\ngot:\n%s\nwant:\n%s", strings.Join(calls, "\n"), strings.Join(wantCalls, "\n"))
	}

	names := make(map[string]string)
	for _, fn := range snapshot.Functions {
		names[fn.SemanticKey] = fn.Name
	}
	external := make([]string, 0)
	for _, call := range snapshot.ExternalCalls {
		external = append(external, fmt.Sprintf("%s %s %s", names[call.FromSemanticKey], call.Module, call.Name))
	}
	slices.Sort(external)
	wantExternal := []string{
		"text lib String",
		"add lib DateConstructor.now",
		"collect lib Set",
		"collect lib Set.add",
		"parse lib JSON.parse",
	}
	slices.Sort(wantExternal)
	if !slices.Equal(external, wantExternal) {
		t.Fatalf("external calls differ:\ngot:\n%s\nwant:\n%s", strings.Join(external, "\n"), strings.Join(wantExternal, "\n"))
	}

	unresolved := make([]string, 0)
	for _, call := range snapshot.CallsUnresolved {
		if call.FromModule {
			unresolved = append(unresolved, "<module>")
		} else {
			unresolved = append(unresolved, names[call.FromSemanticKey])
		}
	}
	slices.Sort(unresolved)
	if want := []string{"<module>", "show"}; !slices.Equal(unresolved, want) {
		t.Fatalf("unresolved calls differ:\ngot  %q\nwant %q", unresolved, want)
	}
}

func TestGetterReturnedCallablesRemainUnresolved(t *testing.T) {
	snapshot := buildTestSnapshot(t, map[string]string{
		"node_modules/pkg/package.json": `{ "name": "pkg", "types": "index.d.ts" }`,
		"node_modules/pkg/index.d.ts":   "export declare class External { constructor(); get run(): () => void; method(): void; }\n",
		"src/a.ts": `import { External } from "pkg";
async function suspends() { await 0; }
const box = {
  get run() { return suspends; },
  get callback() { return async () => { await 0; }; },
  get maker() { return Worker; },
  method() {}
};
class Worker {
  constructor() {}
  get run() { return suspends; }
  method() {}
}
const worker = new Worker();
const external = new External();
export function invoke(mixed: Worker | { run(): void }) {
  box.run();
  box.callback();
  new box.maker();
  worker.run();
  box.method();
  worker.method();
  external.run();
  external.method();
  mixed.run();
}
`,
	})
	var calls []string
	for _, edge := range snapshot.CallEdges {
		calls = append(calls, fmt.Sprintf("%d: call %s", edge.Range.StartLine, edge.ToName))
	}
	for _, call := range snapshot.ExternalCalls {
		calls = append(calls, fmt.Sprintf("%d: external %s %s", call.Range.StartLine, call.Module, call.Name))
	}
	for _, call := range snapshot.CallsUnresolved {
		calls = append(calls, fmt.Sprintf("%d: unresolved", call.Range.StartLine))
	}
	slices.Sort(calls)
	want := []string{
		"14: call Worker.constructor",
		"15: external pkg External",
		"17: unresolved",
		"18: unresolved",
		"19: unresolved",
		"20: unresolved",
		"21: call box.method",
		"22: call Worker.method",
		"23: unresolved",
		"24: external pkg External.method",
		"25: unresolved",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("call outcomes differ:\ngot:\n%s\nwant:\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
	}
}

// Every call site has exactly one of call_edge, external_call and
// call_unresolved, so a strict rule can fail closed on calls that the
// checker does not resolve. A function used as a value is a fn_ref, and an
// import() or require() with a computed specifier is an import_opaque.
func TestStrictReachabilityFacts(t *testing.T) {
	snapshot := buildTestSnapshot(t, map[string]string{
		"node_modules/pkg/package.json": `{ "name": "pkg", "version": "1.0.0", "types": "index.d.ts" }`,
		"node_modules/pkg/index.d.ts":   "export declare function run(): void;\nexport declare const handlers: { go(): void };\n",
		"src/effect.ts":                 "export function effect(): number { return Date.now(); }\n",
		"src/a.ts": `import { effect } from "./effect";
import { run, handlers } from "pkg";
type Deps = { load(): number };
export function inject(deps: Deps, cb: () => number, table: Record<string, () => void>, loose: any): number {
  const f = deps.load;
  f();
  table["k"]();
  cb?.();
  loose();
  run();
  handlers.go();
  return deps.load();
}
export function wire(): number {
  return inject({ load: effect }, effect, {}, null);
}
export const registry = [effect];
export async function load(name: string) {
  await import(name);
  await import(` + "`./${name}`" + `);
  await import(` + "`./effect`" + `);
  return require("./" + name);
}
class Plain {}
export const plain = new Plain();
`,
		"src/b.ts": `export function hidden(read: () => number, tag: (s: TemplateStringsArray) => string): void {
  read.call(undefined);
  read.apply(null, []);
  [1].map(read);
  tag` + "`x`" + `;
  [1].map(() => 1);
  [1].filter(Boolean);
}
class Stamped {
  stamp = Date.now();
}
class Base {
  constructor() {}
}
class Quiet extends Base {
  handler = () => 1;
}
export const made = [new Stamped(), new Quiet()];
`,
	})
	names := make(map[string]string)
	for _, fn := range snapshot.Functions {
		names[fn.SemanticKey] = fn.Name
	}
	callers := func(items []CallUnresolved) []string {
		result := make([]string, 0, len(items))
		for _, item := range items {
			name := names[item.FromSemanticKey]
			if item.FromModule {
				name = item.FromPath
			}
			result = append(result, fmt.Sprintf("%s:%d", name, item.Range.StartLine))
		}
		slices.Sort(result)
		return result
	}
	if got, want := callers(snapshot.CallsUnresolved), []string{
		"src/a.ts:25",
		"inject:6",
		"inject:7",
		"inject:8",
		"inject:9",
		"inject:12",
		"src/b.ts:18",
		"hidden:2",
		"hidden:3",
		"hidden:5",
	}; !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Fatalf("unresolved calls differ:\ngot  %q\nwant %q", got, want)
	}

	external := make([]string, 0)
	for _, call := range snapshot.ExternalCalls {
		if call.FromPath == "src/a.ts" {
			external = append(external, call.Module+" "+call.Name)
		}
	}
	slices.Sort(external)
	if want := []string{"pkg go", "pkg run"}; !slices.Equal(external, want) {
		t.Fatalf("external calls differ:\ngot  %q\nwant %q", external, want)
	}

	refs := make([]string, 0)
	for _, ref := range snapshot.FnRefs {
		owner := names[ref.FromSemanticKey]
		if ref.FromModule {
			owner = ref.FromPath
		}
		if owner == "" {
			owner = "unsupported"
		}
		refs = append(refs, fmt.Sprintf("%s -> %s:%d", owner, names[ref.ToSemanticKey], ref.Range.StartLine))
	}
	slices.Sort(refs)
	if want := []string{
		"hidden -> <anonymous@178>:6", "src/a.ts -> effect:17", "unsupported -> Quiet.handler:16", "wire -> effect:15", "wire -> effect:15",
	}; !slices.Equal(refs, want) {
		t.Fatalf("function references differ:\ngot  %q\nwant %q", refs, want)
	}

	opaque := make([]string, 0)
	for _, item := range snapshot.ImportsOpaque {
		opaque = append(opaque, fmt.Sprintf("%s:%d", item.FromPath, item.Range.StartLine))
	}
	slices.Sort(opaque)
	if want := []string{"src/a.ts:19", "src/a.ts:20", "src/a.ts:22"}; !slices.Equal(opaque, want) {
		t.Fatalf("opaque imports differ:\ngot  %q\nwant %q", opaque, want)
	}
	dynamic := 0
	for _, edge := range snapshot.ImportEdges {
		if edge.Form == ImportFormDynamic {
			dynamic++
		}
	}
	if dynamic != 1 {
		t.Fatalf("want one dynamic import edge for the template literal without substitutions, got %d", dynamic)
	}
}

func TestWrappedFunctionBindings(t *testing.T) {
	const source = `interface OwnershipOnly { secret: string }
const callback = (async (value: OwnershipOnly) => { await value; });
export const exported = ((async () => { await 1; })!);
const object = { handler: (((function () { return 1; }) as () => number)!) };
class Box { handler = (<() => number>(() => 1)); }
const alias = (function original() { return 1; });
const direct = () => 1;
export const directAsync = async () => 1;
export const wrappedAsync = (async () => 1);
export const checkedAsync = (async () => 1) satisfies () => Promise<number>;
export function total(box: Box): void { void callback; void object.handler; void box.handler; void alias; void direct; }
export default ((() => 1) satisfies () => number);
`
	snapshot := buildTestSnapshot(t, map[string]string{"src/main.ts": source})
	functions := make(map[string]Function)
	for _, fn := range snapshot.Functions {
		functions[fn.SemanticKey] = fn
	}
	byName := make(map[string]string)
	for _, fn := range snapshot.Functions {
		byName[fn.Name] = fn.SemanticKey
	}
	var anonymous []string
	for _, item := range []struct {
		fragment, token, kind string
		exported              bool
		parameters            int
	}{
		{"const callback = (async (value:", "async", "arrow_function", false, 1},
		{"export const exported = ((async", "async", "arrow_function", true, 0},
		{"handler: (((function () { return 1; })", "function", "function_expression", false, 0},
		{"handler = (<() => number>(() => 1)", "() => 1", "arrow_function", false, 0},
		{"export default ((() => 1)", "() => 1", "arrow_function", true, 0},
		{"export const wrappedAsync = (async", "async", "arrow_function", true, 0},
		{"export const checkedAsync = (async", "async", "arrow_function", true, 0},
	} {
		offset := strings.Index(source, item.fragment) + strings.Index(item.fragment, item.token)
		key := byName[fmt.Sprintf("<anonymous@%d>", offset)]
		fn, ok := functions[key]
		if !ok || fn.IsExported != item.exported || fn.SignatureOmitted || fn.Signature == nil || len(fn.Signature.ParameterTypes) != item.parameters || fn.Signature.ReturnType == "" || !fn.Signature.Complete {
			t.Errorf("wrapped function %q: %+v", item.fragment, fn)
		}
		anonymous = append(anonymous, key)
	}
	if direct := functions[byName["directAsync"]]; direct.Signature.ReturnType == "" || direct.Signature.ReturnType != functions[anonymous[5]].Signature.ReturnType || direct.Signature.ReturnType != functions[anonymous[6]].Signature.ReturnType {
		t.Errorf("direct, wrapped and satisfies bindings have different return types: %q, %q, %q", direct.Signature.ReturnType, functions[anonymous[5]].Signature.ReturnType, functions[anonymous[6]].Signature.ReturnType)
	}
	for _, key := range []string{byName["original"], byName["direct"]} {
		if fn, ok := functions[key]; !ok || fn.SignatureOmitted || fn.Signature == nil || fn.Signature.ReturnType == "" {
			t.Errorf("named function identity or signature changed: %+v", fn)
		}
	}
	wantRefs := []string{anonymous[0], anonymous[2], anonymous[3], byName["original"], byName["direct"]}
	var refs []string
	for _, ref := range snapshot.FnRefs {
		if ref.FromSemanticKey == byName["total"] {
			refs = append(refs, ref.ToSemanticKey)
		}
	}
	slices.Sort(refs)
	slices.Sort(wantRefs)
	if !slices.Equal(refs, wantRefs) {
		t.Errorf("binding references = %v, want %v", refs, wantRefs)
	}
	var suspensionOwners []string
	for _, site := range snapshot.SuspensionSites {
		suspensionOwners = append(suspensionOwners, site.FunctionSemanticKey)
	}
	slices.Sort(suspensionOwners)
	wantOwners := []string{anonymous[0], anonymous[1]}
	slices.Sort(wantOwners)
	if !slices.Equal(suspensionOwners, wantOwners) {
		t.Errorf("suspension owners = %v, want %v", suspensionOwners, wantOwners)
	}
	if fn := functions[anonymous[0]]; len(fn.Signature.ParameterTypes) == 1 {
		var parameter *TypeFact
		for i := range snapshot.Types {
			if snapshot.Types[i].ID == fn.Signature.ParameterTypes[0] {
				parameter = &snapshot.Types[i]
				break
			}
		}
		if parameter == nil || parameter.Name != "OwnershipOnly" {
			t.Errorf("wrapped binding parameter type = %+v, want OwnershipOnly", parameter)
		}
	}
}

// Locations start at the first token. Before this, they started at the
// leading trivia, so import columns were one too small and a call after a
// comment started on an earlier line.
func TestLocationsStartAtTheFirstToken(t *testing.T) {
	snapshot := buildTestSnapshot(t, map[string]string{
		"src/b.ts": "export function b(): number { return 1; }\n",
		"src/a.ts": `import { b } from "./b";
export function a(): number {
  // comment

  return b();
}
`,
	})
	if len(snapshot.ImportEdges) != 1 || len(snapshot.CallEdges) != 1 {
		t.Fatalf("expected one import and one call, got %+v and %+v", snapshot.ImportEdges, snapshot.CallEdges)
	}
	importRange := snapshot.ImportEdges[0].Range
	if importRange.StartLine != 1 || importRange.StartColumn != 1 {
		t.Fatalf("import starts at %d:%d, want 1:1", importRange.StartLine, importRange.StartColumn)
	}
	callRange := snapshot.CallEdges[0].Range
	if callRange.StartLine != 5 || callRange.StartColumn != 10 {
		t.Fatalf("call starts at %d:%d, want 5:10", callRange.StartLine, callRange.StartColumn)
	}
}

func TestDirectivesAndParseErrors(t *testing.T) {
	snapshot := buildTestSnapshot(t, map[string]string{
		"src/client.ts": "'use client';\n\"use strict\";\nexport const x = 'not a directive';\n",
		"src/broken.ts": "export function f( {\n",
	})
	directives := make([]string, 0)
	for _, directive := range snapshot.Directives {
		directives = append(directives, fmt.Sprintf("%s %s %d:%d", directive.FilePath, directive.Text, directive.Range.StartLine, directive.Range.StartColumn))
	}
	slices.Sort(directives)
	want := []string{"src/client.ts use client 1:1", "src/client.ts use strict 2:1"}
	if !slices.Equal(directives, want) {
		t.Fatalf("directives differ: got %v, want %v", directives, want)
	}
	if len(snapshot.ParseErrors) != 1 || snapshot.ParseErrors[0].FilePath != "src/broken.ts" || snapshot.ParseErrors[0].Message == "" {
		t.Fatalf("expected one parse error in src/broken.ts, got %+v", snapshot.ParseErrors)
	}
}

// A global reference is a use of a name that resolves to the global binding.
// A local binding with the same name is not one.
func TestGlobalRefs(t *testing.T) {
	snapshot := buildTestSnapshot(t, map[string]string{
		"src/a.ts": `export function a() {
	const c = crypto;
	const w = globalThis.fetch;
	return [c, w, { Date }];
}
export function b(crypto: number) {
	const Date = 1;
	return crypto + Date;
}
`,
	})
	names := make(map[string]string)
	for _, fn := range snapshot.Functions {
		names[fn.SemanticKey] = fn.Name
	}
	got := make([]string, 0)
	for _, ref := range snapshot.GlobalRefs {
		fn := names[ref.FunctionSemanticKey]
		got = append(got, fmt.Sprintf("%s %s:%d", ref.Name, fn, ref.Range.StartLine))
	}
	slices.Sort(got)
	want := []string{"Date a:4", "crypto a:2", "fetch a:3", "globalThis a:3"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// With verbatimModuleSyntax, import { type X } from "m" is emitted as
// import {} from "m", so the module loads at runtime. Without the option,
// tsc removes the import.
func TestRetainedTypeImports(t *testing.T) {
	for _, verbatim := range []bool{true, false} {
		config := strings.Replace(strictConfig, `"strict": true,`, fmt.Sprintf(`"strict": true, "verbatimModuleSyntax": %t,`, verbatim), 1)
		snapshot := buildTestSnapshot(t, map[string]string{
			"tsconfig.json": config,
			"src/m.ts":      "export type X = number;\nexport const y = 1;\n",
			"src/a.ts":      "import { type X } from \"./m\";\nimport type { X as Z } from \"./m\";\nimport { type X as W, y } from \"./m\";\nexport const v: X | Z | W = y;\n",
			"src/b.ts":      "export { type X } from \"./m\";\nexport type { X as Z } from \"./m\";\n",
		})
		retained := 0
		for _, edge := range snapshot.ImportEdges {
			if edge.Retained {
				retained++
				if edge.Range.StartLine != 1 {
					t.Fatalf("verbatim=%t: unexpected retained import %+v", verbatim, edge)
				}
			}
		}
		if want := map[bool]int{true: 2, false: 0}[verbatim]; retained != want {
			t.Fatalf("verbatim=%t: got %d retained imports, want %d", verbatim, retained, want)
		}
	}
}

// Suspension sites describe each syntax node and the context evaluating it.
func TestSuspensionSitesAndFunctionIdentity(t *testing.T) {
	const source = `interface OwnershipOnly { secret: string }
await top();
function zero(): void {}
async function noSite() {}
function promiseOnly() { return Promise.resolve(); }
async function main(arg = await defaultValue()) {
  const value = await acquire();
  await using first = await acquire(), second = acquire();
  for await (await using x of stream()) { await consume(x); }
  return [1].map(async (unused: OwnershipOnly) => { await work(); });
}
async function factory() {
  const object = { [await key()] (arg = await methodDefault()) { return 1; } };
  class WithCtor extends base(await heritage()) {
    [await fieldName()] = await field();
    @decorate(await decoratorArg()) method(@decorate(await parameterDecorator()) arg = await parameterDefault()) {}
    static field = await staticValue();
    static { await blockValue(); }
    constructor() {}
  }
  class NoCtor { field = await unsupported(); }
  class Ambiguous { field = await ambiguous(); constructor() {} constructor(x: number) {} }
  return object;
}
`
	root := t.TempDir()
	paths := writeWorkspace(t, root, map[string]string{
		"tsconfig.json":       `{"compilerOptions":{"target":"esnext","module":"preserve","noEmit":true},"files":["src/main.ts"]}`,
		"src/main.ts":         source,
		"src/excluded.ts":     `async function excluded() { await nope(); }`,
		"other/tsconfig.json": `{"compilerOptions":{"target":"esnext","module":"preserve","noEmit":true},"files":["main.ts"]}`,
		"other/main.ts":       `import "../src/main";`,
	})
	snapshot, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: paths, TsconfigFiles: true})
	if err != nil {
		t.Fatal(err)
	}

	callbackOffset := strings.Index(source, "async (unused:")
	callback := fmt.Sprintf("src/main.ts::arrow_function::<anonymous@%d>", callbackOffset)
	// Each snippet starts at the expected first token of the site.
	want := []struct{ text, kind, owner string }{
		{"await top()", "await", "module"},
		{"await defaultValue()", "await", "src/main.ts::function::main"},
		{"await acquire();", "await", "src/main.ts::function::main"},
		{"await using first", "await_using", "src/main.ts::function::main"},
		{"await acquire(),", "await", "src/main.ts::function::main"},
		{"for await (", "for_await", "src/main.ts::function::main"},
		{"await using x", "await_using", "src/main.ts::function::main"},
		{"await consume(x)", "await", "src/main.ts::function::main"},
		{"await work()", "await", callback},
		{"await key()", "await", "src/main.ts::function::factory"},
		{"await methodDefault()", "await", "src/main.ts::method::factory.object.[await key()]"},
		{"await heritage()", "await", "src/main.ts::function::factory"},
		{"await fieldName()", "await", "src/main.ts::function::factory"},
		{"await field()", "await", "src/main.ts::constructor::factory.WithCtor.constructor"},
		{"await decoratorArg()", "await", "src/main.ts::function::factory"},
		{"await parameterDecorator()", "await", "src/main.ts::function::factory"},
		{"await parameterDefault()", "await", "src/main.ts::method::factory.WithCtor.method"},
		{"await staticValue()", "await", "src/main.ts::function::factory"},
		{"await blockValue()", "await", "src/main.ts::function::factory"},
		{"await unsupported()", "await", "unsupported:instance_construction"},
		{"await ambiguous()", "await", "unsupported:unsupported_context"},
	}
	byKey := make(map[string]SuspensionSite)
	functionNames := make(map[string]string)
	for _, fn := range snapshot.Functions {
		functionNames[fn.SemanticKey] = "src/main.ts::" + fn.Kind + "::" + fn.Name
	}
	for _, site := range snapshot.SuspensionSites {
		byKey[fmt.Sprintf("%s:%d:%d", site.Kind, site.Range.StartLine, site.Range.StartColumn)] = site
	}
	if len(byKey) != len(want) || len(snapshot.SuspensionSites) != len(want) {
		t.Fatalf("unexpected suspension sites: %+v", snapshot.SuspensionSites)
	}
	for _, expected := range want {
		offset := strings.Index(source, expected.text)
		line := strings.Count(source[:offset], "\n") + 1
		column := offset - strings.LastIndex(source[:offset], "\n")
		key := fmt.Sprintf("%s:%d:%d", expected.kind, line, column)
		site, ok := byKey[key]
		if !ok {
			t.Errorf("missing %s at %q", key, expected.text)
			continue
		}
		classifications := 0
		if site.FunctionSemanticKey != "" {
			classifications++
		}
		if site.AtModule {
			classifications++
		}
		if site.UnsupportedReason != "" {
			classifications++
		}
		if classifications != 1 {
			t.Errorf("site %q has %d owner classifications: %+v", expected.text, classifications, site)
		}
		owner := functionNames[site.FunctionSemanticKey]
		if site.AtModule {
			owner = "module"
		}
		if site.UnsupportedReason != "" {
			owner = "unsupported:" + site.UnsupportedReason
		}
		if owner != expected.owner || site.Range.File != "src/main.ts" || site.Range.StartLine != line || site.Range.StartColumn != column || site.Range.EndLine < line || site.EntityID != site.SemanticKey {
			t.Errorf("site %q: got %+v, owner %q; want owner %q at %d:%d", expected.text, site, owner, expected.owner, line, column)
		}
	}
	for _, full := range []struct{ kind, text string }{
		{"await", "await top()"},
		{"await_using", "await using first = await acquire(), second = acquire()"},
		{"for_await", "for await (await using x of stream()) { await consume(x); }"},
	} {
		start := strings.Index(source, full.text)
		end := start + len(full.text)
		startLine := strings.Count(source[:start], "\n") + 1
		startColumn := start - strings.LastIndex(source[:start], "\n")
		site := byKey[fmt.Sprintf("%s:%d:%d", full.kind, startLine, startColumn)]
		line := strings.Count(source[:end], "\n") + 1
		column := end - strings.LastIndex(source[:end], "\n")
		if site.Range.EndLine != line || site.Range.EndColumn != column {
			t.Errorf("end of %q: got %+v, want %d:%d", full.text, site.Range, line, column)
		}
	}
	var anonymous, zero *Function
	for i := range snapshot.Functions {
		fn := &snapshot.Functions[i]
		if functionNames[fn.SemanticKey] == callback {
			anonymous = fn
		}
		if fn.Name == "zero" {
			zero = fn
		}
	}
	if anonymous == nil || !anonymous.SignatureOmitted || anonymous.Signature != nil {
		t.Fatalf("anonymous signature was not omitted: %+v", anonymous)
	}
	if zero == nil || zero.SignatureOmitted || zero.Signature == nil || !zero.Signature.Complete || len(zero.Signature.ParameterTypes) != 0 || zero.Signature.ReturnType == "" {
		t.Fatalf("zero-parameter signature was not collected: %+v", zero)
	}
	var void bool
	for _, typ := range snapshot.Types {
		if typ.ID == zero.Signature.ReturnType && typ.Kind == "void" {
			void = true
		}
		if typ.Name == "OwnershipOnly" {
			t.Fatalf("anonymous signature added a type root: %+v", typ)
		}
	}
	if !void {
		t.Fatalf("zero return type is not void: %+v", zero)
	}
}

// Callback evidence names its parameter, and each call edge binds the runtime
// argument slots of its target. A binding never claims more than the syntax
// at the call site proves.
func TestCallbackParameterBindings(t *testing.T) {
	const apply = "function apply(f?: (() => number) | null) { return f ? f() : 0; }\nfunction pure() { return 1; }\n"
	for _, item := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"known functions", map[string]string{"src/a.ts": apply + `const obj = { method() { return 2; } };
class K { method() { return 3; } }
export function a() { return apply(pure); }
export function b() { return apply(() => 1); }
export function c() { return apply(obj.method); }
export function d(k: K) { return apply(k.method); }
class Holder { value = apply(pure); }
`}, []string{
			"arg_fn src/a.ts:5 a #0 pure",
			"arg_fn src/a.ts:6 b #0 anon:6",
			"arg_fn src/a.ts:7 c #0 obj.method",
			"arg_fn src/a.ts:8 d #0 K.method",
			"arg_fn src/a.ts:9 instance_construction #0 pure",
			"owner anon:6 b",
			"param_call src/a.ts:1 apply apply#0",
			"unresolved src/a.ts:1 apply",
		}},
		{"absent values", map[string]string{"src/a.ts": apply + `export function a() { return apply(); }
export function b() { return apply(undefined); }
export function c() { return apply(null); }
export function d() { return apply(void 0); }
`}, []string{
			"arg_none src/a.ts:3 a #0",
			"arg_none src/a.ts:4 b #0",
			"arg_none src/a.ts:5 c #0",
			"arg_none src/a.ts:6 d #0",
			"param_call src/a.ts:1 apply apply#0",
			"unresolved src/a.ts:1 apply",
		}},
		{"unknown values", map[string]string{"src/a.ts": apply + `let letBound = () => 1;
function make() { return pure; }
function two(f: () => number, g: () => number) { return f() + g(); }
declare const fns: [() => number, () => number];
export function a(cond: boolean) {
  apply(Date.now);
  apply(letBound);
  apply(cond ? pure : make);
  apply(make());
  apply(...[pure]);
  two(...fns);
  two(...[pure], pure);
}
`}, []string{
			"param_call src/a.ts:1 apply apply#0",
			"param_call src/a.ts:5 two two#0",
			"param_call src/a.ts:5 two two#1",
			"unresolved src/a.ts:1 apply",
			"unresolved src/a.ts:5 two",
			"unresolved src/a.ts:5 two",
		}},
		{"forwarding", map[string]string{"src/a.ts": apply + `export function retry(fn: () => number) { return apply(fn); }
`}, []string{
			"arg_param src/a.ts:3 retry #0 retry#0",
			"param_call src/a.ts:1 apply apply#0",
			"unresolved src/a.ts:1 apply",
		}},
		{"ineligible parameters", map[string]string{"src/a.ts": `export function assigned(f: () => number) { f = () => 2; return f(); }
export function closure(f: () => number) { const reset = () => { f = () => 2; }; reset(); return f(); }
export function destructured(f: () => number, g: () => number) { [f] = [g]; return f(); }
export function update(f: any) { f++; return f(); }
export function loop(f: () => number, fs: (() => number)[]) { for (f of fs) {} return f(); }
export function defaulted(f = () => 1) { return f(); }
export function pattern({ f }: { f: () => number }) { return f(); }
export function rest(...f: any) { return f(); }
export function args(f: () => number) { void arguments; return f(); }
export function evaluated(f: () => number) { eval(""); return f(); }
`}, []string{
			"owner anon:1 assigned",
			"owner anon:2 closure.reset",
			"owner anon:6 defaulted",
			"owner closure.reset closure",
			"param_assigned assigned#0",
			"param_assigned closure#0",
			"param_assigned destructured#0",
			"param_assigned evaluated#0",
			"param_assigned loop#0",
			"param_assigned update#0",
			"unresolved src/a.ts:1 assigned",
			"unresolved src/a.ts:10 evaluated",
			"unresolved src/a.ts:2 closure",
			"unresolved src/a.ts:3 destructured",
			"unresolved src/a.ts:4 update",
			"unresolved src/a.ts:5 loop",
			"unresolved src/a.ts:6 defaulted",
			"unresolved src/a.ts:7 pattern",
			"unresolved src/a.ts:8 rest",
			"unresolved src/a.ts:9 args",
		}},
		{"hoisted redeclaration", map[string]string{"src/a.ts": apply + `export function hoisted(f: () => number) { apply(f); return f(); function f() { return 2; } }
`}, []string{
			"owner hoisted.f hoisted",
			"param_assigned hoisted#0",
			"param_call src/a.ts:1 apply apply#0",
			"unresolved src/a.ts:1 apply",
			"unresolved src/a.ts:3 hoisted",
		}},
		{"duplicate parameters", map[string]string{
			"tsconfig.json": `{"compilerOptions":{"target":"es2022","module":"preserve","moduleResolution":"bundler","strict":true,"allowJs":true,"noEmit":true},"include":["src/**/*"]}`,
			"src/sloppy.js": `function dup(f, f) { f(); }
`}, []string{"param_assigned dup#0", "param_assigned dup#1", "unresolved src/sloppy.js:1 dup"}},
		{"uninitialized var redeclaration", map[string]string{"src/a.ts": `export function f(p: () => number) { var p; return p(); }
`}, []string{"param_call src/a.ts:1 f f#0", "unresolved src/a.ts:1 f"}},
		{"this parameter", map[string]string{"src/a.ts": `interface X { n: number }
export function g(this: X, f: () => void) { f(); }
`}, []string{"param_call src/a.ts:2 g g#0", "unresolved src/a.ts:2 g"}},
		{"nested closure", map[string]string{"src/a.ts": `export function F(f: (x: number) => number, xs: number[]) { return xs.map(x => f(x)); }
`}, []string{"owner anon:1 F", "param_call src/a.ts:1 anon:1 F#0", "unresolved src/a.ts:1 anon:1"}},
		{"escapes", map[string]string{"src/a.ts": `export function E(f: () => void, xs: number[], p: Promise<number>) {
  xs.forEach(f);
  p.then(f);
  setTimeout(f);
}
`}, []string{"param_escape src/a.ts:2 E E#0", "param_escape src/a.ts:3 E E#0", "param_escape src/a.ts:4 E E#0"}},
		{"not parameter calls", map[string]string{"src/a.ts": `export function N(f: any, opts: { cb(): void }) {
  new f();
  f` + "`x`" + `;
  f.call(null);
  opts.cb();
}
`}, []string{"unresolved src/a.ts:2 N", "unresolved src/a.ts:3 N", "unresolved src/a.ts:4 N", "unresolved src/a.ts:5 N"}},
		{"tagged template", map[string]string{"src/a.ts": `function tag(strings: TemplateStringsArray, f?: () => void) { return strings[0]; }
export function T() { return tag` + "`x`" + `; }
`}, nil},
		{"execution contexts", map[string]string{"src/a.ts": `export function C(f: () => string) {
  return class { [(() => f())()]() { return 1; } };
}
export function make(f: () => void, other: { run(): void }) {
  return { run() { f(); }, go() { other.run(); } };
}
`}, []string{
			"owner C.[(() => f())()] C",
			"owner anon:2 C",
			"owner make.go make",
			"owner make.run make",
			"param_call src/a.ts:2 anon:2 C#0",
			"unresolved src/a.ts:2 anon:2",
			"unresolved src/a.ts:5 make.go",
			"unresolved src/a.ts:5 make.run",
		}},
		{"conservative cases", map[string]string{
			"tsconfig.json": `{"compilerOptions":{"target":"es2022","module":"preserve","moduleResolution":"bundler","strict":true,"allowJs":true,"noEmit":true},"include":["src/**/*"]}`,
			"src/a.ts": apply + `export function shorthand(f: () => number, o: { f: () => number }) { ({ f } = o); return f(); }
export function restWrite(f: any, o: object) { ({ ...f } = o); return f(); }
export function wrapped(f: () => number) { (eval as any)(""); return f(); }
export function shadowed() { let undefined = Date.now; return apply(undefined); }
function variadic(...fs: (() => number)[]) { return fs.length; }
export function omitted() { return variadic(); }
`,
			"src/sloppy.js": `function withScope(f, o) { with (o) { f(); } }
withScope(() => 1, {});
`}, []string{
			"arg_fn src/sloppy.js:2 module:src/sloppy.js #0 anon:2",
			"param_assigned restWrite#0",
			"param_assigned shorthand#0",
			"param_assigned withScope#0",
			"param_assigned withScope#1",
			"param_assigned wrapped#0",
			"param_call src/a.ts:1 apply apply#0",
			"unresolved src/a.ts:1 apply",
			"unresolved src/a.ts:3 shorthand",
			"unresolved src/a.ts:4 restWrite",
			"unresolved src/a.ts:5 wrapped",
			"unresolved src/sloppy.js:1 withScope",
		}},
	} {
		t.Run(item.name, func(t *testing.T) {
			snapshot := buildTestSnapshot(t, item.files)
			got := describeCallbackBindings(t, snapshot)
			if !slices.Equal(got, item.want) {
				t.Errorf("callback rows differ:\ngot:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(item.want, "\n"))
			}
		})
	}
}

// describeCallbackBindings renders the callback rows by line and function
// name, and checks that each function binding has the matching fn_ref with
// the attribution of its call.
func describeCallbackBindings(t *testing.T, snapshot *Snapshot) []string {
	t.Helper()
	names := make(map[string]string)
	for _, fn := range snapshot.Functions {
		names[fn.SemanticKey] = fn.Name
		if strings.HasPrefix(fn.Name, "<anonymous@") {
			names[fn.SemanticKey] = fmt.Sprintf("anon:%d", fn.Range.StartLine)
		}
	}
	sites := make(map[string]SourceSite)
	for _, site := range snapshot.Sites {
		sites[site.ID] = site
	}
	at := func(id string) string {
		site := sites[id]
		owner := names[site.Owner]
		if site.UnsupportedReason != "" {
			owner = site.UnsupportedReason
		} else if owner == "" {
			owner = site.Owner
		}
		return fmt.Sprintf("%s:%d %s", site.File, site.Range.StartLine, owner)
	}
	var rows []string
	for _, item := range snapshot.CallsUnresolved {
		rows = append(rows, fmt.Sprintf("unresolved %s", at(item.SemanticKey)))
	}
	for _, fn := range snapshot.Functions {
		if owner, ok := names[fn.Owner]; ok {
			rows = append(rows, fmt.Sprintf("owner %s %s", names[fn.SemanticKey], owner))
		}
	}
	for _, item := range snapshot.ParameterAssignments {
		rows = append(rows, fmt.Sprintf("param_assigned %s#%d", names[item.Function], item.Position))
	}
	for _, item := range snapshot.ParameterCalls {
		rows = append(rows, fmt.Sprintf("param_call %s %s#%d", at(item.Site), names[item.Function], item.Index))
	}
	for _, item := range snapshot.ParameterEscapes {
		rows = append(rows, fmt.Sprintf("param_escape %s %s#%d", at(item.Site), names[item.Function], item.Index))
	}
	for _, item := range snapshot.ArgumentNone {
		rows = append(rows, fmt.Sprintf("arg_none %s #%d", at(item.Site), item.Index))
	}
	for _, item := range snapshot.ArgumentParameters {
		rows = append(rows, fmt.Sprintf("arg_param %s #%d %s#%d", at(item.Site), item.Index, names[item.Function], item.ParamIndex))
	}
	for _, item := range snapshot.ArgumentFunctions {
		call, ref := sites[item.Site], sites[item.Ref]
		index := slices.IndexFunc(snapshot.FnRefs, func(fnRef FnRef) bool {
			return fnRef.SemanticKey == item.Ref
		})
		if index < 0 || call.Owner != ref.Owner || call.UnsupportedReason != ref.UnsupportedReason {
			t.Errorf("function binding without a matching reference: %+v", item)
			continue
		}
		rows = append(rows, fmt.Sprintf("arg_fn %s #%d %s", at(item.Site), item.Index, names[snapshot.FnRefs[index].ToSemanticKey]))
	}
	slices.Sort(rows)
	return rows
}

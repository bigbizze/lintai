package lintaiapi

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const argumentConfig = `{
  "compilerOptions": { "target": "es2022", "module": "preserve", "moduleResolution": "bundler", "strict": true, "noEmit": true, "allowJs": true },
  "include": ["src/**/*.ts", "src/**/*.js"]
}
`

var argumentAssignments = []struct {
	statement string
	assigned  bool
}{
	{"a = 1;", true},
	{"a += 1;", true},
	{"a++;", true},
	{"--a;", true},
	{"[a] = xs;", true},
	{"({ a } = o);", true},
	{"({ k: a } = o);", true},
	{"for (a of xs) {}", true},
	{"(a as T) = 'x';", true},
	{"xs.forEach(() => { a = 1; });", true},
	{"var a = 1;", true},
	{"var [a] = xs;", true},
	{"var { a } = o;", true},
	{"for (var a of xs) {}", true},
	{"function a() {}", true},
	{"eval(''); use(a);", true},
	{"xs.forEach(() => { eval(''); }); use(a);", true},
	{"void arguments; use(a);", false},
	{"g(a);", false},
	{"a.k = 1;", false},
	{"var a;", false},
	{"{ let a = 1; a = 2; }", false},
	{"{ function a() {} }", false},
}

func argumentFixture() map[string]string {
	var assignments strings.Builder
	assignments.WriteString("declare const xs: any[];\ndeclare const o: { a: any; k: any };\ntype T = any;\n")
	for index, item := range argumentAssignments {
		fmt.Fprintf(&assignments, "export function w%d(a: any) { %s }\n", index, item.statement)
	}
	assignments.WriteString("export function dup(a: any, a: any) { accept(a); }\n")
	return map[string]string{
		"tsconfig.json": argumentConfig,
		"src/globals.d.ts": `declare function f(...args: unknown[]): void;
declare function g(...args: unknown[]): void;
declare function accept(value: unknown): void;
declare function use(value: unknown): void;
declare function work(...args: unknown[]): void;
declare function require(id: string): any;
declare var process: { env: Record<string, string> };
`,
		"src/positions.ts": `declare class C { constructor(...args: unknown[]); }
declare const a: { b(x: unknown): void } | undefined;
declare const fo: ((x: unknown) => void) | undefined;
declare const xs: unknown[];
declare function tag(strings: TemplateStringsArray, ...values: unknown[]): void;
class Base { constructor(x: unknown) {} }
export class Derived extends Base { constructor() { super(0); } }
export const imported = 1;
export function positions(p: number, q: number, r: number) {
  f(p, q, r);
  new C(p);
  f();
  new C;
  a?.b(p);
  fo?.(p);
  f(p, ...xs, q);
  f(...xs);
  tag` + "`a${p}`" + `;
}
`,
		"src/identity.ts": `function helper() { return 1; }
function inner() { return 1; }
export function identity(p: unknown) {
  accept(helper);
  accept(inner());
  accept((p as string));
  use(import("./positions"));
  use(require("./positions"));
}
`,
		"src/owners.ts": `function decorate(value: unknown) { return (target: unknown, key: string | undefined, index: number) => {}; }
export class NoConstructor { field = accept(1); }
export class Decorated { method(@decorate(2) value: unknown) {} }
export function ownerOuter() { accept(3); }
`,
		"src/bindings.ts": `type T = string;
export function thisParam(this: unknown, a: T, b: T) { g(b); }
export function wrappers(a: T) { g((a)); g(a as T); g(<T>a); g(a!); g(a satisfies T); }
export function rest(a: T, ...more: T[]) { g(more); }
export class Holder { constructor(private actor: T) { g(actor); } }
export function outer(a: T) { [1].map(x => g(a, x)); }
export function shadow(a: T) { return (a: T) => g(a); }
interface Approved { approved: true }
export function signature(a: string, b: Approved) { g(b, a); }
`,
		"src/cast.js": `/** @param {string} a */
export function jsCast(a) { g(/** @type {string} */ (a)); }
`,
		"src/unsupported.ts": `import { imported } from "./positions";
declare const xs: string[];
declare function load(): unknown;
export function aliasCases(a: string) {
  const m = a; g(m);
  for (const x of xs) g(x);
  try { load(); } catch (e) { g(e); }
}
let current: unknown;
g(current);
if (xs.length) { let blockLet = 1; g(blockLet); }
namespace N { let nsLet = 1; g(nsLet); }
export function destructured({ m1 }: { m1: string }, [m2]: string[]) { g(m1); g(m2); }
export function unresolved() { g(missing); }
const LIMIT = 1;
g(LIMIT);
g(imported);
g(Math);
g(process);
declare var flag: boolean;
g(flag);
g(undefined);
const obj = { b: 1 }; const other = 1;
g(obj.b);
g(obj ?? other);
function helperDecl() {}
g(helperDecl);
`,
		"src/assignments.ts": assignments.String(),
		"src/with-scope.js": `export function withScope(a, o) { with (o) { accept(a); } }
`,
		"src/function-owners.ts": `declare const items: number[];
export function o1() { function inner1() {} }
export function o2() { items.map(x => work(x)); }
export function o3() { (() => work(3))(); }
export function o4() { class C4 { m4() {} } }
export function o5() { return { m5() {} }; }
export function o6(cb = () => work(6)) {}
export class C7 { m7() { return () => work(7); } }
export class C8 { constructor() {} h8 = () => work(8); }
export class C9 { h9 = () => work(9); }
export function top10() {}
`,
	}
}

// argumentView reads snapshot rows by their source text.
type argumentView struct {
	snapshot *Snapshot
	files    map[string]string
	sites    map[string]SourceSite
}

func newArgumentView(snapshot *Snapshot, files map[string]string) argumentView {
	view := argumentView{snapshot: snapshot, files: files, sites: make(map[string]SourceSite)}
	for _, site := range snapshot.Sites {
		view.sites[site.ID] = site
	}
	return view
}

func (v argumentView) text(location SourceLocation) string {
	source := v.files[location.File]
	offset := func(line, column int) int {
		start := 0
		for range line - 1 {
			start += strings.IndexByte(source[start:], '\n') + 1
		}
		return start + column - 1
	}
	return source[offset(location.StartLine, location.StartColumn):offset(location.EndLine, location.EndColumn)]
}

func (v argumentView) siteText(id string) string {
	site, ok := v.sites[id]
	if !ok {
		return "<missing site " + id + ">"
	}
	return site.Range.File + ":" + v.text(site.Range)
}

// function returns the key of the function whose source starts with prefix.
func (v argumentView) function(t *testing.T, file, prefix string) string {
	t.Helper()
	var found []string
	for _, fn := range v.snapshot.Functions {
		if fn.Range.File == file && strings.HasPrefix(strings.TrimPrefix(v.text(fn.Range), "export "), prefix) {
			found = append(found, fn.SemanticKey)
		}
	}
	if len(found) != 1 {
		t.Fatalf("functions in %s starting with %q: %v", file, prefix, found)
	}
	return found[0]
}

// arguments maps "file:call text" to the argument texts by position.
func (v argumentView) arguments() map[string][]string {
	result := make(map[string][]string)
	for _, item := range v.snapshot.CallArguments {
		call := v.siteText(item.Call)
		for len(result[call]) <= item.Position {
			result[call] = append(result[call], "")
		}
		result[call][item.Position] = v.text(v.sites[item.Site].Range)
	}
	return result
}

func (v argumentView) incomplete() map[string]string {
	result := make(map[string]string)
	for _, item := range v.snapshot.CallArgumentsIncomplete {
		result[v.siteText(item.Call)] = item.Reason
	}
	return result
}

// argumentSite returns the argument site at position of the call with text.
func (v argumentView) argumentSite(t *testing.T, call string, position int) string {
	t.Helper()
	var found []string
	for _, item := range v.snapshot.CallArguments {
		if v.siteText(item.Call) == call && item.Position == position {
			found = append(found, item.Site)
		}
	}
	if len(found) != 1 {
		t.Fatalf("argument %d of %q: %v", position, call, found)
	}
	return found[0]
}

func TestArgumentBindingFacts(t *testing.T) {
	files := argumentFixture()
	root := t.TempDir()
	paths := writeWorkspace(t, root, files)
	build := func(relations []string) *Snapshot {
		t.Helper()
		snapshot, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: paths, RequestedRelations: relations})
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	snapshot := build(nil)
	view := newArgumentView(snapshot, files)
	arguments, incomplete := view.arguments(), view.incomplete()
	references := make(map[string]string)
	for _, item := range snapshot.ParameterReferences {
		references[item.Site] = fmt.Sprintf("%s/%d", item.Function, item.Position)
	}
	unsupported := make(map[string]string)
	for _, item := range snapshot.ParameterReferencesUnsupported {
		unsupported[item.Site] = item.Reason
	}

	t.Run("positions", func(t *testing.T) {
		want := map[string][]string{
			"src/positions.ts:f(p, q, r)": {"p", "q", "r"},
			"src/positions.ts:new C(p)":   {"p"},
			"src/positions.ts:a?.b(p)":    {"p"},
			"src/positions.ts:fo?.(p)":    {"p"},
			"src/positions.ts:super(0)":   {"0"},
		}
		for call, values := range want {
			if !slices.Equal(arguments[call], values) || incomplete[call] != "" {
				t.Errorf("%s: arguments %q, incomplete %q", call, arguments[call], incomplete[call])
			}
		}
		for _, call := range []string{"src/positions.ts:f()", "src/positions.ts:new C"} {
			if _, ok := arguments[call]; ok || incomplete[call] != "" {
				t.Errorf("%s: arguments %q, incomplete %q", call, arguments[call], incomplete[call])
			}
		}
	})

	t.Run("spread and tagged templates", func(t *testing.T) {
		for call, want := range map[string][]string{
			"src/positions.ts:f(p, ...xs, q)": {"p"},
			"src/positions.ts:f(...xs)":       nil,
			"src/positions.ts:tag`a${p}`":     nil,
		} {
			reason := "spread"
			if strings.Contains(call, "tag") {
				reason = "unsupported"
			}
			if !slices.Equal(arguments[call], want) || incomplete[call] != reason {
				t.Errorf("%s: arguments %q, incomplete %q", call, arguments[call], incomplete[call])
			}
		}
	})

	t.Run("site identity", func(t *testing.T) {
		helper := view.argumentSite(t, "src/identity.ts:accept(helper)", 0)
		if !slices.ContainsFunc(snapshot.FnRefs, func(ref FnRef) bool { return ref.SemanticKey == helper }) ||
			!slices.ContainsFunc(snapshot.FunctionEscapes, func(item FunctionEscape) bool { return item.Site == helper }) {
			t.Errorf("accept(helper) argument %s is not the fn_ref and fn_value_escape site", helper)
		}
		nested := view.argumentSite(t, "src/identity.ts:accept(inner())", 0)
		if !slices.ContainsFunc(snapshot.CallEdges, func(edge CallEdge) bool { return edge.SemanticKey == nested }) {
			t.Errorf("accept(inner()) argument %s is not the call site of inner", nested)
		}
		if got := view.siteText(view.argumentSite(t, "src/identity.ts:accept((p as string))", 0)); got != "src/identity.ts:(p as string)" {
			t.Errorf("parenthesized argument range = %q", got)
		}
		selected := build([]string{"call_arg"})
		for _, call := range []string{`src/identity.ts:use(import("./positions"))`, `src/identity.ts:use(require("./positions"))`} {
			site := view.argumentSite(t, call, 0)
			if !slices.ContainsFunc(snapshot.ImportEdges, func(edge ImportEdge) bool { return edge.SemanticKey == site }) {
				t.Errorf("%s: argument %s is not the import site", call, site)
			}
			full := snapshot.Tracking[site]
			subject, _ := full.Data["subject"].([]any)
			if len(subject) == 0 || subject[0] != "module_reference" || !reflect.DeepEqual(selected.Tracking[site], full) {
				t.Errorf("%s: tracking selected=%+v full=%+v", call, selected.Tracking[site], full)
			}
		}
	})

	t.Run("argument owners", func(t *testing.T) {
		for _, item := range snapshot.CallArguments {
			call, argument := view.sites[item.Call], view.sites[item.Site]
			if call.Owner != argument.Owner || call.UnsupportedReason != argument.UnsupportedReason {
				t.Errorf("%s argument %d owner %q/%q, call owner %q/%q", view.siteText(item.Call), item.Position, argument.Owner, argument.UnsupportedReason, call.Owner, call.UnsupportedReason)
			}
		}
		field := view.sites[view.argumentSite(t, "src/owners.ts:accept(1)", 0)]
		decorator := view.sites[view.argumentSite(t, "src/owners.ts:decorate(2)", 0)]
		plain := view.sites[view.argumentSite(t, "src/owners.ts:accept(3)", 0)]
		if field.UnsupportedReason != "instance_construction" || decorator.Owner != "module:src/owners.ts" ||
			plain.Owner != view.function(t, "src/owners.ts", "function ownerOuter") {
			t.Errorf("owners: field %+v, decorator %+v, plain %+v", field, decorator, plain)
		}
	})

	t.Run("bindings", func(t *testing.T) {
		thisParam := view.function(t, "src/bindings.ts", "function thisParam")
		wrappers := view.function(t, "src/bindings.ts", "function wrappers")
		outer := view.function(t, "src/bindings.ts", "function outer")
		shadow := view.function(t, "src/bindings.ts", "(a: T) => g(a)")
		want := map[string]string{
			view.argumentSite(t, "src/bindings.ts:g(b)", 0):                     thisParam + "/1",
			view.argumentSite(t, "src/bindings.ts:g((a))", 0):                   wrappers + "/0",
			view.argumentSite(t, "src/bindings.ts:g(a as T)", 0):                wrappers + "/0",
			view.argumentSite(t, "src/bindings.ts:g(<T>a)", 0):                  wrappers + "/0",
			view.argumentSite(t, "src/bindings.ts:g(a!)", 0):                    wrappers + "/0",
			view.argumentSite(t, "src/bindings.ts:g(a satisfies T)", 0):         wrappers + "/0",
			view.argumentSite(t, "src/bindings.ts:g(more)", 0):                  view.function(t, "src/bindings.ts", "function rest") + "/1",
			view.argumentSite(t, "src/bindings.ts:g(actor)", 0):                 view.function(t, "src/bindings.ts", "constructor(private actor") + "/0",
			view.argumentSite(t, "src/bindings.ts:g(a, x)", 0):                  outer + "/0",
			view.argumentSite(t, "src/bindings.ts:g(a, x)", 1):                  view.function(t, "src/bindings.ts", "x => g(a, x)") + "/0",
			view.argumentSite(t, "src/bindings.ts:g(a)", 0):                     shadow + "/0",
			view.argumentSite(t, "src/cast.js:g(/** @type {string} */ (a))", 0): view.function(t, "src/cast.js", "function jsCast") + "/0",
		}
		for argument, binding := range want {
			if references[argument] != binding || unsupported[argument] != "" {
				t.Errorf("%s: param_ref %q, unsupported %q, want %q", view.siteText(argument), references[argument], unsupported[argument], binding)
			}
		}
	})

	t.Run("unsupported and absent", func(t *testing.T) {
		want := map[string]string{
			"g(m)": "alias", "g(x)": "alias", "g(e)": "alias", "g(current)": "alias", "g(blockLet)": "alias", "g(nsLet)": "alias",
			"g(m1)": "destructured", "g(m2)": "destructured", "g(missing)": "unresolved",
			"g(LIMIT)": "", "g(imported)": "", "g(Math)": "", "g(process)": "", "g(flag)": "", "g(undefined)": "",
			"g(obj.b)": "", "g(obj ?? other)": "", "g(helperDecl)": "",
		}
		for call, reason := range want {
			argument := view.argumentSite(t, "src/unsupported.ts:"+call, 0)
			if unsupported[argument] != reason || references[argument] != "" {
				t.Errorf("%s: unsupported %q, param_ref %q, want %q", call, unsupported[argument], references[argument], reason)
			}
		}
		for argument, reason := range unsupported {
			if reason == "unsupported" {
				t.Errorf("%s: unexpected /unsupported binding", view.siteText(argument))
			}
		}
	})

	t.Run("assignments", func(t *testing.T) {
		assigned := make(map[string]bool)
		for _, item := range snapshot.ParameterAssignments {
			assigned[fmt.Sprintf("%s/%d", item.Function, item.Position)] = true
		}
		for index, item := range argumentAssignments {
			fn := view.function(t, "src/assignments.ts", fmt.Sprintf("function w%d(", index))
			if assigned[fn+"/0"] != item.assigned {
				t.Errorf("%q: param_assigned = %t, want %t", item.statement, assigned[fn+"/0"], item.assigned)
			}
		}
		dup := view.function(t, "src/assignments.ts", "function dup(")
		if got := references[view.argumentSite(t, "src/assignments.ts:accept(a)", 0)]; got != dup+"/0" || !assigned[dup+"/0"] || !assigned[dup+"/1"] {
			t.Errorf("dup: param_ref = %q, param_assigned = (%t, %t)", got, assigned[dup+"/0"], assigned[dup+"/1"])
		}
		withScope := view.function(t, "src/with-scope.js", "function withScope(")
		if !assigned[withScope+"/0"] || !assigned[withScope+"/1"] {
			t.Errorf("withScope: param_assigned = (%t, %t), want (true, true)", assigned[withScope+"/0"], assigned[withScope+"/1"])
		}
	})

	t.Run("function owners", func(t *testing.T) {
		owners := make(map[string]Function)
		for _, item := range snapshot.Functions {
			if _, ok := owners[item.SemanticKey]; ok || (item.Owner == "") == (item.UnsupportedReason == "") || item.Owner == item.SemanticKey {
				t.Errorf("invalid owner observation %+v", item)
			}
			owners[item.SemanticKey] = item
		}
		const file = "src/function-owners.ts"
		module := "module:" + file
		fn := func(prefix string) string { return view.function(t, file, prefix) }
		for _, item := range []struct{ inner, owner, reason string }{
			{fn("function inner1"), fn("function o1"), ""},
			{fn("x => work(x)"), fn("function o2"), ""},
			{fn("() => work(3)"), fn("function o3"), ""},
			{fn("m4() {}"), fn("function o4"), ""},
			{fn("m5() {}"), fn("function o5"), ""},
			{fn("() => work(6)"), fn("function o6"), ""},
			{fn("m7()"), module, ""},
			{fn("() => work(7)"), fn("m7()"), ""},
			{fn("() => work(8)"), fn("constructor() {}"), ""},
			{fn("() => work(9)"), "", "instance_construction"},
			{fn("function top10"), module, ""},
		} {
			if got := owners[item.inner]; got.Owner != item.owner || got.UnsupportedReason != item.reason {
				t.Errorf("owner of %s = %+v, want %q/%q", item.inner, got, item.owner, item.reason)
			}
		}
	})

	t.Run("owner equality", func(t *testing.T) {
		owners := make(map[string]Function)
		for _, fn := range snapshot.Functions {
			owners[fn.SemanticKey] = fn
		}
		compared := 0
		for _, ref := range snapshot.FnRefs {
			site := view.sites[ref.SemanticKey]
			owner, ok := owners[ref.ToSemanticKey]
			if !ok || site.Range != owner.Range {
				continue
			}
			compared++
			if owner.Owner != site.Owner || owner.UnsupportedReason != site.UnsupportedReason {
				t.Errorf("%s: fn_owner %+v, creation site %+v", view.siteText(ref.SemanticKey), owner, site)
			}
		}
		if compared == 0 {
			t.Fatal("no inline function creation sites")
		}
	})

	t.Run("signature join", func(t *testing.T) {
		key := view.function(t, "src/bindings.ts", "function signature")
		reference := references[view.argumentSite(t, "src/bindings.ts:g(b, a)", 0)]
		var signature *FunctionSignatureObservation
		for _, fn := range snapshot.Functions {
			if fn.SemanticKey == key {
				signature = fn.Signature
			}
		}
		var approved string
		for _, item := range snapshot.Types {
			if item.Name == "Approved" {
				approved = item.ID
			}
		}
		if approved == "" || signature == nil || !strings.HasPrefix(reference, key+"/") {
			t.Fatalf("signature %+v, Approved %q, reference %q", signature, approved, reference)
		}
		var position int
		fmt.Sscanf(strings.TrimPrefix(reference, key+"/"), "%d", &position)
		if position >= len(signature.ParameterTypes) || signature.ParameterTypes[position] != approved {
			t.Errorf("param_ref position %d does not select Approved in %v", position, signature.ParameterTypes)
		}
	})
}

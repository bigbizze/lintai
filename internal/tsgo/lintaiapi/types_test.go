package lintaiapi

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type typeIndex struct {
	t     *testing.T
	snap  *Snapshot
	types map[string]TypeFact
}

func newTypeIndex(t *testing.T, snap *Snapshot) typeIndex {
	types := make(map[string]TypeFact, len(snap.Types))
	for _, item := range snap.Types {
		if _, ok := types[item.ID]; ok {
			t.Fatalf("duplicate type entity %s", item.ID)
		}
		types[item.ID] = item
	}
	return typeIndex{t: t, snap: snap, types: types}
}

func (x typeIndex) get(id string) TypeFact {
	x.t.Helper()
	item, ok := x.types[id]
	if !ok {
		x.t.Fatalf("no type entity %q", id)
	}
	return item
}

func (x typeIndex) fn(name string) Function {
	x.t.Helper()
	for _, item := range x.snap.Functions {
		if item.Name == name {
			return item
		}
	}
	x.t.Fatalf("no function %s", name)
	return Function{}
}

func (x typeIndex) returns(name string) TypeFact {
	x.t.Helper()
	return x.get(x.fn(name).Signature.ReturnType)
}

func (x typeIndex) param(name string, index int) TypeFact {
	x.t.Helper()
	return x.get(x.fn(name).Signature.ParameterTypes[index])
}

func hasStructure(item TypeFact) bool {
	return len(item.Args) > 0 || len(item.Members) > 0 || len(item.Props) > 0 || len(item.SigParams) > 0 || item.SigReturns != "" || item.Literal != nil
}

func TestFunctionSignatureExcludesExplicitReceiver(t *testing.T) {
	snapshot := buildTestSnapshot(t, map[string]string{
		"src/receiver.ts": `export function f(this: { tag: string }, required: string) { return required; }
export function marked(this: { tag: string }, required: string, optional?: number, ...rest: boolean[]) { return required; }
export function unmarked(required: string, optional?: number, ...rest: boolean[]) { return required; }
export function takes(callback: (this: { tag: string }, required: string) => void) { return callback; }
`,
	})
	x := newTypeIndex(t, snapshot)
	for _, tc := range []struct {
		name  string
		marks []string
	}{
		{name: "f", marks: []string{""}},
		{name: "marked", marks: []string{"", MarkOptional, MarkRest}},
	} {
		fn := x.fn(tc.name)
		if fn.Signature == nil {
			t.Fatalf("%s: missing signature", tc.name)
		}
		sig := fn.Signature
		if !sig.Complete || len(sig.ParameterTypes) != len(tc.marks) || !slices.Equal(sig.ParameterMarks, tc.marks) {
			t.Fatalf("%s: signature = %+v; want %d callable arguments with marks %q", tc.name, sig, len(tc.marks), tc.marks)
		}
		if got := x.get(sig.ParameterTypes[0]).Kind; got != TypeKindString {
			t.Errorf("%s: required argument kind = %s, want %s", tc.name, got, TypeKindString)
		}
	}
	withReceiver := x.fn("marked").Signature
	withoutReceiver := x.fn("unmarked").Signature
	if !slices.Equal(withReceiver.ParameterTypes, withoutReceiver.ParameterTypes) || !slices.Equal(withReceiver.ParameterMarks, withoutReceiver.ParameterMarks) {
		t.Fatalf("receiver changed callable parameters: with=%+v without=%+v", withReceiver, withoutReceiver)
	}
	callback := x.param("takes", 0)
	if len(callback.SigParams) != 1 || len(callback.SigMarks) != 0 || x.get(callback.SigParams[0]).Kind != TypeKindString {
		t.Fatalf("structural callable signature includes the receiver: %+v", callback)
	}
}

// V11: repeated roots share structural observations within one checker, and
// their display and structure do not depend on the order in which roots occur.
func TestSharedTypeRootsVisitEachCheckerObservationOnce(t *testing.T) {
	const declaration = `type Shared = { value: string; child: { count: number } };` + "\n"
	const first = `function first(x: Shared): Shared { return x; }` + "\n"
	const second = `function other(x: Shared): Shared { return x; }` + "\n"
	one := buildTestSnapshot(t, map[string]string{"src/main.ts": declaration + first})
	two := buildTestSnapshot(t, map[string]string{"src/main.ts": declaration + first + second})
	reversed := buildTestSnapshot(t, map[string]string{"src/main.ts": declaration + second + first})
	if one.typeStructureVisits == 0 || two.typeStructureVisits != one.typeStructureVisits || reversed.typeStructureVisits != one.typeStructureVisits {
		t.Fatalf("structural observations: one=%d two=%d reversed=%d", one.typeStructureVisits, two.typeStructureVisits, reversed.typeStructureVisits)
	}
	if !reflect.DeepEqual(one.Types, two.Types) || !reflect.DeepEqual(two.Types, reversed.Types) {
		t.Fatalf("shared type facts differ by root order: one=%+v two=%+v reversed=%+v", one.Types, two.Types, reversed.Types)
	}
	firstRange := SourceLocation{File: "src/main.ts", StartLine: 1, StartColumn: 1, EndLine: 1, EndColumn: 3}
	secondRange := SourceLocation{File: "src/main.ts", StartLine: 1, StartColumn: 1, EndLine: 1, EndColumn: 5}
	a := TypeFact{ID: "type", Kind: TypeKindString, Display: "string", Location: &firstRange}
	b := TypeFact{ID: "type", Kind: TypeKindString, Display: "string", Location: &secondRange}
	if left, right := mergeTypeFact(a, b), mergeTypeFact(b, a); !reflect.DeepEqual(left, right) || *left.Location != firstRange {
		t.Fatalf("type location depends on observation order: %+v / %+v", left.Location, right.Location)
	}
	t.Logf("structural observations: %d for one or two roots", one.typeStructureVisits)
}

// V04, V09, V10, V11: metadata and source-only demand must not expand the
// structural type graph, while declaration metadata agrees with full demand.
func TestMetadataDemandDoesNotExpandTypes(t *testing.T) {
	root := t.TempDir()
	writeWorkspace(t, root, map[string]string{"src/main.ts": `
export { external } from "../dist/generated";
export type Result = { value: string; nested: { count: number } };
export function calculate(value: Result): Result { return value; }
calculate({ value: "ok", nested: { count: 1 } });
`,
		"dist/generated.d.ts":     "export declare function external(): void;\n//# sourceMappingURL=generated.d.ts.map\n",
		"dist/generated.d.ts.map": `{"version":3,"file":"generated.d.ts","sources":["../source.ts"],"names":[],"mappings":"AAAA"}`,
		"source.ts":               "export function external(): void {}\n",
	})
	files := []string{filepath.Join(root, "src/main.ts")}
	build := func(relations []string) *Snapshot {
		t.Helper()
		snapshot, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: files, RequestedRelations: relations})
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	full := build(nil)
	metadata := build([]string{"declaration"})
	source := build([]string{"module"})
	if full.typeStructureVisits == 0 || metadata.typeStructureVisits != 0 || source.typeStructureVisits != 0 || len(metadata.Types) != 0 || len(source.Types) != 0 {
		t.Fatalf("structural observations: full=%d metadata=%d source=%d", full.typeStructureVisits, metadata.typeStructureVisits, source.typeStructureVisits)
	}
	metadataFields := func(snapshot *Snapshot) map[string][4]string {
		result := make(map[string][4]string)
		for _, item := range snapshot.Declarations {
			result[item.ID] = [4]string{item.Name, item.Kind, item.OriginKind, item.Origin}
		}
		return result
	}
	if !reflect.DeepEqual(metadataFields(full), metadataFields(metadata)) {
		t.Fatalf("metadata differs: full=%v metadata=%v", metadataFields(full), metadataFields(metadata))
	}
	hasMapInput := func(snapshot *Snapshot) bool {
		return slices.ContainsFunc(snapshot.CompilerInputs, func(input CompilerObservation) bool {
			return strings.HasSuffix(input.Path, "/dist/generated.d.ts.map")
		})
	}
	if !hasMapInput(full) || hasMapInput(metadata) || hasMapInput(source) {
		t.Fatalf("map recovery inputs: full=%t metadata=%t source=%t", hasMapInput(full), hasMapInput(metadata), hasMapInput(source))
	}
	t.Logf("structural observations: full=%d metadata=%d source=%d", full.typeStructureVisits, metadata.typeStructureVisits, source.typeStructureVisits)
}

// Types are entities keyed by where each named type is declared, not by
// the checker's text. Before this, fn_param and fn_returns held
// TypeToString output, so rules matched on text that changes between
// compiler versions and does not tell two types with the same name apart.
func TestTypeFacts(t *testing.T) {
	snap := buildTestSnapshot(t, map[string]string{
		"src/core/result.ts":  "export type ActionResult<T> = { ok: true; value: T } | { ok: false; error: string };\n",
		"src/legacy/types.ts": "export type ActionResult<T> = { done: T };\n",
		"src/box.ts":          "export class Box<T> { constructor(public value: T) {} }\nexport enum Color { Red, Green }\n",
		"src/tree.ts":         "export type Tree = { kids: Tree[] };\nexport type Deep<T> = { next(): Deep<{ v: T }> };\nexport type Wide<T> = { next(): Wide<{ a: T; b: T; c: T }> };\nexport type Pair = [string, number];\n",
		"src/cond.ts":         "export type Unwrap<T> = T extends Promise<infer U> ? U : T;\n",
		"src/ab.ts":           "export type A = { a: number };\nexport type B = { b: string };\n",
		"src/actions.ts": `import type { ActionResult } from "./core/result";
import type { ActionResult as LegacyResult } from "./legacy/types";
import { Box, Color } from "./box";
import type { Tree, Deep, Wide, Pair } from "./tree";
import type { Unwrap } from "./cond";
import type { A, B } from "./ab";
export async function save(): Promise<ActionResult<number>> { return { ok: true, value: 1 }; }
export function legacy(): LegacyResult<number> { return { done: 1 }; }
export function ab(x: A | B): void {}
export function ba(x: B | A): void {}
export function flag(x: boolean): void {}
export function box(x: Box<string>): void {}
export function list(x: string[]): void {}
export function tuple(x: [string, number?]): void {}
export function callback(x: (n: number) => void): void {}
export function options(x: { name: string; size?: number }): void {}
export function letter(x: "a" | "b"): void {}
export function color(x: Color): void {}
export function identity<T>(x: T): T { return x; }
export const first = <T>(x: T): T => x;
export const second = <T>(x: T): T => x;
export function half(x: 0.5 | 2): void {}
export function tree(x: Tree): void {}
export function deep(x: Deep<string>): void {}
export function wide(x: Wide<string>): void {}
export function pair(x: Pair): void {}
export function quoted(x: { "a?": string }, y: { a?: string }): void {}
export function localA() { type R = { a: number }; return null as unknown as R; }
export function localB() { type R = { b: string }; return null as unknown as R; }
export function unwrap<T>(x: Unwrap<T>): T extends string ? 1 : 2 { return 1 as never; }
`,
	})
	x := newTypeIndex(t, snap)

	// 1. Promise<ActionResult<number>>.
	promise := x.returns("save")
	if !promise.Named || promise.Origin != "lib" || promise.Name != "Promise" || len(promise.Args) != 1 {
		t.Fatalf("save returns %+v", promise)
	}
	result := x.get(promise.Args[0])
	if !result.Named || result.Origin != "src/core/result.ts" || result.Name != "ActionResult" || result.Kind != TypeKindUnion {
		t.Fatalf("Promise argument %+v", result)
	}
	if len(result.Args) != 1 || x.get(result.Args[0]).Kind != TypeKindNumber || len(result.Members) != 2 {
		t.Fatalf("ActionResult<number> args %v members %v", result.Args, result.Members)
	}
	if result.Location == nil || result.Location.File != "src/core/result.ts" || result.Location.StartLine != 1 || result.Location.StartColumn != 13 {
		t.Fatalf("ActionResult location %+v", result.Location)
	}
	if promise.Location != nil {
		t.Fatalf("a lib type has no location, got %+v", promise.Location)
	}

	// 2. The same name in two files is two entities.
	legacy := x.returns("legacy")
	if legacy.Name != "ActionResult" || legacy.Origin != "src/legacy/types.ts" || legacy.ID == result.ID {
		t.Fatalf("legacy ActionResult %+v", legacy)
	}

	// 3. Member order does not change the ID.
	if x.fn("ab").Signature.ParameterTypes[0] != x.fn("ba").Signature.ParameterTypes[0] {
		t.Fatalf("A | B and B | A differ: %+v %+v", x.param("ab", 0), x.param("ba", 0))
	}

	// 4. boolean is not the union true | false.
	if flag := x.param("flag", 0); flag.Kind != TypeKindBoolean || hasStructure(flag) {
		t.Fatalf("boolean %+v", flag)
	}

	// 5. The this-type argument of a class reference is dropped.
	if box := x.param("box", 0); box.Kind != TypeKindObject || box.Name != "Box" || box.Origin != "src/box.ts" || len(box.Args) != 1 || x.get(box.Args[0]).Kind != TypeKindString {
		t.Fatalf("Box<string> %+v", box)
	}

	// 6. Arrays are the lib interface Array.
	if list := x.param("list", 0); list.Origin != "lib" || list.Name != "Array" || len(list.Args) != 1 || x.get(list.Args[0]).Kind != TypeKindString {
		t.Fatalf("string[] %+v", list)
	}

	// 7. A tuple and a function type.
	tuple := x.param("tuple", 0)
	if tuple.Kind != TypeKindTuple || tuple.Named || len(tuple.Args) != 2 || x.get(tuple.Args[0]).Kind != TypeKindString || x.get(tuple.Args[1]).Kind != TypeKindNumber {
		t.Fatalf("[string, number?] %+v", tuple)
	}
	callback := x.param("callback", 0)
	if callback.Kind != TypeKindFunction || len(callback.SigParams) != 1 || x.get(callback.SigParams[0]).Kind != TypeKindNumber || x.get(callback.SigReturns).Kind != TypeKindVoid {
		t.Fatalf("(n: number) => void %+v", callback)
	}

	// 8. An anonymous object type with an optional property.
	options := x.param("options", 0)
	if options.Kind != TypeKindObject || options.Named || len(options.Props) != 2 {
		t.Fatalf("object type %+v", options)
	}
	for _, prop := range options.Props {
		want := map[string]string{"name": TypeKindString, "size": TypeKindNumber}[prop.Name]
		if x.get(prop.Type).Kind != want || prop.Optional != (prop.Name == "size") {
			t.Fatalf("property %+v", prop)
		}
	}

	// 9. A literal union.
	letter := x.param("letter", 0)
	values := make([]string, 0, 2)
	for _, member := range letter.Members {
		item := x.get(member)
		if item.Kind != TypeKindLiteral || item.Literal == nil || item.Literal.Kind != LiteralString {
			t.Fatalf("literal member %+v", item)
		}
		values = append(values, item.Literal.Text)
	}
	slices.Sort(values)
	if letter.Kind != TypeKindUnion || !slices.Equal(values, []string{"a", "b"}) {
		t.Fatalf(`"a" | "b" %+v %v`, letter, values)
	}

	// 10. An enum and a type parameter.
	if color := x.param("color", 0); color.Kind != TypeKindObject || color.Name != "Color" || color.Origin != "src/box.ts" || hasStructure(color) {
		t.Fatalf("enum %+v", color)
	}
	param := x.param("identity", 0)
	if param.Kind != TypeKindTypeParam || param.ParamName != "T" || x.fn("identity").Signature.ReturnType != param.ID {
		t.Fatalf("type parameter %+v", param)
	}

	// Anonymous generic functions do not share type parameter entities.
	if x.fn("first").Signature.ParameterTypes[0] == x.fn("second").Signature.ParameterTypes[0] {
		t.Fatalf("the T of two arrow functions is one entity: %+v", x.param("first", 0))
	}

	// A number literal can be a float.
	numbers := make([]float64, 0, 2)
	for _, member := range x.param("half", 0).Members {
		numbers = append(numbers, x.get(member).Literal.Number)
	}
	slices.Sort(numbers)
	if !slices.Equal(numbers, []float64{0.5, 2}) {
		t.Fatalf("0.5 | 2 %v", numbers)
	}

	// 11. A recursive alias gives a finite fact set.
	tree := x.param("tree", 0)
	if tree.Name != "Tree" || tree.Kind != TypeKindObject || len(tree.Props) != 1 {
		t.Fatalf("Tree %+v", tree)
	}
	kids := x.get(tree.Props[0].Type)
	if kids.Name != "Array" || len(kids.Args) != 1 || kids.Args[0] != tree.ID {
		t.Fatalf("Tree.kids %+v", kids)
	}

	// A type that makes a new type at each level stops at the depth limit.
	// Exported type aliases are roots, so the bound includes their types.
	if len(snap.Types) > 300 {
		t.Fatalf("expected a bounded fact set, got %d types", len(snap.Types))
	}
	if deep := x.param("deep", 0); deep.Name != "Deep" || deep.Kind != TypeKindObject {
		t.Fatalf("Deep<string> %+v", deep)
	}

	// A type that uses its argument several times at each level has a
	// display text and a key that grow exponentially with depth. Before the
	// limits, this one type took seconds and megabytes of text.
	if wide := x.param("wide", 0); wide.Name != "Wide" || len(wide.Display) > 4*maxTypeDisplayLength {
		t.Fatalf("Wide<string> %s %d", wide.Name, len(wide.Display))
	}
	for _, item := range snap.Types {
		if len(item.Display) > 4*maxTypeDisplayLength {
			t.Fatalf("display text of %d bytes", len(item.Display))
		}
	}

	// A tuple alias without type parameters has its elements.
	if pair := x.param("pair", 0); pair.Kind != TypeKindTuple || pair.Name != "Pair" || len(pair.Args) != 2 {
		t.Fatalf("Pair %+v", pair)
	}

	// A quoted property name that looks like an optional name is a
	// different type.
	if x.fn("quoted").Signature.ParameterTypes[0] == x.fn("quoted").Signature.ParameterTypes[1] {
		t.Fatalf(`{ "a?": string } and { a?: string } are one entity`)
	}

	// Two local types with the same name in one file are two entities.
	localA, localB := x.returns("localA"), x.returns("localB")
	if localA.Name != "R" || localB.Name != "R" || localA.ID == localB.ID {
		t.Fatalf("local types %+v %+v", localA, localB)
	}

	// 12. A conditional type is /other with display text and no structure
	// facts. An alias of one is named, and its kind is /other too.
	conditional := x.returns("unwrap")
	if conditional.Kind != TypeKindOther || conditional.Named || hasStructure(conditional) || conditional.Display != "T extends string ? 1 : 2" {
		t.Fatalf("conditional %+v", conditional)
	}
	if aliased := x.param("unwrap", 0); aliased.Kind != TypeKindOther || aliased.Name != "Unwrap" || len(aliased.Args) != 1 || x.get(aliased.Args[0]).Kind != TypeKindTypeParam {
		t.Fatalf("aliased conditional %+v", aliased)
	}
}

// Generated declarations and source declarations retain distinct identities
// and descriptive origins unless TypeScript itself redirects the program.
func TestTypeFactsKeepGeneratedAndSourceDeclarationIdentity(t *testing.T) {
	files := map[string]string{
		"packages/core/src/result.ts":                          "export type Result = { ok: boolean };\n",
		"packages/core/dist/result.d.ts":                       "export type Result = { ok: boolean };\n",
		"node_modules/first/node_modules/shared/package.json":  `{"name":"shared","version":"1.0.0","types":"index.d.ts"}`,
		"node_modules/first/node_modules/shared/index.d.ts":    `export interface Contract { id: string }`,
		"node_modules/second/node_modules/shared/package.json": `{"name":"shared","version":"1.0.0","types":"index.d.ts"}`,
		"node_modules/second/node_modules/shared/index.d.ts":   `export interface Contract { id: string }`,
		"src/a.ts": `import type { Result } from "../packages/core/src/result";
import type { Result as Built } from "../packages/core/dist/result";
import type { Contract as First } from "../node_modules/first/node_modules/shared/index";
import type { Contract as Second } from "../node_modules/second/node_modules/shared/index";
export function fromSource(x: Result): void {}
export function fromDist(x: Built): void {}
export function fromFirst(x: First): void {}
export function fromSecond(x: Second): void {}
`,
	}
	for _, deduplicate := range []bool{true, false} {
		t.Run(fmt.Sprintf("deduplicatePackages=%t", deduplicate), func(t *testing.T) {
			files["tsconfig.json"] = strings.Replace(strictConfig, `"strict": true,`, fmt.Sprintf(`"strict": true, "deduplicatePackages": %t,`, deduplicate), 1)
			root := t.TempDir()
			writeWorkspace(t, root, files)
			snap, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: []string{filepath.Join(root, "src/a.ts")}})
			if err != nil {
				t.Fatal(err)
			}
			x := newTypeIndex(t, snap)
			source := x.param("fromSource", 0)
			dist := x.param("fromDist", 0)
			if source.Origin != "packages/core/src/result.ts" || dist.Origin != "packages/core/dist/result.d.ts" || source.ID == dist.ID {
				t.Fatalf("source %+v dist %+v", source, dist)
			}
			first, second := x.param("fromFirst", 0), x.param("fromSecond", 0)
			if first.OriginKind != OriginKindPackage || second.OriginKind != OriginKindPackage || first.Origin != "shared" || second.Origin != "shared" || (first.ID == second.ID) != deduplicate {
				t.Fatalf("checked package identity disagrees with deduplication=%t: first=%+v second=%+v", deduplicate, first, second)
			}
		})
	}
}

// Each config group has its own checker, so the same type is a different
// checker object in each group. Its ID, facts and display text must not
// depend on the group. Files and groups are sorted by path, so the test
// renames a group to change the order.
func TestTypeFactsAcrossConfigGroups(t *testing.T) {
	build := func(first, second string) *Snapshot {
		files := map[string]string{
			"shared/model.ts":         "export type Model = { id: string; tags: string[] };\n",
			first + "/tsconfig.json":  `{"compilerOptions": {"strict": true}, "include": ["**/*.ts", "../shared/**/*.ts"]}`,
			first + "/use.ts":         "import type { Model } from \"../shared/model\";\nexport function load(x: Model): Model | null { return x; }\n",
			second + "/tsconfig.json": `{"compilerOptions": {"strict": true}, "include": ["**/*.ts", "../shared/**/*.ts"]}`,
			second + "/use.ts":        "import type { Model } from \"../shared/model\";\nexport function save(x: Model | null): void {}\n",
			"tsconfig.json":           `{"files": [], "references": [{"path": "./` + first + `"}, {"path": "./` + second + `"}]}`,
		}
		root := t.TempDir()
		snap, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: writeWorkspace(t, root, files)})
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}
	before := build("app", "zadmin")
	after := build("zapp", "admin")
	x := newTypeIndex(t, before)
	load := x.fn("load")
	save := x.fn("save")
	if x.get(load.Signature.ParameterTypes[0]).Name != "Model" || load.Signature.ReturnType != save.Signature.ParameterTypes[0] {
		t.Fatalf("load %+v save %+v", load, save)
	}
	if !strings.HasPrefix(filepath.ToSlash(x.get(load.Signature.ParameterTypes[0]).Origin), "shared/") {
		t.Fatalf("origin %q", x.get(load.Signature.ParameterTypes[0]).Origin)
	}
	if !reflect.DeepEqual(before.Types, after.Types) {
		t.Fatalf("the group order changed the type facts:\n%+v\n%+v", before.Types, after.Types)
	}
}

// V11, V12: different checker observations can conflict. Reversing their
// order must not change the result, and removing one restores the survivor.
func TestTypeFactsConflictAcrossConfigGroups(t *testing.T) {
	build := func(loose, strict string, includeStrict bool) *Snapshot {
		files := map[string]string{
			"shared/r.ts":            "export type R = { a: string | undefined };\n",
			loose + "/tsconfig.json": `{"compilerOptions": {"strict": false}, "include": ["**/*.ts", "../shared/**/*.ts"]}`,
			loose + "/use.ts":        "import type { R } from \"../shared/r\";\nexport function fa(x: R): void {}\n",
			"tsconfig.json":          `{"files": [], "references": [{"path": "./` + loose + `"}]}`,
		}
		if includeStrict {
			files[strict+"/tsconfig.json"] = `{"compilerOptions": {"strict": true}, "include": ["**/*.ts", "../shared/**/*.ts"]}`
			files[strict+"/use.ts"] = "import type { R } from \"../shared/r\";\nexport function fb(x: R): void {}\n"
			files["tsconfig.json"] = `{"files": [], "references": [{"path": "./` + loose + `"}, {"path": "./` + strict + `"}]}`
		}
		root := t.TempDir()
		snap, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: writeWorkspace(t, root, files)})
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}
	looseFirst := build("a", "b", true)
	strictFirst := build("c", "b", true)
	x := newTypeIndex(t, looseFirst)
	r := x.param("fa", 0)
	if r.ID != x.fn("fb").Signature.ParameterTypes[0] || r.Name != "R" || len(r.Props) != 0 || !slices.Equal(r.Incomplete, []string{IncompleteConflict}) {
		t.Fatalf("R %+v", r)
	}
	y := newTypeIndex(t, strictFirst)
	if !reflect.DeepEqual(r, y.param("fa", 0)) {
		t.Fatalf("the group order changed R:\n%+v\n%+v", r, y.param("fa", 0))
	}
	survivor := newTypeIndex(t, build("a", "b", false)).param("fa", 0)
	if survivor.ID != r.ID || len(survivor.Props) != 1 || slices.Contains(survivor.Incomplete, IncompleteConflict) {
		t.Fatalf("removing the conflicting context did not restore the surviving observation: %+v", survivor)
	}
}

func TestFunctionSignatureUsesOwnerWithDeclarationTypeConflict(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"shared/api.ts":        `export const parse = (value: string | undefined) => value;`,
		"loose/tsconfig.json":  `{"compilerOptions":{"strict":false},"include":["**/*.ts","../shared/**/*.ts"]}`,
		"loose/index.ts":       `export { parse } from "../shared/api";`,
		"loose/use.ts":         `import { parse } from "../shared/api"; export const loose = parse("x");`,
		"strict/tsconfig.json": `{"compilerOptions":{"strict":true},"include":["**/*.ts","../shared/**/*.ts"]}`,
		"strict/index.ts":      `export { parse } from "../shared/api";`,
		"strict/use.ts":        `import { parse } from "../shared/api"; export const strict = parse("x");`,
		"tsconfig.json":        `{"files":["shared/api.ts"],"references":[{"path":"./loose"},{"path":"./strict"}]}`,
	}
	snapshot, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: writeWorkspace(t, root, files), TsconfigFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	var parse *Function
	for index := range snapshot.Functions {
		if snapshot.Functions[index].FilePath == "shared/api.ts" && snapshot.Functions[index].Name == "parse" {
			parse = &snapshot.Functions[index]
			break
		}
	}
	if parse == nil || parse.Signature == nil || !parse.Signature.Complete || len(parse.Signature.ParameterTypes) != 1 || parse.Signature.ReturnType == "" {
		t.Fatalf("expected the owner signature, got %+v", parse)
	}
	var declaration *DeclarationFact
	for index := range snapshot.Declarations {
		if snapshot.Declarations[index].Name == "parse" && snapshot.Declarations[index].Kind == "variable" {
			declaration = &snapshot.Declarations[index]
			break
		}
	}
	if declaration == nil || !slices.Contains(declaration.TypeIncomplete, DeclarationTypeUncertainty{Space: SpaceValue, Reason: AssociationConflict}) {
		t.Fatalf("expected the exported declaration type conflict, got %+v", declaration)
	}
	for _, value := range declaration.Types {
		if !slices.ContainsFunc(snapshot.Types, func(item TypeFact) bool { return item.ID == value.Type }) {
			t.Fatalf("retention lost an observed declaration type: %+v", declaration)
		}
	}
}

// A ring of function types that recurse through each other is keyed once
// from inside the ring and once from a deeper entry function. In 0.6.0 a
// key that a deep walk truncated was cached and reused for a shallower
// walk, so the IDs of the ring depended on which file sorted first.
func TestTypeFactsRecursiveKeysDoNotDependOnFileNames(t *testing.T) {
	var ring strings.Builder
	for index := range 6 {
		fmt.Fprintf(&ring, "export function a%d() { return { n: a%d }; }\n", index, (index+1)%6)
	}
	build := func(entryFile string, depth int) []string {
		entry := "import { a0 } from \"./r\";\nexport function entry() { return " + strings.Repeat("{ n: ", depth) + "a0" + strings.Repeat(" }", depth) + "; }\n"
		snap := buildTestSnapshot(t, map[string]string{"src/r.ts": ring.String(), "src/" + entryFile: entry})
		x := newTypeIndex(t, snap)
		ids := make([]string, 0, 6)
		for index := range 6 {
			ids = append(ids, x.fn(fmt.Sprintf("a%d", index)).Signature.ReturnType)
		}
		return ids
	}
	buildGroups := func(entryGroup, ringGroup string, depth int) []string {
		entry := "import { a0 } from \"../shared/r\";\nexport function entry() { return " + strings.Repeat("{ n: ", depth) + "a0" + strings.Repeat(" }", depth) + "; }\n"
		files := map[string]string{
			"shared/r.ts":                 ring.String(),
			entryGroup + "/tsconfig.json": `{"compilerOptions": {"strict": true}, "include": ["**/*.ts", "../shared/**/*.ts"]}`,
			entryGroup + "/entry.ts":      entry,
			ringGroup + "/tsconfig.json":  `{"compilerOptions": {"strict": true}, "include": ["**/*.ts", "../shared/**/*.ts"]}`,
			ringGroup + "/use.ts":         "import { a0 } from \"../shared/r\";\nexport function use() { return a0; }\n",
			"tsconfig.json":               `{"files": [], "references": [{"path": "./` + entryGroup + `"}, {"path": "./` + ringGroup + `"}]}`,
		}
		root := t.TempDir()
		snap, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: writeWorkspace(t, root, files)})
		if err != nil {
			t.Fatal(err)
		}
		x := newTypeIndex(t, snap)
		ids := make([]string, 0, 6)
		for index := range 6 {
			ids = append(ids, x.fn(fmt.Sprintf("a%d", index)).Signature.ReturnType)
		}
		return ids
	}
	for depth := 5; depth <= 12; depth++ {
		before, after := build("a.ts", depth), build("z.ts", depth)
		if !slices.Equal(before, after) {
			t.Fatalf("depth %d: the ring IDs depend on the entry file name:\n%v\n%v", depth, before, after)
		}
		if groupsBefore, groupsAfter := buildGroups("a", "m", depth), buildGroups("z", "m", depth); !slices.Equal(groupsBefore, groupsAfter) || !slices.Equal(groupsBefore, before) {
			t.Fatalf("depth %d: the ring IDs depend on the config group order:\n%v\n%v\n%v", depth, groupsBefore, groupsAfter, before)
		}
	}
}

// Keys are JSON arrays with an origin kind. In 0.6.0 a declare module
// "lib" block had the origin of the real lib, the T of the generic methods
// of two object literals had one ID, and readonly was not in the key.
func TestTypeKeyFraming(t *testing.T) {
	snap := buildTestSnapshot(t, map[string]string{
		"src/fake.d.ts":      "declare module \"lib\" { export interface Promise<T> { fake: T } }\ndeclare module \"src/core/result.ts\" { export type ActionResult<T> = { fake: T } }\n",
		"src/core/result.ts": "export type ActionResult<T> = { ok: true; value: T };\n",
		"src/use.ts": `import type { Promise as FakePromise } from "lib";
import type { ActionResult as FakeResult } from "src/core/result.ts";
import type { ActionResult } from "./core/result";
export async function real(): Promise<number> { return 1; }
export function fake(): FakePromise<number> { return null as never; }
export function realResult(): ActionResult<number> { return null as never; }
export function fakeResult(): FakeResult<number> { return null as never; }
export const a = { m<T>(x: T): T { return x; } };
export const b = { m<T>(x: T): T { return x; } };
export function readonlyTuple(x: readonly [string, number]): void {}
export function mutableTuple(x: [string, number]): void {}
export function readonlyProp(x: { readonly a: string }): void {}
export function mutableProp(x: { a: string }): void {}
`,
	})
	x := newTypeIndex(t, snap)
	real, fake := x.returns("real"), x.returns("fake")
	if real.ID == fake.ID || real.OriginKind != OriginKindLib || fake.OriginKind != OriginKindAmbientModule {
		t.Fatalf("lib Promise %+v and declare module Promise %+v", real, fake)
	}
	realResult, fakeResult := x.returns("realResult"), x.returns("fakeResult")
	if realResult.ID == fakeResult.ID || realResult.OriginKind != OriginKindSourceFile || fakeResult.OriginKind != OriginKindAmbientModule {
		t.Fatalf("workspace ActionResult %+v and declare module ActionResult %+v", realResult, fakeResult)
	}
	var methods []Function
	for _, item := range snap.Functions {
		if item.Name == "m" || strings.HasSuffix(item.Name, ".m") {
			methods = append(methods, item)
		}
	}
	if len(methods) != 2 || methods[0].Signature.ParameterTypes[0] == methods[1].Signature.ParameterTypes[0] {
		t.Fatalf("the T of two object literal methods is one entity: %+v", methods)
	}
	readonlyTuple, mutableTuple := x.param("readonlyTuple", 0), x.param("mutableTuple", 0)
	if readonlyTuple.ID == mutableTuple.ID || !readonlyTuple.Readonly || mutableTuple.Readonly {
		t.Fatalf("readonly tuple %+v mutable tuple %+v", readonlyTuple, mutableTuple)
	}
	readonlyProp, mutableProp := x.param("readonlyProp", 0), x.param("mutableProp", 0)
	if readonlyProp.ID == mutableProp.ID || !readonlyProp.Props[0].Readonly || mutableProp.Props[0].Readonly {
		t.Fatalf("readonly property %+v mutable property %+v", readonlyProp, mutableProp)
	}
}

// Types whose structure lintai does not emit are marked, and types that
// 0.6.0 collapsed into one ID get their own IDs.
func TestTypeFactsIncomplete(t *testing.T) {
	nest := func(leaf string) string {
		text := leaf
		for range 18 {
			text = "{ a: " + text + " }"
		}
		return text
	}
	snap := buildTestSnapshot(t, map[string]string{
		"src/a.ts":         "export const tag: unique symbol = Symbol();\n",
		"src/b.ts":         "export const tag: unique symbol = Symbol();\n",
		"src/infra/db.ts":  "export type Db = { users: string; posts: number };\n",
		"src/legacy/db.ts": "export type Db = { users: string; posts: number };\n",
		"src/use.ts": `import { tag as tagA } from "./a";
import { tag as tagB } from "./b";
import type { Db } from "./infra/db";
import type { Db as LegacyDb } from "./legacy/db";
export function deepString(x: ` + nest("string") + `): void {}
export function deepNumber(x: ` + nest("number") + `): void {}
export function symbolA(x: typeof tagA): void {}
export function symbolB(x: typeof tagB): void {}
export function get<K extends keyof Db>(k: K): Db[K] { return null as never; }
export function legacyGet<K extends keyof LegacyDb>(k: K): LegacyDb[K] { return null as never; }
export function constrained<T extends Db>(x: T): void {}
export function plain<T>(x: T): void {}
export function indexed(x: { [key: string]: Db }): void {}
`,
	})
	x := newTypeIndex(t, snap)
	incomplete := func(item TypeFact, reason string) bool { return slices.Contains(item.Incomplete, reason) }

	deepString, deepNumber := x.param("deepString", 0), x.param("deepNumber", 0)
	if deepString.ID == deepNumber.ID || !incomplete(deepString, IncompleteTruncated) || !incomplete(deepNumber, IncompleteTruncated) {
		t.Fatalf("truncated types %+v %+v", deepString, deepNumber)
	}
	symbolA, symbolB := x.param("symbolA", 0), x.param("symbolB", 0)
	if symbolA.ID == symbolB.ID || !incomplete(symbolA, IncompleteUnsupported) {
		t.Fatalf("unique symbol types %+v %+v", symbolA, symbolB)
	}
	get, legacyGet := x.returns("get"), x.returns("legacyGet")
	if get.ID == legacyGet.ID || !incomplete(get, IncompleteUnsupported) {
		t.Fatalf("indexed access types %+v %+v", get, legacyGet)
	}
	if constrained := x.param("constrained", 0); !incomplete(constrained, IncompleteConstraint) {
		t.Fatalf("constrained type parameter %+v", constrained)
	}
	if plain := x.param("plain", 0); len(plain.Incomplete) != 0 {
		t.Fatalf("type parameter without a constraint %+v", plain)
	}
	if indexed := x.param("indexed", 0); !incomplete(indexed, IncompleteSignatures) {
		t.Fatalf("object with an index signature %+v", indexed)
	}
}

func TestTypeFactsMembersOmitted(t *testing.T) {
	snap := buildTestSnapshot(t, map[string]string{
		"src/opaque.ts": `export interface Hidden<T> { forbidden: T }
export interface Empty {}
export type HiddenAlias<T> = Hidden<T>;
export class Box<T> { forbidden: T; }
export enum Mode { Hidden, Visible }
export function direct(value: Hidden<string>): void {}
export function alias(value: HiddenAlias<number>): void {}
export function boxed(value: Box<boolean>): void {}
export function mode(value: Mode): void {}
export function emptyInterface(value: Empty): void {}
export function emptyObject(value: {}): void {}
export function library(value: Promise<Hidden<string>[]>): void {}
`,
	})
	x := newTypeIndex(t, snap)
	isMembersOmitted := func(item TypeFact) bool {
		return slices.Contains(item.Incomplete, IncompleteMembersOmitted)
	}

	direct := x.param("direct", 0)
	if direct.Name != "Hidden" || !isMembersOmitted(direct) || len(direct.Props) != 0 || len(direct.Args) != 1 || x.get(direct.Args[0]).Kind != TypeKindString {
		t.Fatalf("generic interface instantiation %+v", direct)
	}
	alias := x.param("alias", 0)
	if alias.Name != "HiddenAlias" || !isMembersOmitted(alias) || len(alias.Props) != 0 || len(alias.Args) != 1 || x.get(alias.Args[0]).Kind != TypeKindNumber {
		t.Fatalf("generic alias early return %+v", alias)
	}
	if boxed := x.param("boxed", 0); !isMembersOmitted(boxed) {
		t.Fatalf("class opacity: %+v", boxed)
	}
	if mode := x.param("mode", 0); mode.Name != "Mode" || !isMembersOmitted(mode) {
		t.Fatalf("enum members omitted: %+v", mode)
	}
	if empty := x.param("emptyInterface", 0); empty.Name != "Empty" || !isMembersOmitted(empty) {
		t.Fatalf("uninspected empty interface %+v", empty)
	}
	if empty := x.param("emptyObject", 0); empty.Named || isMembersOmitted(empty) {
		t.Fatalf("inspected anonymous empty object %+v", empty)
	}

	promise := x.param("library", 0)
	if promise.Origin != "lib" || promise.Name != "Promise" || !isMembersOmitted(promise) || len(promise.Args) != 1 {
		t.Fatalf("library Promise opacity %+v", promise)
	}
	array := x.get(promise.Args[0])
	if array.Origin != "lib" || array.Name != "Array" || !isMembersOmitted(array) || len(array.Args) != 1 {
		t.Fatalf("library Array opacity %+v", array)
	}
	if hidden := x.get(array.Args[0]); hidden.Name != "Hidden" || !isMembersOmitted(hidden) {
		t.Fatalf("represented library wrapper argument %+v", hidden)
	}
}

// Optional and rest tuple elements and signature parameters were in the
// key only in 0.6.0, with no relation that a rule could read.
func TestTypeFactsMarks(t *testing.T) {
	snap := buildTestSnapshot(t, map[string]string{
		"src/use.ts": `export function optionalElement(x: [string, number?]): void {}
export function restElement(x: [string, ...number[]]): void {}
export function restParam(x: (a: string, ...b: number[]) => void): void {}
export function optionalParam(x: (a: string, b?: number) => void): void {}
`,
	})
	x := newTypeIndex(t, snap)
	if item := x.param("optionalElement", 0); !slices.Equal(item.ArgMarks, []string{"", MarkOptional}) {
		t.Fatalf("[string, number?] %+v", item)
	}
	if item := x.param("restElement", 0); !slices.Equal(item.ArgMarks, []string{"", MarkRest}) {
		t.Fatalf("[string, ...number[]] %+v", item)
	}
	if item := x.param("restParam", 0); !slices.Equal(item.SigMarks, []string{"", MarkRest}) {
		t.Fatalf("(a, ...b) => void %+v", item)
	}
	if item := x.param("optionalParam", 0); !slices.Equal(item.SigMarks, []string{"", MarkOptional}) {
		t.Fatalf("(a, b?) => void %+v", item)
	}
}

func TestCrossFileCallUsesCallerAndTargetOwners(t *testing.T) {
	root := t.TempDir()
	writeWorkspace(t, root, map[string]string{
		"caller/tsconfig.json": `{"compilerOptions":{"strict":false,"module":"preserve","moduleResolution":"bundler"},"files":["main.ts"]}`,
		"caller/main.ts":       `import { target } from "../target/api"; export function run() { return target(); }`,
		"target/tsconfig.json": `{"compilerOptions":{"strict":true,"module":"preserve","moduleResolution":"bundler"},"files":["api.ts"]}`,
		"target/api.ts":        `export function target(): string | undefined { return undefined; }`,
	})
	target := filepath.Join(root, "target/api.ts")
	build := func(files []string) *Snapshot {
		t.Helper()
		snapshot, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: files, TsconfigFiles: true})
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	alone := build([]string{target})
	both := build([]string{filepath.Join(root, "caller/main.ts"), target})
	find := func(snapshot *Snapshot) Function {
		t.Helper()
		for _, fn := range snapshot.Functions {
			if fn.Name == "target" && fn.FilePath == "target/api.ts" {
				return fn
			}
		}
		t.Fatal("missing target function")
		return Function{}
	}
	want, got := find(alone), find(both)
	if !reflect.DeepEqual(want, got) || !reflect.DeepEqual(alone.Tracking[want.SemanticKey], both.Tracking[got.SemanticKey]) {
		t.Fatalf("foreign indexing changed target semantics or support: alone=%+v both=%+v", want, got)
	}
	if !slices.ContainsFunc(both.CallEdges, func(call CallEdge) bool {
		return call.FromName == "run" && call.ToSemanticKey == got.SemanticKey
	}) {
		t.Fatalf("caller did not resolve the target: %+v", both.CallEdges)
	}
	if got.Signature == nil || !slices.ContainsFunc(both.Types, func(item TypeFact) bool {
		return item.ID == got.Signature.ReturnType && item.Kind == TypeKindUnion
	}) {
		t.Fatalf("target did not retain its strict owner's signature: %+v", got)
	}
}

func TestJSONQuoteMatchesEncoder(t *testing.T) {
	for _, value := range []string{"", "site-v1", "packages/zod/src/index.ts", "a<b>&c", "tab\there", "quote\"", "back\\slash", "del\x7f", "caf\u00e9", "line\u2028sep", "bad\xffutf8"} {
		if got, want := jsonQuote(value), jsonEncodeString(value); got != want {
			t.Errorf("jsonQuote(%q) = %s, want %s", value, got, want)
		}
	}
}

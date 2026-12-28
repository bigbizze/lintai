package lintaiapi

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/bigbizze/lintai/internal/tsgo/internal/bundled"
	"github.com/bigbizze/lintai/internal/tsgo/internal/checker"
	"github.com/bigbizze/lintai/internal/tsgo/internal/compiler"
	"github.com/bigbizze/lintai/internal/tsgo/internal/tspath"
	"github.com/bigbizze/lintai/internal/tsgo/internal/vfs/osvfs"
	"github.com/bigbizze/lintai/observe"
)

type typeIndex struct {
	t     *testing.T
	snap  *Snapshot
	types map[string]TypeFact
}

func typeChildren(f TypeFact) []string {
	result := slices.Concat(f.Args, f.Members, f.SigParams)
	for _, idx := range f.Indexes {
		result = append(result, idx.Key, idx.Value)
	}
	for _, prop := range f.Props {
		result = append(result, prop.Type)
	}
	if f.SigReturns != "" {
		result = append(result, f.SigReturns)
	}
	return result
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

func (x typeIndex) reaches(root string, match func(TypeFact) bool) bool {
	seen := map[string]bool{}
	var visit func(id string) bool
	visit = func(id string) bool {
		if id == "" || seen[id] {
			return false
		}
		seen[id] = true
		item := x.get(id)
		if match(item) {
			return true
		}
		return slices.ContainsFunc(typeChildren(item), visit)
	}
	return visit(root)
}

func (x typeIndex) reachesUnresolved(root string) bool {
	return x.reaches(root, func(item TypeFact) bool {
		return slices.Contains(item.Incomplete, IncompleteUnresolved)
	})
}

func hasStructure(item TypeFact) bool {
	return len(item.Args) > 0 || len(item.Members) > 0 || len(item.Props) > 0 || len(item.Indexes) > 0 || len(item.SigParams) > 0 || item.SigReturns != "" || item.Literal != nil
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
		return slices.ContainsFunc(snapshot.CompilerInputs, func(input observe.Record) bool {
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
	if indexed := x.param("indexed", 0); len(indexed.Incomplete) != 0 || len(indexed.Indexes) != 1 || x.get(indexed.Indexes[0].Key).Kind != TypeKindString || x.get(indexed.Indexes[0].Value).Name != "Db" {
		t.Fatalf("object with an index signature %+v", indexed)
	}
}

// Named member properties: a class or interface with no type parameters or
// arguments, declared only in workspace source, lists its data properties.
// Other classes and interfaces keep their members unlisted.
func TestTypeFactsNamedMembers(t *testing.T) {
	files := map[string]string{
		"node_modules/plugin/package.json": `{"name":"plugin","version":"1.0.0","types":"index.d.ts"}`,
		"node_modules/plugin/index.d.ts":   "declare module \"@/settings\" { interface Settings { plugin: string } }\nexport {};\n",
		"node_modules/reqpkg/package.json": `{"name":"reqpkg","version":"1.0.0","types":"index.d.ts"}`,
		"node_modules/reqpkg/index.d.ts":   "export interface Base {}\nexport interface Request extends Base {}\n",
		"src/settings.ts":                  "export interface Settings { theme: string }\n",
		"src/legacy.d.ts":                  "export interface Legacy { approval: import(\"./model\").Approved }\n",
		"src/augment.ts":                   "import type { Approved } from \"./model\";\ndeclare module \"reqpkg\" { interface Base { approval: Approved } }\n",
		"src/model.ts": `export interface Approved { readonly approved: true }
export interface SubmitRequest { approval: Approved }
export interface Envelope<T> { approval: Approved; payload: T }
export class Box<T> { constructor(public value: T) {} }
export class Base<T> { private baseSecret: T = null!; protected baseGuarded: T = null!; inherited: T = null!; }
export class Derived extends Base<Approved> { constructor(private ctorSecret: string, protected ctorGuarded: number, public ctorPublic: boolean) { super(); } }
export class Derived2<T> extends Base<Approved> { other: T = null!; }
export class Mixed {
	private secret: Approved = null!;
	protected guarded = 1;
	static shared = 3;
	optional?: string;
	readonly fixed: boolean = true;
	get computed(): number { return 1; }
	get pair(): string { return ""; }
	set pair(value: string) {}
	callback: () => Approved = () => null!;
	method(): void {}
}
export interface Runner { run(): void }
export class PrivateHolder { #approval: Approved = null!; run(): void {} }
const key: unique symbol = Symbol();
export class SymbolHolder { [key]: Approved = null!; run(): void {} }
export interface Indexed { [key: string]: Approved }
export interface Callable { (value: string): Approved }
export interface Both { (value: string): void; [key: string]: unknown; name: string }
export class Self { self: this = this; }
export interface A { b: B }
export interface B { a: A }
export type RequestAlias = SubmitRequest;
export type Approvals = Approved[];
export enum Mode { Hidden, Visible }
export interface App { name: string }
declare global { interface Window { app: App } }
`,
		"src/use.ts": `import "plugin";
import { MissingBase } from "missing-pkg";
import type { Request } from "reqpkg";
import type { Settings } from "./settings";
import type { Legacy } from "./legacy";
import type { Approved, SubmitRequest, Envelope, Box, Derived, Derived2, Mixed, Runner, PrivateHolder, SymbolHolder, Indexed, Callable, Both, Self, A, RequestAlias, Approvals, Mode } from "./model";
export function a(p?: Approved): void {}
export function b(p: Approved | null): void {}
export function c(input: { approval: Approved }): void {}
export function d(items: Approved[]): void {}
export function e(input: SubmitRequest): void {}
export function box(x: Box<Approved>): void {}
export function envelope(x: Envelope<string>): void {}
export function derived(x: Derived, y: Derived2<string>): void {}
export function mixed(x: Mixed, y: Runner, z: PrivateHolder, w: SymbolHolder): void {}
export function signatures(x: Indexed, y: Callable, z: Both): void {}
export function self(x: Self): void {}
export function recursive(x: A): void {}
export function settings(x: Settings, y: Legacy, z: Window): void {}
export function wrappers(x: Array<Approved>, y: Promise<Approved>): void {}
export function aliased(x: RequestAlias, y: Approvals): void {}
export function mode(x: Mode): void {}
export function outer<T>(value: T) { class Inner { plain = 1; } return new Inner(); }
export function request(x: Request): void {}
export interface ExtendsMissing extends MissingBase { ok: string }
export class ExtendsMissingClass extends MissingBase { ok = ""; }
export interface Leaf extends ExtendsMissing { l: string }
export interface MidGen<T> extends MissingBase { m: T }
export interface LeafGen extends MidGen<string> { l: string }
export interface Other { o: string }
export type BothMissing = ExtendsMissing & Other;
export interface LeafInter extends BothMissing { l: string }
export function unresolved(x: ExtendsMissing, y: ExtendsMissingClass, a: Leaf, b: LeafGen, c: LeafInter): void {}
`,
	}
	x := newTypeIndex(t, buildTestSnapshot(t, files))
	props := func(item TypeFact) map[string]TypeProp {
		result := map[string]TypeProp{}
		for _, prop := range item.Props {
			result[prop.Name] = prop
		}
		return result
	}
	expect := func(label string, item TypeFact, names []string, incomplete ...string) {
		t.Helper()
		var got []string
		for _, prop := range item.Props {
			got = append(got, prop.Name)
		}
		if !slices.Equal(got, names) || !slices.Equal(item.Incomplete, incomplete) {
			t.Errorf("%s: props %v incomplete %v, want %v %v: %+v", label, got, item.Incomplete, names, incomplete, item)
		}
	}
	request := x.param("e", 0)
	approved := x.get(request.Props[0].Type)
	expect("Approved", approved, []string{"approved"})

	// 1, 6. Every form reaches Approved; an interface with only data
	// properties has property rows and no reason.
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		if id := x.fn(name).Signature.ParameterTypes[0]; !x.reaches(id, func(item TypeFact) bool { return item.ID == approved.ID }) {
			t.Errorf("%s does not reach Approved", name)
		}
	}
	expect("SubmitRequest", request, []string{"approval"})
	if request.Name != "SubmitRequest" || approved.Name != "Approved" {
		t.Errorf("SubmitRequest %+v Approved %+v", request, approved)
	}

	// 2, 3. Generic types reach their arguments and keep their members unlisted.
	boxed := x.param("box", 0)
	expect("Box<Approved>", boxed, nil, IncompleteMembersOmitted)
	if !slices.Equal(boxed.Args, []string{approved.ID}) {
		t.Errorf("Box<Approved> args %v", boxed.Args)
	}
	expect("Envelope<string>", x.param("envelope", 0), nil, IncompleteMembersOmitted)

	// 4. Inherited members have the base's type arguments applied, and keep
	// non-public visibility from both inherited and parameter properties.
	derived := x.param("derived", 0)
	expect("Derived", derived, []string{"baseGuarded", "baseSecret", "ctorGuarded", "ctorPublic", "ctorSecret", "inherited"})
	if props(derived)["inherited"].Type != approved.ID || props(derived)["baseSecret"].Type != approved.ID {
		t.Errorf("Derived inherited props %+v", derived.Props)
	}
	for name, wantVis := range map[string]string{
		"baseSecret": VisibilityPrivate, "baseGuarded": VisibilityProtected,
		"ctorSecret": VisibilityPrivate, "ctorGuarded": VisibilityProtected,
		"ctorPublic": "", "inherited": "",
	} {
		if prop := props(derived)[name]; prop.Visibility != wantVis {
			t.Errorf("Derived.%s visibility = %q, want %q", name, prop.Visibility, wantVis)
		}
	}
	expect("Derived2<string>", x.param("derived", 1), nil, IncompleteMembersOmitted)

	// 5. Instance data properties and accessors are listed with their marks;
	// static members and methods are not. A skipped field with an internal
	// name is a data omission even when methods are skipped too.
	mixed := x.param("mixed", 0)
	expect("Mixed", mixed, []string{"callback", "computed", "fixed", "guarded", "optional", "pair", "secret"}, IncompleteMethodsOmitted)
	for name, want := range map[string]struct {
		optional, readonly bool
		visibility         string
	}{
		"callback": {false, false, ""}, "computed": {false, true, ""}, "fixed": {false, true, ""},
		"guarded": {false, false, VisibilityProtected}, "optional": {true, false, ""},
		"pair": {false, false, ""}, "secret": {false, false, VisibilityPrivate},
	} {
		if prop := props(mixed)[name]; prop.Optional != want.optional || prop.Readonly != want.readonly || prop.Visibility != want.visibility {
			t.Errorf("Mixed.%s marks %+v, want optional=%t readonly=%t visibility=%q", name, prop, want.optional, want.readonly, want.visibility)
		}
	}
	if prop := props(request)["approval"]; prop.Visibility != "" {
		t.Errorf("interface SubmitRequest.approval visibility = %q, want empty", prop.Visibility)
	}
	if prop := props(x.param("c", 0))["approval"]; prop.Visibility != "" {
		t.Errorf("anonymous object approval visibility = %q, want empty", prop.Visibility)
	}
	if callback := x.get(props(mixed)["callback"].Type); callback.Kind != TypeKindFunction || callback.SigReturns != approved.ID {
		t.Errorf("Mixed.callback %+v", callback)
	}
	expect("Runner", x.param("mixed", 1), nil, IncompleteMethodsOmitted)
	expect("PrivateHolder", x.param("mixed", 2), nil, IncompleteMembersOmitted)
	expect("SymbolHolder", x.param("mixed", 3), nil, IncompleteMembersOmitted)

	// 7. Index types are visible even alongside omitted call signatures.
	indexed := x.param("signatures", 0)
	expect("Indexed", indexed, nil)
	if len(indexed.Indexes) != 1 || indexed.Indexes[0].Value != approved.ID || len(x.param("signatures", 2).Indexes) != 1 {
		t.Fatalf("index evidence: %+v", indexed)
	}
	expect("Callable", x.param("signatures", 1), nil, IncompleteSignatures)
	expect("Both", x.param("signatures", 2), []string{"name"}, IncompleteSignatures)

	// 8, 9. Self and mutual references terminate.
	self := x.param("self", 0)
	expect("Self", self, []string{"self"})
	if self.Props[0].Type != self.ID {
		t.Errorf("Self.self %+v", self.Props[0])
	}
	recursiveA := x.param("recursive", 0)
	expect("A", recursiveA, []string{"b"})
	recursiveB := x.get(recursiveA.Props[0].Type)
	expect("B", recursiveB, []string{"a"})
	if recursiveB.Props[0].Type != recursiveA.ID {
		t.Errorf("B.a %+v", recursiveB.Props[0])
	}

	// 10. A declaration outside workspace source prevents expansion.
	expect("augmented Settings", x.param("settings", 0), nil, IncompleteMembersOmitted)
	expect("Legacy in a .d.ts file", x.param("settings", 1), nil, IncompleteMembersOmitted)
	expect("Window with a global augmentation", x.param("settings", 2), nil, IncompleteMembersOmitted)

	// 11. Library wrappers have external members and reach their argument.
	for index, name := range []string{"Array", "Promise"} {
		wrapper := x.param("wrappers", index)
		expect(name, wrapper, nil, IncompleteExternalMembers)
		if wrapper.Name != name || !slices.Equal(wrapper.Args, []string{approved.ID}) {
			t.Errorf("%s<Approved> %+v", name, wrapper)
		}
	}

	// 12. The checker erases an alias of a non-generic interface, so the
	// type is expanded under the target name. An alias that the checker
	// keeps names the type; the target decides the omission.
	if aliased := x.param("aliased", 0); aliased.ID != request.ID {
		t.Errorf("RequestAlias %+v, want SubmitRequest %+v", aliased, request)
	}
	approvals := x.param("aliased", 1)
	expect("Approvals", approvals, nil, IncompleteExternalMembers)
	if approvals.Name != "Approvals" || !slices.Equal(approvals.Args, nil) && !slices.Equal(approvals.Args, []string{approved.ID}) {
		t.Errorf("Approvals %+v", approvals)
	}

	// 13. Enums and classes with an outer type parameter are not expanded.
	expect("Mode", x.param("mode", 0), nil, IncompleteMembersOmitted)
	expect("Inner", x.returns("outer"), nil, IncompleteMembersOmitted)

	// 15. A workspace augmentation of a package base does not change the
	// external declarations of a derived package interface.
	expect("Request", x.param("request", 0), nil, IncompleteExternalMembers)

	// An unresolved base still lists resolved properties with /members_omitted,
	// including through inherited, generic and intersection chains.
	expect("ExtendsMissing", x.param("unresolved", 0), []string{"ok"}, IncompleteMembersOmitted)
	expect("ExtendsMissingClass", x.param("unresolved", 1), []string{"ok"}, IncompleteMembersOmitted)
	expect("Leaf", x.param("unresolved", 2), []string{"l", "ok"}, IncompleteMembersOmitted)
	expect("LeafGen", x.param("unresolved", 3), []string{"l", "m"}, IncompleteMembersOmitted)
	expect("LeafInter", x.param("unresolved", 4), []string{"l", "o", "ok"}, IncompleteMembersOmitted)
}

// 14. Ambient module declarations are classified by their containing file,
// and a dependency link to a workspace package is classified by its target.
func TestTypeFactsNamedMembersOwnership(t *testing.T) {
	const block = "declare module \"amb-mod\" { export interface Thing { name: string } }\n"
	const use = "import type { Thing } from \"amb-mod\";\nexport function f(x: Thing): void {}\n"
	dependency := newTypeIndex(t, buildTestSnapshot(t, map[string]string{
		"node_modules/amb/package.json": `{"name":"amb","version":"1.0.0","types":"index.d.ts"}`,
		"node_modules/amb/index.d.ts":   block,
		"src/use.ts":                    "import \"amb\";\n" + use,
	}))
	if thing := dependency.param("f", 0); !slices.Equal(thing.Incomplete, []string{IncompleteExternalMembers}) || len(thing.Props) != 0 {
		t.Errorf("dependency ambient module %+v", thing)
	}
	workspace := newTypeIndex(t, buildTestSnapshot(t, map[string]string{
		"src/amb.ts": block,
		"src/use.ts": use,
	}))
	if thing := workspace.param("f", 0); !slices.Equal(thing.Incomplete, []string{IncompleteMembersOmitted}) || len(thing.Props) != 0 {
		t.Errorf("workspace ambient module %+v", thing)
	}

	for _, preserve := range []bool{false, true} {
		root := t.TempDir()
		config := strings.Replace(strictConfig, `"strict": true,`, fmt.Sprintf(`"strict": true, "preserveSymlinks": %t,`, preserve), 1)
		paths := writeWorkspace(t, root, map[string]string{
			"tsconfig.json":                config,
			"packages/shared/package.json": `{"name":"@ws/shared","version":"1.0.0","types":"src/index.ts"}`,
			"packages/shared/src/index.ts": "export interface Shared { name: string }\n",
			"src/use.ts": "import type { Shared as Linked } from \"@ws/shared\";\nimport type { Shared } from \"../packages/shared/src/index\";\n" +
				"export function linked(x: Linked): void {}\nexport function physical(x: Shared): void {}\n",
		})
		if err := os.MkdirAll(filepath.Join(root, "node_modules/@ws"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, "packages/shared"), filepath.Join(root, "node_modules/@ws/shared")); err != nil {
			t.Fatal(err)
		}
		snap, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: paths})
		if err != nil {
			t.Fatal(err)
		}
		x := newTypeIndex(t, snap)
		linked, physical := x.param("linked", 0), x.param("physical", 0)
		for _, pair := range []struct {
			name string
			typ  TypeFact
		}{{"linked", linked}, {"physical", physical}} {
			if pair.typ.Name != "Shared" || len(pair.typ.Props) != 1 || len(pair.typ.Incomplete) != 0 || pair.typ.Location == nil {
				t.Errorf("preserveSymlinks=%t %s: %+v", preserve, pair.name, pair.typ)
			}
		}
		if linked.OriginKind != OriginKindSourceFile || linked.Origin != "packages/shared/src/index.ts" ||
			linked.OriginKind != physical.OriginKind || linked.Origin != physical.Origin ||
			(linked.Location != nil && physical.Location != nil && *linked.Location != *physical.Location) {
			t.Errorf("preserveSymlinks=%t linked=%+v physical=%+v", preserve, linked, physical)
		}
		if !slices.ContainsFunc(snap.ImportEdges, func(edge ImportEdge) bool {
			return edge.Specifier == "@ws/shared" && edge.Internal && edge.ToPath == "packages/shared/src/index.ts" && edge.Package == "@ws/shared"
		}) {
			t.Errorf("preserveSymlinks=%t missing internal @ws/shared import: %+v", preserve, snap.ImportEdges)
		}
	}

	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ancestorRoot := filepath.Join(base, "node_modules", "app")
	paths := writeWorkspace(t, ancestorRoot, map[string]string{
		"tsconfig.json": strictConfig,
		"src/a.ts":      "export interface Local { name: string }\n",
		"src/use.ts":    "import type { Local } from \"./a\";\nexport function local(x: Local): void {}\n",
	})
	snap, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: ancestorRoot, Files: paths})
	if err != nil {
		t.Fatal(err)
	}
	if local := newTypeIndex(t, snap).param("local", 0); local.OriginKind != OriginKindSourceFile || local.Origin != "src/a.ts" || local.Location == nil {
		t.Errorf("ancestor node_modules local type: %+v", local)
	}
	if !slices.ContainsFunc(snap.ImportEdges, func(edge ImportEdge) bool {
		return edge.Specifier == "./a" && edge.Internal && edge.ToPath == "src/a.ts" && edge.Package == ""
	}) {
		t.Errorf("ancestor node_modules ./a import: %+v", snap.ImportEdges)
	}
}

// 8. A reference specialized with a this argument is not expanded, even
// though it has the ID of the declared class.
func TestThisArgumentReferencesAreNotExpanded(t *testing.T) {
	root := t.TempDir()
	files := writeWorkspace(t, root, map[string]string{
		"tsconfig.json": strictConfig,
		"src/base.ts":   "export class Base { value = 1; }\nexport class Other { other = 1; }\nexport function f<T extends Base & Other, U extends Base & Other>(t: T, u: U) {}\n",
	})
	host := compiler.NewCompilerHost(bundled.WrapFS(osvfs.FS()), bundled.LibPath(), nil, nil, nil)
	plan, err := planOrdinary(context.Background(), host, root, files, nil, false, false, newConfigCache(host), &extractTiming{})
	if err != nil {
		t.Fatal(err)
	}
	owner := plan.owners[filepath.ToSlash(files[0])]
	if owner == nil {
		t.Fatalf("no owner for %s: %+v", files[0], plan.owners)
	}
	program := owner.prepared.program
	typeChecker, done := program.GetTypeChecker(context.Background())
	defer done()
	file := program.GetSourceFile(tspath.RootedFilePathFromAbsolute(filepath.ToSlash(files[0])))
	declared := func(index int) *checker.Type {
		return typeChecker.GetDeclaredTypeOfSymbol(file.Statements.Nodes[index].Symbol())
	}
	ex := &extractor{
		workspaceRoot: root, host: host, program: program, checker: typeChecker,
		typeIDs: make(map[*checker.Type]string), typeKeys: make(map[typeKeyAt]typeKeyResult),
		typeShapes: make(map[*checker.Type]*typeShape), typeTruncated: make(map[*checker.Type]struct{}),
	}
	base := declared(0)
	// The apparent type of T is Base<T> & Other<T>, with T as the this argument.
	reference := func(index int) *checker.Type {
		parameter := file.Statements.Nodes[2].Parameters()[index]
		apparent := typeChecker.GetApparentType(typeChecker.GetTypeOfSymbol(parameter.Symbol()))
		for _, member := range apparent.Types() {
			if member.Target() == base {
				return member
			}
		}
		t.Fatalf("no Base reference in %s", typeChecker.TypeToString(apparent))
		return nil
	}
	one, two := reference(0), reference(1)
	if one == base || two == base || one == two {
		t.Fatal("fixture did not produce two this-argument references to Base")
	}
	if shape := ex.typeShapeOf(base); len(shape.props) != 1 || len(shape.incomplete) != 0 {
		t.Fatalf("declared Base %+v", shape)
	}
	for _, reference := range []*checker.Type{one, two} {
		if ex.typeID(reference) != ex.typeID(base) {
			t.Fatal("a this-argument reference has its own ID")
		}
		if shape := ex.typeShapeOf(reference); len(shape.props) != 0 || !slices.Equal(shape.incomplete, []string{IncompleteMembersOmitted}) {
			t.Errorf("this-argument reference %+v", shape)
		}
	}
}

// Observations of one class that inherit different properties conflict.
func TestTypeFactsNamedMembersConflict(t *testing.T) {
	build := func(groups ...string) typeIndex {
		files := map[string]string{
			"shared/model.ts": "export class Base { id = \"\"; }\nexport class Derived extends Base {}\n",
			"a/augment.ts":    "declare module \"../shared/model\" { interface Base { extra: string } }\nexport {};\n",
		}
		var references []string
		for _, group := range groups {
			files[group+"/tsconfig.json"] = `{"compilerOptions": {"strict": true}, "include": ["**/*.ts", "../shared/**/*.ts"]}`
			files[group+"/use.ts"] = "import type { Derived } from \"../shared/model\";\nexport function " + group + "(x: Derived): void {}\n"
			references = append(references, `{"path": "./`+group+`"}`)
		}
		files["tsconfig.json"] = `{"files": [], "references": [` + strings.Join(references, ", ") + `]}`
		root := t.TempDir()
		snap, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: writeWorkspace(t, root, files)})
		if err != nil {
			t.Fatal(err)
		}
		return newTypeIndex(t, snap)
	}
	propNames := func(item TypeFact) []string {
		var names []string
		for _, prop := range item.Props {
			names = append(names, prop.Name)
		}
		return names
	}
	augmented, plain := build("a").param("a", 0), build("b").param("b", 0)
	if augmented.ID != plain.ID || !slices.Equal(propNames(augmented), []string{"extra", "id"}) || !slices.Equal(propNames(plain), []string{"id"}) {
		t.Fatalf("Derived alone: augmented %+v plain %+v", augmented, plain)
	}
	both := build("a", "b").param("a", 0)
	if both.ID != plain.ID || len(both.Props) != 0 || !slices.Equal(both.Incomplete, []string{IncompleteConflict}) {
		t.Fatalf("Derived in both groups %+v", both)
	}
}

// A conflicted type has no structure, but a type that only one of its
// observations reaches is still kept with its own facts.
func TestTypeFactsKeepChildrenOfConflictedTypes(t *testing.T) {
	build := func(first, second string) *Snapshot {
		files := map[string]string{
			"shared/model.ts": "export interface Base { id: string }\nexport interface Model extends Base {}\n",
			"tsconfig.json":   `{"files": [], "references": [{"path": "./` + first + `"}, {"path": "./` + second + `"}]}`,
		}
		for group, prop := range map[string]string{first: "onlyA", second: "onlyB"} {
			files[group+"/tsconfig.json"] = `{"compilerOptions": {"strict": true}, "include": ["**/*.ts", "../shared/**/*.ts"]}`
			files[group+"/augment.ts"] = "declare module \"../shared/model\" { interface Base { " + prop + ": { " + prop + "Value: number } } }\nexport {};\n"
			files[group+"/use.ts"] = "import type { Model } from \"../shared/model\";\nexport function use_" + group + "(x: Model): void {}\n"
		}
		root := t.TempDir()
		snap, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: writeWorkspace(t, root, files), TsconfigFiles: true})
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}
	snap := build("a", "b")
	x := newTypeIndex(t, snap)
	model := x.param("use_a", 0)
	if model.Name != "Model" || len(model.Props) != 0 || !slices.Equal(model.Incomplete, []string{IncompleteConflict}) {
		t.Fatalf("Model %+v", model)
	}
	for _, name := range []string{"onlyAValue", "onlyBValue"} {
		index := slices.IndexFunc(snap.Types, func(item TypeFact) bool {
			return len(item.Props) == 1 && item.Props[0].Name == name
		})
		if index < 0 {
			t.Fatalf("no type with the property %s below the conflicted Model", name)
		}
		x.get(snap.Types[index].Props[0].Type)
	}
	if reversed := build("b", "a"); !reflect.DeepEqual(snap.Types, reversed.Types) {
		t.Fatalf("the group order changed the type facts:\n%+v\n%+v", snap.Types, reversed.Types)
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

func TestOutsideWorkspacePathsStayRelative(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeWorkspace(t, base, map[string]string{
		"shared/thing.ts":     "export interface OutsideType { a: number }\nexport function outsideFn(): OutsideType { return { a: 1 }; }\n",
		"shared/ambient.d.ts": "declare module \"outside-ambient\" { export const x: number; }\n",
	})
	root := filepath.Join(base, "app")
	writeWorkspace(t, root, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"strict":true,"module":"preserve","moduleResolution":"bundler"},"include":["src","../shared/ambient.d.ts"]}`,
		"src/main.ts":   "import { outsideFn, type OutsideType } from \"../../shared/thing\";\nimport { x } from \"outside-ambient\";\nexport function use(t: OutsideType): number { return outsideFn().a + x + t.a; }\n",
	})
	snap, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{
		WorkspaceRoot: root,
		Files:         []string{filepath.Join(root, "src/main.ts")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(snap.ExternalCalls, func(call ExternalCall) bool {
		return call.OriginKind == OriginKindDeclarationFile && call.Module == "../shared/thing.ts" && call.Name == "outsideFn"
	}) {
		t.Errorf("external call did not keep relative path: %+v", snap.ExternalCalls)
	}
	if typ := newTypeIndex(t, snap).param("use", 0); typ.OriginKind != OriginKindDeclarationFile || typ.Origin != "../shared/thing.ts" {
		t.Errorf("outside type did not keep relative path: %+v", typ)
	}
	if !slices.ContainsFunc(snap.ImportEdges, func(edge ImportEdge) bool {
		return edge.AmbientModule == "outside-ambient" && slices.Equal(edge.AmbientOrigins, []AmbientImportOrigin{{OriginKindDeclarationFile, "../shared/ambient.d.ts"}})
	}) {
		t.Errorf("ambient import origin did not keep relative path: %+v", snap.ImportEdges)
	}
	if !slices.ContainsFunc(snap.Declarations, func(decl DeclarationFact) bool {
		return decl.Name == "outsideFn" && decl.OriginKind == OriginKindDeclarationFile && decl.Origin == "../shared/thing.ts"
	}) {
		t.Errorf("declaration origin did not keep relative path: %+v", snap.Declarations)
	}
}

func TestCaseInsensitiveOwnershipMatching(t *testing.T) {
	if rest, ok := trimRoot("/work/MixedApp", "/work/mixedapp/packages/shared/src/index.ts", tspath.CaseInsensitive); !ok || rest != "/packages/shared/src/index.ts" {
		t.Errorf("case-insensitive trimRoot = (%q, %t), want (/packages/shared/src/index.ts, true)", rest, ok)
	}
	if _, ok := trimRoot("/work/MixedApp", "/work/mixedapp/packages/shared/src/index.ts", tspath.CaseSensitive); ok {
		t.Errorf("case-sensitive trimRoot unexpectedly matched differing case")
	}
	if !hasNodeModulesSegment("/Node_Modules/dep/index.ts", tspath.CaseInsensitive) {
		t.Errorf("case-insensitive hasNodeModulesSegment missed /Node_Modules/")
	}
	if hasNodeModulesSegment("/Node_Modules/dep/index.ts", tspath.CaseSensitive) {
		t.Errorf("case-sensitive hasNodeModulesSegment matched /Node_Modules/")
	}
	if pkg, ok := packageNameFromNodeModulesPath("/Node_Modules/dep/index.ts", false, tspath.CaseInsensitive); !ok || pkg != "dep" {
		t.Errorf("case-insensitive packageNameFromNodeModulesPath = (%q, %t), want (dep, true)", pkg, ok)
	}

	if !osvfs.FS().CaseSensitivity().IsCaseInsensitive() {
		return
	}

	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "MixedApp")
	paths := writeWorkspace(t, root, map[string]string{
		"tsconfig.json":                `{"compilerOptions":{"strict":true,"module":"preserve","moduleResolution":"bundler","preserveSymlinks":true},"include":["src","packages/shared/src"]}`,
		"packages/shared/package.json": `{"name":"@ws/shared","types":"src/index.ts"}`,
		"packages/shared/src/index.ts": "export interface Shared { value: string }\n",
		"Node_Modules/dep/index.ts":    "export interface DepType { x: number }\n",
		"src/main.ts":                  "import type { Shared } from \"@ws/shared\";\nimport type { DepType } from \"../Node_Modules/dep/index\";\nexport function f(s: Shared, d: DepType): void {}\n",
	})
	if err := os.MkdirAll(filepath.Join(root, "node_modules/@ws"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "mixedapp", "packages", "shared"), filepath.Join(root, "node_modules/@ws/shared")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	var primary []string
	for _, p := range paths {
		if !strings.Contains(filepath.ToSlash(p), "/Node_Modules/") {
			primary = append(primary, p)
		}
	}
	snap, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: primary})
	if err != nil {
		t.Fatal(err)
	}
	x := newTypeIndex(t, snap)
	if shared := x.param("f", 0); shared.OriginKind != OriginKindSourceFile || shared.Origin != "packages/shared/src/index.ts" || len(shared.Props) != 1 || len(shared.Incomplete) != 0 {
		t.Errorf("case-mismatched workspace symlink type: %+v", shared)
	}
	if !slices.ContainsFunc(snap.ImportEdges, func(edge ImportEdge) bool {
		return edge.Specifier == "@ws/shared" && edge.Internal && edge.ToPath == "packages/shared/src/index.ts" && edge.Package == "@ws/shared"
	}) {
		t.Errorf("case-mismatched workspace symlink import: %+v", snap.ImportEdges)
	}
	if dep := x.param("f", 1); dep.OriginKind != OriginKindPackage || dep.Origin != "dep" || len(dep.Props) != 0 || !slices.Equal(dep.Incomplete, []string{IncompleteExternalMembers}) {
		t.Errorf("capitalized Node_Modules type: %+v", dep)
	}
	if !slices.ContainsFunc(snap.ImportEdges, func(edge ImportEdge) bool {
		return edge.Specifier == "../Node_Modules/dep/index" && !edge.Internal && edge.Package == "dep"
	}) {
		t.Errorf("capitalized Node_Modules import: %+v", snap.ImportEdges)
	}
}

func TestRecursiveGenericFunctorTerminates(t *testing.T) {
	snap := buildTestSnapshot(t, map[string]string{
		"src/functor.ts": `export type Functor<A> = {
	"fantasy-land/map"<B>(fn: (a: A) => B): Functor<B>;
};
export function use(f: Functor<string>): void {}
`,
	})
	x := newTypeIndex(t, snap)
	functor := x.param("use", 0)
	if !functor.Named || functor.Name != "Functor" || len(functor.Args) != 1 || x.get(functor.Args[0]).Kind != TypeKindString {
		t.Fatalf("Functor<string> = %+v", functor)
	}
	if len(functor.Props) != 1 || functor.Props[0].Name != "fantasy-land/map" {
		t.Fatalf("Functor<string> props = %+v", functor.Props)
	}
	mapFn := x.get(functor.Props[0].Type)
	functorB := x.get(mapFn.SigReturns)
	if !functorB.Named || functorB.Name != "Functor" || len(functorB.Args) != 1 || x.get(functorB.Args[0]).Kind != TypeKindTypeParam {
		t.Fatalf("Functor<B> = %+v", functorB)
	}
	if len(functorB.Props) != 1 || functorB.Props[0].Name != "fantasy-land/map" {
		t.Fatalf("Functor<B> props = %+v", functorB.Props)
	}
	if got := x.get(functorB.Props[0].Type).SigReturns; got != functorB.ID {
		t.Fatalf("nested Functor<B> ID = %s, want %s", got, functorB.ID)
	}
}

func TestTypeFactsUnresolvedErrorTypes(t *testing.T) {
	snap := buildTestSnapshot(t, map[string]string{
		"src/unresolved.ts": `export interface Base<T> { v: T }
export interface Sub extends Base<Missing> { s: string }
export type Broken = { x: Missing };
export function withMissing(x: Missing): Missing { return x; }
export function withAny(x: any): any { return x; }
export function use(a: Broken, b: Sub): void {}
`,
	})
	x := newTypeIndex(t, snap)
	missingParam := x.param("withMissing", 0)
	missingReturn := x.returns("withMissing")
	anyParam := x.param("withAny", 0)
	if missingParam.Kind != TypeKindOther || !slices.Equal(missingParam.Incomplete, []string{IncompleteUnresolved}) || missingParam.Display != "unresolved" {
		t.Fatalf("withMissing param = %+v", missingParam)
	}
	if missingReturn.ID != missingParam.ID || missingParam.ID == anyParam.ID || anyParam.Kind != TypeKindAny {
		t.Fatalf("missing=%+v return=%+v any=%+v", missingParam, missingReturn, anyParam)
	}
	for index, label := range []string{"Broken", "Sub"} {
		param := x.param("use", index)
		if !x.reachesUnresolved(param.ID) {
			t.Errorf("%s does not reach /unresolved: %+v", label, param)
		}
	}
}

func TestTypeFactsMappedUnresolvedBaseAndExtendsNull(t *testing.T) {
	snap := buildTestSnapshot(t, map[string]string{
		"src/bases.ts": `export interface BadBase extends MissingBase { bad: string }
export interface SubOmit extends Omit<BadBase, "bad"> { x: string }
export interface SubReadonly extends Readonly<BadBase> { x: string }
export interface SubPartial extends Partial<BadBase> { x: string }
export type OmitAlias = Omit<BadBase, "bad">;
export interface SubOmitAlias extends OmitAlias { x: string }
export type InlineMapped = { [K in keyof BadBase]: BadBase[K] };
export interface SubInlineMapped extends InlineMapped { x: string }
export interface GoodBase { ok: string }
export interface SubGoodOmit extends Omit<GoodBase, "ok"> { x: string }
export interface CycA extends Readonly<CycB> { a: string }
export interface CycB extends CycA { b: string }
export interface CycBadA extends Readonly<CycBadB>, BadBase { a: string }
export interface CycBadB extends CycBadA { b: string }
export class ExtNull extends null { ok = 1; }
export class ExtNullParen extends (null) { ok = 1; }
export class SubExtNull extends ExtNull { y = 2; }
export interface MergedDup extends GoodBase { x: number }
export interface MergedDup extends GoodBase { y: string }
export function use(
	a: SubOmit,
	b: SubReadonly,
	c: SubPartial,
	d: SubOmitAlias,
	e: SubInlineMapped,
	f: SubGoodOmit,
	g: CycA,
	h: CycB,
	i: CycBadA,
	j: CycBadB,
	k: ExtNull,
	l: ExtNullParen,
	m: SubExtNull,
	n: MergedDup
): void {}
`,
	})
	x := newTypeIndex(t, snap)
	expect := func(label string, index int, props []string, incomplete ...string) {
		t.Helper()
		item := x.param("use", index)
		var got []string
		for _, prop := range item.Props {
			got = append(got, prop.Name)
		}
		if !slices.Equal(got, props) || !slices.Equal(item.Incomplete, incomplete) {
			t.Errorf("%s: props %v incomplete %v, want %v %v: %+v", label, got, item.Incomplete, props, incomplete, item)
		}
	}
	expect("SubOmit", 0, []string{"x"}, IncompleteMembersOmitted)
	expect("SubReadonly", 1, []string{"bad", "x"}, IncompleteMembersOmitted)
	expect("SubPartial", 2, []string{"bad", "x"}, IncompleteMembersOmitted)
	expect("SubOmitAlias", 3, []string{"x"}, IncompleteMembersOmitted)
	expect("SubInlineMapped", 4, []string{"bad", "x"}, IncompleteMembersOmitted)
	expect("SubGoodOmit", 5, []string{"x"})
	expect("CycA", 6, []string{"a", "b"})
	expect("CycB", 7, []string{"a", "b"})
	for _, tc := range []struct {
		label string
		index int
	}{{"CycBadA", 8}, {"CycBadB", 9}} {
		if item := x.param("use", tc.index); !slices.Equal(item.Incomplete, []string{IncompleteMembersOmitted}) {
			t.Errorf("%s: incomplete %v, want [%s]: %+v", tc.label, item.Incomplete, IncompleteMembersOmitted, item)
		}
	}
	expect("ExtNull", 10, []string{"ok"})
	expect("ExtNullParen", 11, []string{"ok"})
	expect("SubExtNull", 12, []string{"ok", "y"})
	expect("MergedDup", 13, []string{"ok", "x", "y"})
}
func TestSameIDDistinctPointersOrderIndependent(t *testing.T) {
	const header = `type Wrap<F> = { ctx: ThisParameterType<F> };
type Outer<F> = { w: Wrap<F> };
type Inspect<F> = { result: F extends (x: unknown) => x is string ? { left: number } : { right: boolean } };
`
	const first = `export function outerA(p: Outer<(this: { a: number }, x: string) => void>): void {}
export function cbA(p: { cb: (alpha: string) => void }): void {}
export function inspectA(p: Inspect<(x: unknown) => x is string>): void {}
`
	const second = `export function outerB(p: Outer<(this: { b: boolean }, x: string) => void>): void {}
export function cbB(p: { cb: (beta: string) => void }): void {}
export function inspectB(p: Inspect<(x: unknown) => boolean>): void {}
`
	forward := buildTestSnapshot(t, map[string]string{"src/same_id.ts": header + first + second})
	reversed := buildTestSnapshot(t, map[string]string{"src/same_id.ts": header + second + first})

	if !reflect.DeepEqual(forward.Types, reversed.Types) {
		t.Fatalf("declaration order changed type facts:\nforward=%+v\nreversed=%+v", forward.Types, reversed.Types)
	}

	x := newTypeIndex(t, forward)

	outer := x.param("outerA", 0)
	if len(outer.Props) != 1 || outer.Props[0].Name != "w" {
		t.Fatalf("Outer props = %+v", outer.Props)
	}
	wrap := x.get(outer.Props[0].Type)
	if len(wrap.Props) != 0 || !slices.Equal(wrap.Incomplete, []string{IncompleteConflict}) {
		t.Fatalf("nested Wrap = %+v, want /conflict with no props", wrap)
	}

	cbHolder := x.param("cbA", 0)
	if len(cbHolder.Props) != 1 || cbHolder.Props[0].Name != "cb" {
		t.Fatalf("cbHolder props = %+v", cbHolder.Props)
	}
	if got := x.get(cbHolder.Props[0].Type).Display; got != "(alpha: string) => void" {
		t.Fatalf("merged child display = %q, want %q", got, "(alpha: string) => void")
	}

	inspect := x.param("inspectA", 0)
	if len(inspect.Props) != 0 || !slices.Equal(inspect.Incomplete, []string{IncompleteConflict}) {
		t.Fatalf("Inspect = %+v, want /conflict with no props", inspect)
	}
	for _, propName := range []string{"a", "b", "left", "right"} {
		if !slices.ContainsFunc(forward.Types, func(item TypeFact) bool {
			return len(item.Props) == 1 && item.Props[0].Name == propName
		}) {
			t.Fatalf("missing child object type with property %q", propName)
		}
	}

	const outerA = `Outer<(this: { a: number }, x: string) => void>`
	const outerB = `Outer<(this: { b: boolean }, x: string) => void>`
	tupleForward := buildTestSnapshot(t, map[string]string{
		"src/same_id.ts": header + "export function both(p: [ " + outerA + ", " + outerB + " ]): void {}\n",
	})
	tupleReversed := buildTestSnapshot(t, map[string]string{
		"src/same_id.ts": header + "export function both(p: [ " + outerB + ", " + outerA + " ]): void {}\n",
	})
	tx := newTypeIndex(t, tupleForward)
	tuple := tx.param("both", 0)
	if len(tuple.Args) != 2 || tuple.Args[0] != tuple.Args[1] {
		t.Fatalf("both tuple args = %+v, want two identical Outer IDs", tuple.Args)
	}
	tupleOuter := tx.get(tuple.Args[0])
	if len(tupleOuter.Props) != 1 || tupleOuter.Props[0].Name != "w" {
		t.Fatalf("tuple Outer props = %+v", tupleOuter.Props)
	}
	tupleWrap := tx.get(tupleOuter.Props[0].Type)
	if len(tupleWrap.Props) != 0 || !slices.Equal(tupleWrap.Incomplete, []string{IncompleteConflict}) {
		t.Fatalf("tuple nested Wrap = %+v, want /conflict with no props", tupleWrap)
	}
	var bothFnID string
	for _, item := range tupleForward.Types {
		if item.Kind == TypeKindFunction && len(item.SigParams) == 1 && item.SigParams[0] == tuple.ID {
			bothFnID = item.ID
			break
		}
	}
	if len(tupleForward.Types) != len(tupleReversed.Types) {
		t.Fatalf("tuple element order changed type count: forward=%d reversed=%d", len(tupleForward.Types), len(tupleReversed.Types))
	}
	for i := range tupleForward.Types {
		fwd, rev := tupleForward.Types[i], tupleReversed.Types[i]
		// The tuple and both-function display strings reflect source element order;
		// every structural field and every nested type fact must be identical.
		if fwd.ID == tuple.ID || fwd.ID == bothFnID {
			if !sameStructure(fwd, rev) || !reflect.DeepEqual(fwd.Location, rev.Location) || fwd.Description != rev.Description {
				t.Fatalf("tuple element order changed structure of %s:\nforward=%+v\nreversed=%+v", fwd.ID, fwd, rev)
			}
			continue
		}
		if !reflect.DeepEqual(fwd, rev) {
			t.Fatalf("tuple element order changed nested type %s:\nforward=%+v\nreversed=%+v", fwd.ID, fwd, rev)
		}
	}

	const nodeHeader = `type Wrap<F> = { ctx: ThisParameterType<F> };
declare const nb: Node<(this: { b: boolean }, x: string) => void>;
type Node<F> = { w: Wrap<F>; next?: typeof nb };
`
	const nodeA = `Node<(this: { a: number }, x: string) => void>`
	const nodeB = `typeof nb`
	nodeForward := buildTestSnapshot(t, map[string]string{
		"src/same_id.ts": nodeHeader + "export function both(p: [" + nodeA + ", " + nodeB + "]): void {}\n",
	})
	nodeReversed := buildTestSnapshot(t, map[string]string{
		"src/same_id.ts": nodeHeader + "export function both(p: [" + nodeB + ", " + nodeA + "]): void {}\n",
	})
	nx := newTypeIndex(t, nodeForward)
	nodeTuple := nx.param("both", 0)
	if len(nodeTuple.Args) != 2 || nodeTuple.Args[0] != nodeTuple.Args[1] {
		t.Fatalf("node tuple args = %+v, want two identical Node IDs", nodeTuple.Args)
	}
	nodeType := nx.get(nodeTuple.Args[0])
	wIdx := slices.IndexFunc(nodeType.Props, func(p TypeProp) bool { return p.Name == "w" })
	if wIdx < 0 {
		t.Fatalf("Node props = %+v, want property w", nodeType.Props)
	}
	nodeWrap := nx.get(nodeType.Props[wIdx].Type)
	if len(nodeWrap.Props) != 0 || !slices.Equal(nodeWrap.Incomplete, []string{IncompleteConflict}) {
		t.Fatalf("node nested Wrap = %+v, want /conflict with no props", nodeWrap)
	}
	for _, propName := range []string{"a", "b"} {
		if !slices.ContainsFunc(nodeForward.Types, func(item TypeFact) bool {
			return len(item.Props) == 1 && item.Props[0].Name == propName
		}) {
			t.Fatalf("node forward missing child object type with property %q", propName)
		}
	}
	var nodeBothFnID string
	for _, item := range nodeForward.Types {
		if item.Kind == TypeKindFunction && len(item.SigParams) == 1 && item.SigParams[0] == nodeTuple.ID {
			nodeBothFnID = item.ID
			break
		}
	}
	if len(nodeForward.Types) != len(nodeReversed.Types) {
		t.Fatalf("node tuple order changed type count: forward=%d reversed=%d", len(nodeForward.Types), len(nodeReversed.Types))
	}
	for i := range nodeForward.Types {
		fwd, rev := nodeForward.Types[i], nodeReversed.Types[i]
		if fwd.ID == nodeTuple.ID || fwd.ID == nodeBothFnID {
			if !sameStructure(fwd, rev) || !reflect.DeepEqual(fwd.Location, rev.Location) || fwd.Description != rev.Description {
				t.Fatalf("node tuple order changed structure of %s:\nforward=%+v\nreversed=%+v", fwd.ID, fwd, rev)
			}
			continue
		}
		if !reflect.DeepEqual(fwd, rev) {
			t.Fatalf("node tuple order changed nested type %s:\nforward=%+v\nreversed=%+v", fwd.ID, fwd, rev)
		}
	}
}

func TestMappedProperties(t *testing.T) {
	keys := make([]string, 129)
	for i := range keys {
		keys[i] = fmt.Sprint(i)
	}
	snap := buildTestSnapshot(t, map[string]string{
		"node_modules/dep/index.d.ts": `export type Opt<T> = { [K in keyof T]?: T[K] }`,
		"src/a.ts": `
import type { Opt } from "dep"
interface Bad extends Missing { save: string }
type A = { readonly save: () => void }
type Maybe<T> = { [K in keyof T]?: T[K] }
export function f<T>(
  partial: Partial<A>, custom: Maybe<A>, picked: Pick<Partial<A>, "save">,
  required: Required<Maybe<A>>, plain: Pick<A, "save">,
  deferred: Maybe<T>, open: Record<string, string>, missing: Partial<Missing>,
  renamed: { [K in keyof A as "x"]: number }, generic: Record<"x", T>,
  large: Partial<Record<` + strings.Join(keys, " | ") + `, boolean>>,
  indirect: Record<keyof Bad, number>, broken: Partial<Bad>, dependency: Opt<A>
) {}
`})
	x := newTypeIndex(t, snap)
	for i, optional := range []bool{true, true, true, false, false} {
		a := x.param("f", i)
		if len(a.Incomplete) > 0 || len(a.Props) != 1 || a.Props[0].Name != "save" || a.Props[0].Optional != optional || !a.Props[0].Readonly || x.types[a.Props[0].Type].Kind != TypeKindFunction {
			t.Errorf("%d %+v", i, a)
		}
	}
	for i, reason := range []string{
		IncompleteUnsupported, IncompleteUnsupported, IncompleteUnresolved, IncompleteUnsupported, IncompleteUnsupported, IncompleteTruncated,
		IncompleteUnsupported, IncompleteUnsupported, IncompleteUnsupported,
	} {
		a := x.param("f", i+5)
		if a.Kind != TypeKindOther || len(a.Props) != 0 || !slices.Equal(a.Incomplete, []string{reason}) {
			t.Errorf("%d %+v", i+5, a)
		}
	}
}

func TestIndexSignatureBoundaries(t *testing.T) {
	x := newTypeIndex(t, buildTestSnapshot(t, map[string]string{
		"src/index.ts": `
interface Brand { readonly token: string }
interface Generic<T> { [key: string]: Brand | T }
export function generic(input: Generic<string>) {}
export function mapped(input: { [K in string]: Brand }) {}
export function finite(input: { [K in "a" | "b"]: Brand }) {}
export function mappedAny(input: { [K in string]: any }) {}
export function construct(input: { new(): Brand; [key: string]: Brand }) {}
export function multiple(input: { [key: string]: Brand; [key: number]: Brand }) {}
`,
	}))
	for name, reason := range map[string]string{
		"generic":   IncompleteMembersOmitted,
		"mapped":    IncompleteUnsupported,
		"finite":    IncompleteUnsupported,
		"mappedAny": IncompleteUnsupported,
	} {
		got := x.param(name, 0)
		if len(got.Indexes) != 0 || !slices.Equal(got.Incomplete, []string{reason}) {
			t.Errorf("%s: want no index rows and /%s, got %+v", name, reason, got)
		}
	}
	ctor := x.param("construct", 0)
	if len(ctor.Indexes) != 1 || !slices.Equal(ctor.Incomplete, []string{IncompleteSignatures}) {
		t.Errorf("index with omitted constructor: %+v", ctor)
	}
	multi := x.param("multiple", 0)
	if len(multi.Incomplete) != 0 || len(multi.Indexes) != 2 || multi.Indexes[0].Key >= multi.Indexes[1].Key {
		t.Fatalf("expected two ordered index signatures: %+v", multi)
	}
	for _, idx := range multi.Indexes {
		if x.get(idx.Value).Name != "Brand" {
			t.Errorf("unexpected index value: %+v", x.get(idx.Value))
		}
	}
}

package lintaiapi

import (
	"context"
	"slices"
	"testing"
)

func TestTypeAssertions(t *testing.T) {
	root := t.TempDir()
	files := writeWorkspace(t, root, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"strict":true,"allowJs":true,"module":"preserve","moduleResolution":"bundler","noEmit":true},"include":["src"]}`,
		"node_modules/semantic-values/package.json": `{"name":"semantic-values","types":"index.d.ts"}`,
		"node_modules/semantic-values/index.d.ts": `declare const nominal: unique symbol;
type Nominal<T, Id, Kind extends string> = { readonly [nominal]: { readonly value: T; readonly id: Id; readonly kind: Kind } };
type ReadonlyData<T> = T extends object ? { readonly [K in keyof T]: ReadonlyData<T[K]> } : T;
export type Brand<T, Id> = ReadonlyData<T> & Nominal<T, Id, "brand">;
export type Mint<T, Id> = Nominal<T, Id, "mint">;
`,
		"src/types.ts": `export interface User { id: string }
export interface Box<T> { value: T }
export type UserId = string & { readonly userId: true };
`,
		"src/forms.ts": `import type { User } from "./types";
declare const x: unknown;
declare const a: { b?: string } | undefined;
const asForm = x as User;
const angleForm = <User>x;
const nonNullForm = a!;
const chainForm = a?.b!;
const satisfiesForm = { id: "u" } satisfies User;
const tuple = [1, 2] as const;
const object = <const>{ a: 1 };
`,
		"src/legacy.js": `function f() { return "s"; }
export function legacy(input) {
  const typed = /** @type {string} */ (input);
  /** @satisfies {{ id: string }} */
  const checked = { id: "j" };
  /** @type {string} */
  const annotated = input;
  const frozen = /** @type {const} */ ([1]);
  const nested = /** @type {string} */ (/** @type {unknown} */ (input));
  const twice = /** @type {string} @type {number} */ (input);
  const called = /** @type {string} */ (f());
  const stacked = /** @type {string} @type {number} */ (/** @type {unknown} */ (input));
  /** @type {string} */
  return input;
}
`,
		"src/unresolved.ts": `import type { Box, User } from "./types";
declare const x: unknown;
declare const boxOfMissing: Box<Missing>;
const anyCast = x as any;
const missing = x as Missing;
const partial = x as Box<Missing>;
const indexed = x as Box<User["missing"]>;
const missingSource = missingName as User;
const missingNonNull = missingName!;
const partialSource = boxOfMissing as User;
`,
		"src/nesting.ts": `import type { User } from "./types";
declare const x: string | undefined;
declare function f(value: string): unknown;
const double = 'a' as unknown as User;
const paren = (x as unknown) as User;
const angle = <User><unknown>x;
const nonNullAs = x! as string;
const satisfiedAs = (x satisfies string | undefined | null) as string;
const call = f(x as string) as number;
`,
		"src/owners.ts": `declare const x: unknown;
export const moduleLevel = x as string;
export function inFunction() { return x as string; }
export class Holder { field = x as string; }
`,
		"src/join.ts": `import type { UserId } from "./types";
import type { Brand } from "semantic-values";
declare const userIdIdentity: unique symbol;
type SemanticUserId = Brand<string, typeof userIdIdentity>;
const joined = "u" as UserId;
const rooted = 1 as unknown as { onlyAssertionsReachThis: true };
const branded = 'usr_a1' as SemanticUserId;
`,
	})
	snap, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: files, TsconfigFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	types := newTypeIndex(t, snap)
	// at returns the assertions that start on a line, outermost first.
	at := func(file string, line int) []TypeAssertion {
		t.Helper()
		var result []TypeAssertion
		for _, item := range snap.TypeAssertions {
			if item.FilePath == file && item.Range.StartLine == line {
				result = append(result, item)
			}
		}
		slices.SortFunc(result, func(a, b TypeAssertion) int {
			return (b.Range.EndLine*1000 + b.Range.EndColumn - b.Range.StartColumn) - (a.Range.EndLine*1000 + a.Range.EndColumn - a.Range.StartColumn)
		})
		return result
	}
	one := func(file string, line int) TypeAssertion {
		t.Helper()
		items := at(file, line)
		if len(items) != 1 {
			t.Fatalf("%s:%d: want one assertion, got %+v", file, line, items)
		}
		return items[0]
	}
	site := func(id string) SourceSite {
		t.Helper()
		for _, item := range snap.Sites {
			if item.ID == id {
				return item
			}
		}
		t.Fatalf("no site %s", id)
		return SourceSite{}
	}

	t.Run("forms", func(t *testing.T) {
		for _, tc := range []struct {
			file string
			line int
			form string
		}{
			{"src/forms.ts", 4, AssertionFormAs},
			{"src/forms.ts", 5, AssertionFormAngleBracket},
			{"src/forms.ts", 6, AssertionFormNonNull},
			{"src/forms.ts", 7, AssertionFormNonNull},
			{"src/forms.ts", 8, AssertionFormSatisfies},
			{"src/legacy.js", 3, AssertionFormJSDocType},
			{"src/legacy.js", 5, AssertionFormJSDocSatisfies},
			{"src/legacy.js", 14, AssertionFormJSDocType},
		} {
			if got := one(tc.file, tc.line); got.Form != tc.form || got.Const {
				t.Errorf("%s:%d: got %+v, want form %s", tc.file, tc.line, got, tc.form)
			}
		}
		if items := at("src/legacy.js", 7); len(items) != 0 {
			t.Errorf("declaration annotation is not an assertion: %+v", items)
		}
	})

	t.Run("const", func(t *testing.T) {
		for _, tc := range []struct {
			file string
			line int
			form string
		}{
			{"src/forms.ts", 9, AssertionFormAs},
			{"src/forms.ts", 10, AssertionFormAngleBracket},
			{"src/legacy.js", 8, AssertionFormJSDocType},
		} {
			got := one(tc.file, tc.line)
			if got.Form != tc.form || !got.Const || got.Target != "" || got.Source != "" || len(got.Incomplete) != 0 {
				t.Errorf("%s:%d: const assertion %+v", tc.file, tc.line, got)
			}
		}
	})

	t.Run("any versus unresolved", func(t *testing.T) {
		reachesUnresolved := func(root string) bool {
			seen := map[string]bool{}
			var visit func(id string) bool
			visit = func(id string) bool {
				if id == "" || seen[id] {
					return false
				}
				seen[id] = true
				item := types.get(id)
				if slices.Contains(item.Incomplete, IncompleteUnresolved) {
					return true
				}
				for _, child := range item.children() {
					if visit(child) {
						return true
					}
				}
				return false
			}
			return visit(root)
		}
		anyCast := one("src/unresolved.ts", 4)
		if anyCast.Target == "" || types.get(anyCast.Target).Kind != TypeKindAny || len(anyCast.Incomplete) != 0 {
			t.Errorf("x as any: %+v", anyCast)
		}
		missing := one("src/unresolved.ts", 5)
		partial := one("src/unresolved.ts", 6)
		indexed := one("src/unresolved.ts", 7)
		missingSource := one("src/unresolved.ts", 8)
		missingNonNull := one("src/unresolved.ts", 9)
		partialSource := one("src/unresolved.ts", 10)
		for _, item := range []TypeAssertion{anyCast, missing, partial, indexed, missingSource, missingNonNull, partialSource} {
			if len(item.Incomplete) != 0 {
				t.Errorf("line %d: unexpected type_assertion_incomplete: %+v", item.Range.StartLine, item)
			}
		}
		unresolvedID := missing.Target
		if unresolvedID == "" || unresolvedID == anyCast.Target {
			t.Fatalf("missing target %q vs any %q", unresolvedID, anyCast.Target)
		}
		unresolvedEntity := types.get(unresolvedID)
		if unresolvedEntity.Kind != TypeKindOther || !slices.Equal(unresolvedEntity.Incomplete, []string{IncompleteUnresolved}) || unresolvedEntity.Display != "unresolved" {
			t.Errorf("unresolved entity: %+v", unresolvedEntity)
		}
		if missingSource.Source != unresolvedID || missingNonNull.Source != unresolvedID || missingNonNull.Target != unresolvedID {
			t.Errorf("direct unresolved parts did not share entity %q: source=%+v nonNull=%+v", unresolvedID, missingSource, missingNonNull)
		}
		for label, id := range map[string]string{
			"Box<Missing>":           partial.Target,
			`Box<User["missing"]>`:   indexed.Target,
			"boxOfMissing as User":   partialSource.Source,
		} {
			if id == "" || id == unresolvedID || !reachesUnresolved(id) {
				t.Errorf("%s: id=%q does not reach /unresolved", label, id)
			}
		}
	})

	t.Run("nesting", func(t *testing.T) {
		pair := func(file string, line int) (TypeAssertion, TypeAssertion) {
			t.Helper()
			items := at(file, line)
			if len(items) != 2 || items[0].Operand != items[1].EntityID || items[1].Operand != "" {
				t.Fatalf("%s:%d: want one outer and one inner assertion: %+v", file, line, items)
			}
			return items[0], items[1]
		}
		outer, inner := pair("src/nesting.ts", 4)
		if outer.Source == "" || outer.Source != inner.Target {
			t.Errorf("double cast source %q, inner target %q", outer.Source, inner.Target)
		}
		pair("src/nesting.ts", 5)
		pair("src/nesting.ts", 6)
		if outer, inner := pair("src/nesting.ts", 7); outer.Form != AssertionFormAs || inner.Form != AssertionFormNonNull {
			t.Errorf("x! as T: %+v %+v", outer, inner)
		}
		outer, inner = pair("src/nesting.ts", 8)
		if inner.Form != AssertionFormSatisfies || outer.Source != inner.Source || outer.Source == inner.Target {
			t.Errorf("satisfies operand: outer %+v, inner %+v", outer, inner)
		}
		if outer, inner := pair("src/legacy.js", 9); inner.Form != AssertionFormJSDocType {
			t.Errorf("nested JSDoc cast: %+v %+v", outer, inner)
		}
		for _, item := range at("src/nesting.ts", 9) {
			if item.Operand != "" {
				t.Errorf("call operand is not an assertion: %+v", item)
			}
		}
		if items := at("src/nesting.ts", 9); len(items) != 2 {
			t.Errorf("f(x as A) as B: %+v", items)
		}
		if twice := one("src/legacy.js", 10); twice.Operand != "" {
			t.Errorf("JSDoc casts with one span form a self-loop: %+v", twice)
		}
		if outer, inner := pair("src/legacy.js", 12); inner.Form != AssertionFormJSDocType || outer.Operand != inner.EntityID {
			t.Errorf("stacked JSDoc casts over a cast: %+v %+v", outer, inner)
		}
	})

	t.Run("ownership", func(t *testing.T) {
		if got := site(one("src/owners.ts", 2).EntityID); got.Owner != moduleID("src/owners.ts") {
			t.Errorf("module assertion: %+v", got)
		}
		if got := site(one("src/owners.ts", 3).EntityID); got.Owner != types.fn("inFunction").SemanticKey {
			t.Errorf("function assertion: %+v", got)
		}
		if got := site(one("src/owners.ts", 4).EntityID); got.Owner != "" || got.UnsupportedReason != "instance_construction" {
			t.Errorf("field initializer assertion: %+v", got)
		}
	})

	t.Run("JSDoc site identity", func(t *testing.T) {
		cast := one("src/legacy.js", 11)
		var call *CallEdge
		for index := range snap.CallEdges {
			if snap.CallEdges[index].FromPath == "src/legacy.js" && snap.CallEdges[index].Range.StartLine == 11 {
				call = &snap.CallEdges[index]
			}
		}
		if call == nil || call.Range != cast.Range || call.SemanticKey == cast.EntityID {
			t.Fatalf("call %+v, cast %+v", call, cast)
		}
		for _, call := range snap.CallsUnresolved {
			if call.SemanticKey == cast.EntityID {
				t.Errorf("the JSDoc cast is a call site")
			}
		}
		if slices.Contains(callKeys(snap), cast.EntityID) {
			t.Errorf("the JSDoc cast is a call site")
		}
	})

	t.Run("type join", func(t *testing.T) {
		joined := one("src/join.ts", 5)
		var declared string
		for _, declaration := range snap.Declarations {
			if declaration.Name == "UserId" {
				for _, value := range declaration.Types {
					if value.Space == SpaceType {
						declared = value.Type
					}
				}
			}
		}
		if declared == "" || joined.Target != declared {
			t.Errorf("assertion target %q, declaration type %q", joined.Target, declared)
		}
	})

	t.Run("roots", func(t *testing.T) {
		outer := at("src/join.ts", 6)[0]
		if outer.Target == "" {
			t.Fatalf("no target: %+v", outer)
		}
		if got := types.get(outer.Target); len(got.Props) != 1 || got.Props[0].Name != "onlyAssertionsReachThis" {
			t.Errorf("assertion-only type: %+v", got)
		}
	})

	t.Run("brand", func(t *testing.T) {
		branded := one("src/join.ts", 7)
		seen := map[string]bool{}
		queue := []string{branded.Target}
		found := false
		for len(queue) > 0 {
			id := queue[0]
			queue = queue[1:]
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			item := types.get(id)
			if item.Named && item.Origin == "semantic-values" && item.Name == "Nominal" && item.OriginKind == "package" {
				found = true
				break
			}
			queue = append(queue, item.children()...)
		}
		if !found {
			t.Errorf("brand target does not reach Nominal: %+v", types.get(branded.Target))
		}
	})
}

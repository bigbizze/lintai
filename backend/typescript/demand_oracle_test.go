package typescript

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/bigbizze/lintai/backend"
	"github.com/bigbizze/lintai/facts"
)

// testDemandOracleFixtures checks each populated relation in isolation against
// an extraction with nil RequestedRelations, including support for every entity.
func testDemandOracleFixtures(t *testing.T) {
	root := t.TempDir()
	writeWorkspaceFile(t, root, "tsconfig.json", `{"compilerOptions":{"module":"preserve","moduleResolution":"bundler","baseUrl":".","strict":true,"verbatimModuleSyntax":true},"include":["src/**/*.ts"]}`)
	writeWorkspaceFile(t, root, "src/main.ts", `"use client";
import { helper } from "./other";
import type { Widget } from "./other";
import { type Widget as InlineWidget } from "./other";
import { readFileSync } from "node:fs";
import { accept } from "external";
import { missing } from "missing-package";
import unsupported from "../dist/unsupported";
export { helper } from "./other";
export * from "./absent";
export type Shape<T extends string> = { readonly name: T; optional?: number; callback: (x?: string, ...rest: number[]) => boolean };
export type Tuple = readonly [string, number?, ...boolean[]];
export function inspectIndex(value: { [key: string]: number }) { return value; }
export async function run<T extends string>(value: Shape<T>, tuple: Tuple, callback: () => void, maybe?: Widget, ...rest: string[]): Promise<Shape<T>> {
  Date.now();
  process.env.KEY = "value";
  const key = rest[0]; process.env[key];
  import.meta.env.MODE;
  await missing();
  helper();
  accept(helper);
  accept(callback);
  accept(() => helper());
  readFileSync("file");
  require(key);
  return value;
}
export class Container { private secret = 1; protected guarded = 2; field = missing(); handler = () => helper(); method() { return helper; } }
export function inspectContainer(value: Container) { return value; }
export const anonymous = [1].map(value => value + 1);
export function bindings(input: string, { part }: { part: string }, ...items: string[]) {
  const alias = input;
  accept(alias);
  accept(part);
  accept(absentName);
  accept(...items);
  accept`+"`tag ${input}`"+`;
  accept(import("./other"));
  accept(require("./other"));
  input = "changed";
}
export const arrowExport = (value: number) => value;
export const wrappedExport = makeHandler();
function makeHandler() { return (value: number) => value; }
export function unknown(value: MissingType): MissingType { return value; }
export function literal(value: true | "ready"): true | "ready" { return value; }
type LocalOnly = { local: boolean };
const localCast = {} as LocalOnly;
const doubleCast = "a" as unknown as Widget;
const constCast = [1] as const;
const nonNull = (localCast as LocalOnly | undefined)!;
const satisfied = { id: "x" } satisfies Widget;
const missingCast = localCast as MissingType;
export function apply(f: () => number, g?: () => number) { return f() + (g ? g() : 0); }
export function forward(f: () => number) { return apply(f, helper); }
export const bound = apply(helper);
`)
	writeWorkspaceFile(t, root, "src/other.ts", `export interface Widget { id: string }; export function helper(): number { return 1; }`)
	writeWorkspaceFile(t, root, "src/globals.d.ts", `declare var process: { env: Record<string, string> }; declare function require(value: string): any; declare module "node:fs" { export function readFileSync(path: string): string; }`)
	writeWorkspaceFile(t, root, "src/broken.ts", `export function broken( {`)
	writeWorkspaceFile(t, root, "src/assignment.ts", `const api = { member: 123 }; export = api.member;`)
	writeWorkspaceFile(t, root, "node_modules/external/package.json", `{"name":"external","types":"index.d.ts"}`)
	writeWorkspaceFile(t, root, "node_modules/external/index.d.ts", `export declare function accept(value: unknown): void;`)
	writeWorkspaceFile(t, root, "dist/unsupported.d.ts", `declare const api: { member: number }; export = api.member;`)
	writeWorkspaceFile(t, root, "source/unsupported.ts", `const api = { member: 123 }; export = api.member;`)
	writeWorkspaceFile(t, root, "source/tsconfig.json", `{"compilerOptions":{"module":"preserve","moduleResolution":"bundler"},"files":["unsupported.ts"]}`)
	writeWorkspaceFile(t, root, "source-links.json", `{"version":1,"entries":[{"checkedEntry":"dist/unsupported.d.ts","sourceEntry":"source/unsupported.ts","sourceTsconfig":"source/tsconfig.json"}]}`)

	correspondence, err := filepath.Abs("../../testdata/fixtures/relation-examples/a8-source-correspondence/workspace")
	if err != nil {
		t.Fatal(err)
	}
	fixtures := []struct {
		name, root string
		options    Options
	}{
		{"tsconfig", root, Options{Files: FileScopeTsconfig}},
		{"walk", root, Options{Files: FileScopeWalk}},
		{"source_unsupported", root, Options{Files: FileScopeTsconfig, SourceLinks: "source-links.json"}},
		{"source_links", correspondence, Options{Files: FileScopeTsconfig, SourceLinks: "source-links.json"}},
		{"declaration_maps", correspondence, Options{Files: FileScopeTsconfig}},
	}
	// The checker normally supplies even unresolved annotations as error types;
	// the defensive partial-signature projection is covered separately by
	// TestWholeSignatureProjection and has no known source-level witness.
	exemptions := map[string]string{
		"ts.signature_incomplete": "no known source-level witness for a missing checker signature or type slot",
	}
	coverage := map[string]int{}
	reasons := map[facts.Value]bool{}
	fixturesRun := 0
	var description facts.ProducerDescription
	for _, fixture := range fixtures {
		t.Run(fixture.name, func(t *testing.T) {
			fixturesRun++
			producer := New(fixture.options)
			var err error
			description, err = producer.Describe()
			if err != nil {
				t.Fatal(err)
			}
			all := make([]facts.Predicate, 0, len(description.BaseRelations))
			for _, relation := range description.BaseRelations {
				all = append(all, relation.Predicate)
			}
			// Prepare always passes a non-nil demand list, so extract explicitly
			// with nil to make this the true all-operations baseline.
			generation, sources, err := producer.extractSnapshot(context.Background(), fixture.root, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			descriptor, err := facts.ValidateDescription(description)
			if err != nil {
				t.Fatal(err)
			}
			builder, err := facts.NewBuilder(descriptor, all)
			if err != nil {
				t.Fatal(err)
			}
			if err := emitSnapshot(context.Background(), builder, description, generation.snapshot, sources, generation.adjustments, description.Namespace); err != nil {
				t.Fatal(err)
			}
			validated, err := builder.Finish()
			if err != nil {
				t.Fatal(err)
			}
			fullRows, fullAnchors := testRows(validated), validated.Anchors()
			populated := 0
			for _, relation := range description.BaseRelations {
				predicate := relation.Predicate
				want := fullRows[predicate]
				if len(want) == 0 {
					continue
				}
				coverage[predicate.Name]++
				populated++
				if predicate.Name == "ts.type_incomplete" {
					for _, row := range want {
						reasons[row[1]] = true
					}
				}
				// A preceding selection must not supply tracking keys to this one.
				producer.current = nil
				selected, err := inspectEmission(context.Background(), producer, backend.CollectionRequest{WorkspaceRoot: fixture.root, Predicates: []facts.Predicate{predicate}})
				if err != nil {
					t.Errorf("%s: %v", predicate, err)
					continue
				}
				gotBytes, gotErr := json.Marshal(selected.Relations[predicate])
				wantBytes, wantErr := json.Marshal(want)
				if gotErr != nil || wantErr != nil || !bytes.Equal(gotBytes, wantBytes) {
					t.Errorf("%s rows differ: selected=%s full=%s (errors %v, %v)", predicate, gotBytes, wantBytes, gotErr, wantErr)
				}
				for _, row := range want {
					for index, argument := range relation.Arguments {
						if argument.Role != facts.EntityRole {
							continue
						}
						id := row[index].String
						got, gotOK := selected.Anchors[id]
						want, wantOK := fullAnchors[id]
						if gotOK != wantOK || !reflect.DeepEqual(got, want) {
							t.Errorf("%s entity %q support differs: selected=%+v/%t full=%+v/%t", predicate, id, got, gotOK, want, wantOK)
						}
					}
				}
			}
			t.Logf("%d/%d relations populated", populated, len(description.BaseRelations))
		})
	}
	if fixturesRun != len(fixtures) {
		return
	}
	for _, relation := range description.BaseRelations {
		name := relation.Predicate.Name
		if coverage[name] == 0 {
			if reason := exemptions[name]; reason != "" {
				t.Logf("coverage exemption %s: %s", name, reason)
			} else {
				t.Errorf("no fixture populated %s", name)
			}
		}
	}
	for _, reason := range []string{"methods_omitted", "external_members", "unresolved"} {
		if !reasons[facts.Name(reason)] {
			t.Errorf("no fixture populated ts.type_incomplete with /%s", reason)
		}
	}
	for name := range exemptions {
		if coverage[name] != 0 {
			t.Errorf("remove stale coverage exemption for %s", name)
		}
	}
	t.Logf("covered %d/%d relations across fixtures", len(coverage), len(description.BaseRelations))
}

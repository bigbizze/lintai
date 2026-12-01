package lintaiapi

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/bigbizze/lintai/internal/tsgo/internal/ast"
	"github.com/bigbizze/lintai/internal/tsgo/internal/core"
	"github.com/bigbizze/lintai/internal/tsgo/internal/module"
	"github.com/bigbizze/lintai/internal/tsgo/internal/parser"
	"github.com/bigbizze/lintai/internal/tsgo/internal/tspath"
)

func TestAmbientImportsAndPathsPackageResolution(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "workspace")
	writeWorkspace(t, parent, map[string]string{
		"shared/thing.ts": `export const shared = 1;`,
	})
	writeWorkspace(t, root, map[string]string{
		"tsconfig.json": `{
  "compilerOptions": {
    "target": "es2022", "module": "preserve", "moduleResolution": "bundler",
    "types": ["node", "fwk"], "baseUrl": ".",
    "paths": {
      "#pkg": ["./node_modules/realpkg/dist/index.d.ts"],
      "#nested": ["./node_modules/outer/node_modules/@nested/inner/index.d.ts"],
      "@shared/*": ["../shared/*"]
    }
  },
  "include": ["src/**/*"]
}`,
		"node_modules/@types/node/index.d.ts": `
declare module "node:fs" { export function readFile(): string; export interface FsInfo {} }
declare module "node:fs" { export function another(): void; }
declare module "node:fs/promises" { export function promiseRead(): void; }
declare module "fs" { export function legacyRead(): void; }
declare module "fs/promises" { export function legacyPromiseRead(): void; }
`,
		"node_modules/@types/fwk/index.d.ts":                       `declare module "augmented:fwk" { export function one(): void; }`,
		"node_modules/@types/foo/index.d.ts":                       `export interface Foo {} export declare function typedFoo(): void;`,
		"node_modules/@types/scope__pkg/index.d.ts":                `export declare function scopedThing(): void;`,
		"node_modules/realpkg/dist/index.d.ts":                     `export declare function aliasPackage(): void;`,
		"node_modules/outer/node_modules/@nested/inner/index.d.ts": `export declare function leaf(): void;`,
		"node_modules/my-alias/package.json":                       `{"name":"real-pkg","version":"1.0.0","types":"index.d.ts"}`,
		"node_modules/my-alias/index.d.ts":                         `export declare function aliasCall(): void;`,
		"src/ambient.d.ts": `
declare module "server-only" {}
declare module "$app/navigation" { export function navigate(): void; }
declare module "virtual:foo" { export function loadVirtual(): void; }
declare module "*.css" { const value: string; export default value; }
declare module "augmented:fwk" { export function two(): void; }
`,
		"src/inline.ts": `declare module "inline:mod" { export function inline(): void; }`,
		"src/local.ts":  `export const local = 1;`,
		"src/main.ts": `
import { readFile } from "node:fs";
import type { FsInfo } from "node:fs";
export { readFile as exportedReadFile } from "node:fs";
import eqFs = require("node:fs");
const requiredFs = require("node:fs");
export const lazyFs = () => import("node:fs");
type ImportedFs = typeof import("node:fs");
import { legacyRead } from "fs";
import { promiseRead } from "node:fs/promises";
import { legacyPromiseRead } from "fs/promises";
import "server-only";
import { navigate } from "$app/navigation";
import { loadVirtual } from "virtual:foo";
import styles from "./x.module.css";
import { inline } from "inline:mod";
import { one, two } from "augmented:fwk";
import { aliasPackage } from "#pkg";
import { leaf } from "#nested";
import { shared } from "@shared/thing";
import { shared as sharedRelative } from "../../shared/thing";
import { aliasCall } from "my-alias";
import { typedFoo } from "foo";
import { scopedThing } from "@scope/pkg";
import type { Foo as DirectFoo } from "@types/foo";
import { local } from "./local";
import "missing-module";
readFile(); legacyRead(); promiseRead(); legacyPromiseRead(); navigate(); loadVirtual();
inline(); one(); two(); aliasPackage(); leaf(); aliasCall(); typedFoo(); scopedThing();
`,
	})
	request := BuildSnapshotRequest{WorkspaceRoot: root, Files: []string{filepath.Join(root, "src/main.ts")}}
	build := func() *Snapshot {
		t.Helper()
		snapshot, err := BuildSnapshot(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	snapshot := build()
	declaration := []AmbientImportOrigin{{OriginKind: OriginKindDeclarationFile, Origin: "src/ambient.d.ts"}}
	node := []AmbientImportOrigin{{OriginKind: OriginKindPackage, Origin: "node"}}
	type expectedImport struct {
		to, pkg, ambient     string
		origins              []AmbientImportOrigin
		internal, unresolved bool
		forms                []string
	}
	expected := map[string]expectedImport{
		"node:fs":            {ambient: "node:fs", origins: node, forms: []string{"static:false", "static:true", "reexport:false", "import_equals:false", "require:false", "dynamic:false", "import_type:true"}},
		"node:fs/promises":   {ambient: "node:fs/promises", origins: node},
		"fs":                 {ambient: "fs", origins: node},
		"fs/promises":        {ambient: "fs/promises", origins: node},
		"server-only":        {ambient: "server-only", origins: declaration},
		"$app/navigation":    {ambient: "$app/navigation", origins: declaration},
		"virtual:foo":        {ambient: "virtual:foo", origins: declaration},
		"./x.module.css":     {ambient: "*.css", origins: declaration},
		"inline:mod":         {ambient: "inline:mod", origins: []AmbientImportOrigin{{OriginKind: OriginKindSourceFile, Origin: "src/inline.ts"}}},
		"augmented:fwk":      {ambient: "augmented:fwk", origins: []AmbientImportOrigin{{OriginKind: OriginKindDeclarationFile, Origin: "src/ambient.d.ts"}, {OriginKind: OriginKindPackage, Origin: "fwk"}}},
		"#pkg":               {pkg: "realpkg"},
		"#nested":            {pkg: "@nested/inner"},
		"@shared/thing":      {},
		"../../shared/thing": {},
		"my-alias":           {pkg: "my-alias"},
		"foo":                {pkg: "foo"},
		"@scope/pkg":         {pkg: "@scope/pkg"},
		"@types/foo":         {pkg: "@types/foo", forms: []string{"static:true"}},
		"./local":            {to: "src/local.ts", internal: true},
		"missing-module":     {unresolved: true},
	}
	seen := make(map[string][]string)
	for _, edge := range snapshot.ImportEdges {
		want, ok := expected[edge.Specifier]
		if !ok || edge.FromPath != "src/main.ts" {
			t.Errorf("unexpected import edge: %+v", edge)
			continue
		}
		to := want.to
		if to == "" {
			to = edge.Specifier
		}
		if edge.ToPath != to || edge.Package != want.pkg || edge.AmbientModule != want.ambient ||
			edge.Internal != want.internal || edge.Unresolved != want.unresolved || !slices.Equal(edge.AmbientOrigins, want.origins) {
			t.Errorf("%s: got %+v, want target=%q package=%q ambient=%q origins=%+v internal=%t unresolved=%t",
				edge.Specifier, edge, to, want.pkg, want.ambient, want.origins, want.internal, want.unresolved)
		}
		seen[edge.Specifier] = append(seen[edge.Specifier], fmt.Sprintf("%s:%t", edge.Form, edge.IsTypeOnly))
	}
	for specifier, want := range expected {
		forms := want.forms
		if forms == nil {
			forms = []string{"static:false"}
		}
		slices.Sort(forms)
		slices.Sort(seen[specifier])
		if !slices.Equal(seen[specifier], forms) {
			t.Errorf("%s forms = %v, want %v", specifier, seen[specifier], forms)
		}
	}
	for _, want := range []struct{ kind, origin, name string }{
		{OriginKindAmbientModule, "node:fs", "readFile"},
		{OriginKindAmbientModule, "$app/navigation", "navigate"},
		{OriginKindAmbientModule, "virtual:foo", "loadVirtual"},
		{OriginKindPackage, "realpkg", "aliasPackage"},
		{OriginKindPackage, "my-alias", "aliasCall"},
		{OriginKindPackage, "foo", "typedFoo"},
		{OriginKindPackage, "@scope/pkg", "scopedThing"},
		{OriginKindPackage, "@nested/inner", "leaf"},
	} {
		if !slices.ContainsFunc(snapshot.ExternalCalls, func(call ExternalCall) bool {
			return call.OriginKind == want.kind && call.Module == want.origin && call.Name == want.name
		}) {
			t.Errorf("missing external call %+v: %+v", want, snapshot.ExternalCalls)
		}
	}
	if again := build(); !reflect.DeepEqual(snapshot.ImportEdges, again.ImportEdges) {
		t.Errorf("import edges changed across identical extractions:\nfirst: %+v\nsecond: %+v", snapshot.ImportEdges, again.ImportEdges)
	}
	for _, relation := range []string{"import_ambient", "import_ambient_origin"} {
		request.RequestedRelations = []string{relation}
		if demanded := build(); !reflect.DeepEqual(snapshot.ImportEdges, demanded.ImportEdges) {
			t.Errorf("import edges differ when requesting only %s:\nfull: %+v\ndemanded: %+v", relation, snapshot.ImportEdges, demanded.ImportEdges)
		}
	}
}

func TestAmbientImportRequiresStringLiteralModuleDeclaration(t *testing.T) {
	file := parser.ParseSourceFile(ast.SourceFileParseOptions{FileName: tspath.RootedFilePathFromAbsolute("/workspace/index.ts")},
		`declare namespace Namespace { export const value: number; }`, core.ScriptKindTS)
	symbol := ast.NewSymbol()
	symbol.SetName(`"/workspace/index.ts"`)
	symbol.SetDeclarations([]*ast.Node{file.AsNode(), file.Statements.Nodes[0]})
	moduleName, origins := (&extractor{}).ambientImport(symbol)
	if moduleName != "" || origins != nil {
		t.Fatalf("a file or namespace symbol is not an ambient module: name=%q origins=%+v", moduleName, origins)
	}
}

func TestResolvedExternalLibraryPackageFallback(t *testing.T) {
	for _, test := range []struct {
		name, specifier, packageID, want string
		external                         bool
	}{
		{name: "package identity", specifier: "alias/sub", packageID: "real-pkg", external: true, want: "real-pkg"},
		{name: "types package identity", specifier: "@scope/pkg", packageID: "@types/scope__pkg", external: true, want: "@scope/pkg"},
		{name: "direct types identity", specifier: "@types/foo", packageID: "@types/foo", external: true, want: "@types/foo"},
		{name: "specifier fallback", specifier: "@scope/pkg/sub", external: true, want: "@scope/pkg"},
		{name: "outside source", specifier: "@shared/thing", packageID: "some-package", want: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			resolved := &module.ResolvedModule{ResolvedFileName: tspath.RootedFilePathFromAbsolute("/outside/index.d.ts"), IsExternalLibraryImport: test.external, PackageId: module.PackageId{Name: test.packageID}}
			if got := packageNameForResolvedImport(resolved, test.specifier); got != test.want {
				t.Errorf("package = %q, want %q", got, test.want)
			}
		})
	}
}

func TestMergeImportEdgesPreservesAmbientObservations(t *testing.T) {
	makeContribution := func(module string, origins ...AmbientImportOrigin) *validatedContribution {
		return &validatedContribution{Snapshot: &Snapshot{ImportEdges: []ImportEdge{{
			EntityID: "site", SemanticKey: "site", AmbientModule: module, AmbientOrigins: origins,
		}}}}
	}
	local := AmbientImportOrigin{OriginKind: OriginKindDeclarationFile, Origin: "src/ambient.d.ts"}
	pkg := AmbientImportOrigin{OriginKind: OriginKindPackage, Origin: "fwk"}
	merge := func(reverse bool) *Snapshot {
		t.Helper()
		contributions := []*validatedContribution{
			makeContribution("augmented:fwk", pkg, local, pkg),
			makeContribution("augmented:fwk", local, pkg),
			makeContribution("augmented:fwk", local),
			makeContribution("other:module", pkg),
		}
		if reverse {
			slices.Reverse(contributions)
		}
		result := &Snapshot{}
		for _, contribution := range contributions {
			if err := mergeSnapshot(result, contribution); err != nil {
				t.Fatal(err)
			}
		}
		sortSnapshot(result)
		return result
	}
	first, second := merge(false), merge(true)
	if !reflect.DeepEqual(first.ImportEdges, second.ImportEdges) {
		t.Fatalf("merge order changed ambient observations:\nfirst: %+v\nsecond: %+v", first.ImportEdges, second.ImportEdges)
	}
	if len(first.ImportEdges) != 3 {
		t.Fatalf("merge lost or duplicated ambient observations: %+v", first.ImportEdges)
	}
	for _, want := range []struct {
		module  string
		origins []AmbientImportOrigin
	}{
		{"augmented:fwk", []AmbientImportOrigin{local, pkg}},
		{"augmented:fwk", []AmbientImportOrigin{local}},
		{"other:module", []AmbientImportOrigin{pkg}},
	} {
		if !slices.ContainsFunc(first.ImportEdges, func(edge ImportEdge) bool {
			return edge.AmbientModule == want.module && slices.Equal(edge.AmbientOrigins, want.origins)
		}) {
			t.Errorf("missing merged observation %+v: %+v", want, first.ImportEdges)
		}
	}
}

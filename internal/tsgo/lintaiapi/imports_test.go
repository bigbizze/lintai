package lintaiapi

import (
	"context"
	"fmt"
	"os"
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
consume(require("node:fs"));
require("node:fs");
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
		"node:fs":            {ambient: "node:fs", origins: node, forms: []string{"static:false", "static:true", "reexport:false", "import_equals:false", "require:false", "require:false", "require:false", "dynamic:false", "import_type:true"}},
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

func TestResolvedPackageEvidence(t *testing.T) {
	for _, test := range []struct {
		name, specifier, file, original, packageID, want string
		external, internal                               bool
	}{
		{name: "workspace package identity", specifier: "alias/sub", packageID: "real-pkg", internal: true, want: "real-pkg"},
		{name: "types package identity", specifier: "@scope/pkg", packageID: "@types/scope__pkg", external: true, want: "@scope/pkg"},
		{name: "direct types identity", specifier: "@types/foo", packageID: "@types/foo", external: true, want: "@types/foo"},
		{name: "original symlink path", specifier: "#alias", original: "/workspace/node_modules/linked/index.d.ts", packageID: "package-name", want: "linked"},
		{name: "resolved path first", specifier: "#alias", file: "/workspace/node_modules/actual/index.d.ts", original: "/workspace/node_modules/linked/index.d.ts", packageID: "package-name", want: "actual"},
		{name: "specifier fallback", specifier: "@scope/pkg/sub", external: true, want: "@scope/pkg"},
		{name: "outside source", specifier: "@shared/thing", packageID: "some-package", want: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			resolved := &module.ResolvedModule{IsExternalLibraryImport: test.external, PackageId: module.PackageId{Name: test.packageID}}
			if got := packageNameForResolvedImport(resolved, test.file, test.original, test.specifier, test.internal, tspath.CaseSensitive); got != test.want {
				t.Errorf("package = %q, want %q", got, test.want)
			}
		})
	}
}

func TestLinkedPackagePathsAliases(t *testing.T) {
	// The native producer passes a physical workspace root. On macOS the
	// standard temporary directory may be under /var, a link to /private/var.
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(parent, "workspace")
	writeWorkspace(t, parent, map[string]string{
		"outside/index.ts":     `export const outside = 1;`,
		"outside/package.json": `{"name":"real-outside","version":"1.0.0","types":"index.ts"}`,
	})
	writeWorkspace(t, root, map[string]string{
		"tsconfig.json":                `{"compilerOptions":{"module":"preserve","moduleResolution":"bundler","baseUrl":".","paths":{"#inside":["node_modules/inside-link"],"#outside":["node_modules/outside-link"],"#no-id":["node_modules/no-id/index.ts"]}},"include":["src"]}`,
		"packages/inside/index.ts":     `export const inside = 1;`,
		"packages/inside/package.json": `{"name":"real-inside","version":"1.0.0","types":"index.ts"}`,
		"packages/no-id/index.ts":      `export const value = 1;`,
		"src/main.ts":                  "import { inside } from '#inside';\nimport { outside } from '#outside';\nimport { value } from '#no-id';\n",
	})
	if err := os.MkdirAll(filepath.Join(root, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		"inside-link":  filepath.Join(root, "packages/inside"),
		"outside-link": filepath.Join(parent, "outside"),
		"no-id":        filepath.Join(root, "packages/no-id"),
	} {
		if err := os.Symlink(target, filepath.Join(root, "node_modules", link)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	snapshot, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: []string{filepath.Join(root, "src/main.ts")}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		specifier, pkg, target string
		internal               bool
	}{
		{"#inside", "inside-link", "packages/inside/index.ts", true},
		{"#outside", "outside-link", "#outside", false},
		{"#no-id", "no-id", "packages/no-id/index.ts", true},
	} {
		if !slices.ContainsFunc(snapshot.ImportEdges, func(edge ImportEdge) bool {
			return edge.Specifier == want.specifier && edge.Package == want.pkg && edge.ToPath == want.target && edge.Internal == want.internal && !edge.Unresolved
		}) {
			t.Errorf("missing linked package %+v: %+v", want, snapshot.ImportEdges)
		}
	}
}

func TestAmbientImportAttributesAndWildcardAugmentation(t *testing.T) {
	root := t.TempDir()
	writeWorkspace(t, root, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"module":"preserve","moduleResolution":"bundler"},"include":["src"]}`,
		"src/ambient.d.ts": `
declare module "*.css" { export const original: string; }
declare module "*.css" { export const alsoOriginal: string; }
declare module "*.asset" with { type: "text" } { const text: string; export default text; }
`,
		"src/more.d.ts": `
declare module "*.css" { export const extra: string; }
declare module "*.asset" with { type: "json" } { const json: object; export default json; }
`,
		"src/augment.ts": `export {};
declare module "./button.css" { export const augmented: string; }
`,
		"src/main.ts": `import { original, augmented } from "./button.css";
import text from "./data.asset" with { type: "text" };
import json from "./data.asset" with { type: "json" };
export { default as text } from "./other.asset" with { type: "text" };
type Json = typeof import("./type.asset", { with: { type: "json" } });
const lazy = import("./lazy.asset", { with: { type: "text" } });
const required = require("./button.css");
import noAttributes from "./plain.asset";
import wrongAttributes from "./bad.asset" with { type: "binary" };
export const values = [original, augmented, text, json, lazy, required];
`,
	})
	snapshot, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: []string{filepath.Join(root, "src/main.ts")}})
	if err != nil {
		t.Fatal(err)
	}
	cssOrigins := []AmbientImportOrigin{
		{OriginKindDeclarationFile, "src/ambient.d.ts"},
		{OriginKindDeclarationFile, "src/more.d.ts"},
		{OriginKindSourceFile, "src/augment.ts"},
	}
	want := map[int]struct {
		module, form string
		origins      []AmbientImportOrigin
	}{
		1: {"*.css", ImportFormStatic, cssOrigins},
		2: {"*.asset", ImportFormStatic, []AmbientImportOrigin{{OriginKindDeclarationFile, "src/ambient.d.ts"}}},
		3: {"*.asset", ImportFormStatic, []AmbientImportOrigin{{OriginKindDeclarationFile, "src/more.d.ts"}}},
		4: {"*.asset", ImportFormReexport, []AmbientImportOrigin{{OriginKindDeclarationFile, "src/ambient.d.ts"}}},
		5: {"*.asset", ImportFormImportType, []AmbientImportOrigin{{OriginKindDeclarationFile, "src/more.d.ts"}}},
		6: {"*.asset", ImportFormDynamic, []AmbientImportOrigin{{OriginKindDeclarationFile, "src/ambient.d.ts"}}},
		7: {"*.css", ImportFormRequire, cssOrigins},
	}
	if len(snapshot.ImportEdges) != len(want)+2 {
		t.Fatalf("import edges = %+v", snapshot.ImportEdges)
	}
	for _, edge := range snapshot.ImportEdges {
		if edge.Range.StartLine == 8 || edge.Range.StartLine == 9 {
			if !edge.Unresolved || edge.AmbientModule != "" || len(edge.AmbientOrigins) != 0 || edge.Package != "" || edge.Internal {
				t.Errorf("unmatched attributes: %+v", edge)
			}
			continue
		}
		expected, ok := want[edge.Range.StartLine]
		if !ok || edge.AmbientModule != expected.module || edge.Form != expected.form || !slices.Equal(edge.AmbientOrigins, expected.origins) || edge.Internal || edge.Unresolved || edge.Package != "" {
			t.Errorf("line %d: edge = %+v, want %+v", edge.Range.StartLine, edge, expected)
		}
	}
}

func TestWorkspaceSymlinkIntoNodeModulesImportPackage(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeWorkspace(t, root, map[string]string{
		"tsconfig.json":                   `{"compilerOptions":{"strict":true,"module":"preserve","moduleResolution":"bundler"},"include":["src"]}`,
		"node_modules/realpkg/index.d.ts": "export interface PkgThing { v: number }\nexport declare function pkgFn(): PkgThing;\n",
		"src/main.ts":                     "import { pkgFn, type PkgThing } from \"./link\";\nexport function f(x: PkgThing): number { return pkgFn().v + x.v; }\n",
	})
	if err := os.Symlink("../node_modules/realpkg/index.d.ts", filepath.Join(root, "src/link.d.ts")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	snapshot, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{
		WorkspaceRoot: root,
		Files:         []string{filepath.Join(root, "src/main.ts")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(snapshot.ImportEdges, func(edge ImportEdge) bool {
		return edge.Specifier == "./link" && !edge.Internal && !edge.Unresolved && edge.AmbientModule == "" && edge.Package == "realpkg"
	}) {
		t.Errorf("workspace symlink into node_modules missing import_package: %+v", snapshot.ImportEdges)
	}
	if !slices.ContainsFunc(snapshot.ExternalCalls, func(call ExternalCall) bool {
		return call.OriginKind == OriginKindPackage && call.Module == "realpkg" && call.Name == "pkgFn"
	}) {
		t.Errorf("workspace symlink into node_modules missing external_call package: %+v", snapshot.ExternalCalls)
	}
}

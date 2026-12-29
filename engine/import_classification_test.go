package engine

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/bigbizze/lintai/backend"
	"github.com/bigbizze/lintai/backend/typescript"
	"github.com/bigbizze/lintai/facts"
	"github.com/bigbizze/lintai/observe"
	"github.com/bigbizze/lintai/runtime"
)

// Real TypeScript imports and calls flow through demand planning, collection,
// and Mangle evaluation. A name join can match direct ambient calls but miss
// re-exports; a physical alias outside the workspace remains unclassified.
func TestAmbientCallJoinAndUnclassifiedImportPolicy(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "app")
	writeTestFile(t, workspace, "tsconfig.json", `{
  "compilerOptions": {
    "module": "preserve", "moduleResolution": "bundler", "baseUrl": ".", "types": ["node"],
    "paths": { "@shared/*": ["../shared/*"] }
  },
  "include": ["src/**/*.ts"]
}`)
	writeTestFile(t, root, "shared/value.ts", `export function shared(): string { return "shared"; }`)
	writeTestFile(t, workspace, "node_modules/pkg/package.json", `{"name":"pkg","version":"1.0.0","types":"index.d.ts"}`)
	writeTestFile(t, workspace, "node_modules/pkg/index.d.ts", `export function packageValue(): string;`)
	writeTestFile(t, workspace, "node_modules/@types/node/package.json", `{"name":"@types/node","version":"1.0.0","types":"index.d.ts"}`)
	writeTestFile(t, workspace, "node_modules/@types/node/index.d.ts", `
declare module "fs" { export function readFileSync(path: string): string; }
declare module "node:fs" { export { readFileSync } from "fs"; }
declare module "node:fs" { export function existsSync(path: string): boolean; }
`)
	writeTestFile(t, workspace, "src/local.ts", `export const local = "local";`)
	writeTestFile(t, workspace, "src/ambient.d.ts", `
declare module "virtual:alpha" { export function read(): string; }
declare module "virtual:beta" { export function load(): string; }
declare module "*.css" { const styles: string; export default styles; }
`)
	writeTestFile(t, workspace, "src/main.ts", `import { read } from "virtual:alpha";
import { load } from "virtual:beta";
import { readFileSync, existsSync } from "node:fs";
import styles from "./button.css";
import { shared } from "@shared/value";
import { local } from "./local";
import { packageValue } from "pkg";
import "./missing";
export const values = [read(), load(), readFileSync("file"), existsSync("file"), styles, shared(), local, packageValue()];
`)

	producer := typescript.New()
	t.Cleanup(func() { _ = producer.Close() })
	catalog, err := bindProducers([]backend.Producer{producer})
	if err != nil {
		t.Fatal(err)
	}
	programs := []struct {
		text   string
		report []string
	}{
		{text: `
Decl ambient_call(Imp, Module, Name).
ambient_call(Imp, Module, Name) :- ts.import_ambient(Imp, Module), ts.external_call(_, /ambient_module, Module, Name).
Decl reexported_call(Call, Module).
reexported_call(Call, Module) :- ts.external_call(Call, /ambient_module, Module, "readFileSync").
Decl stylesheet(Imp, Module).
stylesheet(Imp, Module) :- ts.import_edge(Imp, _, _, "./button.css"), ts.import_ambient(Imp, Module).
`, report: []string{"ambient_call", "reexported_call", "stylesheet"}},
		// This policy depends on classification only through the helper, so
		// its plan must request all four transitive base dependencies.
		{text: `
Decl unclassified(Imp, Specifier).
unclassified(Imp, Specifier) :- ts.import_edge(Imp, _, _, Specifier), !ts.import_classified(Imp).
`, report: []string{"unclassified"}},
		{text: `
Decl classified(Imp, Specifier, Kind).
classified(Imp, Specifier, "internal") :- ts.import_edge(Imp, _, _, Specifier), ts.import_internal(Imp), ts.import_classified(Imp).
classified(Imp, Specifier, "unresolved") :- ts.import_edge(Imp, _, _, Specifier), ts.import_unresolved(Imp), ts.import_classified(Imp).
classified(Imp, Specifier, "package") :- ts.import_edge(Imp, _, _, Specifier), ts.import_package(Imp, _), ts.import_classified(Imp).
classified(Imp, Specifier, "ambient") :- ts.import_edge(Imp, _, _, Specifier), ts.import_ambient(Imp, _), ts.import_classified(Imp).
`, report: []string{"classified"}},
	}
	var violations []violation
	for _, program := range programs {
		plan, perr := prepareProgram(catalog.sources, catalog.schemaDecls, catalog.graph, catalog.namespaces, runtime.ProgramOutput{Text: program.text}, program.report, nil, nil, nil, false)
		if perr != nil {
			t.Fatalf("prepare %v in phase %s: %v", program.report, perr.phase, perr)
		}
		requested := map[string]map[facts.Predicate]struct{}{"ts": {}}
		for predicate := range plan.basePredicates {
			requested["ts"][facts.Predicate{Name: predicate.Symbol, Arity: predicate.Arity}] = struct{}{}
		}
		collected, err := catalog.collect(context.Background(), workspace, requested, nil, observe.Full)
		if err != nil {
			t.Fatal(err)
		}
		findings, perr := plan.evaluate(collected.base, collected.factCounts, collected.anchors, collected.reportable, evalOptions{})
		if perr != nil {
			t.Fatalf("evaluate %v in phase %s: %v", program.report, perr.phase, perr)
		}
		violations = append(violations, findings...)
	}
	var got []string
	for _, item := range violations {
		if item.location.File != "src/main.ts" {
			t.Errorf("finding has wrong source file: %+v", item.location)
		}
		switch item.predicate {
		case "ambient_call":
			got = append(got, fmt.Sprintf("ambient:%s:%s:%d", item.row["Module"], item.row["Name"], item.location.StartLine))
		case "reexported_call":
			got = append(got, fmt.Sprintf("reexported_call:%s:%d", item.row["Module"], item.location.StartLine))
		case "unclassified":
			got = append(got, fmt.Sprintf("unclassified:%s:%d", item.row["Specifier"], item.location.StartLine))
		case "stylesheet":
			got = append(got, fmt.Sprintf("stylesheet:%s:%d", item.row["Module"], item.location.StartLine))
		case "classified":
			got = append(got, fmt.Sprintf("classified:%s:%s:%d", item.row["Kind"], item.row["Specifier"], item.location.StartLine))
		default:
			t.Errorf("unexpected finding: %+v", item)
		}
	}
	slices.Sort(got)
	want := []string{
		"ambient:node:fs:existsSync:3",
		"ambient:virtual:alpha:read:1",
		"ambient:virtual:beta:load:2",
		"classified:ambient:./button.css:4",
		"classified:ambient:node:fs:3",
		"classified:ambient:virtual:alpha:1",
		"classified:ambient:virtual:beta:2",
		"classified:internal:./local:6",
		"classified:package:pkg:7",
		"classified:unresolved:./missing:8",
		"reexported_call:fs:9",
		"stylesheet:*.css:4",
		"unclassified:@shared/value:5",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("policy findings = %v, want %v", got, want)
	}
}

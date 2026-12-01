package engine

import (
	"maps"
	"os"
	"path/filepath"
	"testing"

	"codeberg.org/TauCeti/mangle-go/ast"
	"codeberg.org/TauCeti/mangle-go/parse"
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/facts"
	"github.com/bigbizze/lintai/runtime"
)

// Exercise the documented policy against supplied classifications. The fixture
// integration test covers extraction and the real import_classified helper.
func TestApprovedPackagesExampleFailsClosed(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "testdata/fixtures/relation-examples/a2-imports/rules/approved-packages.ts"))
	if err != nil {
		t.Fatal(err)
	}
	block := dlBlock.FindStringSubmatch(string(source))
	if len(block) != 2 {
		t.Fatal("approved-packages rule has no program")
	}

	tsSchema, err := namespacedUnit(`
Decl module_path(Module, File) descr [extensional()].
Decl import_edge(Site, From, To, Specifier) descr [extensional()].
Decl import_package(Site, Pkg) descr [extensional()].
Decl import_ambient(Site, Module) descr [extensional()].
Decl import_unresolved(Site) descr [extensional()].
Decl import_classified(Site) descr [extensional()].`, "ts")
	if err != nil {
		t.Fatal(err)
	}
	engineSchema, err := engineSchemaUnit()
	if err != nil {
		t.Fatal(err)
	}
	catalog := []parse.SourceUnit{tsSchema, engineSchema}
	declarations := make(map[ast.PredicateSym]ast.Decl)
	for i, unit := range catalog {
		namespace := "ts"
		if i == 1 {
			namespace = "lintai"
		}
		for _, declaration := range unit.Decls {
			if isPackageDecl(declaration) {
				continue
			}
			key := declaration.DeclaredAtom.Predicate
			key.Symbol = namespace + "." + key.Symbol
			declaration.DeclaredAtom.Predicate = key
			declarations[key] = declaration
		}
	}

	cases := []struct {
		id, file, specifier, kind, target, want string
	}{
		{"approved-package", "src/core/main.ts", "approved-lib", "package", "approved-lib", ""},
		{"forbidden-package", "src/core/main.ts", "forbidden-lib", "package", "forbidden-lib", "forbidden-lib"},
		{"approved-ambient", "src/core/main.ts", "virtual:approved", "ambient", "virtual:approved", ""},
		{"virtual-ambient", "src/core/main.ts", "virtual:env", "ambient", "virtual:env", "virtual:env"},
		{"node-ambient", "src/core/main.ts", "node:fs", "ambient", "node:fs", "node:fs"},
		{"wildcard-ambient", "src/core/main.ts", "./style.css", "ambient", "*.css", "*.css"},
		{"internal", "src/core/main.ts", "./sibling", "internal", "", ""},
		{"unresolved", "src/core/main.ts", "./missing", "unresolved", "", "./missing"},
		{"unclassified", "src/core/main.ts", "@shared/item", "unclassified", "", "@shared/item"},
		{"outside-core", "src/ui/main.ts", "forbidden-lib", "package", "forbidden-lib", ""},
	}
	var items []testFact
	add := func(relation string, values ...string) {
		row := make([]facts.Value, len(values))
		for i, value := range values {
			row[i] = facts.String(value)
		}
		items = append(items, testFact{Relation: "ts." + relation, Values: row})
	}
	add("module_path", "ts:core", "src/core/main.ts")
	add("module_path", "ts:ui", "src/ui/main.ts")
	anchors := make(map[string]facts.AnchorSupport)
	eligible := make(map[string]struct{})
	want := make(map[string]string)
	for _, tc := range cases {
		id := "ts:" + tc.id
		add("import_edge", id, tc.file, tc.specifier, tc.specifier)
		if tc.kind != "unclassified" {
			add("import_classified", id)
		}
		switch tc.kind {
		case "package", "ambient":
			add("import_"+tc.kind, id, tc.target)
		case "unresolved":
			add("import_unresolved", id)
		}
		anchors[id] = facts.AnchorSupport{Location: diagnostics.SourceLocation{File: tc.file, StartLine: 1, StartColumn: 1, EndLine: 1, EndColumn: 2}}
		eligible[id] = struct{}{}
		if tc.want != "" {
			want[id] = tc.want
		}
	}
	base, err := testStore(items)
	if err != nil {
		t.Fatal(err)
	}
	reportable := map[facts.Predicate]map[string]struct{}{{Name: "ts.import_edge", Arity: 4}: eligible}
	violations, perr := evaluateProgram(base, catalog, declarations, anchors, reportable, []string{"ts"}, runtime.ProgramOutput{Text: block[1]}, []string{"violation"}, nil, evalOptions{})
	if perr != nil {
		t.Fatalf("evaluate approved-packages rule (%s): %v", perr.phase, perr)
	}
	got := make(map[string]string)
	for _, violation := range violations {
		target, ok := violation.row["Target"].(string)
		if !ok {
			t.Fatalf("missing target in violation: %v", violation.row)
		}
		got[violation.anchor] = target
	}
	if !maps.Equal(got, want) || len(violations) != len(want) {
		t.Fatalf("approved-packages violations = %v, want %v", got, want)
	}
}

package lintaiapi

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"testing"
)

// Only the external catalog test sees this test-build accessor.
func MappedRelationsForTest() []string { return slices.Sorted(maps.Keys(relationOperations)) }

func TestUnknownRelationEnablesAllOperations(t *testing.T) {
	for _, names := range [][]string{nil, {"unknown"}, {"fn", "unknown"}, {"unknown", "module"}} {
		ops := operationsForRelations(names)
		if !(ops.functions && ops.imports && ops.calls && ops.callDeclarations && ops.functionRefs &&
			ops.typeRefs && ops.accesses && ops.ambient && ops.suspensions && ops.exports &&
			ops.signatures && ops.declarationTypes && ops.typeStructure && ops.sourceRecovery &&
			ops.assertions && ops.assertionTypes) {
			t.Fatalf("%v did not enable all operations: %+v", names, ops)
		}
	}
}

// A type request must collect every type root, including assertion roots, and
// assertion types are resolved only while walking assertion nodes.
func TestTypeOperationsIncludeAssertionRoots(t *testing.T) {
	for name, ops := range relationOperations {
		if ops.typeStructure && !ops.assertionTypes {
			t.Errorf("%s has typeStructure without assertionTypes", name)
		}
		if ops.assertionTypes && !ops.assertions {
			t.Errorf("%s has assertionTypes without assertions", name)
		}
	}
}

func TestDemandSkipsCollectors(t *testing.T) {
	root := t.TempDir()
	files := writeWorkspace(t, root, map[string]string{"main.ts": `
import "side-effect";
export function local() { return 1; }
function apply(f: () => number) { return f(); }
export function invoke() {
  apply(local);
  Date.now();
  const ref = local;
  local();
  [1].map(local);
  [1].map(() => 1);
  return ref as unknown;
}`})
	build := func(relations []string) (*Snapshot, semanticOperationVisits) {
		t.Helper()
		var visits semanticOperationVisits
		snapshot, err := buildSnapshotAttempt(context.Background(), BuildSnapshotRequest{
			WorkspaceRoot: root, Files: files, RequestedRelations: relations, AmbientMatchers: testAmbientMatchers(),
		}, &snapshotExtraction{visits: &visits})
		if err != nil {
			t.Fatal(err)
		}
		return snapshot, visits
	}
	full, visits := build(nil)
	if visits.walkFacts == 0 || visits.matchFnRef == 0 || visits.semanticExports == 0 || visits.callDeclarations == 0 ||
		len(full.FnRefs) == 0 || len(full.FunctionEscapes) == 0 || len(full.CallEdges) == 0 || len(full.CallDeclarations) == 0 ||
		len(full.ImportEdges) == 0 || len(full.AmbientUses) == 0 || len(full.GlobalRefs) == 0 ||
		len(full.ExportSites) == 0 || len(full.Types) == 0 || len(full.Declarations) == 0 ||
		visits.assertionTypes == 0 || len(full.TypeAssertions) == 0 ||
		visits.parameterScans == 0 || visits.argumentBindings == 0 || len(full.ParameterCalls) == 0 || len(full.ArgumentFunctions) == 0 || len(full.FunctionEnclosures) == 0 {
		t.Fatalf("inadequate full-collection witness: %+v", visits)
	}
	// Prove the full site table contains both kinds of syntax in this fixture.
	hasSite := func(sites []SourceSite, id string) bool {
		return slices.ContainsFunc(sites, func(site SourceSite) bool { return site.ID == id && site.Owner != "" })
	}
	for _, site := range full.ExportSites {
		if !hasSite(full.Sites, site.ID) {
			t.Fatalf("missing owned export site %s", site.ID)
		}
	}
	for _, ref := range full.FnRefs {
		if !hasSite(full.Sites, ref.SemanticKey) {
			t.Fatalf("missing owned reference site %s", ref.SemanticKey)
		}
	}
	// Callback bindings are separate work that existing relations never start.
	enclosures, visits := build([]string{"fn_encloses"})
	if visits.walkFacts != 0 || !reflect.DeepEqual(enclosures.FunctionEnclosures, full.FunctionEnclosures) {
		t.Fatalf("isolated enclosures: %+v", visits)
	}
	for _, name := range []string{"fn", "import_edge", "fn_ref", "fn_value_escape", "call_edge", "site", "site_owner", "location", "type_assertion"} {
		t.Run(name, func(t *testing.T) {
			names := []string{name}
			if name == "fn" {
				names = append(names, "module")
			}
			snap, visits := build(names)
			if name != "location" && visits.callDeclarations != 0 {
				t.Fatalf("unexpected call declaration visits: %d", visits.callDeclarations)
			}
			if visits.parameterScans != 0 || visits.argumentBindings != 0 || len(snap.FunctionEnclosures) != 0 {
				t.Fatalf("existing relation started callback binding work: %+v", visits)
			}
			switch name {
			case "fn":
				if visits != (semanticOperationVisits{}) || len(snap.Functions) != len(full.Functions) || len(snap.Modules) != len(full.Modules) {
					t.Fatalf("module + fn collection: %+v", visits)
				}
			case "import_edge":
				if !reflect.DeepEqual(snap.ImportEdges, full.ImportEdges) ||
					visits.walkFacts == 0 || visits.matchFnRef != 0 || visits.semanticExports != 0 ||
					len(snap.Functions) != 0 || len(snap.CallEdges) != 0 || len(snap.AmbientUses) != 0 || len(snap.Types) != 0 {
					t.Fatalf("isolated imports: %+v", visits)
				}
			case "fn_ref":
				if visits.matchFnRef == 0 || !reflect.DeepEqual(snap.FnRefs, full.FnRefs) || len(snap.CallEdges) != 0 || len(snap.GlobalRefs) != 0 || len(snap.AmbientUses) != 0 {
					t.Fatalf("isolated function references: %+v", visits)
				}
			case "fn_value_escape":
				if visits.matchFnRef != 0 || !reflect.DeepEqual(snap.FunctionEscapes, full.FunctionEscapes) {
					t.Fatalf("isolated callback escapes: %+v", visits)
				}
			case "call_edge":
				if !reflect.DeepEqual(snap.CallEdges, full.CallEdges) {
					t.Fatal("runtime edges differ")
				}
			case "site", "site_owner":
				if !slices.Equal(snap.Sites, full.Sites) {
					t.Fatal("site population or ownership differs")
				}
			case "type_assertion":
				if visits.assertionTypes != 0 || len(snap.TypeAssertions) != len(full.TypeAssertions) || len(snap.Types) != 0 {
					t.Fatalf("isolated assertions: %+v", visits)
				}
				for _, item := range snap.TypeAssertions {
					if !hasSite(snap.Sites, item.SemanticKey) || item.Target != "" || item.Source != "" {
						t.Fatalf("assertion without its site or with types: %+v", item)
					}
				}
			case "location":
				if visits.callDeclarations == 0 || !reflect.DeepEqual(snap.Sites, full.Sites) || !reflect.DeepEqual(snap.Declarations, full.Declarations) || !reflect.DeepEqual(snap.Exports, full.Exports) || !reflect.DeepEqual(snap.Types, full.Types) {
					t.Fatal("location entity populations differ")
				}
			}
		})
	}
}

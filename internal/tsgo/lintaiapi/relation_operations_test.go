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
			ops.arguments && ops.parameterBindings && ops.functionOwners && ops.declarationInitializers &&
			ops.assertions && ops.assertionTypes && ops.parameterUses &&
			ops.argumentBindings && ops.argumentFunctions) {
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
}
export function bind(value: number) {
  value = value + 1;
  local(value);
  return () => local(value);
}
declare function memo<T>(fn: T): T;
export const arrow = (value: number) => value;
export const memoized = memo((value: number) => value);`})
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
		visits.parameterBindings == 0 || visits.functionOwners == 0 || visits.declarationInitializers == 0 ||
		len(full.CallArguments) == 0 || len(full.ParameterReferences) == 0 || len(full.ParameterAssignments) == 0 ||
		!slices.ContainsFunc(full.Functions, func(item Function) bool { return item.Owner != "" }) ||
		!slices.ContainsFunc(full.Declarations, func(item DeclarationFact) bool { return item.Initializer != "" }) ||
		!slices.ContainsFunc(full.Declarations, func(item DeclarationFact) bool { return item.InitializerIncomplete != "" }) ||
		visits.assertionTypes == 0 || len(full.TypeAssertions) == 0 ||
		visits.parameterIndex == 0 || visits.argumentBindings == 0 || len(full.ParameterCalls) == 0 || len(full.ArgumentFunctions) == 0 {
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
	for _, name := range []string{"fn", "import_edge", "fn_ref", "fn_value_escape", "call_edge", "site", "site_owner", "location",
		"call_arg", "fn_owner", "param_assigned", "declaration", "declaration_fn", "declaration_initializer_fn", "type_assertion"} {
		t.Run(name, func(t *testing.T) {
			names := []string{name}
			if name == "fn" {
				names = append(names, "module")
			}
			snap, visits := build(names)
			if name != "location" && name != "declaration" && name != "declaration_fn" && visits.callDeclarations != 0 {
				t.Fatalf("unexpected call declaration visits: %d", visits.callDeclarations)
			}
			if name != "param_assigned" && visits.parameterIndex != 0 || visits.argumentBindings != 0 {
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
				if len(snap.Sites) >= len(full.Sites) || len(snap.CallArguments) != 0 {
					t.Fatalf("call edges registered argument sites: %d of %d sites", len(snap.Sites), len(full.Sites))
				}
			case "call_arg":
				if visits.parameterBindings != 0 || visits.functionOwners != 0 || !reflect.DeepEqual(snap.CallArguments, full.CallArguments) {
					t.Fatalf("isolated call arguments: %+v", visits)
				}
			case "fn_owner":
				ownersEqual := len(snap.Functions) == len(full.Functions)
				for i := 0; ownersEqual && i < len(snap.Functions); i++ {
					ownersEqual = snap.Functions[i].SemanticKey == full.Functions[i].SemanticKey &&
						snap.Functions[i].Owner == full.Functions[i].Owner &&
						snap.Functions[i].UnsupportedReason == full.Functions[i].UnsupportedReason
				}
				if visits.walkFacts != 0 || visits.functionOwners == 0 || visits.parameterBindings != 0 ||
					len(snap.CallEdges) != 0 || len(snap.ExternalCalls) != 0 || len(snap.CallsUnresolved) != 0 || !ownersEqual {
					t.Fatalf("isolated function owners: %+v", visits)
				}
			case "param_assigned":
				if visits.walkFacts != 0 || visits.parameterIndex == 0 ||
					len(snap.CallEdges) != 0 || len(snap.ExternalCalls) != 0 || len(snap.CallsUnresolved) != 0 || len(snap.CallArguments) != 0 || len(snap.Sites) != 0 ||
					!reflect.DeepEqual(snap.ParameterAssignments, full.ParameterAssignments) {
					t.Fatalf("isolated parameter assignments: %+v", visits)
				}
			case "declaration", "declaration_fn":
				if visits.declarationInitializers != 0 {
					t.Fatalf("declaration demand classified initializers: %+v", visits)
				}
			case "declaration_initializer_fn":
				if visits.walkFacts != 0 || visits.declarationInitializers == 0 {
					t.Fatalf("isolated initializers: %+v", visits)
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
				declarations := slices.Clone(full.Declarations)
				for index := range declarations {
					declarations[index].Initializer, declarations[index].InitializerIncomplete = "", ""
				}
				if visits.callDeclarations == 0 || !reflect.DeepEqual(snap.Sites, full.Sites) || !reflect.DeepEqual(snap.Declarations, declarations) || !reflect.DeepEqual(snap.Exports, full.Exports) || !reflect.DeepEqual(snap.Types, full.Types) {
					t.Fatal("location entity populations differ")
				}
			}
		})
	}
}

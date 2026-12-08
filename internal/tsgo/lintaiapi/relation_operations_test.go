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
			ops.arguments && ops.parameterBindings && ops.functionOwners && ops.declarationInitializers) {
			t.Fatalf("%v did not enable all operations: %+v", names, ops)
		}
	}
}

func TestArgumentOperationDependencies(t *testing.T) {
	for name, ops := range relationOperations {
		if ops.arguments && !(ops.calls && ops.functions) {
			t.Errorf("%s: arguments without calls and functions", name)
		}
		if (ops.parameterBindings || ops.functionOwners) && !ops.functions {
			t.Errorf("%s: parameter bindings or function owners without functions", name)
		}
		if ops.declarationInitializers && (!ops.functions || !ops.exports || ops.calls || ops.callDeclarations ||
			name != "declaration_initializer_fn" && name != "declaration_initializer_fn_incomplete") {
			t.Errorf("%s: invalid declaration initializer demand %+v", name, ops)
		}
	}
	for _, name := range []string{"site", "site_owner", "site_attribution_unsupported", "location"} {
		if !relationOperations[name].arguments {
			t.Errorf("%s does not register argument sites", name)
		}
	}
}

func TestDemandSkipsCollectors(t *testing.T) {
	root := t.TempDir()
	files := writeWorkspace(t, root, map[string]string{"main.ts": `
import "side-effect";
export function local() { return 1; }
export function invoke() {
  Date.now();
  const ref = local;
  local();
  [1].map(local);
  [1].map(() => 1);
  return ref;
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
		len(full.CallArguments) == 0 || len(full.ParameterReferences) == 0 || len(full.ParameterAssignments) == 0 || len(full.FunctionOwners) == 0 ||
		!slices.ContainsFunc(full.Declarations, func(item DeclarationFact) bool { return item.Initializer != "" }) ||
		!slices.ContainsFunc(full.Declarations, func(item DeclarationFact) bool { return item.InitializerIncomplete != "" }) {
		t.Fatalf("inadequate full-collection witness: %+v", visits)
	}
	// Prove the full site table contains both kinds of syntax in this fixture.
	hasSite := func(id string) bool {
		return slices.ContainsFunc(full.Sites, func(site SourceSite) bool { return site.ID == id && site.Owner != "" })
	}
	for _, site := range full.ExportSites {
		if !hasSite(site.ID) {
			t.Fatalf("missing owned export site %s", site.ID)
		}
	}
	for _, ref := range full.FnRefs {
		if !hasSite(ref.SemanticKey) {
			t.Fatalf("missing owned reference site %s", ref.SemanticKey)
		}
	}
	for _, name := range []string{"fn", "import_edge", "fn_ref", "fn_value_escape", "call_edge", "site", "site_owner", "location",
		"call_arg", "fn_owner", "param_assigned", "declaration", "declaration_fn", "declaration_initializer_fn"} {
		t.Run(name, func(t *testing.T) {
			names := []string{name}
			if name == "fn" {
				names = append(names, "module")
			}
			snap, visits := build(names)
			if name != "location" && name != "declaration" && name != "declaration_fn" && visits.callDeclarations != 0 {
				t.Fatalf("unexpected call declaration visits: %d", visits.callDeclarations)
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
				if visits.walkFacts == 0 || visits.parameterBindings != 0 || len(snap.CallEdges) != 0 || len(snap.ExternalCalls) != 0 || len(snap.CallsUnresolved) != 0 ||
					!reflect.DeepEqual(snap.FunctionOwners, full.FunctionOwners) {
					t.Fatalf("isolated function owners: %+v", visits)
				}
			case "param_assigned":
				if len(snap.CallEdges) != 0 || len(snap.ExternalCalls) != 0 || len(snap.CallsUnresolved) != 0 || len(snap.CallArguments) != 0 || len(snap.Sites) != 0 ||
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

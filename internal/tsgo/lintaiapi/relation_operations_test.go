package lintaiapi

import (
	"context"
	"maps"
	"math/bits"
	"reflect"
	"slices"
	"testing"
)

// Only the external catalog test sees this test-build accessor.
func MappedRelationsForTest() []string { return slices.Sorted(maps.Keys(relationDemand)) }

func TestUnknownRelationEnablesAllOperations(t *testing.T) {
	for _, names := range [][]string{nil, {"unknown"}, {"fn", "unknown"}, {"unknown", "module"}} {
		if mask := demandForRelations(names); mask != allDemand {
			t.Fatalf("%v did not enable all demand bits: got %#x, want %#x", names, mask, allDemand)
		}
	}
}

func TestDemandMaskParity(t *testing.T) {
	allBits := []DemandMask{
		DemandFunctions,
		DemandImports,
		DemandCalls,
		DemandCallDeclarations,
		DemandFunctionRefs,
		DemandTypeRefs,
		DemandAccesses,
		DemandAmbient,
		DemandSuspensions,
		DemandExports,
		DemandSignatures,
		DemandDeclarationTypes,
		DemandTypeStructure,
		DemandSourceRecovery,
		DemandArguments,
		DemandParameterBindings,
		DemandDeclarationInitializers,
		DemandAssertions,
		DemandParameterUses,
		DemandArgumentBindings,
		DemandArgumentFunctions,
	}
	if len(allBits) != 21 || bits.OnesCount64(uint64(allDemand)) != 21 {
		t.Fatalf("expected 21 distinct demand bits, got len=%d popcount=%d", len(allBits), bits.OnesCount64(uint64(allDemand)))
	}
	var combined DemandMask
	for _, bit := range allBits {
		if bits.OnesCount64(uint64(bit)) != 1 {
			t.Fatalf("demand bit %#x is not a single bit", bit)
		}
		if combined&bit != 0 {
			t.Fatalf("duplicate demand bit %#x", bit)
		}
		combined |= bit
		if !allDemand.has(bit) || (allDemand &^ bit).has(bit) {
			t.Fatalf("has(%#x) did not match bitwise membership", bit)
		}
	}
	if combined != allDemand {
		t.Fatalf("combined bits %#x != allDemand %#x", combined, allDemand)
	}

	if got := demandForRelations(nil); got != allDemand {
		t.Fatalf("demandForRelations(nil) = %#x, want %#x", got, allDemand)
	}
	if got := demandForRelations([]string{}); got != 0 {
		t.Fatalf("demandForRelations([]string{}) = %#x, want 0", got)
	}
	for _, unknown := range [][]string{{"unknown"}, {"fn", "unknown"}, {"module", "missing"}} {
		if got := demandForRelations(unknown); got != allDemand {
			t.Fatalf("demandForRelations(%v) = %#x, want %#x", unknown, got, allDemand)
		}
	}

	wantParamIndex := DemandParameterBindings | DemandParameterUses | DemandArgumentBindings
	wantWalkFacts := DemandImports | DemandCalls | DemandFunctionRefs | DemandTypeRefs |
		DemandAccesses | DemandAmbient | DemandSuspensions | DemandAssertions | DemandArguments
	for _, bit := range allBits {
		if got, want := bit.needsParameterIndex(), wantParamIndex.has(bit); got != want {
			t.Fatalf("bit %#x needsParameterIndex=%t, want %t", bit, got, want)
		}
		if got, want := bit.needsWalkFacts(), wantWalkFacts.has(bit); got != want {
			t.Fatalf("bit %#x needsWalkFacts=%t, want %t", bit, got, want)
		}
	}

	wantFn := DemandFunctions
	wantSig := DemandFunctions | DemandSignatures
	wantImport := DemandImports
	wantCall := DemandFunctions | DemandCalls
	wantCallDecl := DemandFunctions | DemandCalls | DemandCallDeclarations
	wantDecl := DemandFunctions | DemandCalls | DemandCallDeclarations | DemandExports
	wantExport := DemandExports
	wantType := DemandFunctions | DemandExports | DemandSignatures | DemandDeclarationTypes | DemandTypeStructure | DemandAssertions
	wantDeclType := wantDecl | wantType
	wantSite := DemandFunctions | DemandImports | DemandCalls | DemandFunctionRefs | DemandTypeRefs |
		DemandAccesses | DemandAmbient | DemandSuspensions | DemandExports | DemandArguments | DemandAssertions
	wantLocation := wantSite | wantCallDecl | wantType
	wantArg := DemandFunctions | DemandCalls | DemandArguments
	wantParamRef := DemandFunctions | DemandCalls | DemandArguments | DemandParameterBindings
	wantDeclInit := DemandFunctions | DemandExports | DemandDeclarationInitializers
	wantAssertion := DemandFunctions | DemandAssertions
	wantParamUse := DemandFunctions | DemandCalls | DemandParameterUses
	wantArgBind := DemandFunctions | DemandCalls | DemandArgumentBindings
	wantArgFn := DemandFunctions | DemandCalls | DemandFunctionRefs | DemandArgumentFunctions
	wantCorr := DemandFunctions | DemandCalls | DemandCallDeclarations | DemandExports | DemandSourceRecovery

	expected := map[string]DemandMask{
		"module":                                0,
		"module_path":                           0,
		"module_config":                         0,
		"module_owner_config":                   0,
		"fn":                                    wantFn,
		"fn_kind":                               wantFn,
		"fn_container":                          wantFn,
		"fn_exported":                           wantFn,
		"fn_async":                              wantFn,
		"fn_owner":                              wantFn,
		"fn_attribution_unsupported":            wantFn,
		"site":                                  wantSite,
		"site_owner":                            wantSite,
		"site_attribution_unsupported":          wantSite,
		"suspension_site":                       DemandFunctions | DemandSuspensions,
		"meta_access":                           DemandFunctions | DemandAccesses,
		"ambient_source":                        0,
		"ambient_use":                           DemandFunctions | DemandAmbient,
		"ambient_key":                           DemandFunctions | DemandAmbient,
		"ambient_dynamic":                       DemandFunctions | DemandAmbient,
		"ambient_write":                         DemandFunctions | DemandAmbient,
		"global_ref":                            DemandFunctions | DemandAmbient,
		"module_directive":                      0,
		"module_parse_error":                    0,
		"config_adjusted":                       0,
		"import_edge":                           wantImport,
		"import_form":                           wantImport,
		"import_internal":                       wantImport,
		"import_unresolved":                     wantImport,
		"import_package":                        wantImport,
		"import_ambient":                        wantImport,
		"import_ambient_origin":                 wantImport,
		"import_type_only":                      wantImport,
		"import_retained":                       wantImport,
		"import_symbol":                         wantImport,
		"import_symbol_type_only":               wantImport,
		"import_opaque":                         wantImport,
		"type_ref":                              DemandFunctions | DemandTypeRefs,
		"type_ref_target":                       DemandFunctions | DemandTypeRefs,
		"type_assertion":                        wantAssertion,
		"type_assertion_const":                  wantAssertion,
		"type_assertion_operand":                wantAssertion,
		"type_assertion_target":                 wantType,
		"type_assertion_source":                 wantType,
		"call_site":                             wantCall,
		"call_edge":                             wantCall,
		"external_call":                         wantCall,
		"call_unresolved":                       wantCall,
		"call_declaration":                      wantCallDecl,
		"call_declaration_incomplete":           wantCallDecl,
		"call_arg":                              wantArg,
		"call_args_incomplete":                  wantArg,
		"param_ref":                             wantParamRef,
		"param_ref_unsupported":                 wantParamRef,
		"param_assigned":                        DemandFunctions | DemandParameterBindings,
		"declaration_member":                    wantDecl,
		"fn_ref":                                DemandFunctions | DemandFunctionRefs,
		"fn_value_escape":                       wantCall,
		"fn_value_escape_target":                wantCall,
		"fn_value_escape_unknown":               wantCall,
		"param_call":                            wantParamUse,
		"param_escape":                          wantParamUse,
		"call_arg_fn":                           wantArgFn,
		"call_arg_param":                        wantArgBind,
		"call_arg_none":                         wantArgBind,
		"fn_signature":                          wantSig,
		"signature_arity":                       wantSig,
		"signature_param":                       wantType,
		"signature_param_optional":              wantSig,
		"signature_param_rest":                  wantSig,
		"signature_returns":                     wantType,
		"signature_complete":                    wantSig,
		"signature_incomplete":                  wantSig,
		"fn_signature_omitted":                  wantFn,
		"type_kind":                             wantType,
		"type_named":                            wantType,
		"type_origin_kind":                      wantType,
		"type_arg":                              wantType,
		"type_arg_optional":                     wantType,
		"type_arg_rest":                         wantType,
		"type_readonly":                         wantType,
		"type_member":                           wantType,
		"type_literal":                          wantType,
		"type_param_name":                       wantType,
		"type_prop":                             wantType,
		"type_prop_optional":                    wantType,
		"type_prop_readonly":                    wantType,
		"type_prop_visibility":                  wantType,
		"type_sig_param":                        wantType,
		"type_sig_param_optional":               wantType,
		"type_sig_param_rest":                   wantType,
		"type_sig_returns":                      wantType,
		"type_incomplete":                       wantType,
		"type_display":                          wantType,
		"declaration":                           wantDecl,
		"declaration_origin":                    wantDecl,
		"declaration_metadata_incomplete":       wantDecl,
		"declaration_type_subject":              wantDeclType,
		"declaration_type":                      wantDeclType,
		"declaration_type_incomplete":           wantDeclType,
		"declaration_fn":                        wantDecl,
		"module_export":                         wantExport,
		"export_target":                         wantExport,
		"export_via":                            DemandExports | DemandImports,
		"export_reexport":                       DemandExports | DemandImports,
		"export_incomplete":                     wantExport,
		"module_exports_incomplete":             wantExport,
		"declaration_source_candidate":          wantCorr,
		"declaration_source":                    wantCorr,
		"declaration_source_outcome":            wantCorr,
		"source_endpoint":                       wantCorr,
		"source_endpoint_incomplete":            wantCorr,
		"source_config_adjusted":                DemandSourceRecovery,
		"source_entry":                          DemandSourceRecovery,
		"source_entry_tsconfig":                 DemandSourceRecovery,
		"source_entry_applied":                  DemandSourceRecovery,
		"source_entry_unapplied":                DemandSourceRecovery,
		"source_entry_incomplete":               DemandSourceRecovery,
		"source_binding_attempt":                DemandSourceRecovery,
		"source_binding":                        DemandSourceRecovery,
		"source_binding_checked_decl":           wantCorr,
		"source_binding_source_decl":            wantCorr,
		"source_binding_incomplete":             wantCorr,
		"location":                              wantLocation,
		"declaration_initializer_fn":            wantDeclInit,
		"declaration_initializer_fn_incomplete": wantDeclInit,
	}

	if len(expected) != len(relationDemand) {
		t.Fatalf("parity table has %d relations, relationDemand has %d", len(expected), len(relationDemand))
	}
	for name, want := range expected {
		if got := demandForRelations([]string{name}); got != want {
			t.Errorf("demandForRelations(%q) = %#x, want %#x", name, got, want)
		}
	}
	if got := demandForRelations(MappedRelationsForTest()); got != allDemand {
		t.Fatalf("union of all mapped relations = %#x, want %#x", got, allDemand)
	}

	representatives := []string{
		"module", "fn", "fn_signature", "import_edge", "call_edge", "call_declaration",
		"declaration", "module_export", "type_kind", "declaration_type", "site", "location",
		"call_arg", "param_ref", "param_assigned", "declaration_initializer_fn",
		"type_assertion", "param_call", "call_arg_none", "call_arg_fn",
		"source_entry", "declaration_source", "export_via", "fn_ref", "type_ref",
		"suspension_site", "meta_access", "ambient_use",
	}
	for _, a := range representatives {
		for _, b := range representatives {
			want := expected[a] | expected[b]
			if got := demandForRelations([]string{a, b}); got != want {
				t.Fatalf("demandForRelations(%q, %q) = %#x, want %#x", a, b, got, want)
			}
		}
	}
}

func TestEmptyNonNilDemandStillCollectsModulesDirectivesParseErrorsAndCompilerInputs(t *testing.T) {
	root := t.TempDir()
	files := writeWorkspace(t, root, map[string]string{
		"src/good.ts":   `"use client"; export function helper() { return 1; }`,
		"src/broken.ts": `export function broken( {`,
	})
	var visits semanticOperationVisits
	attempt, err := buildSnapshotAttempt(context.Background(), BuildSnapshotRequest{
		WorkspaceRoot: root, Files: files, RequestedRelations: []string{},
	}, &snapshotExtraction{}, &visits)
	if err != nil {
		t.Fatal(err)
	}
	if visits != (semanticOperationVisits{}) {
		t.Fatalf("empty demand ran semantic collectors: %+v", visits)
	}
	if len(attempt.Modules) != 2 || len(attempt.Directives) == 0 || len(attempt.ParseErrors) == 0 {
		t.Fatalf("empty demand missed unconditional module data: modules=%d directives=%d parseErrors=%d",
			len(attempt.Modules), len(attempt.Directives), len(attempt.ParseErrors))
	}
	if len(attempt.Functions) != 0 || len(attempt.Exports) != 0 || len(attempt.CallsUnresolved) != 0 {
		t.Fatalf("empty demand populated semantic facts: functions=%d exports=%d", len(attempt.Functions), len(attempt.Exports))
	}
	snap, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{
		WorkspaceRoot: root, Files: files, RequestedRelations: []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.CompilerInputs) == 0 || len(snap.Modules) != 2 || len(snap.Directives) == 0 || len(snap.ParseErrors) == 0 {
		t.Fatalf("BuildSnapshot with empty demand missed base outputs: inputs=%d modules=%d directives=%d parseErrors=%d",
			len(snap.CompilerInputs), len(snap.Modules), len(snap.Directives), len(snap.ParseErrors))
	}
}

func TestDeclarationFileDoesNotDisableRuntimeFunctionRefs(t *testing.T) {
	root := t.TempDir()
	files := writeWorkspace(t, root, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"module":"preserve","moduleResolution":"bundler","strict":true},"include":["src/**/*.ts"]}`,
		"src/a_types.d.ts": `export declare function declared(): number;
export declare const ref: typeof declared;`,
		"src/b_runtime.ts": `export function helper() { return 1; }
function apply(fn: () => number) { return fn(); }
export function run() {
  const ref = helper;
  apply(helper);
  apply(() => 2);
  return ref;
}`,
	})
	for _, relations := range [][]string{{"fn_ref"}, {"fn_ref", "call_arg_fn"}} {
		var visits semanticOperationVisits
		snap, err := buildSnapshotAttempt(context.Background(), BuildSnapshotRequest{
			WorkspaceRoot: root, Files: files, RequestedRelations: relations,
		}, &snapshotExtraction{}, &visits)
		if err != nil {
			t.Fatal(err)
		}
		if len(snap.Modules) != 2 || snap.Modules[0].Path != "src/a_types.d.ts" || snap.Modules[1].Path != "src/b_runtime.ts" {
			t.Fatalf("expected .d.ts before runtime .ts, got modules=%+v", snap.Modules)
		}
		if visits.matchFnRef == 0 {
			t.Fatalf("relations=%v did not run matchFnRef on runtime file after .d.ts", relations)
		}
		runtimeRefs := 0
		for _, ref := range snap.FnRefs {
			if ref.FromPath == "src/a_types.d.ts" {
				t.Fatalf("unexpected fn_ref in declaration file: %+v", ref)
			}
			if ref.FromPath == "src/b_runtime.ts" {
				runtimeRefs++
			}
		}
		if runtimeRefs < 3 {
			t.Fatalf("relations=%v expected runtime fn_refs after .d.ts, got %d: %+v", relations, runtimeRefs, snap.FnRefs)
		}
		if slices.Contains(relations, "call_arg_fn") && len(snap.ArgumentFunctions) != 2 {
			t.Fatalf("expected 2 argument function bindings in runtime file after .d.ts, got %+v", snap.ArgumentFunctions)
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
		}, &snapshotExtraction{}, &visits)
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
		visits.parameterBindings == 0 || visits.declarationInitializers == 0 ||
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
				if visits.parameterBindings != 0 || !reflect.DeepEqual(snap.CallArguments, full.CallArguments) {
					t.Fatalf("isolated call arguments: %+v", visits)
				}
			case "fn_owner":
				ownersEqual := len(snap.Functions) == len(full.Functions)
				for i := 0; ownersEqual && i < len(snap.Functions); i++ {
					ownersEqual = snap.Functions[i].SemanticKey == full.Functions[i].SemanticKey &&
						snap.Functions[i].Owner == full.Functions[i].Owner &&
						snap.Functions[i].UnsupportedReason == full.Functions[i].UnsupportedReason
				}
				if visits != (semanticOperationVisits{}) ||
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
					if !hasSite(snap.Sites, item.Site) || item.Target != "" || item.Source != "" {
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

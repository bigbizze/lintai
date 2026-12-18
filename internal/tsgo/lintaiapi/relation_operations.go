package lintaiapi

// DemandMask is a bitmask of private semantic collection families derived from
// requested relations.
type DemandMask uint64

const (
	DemandFunctions DemandMask = 1 << iota
	DemandImports
	DemandCalls
	DemandCallDeclarations
	DemandFunctionRefs
	DemandTypeRefs
	DemandAccesses
	DemandAmbient
	DemandSuspensions
	DemandExports
	DemandSignatures
	DemandDeclarationTypes
	DemandTypeStructure
	DemandSourceRecovery

	// DemandArguments registers argument sites; DemandParameterBindings resolves
	// argument identifiers and parameter assignments with the checker.
	DemandArguments
	DemandParameterBindings
	DemandDeclarationInitializers
	DemandAssertions

	// Callback binding families: parameter calls and transfers, absent and
	// forwarded arguments, and function arguments.
	DemandParameterUses
	DemandArgumentBindings
	DemandArgumentFunctions
)

const allDemand = DemandFunctions | DemandImports | DemandCalls | DemandCallDeclarations |
	DemandFunctionRefs | DemandTypeRefs | DemandAccesses | DemandAmbient |
	DemandSuspensions | DemandExports | DemandSignatures | DemandDeclarationTypes |
	DemandTypeStructure | DemandSourceRecovery | DemandArguments | DemandParameterBindings |
	DemandDeclarationInitializers | DemandAssertions | DemandParameterUses |
	DemandArgumentBindings | DemandArgumentFunctions

func (m DemandMask) has(bit DemandMask) bool {
	return m&bit != 0
}

func (m DemandMask) needsParameterIndex() bool {
	return m&(DemandParameterBindings|DemandParameterUses|DemandArgumentBindings) != 0
}

func (m DemandMask) needsWalkFacts() bool {
	return m&(DemandImports|DemandCalls|DemandFunctionRefs|DemandTypeRefs|
		DemandAccesses|DemandAmbient|DemandSuspensions|DemandAssertions|
		DemandArguments) != 0
}

// The groups keep the table below explicit while documenting shared roots.
// Type rows need signature, exported-declaration and assertion roots so that
// their structure and locations do not depend on which root first exposed a
// type. Every entry with DemandTypeStructure therefore also has DemandAssertions.
const (
	functionDemand        = DemandFunctions
	signatureDemand       = DemandFunctions | DemandSignatures
	importDemand          = DemandImports
	callDemand            = DemandFunctions | DemandCalls
	callDeclarationDemand = DemandFunctions | DemandCalls | DemandCallDeclarations
	declarationDemand     = DemandFunctions | DemandCalls | DemandCallDeclarations | DemandExports
	exportDemand          = DemandExports
	typeDemand            = DemandFunctions | DemandExports | DemandSignatures | DemandDeclarationTypes | DemandTypeStructure | DemandAssertions
	declarationTypeDemand = DemandFunctions | DemandCalls | DemandCallDeclarations | DemandExports |
		DemandSignatures | DemandDeclarationTypes | DemandTypeStructure | DemandAssertions
	siteDemand = DemandFunctions | DemandImports | DemandCalls | DemandFunctionRefs | DemandTypeRefs |
		DemandAccesses | DemandAmbient | DemandSuspensions | DemandExports | DemandArguments | DemandAssertions
	locationDemand = DemandFunctions | DemandImports | DemandCalls | DemandCallDeclarations | DemandFunctionRefs |
		DemandTypeRefs | DemandAccesses | DemandAmbient | DemandSuspensions | DemandExports |
		DemandSignatures | DemandDeclarationTypes | DemandTypeStructure | DemandArguments | DemandAssertions
	argumentDemand               = DemandFunctions | DemandCalls | DemandArguments
	parameterReferenceDemand     = DemandFunctions | DemandCalls | DemandArguments | DemandParameterBindings
	declarationInitializerDemand = DemandFunctions | DemandExports | DemandDeclarationInitializers
	assertionDemand              = DemandFunctions | DemandAssertions
	// Each callback binding family has its own bit, so existing relations
	// never start it. Function arguments are bound when their fn_ref is recorded.
	parameterUseDemand     = DemandFunctions | DemandCalls | DemandParameterUses
	argumentBindingDemand  = DemandFunctions | DemandCalls | DemandArgumentBindings
	argumentFunctionDemand = DemandFunctions | DemandCalls | DemandFunctionRefs | DemandArgumentFunctions
	// Maps may start at ordinary call declarations as well as export targets.
	correspondenceDemand = DemandFunctions | DemandCalls | DemandCallDeclarations | DemandExports | DemandSourceRecovery
)

// Every key is a local base relation in backend/typescript/schema.mg. Unknown
// names deliberately fall back to allDemand, rather than losing facts.
var relationDemand = map[string]DemandMask{
	"module":                          0,
	"module_path":                     0,
	"module_config":                   0,
	"module_owner_config":             0,
	"fn":                              functionDemand,
	"fn_kind":                         functionDemand,
	"fn_container":                    functionDemand,
	"fn_exported":                     functionDemand,
	"fn_async":                        functionDemand,
	"fn_owner":                        functionDemand,
	"fn_attribution_unsupported":      functionDemand,
	"site":                            siteDemand,
	"site_owner":                      siteDemand,
	"site_attribution_unsupported":    siteDemand,
	"suspension_site":                 DemandFunctions | DemandSuspensions,
	"meta_access":                     DemandFunctions | DemandAccesses,
	"ambient_source":                  0,
	"ambient_use":                     DemandFunctions | DemandAmbient,
	"ambient_key":                     DemandFunctions | DemandAmbient,
	"ambient_dynamic":                 DemandFunctions | DemandAmbient,
	"ambient_write":                   DemandFunctions | DemandAmbient,
	"global_ref":                      DemandFunctions | DemandAmbient,
	"module_directive":                0,
	"module_parse_error":              0,
	"config_adjusted":                 0,
	"import_edge":                     importDemand,
	"import_form":                     importDemand,
	"import_internal":                 importDemand,
	"import_unresolved":               importDemand,
	"import_package":                  importDemand,
	"import_ambient":                  importDemand,
	"import_ambient_origin":           importDemand,
	"import_type_only":                importDemand,
	"import_retained":                 importDemand,
	"import_symbol":                   importDemand,
	"import_symbol_type_only":         importDemand,
	"import_opaque":                   importDemand,
	"type_ref":                        DemandFunctions | DemandTypeRefs,
	"type_ref_target":                 DemandFunctions | DemandTypeRefs,
	"type_assertion":                  assertionDemand,
	"type_assertion_const":            assertionDemand,
	"type_assertion_operand":          assertionDemand,
	"type_assertion_target":           typeDemand,
	"type_assertion_source":           typeDemand,
	"call_site":                       callDemand,
	"call_edge":                       callDemand,
	"external_call":                   callDemand,
	"call_unresolved":                 callDemand,
	"call_declaration":                callDeclarationDemand,
	"call_declaration_incomplete":     callDeclarationDemand,
	"call_arg":                        argumentDemand,
	"call_args_incomplete":            argumentDemand,
	"param_ref":                       parameterReferenceDemand,
	"param_ref_unsupported":           parameterReferenceDemand,
	"param_assigned":                  DemandFunctions | DemandParameterBindings,
	"declaration_member":              declarationDemand,
	"fn_ref":                          DemandFunctions | DemandFunctionRefs,
	"fn_value_escape":                 callDemand,
	"fn_value_escape_target":          callDemand,
	"fn_value_escape_unknown":         callDemand,
	"param_call":                      parameterUseDemand,
	"param_escape":                    parameterUseDemand,
	"call_arg_fn":                     argumentFunctionDemand,
	"call_arg_param":                  argumentBindingDemand,
	"call_arg_none":                   argumentBindingDemand,
	"fn_signature":                    signatureDemand,
	"signature_arity":                 signatureDemand,
	"signature_param":                 typeDemand,
	"signature_param_optional":        signatureDemand,
	"signature_param_rest":            signatureDemand,
	"signature_returns":               typeDemand,
	"signature_complete":              signatureDemand,
	"signature_incomplete":            signatureDemand,
	"fn_signature_omitted":            functionDemand,
	"type_kind":                       typeDemand,
	"type_named":                      typeDemand,
	"type_origin_kind":                typeDemand,
	"type_arg":                        typeDemand,
	"type_arg_optional":               typeDemand,
	"type_arg_rest":                   typeDemand,
	"type_readonly":                   typeDemand,
	"type_member":                     typeDemand,
	"type_literal":                    typeDemand,
	"type_param_name":                 typeDemand,
	"type_prop":                       typeDemand,
	"type_prop_optional":              typeDemand,
	"type_prop_readonly":              typeDemand,
	"type_prop_visibility":            typeDemand,
	"type_sig_param":                  typeDemand,
	"type_sig_param_optional":         typeDemand,
	"type_sig_param_rest":             typeDemand,
	"type_sig_returns":                typeDemand,
	"type_incomplete":                 typeDemand,
	"type_display":                    typeDemand,
	"declaration":                     declarationDemand,
	"declaration_origin":              declarationDemand,
	"declaration_metadata_incomplete": declarationDemand,
	"declaration_type_subject":        declarationTypeDemand,
	"declaration_type":                declarationTypeDemand,
	"declaration_type_incomplete":     declarationTypeDemand,
	"declaration_fn":                  declarationDemand,
	"module_export":                   exportDemand,
	"export_target":                   exportDemand,
	// Re-export syntax shares the import site and its module-reference tracking key.
	"export_via":                   DemandExports | DemandImports,
	"export_reexport":              DemandExports | DemandImports,
	"export_incomplete":            exportDemand,
	"module_exports_incomplete":    exportDemand,
	"declaration_source_candidate": correspondenceDemand,
	"declaration_source":           correspondenceDemand,
	"declaration_source_outcome":   correspondenceDemand,
	"source_endpoint":              correspondenceDemand,
	"source_endpoint_incomplete":   correspondenceDemand,
	"source_config_adjusted":       DemandSourceRecovery,
	"source_entry":                 DemandSourceRecovery,
	"source_entry_tsconfig":        DemandSourceRecovery,
	"source_entry_applied":         DemandSourceRecovery,
	"source_entry_unapplied":       DemandSourceRecovery,
	"source_entry_incomplete":      DemandSourceRecovery,
	"source_binding_attempt":       DemandSourceRecovery,
	"source_binding":               DemandSourceRecovery,
	"source_binding_checked_decl":  correspondenceDemand,
	"source_binding_source_decl":   correspondenceDemand,
	"source_binding_incomplete":    correspondenceDemand,
	"location":                     locationDemand,

	// Initializers classify export-target variables without walkFacts.
	"declaration_initializer_fn":            declarationInitializerDemand,
	"declaration_initializer_fn_incomplete": declarationInitializerDemand,
}

func demandForRelations(relations []string) DemandMask {
	if relations == nil {
		return allDemand
	}
	var mask DemandMask
	for _, relation := range relations {
		demand, ok := relationDemand[relation]
		if !ok {
			return allDemand
		}
		mask |= demand
	}
	return mask
}

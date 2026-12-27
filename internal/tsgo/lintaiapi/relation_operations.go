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
	DemandMembership
	demandBitLimit
)

const allDemand = demandBitLimit - 1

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

// demandRequires records direct prerequisite families so relation rows name
// only their own family and demandForRelations closes masks once. Type rows
// need signature, exported-declaration and assertion roots so their structure
// and locations do not depend on which root first exposed a type.
var demandRequires = map[DemandMask]DemandMask{
	DemandCalls:                   DemandFunctions,
	DemandCallDeclarations:        DemandCalls,
	DemandFunctionRefs:            DemandFunctions,
	DemandTypeRefs:                DemandFunctions,
	DemandAccesses:                DemandFunctions,
	DemandAmbient:                 DemandFunctions,
	DemandSuspensions:             DemandFunctions,
	DemandSignatures:              DemandFunctions,
	DemandDeclarationTypes:        DemandExports | DemandTypeStructure,
	DemandTypeStructure:           DemandSignatures | DemandDeclarationTypes | DemandAssertions,
	DemandArguments:               DemandCalls,
	DemandParameterBindings:       DemandFunctions,
	DemandDeclarationInitializers: DemandFunctions | DemandExports,
	DemandAssertions:              DemandFunctions,
	DemandParameterUses:           DemandCalls,
	DemandArgumentBindings:        DemandCalls,
	DemandArgumentFunctions:       DemandCalls | DemandFunctionRefs,
}

func closeDemand(mask DemandMask) DemandMask {
	for {
		expanded := mask
		for bit, required := range demandRequires {
			if expanded&bit != 0 {
				expanded |= required
			}
		}
		if expanded == mask {
			return mask
		}
		mask = expanded
	}
}

const (
	declarationDemand        = DemandCallDeclarations | DemandExports
	declarationTypeDemand    = DemandCallDeclarations | DemandDeclarationTypes
	siteDemand               = DemandImports | DemandCalls | DemandArguments | DemandFunctionRefs | DemandTypeRefs | DemandAccesses | DemandAmbient | DemandSuspensions | DemandExports | DemandAssertions
	locationDemand           = siteDemand | DemandCallDeclarations | DemandTypeStructure
	parameterReferenceDemand = DemandArguments | DemandParameterBindings
	// Maps may start at ordinary call declarations as well as export targets.
	correspondenceDemand = declarationDemand | DemandSourceRecovery
)

// Every key is a local base relation in backend/typescript/schema.mg. Unknown
// names deliberately fall back to allDemand, rather than losing facts.
var relationDemand = map[string]DemandMask{
	"module":                          0,
	"module_path":                     0,
	"module_config":                   DemandMembership,
	"module_owner_config":             0,
	"fn":                              DemandFunctions,
	"fn_kind":                         DemandFunctions,
	"fn_container":                    DemandFunctions,
	"fn_exported":                     DemandFunctions,
	"fn_async":                        DemandFunctions,
	"fn_owner":                        DemandFunctions,
	"fn_attribution_unsupported":      DemandFunctions,
	"site":                            siteDemand,
	"site_owner":                      siteDemand,
	"site_attribution_unsupported":    siteDemand,
	"suspension_site":                 DemandSuspensions,
	"meta_access":                     DemandAccesses,
	"ambient_source":                  0,
	"ambient_use":                     DemandAmbient,
	"ambient_key":                     DemandAmbient,
	"ambient_dynamic":                 DemandAmbient,
	"ambient_write":                   DemandAmbient,
	"global_ref":                      DemandAmbient,
	"module_directive":                0,
	"module_parse_error":              0,
	"config_adjusted":                 0,
	"import_edge":                     DemandImports,
	"import_form":                     DemandImports,
	"import_internal":                 DemandImports,
	"import_unresolved":               DemandImports,
	"import_package":                  DemandImports,
	"import_ambient":                  DemandImports,
	"import_ambient_origin":           DemandImports,
	"import_type_only":                DemandImports,
	"import_retained":                 DemandImports,
	"import_symbol":                   DemandImports,
	"import_symbol_type_only":         DemandImports,
	"import_opaque":                   DemandImports,
	"type_ref":                        DemandTypeRefs,
	"type_ref_target":                 DemandTypeRefs,
	"type_assertion":                  DemandAssertions,
	"type_assertion_const":            DemandAssertions,
	"type_assertion_operand":          DemandAssertions,
	"type_assertion_target":           DemandTypeStructure,
	"type_assertion_source":           DemandTypeStructure,
	"call_site":                       DemandCalls,
	"call_edge":                       DemandCalls,
	"external_call":                   DemandCalls,
	"call_unresolved":                 DemandCalls,
	"call_declaration":                DemandCallDeclarations,
	"call_declaration_incomplete":     DemandCallDeclarations,
	"call_arg":                        DemandArguments,
	"call_args_incomplete":            DemandArguments,
	"param_ref":                       parameterReferenceDemand,
	"param_ref_unsupported":           parameterReferenceDemand,
	"param_assigned":                  DemandParameterBindings,
	"declaration_member":              declarationDemand,
	"fn_ref":                          DemandFunctionRefs,
	"fn_value_escape":                 DemandCalls,
	"fn_value_escape_target":          DemandCalls,
	"fn_value_escape_unknown":         DemandCalls,
	"param_call":                      DemandParameterUses,
	"param_escape":                    DemandParameterUses,
	"call_arg_fn":                     DemandArgumentFunctions,
	"call_arg_param":                  DemandArgumentBindings,
	"call_arg_none":                   DemandArgumentBindings,
	"fn_signature":                    DemandSignatures,
	"signature_arity":                 DemandSignatures,
	"signature_param":                 DemandTypeStructure,
	"signature_param_optional":        DemandSignatures,
	"signature_param_rest":            DemandSignatures,
	"signature_returns":               DemandTypeStructure,
	"signature_complete":              DemandSignatures,
	"signature_incomplete":            DemandSignatures,
	"fn_signature_omitted":            DemandFunctions,
	"type_kind":                       DemandTypeStructure,
	"type_named":                      DemandTypeStructure,
	"type_origin_kind":                DemandTypeStructure,
	"type_arg":                        DemandTypeStructure,
	"type_arg_optional":               DemandTypeStructure,
	"type_arg_rest":                   DemandTypeStructure,
	"type_readonly":                   DemandTypeStructure,
	"type_member":                     DemandTypeStructure,
	"type_literal":                    DemandTypeStructure,
	"type_param_name":                 DemandTypeStructure,
	"type_prop":                       DemandTypeStructure,
	"type_prop_optional":              DemandTypeStructure,
	"type_prop_readonly":              DemandTypeStructure,
	"type_prop_visibility":            DemandTypeStructure,
	"type_sig_param":                  DemandTypeStructure,
	"type_sig_param_optional":         DemandTypeStructure,
	"type_sig_param_rest":             DemandTypeStructure,
	"type_sig_returns":                DemandTypeStructure,
	"type_incomplete":                 DemandTypeStructure,
	"type_display":                    DemandTypeStructure,
	"declaration":                     declarationDemand,
	"declaration_origin":              declarationDemand,
	"declaration_metadata_incomplete": declarationDemand,
	"declaration_type_subject":        declarationTypeDemand,
	"declaration_type":                declarationTypeDemand,
	"declaration_type_incomplete":     declarationTypeDemand,
	"declaration_fn":                  declarationDemand,
	"module_export":                   DemandExports,
	"export_target":                   DemandExports,
	// Re-export syntax shares the import site and its module-reference tracking key.
	"export_via":                   DemandExports | DemandImports,
	"export_reexport":              DemandExports | DemandImports,
	"export_incomplete":            DemandExports,
	"module_exports_incomplete":    DemandExports,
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
	"declaration_initializer_fn":            DemandDeclarationInitializers,
	"declaration_initializer_fn_incomplete": DemandDeclarationInitializers,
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
	return closeDemand(mask)
}

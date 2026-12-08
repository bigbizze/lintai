package lintaiapi

func allSemanticOperations() semanticOperations {
	return semanticOperations{
		functions: true, imports: true, calls: true, callDeclarations: true,
		functionRefs: true, typeRefs: true, accesses: true, ambient: true,
		suspensions: true, exports: true, signatures: true, declarationTypes: true,
		typeStructure: true, sourceRecovery: true, arguments: true, parameterBindings: true,
		functionOwners: true, declarationInitializers: true, assertions: true, assertionTypes: true,
		enclosures: true, parameterUses: true, argumentBindings: true, argumentFunctions: true,
	}
}

// The groups keep the table below explicit while documenting shared roots.
// Type rows need signature, exported-declaration and assertion roots so that
// their structure and locations do not depend on which root first exposed a
// type. Every entry with typeStructure therefore also has assertionTypes.
var (
	functionOperations        = semanticOperations{functions: true}
	signatureOperations       = semanticOperations{functions: true, signatures: true}
	importOperations          = semanticOperations{imports: true}
	callOperations            = semanticOperations{functions: true, calls: true}
	callDeclarationOperations = semanticOperations{
		functions: true, calls: true, callDeclarations: true,
	}
	declarationOperations = semanticOperations{
		functions: true, calls: true, callDeclarations: true, exports: true,
	}
	exportOperations = semanticOperations{exports: true}
	typeOperations   = semanticOperations{
		functions: true, exports: true, signatures: true, declarationTypes: true, typeStructure: true,
		assertions: true, assertionTypes: true,
	}
	declarationTypeOperations = semanticOperations{
		functions: true, calls: true, callDeclarations: true, exports: true,
		signatures: true, declarationTypes: true, typeStructure: true,
		assertions: true, assertionTypes: true,
	}
	siteOperations = semanticOperations{
		functions: true, imports: true, calls: true, functionRefs: true, typeRefs: true,
		accesses: true, ambient: true, suspensions: true, exports: true, arguments: true,
		assertions: true,
	}
	locationOperations = semanticOperations{
		functions: true, imports: true, calls: true, callDeclarations: true, functionRefs: true,
		typeRefs: true, accesses: true, ambient: true, suspensions: true, exports: true,
		signatures: true, declarationTypes: true, typeStructure: true, arguments: true,
		assertions: true, assertionTypes: true,
	}
	argumentOperations               = semanticOperations{functions: true, calls: true, arguments: true}
	parameterReferenceOperations     = semanticOperations{functions: true, calls: true, arguments: true, parameterBindings: true}
	functionOwnerOperations          = semanticOperations{functions: true, functionOwners: true}
	declarationInitializerOperations = semanticOperations{functions: true, exports: true, declarationInitializers: true}
	assertionOperations              = semanticOperations{functions: true, assertions: true}
	assertionTypeOperations          = semanticOperations{functions: true, assertions: true, assertionTypes: true}
	// Each callback binding family has its own flag, so existing relations
	// never start it. Function arguments are validated against their fn_ref.
	enclosureOperations        = semanticOperations{functions: true, enclosures: true}
	parameterUseOperations     = semanticOperations{functions: true, calls: true, parameterUses: true}
	argumentBindingOperations  = semanticOperations{functions: true, calls: true, argumentBindings: true}
	argumentFunctionOperations = semanticOperations{functions: true, calls: true, functionRefs: true, argumentFunctions: true}
	// Maps may start at ordinary call declarations as well as export targets.
	correspondenceOperations = semanticOperations{
		functions: true, calls: true, callDeclarations: true, exports: true, sourceRecovery: true,
	}
)

// Every key is a local base relation in backend/typescript/schema.mg. Unknown
// names deliberately fall back to all operations, rather than losing facts.
var relationOperations = map[string]semanticOperations{
	"module":                          {},
	"module_path":                     {},
	"module_config":                   {},
	"module_owner_config":             {},
	"fn":                              functionOperations,
	"fn_kind":                         functionOperations,
	"fn_container":                    functionOperations,
	"fn_exported":                     functionOperations,
	"fn_async":                        functionOperations,
	"fn_owner":                        functionOwnerOperations,
	"fn_attribution_unsupported":      functionOwnerOperations,
	"site":                            siteOperations,
	"site_owner":                      siteOperations,
	"site_attribution_unsupported":    siteOperations,
	"suspension_site":                 {functions: true, suspensions: true},
	"meta_access":                     {functions: true, accesses: true},
	"ambient_source":                  {},
	"ambient_use":                     {functions: true, ambient: true},
	"ambient_key":                     {functions: true, ambient: true},
	"ambient_dynamic":                 {functions: true, ambient: true},
	"ambient_write":                   {functions: true, ambient: true},
	"global_ref":                      {functions: true, ambient: true},
	"module_directive":                {},
	"module_parse_error":              {},
	"config_adjusted":                 {},
	"import_edge":                     importOperations,
	"import_form":                     importOperations,
	"import_internal":                 importOperations,
	"import_unresolved":               importOperations,
	"import_package":                  importOperations,
	"import_ambient":                  importOperations,
	"import_ambient_origin":           importOperations,
	"import_type_only":                importOperations,
	"import_retained":                 importOperations,
	"import_symbol":                   importOperations,
	"import_symbol_type_only":         importOperations,
	"import_opaque":                   importOperations,
	"type_ref":                        {functions: true, typeRefs: true},
	"type_ref_target":                 {functions: true, typeRefs: true},
	"type_assertion":                  assertionOperations,
	"type_assertion_const":            assertionOperations,
	"type_assertion_operand":          assertionOperations,
	"type_assertion_incomplete":       assertionTypeOperations,
	"type_assertion_target":           typeOperations,
	"type_assertion_source":           typeOperations,
	"call_site":                       callOperations,
	"call_edge":                       callOperations,
	"external_call":                   callOperations,
	"call_unresolved":                 callOperations,
	"call_declaration":                callDeclarationOperations,
	"call_declaration_incomplete":     callDeclarationOperations,
	"call_arg":                        argumentOperations,
	"call_args_incomplete":            argumentOperations,
	"param_ref":                       parameterReferenceOperations,
	"param_ref_unsupported":           parameterReferenceOperations,
	"param_assigned":                  {functions: true, parameterBindings: true},
	"declaration_member":              declarationOperations,
	"fn_ref":                          {functions: true, functionRefs: true},
	"fn_value_escape":                 callOperations,
	"fn_value_escape_target":          callOperations,
	"fn_value_escape_unknown":         callOperations,
	"fn_encloses":                     enclosureOperations,
	"param_call":                      parameterUseOperations,
	"param_escape":                    parameterUseOperations,
	"call_arg_fn":                     argumentFunctionOperations,
	"call_arg_param":                  argumentBindingOperations,
	"call_arg_none":                   argumentBindingOperations,
	"fn_signature":                    signatureOperations,
	"signature_arity":                 signatureOperations,
	"signature_param":                 typeOperations,
	"signature_param_optional":        signatureOperations,
	"signature_param_rest":            signatureOperations,
	"signature_returns":               typeOperations,
	"signature_complete":              signatureOperations,
	"signature_incomplete":            signatureOperations,
	"fn_signature_omitted":            functionOperations,
	"type_kind":                       typeOperations,
	"type_named":                      typeOperations,
	"type_origin_kind":                typeOperations,
	"type_arg":                        typeOperations,
	"type_arg_optional":               typeOperations,
	"type_arg_rest":                   typeOperations,
	"type_readonly":                   typeOperations,
	"type_member":                     typeOperations,
	"type_literal":                    typeOperations,
	"type_param_name":                 typeOperations,
	"type_prop":                       typeOperations,
	"type_prop_optional":              typeOperations,
	"type_prop_readonly":              typeOperations,
	"type_sig_param":                  typeOperations,
	"type_sig_param_optional":         typeOperations,
	"type_sig_param_rest":             typeOperations,
	"type_sig_returns":                typeOperations,
	"type_incomplete":                 typeOperations,
	"type_display":                    typeOperations,
	"declaration":                     declarationOperations,
	"declaration_origin":              declarationOperations,
	"declaration_metadata_incomplete": declarationOperations,
	"declaration_type_subject":        declarationTypeOperations,
	"declaration_type":                declarationTypeOperations,
	"declaration_type_incomplete":     declarationTypeOperations,
	"declaration_fn":                  declarationOperations,
	"module_export":                   exportOperations,
	"export_target":                   exportOperations,
	// Re-export syntax shares the import site and its module-reference tracking key.
	"export_via":                   {exports: true, imports: true},
	"export_reexport":              {exports: true, imports: true},
	"export_incomplete":            exportOperations,
	"module_exports_incomplete":    exportOperations,
	"declaration_source_candidate": correspondenceOperations,
	"declaration_source":           correspondenceOperations,
	"declaration_source_outcome":   correspondenceOperations,
	"source_endpoint":              correspondenceOperations,
	"source_endpoint_incomplete":   correspondenceOperations,
	"source_config_adjusted":       {sourceRecovery: true},
	"source_entry":                 {sourceRecovery: true},
	"source_entry_tsconfig":        {sourceRecovery: true},
	"source_entry_applied":         {sourceRecovery: true},
	"source_entry_unapplied":       {sourceRecovery: true},
	"source_entry_incomplete":      {sourceRecovery: true},
	"source_binding_attempt":       {sourceRecovery: true},
	"source_binding":               {sourceRecovery: true},
	"source_binding_checked_decl":  correspondenceOperations,
	"source_binding_source_decl":   correspondenceOperations,
	"source_binding_incomplete":    correspondenceOperations,
	"location":                     locationOperations,

	// Initializers classify export-target variables without walkFacts.
	"declaration_initializer_fn":            declarationInitializerOperations,
	"declaration_initializer_fn_incomplete": declarationInitializerOperations,
}

func operationsForRelations(relations []string) semanticOperations {
	if relations == nil {
		return allSemanticOperations()
	}
	var operations semanticOperations
	for _, relation := range relations {
		demand, ok := relationOperations[relation]
		if !ok {
			return allSemanticOperations()
		}
		operations.functions = operations.functions || demand.functions
		operations.imports = operations.imports || demand.imports
		operations.calls = operations.calls || demand.calls
		operations.callDeclarations = operations.callDeclarations || demand.callDeclarations
		operations.functionRefs = operations.functionRefs || demand.functionRefs
		operations.typeRefs = operations.typeRefs || demand.typeRefs
		operations.accesses = operations.accesses || demand.accesses
		operations.ambient = operations.ambient || demand.ambient
		operations.suspensions = operations.suspensions || demand.suspensions
		operations.exports = operations.exports || demand.exports
		operations.signatures = operations.signatures || demand.signatures
		operations.declarationTypes = operations.declarationTypes || demand.declarationTypes
		operations.typeStructure = operations.typeStructure || demand.typeStructure
		operations.sourceRecovery = operations.sourceRecovery || demand.sourceRecovery
		operations.arguments = operations.arguments || demand.arguments
		operations.parameterBindings = operations.parameterBindings || demand.parameterBindings
		operations.functionOwners = operations.functionOwners || demand.functionOwners
		operations.declarationInitializers = operations.declarationInitializers || demand.declarationInitializers
		operations.assertions = operations.assertions || demand.assertions
		operations.assertionTypes = operations.assertionTypes || demand.assertionTypes
		operations.enclosures = operations.enclosures || demand.enclosures
		operations.parameterUses = operations.parameterUses || demand.parameterUses
		operations.argumentBindings = operations.argumentBindings || demand.argumentBindings
		operations.argumentFunctions = operations.argumentFunctions || demand.argumentFunctions
	}
	return operations
}

func (operations semanticOperations) needsWalkFacts() bool {
	return operations.imports || operations.calls || operations.functionRefs || operations.typeRefs ||
		operations.accesses || operations.ambient || operations.suspensions || operations.assertions ||
		operations.arguments || operations.parameterBindings || operations.functionOwners
}

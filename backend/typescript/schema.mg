# TypeScript producer base relations and reporting roles.
# Allowed names omit the leading slash; ambient names come from the ambient registry.

Decl module(Module)
  descr [
    extensional(),
    doc("One entity per selected primary file."),
    arg(Module, "Module"),
    arg_role(Module, "entity"),
    arg_report_support(Module, "required")
  ].

Decl module_path(Module, File)
  descr [
    extensional(),
    doc("The primary module’s canonical file path."),
    arg(Module, "Module"),
    arg_role(Module, "entity"),
    arg_report_support(Module, "required"),
    arg(File, "File"),
    arg_role(File, "path")
  ].

Decl module_config(Module, Config)
  descr [
    extensional(),
    doc("Original root-file membership in the bounded ordinary config inventory."),
    arg(Module, "Module"),
    arg_role(Module, "entity"),
    arg_report_support(Module, "required"),
    arg(Config, "Config"),
    arg_role(Config, "path")
  ].

Decl module_owner_config(Module, Config)
  descr [
    extensional(),
    doc("Effective real config owner of a retained ordinary module; synthetic owners have no row."),
    arg(Module, "Module"),
    arg_role(Module, "entity"),
    arg_report_support(Module, "required"),
    arg(Config, "Config"),
    arg_role(Config, "path")
  ].

Decl fn(Fn, File, Name)
  descr [
    extensional(),
    doc("Collected implementation/ownership function in a primary file; display name is not identity."),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(File, "File"),
    arg_role(File, "path"),
    arg(Name, "Name")
  ].

Decl fn_kind(Fn, Kind)
  descr [
    extensional(),
    doc("One syntax kind: /function, /function_expression, /arrow_function, /method, /constructor, /get_accessor or /set_accessor."),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(Kind, "Kind"),
    arg_representation(Kind, "name"),
    arg_allowed_name(Kind, "function"),
    arg_allowed_name(Kind, "function_expression"),
    arg_allowed_name(Kind, "arrow_function"),
    arg_allowed_name(Kind, "method"),
    arg_allowed_name(Kind, "constructor"),
    arg_allowed_name(Kind, "get_accessor"),
    arg_allowed_name(Kind, "set_accessor")
  ].

Decl fn_container(Fn, Name)
  descr [
    extensional(),
    doc("Known containing class/object display name; absent when unnamed."),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(Name, "Name")
  ].

Decl fn_exported(Fn)
  descr [
    extensional(),
    doc("Syntactically exported collected function."),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required")
  ].

Decl fn_async(Fn)
  descr [
    extensional(),
    doc("Function has the async modifier; this is not a statement about every promise-returning function."),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required")
  ].

Decl fn_owner(Fn, Owner)
  descr [
    extensional(),
    doc("Unique representable lexical/execution owner of the function's creation: collected function or primary module."),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(Owner, "Owner"),
    arg_role(Owner, "entity"),
    arg_report_support(Owner, "required")
  ].

Decl fn_attribution_unsupported(Fn, Reason)
  descr [
    extensional(),
    doc("No representable owner for the function's creation; /instance_construction or /unsupported_context."),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "instance_construction"),
    arg_allowed_name(Reason, "unsupported_context")
  ].

Decl site(Site, File)
  descr [
    extensional(),
    doc("Primary syntax-event population defined in section 7.2, including type assertion expressions and call arguments."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(File, "File"),
    arg_role(File, "path")
  ].

Decl site_owner(Site, Owner)
  descr [
    extensional(),
    doc("Unique representable lexical/execution owner: collected function or primary module."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Owner, "Owner"),
    arg_role(Owner, "entity"),
    arg_report_support(Owner, "required")
  ].

Decl site_attribution_unsupported(Site, Reason)
  descr [
    extensional(),
    doc("No representable owner; /instance_construction or /unsupported_context."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "instance_construction"),
    arg_allowed_name(Reason, "unsupported_context")
  ].

Decl suspension_site(Site, Kind)
  descr [
    extensional(),
    doc("Ordinary /await, /for_await or /await_using syntax; not proof of execution."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Kind, "Kind"),
    arg_representation(Kind, "name"),
    arg_allowed_name(Kind, "await"),
    arg_allowed_name(Kind, "for_await"),
    arg_allowed_name(Kind, "await_using")
  ].

Decl meta_access(Site, AccessPath)
  descr [
    extensional(),
    doc("Observed import.meta member-access path."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(AccessPath, "AccessPath")
  ].

Decl ambient_source(Source, Capability)
  descr [
    extensional(),
    doc("Registered ambient-source/capability pair, independent of observed use."),
    arg(Source, "Source"),
    arg_representation(Source, "name"),
    arg(Capability, "Capability"),
    arg_representation(Capability, "name")
  ].

Decl ambient_use(Site, Source, Capability)
  descr [
    extensional(),
    doc("Use matching a registered ambient source. File/owner are obtained from source-site relations."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Source, "Source"),
    arg_representation(Source, "name"),
    arg(Capability, "Capability"),
    arg_representation(Capability, "name")
  ].

Decl ambient_key(Site, Key)
  descr [
    extensional(),
    doc("Static key used by an ambient read/write."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Key, "Key")
  ].

Decl ambient_dynamic(Site)
  descr [
    extensional(),
    doc("Ambient key is dynamic or the relevant ambient object escapes."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required")
  ].

Decl ambient_write(Site)
  descr [
    extensional(),
    doc("Ambient use assigns to or deletes a keyed member."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required")
  ].

Decl global_ref(Site, Name)
  descr [
    extensional(),
    doc("Value reference to the resolved global binding; same-spelled local variables do not qualify."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Name, "Name")
  ].

Decl module_directive(Site, Text)
  descr [
    extensional(),
    doc("Directive-prologue string in a primary module; no quotation marks in Text."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Text, "Text")
  ].

Decl module_parse_error(Site, Message)
  descr [
    extensional(),
    doc("First syntax diagnostic for a primary file. Other source facts can be incomplete while it exists."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Message, "Message")
  ].

Decl config_adjusted(Config, Option, Action)
  descr [
    extensional(),
    doc("Option adaptation in the fixed applicable-context domain; /removed, /rewritten or /replaced."),
    arg(Config, "Config"),
    arg_role(Config, "path"),
    arg(Option, "Option"),
    arg(Action, "Action"),
    arg_representation(Action, "name"),
    arg_allowed_name(Action, "removed"),
    arg_allowed_name(Action, "rewritten"),
    arg_allowed_name(Action, "replaced")
  ].

Decl import_edge(Site, From, To, Specifier)
  descr [
    extensional(),
    doc("String-literal module reference. From is source path; To is resolved workspace path for internal edges, otherwise specifier/origin data. To is never a module entity ID."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(From, "From"),
    arg_role(From, "path"),
    arg(To, "To"),
    arg(Specifier, "Specifier")
  ].

Decl import_form(Site, Form)
  descr [
    extensional(),
    doc("/static, /reexport, /dynamic, /require, /import_equals or /import_type."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Form, "Form"),
    arg_representation(Form, "name"),
    arg_allowed_name(Form, "static"),
    arg_allowed_name(Form, "reexport"),
    arg_allowed_name(Form, "dynamic"),
    arg_allowed_name(Form, "require"),
    arg_allowed_name(Form, "import_equals"),
    arg_allowed_name(Form, "import_type")
  ].

Decl import_internal(Site)
  descr [
    extensional(),
    doc("Resolves to a workspace file outside node_modules; target need not be a primary module."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required")
  ].

Decl import_unresolved(Site)
  descr [
    extensional(),
    doc("No resolved file or declared module under an observed context; not a missing collection result."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required")
  ].

Decl import_package(Site, Pkg)
  descr [
    extensional(),
    doc("Resolved physical package name, including workspace packages when applicable; ambient module declarations use import_ambient."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Pkg, "Package")
  ].

Decl import_ambient(Site, Module)
  descr [
    extensional(),
    doc("Import resolved to a declared ambient module without physical file resolution. Module is the declared module name (pattern for wildcards). An /ambient_module external_call uses the target declaration's module, which can differ when the imported module re-exports the target, so a name join can miss calls."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Module, "Module")
  ].

Decl import_ambient_origin(Site, OriginKind, Origin)
  descr [
    extensional(),
    doc("Declaring file or package origin of a resolved ambient module; multiple rows may appear under module augmentation."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(OriginKind, "OriginKind"),
    arg_representation(OriginKind, "name"),
    arg_allowed_name(OriginKind, "lib"),
    arg_allowed_name(OriginKind, "package"),
    arg_allowed_name(OriginKind, "declaration_file"),
    arg_allowed_name(OriginKind, "source_file"),
    arg(Origin, "Origin")
  ].

Decl import_type_only(Site)
  descr [
    extensional(),
    doc("Reference is exclusively type-oriented under the defined syntax classification."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required")
  ].

Decl import_retained(Site)
  descr [
    extensional(),
    doc("All-type named bindings whose statement is retained as a runtime load by verbatimModuleSyntax."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required")
  ].

Decl import_symbol(Site, Name, Kind)
  descr [
    extensional(),
    doc("Introduced binding; Kind is /default, /namespace or /named. Side-effect imports have no binding rows."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Name, "Name"),
    arg(Kind, "Kind"),
    arg_representation(Kind, "name"),
    arg_allowed_name(Kind, "default"),
    arg_allowed_name(Kind, "namespace"),
    arg_allowed_name(Kind, "named")
  ].

Decl import_symbol_type_only(Site, Name)
  descr [
    extensional(),
    doc("Named binding uses the type modifier."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Name, "Name")
  ].

Decl import_opaque(Site)
  descr [
    extensional(),
    doc("Dynamic import/require with a nonliteral specifier; no invented resolved edge."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required")
  ].

Decl type_ref(Site, Name)
  descr [
    extensional(),
    doc("Supported source type-reference syntax; not the expanded type graph."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Name, "Name")
  ].

Decl type_ref_target(Site, TargetFile)
  descr [
    extensional(),
    doc("Known workspace file declaring the referenced type."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(TargetFile, "TargetFile"),
    arg_role(TargetFile, "path")
  ].

Decl type_assertion(Site, Form)
  descr [
    extensional(),
    doc("Assertion expression in a primary file; /as, /angle_bracket, /non_null, /satisfies, /jsdoc_type or /jsdoc_satisfies."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Form, "Form"),
    arg_representation(Form, "name"),
    arg_allowed_name(Form, "as"),
    arg_allowed_name(Form, "angle_bracket"),
    arg_allowed_name(Form, "non_null"),
    arg_allowed_name(Form, "satisfies"),
    arg_allowed_name(Form, "jsdoc_type"),
    arg_allowed_name(Form, "jsdoc_satisfies")
  ].

Decl type_assertion_const(Site)
  descr [
    extensional(),
    doc("Const assertion; it has no target or source rows."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required")
  ].

Decl type_assertion_target(Site, Type)
  descr [
    extensional(),
    doc("Known asserted type: written type, satisfies constraint or non-null result."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional")
  ].

Decl type_assertion_source(Site, Type)
  descr [
    extensional(),
    doc("Known operand type at the assertion, before the assertion applies."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional")
  ].

Decl type_assertion_operand(Site, Inner)
  descr [
    extensional(),
    doc("The operand of Site, without parentheses, is the assertion site Inner."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Inner, "Inner"),
    arg_role(Inner, "entity"),
    arg_report_support(Inner, "required")
  ].

Decl call_site(Site)
  descr [
    extensional(),
    doc("Every supported primary call/new/tagged-template invocation; does not include an argument merely because it is callable."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required")
  ].

Decl call_edge(Site, Callee)
  descr [
    extensional(),
    doc("Observed call to a collected implementation. Caller is site_owner, not part of this row."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Callee, "Callee"),
    arg_role(Callee, "entity"),
    arg_report_support(Callee, "required")
  ].

Decl external_call(Site, OriginKind, Origin, Name)
  descr [
    extensional(),
    doc("Observed external declared target; origin kinds are defined in section 9.1."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(OriginKind, "OriginKind"),
    arg_representation(OriginKind, "name"),
    arg_allowed_name(OriginKind, "lib"),
    arg_allowed_name(OriginKind, "package"),
    arg_allowed_name(OriginKind, "ambient_module"),
    arg_allowed_name(OriginKind, "declaration_file"),
    arg_allowed_name(OriginKind, "source_file"),
    arg(Origin, "Origin"),
    arg(Name, "Name")
  ].

Decl call_unresolved(Site)
  descr [
    extensional(),
    doc("An observed invocation cannot be followed to a retained implementation or supported external target."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required")
  ].

Decl call_declaration(Site, Declaration)
  descr [
    extensional(),
    doc("Concrete signature declaration selected by a checked context, independent of runtime implementation resolution."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional")
  ].

Decl call_declaration_incomplete(Site, Reason)
  descr [
    extensional(),
    doc("Selected declaration/member evidence is /unresolved, /synthetic or /unsupported."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "unresolved"),
    arg_allowed_name(Reason, "synthetic"),
    arg_allowed_name(Reason, "unsupported")
  ].

Decl call_arg(Site, Position, Arg)
  descr [
    extensional(),
    doc("Argument at a known 0-based position of a call site; positions at and after a spread are not published."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Position, "Position"),
    arg_representation(Position, "integer"),
    arg(Arg, "Arg"),
    arg_role(Arg, "entity"),
    arg_report_support(Arg, "required")
  ].

Decl call_args_incomplete(Site, Reason)
  descr [
    extensional(),
    doc("Argument list is not fully represented: /spread or /unsupported."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "spread"),
    arg_allowed_name(Reason, "unsupported")
  ].

Decl param_ref(Site, Fn, Position)
  descr [
    extensional(),
    doc("Argument is a plain identifier bound to the parameter at Position of Fn; a binding, not a value claim."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(Position, "Position"),
    arg_representation(Position, "integer")
  ].

Decl param_ref_unsupported(Site, Reason)
  descr [
    extensional(),
    doc("Argument identifier can hold a parameter value that is not tracked: /alias, /destructured, /unresolved or /unsupported."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "alias"),
    arg_allowed_name(Reason, "destructured"),
    arg_allowed_name(Reason, "unresolved"),
    arg_allowed_name(Reason, "unsupported")
  ].

Decl param_assigned(Fn, Position)
  descr [
    extensional(),
    doc("The parameter at Position of Fn is an assignment target or rebound somewhere in its file, or Fn (or a nested function) contains a direct eval call or with statement."),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(Position, "Position"),
    arg_representation(Position, "integer")
  ].

Decl declaration_member(Declaration, OwnerDeclaration, Name)
  descr [
    extensional(),
    doc("Supported lexical named member and declaring owner; not a claim about the receiver’s runtime implementation."),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional"),
    arg(OwnerDeclaration, "OwnerDeclaration"),
    arg_role(OwnerDeclaration, "entity"),
    arg_report_support(OwnerDeclaration, "optional"),
    arg(Name, "Name")
  ].

Decl fn_ref(Site, Target)
  descr [
    extensional(),
    doc("Collected function used as a value. It is not necessarily invoked. Owner comes from site_owner."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Target, "Target"),
    arg_role(Target, "entity"),
    arg_report_support(Target, "required")
  ].

Decl fn_value_escape(Site, Kind)
  descr [
    extensional(),
    doc("Supported direct function-valued argument to external/unresolved invocation; only /argument exists."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Kind, "Kind"),
    arg_representation(Kind, "name"),
    arg_allowed_name(Kind, "argument")
  ].

Decl fn_value_escape_target(Site, Target)
  descr [
    extensional(),
    doc("Definite collected implementation identified in a transfer observation."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Target, "Target"),
    arg_role(Target, "entity"),
    arg_report_support(Target, "required")
  ].

Decl fn_value_escape_unknown(Site)
  descr [
    extensional(),
    doc("At least one transfer observation could not establish a definite collected implementation."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required")
  ].

Decl param_call(Site, Fn, Index)
  descr [
    extensional(),
    doc("Unresolved invocation whose callee is eligible parameter Index of Fn. The site also has call_unresolved. Index excludes a this parameter."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(Index, "Index"),
    arg_representation(Index, "integer")
  ].

Decl param_escape(Site, Fn, Index)
  descr [
    extensional(),
    doc("Function-valued argument transfer (fn_value_escape) whose value is eligible parameter Index of Fn."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(Index, "Index"),
    arg_representation(Index, "integer")
  ].

Decl call_arg_fn(Site, Index, Ref)
  descr [
    extensional(),
    doc("At call_edge Site, runtime argument Index is a definite collected function. Ref is the fn_ref site of that argument."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Index, "Index"),
    arg_representation(Index, "integer"),
    arg(Ref, "Ref"),
    arg_role(Ref, "entity"),
    arg_report_support(Ref, "required")
  ].

Decl call_arg_param(Site, Index, Fn, ParamIndex)
  descr [
    extensional(),
    doc("At call_edge Site, runtime argument Index is eligible parameter ParamIndex of Fn, which encloses the call."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Index, "Index"),
    arg_representation(Index, "integer"),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(ParamIndex, "ParamIndex"),
    arg_representation(ParamIndex, "integer")
  ].

Decl call_arg_none(Site, Index)
  descr [
    extensional(),
    doc("At call_edge Site, runtime argument Index is absent, null or undefined."),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "required"),
    arg(Index, "Index"),
    arg_representation(Index, "integer")
  ].

Decl fn_signature(Fn, Signature)
  descr [
    extensional(),
    doc("Whole observed signature belonging to that collected function."),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required"),
    arg(Signature, "Signature"),
    arg_role(Signature, "entity"),
    arg_report_support(Signature, "required")
  ].

Decl signature_arity(Signature, Count)
  descr [
    extensional(),
    doc("Number of parameter slots, including unresolved slots."),
    arg(Signature, "Signature"),
    arg_role(Signature, "entity"),
    arg_report_support(Signature, "required"),
    arg(Count, "Count"),
    arg_representation(Count, "integer")
  ].

Decl signature_param(Signature, Position, Type)
  descr [
    extensional(),
    doc("Known parameter type at a slot in that signature observation."),
    arg(Signature, "Signature"),
    arg_role(Signature, "entity"),
    arg_report_support(Signature, "required"),
    arg(Position, "Position"),
    arg_representation(Position, "integer"),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional")
  ].

Decl signature_param_optional(Signature, Position)
  descr [
    extensional(),
    doc("The slot is known optional in that observation."),
    arg(Signature, "Signature"),
    arg_role(Signature, "entity"),
    arg_report_support(Signature, "required"),
    arg(Position, "Position"),
    arg_representation(Position, "integer")
  ].

Decl signature_param_rest(Signature, Position)
  descr [
    extensional(),
    doc("The slot is known to be a rest parameter."),
    arg(Signature, "Signature"),
    arg_role(Signature, "entity"),
    arg_report_support(Signature, "required"),
    arg(Position, "Position"),
    arg_representation(Position, "integer")
  ].

Decl signature_returns(Signature, Type)
  descr [
    extensional(),
    doc("Known return type of that observation."),
    arg(Signature, "Signature"),
    arg_role(Signature, "entity"),
    arg_report_support(Signature, "required"),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional")
  ].

Decl signature_complete(Signature)
  descr [
    extensional(),
    doc("All signature slots, marks and return were established; structural type completeness is separate."),
    arg(Signature, "Signature"),
    arg_role(Signature, "entity"),
    arg_report_support(Signature, "required")
  ].

Decl signature_incomplete(Signature, Reason)
  descr [
    extensional(),
    doc("Whole observation is /unresolved; never coexists with signature_complete for the same ID."),
    arg(Signature, "Signature"),
    arg_role(Signature, "entity"),
    arg_report_support(Signature, "required"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "unresolved")
  ].

Decl fn_signature_omitted(Fn)
  descr [
    extensional(),
    doc("Fixed ownership-only omission policy, not selective-work omission."),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required")
  ].

Decl type_kind(Type, Kind)
  descr [
    extensional(),
    doc("Exactly one kind per published type; vocabulary follows section 7.4 and the list after this inventory."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Kind, "Kind"),
    arg_representation(Kind, "name"),
    arg_allowed_name(Kind, "any"),
    arg_allowed_name(Kind, "unknown"),
    arg_allowed_name(Kind, "never"),
    arg_allowed_name(Kind, "void"),
    arg_allowed_name(Kind, "undefined"),
    arg_allowed_name(Kind, "null"),
    arg_allowed_name(Kind, "string"),
    arg_allowed_name(Kind, "number"),
    arg_allowed_name(Kind, "bigint"),
    arg_allowed_name(Kind, "boolean"),
    arg_allowed_name(Kind, "symbol"),
    arg_allowed_name(Kind, "object_keyword"),
    arg_allowed_name(Kind, "literal"),
    arg_allowed_name(Kind, "type_param"),
    arg_allowed_name(Kind, "union"),
    arg_allowed_name(Kind, "intersection"),
    arg_allowed_name(Kind, "tuple"),
    arg_allowed_name(Kind, "function"),
    arg_allowed_name(Kind, "object"),
    arg_allowed_name(Kind, "other")
  ].

Decl type_named(Type, Origin, Name)
  descr [
    extensional(),
    doc("Named type metadata; arguments and declaration identity distinguish instantiations. Text is not an identity key by itself."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Origin, "Origin"),
    arg(Name, "Name")
  ].

Decl type_origin_kind(Type, Kind)
  descr [
    extensional(),
    doc("/lib, /package, /ambient_module, /declaration_file or /source_file."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Kind, "Kind"),
    arg_representation(Kind, "name"),
    arg_allowed_name(Kind, "lib"),
    arg_allowed_name(Kind, "package"),
    arg_allowed_name(Kind, "ambient_module"),
    arg_allowed_name(Kind, "declaration_file"),
    arg_allowed_name(Kind, "source_file")
  ].

Decl type_arg(Type, Position, Argument)
  descr [
    extensional(),
    doc("Named type argument or tuple element. Does not include the checker’s synthetic this argument."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Position, "Position"),
    arg_representation(Position, "integer"),
    arg(Argument, "Argument"),
    arg_role(Argument, "entity"),
    arg_report_support(Argument, "optional")
  ].

Decl type_arg_optional(Type, Position)
  descr [
    extensional(),
    doc("Optional tuple element."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Position, "Position"),
    arg_representation(Position, "integer")
  ].

Decl type_arg_rest(Type, Position)
  descr [
    extensional(),
    doc("Rest tuple element."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Position, "Position"),
    arg_representation(Position, "integer")
  ].

Decl type_readonly(Type)
  descr [
    extensional(),
    doc("Readonly tuple; a readonly array is represented by its named library type."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional")
  ].

Decl type_member(Type, Member)
  descr [
    extensional(),
    doc("Unordered union/intersection membership."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Member, "Member"),
    arg_role(Member, "entity"),
    arg_report_support(Member, "optional")
  ].

Decl type_literal(Type, Kind, Value)
  descr [
    extensional(),
    doc("Literal kind /string, /number, /bigint or /boolean plus payload. A bigint decimal string is not confused with an ordinary string literal."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Kind, "Kind"),
    arg_representation(Kind, "name"),
    arg_allowed_name(Kind, "string"),
    arg_allowed_name(Kind, "number"),
    arg_allowed_name(Kind, "bigint"),
    arg_allowed_name(Kind, "boolean"),
    arg(Value, "Value"),
    arg_representation(Value, "string"),
    arg_representation(Value, "integer"),
    arg_representation(Value, "float"),
    arg_representation(Value, "name"),
    arg_allowed_name(Value, "true"),
    arg_allowed_name(Value, "false")
  ].

Decl type_param_name(Type, Name)
  descr [
    extensional(),
    doc("Descriptive type-parameter name; declaration identity distinguishes parameters."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Name, "Name")
  ].

Decl type_index(Type, KeyType, ValueType)
  descr [
    extensional(),
    doc("Index signature key and value types of an expanded object."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(KeyType, "KeyType"),
    arg_role(KeyType, "entity"),
    arg_report_support(KeyType, "optional"),
    arg(ValueType, "ValueType"),
    arg_role(ValueType, "entity"),
    arg_report_support(ValueType, "optional")
  ].

Decl type_prop(Type, Name, PropertyType)
  descr [
    extensional(),
    doc("Property of an anonymous object type, or of a class or interface with no type parameters or arguments whose declarations are all in workspace source. Methods are listed only for anonymous object types; omitted members are marked in type_incomplete."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Name, "Name"),
    arg(PropertyType, "PropertyType"),
    arg_role(PropertyType, "entity"),
    arg_report_support(PropertyType, "optional")
  ].

Decl type_prop_optional(Type, Name)
  descr [
    extensional(),
    doc("Known optional property in represented structure."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Name, "Name")
  ].

Decl type_prop_readonly(Type, Name)
  descr [
    extensional(),
    doc("Known readonly property in represented structure."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Name, "Name")
  ].

Decl type_prop_visibility(Type, Name, Visibility)
  descr [
    extensional(),
    doc("Visibility of a non-public class property in represented structure: /private or /protected. Absent for public properties and interface or anonymous object properties."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Name, "Name"),
    arg(Visibility, "Visibility"),
    arg_representation(Visibility, "name"),
    arg_allowed_name(Visibility, "private"),
    arg_allowed_name(Visibility, "protected")
  ].

Decl type_sig_param(Type, Position, ParameterType)
  descr [
    extensional(),
    doc("Parameter of a represented structural /function type, not a function-declaration signature observation."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Position, "Position"),
    arg_representation(Position, "integer"),
    arg(ParameterType, "ParameterType"),
    arg_role(ParameterType, "entity"),
    arg_report_support(ParameterType, "optional")
  ].

Decl type_sig_param_optional(Type, Position)
  descr [
    extensional(),
    doc("Known optional structural function-type parameter."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Position, "Position"),
    arg_representation(Position, "integer")
  ].

Decl type_sig_param_rest(Type, Position)
  descr [
    extensional(),
    doc("Known rest structural function-type parameter."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Position, "Position"),
    arg_representation(Position, "integer")
  ].

Decl type_sig_returns(Type, ReturnType)
  descr [
    extensional(),
    doc("Return of a represented structural /function type."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(ReturnType, "ReturnType"),
    arg_role(ReturnType, "entity"),
    arg_report_support(ReturnType, "optional")
  ].

Decl type_incomplete(Type, Reason)
  descr [
    extensional(),
    doc("/truncated, /unsupported, /signatures, /constraint, /conflict, /members_omitted, /methods_omitted, /external_members or /unresolved."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "truncated"),
    arg_allowed_name(Reason, "unsupported"),
    arg_allowed_name(Reason, "signatures"),
    arg_allowed_name(Reason, "constraint"),
    arg_allowed_name(Reason, "conflict"),
    arg_allowed_name(Reason, "members_omitted"),
    arg_allowed_name(Reason, "methods_omitted"),
    arg_allowed_name(Reason, "external_members"),
    arg_allowed_name(Reason, "unresolved")
  ].

Decl type_display(Type, Text)
  descr [
    extensional(),
    doc("Canonical presentation candidate under section 7.4; not a supported semantic matcher."),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional"),
    arg(Text, "Text")
  ].

Decl declaration(Declaration, Name, Kind)
  descr [
    extensional(),
    doc("Ordinary declaration metadata in the initiating root context, with one canonical whole observation."),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional"),
    arg(Name, "Name"),
    arg(Kind, "Kind"),
    arg_representation(Kind, "name"),
    arg_allowed_name(Kind, "function"),
    arg_allowed_name(Kind, "variable"),
    arg_allowed_name(Kind, "type_alias"),
    arg_allowed_name(Kind, "interface"),
    arg_allowed_name(Kind, "class"),
    arg_allowed_name(Kind, "enum"),
    arg_allowed_name(Kind, "namespace"),
    arg_allowed_name(Kind, "method"),
    arg_allowed_name(Kind, "property"),
    arg_allowed_name(Kind, "signature"),
    arg_allowed_name(Kind, "export_expression"),
    arg_allowed_name(Kind, "unknown")
  ].

Decl declaration_origin(Declaration, OriginKind, Origin)
  descr [
    extensional(),
    doc("Descriptive origin; never substitutes an assumed source path for a checked declaration."),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional"),
    arg(OriginKind, "OriginKind"),
    arg_representation(OriginKind, "name"),
    arg_allowed_name(OriginKind, "lib"),
    arg_allowed_name(OriginKind, "package"),
    arg_allowed_name(OriginKind, "ambient_module"),
    arg_allowed_name(OriginKind, "declaration_file"),
    arg_allowed_name(OriginKind, "source_file"),
    arg(Origin, "Origin")
  ].

Decl declaration_metadata_incomplete(Declaration, Reason)
  descr [
    extensional(),
    doc("Identity-associated metadata is /unsupported or /conflict; no type/map claim."),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "unsupported"),
    arg_allowed_name(Reason, "conflict")
  ].

Decl declaration_type_subject(Declaration, Space)
  descr [
    extensional(),
    doc("Attempted exported-declaration type domain; /type or /value."),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional"),
    arg(Space, "Space"),
    arg_representation(Space, "name"),
    arg_allowed_name(Space, "type"),
    arg_allowed_name(Space, "value")
  ].

Decl declaration_type(Declaration, Space, Type)
  descr [
    extensional(),
    doc("Known type association for a declaration-type subject."),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional"),
    arg(Space, "Space"),
    arg_representation(Space, "name"),
    arg_allowed_name(Space, "type"),
    arg_allowed_name(Space, "value"),
    arg(Type, "Type"),
    arg_role(Type, "entity"),
    arg_report_support(Type, "optional")
  ].

Decl declaration_type_incomplete(Declaration, Space, Reason)
  descr [
    extensional(),
    doc("Subject-specific /unresolved, /unsupported or /conflict evidence."),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional"),
    arg(Space, "Space"),
    arg_representation(Space, "name"),
    arg_allowed_name(Space, "type"),
    arg_allowed_name(Space, "value"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "unresolved"),
    arg_allowed_name(Reason, "unsupported"),
    arg_allowed_name(Reason, "conflict")
  ].

Decl declaration_fn(Declaration, Fn)
  descr [
    extensional(),
    doc("Observed direct correspondence to a collected implementation."),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional"),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required")
  ].

Decl declaration_initializer_fn(Declaration, Fn)
  descr [
    extensional(),
    doc("Const-like variable declaration whose direct initializer, without parentheses and satisfies, is the collected function."),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional"),
    arg(Fn, "Fn"),
    arg_role(Fn, "entity"),
    arg_report_support(Fn, "required")
  ].

Decl declaration_initializer_fn_incomplete(Declaration, Reason)
  descr [
    extensional(),
    doc("Variable declaration can hold a function value that is not linked: /call, /reference, /assertion, /mutable or /unsupported."),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "call"),
    arg_allowed_name(Reason, "reference"),
    arg_allowed_name(Reason, "assertion"),
    arg_allowed_name(Reason, "mutable"),
    arg_allowed_name(Reason, "unsupported")
  ].

Decl module_export(Export, Module, Name, Space)
  descr [
    extensional(),
    doc("Public binding of a primary module in /type or /value space; module is an entity, not a path."),
    arg(Export, "Export"),
    arg_role(Export, "entity"),
    arg_report_support(Export, "required"),
    arg(Module, "Module"),
    arg_role(Module, "entity"),
    arg_report_support(Module, "required"),
    arg(Name, "Name"),
    arg(Space, "Space"),
    arg_representation(Space, "name"),
    arg_allowed_name(Space, "type"),
    arg_allowed_name(Space, "value")
  ].

Decl export_target(Export, Declaration)
  descr [
    extensional(),
    doc("Known endpoint of a binding; overload/merged endpoints form a set, not pairwise identities."),
    arg(Export, "Export"),
    arg_role(Export, "entity"),
    arg_report_support(Export, "required"),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional")
  ].

Decl export_via(Export, Site)
  descr [
    extensional(),
    doc("Syntax site contributing to the binding; a dependency site can have a physical location without being primary."),
    arg(Export, "Export"),
    arg_role(Export, "entity"),
    arg_report_support(Export, "required"),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "optional")
  ].

Decl export_reexport(Export, Site, SourceModule, SourceName, Space)
  descr [
    extensional(),
    doc("Immediate binding-specific re-export. SourceModule remains canonical path data; `*` marks star/namespace names."),
    arg(Export, "Export"),
    arg_role(Export, "entity"),
    arg_report_support(Export, "required"),
    arg(Site, "Site"),
    arg_role(Site, "entity"),
    arg_report_support(Site, "optional"),
    arg(SourceModule, "SourceModule"),
    arg_role(SourceModule, "path"),
    arg(SourceName, "SourceName"),
    arg(Space, "Space"),
    arg_representation(Space, "name"),
    arg_allowed_name(Space, "type"),
    arg_allowed_name(Space, "value")
  ].

Decl export_incomplete(Export, Reason)
  descr [
    extensional(),
    doc("Binding target evidence is /unresolved, /unsupported or /conflict; known positives remain."),
    arg(Export, "Export"),
    arg_role(Export, "entity"),
    arg_report_support(Export, "required"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "unresolved"),
    arg_allowed_name(Reason, "unsupported"),
    arg_allowed_name(Reason, "conflict")
  ].

Decl module_exports_incomplete(Module, Reason)
  descr [
    extensional(),
    doc("Public-name inventory is /unresolved or /unsupported; propagates through wildcard-export dependencies."),
    arg(Module, "Module"),
    arg_role(Module, "entity"),
    arg_report_support(Module, "required"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "unresolved"),
    arg_allowed_name(Reason, "unsupported")
  ].

Decl declaration_source_candidate(Checked, Source, Method)
  descr [
    extensional(),
    doc("Validated map candidate; /declaration_map. Ambiguity retains candidates."),
    arg(Checked, "Checked"),
    arg_role(Checked, "entity"),
    arg_report_support(Checked, "optional"),
    arg(Source, "Source"),
    arg_role(Source, "entity"),
    arg_report_support(Source, "optional"),
    arg(Method, "Method"),
    arg_representation(Method, "name"),
    arg_allowed_name(Method, "declaration_map")
  ].

Decl declaration_source(Checked, Source, Method)
  descr [
    extensional(),
    doc("Unique nonconflicting precise map link; identities stay distinct."),
    arg(Checked, "Checked"),
    arg_role(Checked, "entity"),
    arg_report_support(Checked, "optional"),
    arg(Source, "Source"),
    arg_role(Source, "entity"),
    arg_report_support(Source, "optional"),
    arg(Method, "Method"),
    arg_representation(Method, "name"),
    arg_allowed_name(Method, "declaration_map")
  ].

Decl declaration_source_outcome(Checked, Outcome)
  descr [
    extensional(),
    doc("Terminal failed/uncertain requested map attempt; outcome vocabulary follows below."),
    arg(Checked, "Checked"),
    arg_role(Checked, "entity"),
    arg_report_support(Checked, "optional"),
    arg(Outcome, "Outcome"),
    arg_representation(Outcome, "name"),
    arg_allowed_name(Outcome, "missing_map"),
    arg_allowed_name(Outcome, "unavailable_map"),
    arg_allowed_name(Outcome, "malformed_map"),
    arg_allowed_name(Outcome, "unavailable_source"),
    arg_allowed_name(Outcome, "unsupported"),
    arg_allowed_name(Outcome, "unresolved"),
    arg_allowed_name(Outcome, "ambiguous"),
    arg_allowed_name(Outcome, "conflict")
  ].

Decl source_endpoint(Declaration, Name, Kind, OriginKind, Origin)
  descr [
    extensional(),
    doc("Whole metadata observation for a retained source-correspondence endpoint."),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional"),
    arg(Name, "Name"),
    arg(Kind, "Kind"),
    arg_representation(Kind, "name"),
    arg_allowed_name(Kind, "function"),
    arg_allowed_name(Kind, "variable"),
    arg_allowed_name(Kind, "type_alias"),
    arg_allowed_name(Kind, "interface"),
    arg_allowed_name(Kind, "class"),
    arg_allowed_name(Kind, "enum"),
    arg_allowed_name(Kind, "namespace"),
    arg_allowed_name(Kind, "method"),
    arg_allowed_name(Kind, "property"),
    arg_allowed_name(Kind, "signature"),
    arg_allowed_name(Kind, "export_expression"),
    arg_allowed_name(Kind, "unknown"),
    arg(OriginKind, "OriginKind"),
    arg_representation(OriginKind, "name"),
    arg_allowed_name(OriginKind, "lib"),
    arg_allowed_name(OriginKind, "package"),
    arg_allowed_name(OriginKind, "ambient_module"),
    arg_allowed_name(OriginKind, "declaration_file"),
    arg_allowed_name(OriginKind, "source_file"),
    arg(Origin, "Origin")
  ].

Decl source_endpoint_incomplete(Declaration, Reason)
  descr [
    extensional(),
    doc("Endpoint metadata is /unsupported or /conflict."),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "unsupported"),
    arg_allowed_name(Reason, "conflict")
  ].

Decl source_config_adjusted(Config, Option, Action)
  descr [
    extensional(),
    doc("Option adaptation for a source-correspondence context."),
    arg(Config, "Config"),
    arg_role(Config, "path"),
    arg(Option, "Option"),
    arg(Action, "Action"),
    arg_representation(Action, "name"),
    arg_allowed_name(Action, "removed"),
    arg_allowed_name(Action, "rewritten"),
    arg_allowed_name(Action, "replaced")
  ].

Decl source_entry(Entry, CheckedEntry, SourceEntry)
  descr [
    extensional(),
    doc("Validated configured source-links entry. No fabricated source range for this configuration entity."),
    arg(Entry, "Entry"),
    arg_role(Entry, "entity"),
    arg(CheckedEntry, "CheckedEntry"),
    arg_role(CheckedEntry, "path"),
    arg(SourceEntry, "SourceEntry"),
    arg_role(SourceEntry, "path")
  ].

Decl source_entry_tsconfig(Entry, Config)
  descr [
    extensional(),
    doc("Explicit source configuration chosen for the entry."),
    arg(Entry, "Entry"),
    arg_role(Entry, "entity"),
    arg(Config, "Config"),
    arg_role(Config, "path")
  ].

Decl source_entry_applied(Entry)
  descr [
    extensional(),
    doc("The checked entry matched an analyzed compiler input and its binding attempts were considered."),
    arg(Entry, "Entry"),
    arg_role(Entry, "entity")
  ].

Decl source_entry_unapplied(Entry)
  descr [
    extensional(),
    doc("The valid checked entry matched no analyzed compiler input; exactly one applied/unapplied state after reconciliation."),
    arg(Entry, "Entry"),
    arg_role(Entry, "entity")
  ].

Decl source_entry_incomplete(Entry, Reason)
  descr [
    extensional(),
    doc("Optional source program/inventory is /unresolved or /unsupported."),
    arg(Entry, "Entry"),
    arg_role(Entry, "entity"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "unresolved"),
    arg_allowed_name(Reason, "unsupported")
  ].

Decl source_binding_attempt(Binding, Entry, CheckedFile, Name, Space)
  descr [
    extensional(),
    doc("Attempt to associate a checked public binding, in /type or /value space."),
    arg(Binding, "Binding"),
    arg_role(Binding, "entity"),
    arg(Entry, "Entry"),
    arg_role(Entry, "entity"),
    arg(CheckedFile, "CheckedFile"),
    arg_role(CheckedFile, "path"),
    arg(Name, "Name"),
    arg(Space, "Space"),
    arg_representation(Space, "name"),
    arg_allowed_name(Space, "type"),
    arg_allowed_name(Space, "value")
  ].

Decl source_binding(Binding, SourceFile, SourceName, Space, Method)
  descr [
    extensional(),
    doc("Configured binding correspondence by /source_entry; does not assert declaration identity or build freshness."),
    arg(Binding, "Binding"),
    arg_role(Binding, "entity"),
    arg(SourceFile, "SourceFile"),
    arg_role(SourceFile, "path"),
    arg(SourceName, "SourceName"),
    arg(Space, "Space"),
    arg_representation(Space, "name"),
    arg_allowed_name(Space, "type"),
    arg_allowed_name(Space, "value"),
    arg(Method, "Method"),
    arg_representation(Method, "name"),
    arg_allowed_name(Method, "source_entry")
  ].

Decl source_binding_checked_decl(Binding, Declaration)
  descr [
    extensional(),
    doc("Member of the independently observed checked declaration set."),
    arg(Binding, "Binding"),
    arg_role(Binding, "entity"),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional")
  ].

Decl source_binding_source_decl(Binding, Declaration)
  descr [
    extensional(),
    doc("Member of the independently observed source declaration set."),
    arg(Binding, "Binding"),
    arg_role(Binding, "entity"),
    arg(Declaration, "Declaration"),
    arg_role(Declaration, "entity"),
    arg_report_support(Declaration, "optional")
  ].

Decl source_binding_incomplete(Binding, Reason)
  descr [
    extensional(),
    doc("Association is /unresolved, /unsupported or /conflict; positives do not erase uncertainty."),
    arg(Binding, "Binding"),
    arg_role(Binding, "entity"),
    arg(Reason, "Reason"),
    arg_representation(Reason, "name"),
    arg_allowed_name(Reason, "unresolved"),
    arg_allowed_name(Reason, "unsupported"),
    arg_allowed_name(Reason, "conflict")
  ].

Decl location(Entity, File, StartLine, StartColumn, EndLine, EndColumn)
  descr [
    extensional(),
    doc("All physically locatable published entities in the full configured TypeScript domain. No implicit request during reporting."),
    arg(Entity, "Entity"),
    arg_role(Entity, "entity"),
    arg_report_support(Entity, "required"),
    arg(File, "File"),
    arg_role(File, "path"),
    arg(StartLine, "StartLine"),
    arg_representation(StartLine, "integer"),
    arg(StartColumn, "StartColumn"),
    arg_representation(StartColumn, "integer"),
    arg(EndLine, "EndLine"),
    arg_representation(EndLine, "integer"),
    arg(EndColumn, "EndColumn"),
    arg_representation(EndColumn, "integer")
  ].

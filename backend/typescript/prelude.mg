# Derived TypeScript relations. Reporting support comes from base dependencies.
Decl site_in_fn(Site, Fn).
site_in_fn(Site, Fn) :- site_owner(Site, Fn), fn(Fn, _, _).
Decl site_at_module(Site, Module).
site_at_module(Site, Module) :- site_owner(Site, Module), module(Module).
Decl site_attribution_unknown(Site).
site_attribution_unknown(Site) :- site_attribution_unsupported(Site, _).
Decl fn_within(Inner, Outer).
fn_within(F, F) :- fn(F, _, _).
fn_within(Inner, Outer) :- fn_owner(Inner, Mid), fn(Mid, _, _), fn_within(Mid, Outer).
Decl site_within_fn(Site, Fn).
site_within_fn(Site, Fn) :- site_owner(Site, Inner), fn_within(Inner, Fn).
Decl fn_awaits(Fn).
fn_awaits(Fn) :- suspension_site(Site, /await), site_owner(Site, Fn), fn(Fn, _, _).
Decl fn_suspends(Fn).
fn_suspends(Fn) :- suspension_site(Site, _), site_owner(Site, Fn), fn(Fn, _, _).
Decl module_has_suspension(File).
module_has_suspension(File) :- site(Site, File), suspension_site(Site, _).
Decl import_has_symbols(Imp).
import_has_symbols(Imp) :- import_symbol(Imp, _, _).
Decl import_classified(Site).
import_classified(Site) :- import_internal(Site).
import_classified(Site) :- import_unresolved(Site).
import_classified(Site) :- import_package(Site, _).
import_classified(Site) :- import_ambient(Site, _).
Decl import_runtime(Imp).
import_runtime(Imp) :- import_edge(Imp, _, _, _), !import_type_only(Imp), !import_has_symbols(Imp).
import_runtime(Imp) :- import_retained(Imp).
import_runtime(Imp) :- import_symbol(Imp, Name, _), !import_type_only(Imp), !import_symbol_type_only(Imp, Name).
Decl module_imports(From, To).
# --explain reads conditions in written order. Starting with import_edge avoids a scan of every runtime import.
module_imports(From, To) :- import_edge(Imp, From, To, _), import_runtime(Imp).
Decl imports_reach(From, To).
imports_reach(From, To) :- module_imports(From, To).
imports_reach(From, To) :- module_imports(From, Mid), imports_reach(Mid, To).
Decl export_from(Site, SourceModule, Name).
export_from(Site, SourceModule, Name) :- export_reexport(_, Site, SourceModule, Name, _).
Decl calls(Owner, Callee).
calls(Owner, Callee) :- site_owner(Site, Owner), call_edge(Site, Callee).
Decl references(Owner, Target).
references(Owner, Target) :- site_owner(Site, Owner), fn_ref(Site, Target).
Decl calls_reach(Owner, Callee).
calls_reach(A, B) :- calls(A, B).
calls_reach(A, C) :- calls(A, B), calls_reach(B, C).
Decl calls_or_refs_reach(Owner, Target).
calls_or_refs_reach(A, B) :- calls(A, B).
calls_or_refs_reach(A, B) :- references(A, B).
calls_or_refs_reach(A, C) :- calls(A, B), calls_or_refs_reach(B, C).
calls_or_refs_reach(A, C) :- references(A, B), calls_or_refs_reach(B, C).
Decl owner_uses_ambient(Owner, Source).
owner_uses_ambient(Owner, Source) :- site_owner(Site, Owner), ambient_use(Site, Source, _).
Decl owner_reaches_ambient(Owner, Source).
owner_reaches_ambient(Owner, Source) :- owner_uses_ambient(Owner, Source).
owner_reaches_ambient(Owner, Source) :- owner_reaches_ambient(Callee, Source), calls(Owner, Callee).
Decl owner_reaches_ambient_strict(Owner, Source).
owner_reaches_ambient_strict(Owner, Source) :- owner_uses_ambient(Owner, Source).
owner_reaches_ambient_strict(Owner, Source) :- owner_reaches_ambient_strict(Callee, Source), calls(Owner, Callee).
owner_reaches_ambient_strict(Owner, Source) :- owner_reaches_ambient_strict(Target, Source), references(Owner, Target).
Decl module_uses_ambient(File, Source).
module_uses_ambient(File, Source) :- site(Site, File), ambient_use(Site, Source, _).
Decl module_reaches_ambient(File, Source).
module_reaches_ambient(File, Source) :- module_uses_ambient(File, Source).
module_reaches_ambient(File, Source) :- module_reaches_ambient(Mid, Source), module_imports(File, Mid).
Decl owner_has_unresolved_call(Owner).
owner_has_unresolved_call(Owner) :- site_owner(Site, Owner), call_unresolved(Site).
Decl owner_reaches_unresolved(Owner).
owner_reaches_unresolved(Owner) :- owner_has_unresolved_call(Owner).
owner_reaches_unresolved(Owner) :- owner_reaches_unresolved(Callee), calls(Owner, Callee).
owner_reaches_unresolved(Owner) :- owner_reaches_unresolved(Target), references(Owner, Target).
Decl module_has_unresolved_call(File).
module_has_unresolved_call(File) :- site(Site, File), call_unresolved(Site).
Decl call_arg_bound(Site, Index).
call_arg_bound(S, I) :- call_arg_fn(S, I, _).
call_arg_bound(S, I) :- call_arg_param(S, I, _, _).
call_arg_bound(S, I) :- call_arg_none(S, I).
Decl param_call_site(Site).
param_call_site(S) :- param_call(S, _, _).
Decl param_escape_site(Site).
param_escape_site(S) :- param_escape(S, _, _).
Decl param_obligation(Owner, Fn, Index).
param_obligation(O, F, I) :- param_call(S, F, I), site_owner(S, O).
param_obligation(O, F, I) :- param_escape(S, F, I), site_owner(S, O).
param_obligation(O, F, I) :- param_obligation(T, F, I), T != F, call_edge(S, T), site_owner(S, O), fn_within(O, F).
param_obligation(O, F, I) :- param_obligation(T, F, I), T != F, fn_ref(S, T), site_owner(S, O), fn_within(O, F).
param_obligation(O, P, J) :- param_obligation(F, F, I), call_edge(S, F), call_arg_param(S, I, P, J), site_owner(S, O).
Decl owner_has_unbound_call(Owner).
owner_has_unbound_call(O) :- call_unresolved(S), !param_call_site(S), site_owner(S, O).
owner_has_unbound_call(O) :- fn_value_escape_unknown(S), !param_escape_site(S), site_owner(S, O).
owner_has_unbound_call(O) :- param_obligation(F, F, I), call_edge(S, F), !call_arg_bound(S, I), site_owner(S, O).
owner_has_unbound_call(O) :- param_obligation(T, F, _), T != F, call_edge(S, T), site_owner(S, O), !fn_within(O, F).
owner_has_unbound_call(O) :- param_obligation(T, F, _), T != F, fn_ref(S, T), site_owner(S, O), !fn_within(O, F).
owner_has_unbound_call(O) :- param_obligation(F, F, _), fn_ref(S, F), site_owner(S, O).
Decl owner_reaches_unbound_call(Owner).
owner_reaches_unbound_call(O) :- owner_has_unbound_call(O).
owner_reaches_unbound_call(O) :- owner_reaches_unbound_call(T), calls(O, T).
owner_reaches_unbound_call(O) :- owner_reaches_unbound_call(T), references(O, T).
Decl owner_has_param_obligation(Owner).
owner_has_param_obligation(O) :- param_obligation(O, _, _).
Decl owner_calls_package(Owner, Pkg).
owner_calls_package(Owner, Pkg) :- site_owner(Site, Owner), external_call(Site, /package, Pkg, _).
Decl module_calls_package(File, Pkg).
module_calls_package(File, Pkg) :- site(Site, File), external_call(Site, /package, Pkg, _).
Decl type_child(Type, Child).
type_child(T, C) :- type_arg(T, _, C).
type_child(T, C) :- type_member(T, C).
type_child(T, C) :- type_index(T, C, _).
type_child(T, C) :- type_index(T, _, C).
type_child(T, C) :- type_prop(T, _, C).
type_child(T, C) :- type_sig_param(T, _, C).
type_child(T, C) :- type_sig_returns(T, C).
Decl type_prop_hidden(Type, Name).
type_prop_hidden(T, N) :- type_prop_visibility(T, N, _).
Decl type_child_public(Type, Child).
type_child_public(T, C) :- type_arg(T, _, C).
type_child_public(T, C) :- type_member(T, C).
type_child_public(T, C) :- type_index(T, C, _).
type_child_public(T, C) :- type_index(T, _, C).
type_child_public(T, C) :- type_prop(T, N, C), !type_prop_hidden(T, N).
type_child_public(T, C) :- type_sig_param(T, _, C).
type_child_public(T, C) :- type_sig_returns(T, C).
Decl type_contains(Type, Inner).
type_contains(T, C) :- type_child(T, C).
type_contains(T, D) :- type_child(T, C), type_contains(C, D).
Decl type_reaches_incomplete(Type).
type_reaches_incomplete(T) :- type_incomplete(T, _).
type_reaches_incomplete(T) :- type_reaches_incomplete(C), type_child(T, C).
Decl type_contents_unknown(Type).
type_contents_unknown(T) :- type_incomplete(T, R), R != /methods_omitted .
Decl type_reaches_unknown_contents(Type).
type_reaches_unknown_contents(T) :- type_contents_unknown(T).
type_reaches_unknown_contents(T) :- type_reaches_unknown_contents(C), type_child(T, C).
Decl type_reaches_unresolved(Type).
type_reaches_unresolved(T) :- type_incomplete(T, /unresolved).
type_reaches_unresolved(T) :- type_reaches_unresolved(C), type_child(T, C).
Decl type_assertion_cast(Site).
type_assertion_cast(Site) :- type_assertion(Site, /as), !type_assertion_const(Site).
type_assertion_cast(Site) :- type_assertion(Site, /angle_bracket), !type_assertion_const(Site).
type_assertion_cast(Site) :- type_assertion(Site, /jsdoc_type), !type_assertion_const(Site).
Decl type_is_promise(Type).
type_is_promise(T) :- type_named(T, "lib", "Promise"), type_origin_kind(T, /lib).
Decl signature_returns_awaited(Signature, Type).
signature_returns_awaited(S, T) :- signature_returns(S, P), type_is_promise(P), type_arg(P, 0, T).
signature_returns_awaited(S, T) :- signature_returns(S, T), !type_is_promise(T).

Decl module_multi_config(Module).
module_multi_config(Module) :- module_config(Module, A), module_config(Module, B), A != B.
Decl fn_signature_unresolved(Fn).
fn_signature_unresolved(Fn) :- fn_signature(Fn, Signature), signature_incomplete(Signature, _).

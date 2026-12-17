import { dl, rule } from "@lintai/sdk";

export default rule("perf.domain-no-any-type")
	.version(1)
	.program(dl`
		Decl domain_param_type(Fn, Name, Type).
		domain_param_type(Fn, Name, Type) :-
			ts.fn(Fn, File, Name), ts.fn_exported(Fn),
			lintai.glob(File, "src/domain/**"),
			ts.fn_signature(Fn, Sig), ts.signature_param(Sig, _, Type).

		Decl holds_any(Type).
		holds_any(Type) :- ts.type_kind(Type, /any).
		holds_any(Type) :- ts.type_contains(Type, Inner), ts.type_kind(Inner, /any).

		Decl violation(Fn, Name).
		violation(Fn, Name) :- domain_param_type(Fn, Name, Type), holds_any(Type).
	`)
	.report("violation")
	.message((row) => `Exported domain function ${row.Name} accepts a type containing any`);

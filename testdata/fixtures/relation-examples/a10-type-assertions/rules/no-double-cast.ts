import { dl, rule } from "@lintai/sdk";

// A cast through unknown or any hides an incompatible conversion.
export default rule("arch.no-double-cast")
	.version(1)
	.program(dl`
		Decl top(Type).
		top(T) :- ts.type_kind(T, /unknown).
		top(T) :- ts.type_kind(T, /any).
		Decl violation(Site).
		violation(Outer) :- ts.type_assertion_cast(Outer), ts.type_assertion_operand(Outer, Inner),
			ts.type_assertion_cast(Inner), ts.type_assertion_target(Inner, T), top(T).
	`)
	.report("violation")
	.message(() => "Do not cast through unknown or any");

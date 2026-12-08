import { dl, rule } from "@lintai/sdk";

// Casts to any switch off type checking for the value.
export default rule("arch.no-as-any")
	.version(1)
	.program(dl`
		Decl violation(Site).
		violation(Site) :- ts.type_assertion_cast(Site), ts.type_assertion_target(Site, T),
			ts.type_kind(T, /any).
	`)
	.report("violation")
	.message(() => "Do not assert a value to any");

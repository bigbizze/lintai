import { dl, rule } from "@lintai/sdk";

// Only domain code may assert a value to a domain type.
export default rule("arch.domain-type-casts")
	.version(1)
	.program(dl`
		Decl domain_type(Type, Name).
		domain_type(T, Name) :- ts.type_named(T, Origin, Name), ts.type_origin_kind(T, /source_file),
			lintai.glob(Origin, "src/domain/**").
		Decl violation(Site, Name).
		violation(Site, Name) :- ts.type_assertion_cast(Site), ts.site(Site, File),
			!lintai.glob(File, "src/domain/**"), ts.type_assertion_target(Site, T), domain_type(T, Name).
	`)
	.report("violation")
	.message((row) => `Only domain code may assert a value to ${row.Name}`);

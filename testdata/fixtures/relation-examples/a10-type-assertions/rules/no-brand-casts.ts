import { z } from "zod";
import { dl, rule } from "@lintai/sdk";

export const config = z.object({ definitionGlobs: z.array(z.string().min(1)).min(1) });

export default rule<z.infer<typeof config>>("semantic.no-brand-casts")
	.version(1)
	.facts(({ env }) => ({ definition_glob: env.definitionGlobs.map((pattern) => [pattern]) }))
	.program(dl`
		Decl definition_glob(Pattern) descr [extensional()].
		Decl allowed(File).
		allowed(File) :- ts.site(_, File), definition_glob(Pattern), lintai.glob(File, Pattern).

		Decl brand(Type).
		brand(T) :- ts.type_named(T, "semantic-values", "Nominal"), ts.type_origin_kind(T, /package).
		Decl contains_brand(Type, Brand).
		contains_brand(T, T) :- brand(T).
		contains_brand(T, B) :- ts.type_child(T, C), contains_brand(C, B).

		Decl scoped(Site, File).
		scoped(Site, File) :- ts.type_assertion_cast(Site), ts.site(Site, File), !allowed(File).
		Decl source_brand(Site, Brand).
		source_brand(Site, B) :- ts.type_assertion_source(Site, S), contains_brand(S, B).

		Decl violation(Site, File).
		violation(Site, File) :- scoped(Site, File), ts.type_assertion_target(Site, T),
			contains_brand(T, B), !source_brand(Site, B).
		Decl has_target(Site).
		has_target(Site) :- ts.type_assertion_target(Site, _).
		Decl indeterminate(Site, File, Reason).
		indeterminate(Site, File, /unresolved) :- scoped(Site, File),
			ts.type_assertion_target(Site, T), ts.type_reaches_unresolved(T).
		indeterminate(Site, File, /unsupported) :- scoped(Site, File), !has_target(Site).
	`)
	.report("violation", "indeterminate")
	.expectNonEmpty("brand")
	.message((row, ctx) => ctx.assertion_id === "violation"
		? `${row.File} casts a value to a semantic type outside the definition modules`
		: `Cannot read the target type of this cast (${row.Reason})`);

import { dl, optionPointer, rule } from "@lintai/sdk";
import { resolveExportedDecl } from "@lintai/sdk/ts";
import { z } from "zod";

export const config = z.object({
	writes: z
		.array(
			z.union([
				z.object({ file: z.string().min(1), name: z.string().min(1) }).strict(),
				z
					.object({ file: z.string().min(1), type: z.string().min(1), member: z.string().min(1) })
					.strict(),
			]),
		)
		.min(1),
	operationGlobs: z.array(z.string().min(1)),
});

type Write = z.infer<typeof config>["writes"][number];
const entries = (writes: readonly Write[]) =>
	writes.map((write, index) => ({ entry: optionPointer("writes", index), write }));

// Configured writes may be called only from operation modules. An entry that
// cannot be resolved is reported at its place in lintai.toml.
const policy = dl`
	Decl write_decl(Entry, File, Name) descr [extensional()].
	Decl write_owner_decl(Entry, File, Type) descr [extensional()].
	Decl write_member(Entry, Member) descr [extensional()].
	Decl operation_glob(Pattern) descr [extensional()].
	Decl allowed(File).
	allowed(File) :- ts.site(_, File), operation_glob(Pattern), lintai.glob(File, Pattern).
	${resolveExportedDecl({
		entries: "write_decl",
		space: dl.name("value"),
		kinds: [dl.name("function")],
		target: "write_function",
		issue: "write_issue",
		uncertain: "write_uncertain",
	})}
	${resolveExportedDecl({
		entries: "write_owner_decl",
		space: dl.name("type"),
		kinds: [dl.name("interface"), dl.name("class")],
		target: "write_owner",
		issue: "write_owner_issue",
		uncertain: "write_owner_uncertain",
	})}
	Decl write_target(Declaration).
	write_target(D) :- write_function(_, D).
	write_target(M) :- write_owner(E, Owner), write_member(E, Name), ts.declaration_member(M, Owner, Name).
	Decl violation(Site, File).
	violation(Site, File) :-
		ts.call_declaration(Site, Target), write_target(Target), ts.site(Site, File), !allowed(File).
	Decl unresolved(Entry, Reason).
	unresolved(E, Reason) :- write_issue(E, Reason).
	unresolved(E, Reason) :- write_owner_issue(E, Reason).
`;

export default rule<z.infer<typeof config>>("arch.writes-through-operations")
	.version(1)
	.facts(({ env }) => ({
		write_decl: entries(env.writes).flatMap(({ entry, write }) =>
			"name" in write ? [[entry, write.file, write.name]] : [],
		),
		write_owner_decl: entries(env.writes).flatMap(({ entry, write }) =>
			"member" in write ? [[entry, write.file, write.type]] : [],
		),
		write_member: entries(env.writes).flatMap(({ entry, write }) =>
			"member" in write ? [[entry, write.member]] : [],
		),
		operation_glob: env.operationGlobs.map((glob) => [glob]),
	}))
	.program(policy)
	.report("violation")
	.reportConfig("unresolved")
	.message((row, ctx) =>
		ctx.assertion_id === "unresolved"
			? `This configured write cannot be resolved to an exported function, interface or class declaration: ${row.Reason}`
			: `${row.File} calls a configured write outside the operation modules`,
	);

import { dl, rule } from "@lintai/sdk";
import { resolveExportedDecl } from "@lintai/sdk/ts";

const program = dl`
	Decl write_decl(Entry, File, Name) descr [extensional()].
	Decl write_owner_decl(Entry, File, Type) descr [extensional()].
	Decl write_member(Entry, Member) descr [extensional()].
	Decl operation_glob(Pattern) descr [extensional()].
	Decl allowed(File).
	allowed(File) :- ts.site(_, File), operation_glob(Pattern), lintai.glob(File, Pattern).
	${resolveExportedDecl({
		entries: "write_decl",
		space: dl.name("value"),
		kinds: [dl.name("function"), dl.name("variable")],
		target: "write_value",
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
	write_target(D) :- write_value(_, D).
	write_target(Member) :-
		write_owner(E, Owner), write_member(E, Name), ts.declaration_member(Member, Owner, Name).
	Decl write_member_found(Entry, Name).
	write_member_found(E, Name) :-
		write_owner(E, Owner), write_member(E, Name), ts.declaration_member(_, Owner, Name).

	Decl write_variable(Declaration).
	write_variable(D) :- write_target(D), ts.declaration(D, _, /variable).
	Decl write_variable_module(Declaration, Module).
	write_variable_module(D, M) :- write_decl(_, File, Name), ts.module_path(M, File),
		ts.module_export(X, M, Name, /value), ts.export_target(X, D), write_variable(D).
	Decl write_fn(Fn).
	write_fn(Fn) :- write_variable(D), ts.declaration_initializer_fn(D, Fn).
	Decl write_variable_classified(Declaration).
	write_variable_classified(D) :- write_variable(D), ts.declaration_initializer_fn(D, _).
	write_variable_classified(D) :- write_variable(D), ts.declaration_initializer_fn_incomplete(D, _).

	Decl violation(Site, File).
	violation(Site, File) :-
		ts.call_declaration(Site, Target), write_target(Target), ts.site(Site, File), !allowed(File).
	violation(Site, File) :-
		ts.call_declaration(Site, Target), ts.declaration_fn(Target, Fn), write_fn(Fn),
		ts.site(Site, File), !allowed(File).
	violation(Site, File) :-
		ts.call_edge(Site, Fn), write_fn(Fn), ts.site(Site, File), !allowed(File).
	Decl unresolved(Module, Reason).
	unresolved(M, Reason) :- write_decl(E, File, _), ts.module_path(M, File), write_issue(E, Reason).
	unresolved(M, Reason) :- write_owner_decl(E, File, _), ts.module_path(M, File), write_owner_issue(E, Reason).
	unresolved(M, "missing member") :- write_owner_decl(E, File, _), ts.module_path(M, File),
		write_owner(E, Owner), write_member(E, Name), !write_member_found(E, Name).
	unresolved(M, "unsupported variable initializer") :- write_variable_module(D, M), ts.declaration_initializer_fn_incomplete(D, _).
	unresolved(M, "variable is not a function") :- write_variable_module(D, M), !write_variable_classified(D).
`;

// Configured writes, including const arrow and function-expression exports, are called only from operations.
export default rule("semantic.writes-through-operations")
	.version(5)
	.facts(() => ({
		write_decl: [
			["insert", "src/store.ts", "insert"],
			["insertExpression", "src/store.ts", "insertExpression"],
			["insertSatisfies", "src/store.ts", "insertSatisfies"],
			["insertAnnotated", "src/store.ts", "insertAnnotated"],
			["insertMemo", "src/store.ts", "insertMemo"],
		],
		write_owner_decl: [],
		write_member: [],
		operation_glob: [["src/operations/**"]],
	}))
	.program(program)
	.report("violation", "unresolved")
	.message((row) =>
		"Reason" in row
			? `A configured write could not be resolved to an exported function, function variable, interface or class declaration: ${row.Reason}`
			: `${row.File} calls a configured write outside the operation modules`,
	);

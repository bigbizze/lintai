import { dl, rule } from "@lintai/sdk";
import { resolveExportedDecl } from "@lintai/sdk/ts";

const program = dl`
	Decl write_decl(File, Name) descr [extensional()].
	Decl write_owner_decl(File, Type) descr [extensional()].
	Decl write_member(Type, Member) descr [extensional()].
	Decl operation_glob(Pattern) descr [extensional()].
	Decl allowed(File).
	allowed(File) :- ts.site(_, File), operation_glob(Pattern), lintai.glob(File, Pattern).
	${resolveExportedDecl({
		entries: "write_decl",
		space: dl.name("value"),
		kinds: [dl.name("function"), dl.name("variable")],
		target: "write_target",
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
	write_target(Member) :-
		write_owner(Owner), ts.declaration(Owner, Type, _), write_member(Type, Name),
		ts.declaration_member(Member, Owner, Name).
	Decl write_member_found(Type, Name).
	write_member_found(Type, Name) :-
		write_owner(Owner), ts.declaration(Owner, Type, _), write_member(Type, Name), ts.declaration_member(_, Owner, Name).

	Decl write_variable(Declaration).
	write_variable(D) :- write_target(D), ts.declaration(D, _, /variable).
	Decl write_variable_module(Declaration, Module).
	write_variable_module(D, M) :- write_decl(File, Name), ts.module_path(M, File),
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
	unresolved(M, Reason) :- write_decl(File, _), ts.module_path(M, File), write_issue(Reason).
	unresolved(M, Reason) :- write_owner_decl(File, _), ts.module_path(M, File), write_owner_issue(Reason).
	unresolved(M, "missing member") :- write_owner_decl(File, Type), ts.module_path(M, File),
		write_owner(Owner), ts.declaration(Owner, Type, _), write_member(Type, Name), !write_member_found(Type, Name).
	unresolved(M, "unsupported variable initializer") :- write_variable_module(D, M), ts.declaration_initializer_fn_incomplete(D, _).
	unresolved(M, "variable is not a function") :- write_variable_module(D, M), !write_variable_classified(D).
`;

// Configured writes, including const arrow and function-expression exports, are called only from operations.
export default rule("semantic.writes-through-operations")
	.version(4)
	.facts(() => ({
		write_decl: [
			["src/store.ts", "insert"],
			["src/store.ts", "insertExpression"],
			["src/store.ts", "insertSatisfies"],
			["src/store.ts", "insertAnnotated"],
			["src/store.ts", "insertMemo"],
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

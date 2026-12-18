import { dl, rule } from "@lintai/sdk";

export default rule("perf.no-cycles")
	.version(1)
	.program(dl`
		Decl source(File).
		source(File) :- ts.module_path(_, File), lintai.glob(File, "src/**").

		Decl cycle_pair(A, B).
		cycle_pair(A, B) :-
			source(A), source(B), A != B,
			ts.imports_reach(A, B), ts.imports_reach(B, A).

		Decl violation(Module, From, To).
		violation(Module, From, To) :-
			ts.module_path(Module, From), cycle_pair(From, To).
	`)
	.report("violation")
	.message((row) => `Import cycle between ${row.From} and ${row.To}`);

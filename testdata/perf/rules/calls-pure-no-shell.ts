import { dl, rule } from "@lintai/sdk";

export default rule("perf.calls-pure-no-shell")
	.version(1)
	.program(dl`
		Decl violation(Caller, CallerFile, CallerName, CalleeFile, CalleeName).
		violation(Caller, CallerFile, CallerName, CalleeFile, CalleeName) :-
			ts.fn(Caller, CallerFile, CallerName),
			lintai.glob(CallerFile, "src/pure/**"),
			ts.calls_reach(Caller, Callee),
			ts.fn(Callee, CalleeFile, CalleeName),
			lintai.glob(CalleeFile, "src/shell/**").
	`)
	.report("violation")
	.message((row) => `${row.CallerFile}:${row.CallerName} reaches shell ${row.CalleeFile}:${row.CalleeName}`);

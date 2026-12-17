import { dl, rule } from "@lintai/sdk";

export default rule("perf.calls-core-no-infra")
	.version(1)
	.program(dl`
		Decl violation(Caller, CallerFile, CallerName, CalleeFile, CalleeName).
		violation(Caller, CallerFile, CallerName, CalleeFile, CalleeName) :-
			ts.fn(Caller, CallerFile, CallerName),
			lintai.glob(CallerFile, "src/core/**"),
			ts.calls_reach(Caller, Callee),
			ts.fn(Callee, CalleeFile, CalleeName),
			lintai.glob(CalleeFile, "src/infra/**").
	`)
	.report("violation")
	.message((row) => `${row.CallerFile}:${row.CallerName} reaches infra ${row.CalleeFile}:${row.CalleeName}`);

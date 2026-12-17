import { dl, rule } from "@lintai/sdk";

export default rule("perf.calls-domain-no-sink")
	.version(1)
	.program(dl`
		Decl violation(Caller, CallerFile, CallerName, CalleeFile, CalleeName).
		violation(Caller, CallerFile, CallerName, CalleeFile, CalleeName) :-
			ts.fn(Caller, CallerFile, CallerName),
			ts.fn_exported(Caller),
			lintai.glob(CallerFile, "src/domain/**"),
			ts.calls_reach(Caller, Callee),
			ts.fn(Callee, CalleeFile, CalleeName),
			lintai.glob(CalleeFile, "src/sink/**").
	`)
	.report("violation")
	.message((row) => `${row.CallerFile}:${row.CallerName} reaches sink ${row.CalleeFile}:${row.CalleeName}`);

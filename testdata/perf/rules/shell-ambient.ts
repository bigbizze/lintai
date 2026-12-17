import { dl, rule } from "@lintai/sdk";

export default rule("perf.shell-ambient")
	.version(1)
	.program(dl`
		Decl shell_scope(Shell).
		shell_scope(Shell) :- ts.module_path(_, Shell), lintai.glob(Shell, "src/shell/**").

		Decl violation(Site, Shell, File, Source).
		violation(Site, Shell, File, Source) :-
			shell_scope(Shell),
			ts.imports_reach(Shell, File),
			ts.site(Site, File),
			ts.ambient_use(Site, Source, _),
			Source != /clock.
	`)
	.report("violation")
	.message((row) => `Shell ${row.Shell} reaches ambient ${row.Source} in ${row.File}`);

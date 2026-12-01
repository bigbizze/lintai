import { dl, rule } from "@lintai/sdk";

// Core modules may import only approved packages and ambient modules.
export default rule("arch.core-approved-packages")
	.version(1)
	.program(dl`
		Decl core_module(File).
		core_module(File) :- ts.module_path(_, File), lintai.glob(File, "src/core/**").
		Decl violation(Site, File, Target).
		violation(Site, File, Pkg) :- core_module(File), ts.import_edge(Site, File, _, _),
			ts.import_package(Site, Pkg), Pkg != "approved-lib".
		violation(Site, File, Module) :- core_module(File), ts.import_edge(Site, File, _, _),
			ts.import_ambient(Site, Module), Module != "virtual:approved".
		violation(Site, File, Specifier) :- core_module(File), ts.import_edge(Site, File, _, Specifier),
			ts.import_unresolved(Site).
		violation(Site, File, Specifier) :- core_module(File), ts.import_edge(Site, File, _, Specifier),
			!ts.import_classified(Site).
	`)
	.report("violation")
	.expectNonEmpty("core_module")
	.message((row) => `Core modules must not import ${row.Target}`);

#!/usr/bin/env node
import { copyFileSync, cpSync, mkdirSync, rmSync, statSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs as parseUtilArgs } from "node:util";

export function sameFile(a, b) {
	try {
		const sa = statSync(a, { bigint: true });
		const sb = statSync(b, { bigint: true });
		return sa.dev === sb.dev && sa.ino === sb.ino;
	} catch {
		return false;
	}
}

const templateRoot = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(templateRoot, "../..");

const LAYERED_CONFIGS = {
	default: {
		layers: [
			{ name: "shell", dir: "shell", count: 34 },
			{ name: "domain1", dir: "domain", count: 56 },
			{ name: "domain2", dir: "domain", count: 56 },
			{ name: "core1", dir: "core", count: 56 },
			{ name: "core2", dir: "core", count: 56 },
			{ name: "core3", dir: "core", count: 56 },
			{ name: "pure1", dir: "pure", count: 56 },
			{ name: "pure2", dir: "pure", count: 56 },
			{ name: "util1", dir: "util", count: 56 },
			{ name: "util2", dir: "util", count: 56 },
		],
		fanoutOffsets: [0, 1, 3, 7, 13, 19],
		callLanes: 5,
		localSitesPerFile: 120,
		infraCount: 4,
		sinkCount: 4,
		domainTypeModules: 8,
		ambientClockFiles: 20,
		ambientEnvFiles: 2,
	},
	small: {
		layers: [
			{ name: "shell", dir: "shell", count: 2 },
			{ name: "domain1", dir: "domain", count: 3 },
			{ name: "domain2", dir: "domain", count: 3 },
			{ name: "core1", dir: "core", count: 3 },
			{ name: "core2", dir: "core", count: 3 },
			{ name: "pure1", dir: "pure", count: 3 },
			{ name: "util1", dir: "util", count: 3 },
		],
		fanoutOffsets: [0, 1],
		callLanes: 2,
		localSitesPerFile: 10,
		infraCount: 2,
		sinkCount: 2,
		domainTypeModules: 3,
		ambientClockFiles: 3,
		ambientEnvFiles: 1,
	},
};

function pad(n) {
	return String(n).padStart(2, "0");
}

function importSpecifier(fromRel, toRel) {
	const rel = path.posix.relative(path.posix.dirname(fromRel), toRel).replace(/\.ts$/, "");
	return rel.startsWith(".") ? rel : `./${rel}`;
}

function writeRel(base, rel, content) {
	const full = path.join(base, rel);
	mkdirSync(path.dirname(full), { recursive: true });
	writeFileSync(full, content, "utf8");
}

function copySdk(outRoot) {
	const outSdkDir = path.join(outRoot, "node_modules", "@lintai", "sdk");
	rmSync(outSdkDir, { recursive: true, force: true });
	cpSync(path.join(repoRoot, "packages", "sdk", "src"), outSdkDir, {
		recursive: true,
		filter: (src) => !src.endsWith(".test.ts"),
	});
}

function generateLayeredSources(srcDir, cfg) {
	const {
		layers,
		fanoutOffsets,
		callLanes,
		localSitesPerFile,
		infraCount,
		sinkCount,
		domainTypeModules,
		ambientClockFiles,
		ambientEnvFiles,
	} = cfg;

	function layerFileRel(layerIndex, idx) {
		const layer = layers[layerIndex];
		return `${layer.dir}/${layer.name}_m${pad(idx)}.ts`;
	}

	rmSync(srcDir, { recursive: true, force: true });
	mkdirSync(srcDir, { recursive: true });

	writeRel(
		srcDir,
		"globals.d.ts",
		"declare var process: { env: Record<string, string | undefined> };\n",
	);

	writeRel(
		srcDir,
		"types/schema.ts",
		`export interface LeafId {
	readonly id: string;
	readonly version: number;
}

export interface MetaInfo {
	readonly owner: LeafId;
	readonly tag: string;
}

export interface Envelope<T> {
	readonly meta: MetaInfo;
	readonly payload: T;
}

export interface CleanRecord {
	readonly envelope: Envelope<LeafId>;
	readonly items: readonly MetaInfo[];
}

export interface UnsafeRecord {
	readonly envelope: Envelope<LeafId>;
	readonly extra: { readonly raw: any };
}
`,
	);

	for (let i = 0; i < infraCount; i++) {
		writeRel(
			srcDir,
			`infra/i${pad(i)}.ts`,
			`export function infraOp${pad(i)}(v: number): number {\n\treturn v + ${i + 1};\n}\n`,
		);
	}
	for (let i = 0; i < sinkCount; i++) {
		writeRel(
			srcDir,
			`sink/k${pad(i)}.ts`,
			`export function sinkOp${pad(i)}(v: number): number {\n\treturn v + ${i + 10};\n}\n`,
		);
	}

	writeRel(
		srcDir,
		"shell/isolated_leaf.ts",
		"export function shellIsolated(v: number): number {\n\treturn v + 1;\n}\n",
	);
	writeRel(
		srcDir,
		"pure/bad_shell_call.ts",
		`import { shellIsolated } from "../shell/isolated_leaf";\n\nexport function pureCallsShell(v: number): number {\n\treturn shellIsolated(v);\n}\n`,
	);

	writeRel(
		srcDir,
		"cycle/a.ts",
		`import { cycleB } from "./b";\n\nexport function cycleA(n: number): number {\n\treturn n <= 0 ? 0 : cycleB(n - 1);\n}\n`,
	);
	writeRel(
		srcDir,
		"cycle/b.ts",
		`import { cycleA } from "./a";\n\nexport function cycleB(n: number): number {\n\treturn n <= 0 ? 1 : cycleA(n - 1);\n}\n`,
	);

	for (let l = 0; l < layers.length; l++) {
		const layer = layers[l];
		const nextLayer = l + 1 < layers.length ? layers[l + 1] : null;
		for (let i = 0; i < layer.count; i++) {
			const rel = layerFileRel(l, i);
			const lines = [];

			const imports = [];
			if (nextLayer) {
				for (const off of fanoutOffsets) {
					const targetIdx = (i + off) % nextLayer.count;
					const targetRel = layerFileRel(l + 1, targetIdx);
					const alias = `m${pad(targetIdx)}`;
					const spec = importSpecifier(rel, targetRel);
					const names = [];
					for (let k = 0; k < callLanes; k++) {
						names.push(`lane${k} as ${alias}_lane${k}`);
					}
					imports.push({ alias, names, spec });
					lines.push(`import { ${names.join(", ")} } from "${spec}";`);
				}
			}

			const isCoreInfraViolator = layer.name === "core1" && i === 0;
			const isDomainSinkViolator = layer.name === "domain1" && i === 0;
			const isDomainTypeModule = layer.name === "domain1" && i < domainTypeModules;
			const isDomainAnyViolator = layer.name === "domain1" && i === 0;

			if (isCoreInfraViolator) {
				lines.push(`import { infraOp00 } from "../infra/i00";`);
			}
			if (isDomainSinkViolator) {
				lines.push(`import { sinkOp00 } from "../sink/k00";`);
			}
			if (isDomainTypeModule) {
				lines.push(`import type { CleanRecord, UnsafeRecord } from "../types/schema";`);
			}

			lines.push("");
			lines.push("function bump(v: number): number {");
			lines.push("\treturn v + 1;");
			lines.push("}");
			lines.push("");

			for (let k = 0; k < callLanes; k++) {
				lines.push(`export function lane${k}(v: number): number {`);
				lines.push("\tlet acc = v;");
				if (nextLayer) {
					for (const imp of imports) {
						lines.push(`\tacc += ${imp.alias}_lane${k}(acc);`);
					}
				} else {
					if (k === 0 && i < ambientClockFiles) {
						lines.push("\tacc += Date.now();");
					}
					if (k === 0 && i < ambientEnvFiles) {
						lines.push(`\tacc += process.env.PERF_MODE_${pad(i)} ? 1 : 0;`);
					}
				}
				if (k === 0 && isCoreInfraViolator) {
					lines.push("\tacc += infraOp00(acc);");
				}
				if (k === 0 && isDomainSinkViolator) {
					lines.push("\tacc += sinkOp00(acc);");
				}
				lines.push("\treturn acc;");
				lines.push("}");
				lines.push("");
			}

			lines.push("export function work(seed: number): number {");
			lines.push("\tlet acc = seed;");
			for (let s = 0; s < localSitesPerFile; s++) {
				lines.push("\tacc = bump(acc);");
			}
			lines.push("\treturn acc;");
			lines.push("}");

			if (isDomainTypeModule) {
				lines.push("");
				const paramType = isDomainAnyViolator ? "UnsafeRecord" : "CleanRecord";
				lines.push(`export function handleRecord(input: ${paramType}): string {`);
				lines.push("\treturn input.envelope.meta.owner.id;");
				lines.push("}");
			}

			lines.push("");
			writeRel(srcDir, rel, lines.join("\n"));
		}
	}
}

function copyLayeredStaticInputs(outRoot) {
	mkdirSync(outRoot, { recursive: true });
	if (sameFile(outRoot, templateRoot)) return;

	const outRulesDir = path.join(outRoot, "rules");
	rmSync(outRulesDir, { recursive: true, force: true });
	cpSync(path.join(templateRoot, "rules"), outRulesDir, { recursive: true });
	copySdk(outRoot);
	copyFileSync(path.join(templateRoot, "lintai.toml"), path.join(outRoot, "lintai.toml"));
	copyFileSync(path.join(templateRoot, "tsconfig.json"), path.join(outRoot, "tsconfig.json"));
}

const MANY_HELPER_RULES = [
	{
		name: "helper-no-await-in-domain",
		program: `
		Decl violation(Fn, File, Name).
		violation(Fn, File, Name) :-
			ts.fn(Fn, File, Name),
			lintai.glob(File, "src/domain/**"),
			ts.fn_awaits(Fn),
			ts.fn_suspends(Fn).
	`,
		message: "Domain function ${row.File}:${row.Name} awaits",
	},
	{
		name: "helper-module-suspension",
		program: `
		Decl violation(Mod, File).
		violation(Mod, File) :-
			ts.module_path(Mod, File),
			lintai.glob(File, "src/domain/**"),
			ts.module_has_suspension(File).
	`,
		message: "Domain module ${row.File} contains a suspension site",
	},
	{
		name: "helper-no-module-sites",
		program: `
		Decl violation(Site, File).
		violation(Site, File) :-
			ts.site_at_module(Site, Mod),
			ts.module_path(Mod, File),
			lintai.glob(File, "src/service/**"),
			ts.call_edge(Site, _).
	`,
		message: "Top-level module call in ${row.File}",
	},
	{
		name: "helper-site-within-domain",
		program: `
		Decl violation(Site, File, Name).
		violation(Site, File, Name) :-
			ts.fn(Outer, File, Name),
			lintai.glob(File, "src/domain/**"),
			ts.site_within_fn(Site, Outer),
			ts.ambient_use(Site, /env, _).
	`,
		message: "Domain function ${row.File}:${row.Name} reads env inside nested site",
	},
	{
		name: "helper-site-in-fn-ambient",
		program: `
		Decl violation(Site, File, Name).
		violation(Site, File, Name) :-
			ts.site_in_fn(Site, Fn),
			ts.fn(Fn, File, Name),
			lintai.glob(File, "src/service/**"),
			ts.ambient_use(Site, /env, _).
	`,
		message: "Service function ${row.File}:${row.Name} directly reads env",
	},
	{
		name: "helper-import-runtime",
		program: `
		Decl violation(Imp, From, To).
		violation(Imp, From, To) :-
			ts.import_runtime(Imp),
			ts.import_classified(Imp),
			ts.import_edge(Imp, From, To, _),
			ts.module_imports(From, To),
			lintai.glob(From, "src/api/**"),
			lintai.glob(To, "src/util/**").
	`,
		message: "API module ${row.From} directly imports util ${row.To}",
	},
	{
		name: "helper-reexports",
		program: `
		Decl violation(Site, File, SourceMod, Name).
		violation(Site, File, SourceMod, Name) :-
			ts.export_from(Site, SourceMod, Name),
			ts.site(Site, File),
			lintai.glob(File, "src/api/**").
	`,
		message: "API module ${row.File} re-exports ${row.Name} from ${row.SourceMod}",
	},
	{
		name: "helper-owner-ambient",
		program: `
		Decl violation(Fn, File, Name, Source).
		violation(Fn, File, Name, Source) :-
			ts.fn(Fn, File, Name),
			lintai.glob(File, "src/domain/**"),
			ts.owner_reaches_ambient(Fn, Source),
			Source != /clock.
	`,
		message: "Domain function ${row.File}:${row.Name} reaches ambient ${row.Source}",
	},
	{
		name: "helper-module-ambient",
		program: `
		Decl violation(Mod, File, Source).
		violation(Mod, File, Source) :-
			ts.module_path(Mod, File),
			lintai.glob(File, "src/api/**"),
			ts.module_reaches_ambient(File, Source),
			Source != /clock.
	`,
		message: "API module ${row.File} reaches ambient ${row.Source}",
	},
	{
		name: "helper-calls-or-refs",
		program: `
		Decl violation(Caller, CallerFile, CalleeFile).
		violation(Caller, CallerFile, CalleeFile) :-
			ts.fn(Caller, CallerFile, _),
			lintai.glob(CallerFile, "src/domain/**"),
			ts.calls_or_refs_reach(Caller, Callee),
			ts.fn(Callee, CalleeFile, _),
			lintai.glob(CalleeFile, "src/api/**").
	`,
		message: "Domain ${row.CallerFile} calls or references API ${row.CalleeFile}",
	},
	{
		name: "helper-unresolved-calls",
		program: `
		Decl violation(Fn, File, Name).
		violation(Fn, File, Name) :-
			ts.fn(Fn, File, Name),
			lintai.glob(File, "src/service/**"),
			ts.owner_reaches_unresolved(Fn),
			ts.module_has_unresolved_call(File).
	`,
		message: "Service function ${row.File}:${row.Name} reaches unresolved call",
	},
	{
		name: "helper-type-casts",
		program: `
		Decl violation(Site, File).
		violation(Site, File) :-
			ts.type_assertion_cast(Site),
			ts.site(Site, File),
			lintai.glob(File, "src/domain/**").
	`,
		message: "Disallowed type cast in ${row.File}",
	},
];

function generateManySmallCatalogHelperWorkload(outRoot) {
	if (sameFile(outRoot, templateRoot)) {
		throw new Error(
			`Refusing to generate "many-small-catalog-helper" workload directly into ${templateRoot} because it would delete tracked rules and overwrite lintai.toml`,
		);
	}
	const srcDir = path.join(outRoot, "src");
	rmSync(srcDir, { recursive: true, force: true });
	mkdirSync(srcDir, { recursive: true });

	writeRel(
		srcDir,
		"globals.d.ts",
		"declare var process: { env: Record<string, string | undefined> };\n",
	);

	writeRel(
		srcDir,
		"types/models.ts",
		`export interface ModelId {
	readonly id: string;
}

export interface ModelBox<T> {
	readonly id: ModelId;
	readonly value: T;
}

export interface CleanModel {
	readonly box: ModelBox<string>;
}
`,
	);

	const countPerTier = 15;
	for (let i = 0; i < countPerTier; i++) {
		const lines = [
			`export function utilCalc${pad(i)}(v: number): number {`,
			`\tlet out = v + ${i + 1};`,
			`\tfor (let j = 0; j < 2; j++) {`,
			`\t\tout += j;`,
			`\t}`,
			...(i < 3 ? ["\tout += Date.now();"] : []),
			...(i === 0 ? [`\tout += process.env.HELPER_FLAG ? 1 : 0;`] : []),
			`\treturn out;`,
			`}`,
			"",
			`export async function utilAsync${pad(i)}(v: number): Promise<number> {`,
			`\tconst base = await Promise.resolve(v + ${i});`,
			`\treturn utilCalc${pad(i)}(base);`,
			`}`,
			"",
			`export function utilCallback${pad(i)}(v: number, fn: (n: number) => number): number {`,
			`\treturn fn(v + ${i});`,
			`}`,
			"",
		];
		writeRel(srcDir, `util/u${pad(i)}.ts`, lines.join("\n"));
	}

	writeRel(
		srcDir,
		"api/leaf_callback.ts",
		`export function apiLeaf(v: number): number {\n\treturn v * 2;\n}\n`,
	);

	for (let i = 0; i < countPerTier; i++) {
		const u0 = pad(i);
		const u1 = pad((i + 1) % countPerTier);
		const lines = [
			`import type { CleanModel } from "../types/models";`,
			`import { utilAsync${u0}, utilCalc${u0}, utilCallback${u0} } from "../util/u${u0}";`,
			`import { utilCalc${u1} } from "../util/u${u1}";`,
		];
		if (i === 0) {
			lines.push(`import { apiLeaf } from "../api/leaf_callback";`);
		}
		lines.push("");
		lines.push(`export function domainOp${pad(i)}(v: number, _m?: CleanModel): number {`);
		lines.push(`\tconst runner = (n: number): number => {`);
		if (i === 1) {
			lines.push(`\t\tconst envBoost = process.env.DOMAIN_NESTED ? 1 : 0;`);
			lines.push(`\t\treturn utilCalc${u0}(n + envBoost);`);
		} else {
			lines.push(`\t\treturn utilCalc${u0}(n);`);
		}
		lines.push(`\t};`);
		if (i === 0) {
			lines.push(`\tconst refFn = apiLeaf;`);
			lines.push(`\tconst raw = (v as unknown as number) + utilCallback${u0}(v, refFn);`);
			lines.push(`\treturn raw + utilCalc${u1}(runner(v));`);
		} else {
			lines.push(`\treturn utilCallback${u0}(v, runner) + utilCalc${u1}(v);`);
		}
		lines.push(`}`);
		if (i === 2) {
			lines.push("");
			lines.push(`export async function domainSuspended(v: number): Promise<number> {`);
			lines.push(`\treturn await utilAsync${u0}(v);`);
			lines.push(`}`);
		}
		lines.push("");
		writeRel(srcDir, `domain/d${pad(i)}.ts`, lines.join("\n"));
	}

	for (let i = 0; i < countPerTier; i++) {
		const d0 = pad(i);
		const d1 = pad((i + 1) % countPerTier);
		const lines = [
			`import { domainOp${d0} } from "../domain/d${d0}";`,
			`import { domainOp${d1} } from "../domain/d${d1}";`,
			"",
		];
		if (i === 0) {
			lines.push(`const bootValue = domainOp${d0}(1);`);
			lines.push("");
		}
		lines.push(`export function serviceOp${pad(i)}(v: number, dyn?: unknown): number {`);
		lines.push(`\tlet acc = domainOp${d0}(v) + domainOp${d1}(v);`);
		if (i === 0) {
			lines.push(`\tacc += bootValue;`);
			lines.push(`\tacc += process.env.SERVICE_ENV ? 1 : 0;`);
		}
		if (i === 1) {
			lines.push(`\tif (dyn) {`);
			lines.push(`\t\tacc += (dyn as any)(v);`);
			lines.push(`\t}`);
		}
		lines.push(`\treturn acc;`);
		lines.push(`}`);
		lines.push("");
		writeRel(srcDir, `service/s${pad(i)}.ts`, lines.join("\n"));
	}

	for (let i = 0; i < countPerTier; i++) {
		const s0 = pad(i);
		const s1 = pad((i + 1) % countPerTier);
		const lines = [
			`import { serviceOp${s0} } from "../service/s${s0}";`,
			`import { serviceOp${s1} } from "../service/s${s1}";`,
		];
		if (i === 0) {
			lines.push(`import { utilCalc00 } from "../util/u00";`);
			lines.push(`export { serviceOp${s0} } from "../service/s${s0}";`);
		}
		lines.push("");
		lines.push(`export function apiHandler${pad(i)}(v: number): number {`);
		lines.push(`\tlet acc = serviceOp${s0}(v) + serviceOp${s1}(v);`);
		if (i === 0) {
			lines.push(`\tacc += utilCalc00(v);`);
		}
		lines.push(`\treturn acc;`);
		lines.push(`}`);
		lines.push("");
		writeRel(srcDir, `api/a${pad(i)}.ts`, lines.join("\n"));
	}

	const outRulesDir = path.join(outRoot, "rules");
	rmSync(outRulesDir, { recursive: true, force: true });
	mkdirSync(outRulesDir, { recursive: true });
	for (const r of MANY_HELPER_RULES) {
		const content = `import { dl, rule } from "@lintai/sdk";

export default rule("perf.${r.name}")
	.version(1)
	.program(dl\`${r.program}\`)
	.report("violation")
	.message((row) => \`${r.message}\`);
`;
		writeRel(outRulesDir, `${r.name}.ts`, content);
	}
	copySdk(outRoot);

	const entries = MANY_HELPER_RULES.map((r) => `\t"rules/${r.name}.ts",`).join("\n");
	writeFileSync(
		path.join(outRoot, "lintai.toml"),
		`[rules]\nentries = [\n${entries}\n]\n\n[producers.ts]\nfiles = "tsconfig"\n`,
		"utf8",
	);
	copyFileSync(path.join(templateRoot, "tsconfig.json"), path.join(outRoot, "tsconfig.json"));
}

function generateLayeredWorkload(outRoot, cfg) {
	generateLayeredSources(path.join(outRoot, "src"), cfg);
	copyLayeredStaticInputs(outRoot);
}

const WORKLOAD_GENERATORS = new Map([
	["default", (outRoot) => generateLayeredWorkload(outRoot, LAYERED_CONFIGS.default)],
	["small", (outRoot) => generateLayeredWorkload(outRoot, LAYERED_CONFIGS.small)],
	["many-small-catalog-helper", generateManySmallCatalogHelperWorkload],
]);

export const WORKLOADS = Object.freeze([...WORKLOAD_GENERATORS.keys()]);
export const DEFAULT_WORKLOAD = WORKLOADS[0];

export function normalizeWorkload(name) {
	if (name === undefined || name === null || name === "") return DEFAULT_WORKLOAD;
	const canonical = String(name);
	if (!WORKLOAD_GENERATORS.has(canonical)) {
		throw new Error(`Unknown workload "${name}". Expected one of: ${WORKLOADS.join(", ")}`);
	}
	return canonical;
}

export function generateWorkload(outDir, workloadName = DEFAULT_WORKLOAD) {
	const canonical = normalizeWorkload(workloadName);
	const outRoot = path.resolve(outDir);
	WORKLOAD_GENERATORS.get(canonical)(outRoot);
	return { workload: canonical, outRoot };
}

function parseCliArgs(argv) {
	const { values, positionals } = parseUtilArgs({
		args: argv,
		strict: true,
		allowPositionals: true,
		options: {
			workload: { type: "string" },
		},
	});
	if (values.workload === "") {
		throw new Error("--workload requires a value");
	}
	if (positionals.length !== 1) {
		throw new Error(
			`Usage: node testdata/perf/generate.mjs <output-dir> [--workload ${WORKLOADS.join("|")}]`,
		);
	}
	return {
		outArg: positionals[0],
		workload: values.workload !== undefined ? normalizeWorkload(values.workload) : DEFAULT_WORKLOAD,
	};
}

const isMain =
	Boolean(process.argv[1]) && sameFile(process.argv[1], fileURLToPath(import.meta.url));

if (isMain) {
	try {
		const { outArg, workload } = parseCliArgs(process.argv.slice(2));
		const result = generateWorkload(outArg, workload);
		console.log(`Generated ${result.workload} perf workload in`, result.outRoot);
	} catch (err) {
		console.error(err instanceof Error ? err.message : String(err));
		process.exit(1);
	}
}

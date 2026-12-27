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

function pad3(n) {
	return String(n).padStart(3, "0");
}

function guardNotTemplateRoot(outRoot, workloadName) {
	if (sameFile(outRoot, templateRoot)) {
		throw new Error(
			`Refusing to generate "${workloadName}" workload directly into ${templateRoot} because it would delete tracked rules and overwrite lintai.toml`,
		);
	}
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
	guardNotTemplateRoot(outRoot, "many-small-catalog-helper");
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

function writeRuleWorkspace(outRoot, rules) {
	const outRulesDir = path.join(outRoot, "rules");
	rmSync(outRulesDir, { recursive: true, force: true });
	mkdirSync(outRulesDir, { recursive: true });
	for (const r of rules) {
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

	const entries = rules.map((r) => `\t"rules/${r.name}.ts",`).join("\n");
	writeFileSync(
		path.join(outRoot, "lintai.toml"),
		`[rules]\nentries = [\n${entries}\n]\n\n[producers.ts]\nfiles = "tsconfig"\n`,
		"utf8",
	);
	copyFileSync(path.join(templateRoot, "tsconfig.json"), path.join(outRoot, "tsconfig.json"));
}

function writeLayeredCallComponent(
	srcDir,
	{ dir, prefix, layers, filesPerLayer, fnsPerFile, fanoutOffsets, extraImports, extraCalls },
) {
	const width = filesPerLayer * fnsPerFile;
	const fnName = (l, idx) => `${prefix}_l${pad(l)}_f${pad(idx)}`;
	const fileRel = (l, fileIdx) => `${dir}/${prefix}_l${pad(l)}_p${pad(fileIdx)}.ts`;

	for (let l = 0; l < layers; l++) {
		const hasNext = l + 1 < layers;
		for (let f = 0; f < filesPerLayer; f++) {
			const rel = fileRel(l, f);
			const lines = [];
			const importedByFile = new Map();

			if (hasNext) {
				for (let local = 0; local < fnsPerFile; local++) {
					const idx = f * fnsPerFile + local;
					for (const off of fanoutOffsets) {
						const targetIdx = (idx + off) % width;
						const targetFile = Math.floor(targetIdx / fnsPerFile);
						const targetName = fnName(l + 1, targetIdx);
						if (!importedByFile.has(targetFile)) importedByFile.set(targetFile, new Set());
						importedByFile.get(targetFile).add(targetName);
					}
				}
				for (const targetFile of [...importedByFile.keys()].sort((a, b) => a - b)) {
					const spec = importSpecifier(rel, fileRel(l + 1, targetFile));
					const names = [...importedByFile.get(targetFile)].sort();
					lines.push(`import { ${names.join(", ")} } from "${spec}";`);
				}
			}

			if (extraImports) {
				for (const imp of extraImports(l, f, rel)) {
					lines.push(imp);
				}
			}
			if (lines.length > 0) lines.push("");

			for (let local = 0; local < fnsPerFile; local++) {
				const idx = f * fnsPerFile + local;
				lines.push(`export function ${fnName(l, idx)}(v: number): number {`);
				lines.push(`\tlet acc = v + ${idx + 1};`);
				if (hasNext) {
					for (const off of fanoutOffsets) {
						const targetIdx = (idx + off) % width;
						lines.push(`\tacc += ${fnName(l + 1, targetIdx)}(acc);`);
					}
				}
				if (extraCalls) {
					for (const call of extraCalls(l, idx)) {
						lines.push(`\t${call}`);
					}
				}
				lines.push("\treturn acc;");
				lines.push("}");
				lines.push("");
			}
			writeRel(srcDir, rel, lines.join("\n"));
		}
	}
}

function generateVrCallGraphSources(srcDir) {
	rmSync(srcDir, { recursive: true, force: true });
	mkdirSync(srcDir, { recursive: true });

	writeRel(
		srcDir,
		"sink/sink_00.ts",
		[
			"export function sink00(v: number): number {",
			"\treturn v + 101;",
			"}",
			"",
			"export function sink01(v: number): number {",
			"\treturn v + 102;",
			"}",
			"",
		].join("\n"),
	);

	writeLayeredCallComponent(srcDir, {
		dir: "graph",
		prefix: "g",
		layers: 10,
		filesPerLayer: 4,
		fnsPerFile: 20,
		fanoutOffsets: [0, 1, 7, 19],
		extraImports: (l, f, rel) =>
			l === 4 && f === 0
				? [`import { sink00, sink01 } from "${importSpecifier(rel, "sink/sink_00.ts")}";`]
				: [],
		extraCalls: (l, idx) => {
			if (l === 4 && idx === 0) return ["acc += sink00(acc);"];
			if (l === 4 && idx === 1) return ["acc += sink01(acc);"];
			return [];
		},
	});

	writeRel(
		srcDir,
		"entry/entry_00.ts",
		[
			'import { g_l05_f00, g_l05_f01 } from "../graph/g_l05_p00";',
			"",
			"export function entry00(v: number): number {",
			"\treturn g_l05_f00(v + 1);",
			"}",
			"",
			"export function entry01(v: number): number {",
			"\treturn g_l05_f01(v + 2);",
			"}",
			"",
		].join("\n"),
	);
}

function generateVrRepeatedMissesSources(srcDir) {
	rmSync(srcDir, { recursive: true, force: true });
	mkdirSync(srcDir, { recursive: true });

	writeLayeredCallComponent(srcDir, {
		dir: "bg",
		prefix: "bg",
		layers: 8,
		filesPerLayer: 4,
		fnsPerFile: 16,
		fanoutOffsets: [0, 1, 5, 13],
	});

	writeRel(
		srcDir,
		"hit/hit_target.ts",
		[
			"export function hitTarget00(v: number): number {",
			"\treturn v + 1;",
			"}",
			"",
			"export function hitTarget01(v: number): number {",
			"\treturn v + 2;",
			"}",
			"",
		].join("\n"),
	);

	writeRel(
		srcDir,
		"hit/hit_root.ts",
		[
			'import { hitTarget00, hitTarget01 } from "./hit_target";',
			"",
			"export function hitRoot00(v: number): number {",
			"\treturn hitTarget00(v);",
			"}",
			"",
			"export function hitRoot01(v: number): number {",
			"\treturn hitTarget01(v);",
			"}",
			"",
		].join("\n"),
	);

	writeLayeredCallComponent(srcDir, {
		dir: "comp_a",
		prefix: "ca",
		layers: 5,
		filesPerLayer: 1,
		fnsPerFile: 20,
		fanoutOffsets: [0, 1, 5],
		extraImports: (l, f, rel) =>
			l === 0 && f === 0
				? [
						`import { hitTarget00, hitTarget01 } from "${importSpecifier(rel, "hit/hit_target.ts")}";`,
					]
				: [],
		extraCalls: (l, idx) => {
			if (l === 0 && idx === 0) return ["acc += hitTarget00(acc);"];
			if (l === 0 && idx === 1) return ["acc += hitTarget01(acc);"];
			return [];
		},
	});

	writeLayeredCallComponent(srcDir, {
		dir: "comp_b",
		prefix: "cb",
		layers: 5,
		filesPerLayer: 1,
		fnsPerFile: 20,
		fanoutOffsets: [0, 1, 5],
	});

	for (let f = 0; f < 6; f++) {
		const lines = [];
		for (let i = 0; i < 40; i++) {
			const idx = f * 40 + i;
			lines.push(`export function deadLeaf${pad3(idx)}(v: number): number {`);
			lines.push(`\treturn v + ${idx + 1};`);
			lines.push("}");
			lines.push("");
		}
		writeRel(srcDir, `dead/dead_${pad(f)}.ts`, lines.join("\n"));
	}
}

function writeDenseComponent(srcDir, dir, prefix, filesCount, fnsPerFile, offsets) {
	const total = filesCount * fnsPerFile;
	const fnName = (idx) => `${prefix}_f${pad3(idx)}`;
	const fileRel = (fileIdx) => `${dir}/${prefix}_${pad(fileIdx)}.ts`;

	for (let f = 0; f < filesCount; f++) {
		const rel = fileRel(f);
		const lines = [];
		const importedByFile = new Map();

		for (let local = 0; local < fnsPerFile; local++) {
			const idx = f * fnsPerFile + local;
			for (const off of offsets) {
				const targetIdx = (idx + off) % total;
				const targetFile = Math.floor(targetIdx / fnsPerFile);
				if (targetFile === f) continue;
				if (!importedByFile.has(targetFile)) importedByFile.set(targetFile, new Set());
				importedByFile.get(targetFile).add(fnName(targetIdx));
			}
		}

		for (const targetFile of [...importedByFile.keys()].sort((a, b) => a - b)) {
			const spec = importSpecifier(rel, fileRel(targetFile));
			const names = [...importedByFile.get(targetFile)].sort();
			lines.push(`import { ${names.join(", ")} } from "${spec}";`);
		}
		if (lines.length > 0) lines.push("");

		for (let local = 0; local < fnsPerFile; local++) {
			const idx = f * fnsPerFile + local;
			lines.push(`export function ${fnName(idx)}(depth: number): number {`);
			lines.push(`\tif (depth <= 0) return ${idx};`);
			lines.push("\tlet acc = depth;");
			for (const off of offsets) {
				const targetIdx = (idx + off) % total;
				lines.push(`\tacc += ${fnName(targetIdx)}(depth - 1);`);
			}
			lines.push("\treturn acc;");
			lines.push("}");
			lines.push("");
		}
		writeRel(srcDir, rel, lines.join("\n"));
	}
}

function generateVrOverlappingDenseSources(srcDir) {
	rmSync(srcDir, { recursive: true, force: true });
	mkdirSync(srcDir, { recursive: true });

	const offsets = [1, 2, 3, 5, 7, 11, 13, 17, 19, 23, 29, 31, 37, 41, 43, 47, 53, 59, 61, 67];
	writeDenseComponent(srcDir, "dense_a", "da", 8, 20, offsets);
	writeDenseComponent(srcDir, "dense_b", "db", 8, 20, offsets);

	for (let f = 0; f < 2; f++) {
		const rel = `entry/entry_${pad(f)}.ts`;
		const lines = [];
		const importedByFile = new Map();
		for (let local = 0; local < 20; local++) {
			const idx = f * 20 + local;
			const t0 = (idx * 3) % 160;
			const t1 = (idx * 7 + 1) % 160;
			for (const t of [t0, t1]) {
				const tf = Math.floor(t / 20);
				if (!importedByFile.has(tf)) importedByFile.set(tf, new Set());
				importedByFile.get(tf).add(`da_f${pad3(t)}`);
			}
		}
		for (const tf of [...importedByFile.keys()].sort((a, b) => a - b)) {
			const spec = importSpecifier(rel, `dense_a/da_${pad(tf)}.ts`);
			const names = [...importedByFile.get(tf)].sort();
			lines.push(`import { ${names.join(", ")} } from "${spec}";`);
		}
		lines.push("");
		for (let local = 0; local < 20; local++) {
			const idx = f * 20 + local;
			const t0 = (idx * 3) % 160;
			const t1 = (idx * 7 + 1) % 160;
			lines.push(`export function denseEntry${pad(idx)}(depth: number): number {`);
			lines.push(`\treturn da_f${pad3(t0)}(depth) + da_f${pad3(t1)}(depth);`);
			lines.push("}");
			lines.push("");
		}
		writeRel(srcDir, rel, lines.join("\n"));
	}
}

function generateVrChainMixedSources(srcDir) {
	rmSync(srcDir, { recursive: true, force: true });
	mkdirSync(srcDir, { recursive: true });

	writeRel(
		srcDir,
		"globals.d.ts",
		"declare var process: { env: Record<string, string | undefined> };\n",
	);

	const chainFiles = 12;
	const fnsPerFile = 20;
	const totalChain = chainFiles * fnsPerFile;

	for (let f = 0; f < chainFiles; f++) {
		const rel = `chain/chain_${pad(f)}.ts`;
		const lines = [];
		const lastInFile = (f + 1) * fnsPerFile - 1;
		if (lastInFile + 1 < totalChain) {
			lines.push(`import { chain${pad3(lastInFile + 1)} } from "./chain_${pad(f + 1)}";`);
			lines.push("");
		}
		for (let local = 0; local < fnsPerFile; local++) {
			const idx = f * fnsPerFile + local;
			lines.push(`export function chain${pad3(idx)}(depth: number): number {`);
			lines.push(`\tif (depth <= 0) return ${idx};`);
			lines.push("\tlet acc = depth;");
			if (idx === 19) {
				lines.push("\tacc += chain000(depth - 1);");
			}
			if (idx === 25) {
				lines.push("\tif (process.env.VR_CHAIN_USE_0) acc += 1;");
			}
			if (idx === 30) {
				lines.push("\tif (process.env.VR_CHAIN_USE_1) acc += 1;");
			}
			if (idx + 1 < totalChain) {
				lines.push(`\tacc += chain${pad3(idx + 1)}(depth - 1);`);
			}
			lines.push("\treturn acc;");
			lines.push("}");
			lines.push("");
		}
		writeRel(srcDir, rel, lines.join("\n"));
	}

	writeRel(
		srcDir,
		"chain/boot.ts",
		['import { chain000 } from "./chain_00";', "", "export const bootSeed = chain000(1);", ""].join(
			"\n",
		),
	);

	// Populate ts.site_owner with ~12,000 rows while keeping ts.calls_reach small
	// so vr-chain-multihop-binder exercises a large owner relation vs 2 use sites.
	for (let f = 0; f < 12; f++) {
		const lines = ["function bump(v: number): number {", "\treturn v + 1;", "}", ""];
		for (let k = 0; k < 10; k++) {
			lines.push(`export function siteBulk${pad(f)}_${pad(k)}(v: number): number {`);
			lines.push("\tlet acc = v;");
			for (let s = 0; s < 100; s++) {
				lines.push("\tacc = bump(acc);");
			}
			lines.push("\treturn acc;");
			lines.push("}");
			lines.push("");
		}
		writeRel(srcDir, `sites/bulk_${pad(f)}.ts`, lines.join("\n"));
	}
}

function makeVrBroadRules(count) {
	const rules = [];
	for (let i = 1; i <= count; i++) {
		const part = pad((i - 1) % 4);
		rules.push({
			name: `vr-broad-${pad(i)}`,
			program: `
		Decl broad_source(A).
		broad_source(A) :- ts.fn(A, File, _), lintai.glob(File, "src/graph/**").

		Decl reached_from(A).
		reached_from(A) :-
			broad_source(A),
			ts.calls_reach(A, B),
			B != A.

		Decl violation(A).
		violation(A) :-
			reached_from(A),
			ts.fn(A, "src/graph/g_l00_p${part}.ts", _).
	`,
			message: `Broad consumer ${pad(i)} reached targets from \${row.A}`,
		});
	}
	return rules;
}

function makeVrUnboundRules(count) {
	const rules = [];
	for (let i = 1; i <= count; i++) {
		const part = pad((i - 1) % 4);
		rules.push({
			name: `vr-unbound-${pad(i)}`,
			program: `
		Decl reached_from(A).
		reached_from(A) :-
			ts.calls_reach(A, B),
			B != A.

		Decl violation(A).
		violation(A) :-
			reached_from(A),
			ts.fn(A, "src/graph/g_l00_p${part}.ts", _).
	`,
			message: `Unbound consumer ${pad(i)} reached targets from \${row.A}`,
		});
	}
	return rules;
}

function generateVrWorkload(outRoot, name, generateSources, rules) {
	guardNotTemplateRoot(outRoot, name);
	generateSources(path.join(outRoot, "src"));
	writeRuleWorkspace(outRoot, rules);
}

const VR_WORKLOAD_SPECS = [
	{
		name: "vr-selective-root",
		description: "Isolated selective root query (entrypoint(A), ts.calls_reach(A, B))",
		generate: (outRoot) =>
			generateVrWorkload(outRoot, "vr-selective-root", generateVrCallGraphSources, [
				{
					name: "vr-selective-root",
					program: `
		Decl entrypoint(A).
		entrypoint(A) :- ts.fn(A, File, _), lintai.glob(File, "src/entry/**").

		Decl violation(A, B).
		violation(A, B) :-
			entrypoint(A),
			ts.calls_reach(A, B).
	`,
					message: "Entrypoint ${row.A} reaches ${row.B}",
				},
			]),
	},
	{
		name: "vr-selective-root-reversed",
		description: "Selective root query in reversed order (ts.calls_reach(A, B), entrypoint(A))",
		generate: (outRoot) =>
			generateVrWorkload(outRoot, "vr-selective-root-reversed", generateVrCallGraphSources, [
				{
					name: "vr-selective-root-reversed",
					program: `
		Decl entrypoint(A).
		entrypoint(A) :- ts.fn(A, File, _), lintai.glob(File, "src/entry/**").

		Decl violation(A, B).
		violation(A, B) :-
			ts.calls_reach(A, B),
			entrypoint(A).
	`,
					message: "Entrypoint ${row.A} reaches ${row.B}",
				},
			]),
	},
	{
		name: "vr-target-query",
		description: "Selective target query (ts.calls_reach(A, B), sink(B))",
		generate: (outRoot) =>
			generateVrWorkload(outRoot, "vr-target-query", generateVrCallGraphSources, [
				{
					name: "vr-target-query",
					program: `
		Decl sink(B).
		sink(B) :- ts.fn(B, File, _), lintai.glob(File, "src/sink/**").

		Decl violation(A, B).
		violation(A, B) :-
			ts.calls_reach(A, B),
			sink(B).
	`,
					message: "Caller ${row.A} reaches sink ${row.B}",
				},
			]),
	},
	{
		name: "vr-repeated-misses",
		description: "Repeated membership and forward misses across disconnected/leaf functions",
		generate: (outRoot) =>
			generateVrWorkload(outRoot, "vr-repeated-misses", generateVrRepeatedMissesSources, [
				{
					name: "vr-repeated-misses-membership",
					program: `
		Decl probe_source(A).
		probe_source(A) :- ts.fn(A, File, _), lintai.glob(File, "src/comp_a/**").

		Decl probe_target(B).
		probe_target(B) :- ts.fn(B, File, _), lintai.glob(File, "src/comp_b/**").
		probe_target(B) :- ts.fn(B, "src/hit/hit_target.ts", _).

		Decl probe_pair(A, B).
		probe_pair(A, B) :- probe_source(A), probe_target(B).

		Decl violation(A, B).
		violation(A, B) :-
			probe_pair(A, B),
			ts.calls_reach(A, B).
	`,
					message: "Probe ${row.A} reaches target ${row.B}",
				},
				{
					name: "vr-repeated-misses-forward",
					program: `
		Decl dead_root(A).
		dead_root(A) :- ts.fn(A, File, _), lintai.glob(File, "src/dead/**").
		dead_root(A) :- ts.fn(A, "src/hit/hit_root.ts", _).

		Decl violation(A, B).
		violation(A, B) :-
			dead_root(A),
			ts.calls_reach(A, B).
	`,
					message: "Root ${row.A} reaches ${row.B}",
				},
			]),
	},
	{
		name: "vr-overlapping-dense",
		description: "Overlapping forward searches from multiple roots over dense call SCCs",
		generate: (outRoot) =>
			generateVrWorkload(outRoot, "vr-overlapping-dense", generateVrOverlappingDenseSources, [
				{
					name: "vr-overlapping-dense",
					program: `
		Decl dense_root(A).
		dense_root(A) :- ts.fn(A, File, _), lintai.glob(File, "src/entry/**").

		Decl dense_target(B).
		dense_target(B) :- ts.fn(B, "src/dense_a/da_00.ts", _).

		Decl reached_from(A, B).
		reached_from(A, B) :-
			dense_root(A),
			ts.calls_reach(A, B).

		Decl violation(A, B).
		violation(A, B) :-
			reached_from(A, B),
			dense_target(B).
	`,
					message: "Dense root ${row.A} reaches ${row.B}",
				},
			]),
	},
	{
		name: "vr-full-enum",
		description: "Full enumeration control over ts.calls_reach without an endpoint binder",
		generate: (outRoot) =>
			generateVrWorkload(outRoot, "vr-full-enum", generateVrCallGraphSources, [
				{
					name: "vr-full-enum",
					program: `
		Decl reach_count(A, N).
		reach_count(A, N) :-
			ts.calls_reach(A, _)
			|> do fn:group_by(A), let N = fn:count().

		Decl violation(A, N).
		violation(A, N) :-
			reach_count(A, N),
			ts.fn(A, "src/entry/entry_00.ts", _),
			N > 0.
	`,
					message: "Full enumeration counted ${row.N} reachable callees from ${row.A}",
				},
			]),
	},
	...[1, 4, 16].map((count) => ({
		name: `vr-broad-${count}`,
		description: `${count} broad virtual consumer(s) of ts.calls_reach selecting nearly all sources`,
		generate: (outRoot) =>
			generateVrWorkload(
				outRoot,
				`vr-broad-${count}`,
				generateVrCallGraphSources,
				makeVrBroadRules(count),
			),
	})),
	...[1, 4, 16].map((count) => ({
		name: `vr-unbound-${count}`,
		description: `${count} unbound consumer(s) of ts.calls_reach sharing one materialized build`,
		generate: (outRoot) =>
			generateVrWorkload(
				outRoot,
				`vr-unbound-${count}`,
				generateVrCallGraphSources,
				makeVrUnboundRules(count),
			),
	})),
	{
		name: "vr-chain-mixed",
		description:
			"Chain workload with reverse membership, constant lookups, two graph atoms, and multi-hop binder",
		generate: (outRoot) =>
			generateVrWorkload(outRoot, "vr-chain-mixed", generateVrChainMixedSources, [
				{
					name: "vr-chain-reverse-membership",
					program: `
		Decl chain_entry(A).
		chain_entry(A) :- ts.fn(A, "src/chain/chain_00.ts", "chain000").

		Decl violation(A, B).
		violation(A, B) :-
			chain_entry(A),
			ts.calls_reach(A, B),
			ts.calls_reach(B, A).
	`,
					message: "Chain entry ${row.A} shares a cycle with ${row.B}",
				},
				{
					name: "vr-chain-constant",
					program: `
		Decl from_boot(B).
		from_boot(B) :- ts.calls_reach("ts:module:src/chain/boot.ts", B).

		Decl from_missing(B).
		from_missing(B) :- ts.calls_reach("ts:module:src/chain/nonexistent.ts", B).

		Decl violation(B).
		violation(B) :- from_boot(B), ts.fn(B, "src/chain/chain_11.ts", _).
		violation(B) :- from_missing(B).
	`,
					message: "Boot module reaches chain tail ${row.B}",
				},
				{
					name: "vr-chain-two-atoms",
					program: `
		Decl chain_entry(A).
		chain_entry(A) :- ts.fn(A, "src/chain/chain_00.ts", "chain000").

		Decl two_hop(A, B).
		two_hop(A, B) :-
			chain_entry(A),
			ts.calls_reach(A, Mid),
			ts.calls_reach(Mid, B).

		Decl violation(A, B).
		violation(A, B) :-
			two_hop(A, B),
			ts.fn(B, "src/chain/chain_11.ts", _).
	`,
					message: "Two-hop chain reach from ${row.A} to ${row.B}",
				},
				{
					name: "vr-chain-multihop-binder",
					program: `
		Decl violation(A, B, S).
		violation(A, B, S) :-
			ts.calls_reach(A, B),
			ts.site_owner(S, B),
			ts.ambient_key(S, _).
	`,
					message: "Caller ${row.A} reaches ambient site ${row.S} in ${row.B}",
				},
			]),
	},
];

const WORKLOAD_DESCRIPTIONS = new Map([
	["default", "Full layered architecture benchmark suite (control)"],
	["small", "Small layered architecture benchmark suite for quick checks"],
	["many-small-catalog-helper", "12-rule catalog helper benchmark suite"],
	...VR_WORKLOAD_SPECS.map((spec) => [spec.name, spec.description]),
]);

const WORKLOAD_GENERATORS = new Map([
	["default", (outRoot) => generateLayeredWorkload(outRoot, LAYERED_CONFIGS.default)],
	["small", (outRoot) => generateLayeredWorkload(outRoot, LAYERED_CONFIGS.small)],
	["many-small-catalog-helper", generateManySmallCatalogHelperWorkload],
	...VR_WORKLOAD_SPECS.map((spec) => [spec.name, spec.generate]),
]);

export const WORKLOADS = Object.freeze([...WORKLOAD_GENERATORS.keys()]);
export const DEFAULT_WORKLOAD = WORKLOADS[0];

function formatUsage() {
	const lines = [
		"Usage:",
		"  node testdata/perf/generate.mjs <output-dir> [--workload <name>]",
		"",
		"Options:",
		`  --workload <name>   Workload to generate (default: ${DEFAULT_WORKLOAD})`,
		"  -h, --help          Show this help message",
		"",
		"Workloads:",
	];
	for (const name of WORKLOADS) {
		const desc = WORKLOAD_DESCRIPTIONS.get(name) ?? "";
		lines.push(`  ${name.padEnd(28)}${desc}`);
	}
	return lines.join("\n");
}

export function normalizeWorkload(name = DEFAULT_WORKLOAD) {
	const canonical = String(name);
	if (!WORKLOAD_GENERATORS.has(canonical)) {
		throw new Error(`Unknown workload "${name}". Expected one of: ${WORKLOADS.join(", ")}`);
	}
	return canonical;
}

export function generateWorkload(outDir, workloadName = DEFAULT_WORKLOAD) {
	const canonical = normalizeWorkload(workloadName);
	if (typeof outDir !== "string" || outDir.trim() === "") {
		throw new Error("A non-empty output directory is required");
	}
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
			help: { type: "boolean", short: "h", default: false },
			workload: { type: "string", default: DEFAULT_WORKLOAD },
		},
	});
	if (values.help) {
		return { help: true, outArg: "", workload: DEFAULT_WORKLOAD };
	}
	if (positionals.length !== 1) {
		throw new Error(
			`Usage: node testdata/perf/generate.mjs <output-dir> [--workload ${WORKLOADS.join("|")}]`,
		);
	}
	return {
		help: false,
		outArg: positionals[0],
		workload: values.workload,
	};
}

const isMain =
	Boolean(process.argv[1]) && sameFile(process.argv[1], fileURLToPath(import.meta.url));

if (isMain) {
	try {
		const { help, outArg, workload } = parseCliArgs(process.argv.slice(2));
		if (help) {
			console.log(formatUsage());
			process.exit(0);
		}
		const result = generateWorkload(outArg, workload);
		console.log(`Generated ${result.workload} perf workload in`, result.outRoot);
	} catch (err) {
		console.error(err instanceof Error ? err.message : String(err));
		process.exit(1);
	}
}

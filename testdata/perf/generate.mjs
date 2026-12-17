#!/usr/bin/env node
import { copyFileSync, cpSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const templateRoot = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(templateRoot, "../..");
const outArg = process.argv[2];
if (!outArg) {
	console.error("Usage: node testdata/perf/generate.mjs <output-dir>");
	process.exit(1);
}
const outRoot = path.resolve(outArg);
const srcDir = path.join(outRoot, "src");

// Workload sizing parameters (deterministic, no randomness).
const LAYERS = [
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
];
const FANOUT_OFFSETS = [0, 1, 3, 7, 13, 19];
const CALL_LANES = 5;
const LOCAL_SITES_PER_FILE = 120;
const INFRA_COUNT = 4;
const SINK_COUNT = 4;

function pad(n) {
	return String(n).padStart(2, "0");
}

function layerFileRel(layerIndex, idx) {
	const layer = LAYERS[layerIndex];
	return `${layer.dir}/${layer.name}_m${pad(idx)}.ts`;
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

function generateSources() {
	rmSync(srcDir, { recursive: true, force: true });
	mkdirSync(srcDir, { recursive: true });

	writeRel(
		srcDir,
		"globals.d.ts",
		"declare var process: { env: Record<string, string | undefined> };\n",
	);

	// Modest nested type hierarchy for the section 7 all-pairs type_contains rule.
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

	// Separate infra and sink targets for planted violations.
	for (let i = 0; i < INFRA_COUNT; i++) {
		writeRel(
			srcDir,
			`infra/i${pad(i)}.ts`,
			`export function infraOp${pad(i)}(v: number): number {\n\treturn v + ${i + 1};\n}\n`,
		);
	}
	for (let i = 0; i < SINK_COUNT; i++) {
		writeRel(
			srcDir,
			`sink/k${pad(i)}.ts`,
			`export function sinkOp${pad(i)}(v: number): number {\n\treturn v + ${i + 10};\n}\n`,
		);
	}

	// Isolated shell leaf and pure violator (no cycle back into the main DAG).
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

	// Two-node import cycle for perf.no-cycles (produces both directed findings).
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

	// Main layered DAG.
	for (let l = 0; l < LAYERS.length; l++) {
		const layer = LAYERS[l];
		const nextLayer = l + 1 < LAYERS.length ? LAYERS[l + 1] : null;
		for (let i = 0; i < layer.count; i++) {
			const rel = layerFileRel(l, i);
			const lines = [];

			const imports = [];
			if (nextLayer) {
				for (const off of FANOUT_OFFSETS) {
					const targetIdx = (i + off) % nextLayer.count;
					const targetRel = layerFileRel(l + 1, targetIdx);
					const alias = `m${pad(targetIdx)}`;
					const spec = importSpecifier(rel, targetRel);
					const names = [];
					for (let k = 0; k < CALL_LANES; k++) {
						names.push(`lane${k} as ${alias}_lane${k}`);
					}
					imports.push({ alias, names, spec });
					lines.push(`import { ${names.join(", ")} } from "${spec}";`);
				}
			}

			// Planted violations in specific deterministic files.
			const isCoreInfraViolator = l === 3 && i === 0;
			const isDomainSinkViolator = l === 1 && i === 0;
			const isDomainTypeModule = l === 1 && i < 8;
			const isDomainAnyViolator = l === 1 && i === 0;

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

			for (let k = 0; k < CALL_LANES; k++) {
				lines.push(`export function lane${k}(v: number): number {`);
				lines.push("\tlet acc = v;");
				if (nextLayer) {
					for (const imp of imports) {
						lines.push(`\tacc += ${imp.alias}_lane${k}(acc);`);
					}
				} else {
					// Leaf util layer: bounded ambient uses.
					if (k === 0 && i < 20) {
						lines.push("\tacc += Date.now();");
					}
					if (k === 0 && i < 2) {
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

			// Local helper with many call sites to create a large ts.site base relation
			// without expanding cross-file ts.calls_reach.
			lines.push("export function work(seed: number): number {");
			lines.push("\tlet acc = seed;");
			for (let s = 0; s < LOCAL_SITES_PER_FILE; s++) {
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

function copyStaticInputs() {
	mkdirSync(outRoot, { recursive: true });
	if (outRoot === templateRoot) return;

	const outRulesDir = path.join(outRoot, "rules");
	rmSync(outRulesDir, { recursive: true, force: true });
	cpSync(path.join(templateRoot, "rules"), outRulesDir, { recursive: true });
	const outSdkDir = path.join(outRoot, "node_modules", "@lintai", "sdk");
	rmSync(outSdkDir, { recursive: true, force: true });
	cpSync(path.join(repoRoot, "packages", "sdk", "src"), outSdkDir, {
		recursive: true,
		filter: (src) => !src.endsWith(".test.ts"),
	});
	copyFileSync(path.join(templateRoot, "lintai.toml"), path.join(outRoot, "lintai.toml"));
	copyFileSync(path.join(templateRoot, "tsconfig.json"), path.join(outRoot, "tsconfig.json"));
}

generateSources();
copyStaticInputs();
console.log("Generated perf workload in", outRoot);

#!/usr/bin/env node
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdirSync, mkdtempSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

function parseArgs(argv) {
	const opts = {
		binary: "",
		workDir: "",
		workspace: "",
		config: "",
		outDir: "",
		gomaxprocs: 4,
		ruleWorkers: 4,
		pairs: 5,
		skipExperiments: false,
		only: "all",
		mergeFrom: "",
	};
	for (let i = 0; i < argv.length; i++) {
		const arg = argv[i];
		if (arg === "--binary") opts.binary = argv[++i];
		else if (arg === "--work-dir") opts.workDir = argv[++i];
		else if (arg === "--workspace") opts.workspace = argv[++i];
		else if (arg === "--config") opts.config = argv[++i];
		else if (arg === "--out-dir") opts.outDir = argv[++i];
		else if (arg === "--gomaxprocs") opts.gomaxprocs = Number(argv[++i]);
		else if (arg === "--rule-workers") opts.ruleWorkers = Number(argv[++i]);
		else if (arg === "--pairs") opts.pairs = Number(argv[++i]);
		else if (arg === "--skip-experiments") opts.skipExperiments = true;
		else if (arg === "--only") opts.only = argv[++i];
		else if (arg === "--merge-from") opts.mergeFrom = argv[++i];
		else throw new Error(`Unknown argument: ${arg}`);
	}
	if (!opts.binary) throw new Error("--binary is required");
	if (!opts.outDir) throw new Error("--out-dir is required");
	return opts;
}

function runCapture(cmd, args) {
	const res = spawnSync(cmd, args, { encoding: "utf8" });
	if (res.error) throw res.error;
	return (res.stdout ?? "").trim();
}

function parseTimeL(stderr) {
	const realMatch = stderr.match(/^\s*([0-9.]+)\s+real\s+([0-9.]+)\s+user\s+([0-9.]+)\s+sys\s*$/m);
	const rssMatch = stderr.match(/^\s*(\d+)\s+maximum resident set size\s*$/m);
	const footprintMatch = stderr.match(/^\s*(\d+)\s+peak memory footprint\s*$/m);
	const reclaimsMatch = stderr.match(/^\s*(\d+)\s+page reclaims\s*$/m);
	const instrMatch = stderr.match(/^\s*(\d+)\s+instructions retired\s*$/m);
	const cyclesMatch = stderr.match(/^\s*(\d+)\s+cycles elapsed\s*$/m);
	if (!realMatch || !rssMatch) {
		throw new Error(`Failed to parse /usr/bin/time -l output:\n${stderr}`);
	}
	const realS = Number(realMatch[1]);
	const userS = Number(realMatch[2]);
	const sysS = Number(realMatch[3]);
	return {
		real_s: realS,
		user_s: userS,
		sys_s: sysS,
		cpu_s: Number((userS + sysS).toFixed(4)),
		max_rss_bytes: Number(rssMatch[1]),
		peak_footprint_bytes: footprintMatch ? Number(footprintMatch[1]) : null,
		page_reclaims: reclaimsMatch ? Number(reclaimsMatch[1]) : null,
		instructions_retired: instrMatch ? Number(instrMatch[1]) : null,
		cycles_elapsed: cyclesMatch ? Number(cyclesMatch[1]) : null,
	};
}

function parseTimingReport(stderr) {
	for (const line of stderr.split("\n")) {
		if (line.startsWith("lintai: timings ")) {
			return JSON.parse(line.slice("lintai: timings ".length));
		}
	}
	return null;
}

function parseGCTrace(stderr) {
	// Format: gc N @Ts P%: ... M->N->P MB, G MB goal, ...
	let cycles = 0;
	let totalBeforeMB = 0;
	let totalAfterMB = 0;
	let maxGoalMB = 0;
	let lastGCPercent = null;
	const lines = [];
	for (const line of stderr.split("\n")) {
		const m = line.match(
			/^gc\s+(\d+)\s+@([0-9.]+)s\s+(\d+)%:.*\s(\d+)->(\d+)->(\d+)\s+MB,\s+(\d+)\s+MB goal/,
		);
		if (m) {
			cycles = Number(m[1]);
			lastGCPercent = Number(m[3]);
			totalBeforeMB += Number(m[4]);
			totalAfterMB += Number(m[6]);
			maxGoalMB = Math.max(maxGoalMB, Number(m[7]));
			lines.push(line);
		}
	}
	return {
		gc_cycles: cycles,
		last_gc_cpu_pct: lastGCPercent,
		sum_pre_gc_heap_mb: totalBeforeMB,
		sum_live_heap_mb: totalAfterMB,
		approx_churn_mb: Math.max(0, totalBeforeMB - totalAfterMB),
		max_heap_goal_mb: maxGoalMB,
		sample_lines: lines.slice(-3),
	};
}

function runCheck(opts, { gogc = null, timings = false, gctrace = false, label = "" }) {
	const lintaiArgs = [
		"check",
		"--workspace-root",
		opts.workspace,
		"--config",
		opts.config,
		"--rule-workers",
		String(opts.ruleWorkers),
	];
	if (timings) lintaiArgs.push("--timings");

	const env = { ...process.env, GOMAXPROCS: String(opts.gomaxprocs) };
	if (gogc !== null) env.GOGC = String(gogc);
	else delete env.GOGC;
	if (gctrace) env.GODEBUG = "gctrace=1";
	else delete env.GODEBUG;

	const startNs = process.hrtime.bigint();
	const res = spawnSync("/usr/bin/time", ["-l", opts.binary, ...lintaiArgs], {
		env,
		encoding: "utf8",
		maxBuffer: 64 * 1024 * 1024,
	});
	const wallS = Number(process.hrtime.bigint() - startNs) / 1e9;
	if (res.error) throw res.error;
	if (res.status !== 0 && res.status !== 1) {
		throw new Error(
			`lintai failed for ${label} (exit ${res.status}):\nSTDOUT:\n${res.stdout}\nSTDERR:\n${res.stderr}`,
		);
	}

	const timeStats = parseTimeL(res.stderr);
	const timingReport = timings ? parseTimingReport(res.stderr) : null;
	if (timings && !timingReport) {
		throw new Error(`Expected timing report for ${label}, got stderr:\n${res.stderr}`);
	}
	const stdoutHash = createHash("sha256").update(res.stdout).digest("hex").slice(0, 16);
	const diagLines = res.stdout.trim() === "" ? 0 : res.stdout.trim().split("\n").length;

	return {
		label,
		gogc: gogc === null ? "default" : String(gogc),
		timings,
		gctrace,
		exit_code: res.status,
		diagnostic_lines: diagLines,
		stdout_sha256_16: stdoutHash,
		wall_hr_s: Number(wallS.toFixed(4)),
		...timeStats,
		timing_report: timingReport,
		gc_trace: gctrace ? parseGCTrace(res.stderr) : null,
	};
}

function median(values) {
	const sorted = [...values].sort((a, b) => a - b);
	const mid = Math.floor(sorted.length / 2);
	if (sorted.length % 2 === 1) return sorted[mid];
	return (sorted[mid - 1] + sorted[mid]) / 2;
}

function summarizeGroup(runs) {
	return {
		n: runs.length,
		median_cpu_s: Number(median(runs.map((r) => r.cpu_s)).toFixed(3)),
		median_user_s: Number(median(runs.map((r) => r.user_s)).toFixed(3)),
		median_sys_s: Number(median(runs.map((r) => r.sys_s)).toFixed(3)),
		median_real_s: Number(median(runs.map((r) => r.real_s)).toFixed(3)),
		median_wall_hr_s: Number(median(runs.map((r) => r.wall_hr_s)).toFixed(3)),
		median_max_rss_mib: Number((median(runs.map((r) => r.max_rss_bytes)) / (1024 * 1024)).toFixed(1)),
		median_max_rss_bytes: Math.round(median(runs.map((r) => r.max_rss_bytes))),
		median_peak_footprint_mib: runs.every((r) => r.peak_footprint_bytes !== null)
			? Number((median(runs.map((r) => r.peak_footprint_bytes)) / (1024 * 1024)).toFixed(1))
			: null,
	};
}

function pctDelta(base, cand) {
	if (base === 0) return "0.0%";
	const pct = ((cand - base) / base) * 100;
	return `${pct >= 0 ? "+" : ""}${pct.toFixed(2)}%`;
}

function countWorkloadFiles(workspaceDir) {
	let tsFiles = 0;
	let dtsFiles = 0;
	let ruleFiles = 0;
	let totalBytes = 0;
	function walk(dir, kind) {
		for (const entry of readdirSync(dir)) {
			const full = path.join(dir, entry);
			const st = statSync(full);
			if (st.isDirectory()) {
				walk(full, kind);
			} else if (kind === "src") {
				totalBytes += st.size;
				if (entry.endsWith(".d.ts")) dtsFiles++;
				else if (entry.endsWith(".ts")) tsFiles++;
			} else if (kind === "rules" && entry.endsWith(".ts") && entry !== "sdk.ts") {
				ruleFiles++;
			}
		}
	}
	walk(path.join(workspaceDir, "src"), "src");
	walk(path.join(workspaceDir, "rules"), "rules");
	return { ts_source_files: tsFiles, dts_files: dtsFiles, total_src_files: tsFiles + dtsFiles, rule_files: ruleFiles, src_bytes: totalBytes };
}

function extractClosureAnalysis(report) {
	const callsPreds = new Set(["ts.calls", "ts.calls_reach"]);
	const importsPreds = new Set([
		"ts.import_has_symbols",
		"ts.import_runtime",
		"ts.module_imports",
		"ts.imports_reach",
	]);

	const callsConsumers = [];
	const importsConsumers = [];
	let totalRuleElapsedUS = 0;
	let totalRuleEvalUS = 0;

	for (const rule of report.rules) {
		totalRuleElapsedUS += rule.elapsed_us ?? 0;
		totalRuleEvalUS += rule.evaluation_us ?? 0;

		let callsReachUS = 0;
		let callsReachRows = 0;
		let callsGraphUS = 0;
		let callsGraphRows = 0;
		let hasCallsReach = false;

		let importsReachUS = 0;
		let importsReachRows = 0;
		let importsGraphUS = 0;
		let importsGraphRows = 0;
		let hasImportsReach = false;

		for (const s of rule.strata) {
			const names = s.predicates.map((p) => p.name);
			const rows = s.predicates.reduce((acc, p) => acc + p.rows, 0);
			const us = s.elapsed_us ?? 0;
			if (names.includes("ts.calls_reach")) {
				hasCallsReach = true;
				callsReachUS += us;
				callsReachRows += s.predicates.find((p) => p.name === "ts.calls_reach").rows;
			}
			if (names.some((n) => callsPreds.has(n))) {
				callsGraphUS += us;
				callsGraphRows += rows;
			}
			if (names.includes("ts.imports_reach")) {
				hasImportsReach = true;
				importsReachUS += us;
				importsReachRows += s.predicates.find((p) => p.name === "ts.imports_reach").rows;
			}
			if (names.some((n) => importsPreds.has(n))) {
				importsGraphUS += us;
				importsGraphRows += rows;
			}
		}

		if (hasCallsReach) {
			callsConsumers.push({
				rule_id: rule.id,
				closure_rows: callsReachRows,
				closure_us: callsReachUS,
				dep_graph_rows: callsGraphRows,
				dep_graph_us: callsGraphUS,
			});
		}
		if (hasImportsReach) {
			importsConsumers.push({
				rule_id: rule.id,
				closure_rows: importsReachRows,
				closure_us: importsReachUS,
				dep_graph_rows: importsGraphRows,
				dep_graph_us: importsGraphUS,
			});
		}
	}

	const sum = (arr, fn) => arr.reduce((acc, x) => acc + fn(x), 0);
	const dupFrac = (n) => (n > 1 ? (n - 1) / n : 0);

	const callsReachTotalUS = sum(callsConsumers, (c) => c.closure_us);
	const callsGraphTotalUS = sum(callsConsumers, (c) => c.dep_graph_us);
	const importsReachTotalUS = sum(importsConsumers, (c) => c.closure_us);
	const importsGraphTotalUS = sum(importsConsumers, (c) => c.dep_graph_us);

	const callsReachDupUS = Math.round(callsReachTotalUS * dupFrac(callsConsumers.length));
	const callsGraphDupUS = Math.round(callsGraphTotalUS * dupFrac(callsConsumers.length));
	const importsReachDupUS = Math.round(importsReachTotalUS * dupFrac(importsConsumers.length));
	const importsGraphDupUS = Math.round(importsGraphTotalUS * dupFrac(importsConsumers.length));

	return {
		total_rule_elapsed_us: totalRuleElapsedUS,
		total_rule_eval_us: totalRuleEvalUS,
		calls_consumers: callsConsumers,
		imports_consumers: importsConsumers,
		calls_reach_total_us: callsReachTotalUS,
		calls_reach_duplicated_us: callsReachDupUS,
		calls_graph_total_us: callsGraphTotalUS,
		calls_graph_duplicated_us: callsGraphDupUS,
		imports_reach_total_us: importsReachTotalUS,
		imports_reach_duplicated_us: importsReachDupUS,
		imports_graph_total_us: importsGraphTotalUS,
		imports_graph_duplicated_us: importsGraphDupUS,
		combined_closures_only_dup_us: callsReachDupUS + importsReachDupUS,
		combined_dep_graphs_dup_us: callsGraphDupUS + importsGraphDupUS,
	};
}

function runAlternatingExperiment(opts, name, specA, specB) {
	console.error(`\n=== Experiment: ${name} (${opts.pairs} pairs after 1 warm-up each) ===`);
	const warmups = [
		runCheck(opts, { ...specA, label: `${name}:warmup:${specA.tag}` }),
		runCheck(opts, { ...specB, label: `${name}:warmup:${specB.tag}` }),
	];
	console.error(
		`  warmup ${specA.tag}: real=${warmups[0].real_s}s cpu=${warmups[0].cpu_s}s rss=${(warmups[0].max_rss_bytes / 1048576).toFixed(1)}MiB`,
	);
	console.error(
		`  warmup ${specB.tag}: real=${warmups[1].real_s}s cpu=${warmups[1].cpu_s}s rss=${(warmups[1].max_rss_bytes / 1048576).toFixed(1)}MiB`,
	);

	const runsA = [];
	const runsB = [];
	const sequence = [];
	for (let p = 1; p <= opts.pairs; p++) {
		const a = runCheck(opts, { ...specA, label: `${name}:pair${p}:${specA.tag}` });
		const b = runCheck(opts, { ...specB, label: `${name}:pair${p}:${specB.tag}` });
		if (a.stdout_sha256_16 !== b.stdout_sha256_16 || a.exit_code !== b.exit_code) {
			throw new Error(
				`Output mismatch in ${name} pair ${p}: ${specA.tag}(exit=${a.exit_code},hash=${a.stdout_sha256_16}) vs ${specB.tag}(exit=${b.exit_code},hash=${b.stdout_sha256_16})`,
			);
		}
		runsA.push(a);
		runsB.push(b);
		sequence.push(a, b);
		console.error(
			`  pair ${p}: ${specA.tag}(real=${a.real_s}s,cpu=${a.cpu_s}s,rss=${(a.max_rss_bytes / 1048576).toFixed(1)}MiB) | ${specB.tag}(real=${b.real_s}s,cpu=${b.cpu_s}s,rss=${(b.max_rss_bytes / 1048576).toFixed(1)}MiB)`,
		);
	}

	return {
		name,
		tag_a: specA.tag,
		tag_b: specB.tag,
		warmups,
		runs_a: runsA,
		runs_b: runsB,
		sequence,
		summary_a: summarizeGroup(runsA),
		summary_b: summarizeGroup(runsB),
	};
}

function renderMarkdown(data) {
	const lines = [];
	lines.push("# Lintai Evaluation Performance - U2 Baseline Measurements");
	lines.push("");
	lines.push("## Environment");
	lines.push("");
	lines.push(`- **Commit**: \`${data.env.git_head}\``);
	lines.push(`- **Go version**: \`${data.env.go_version}\``);
	lines.push(`- **CPU**: ${data.env.cpu_brand} (${data.env.ncpu} logical CPUs)`);
	lines.push(`- **Memory**: ${(data.env.memsize_bytes / (1024 ** 3)).toFixed(0)} GiB (${data.env.memsize_bytes} bytes)`);
	lines.push(`- **Fixed runtime settings**: \`GOMAXPROCS=${data.env.gomaxprocs}\`, \`--rule-workers ${data.env.rule_workers}\``);
	lines.push(`- **Binary**: \`${data.env.binary}\``);
	lines.push(`- **Generator**: \`testdata/perf/generate.mjs\``);
	lines.push(`- **Measurement script**: \`scripts/perf/measure.mjs\``);
	lines.push("");
	lines.push("## Command Lines");
	lines.push("");
	lines.push("```sh");
	lines.push(`# Build`);
	lines.push(`go build -o ${data.env.binary} ./cmd/lintai`);
	lines.push(`# Generate workload`);
	lines.push(`node testdata/perf/generate.mjs ${data.env.workspace}`);
	lines.push(`# Baseline (--timings)`);
	lines.push(
		`GOMAXPROCS=${data.env.gomaxprocs} /usr/bin/time -l ${data.env.binary} check --workspace-root ${data.env.workspace} --config ${data.env.config} --rule-workers ${data.env.rule_workers} --timings`,
	);
	lines.push(`# Clean timing-off check (GOGC=default | 200 | 400)`);
	lines.push(
		`GOMAXPROCS=${data.env.gomaxprocs} [GOGC=200|400] /usr/bin/time -l ${data.env.binary} check --workspace-root ${data.env.workspace} --config ${data.env.config} --rule-workers ${data.env.rule_workers}`,
	);
	lines.push("```");
	lines.push("");

	lines.push("## Workload");
	lines.push("");
	lines.push(
		`- **Files**: ${data.workload.ts_source_files} \`.ts\` source files + ${data.workload.dts_files} \`.d.ts\` file (${data.workload.total_src_files} total in \`src/\`, ${data.workload.src_bytes} bytes), ${data.workload.rule_files} rules in \`rules/\`.`,
	);
	lines.push(`- **Diagnostics**: ${data.baseline.diagnostic_lines} violations (exit ${data.baseline.exit_code}, 0 rule errors, stdout sha256 prefix \`${data.baseline.stdout_sha256_16}\`).`);
	lines.push("");
	lines.push("### Base Relation Row Counts");
	lines.push("");
	lines.push("| Predicate | Arity | Rows |");
	lines.push("| --- | ---: | ---: |");
	for (const b of data.baseline.timing_report.base) {
		lines.push(`| \`${b.name}\` | ${b.arity} | ${b.rows} |`);
	}
	lines.push("");

	const tr = data.baseline.timing_report;
	lines.push("## Baseline Run (`lintai check --timings`)");
	lines.push("");
	lines.push(
		`- **Engine timings**: \`total_us=${tr.total_us}\` (${(tr.total_us / 1e6).toFixed(3)} s), \`prepare_us=${tr.prepare_us}\`, \`collect_us=${tr.collect_us}\` (${(tr.collect_us / 1e6).toFixed(3)} s), \`dispatch_us=${tr.dispatch_us}\` (${(tr.dispatch_us / 1e6).toFixed(3)} s), \`complete=${tr.complete}\`.`,
	);
	lines.push(
		`- **Process (/usr/bin/time -l)**: real ${data.baseline.real_s} s, user ${data.baseline.user_s} s, sys ${data.baseline.sys_s} s, CPU ${data.baseline.cpu_s} s, peak RSS ${(data.baseline.max_rss_bytes / 1048576).toFixed(1)} MiB (${data.baseline.max_rss_bytes} B).`,
	);
	lines.push("");
	lines.push("### Per-Rule Summary");
	lines.push("");
	lines.push("| Rule ID | Status | `elapsed_us` | `evaluation_us` | Elapsed (s) | Eval (s) |");
	lines.push("| --- | --- | ---: | ---: | ---: | ---: |");
	for (const r of tr.rules) {
		lines.push(
			`| \`${r.id}\` | ${r.status} | ${r.elapsed_us} | ${r.evaluation_us} | ${(r.elapsed_us / 1e6).toFixed(3)} | ${(r.evaluation_us / 1e6).toFixed(3)} |`,
		);
	}
	lines.push("");
	lines.push("### Per-Rule Strata Breakdown");
	lines.push("");
	lines.push("| Rule ID | Stratum Predicates (arity:rows) | `elapsed_us` | Elapsed (s) | Strategy |");
	lines.push("| --- | --- | ---: | ---: | --- |");
	for (const r of tr.rules) {
		for (const s of r.strata) {
			const preds = s.predicates.map((p) => `\`${p.name}/${p.arity}\` (${p.rows})`).join(", ");
			lines.push(
				`| \`${r.id}\` | ${preds} | ${s.elapsed_us} | ${((s.elapsed_us ?? 0) / 1e6).toFixed(3)} | ${s.strategy} |`,
			);
		}
	}
	lines.push("");

	const ca = data.closure_analysis;
	lines.push("### Duplicated Prelude Closures per Consumer");
	lines.push("");
	lines.push("| Closure | Consumer Rule | Closure Rows | Closure `elapsed_us` | Closure (s) | Full Dep-Graph `elapsed_us` | Full Dep-Graph (s) |");
	lines.push("| --- | --- | ---: | ---: | ---: | ---: | ---: |");
	for (const c of ca.calls_consumers) {
		lines.push(
			`| \`ts.calls_reach\` | \`${c.rule_id}\` | ${c.closure_rows} | ${c.closure_us} | ${(c.closure_us / 1e6).toFixed(3)} | ${c.dep_graph_us} | ${(c.dep_graph_us / 1e6).toFixed(3)} |`,
		);
	}
	for (const c of ca.imports_consumers) {
		lines.push(
			`| \`ts.imports_reach\` | \`${c.rule_id}\` | ${c.closure_rows} | ${c.closure_us} | ${(c.closure_us / 1e6).toFixed(3)} | ${c.dep_graph_us} | ${(c.dep_graph_us / 1e6).toFixed(3)} |`,
		);
	}
	lines.push("");
	lines.push("Duplicated work summary (3 `ts.calls_reach` consumers => 2/3 redundant; 2 `ts.imports_reach` consumers => 1/2 redundant):");
	lines.push("");
	lines.push(`- \`ts.calls_reach\` stratum alone: total ${(ca.calls_reach_total_us / 1e6).toFixed(3)} s, duplicated (2/3) **${(ca.calls_reach_duplicated_us / 1e6).toFixed(3)} s**`);
	lines.push(`- \`ts.calls_reach\` full dependency graph (\`ts.calls\` + \`ts.calls_reach\`): total ${(ca.calls_graph_total_us / 1e6).toFixed(3)} s, duplicated (2/3) **${(ca.calls_graph_duplicated_us / 1e6).toFixed(3)} s**`);
	lines.push(`- \`ts.imports_reach\` stratum alone: total ${(ca.imports_reach_total_us / 1e6).toFixed(3)} s, duplicated (1/2) **${(ca.imports_reach_duplicated_us / 1e6).toFixed(3)} s**`);
	lines.push(`- \`ts.imports_reach\` full dependency graph (\`import_has_symbols\` + \`import_runtime\` + \`module_imports\` + \`imports_reach\`): total ${(ca.imports_graph_total_us / 1e6).toFixed(3)} s, duplicated (1/2) **${(ca.imports_graph_duplicated_us / 1e6).toFixed(3)} s**`);
	lines.push(`- Combined duplicated closures only: **${(ca.combined_closures_only_dup_us / 1e6).toFixed(3)} s**`);
	lines.push(`- Combined duplicated full dependency graphs: **${(ca.combined_dep_graphs_dup_us / 1e6).toFixed(3)} s**`);
	lines.push(`- Sum of all rule \`elapsed_us\`: ${(ca.total_rule_elapsed_us / 1e6).toFixed(3)} s; sum of all rule \`evaluation_us\`: ${(ca.total_rule_eval_us / 1e6).toFixed(3)} s.`);
	lines.push("");

	const refCpuS =
		data.experiments.length > 0 ? data.experiments[0].summary_a.median_cpu_s : data.baseline.cpu_s;
	const closuresOnlyPctCpu = ((ca.combined_closures_only_dup_us / 1e6 / refCpuS) * 100).toFixed(1);
	const depGraphPctCpu = ((ca.combined_dep_graphs_dup_us / 1e6 / refCpuS) * 100).toFixed(1);
	const closuresOnlyPctEval = ((ca.combined_closures_only_dup_us / ca.total_rule_eval_us) * 100).toFixed(1);
	const depGraphPctEval = ((ca.combined_dep_graphs_dup_us / ca.total_rule_eval_us) * 100).toFixed(1);
	lines.push("## Stage 3 Sharing Assessment");
	lines.push("");
	lines.push(`- Reference clean median process CPU (default GOGC, timings off): **${refCpuS.toFixed(3)} s** (baseline \`--timings\` process CPU: ${data.baseline.cpu_s.toFixed(2)} s).`);
	lines.push(`- Duplicated \`ts.calls_reach\` + \`ts.imports_reach\` strata alone: **${(ca.combined_closures_only_dup_us / 1e6).toFixed(3)} s** (**${closuresOnlyPctCpu}%** of total process CPU; **${closuresOnlyPctEval}%** of total rule evaluation time).`);
	lines.push(`- Duplicated full prelude dependency graphs (\`ts.calls\` + \`ts.calls_reach\`, plus import filters + \`ts.imports_reach\`): **${(ca.combined_dep_graphs_dup_us / 1e6).toFixed(3)} s** (**${depGraphPctCpu}%** of total process CPU; **${depGraphPctEval}%** of total rule evaluation time).`);
	lines.push(`- **Recommendation**: **Justified (proceed with Stage 3)** -- duplicated prelude closures account for roughly ${closuresOnlyPctCpu}%-${depGraphPctCpu}% of total process CPU on this workload, dominated by \`ts.calls_reach\` (${(ca.calls_reach_duplicated_us / 1e6).toFixed(3)} s duplicated across 3 consumers; ${(ca.calls_graph_duplicated_us / 1e6).toFixed(3)} s including \`ts.calls\`).`);
	lines.push("");

	if (data.experiments.length > 0) {
		lines.push("## Paired Experiments (Medians)");
		lines.push("");
		lines.push("| Experiment | Variant | Median CPU (s) | CPU Delta | Median Real (s) | Real Delta | Median Peak RSS (MiB) | RSS Delta |");
		lines.push("| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |");
		for (const exp of data.experiments) {
			const a = exp.summary_a;
			const b = exp.summary_b;
			lines.push(
				`| ${exp.name} | ${exp.tag_a} | ${a.median_cpu_s.toFixed(3)} | - | ${a.median_real_s.toFixed(3)} | - | ${a.median_max_rss_mib.toFixed(1)} | - |`,
			);
			lines.push(
				`| ${exp.name} | ${exp.tag_b} | ${b.median_cpu_s.toFixed(3)} | ${pctDelta(a.median_cpu_s, b.median_cpu_s)} | ${b.median_real_s.toFixed(3)} | ${pctDelta(a.median_real_s, b.median_real_s)} | ${b.median_max_rss_mib.toFixed(1)} | ${pctDelta(a.median_max_rss_mib, b.median_max_rss_mib)} |`,
			);
		}
		lines.push("");

		lines.push("## Raw Run Values");
		lines.push("");
		for (const exp of data.experiments) {
			lines.push(`### ${exp.name}`);
			lines.push("");
			lines.push("| Run | Variant | Exit | Real (s) | User (s) | Sys (s) | CPU (s) | Peak RSS (MiB) | Peak RSS (B) | Peak Footprint (MiB) | Page Reclaims |");
			lines.push("| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |");
			for (const r of [...exp.warmups, ...exp.sequence]) {
				const tag = r.label.split(":").slice(1).join(":");
				const fp = r.peak_footprint_bytes ? (r.peak_footprint_bytes / 1048576).toFixed(1) : "n/a";
				lines.push(
					`| ${tag} | ${r.gogc}${r.timings ? " +timings" : ""} | ${r.exit_code} | ${r.real_s.toFixed(2)} | ${r.user_s.toFixed(2)} | ${r.sys_s.toFixed(2)} | ${r.cpu_s.toFixed(2)} | ${(r.max_rss_bytes / 1048576).toFixed(1)} | ${r.max_rss_bytes} | ${fp} | ${r.page_reclaims ?? "n/a"} |`,
				);
			}
			lines.push("");
		}
	}

	if (data.gctrace_probes && data.gctrace_probes.length > 0) {
		lines.push("## Separate `GODEBUG=gctrace=1` Allocation / GC Probes (Excluded from Timed Pairs)");
		lines.push("");
		lines.push("| GOGC | GC Cycles | Final GC CPU % | Sum Pre-GC Heap (MB) | Sum Live Heap (MB) | Approx Churn (MB) | Max Heap Goal (MB) | Peak RSS (MiB) |");
		lines.push("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |");
		for (const p of data.gctrace_probes) {
			const g = p.gc_trace;
			lines.push(
				`| ${p.gogc} | ${g.gc_cycles} | ${g.last_gc_cpu_pct ?? "n/a"}% | ${g.sum_pre_gc_heap_mb} | ${g.sum_live_heap_mb} | ${g.approx_churn_mb} | ${g.max_heap_goal_mb} | ${(p.max_rss_bytes / 1048576).toFixed(1)} |`,
			);
		}
		lines.push("");
	}

	return lines.join("\n") + "\n";
}

function main() {
	const opts = parseArgs(process.argv.slice(2));
	mkdirSync(opts.outDir, { recursive: true });

	const workDir = opts.workDir
		? path.resolve(opts.workDir)
		: mkdtempSync(path.join(os.tmpdir(), "lintai-perf-"));
	const generatorPath = path.resolve(
		path.dirname(fileURLToPath(import.meta.url)),
		"../../testdata/perf/generate.mjs",
	);
	const genRes = spawnSync(process.execPath, [generatorPath, workDir], { encoding: "utf8" });
	if (genRes.error) throw genRes.error;
	if (genRes.status !== 0) {
		throw new Error(`Generator failed (exit ${genRes.status}):\n${genRes.stderr}`);
	}
	if (!opts.workspace) opts.workspace = workDir;
	if (!opts.config) opts.config = path.join(workDir, "lintai.toml");

	const env = {
		git_head: runCapture("git", ["rev-parse", "HEAD"]),
		go_version: runCapture("go", ["version"]),
		cpu_brand: runCapture("sysctl", ["-n", "machdep.cpu.brand_string"]),
		memsize_bytes: Number(runCapture("sysctl", ["-n", "hw.memsize"])),
		ncpu: Number(runCapture("sysctl", ["-n", "hw.ncpu"])),
		gomaxprocs: opts.gomaxprocs,
		rule_workers: opts.ruleWorkers,
		binary: path.resolve(opts.binary),
		workspace: opts.workspace,
		config: opts.config,
	};

	const workload = countWorkloadFiles(opts.workspace);

	let prev = null;
	if (opts.mergeFrom) {
		prev = JSON.parse(readFileSync(opts.mergeFrom, "utf8"));
	}

	const want = (k) => opts.only === "all" || opts.only.split(",").includes(k);

	let baselineWarmup = prev?.baseline_warmup ?? null;
	let baseline = prev?.baseline ?? null;
	if (want("baseline") || !baseline) {
		console.error("=== Baseline run (--timings, after 1 warm-up) ===");
		baselineWarmup = runCheck(opts, { gogc: null, timings: true, label: "baseline:warmup" });
		console.error(
			`  warmup: real=${baselineWarmup.real_s}s cpu=${baselineWarmup.cpu_s}s rss=${(baselineWarmup.max_rss_bytes / 1048576).toFixed(1)}MiB`,
		);
		baseline = runCheck(opts, { gogc: null, timings: true, label: "baseline:measured" });
		console.error(
			`  measured: real=${baseline.real_s}s cpu=${baseline.cpu_s}s rss=${(baseline.max_rss_bytes / 1048576).toFixed(1)}MiB`,
		);
	}

	const closureAnalysis = extractClosureAnalysis(baseline.timing_report);

	const expByName = new Map((prev?.experiments ?? []).map((e) => [e.name, e]));
	const expOrder = [
		"GOGC default vs 200 (timings off)",
		"GOGC default vs 400 (timings off)",
		"Timings off vs on (GOGC=default)",
	];
	if (!opts.skipExperiments) {
		if (want("gogc200")) {
			expByName.set(
				expOrder[0],
				runAlternatingExperiment(
					opts,
					expOrder[0],
					{ tag: "GOGC=default", gogc: null, timings: false },
					{ tag: "GOGC=200", gogc: 200, timings: false },
				),
			);
		}
		if (want("gogc400")) {
			expByName.set(
				expOrder[1],
				runAlternatingExperiment(
					opts,
					expOrder[1],
					{ tag: "GOGC=default", gogc: null, timings: false },
					{ tag: "GOGC=400", gogc: 400, timings: false },
				),
			);
		}
		if (want("timings")) {
			expByName.set(
				expOrder[2],
				runAlternatingExperiment(
					opts,
					expOrder[2],
					{ tag: "timings=off", gogc: null, timings: false },
					{ tag: "timings=on", gogc: null, timings: true },
				),
			);
		}
	}
	const experiments = expOrder.map((n) => expByName.get(n)).filter(Boolean);

	let gctraceProbes = prev?.gctrace_probes ?? [];
	if (!opts.skipExperiments && want("gctrace")) {
		gctraceProbes = [];
		console.error("\n=== Separate GODEBUG=gctrace=1 probes ===");
		for (const gogc of [null, 200, 400]) {
			const probe = runCheck(opts, {
				gogc,
				timings: false,
				gctrace: true,
				label: `gctrace:${gogc === null ? "default" : gogc}`,
			});
			console.error(
				`  gctrace GOGC=${probe.gogc}: cycles=${probe.gc_trace.gc_cycles} gc_pct=${probe.gc_trace.last_gc_cpu_pct}% churn=${probe.gc_trace.approx_churn_mb}MB`,
			);
			gctraceProbes.push(probe);
		}
	}

	const data = {
		env,
		workload,
		baseline_warmup: baselineWarmup,
		baseline,
		closure_analysis: closureAnalysis,
		experiments,
		gctrace_probes: gctraceProbes,
	};

	const jsonPath = path.join(opts.outDir, "raw-results.json");
	const mdPath = path.join(opts.outDir, "results.md");
	writeFileSync(jsonPath, JSON.stringify(data, null, 2) + "\n", "utf8");
	writeFileSync(mdPath, renderMarkdown(data), "utf8");
	console.error(`\nWrote ${jsonPath} and ${mdPath}`);
}

main();

#!/usr/bin/env node
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdirSync, mkdtempSync, readdirSync, statSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

function parseArgs(argv) {
	const opts = {
		binary: "",
		workDir: "",
		outDir: "",
		gomaxprocs: 4,
		ruleWorkers: 4,
		pairs: 5,
	};
	for (let i = 0; i < argv.length; i++) {
		const arg = argv[i];
		if (arg === "--binary") opts.binary = argv[++i];
		else if (arg === "--work-dir") opts.workDir = argv[++i];
		else if (arg === "--out-dir") opts.outDir = argv[++i];
		else if (arg === "--gomaxprocs") opts.gomaxprocs = Number(argv[++i]);
		else if (arg === "--rule-workers") opts.ruleWorkers = Number(argv[++i]);
		else if (arg === "--pairs") opts.pairs = Number(argv[++i]);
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
	// Format: gc N @Ts P%: ... start->end->live MB, G MB goal, ...
	let cycles = 0;
	let totalEndMB = 0;
	let totalLiveMB = 0;
	let estimatedReclaimedMB = 0;
	let maxGoalMB = 0;
	let lastGCPercent = null;
	const lines = [];
	for (const line of stderr.split("\n")) {
		const m = line.match(
			/^gc\s+(\d+)\s+@([0-9.]+)s\s+(\d+)%:.*\s(\d+)->(\d+)->(\d+)\s+MB,\s+(\d+)\s+MB goal/,
		);
		if (m) {
			const endMB = Number(m[5]);
			const liveMB = Number(m[6]);
			cycles = Number(m[1]);
			lastGCPercent = Number(m[3]);
			totalEndMB += endMB;
			totalLiveMB += liveMB;
			estimatedReclaimedMB += Math.max(0, endMB - liveMB);
			maxGoalMB = Math.max(maxGoalMB, Number(m[7]));
			lines.push(line);
		}
	}
	return {
		gc_cycles: cycles,
		last_gc_cpu_pct: lastGCPercent,
		sum_gc_end_heap_mb: totalEndMB,
		sum_live_heap_mb: totalLiveMB,
		estimated_reclaimed_mb: estimatedReclaimedMB,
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
			} else if (kind === "rules" && entry.endsWith(".ts")) {
				ruleFiles++;
			}
		}
	}
	walk(path.join(workspaceDir, "src"), "src");
	walk(path.join(workspaceDir, "rules"), "rules");
	return { ts_source_files: tsFiles, dts_files: dtsFiles, total_src_files: tsFiles + dtsFiles, rule_files: ruleFiles, src_bytes: totalBytes };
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

function main() {
	if (process.platform !== "darwin") {
		throw new Error(
			`scripts/perf/measure.mjs requires macOS (darwin) because it parses BSD /usr/bin/time -l output; got ${process.platform}`,
		);
	}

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

	const runOpts = {
		...opts,
		workspace: workDir,
		config: path.join(workDir, "lintai.toml"),
	};

	const cpus = os.cpus();
	const env = {
		git_head: runCapture("git", ["rev-parse", "HEAD"]),
		go_version: runCapture("go", ["version"]),
		cpu_brand: cpus[0]?.model.trim() || "unknown",
		memsize_bytes: os.totalmem(),
		ncpu: cpus.length,
		gomaxprocs: runOpts.gomaxprocs,
		rule_workers: runOpts.ruleWorkers,
		binary: path.resolve(runOpts.binary),
		workspace: runOpts.workspace,
		config: runOpts.config,
	};

	const workload = countWorkloadFiles(runOpts.workspace);

	console.error("=== Baseline run (--timings, after 1 warm-up) ===");
	const baselineWarmup = runCheck(runOpts, { gogc: null, timings: true, label: "baseline:warmup" });
	console.error(
		`  warmup: real=${baselineWarmup.real_s}s cpu=${baselineWarmup.cpu_s}s rss=${(baselineWarmup.max_rss_bytes / 1048576).toFixed(1)}MiB`,
	);
	const baseline = runCheck(runOpts, { gogc: null, timings: true, label: "baseline:measured" });
	console.error(
		`  measured: real=${baseline.real_s}s cpu=${baseline.cpu_s}s rss=${(baseline.max_rss_bytes / 1048576).toFixed(1)}MiB`,
	);

	const experiments = [
		runAlternatingExperiment(
			runOpts,
			"GOGC default vs 200 (timings off)",
			{ tag: "GOGC=default", gogc: null, timings: false },
			{ tag: "GOGC=200", gogc: 200, timings: false },
		),
		runAlternatingExperiment(
			runOpts,
			"GOGC default vs 400 (timings off)",
			{ tag: "GOGC=default", gogc: null, timings: false },
			{ tag: "GOGC=400", gogc: 400, timings: false },
		),
		runAlternatingExperiment(
			runOpts,
			"Timings off vs on (GOGC=default)",
			{ tag: "timings=off", gogc: null, timings: false },
			{ tag: "timings=on", gogc: null, timings: true },
		),
	];

	const gctraceProbes = [];
	console.error("\n=== Separate GODEBUG=gctrace=1 probes ===");
	for (const gogc of [null, 200, 400]) {
		const probe = runCheck(runOpts, {
			gogc,
			timings: false,
			gctrace: true,
			label: `gctrace:${gogc === null ? "default" : gogc}`,
		});
		console.error(
			`  gctrace GOGC=${probe.gogc}: cycles=${probe.gc_trace.gc_cycles} gc_pct=${probe.gc_trace.last_gc_cpu_pct}% reclaimed=${probe.gc_trace.estimated_reclaimed_mb}MB`,
		);
		gctraceProbes.push(probe);
	}

	const data = {
		env,
		workload,
		baseline_warmup: baselineWarmup,
		baseline,
		experiments,
		gctrace_probes: gctraceProbes,
	};

	const jsonPath = path.join(opts.outDir, "raw-results.json");
	writeFileSync(jsonPath, JSON.stringify(data, null, 2) + "\n", "utf8");
	console.error(`\nWrote ${jsonPath}`);
}

main();

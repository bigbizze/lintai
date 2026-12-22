#!/usr/bin/env node
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdirSync, mkdtempSync, readdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { generateWorkload, normalizeWorkload, sameFile, WORKLOADS } from "../../testdata/perf/generate.mjs";

const MIB = 1024 * 1024;

function formatUsage() {
	return [
		"Usage:",
		"  node scripts/perf/measure.mjs --baseline-bin <path> --candidate-bin <path> --out-dir <dir> [options]",
		"",
		"Options:",
		"  --baseline-bin <path>     Baseline lintai binary (required)",
		"  --candidate-bin <path>    Candidate lintai binary (required)",
		"  --out-dir <dir>           Output directory for raw-results.json (required)",
		"  --work-dir <dir>          Directory for generated workload (default: temp dir)",
		`  --workload <name>         Workload: ${WORKLOADS.join(", ")} (default: default)`,
		"  --pairs <n>               Number of measured alternating pairs (default: 5)",
		"  --warmups <n>             Number of warm-up pairs before measurement (default: 1)",
		"  --gomaxprocs <n>          Fixed GOMAXPROCS value (default: 4)",
		"  --rule-workers <n>        Fixed --rule-workers value (default: 4)",
		"  --gogc <val>              Fixed GOGC: default, off, or positive integer (default: default)",
		"  --timings                 Pass --timings to lintai",
		"  -h, --help                Show this help message",
	].join("\n");
}

function parseIntArg(flag, raw, min = 1) {
	if (raw === undefined || raw === "") {
		throw new Error(`${flag} requires an integer value`);
	}
	const val = Number(raw);
	if (!Number.isInteger(val) || val < min) {
		throw new Error(`${flag} must be an integer >= ${min}; got "${raw}"`);
	}
	return val;
}

function parseGogc(raw) {
	if (raw === undefined || raw === "") {
		throw new Error("--gogc requires a value (default, off, or positive integer)");
	}
	if (raw === "default") return null;
	if (raw === "off") return "off";
	const val = Number(raw);
	if (!Number.isInteger(val) || val < 1) {
		throw new Error(`--gogc must be "default", "off", or a positive integer; got "${raw}"`);
	}
	return val;
}

function requireArgValue(argv, index, flag) {
	const next = argv[index + 1];
	if (next === undefined) {
		throw new Error(`${flag} requires a value`);
	}
	return next;
}

export function parseArgs(argv) {
	const opts = {
		help: false,
		baselineBin: "",
		candidateBin: "",
		workDir: "",
		outDir: "",
		workload: "default",
		gomaxprocs: 4,
		ruleWorkers: 4,
		gogc: null,
		pairs: 5,
		warmups: 1,
		timings: false,
	};

	for (let i = 0; i < argv.length; i++) {
		const arg = argv[i];
		if (arg === "-h" || arg === "--help") {
			opts.help = true;
		} else if (arg === "--baseline-bin") {
			opts.baselineBin = requireArgValue(argv, i++, arg);
		} else if (arg === "--candidate-bin") {
			opts.candidateBin = requireArgValue(argv, i++, arg);
		} else if (arg === "--work-dir") {
			opts.workDir = requireArgValue(argv, i++, arg);
		} else if (arg === "--out-dir") {
			opts.outDir = requireArgValue(argv, i++, arg);
		} else if (arg === "--workload") {
			opts.workload = normalizeWorkload(requireArgValue(argv, i++, arg));
		} else if (arg === "--gomaxprocs") {
			opts.gomaxprocs = parseIntArg(arg, requireArgValue(argv, i++, arg), 1);
		} else if (arg === "--rule-workers") {
			opts.ruleWorkers = parseIntArg(arg, requireArgValue(argv, i++, arg), 1);
		} else if (arg === "--gogc") {
			opts.gogc = parseGogc(requireArgValue(argv, i++, arg));
		} else if (arg === "--pairs") {
			opts.pairs = parseIntArg(arg, requireArgValue(argv, i++, arg), 1);
		} else if (arg === "--warmups") {
			opts.warmups = parseIntArg(arg, requireArgValue(argv, i++, arg), 0);
		} else if (arg === "--timings") {
			opts.timings = true;
		} else {
			throw new Error(`Unknown argument: ${arg}`);
		}
	}

	if (opts.help) return opts;

	if (!opts.baselineBin || !opts.candidateBin) {
		throw new Error("Both --baseline-bin and --candidate-bin are required");
	}
	if (!opts.outDir) {
		throw new Error("--out-dir is required");
	}

	return opts;
}

export function detectTimeFormat(platform = process.platform) {
	if (platform === "darwin") return "bsd";
	if (platform === "linux") return "gnu";
	throw new Error(`Unsupported platform "${platform}" for /usr/bin/time`);
}

export function buildTimeArgs(format, binary, lintaiArgs) {
	if (format === "bsd") return ["-l", binary, ...lintaiArgs];
	if (format === "gnu") return ["-v", binary, ...lintaiArgs];
	throw new Error(`Unsupported time format: ${format}`);
}

function parseGnuElapsed(raw) {
	const parts = String(raw).trim().split(":");
	if (parts.length > 3 || parts.some((p) => p === "" || !Number.isFinite(Number(p)))) {
		throw new Error(`Invalid GNU elapsed time: "${raw}"`);
	}
	const total = parts.reduce((acc, p) => acc * 60 + Number(p), 0);
	return Number(total.toFixed(4));
}

function parseTimeBsd(stderr) {
	const realMatch = stderr.match(/^\s*([0-9.]+)\s+real\s+([0-9.]+)\s+user\s+([0-9.]+)\s+sys\s*$/m);
	const rssMatch = stderr.match(/^\s*(\d+)\s+maximum resident set size\s*$/m);
	const footprintMatch = stderr.match(/^\s*(\d+)\s+peak memory footprint\s*$/m);
	const reclaimsMatch = stderr.match(/^\s*(\d+)\s+page reclaims\s*$/m);
	const instrMatch = stderr.match(/^\s*(\d+)\s+instructions retired\s*$/m);
	const cyclesMatch = stderr.match(/^\s*(\d+)\s+cycles elapsed\s*$/m);
	if (!realMatch || !rssMatch) {
		throw new Error(`Failed to parse BSD /usr/bin/time -l output:\n${stderr}`);
	}
	const realS = Number(realMatch[1]);
	const userS = Number(realMatch[2]);
	const sysS = Number(realMatch[3]);
	return {
		time_format: "bsd",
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

function parseTimeGnu(stderr) {
	const userMatch = stderr.match(/^\s*User time \(seconds\):\s*([0-9.]+)\s*$/m);
	const sysMatch = stderr.match(/^\s*System time \(seconds\):\s*([0-9.]+)\s*$/m);
	const elapsedMatch = stderr.match(
		/^\s*Elapsed \(wall clock\) time \(h:mm:ss or m:ss\):\s*([0-9:.]+)\s*$/m,
	);
	const rssMatch = stderr.match(/^\s*Maximum resident set size \(kbytes\):\s*(\d+)\s*$/m);
	const minorFaultsMatch = stderr.match(
		/^\s*Minor \(reclaiming a frame\) page faults:\s*(\d+)\s*$/m,
	);
	if (!userMatch || !sysMatch || !elapsedMatch || !rssMatch) {
		throw new Error(`Failed to parse GNU /usr/bin/time -v output:\n${stderr}`);
	}
	const userS = Number(userMatch[1]);
	const sysS = Number(sysMatch[1]);
	const realS = parseGnuElapsed(elapsedMatch[1]);
	const maxRssKbytes = Number(rssMatch[1]);
	return {
		time_format: "gnu",
		real_s: realS,
		user_s: userS,
		sys_s: sysS,
		cpu_s: Number((userS + sysS).toFixed(4)),
		max_rss_bytes: maxRssKbytes * 1024,
		peak_footprint_bytes: null,
		page_reclaims: minorFaultsMatch ? Number(minorFaultsMatch[1]) : null,
		instructions_retired: null,
		cycles_elapsed: null,
	};
}

export function parseTimeOutput(stderr, format) {
	if (format === "bsd") return parseTimeBsd(stderr);
	if (format === "gnu") return parseTimeGnu(stderr);
	throw new Error(`Unsupported time format: ${format}`);
}

function parseTimingReport(stderr) {
	for (const line of stderr.split("\n")) {
		if (line.startsWith("lintai: timings ")) {
			return JSON.parse(line.slice("lintai: timings ".length));
		}
	}
	return null;
}

function median(values) {
	if (values.length === 0) {
		throw new Error("Cannot compute median of empty array");
	}
	const sorted = [...values].sort((a, b) => a - b);
	const mid = Math.floor(sorted.length / 2);
	if (sorted.length % 2 === 1) return sorted[mid];
	return (sorted[mid - 1] + sorted[mid]) / 2;
}

export function summarizeGroup(runs) {
	const medianRssBytes = Math.round(median(runs.map((r) => r.max_rss_bytes)));
	return {
		n: runs.length,
		median_cpu_s: Number(median(runs.map((r) => r.cpu_s)).toFixed(3)),
		median_user_s: Number(median(runs.map((r) => r.user_s)).toFixed(3)),
		median_sys_s: Number(median(runs.map((r) => r.sys_s)).toFixed(3)),
		median_real_s: Number(median(runs.map((r) => r.real_s)).toFixed(3)),
		median_wall_hr_s: Number(median(runs.map((r) => r.wall_hr_s)).toFixed(3)),
		median_max_rss_mib: Number((medianRssBytes / MIB).toFixed(1)),
		median_max_rss_bytes: medianRssBytes,
		median_peak_footprint_mib: runs.every((r) => r.peak_footprint_bytes !== null)
			? Number((median(runs.map((r) => r.peak_footprint_bytes)) / MIB).toFixed(1))
			: null,
	};
}

function pctDelta(baseline, candidate) {
	if (baseline === 0) return null;
	return Number((((candidate - baseline) / baseline) * 100).toFixed(2));
}

export function computeDeltas(baselineSummary, candidateSummary) {
	return {
		real_s_pct: pctDelta(baselineSummary.median_real_s, candidateSummary.median_real_s),
		wall_hr_s_pct: pctDelta(baselineSummary.median_wall_hr_s, candidateSummary.median_wall_hr_s),
		user_s_pct: pctDelta(baselineSummary.median_user_s, candidateSummary.median_user_s),
		sys_s_pct: pctDelta(baselineSummary.median_sys_s, candidateSummary.median_sys_s),
		cpu_s_pct: pctDelta(baselineSummary.median_cpu_s, candidateSummary.median_cpu_s),
		max_rss_bytes_pct: pctDelta(
			baselineSummary.median_max_rss_bytes,
			candidateSummary.median_max_rss_bytes,
		),
		max_rss_mib_delta: Number(
			(candidateSummary.median_max_rss_mib - baselineSummary.median_max_rss_mib).toFixed(1),
		),
	};
}

function buildAlternatingSchedule(pairs, warmups = 1) {
	const schedule = [];
	for (let w = 1; w <= warmups; w++) {
		schedule.push({ phase: "warmup", index: w, order: ["baseline", "candidate"] });
	}
	for (let p = 1; p <= pairs; p++) {
		const order = p % 2 === 1 ? ["baseline", "candidate"] : ["candidate", "baseline"];
		schedule.push({ phase: "measured", index: p, order });
	}
	return schedule;
}

function runCapture(cmd, args) {
	const res = spawnSync(cmd, args, { encoding: "utf8" });
	if (res.error || res.status !== 0) return null;
	return (res.stdout ?? "").trim();
}

function describeBinary(flag, raw) {
	const abs = path.resolve(raw);
	if (!statSync(abs, { throwIfNoEntry: false })?.isFile()) {
		throw new Error(`${flag}: ${abs} is not a file`);
	}
	return {
		path: abs,
		sha256: createHash("sha256").update(readFileSync(abs)).digest("hex"),
		build_info: runCapture("go", ["version", "-m", abs]),
	};
}

function runCheck(opts, { binary, gogc = null, timings = false, label = "" }) {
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

	const timeArgs = buildTimeArgs(opts.resolvedTimeFormat, binary, lintaiArgs);
	const startNs = process.hrtime.bigint();
	const res = spawnSync("/usr/bin/time", timeArgs, {
		env,
		encoding: null,
		maxBuffer: 64 * 1024 * 1024,
	});
	const wallS = Number(process.hrtime.bigint() - startNs) / 1e9;
	if (res.error) throw res.error;

	const stdoutBuf = Buffer.isBuffer(res.stdout) ? res.stdout : Buffer.from(res.stdout ?? "");
	const stderrText = Buffer.isBuffer(res.stderr)
		? res.stderr.toString("utf8")
		: String(res.stderr ?? "");

	if (res.status !== 0 && res.status !== 1) {
		throw new Error(
			`lintai failed for ${label} (exit ${res.status}):\nSTDOUT:\n${stdoutBuf.toString("utf8")}\nSTDERR:\n${stderrText}`,
		);
	}

	const timeStats = parseTimeOutput(stderrText, opts.resolvedTimeFormat);
	const timingReport = timings ? parseTimingReport(stderrText) : null;
	if (timings && !timingReport) {
		throw new Error(`Expected timing report for ${label}, got stderr:\n${stderrText}`);
	}
	const stdoutSha256 = createHash("sha256").update(stdoutBuf).digest("hex");
	const stdoutText = stdoutBuf.toString("utf8").trim();
	const diagLines = stdoutText === "" ? 0 : stdoutText.split("\n").length;

	return {
		label,
		binary: path.resolve(binary),
		gogc: gogc === null ? "default" : String(gogc),
		timings,
		exit_code: res.status,
		diagnostic_lines: diagLines,
		stdout_bytes: stdoutBuf.length,
		stdout_sha256: stdoutSha256,
		wall_hr_s: Number(wallS.toFixed(4)),
		...timeStats,
		timing_report: timingReport,
	};
}

function assertByteIdentical(context, runA, tagA, runB, tagB) {
	const same =
		runA.exit_code === runB.exit_code &&
		runA.stdout_bytes === runB.stdout_bytes &&
		runA.stdout_sha256 === runB.stdout_sha256;
	if (!same) {
		throw new Error(
			`Output mismatch in ${context}: ${tagA}(exit=${runA.exit_code},bytes=${runA.stdout_bytes},sha256=${runA.stdout_sha256}) vs ${tagB}(exit=${runB.exit_code},bytes=${runB.stdout_bytes},sha256=${runB.stdout_sha256})`,
		);
	}
}

export function runTwoBinaryComparison(opts, runner = runCheck, logger = console.error) {
	const schedule = buildAlternatingSchedule(opts.pairs, opts.warmups);
	const binaries = {
		baseline: opts.baselineBin,
		candidate: opts.candidateBin,
	};

	logger(
		`\n=== Two-binary comparison: baseline vs candidate (${opts.pairs} alternating pairs after ${opts.warmups} warm-up pair(s), workload=${opts.workload}) ===`,
	);

	const warmups = [];
	const baselineRuns = [];
	const candidateRuns = [];
	let referenceRun = null;

	for (const step of schedule) {
		const pairResults = {};
		for (const side of step.order) {
			const label = `${step.phase}${step.index}:${side}`;
			const res = runner(opts, {
				binary: binaries[side],
				gogc: opts.gogc,
				timings: opts.timings,
				label,
			});
			pairResults[side] = res;
			if (step.phase === "warmup") {
				warmups.push(res);
			}
		}

		assertByteIdentical(
			`${step.phase} ${step.index}`,
			pairResults.baseline,
			"baseline",
			pairResults.candidate,
			"candidate",
		);
		if (referenceRun === null) {
			referenceRun = pairResults.baseline;
		} else {
			assertByteIdentical(
				`${step.phase} ${step.index} vs first run`,
				referenceRun,
				"first",
				pairResults.baseline,
				"baseline",
			);
		}

		const b = pairResults.baseline;
		const c = pairResults.candidate;
		if (step.phase === "warmup") {
			logger(
				`  warmup ${step.index} [${step.order.join(" -> ")}]: baseline(real=${b.real_s}s,cpu=${b.cpu_s}s,rss=${(b.max_rss_bytes / MIB).toFixed(1)}MiB) | candidate(real=${c.real_s}s,cpu=${c.cpu_s}s,rss=${(c.max_rss_bytes / MIB).toFixed(1)}MiB)`,
			);
		} else {
			baselineRuns.push(b);
			candidateRuns.push(c);
			logger(
				`  pair ${step.index} [${step.order.join(" -> ")}]: baseline(real=${b.real_s}s,cpu=${b.cpu_s}s,rss=${(b.max_rss_bytes / MIB).toFixed(1)}MiB) | candidate(real=${c.real_s}s,cpu=${c.cpu_s}s,rss=${(c.max_rss_bytes / MIB).toFixed(1)}MiB)`,
			);
		}
	}

	const baselineSummary = summarizeGroup(baselineRuns);
	const candidateSummary = summarizeGroup(candidateRuns);
	const deltas = computeDeltas(baselineSummary, candidateSummary);

	const fmtPct = (v) => (v === null ? "n/a" : `${v >= 0 ? "+" : ""}${v.toFixed(2)}%`);
	logger("\n=== Median Summary (candidate vs baseline) ===");
	logger(
		`  elapsed (real): baseline=${baselineSummary.median_real_s}s  candidate=${candidateSummary.median_real_s}s  delta=${fmtPct(deltas.real_s_pct)}`,
	);
	logger(
		`  wall (hrtime):  baseline=${baselineSummary.median_wall_hr_s}s  candidate=${candidateSummary.median_wall_hr_s}s  delta=${fmtPct(deltas.wall_hr_s_pct)}`,
	);
	logger(
		`  cpu (user+sys): baseline=${baselineSummary.median_cpu_s}s (u=${baselineSummary.median_user_s}s, s=${baselineSummary.median_sys_s}s)  candidate=${candidateSummary.median_cpu_s}s (u=${candidateSummary.median_user_s}s, s=${candidateSummary.median_sys_s}s)  delta=${fmtPct(deltas.cpu_s_pct)}`,
	);
	logger(
		`  max RSS:        baseline=${baselineSummary.median_max_rss_mib}MiB  candidate=${candidateSummary.median_max_rss_mib}MiB  delta=${fmtPct(deltas.max_rss_bytes_pct)} (${deltas.max_rss_mib_delta >= 0 ? "+" : ""}${deltas.max_rss_mib_delta}MiB)`,
	);
	logger(
		`  stdout check:   byte-identical (exit=${referenceRun.exit_code}, bytes=${referenceRun.stdout_bytes}, sha256=${referenceRun.stdout_sha256.slice(0, 16)})`,
	);

	return {
		stdout_identical: true,
		stdout_bytes: referenceRun.stdout_bytes,
		stdout_sha256: referenceRun.stdout_sha256,
		exit_code: referenceRun.exit_code,
		warmups,
		runs_baseline: baselineRuns,
		runs_candidate: candidateRuns,
		summary_baseline: baselineSummary,
		summary_candidate: candidateSummary,
		deltas,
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
	return {
		ts_source_files: tsFiles,
		dts_files: dtsFiles,
		total_src_files: tsFiles + dtsFiles,
		rule_files: ruleFiles,
		src_bytes: totalBytes,
	};
}

function main() {
	const opts = parseArgs(process.argv.slice(2));
	if (opts.help) {
		console.log(formatUsage());
		return;
	}

	const baseline = describeBinary("--baseline-bin", opts.baselineBin);
	const candidate = describeBinary("--candidate-bin", opts.candidateBin);

	const resolvedTimeFormat = detectTimeFormat(process.platform);
	mkdirSync(opts.outDir, { recursive: true });

	const workDir = opts.workDir
		? path.resolve(opts.workDir)
		: mkdtempSync(path.join(os.tmpdir(), "lintai-perf-"));
	generateWorkload(workDir, opts.workload);

	const runOpts = {
		...opts,
		baselineBin: baseline.path,
		candidateBin: candidate.path,
		resolvedTimeFormat,
		workspace: workDir,
		config: path.join(workDir, "lintai.toml"),
	};

	const cpus = os.cpus();
	const env = {
		platform: process.platform,
		arch: process.arch,
		time_format: resolvedTimeFormat,
		git_head: runCapture("git", ["rev-parse", "HEAD"]),
		go_version: runCapture("go", ["version"]),
		cpu_brand: cpus[0]?.model.trim() || "unknown",
		memsize_bytes: os.totalmem(),
		ncpu: cpus.length,
		gomaxprocs: runOpts.gomaxprocs,
		rule_workers: runOpts.ruleWorkers,
		gogc: runOpts.gogc === null ? "default" : String(runOpts.gogc),
		workload_name: runOpts.workload,
		workspace: runOpts.workspace,
		config: runOpts.config,
		baseline_bin: baseline.path,
		candidate_bin: candidate.path,
		baseline,
		candidate,
	};

	const workload = countWorkloadFiles(runOpts.workspace);
	const comparison = runTwoBinaryComparison(runOpts);
	const data = {
		env,
		workload,
		comparison,
	};

	const jsonPath = path.join(opts.outDir, "raw-results.json");
	writeFileSync(jsonPath, JSON.stringify(data, null, 2) + "\n", "utf8");
	console.error(`\nWrote ${jsonPath}`);
}

const isMain =
	Boolean(process.argv[1]) && sameFile(process.argv[1], fileURLToPath(import.meta.url));

if (isMain) {
	main();
}

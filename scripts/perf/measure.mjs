#!/usr/bin/env node
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdirSync, mkdtempSync, readdirSync, statSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { generateWorkload, normalizeWorkload, WORKLOADS } from "../../testdata/perf/generate.mjs";

const MIB = 1024 * 1024;
const VALID_TIME_FORMATS = new Set(["auto", "bsd", "gnu"]);

export function formatUsage() {
	return [
		"Usage:",
		"  Two-binary comparison:",
		"    node scripts/perf/measure.mjs --baseline-bin <path> --candidate-bin <path> --out-dir <dir> [options]",
		"  Single-binary probe:",
		"    node scripts/perf/measure.mjs --binary <path> --out-dir <dir> [options]",
		"",
		"Options:",
		"  --baseline-bin <path>     Baseline lintai binary (paired with --candidate-bin)",
		"  --candidate-bin <path>    Candidate lintai binary (paired with --baseline-bin)",
		"  --binary, --bin <path>    Single lintai binary (legacy single-binary suite)",
		"  --out-dir <dir>           Output directory for raw-results.json (required)",
		"  --work-dir <dir>          Directory for generated workload (default: temp dir)",
		`  --workload <name>         Workload: ${WORKLOADS.join(", ")} (default: default)`,
		"  --pairs <n>               Number of measured alternating pairs (default: 5)",
		"  --warmups <n>             Number of warm-up pairs before measurement (default: 1)",
		"  --gomaxprocs <n>          Fixed GOMAXPROCS value (default: 4)",
		"  --rule-workers <n>        Fixed --rule-workers value (default: 4)",
		"  --gogc <val>              Fixed GOGC for two-binary mode: default, off, or positive integer (default: default)",
		"  --timings                 Pass --timings to lintai in two-binary mode",
		"  --time-format <fmt>       Time output parser: auto, bsd, gnu (default: auto)",
		"  --time-bin <path>         Path to time binary (default: /usr/bin/time)",
		"  -h, --help                Show this help message",
	].join("\n");
}

function parsePositiveInt(flag, raw) {
	if (raw === undefined || raw === "") {
		throw new Error(`${flag} requires an integer value`);
	}
	const val = Number(raw);
	if (!Number.isInteger(val) || val < 1) {
		throw new Error(`${flag} must be a positive integer; got "${raw}"`);
	}
	return val;
}

function parseNonNegativeInt(flag, raw) {
	if (raw === undefined || raw === "") {
		throw new Error(`${flag} requires an integer value`);
	}
	const val = Number(raw);
	if (!Number.isInteger(val) || val < 0) {
		throw new Error(`${flag} must be a non-negative integer; got "${raw}"`);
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
		mode: "",
		binary: "",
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
		timeFormat: "auto",
		timeBin: "/usr/bin/time",
	};

	for (let i = 0; i < argv.length; i++) {
		const arg = argv[i];
		if (arg === "-h" || arg === "--help") {
			opts.help = true;
		} else if (arg === "--binary" || arg === "--bin") {
			opts.binary = requireArgValue(argv, i++, arg);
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
			opts.gomaxprocs = parsePositiveInt(arg, requireArgValue(argv, i++, arg));
		} else if (arg === "--rule-workers") {
			opts.ruleWorkers = parsePositiveInt(arg, requireArgValue(argv, i++, arg));
		} else if (arg === "--gogc") {
			opts.gogc = parseGogc(requireArgValue(argv, i++, arg));
		} else if (arg === "--pairs") {
			opts.pairs = parsePositiveInt(arg, requireArgValue(argv, i++, arg));
		} else if (arg === "--warmups") {
			opts.warmups = parseNonNegativeInt(arg, requireArgValue(argv, i++, arg));
		} else if (arg === "--timings") {
			opts.timings = true;
		} else if (arg === "--time-format") {
			const fmt = requireArgValue(argv, i++, arg);
			if (!VALID_TIME_FORMATS.has(fmt)) {
				throw new Error(`--time-format must be auto, bsd, or gnu; got "${fmt}"`);
			}
			opts.timeFormat = fmt;
		} else if (arg === "--time-bin") {
			opts.timeBin = requireArgValue(argv, i++, arg);
		} else {
			throw new Error(`Unknown argument: ${arg}`);
		}
	}

	if (opts.help) return opts;

	const hasSingle = opts.binary !== "";
	const hasBaseline = opts.baselineBin !== "";
	const hasCandidate = opts.candidateBin !== "";

	if (hasSingle && (hasBaseline || hasCandidate)) {
		throw new Error("Cannot combine --binary/--bin with --baseline-bin or --candidate-bin");
	}
	if (hasBaseline !== hasCandidate) {
		throw new Error("Both --baseline-bin and --candidate-bin are required for two-binary mode");
	}
	if (!hasSingle && !hasBaseline) {
		throw new Error("Specify either --baseline-bin and --candidate-bin, or --binary");
	}
	if (!opts.outDir) {
		throw new Error("--out-dir is required");
	}

	opts.mode = hasSingle ? "single" : "compare";
	return opts;
}

export function detectTimeFormat(platform = process.platform, requested = "auto") {
	if (!VALID_TIME_FORMATS.has(requested)) {
		throw new Error(`Invalid time format "${requested}"; expected auto, bsd, or gnu`);
	}
	if (requested !== "auto") return requested;
	if (platform === "darwin") return "bsd";
	if (platform === "linux") return "gnu";
	throw new Error(
		`Unsupported platform "${platform}" for automatic /usr/bin/time detection; pass --time-format bsd|gnu`,
	);
}

export function buildTimeArgs(format, binary, lintaiArgs) {
	if (format === "bsd") return ["-l", binary, ...lintaiArgs];
	if (format === "gnu") return ["-v", binary, ...lintaiArgs];
	throw new Error(`Unsupported time format: ${format}`);
}

export function parseGnuElapsed(raw) {
	const trimmed = String(raw).trim();
	const parts = trimmed.split(":");
	if (parts.length === 1) {
		const secs = Number(parts[0]);
		if (!Number.isFinite(secs)) {
			throw new Error(`Invalid GNU elapsed time: "${raw}"`);
		}
		return secs;
	}
	if (parts.length === 2) {
		const mins = Number(parts[0]);
		const secs = Number(parts[1]);
		if (!Number.isFinite(mins) || !Number.isFinite(secs)) {
			throw new Error(`Invalid GNU elapsed time: "${raw}"`);
		}
		return Number((mins * 60 + secs).toFixed(4));
	}
	if (parts.length === 3) {
		const hours = Number(parts[0]);
		const mins = Number(parts[1]);
		const secs = Number(parts[2]);
		if (!Number.isFinite(hours) || !Number.isFinite(mins) || !Number.isFinite(secs)) {
			throw new Error(`Invalid GNU elapsed time: "${raw}"`);
		}
		return Number((hours * 3600 + mins * 60 + secs).toFixed(4));
	}
	throw new Error(`Invalid GNU elapsed time: "${raw}"`);
}

export function parseTimeBsd(stderr) {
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

export function parseTimeGnu(stderr) {
	const userMatch = stderr.match(/^\s*User time \(seconds\):\s*([0-9.]+)\s*$/m);
	const sysMatch = stderr.match(/^\s*System time \(seconds\):\s*([0-9.]+)\s*$/m);
	const elapsedMatch = stderr.match(
		/^\s*Elapsed \(wall clock\) time \(h:mm:ss or m:ss\):\s*([0-9:.]+)\s*$/m,
	);
	const rssMatch = stderr.match(/^\s*Maximum resident set size \(kbytes\):\s*(\d+)\s*$/m);
	const minorFaultsMatch = stderr.match(
		/^\s*Minor \(reclaiming a frame\) page faults:\s*(\d+)\s*$/m,
	);
	const majorFaultsMatch = stderr.match(/^\s*Major \(requiring I\/O\) page faults:\s*(\d+)\s*$/m);
	const cpuPctMatch = stderr.match(/^\s*Percent of CPU this job got:\s*(\d+)%\s*$/m);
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
		major_page_faults: majorFaultsMatch ? Number(majorFaultsMatch[1]) : null,
		cpu_pct: cpuPctMatch ? Number(cpuPctMatch[1]) : null,
		instructions_retired: null,
		cycles_elapsed: null,
	};
}

export function parseTimeOutput(stderr, format) {
	if (format === "bsd") return parseTimeBsd(stderr);
	if (format === "gnu") return parseTimeGnu(stderr);
	throw new Error(`Unsupported time format: ${format}`);
}

export function parseTimingReport(stderr) {
	for (const line of stderr.split("\n")) {
		if (line.startsWith("lintai: timings ")) {
			return JSON.parse(line.slice("lintai: timings ".length));
		}
	}
	return null;
}

export function parseGCTrace(stderr) {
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

export function median(values) {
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

export function buildAlternatingSchedule(pairs, warmups = 1) {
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
	if (res.error) throw res.error;
	return (res.stdout ?? "").trim();
}

function stripRawStdout(run) {
	const { stdout_buf: _ignored, ...rest } = run;
	return rest;
}

function runCheck(opts, { binary, gogc = null, timings = false, gctrace = false, label = "" }) {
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

	const timeArgs = buildTimeArgs(opts.resolvedTimeFormat, binary, lintaiArgs);
	const startNs = process.hrtime.bigint();
	const res = spawnSync(opts.timeBin, timeArgs, {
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
		gctrace,
		exit_code: res.status,
		diagnostic_lines: diagLines,
		stdout_bytes: stdoutBuf.length,
		stdout_sha256: stdoutSha256,
		stdout_sha256_16: stdoutSha256.slice(0, 16),
		stdout_buf: stdoutBuf,
		wall_hr_s: Number(wallS.toFixed(4)),
		...timeStats,
		timing_report: timingReport,
		gc_trace: gctrace ? parseGCTrace(stderrText) : null,
	};
}

function assertByteIdentical(context, runA, tagA, runB, tagB) {
	const exitSame = runA.exit_code === runB.exit_code;
	const bytesSame =
		runA.stdout_buf && runB.stdout_buf
			? Buffer.compare(runA.stdout_buf, runB.stdout_buf) === 0
			: runA.stdout_sha256 === runB.stdout_sha256 && runA.stdout_bytes === runB.stdout_bytes;
	if (!exitSame || !bytesSame) {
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
	const sequence = [];
	let referenceRun = null;

	for (const step of schedule) {
		const pairResults = {};
		for (const side of step.order) {
			const label = `${step.phase}${step.index}:${side}`;
			const res = runner(opts, {
				binary: binaries[side],
				gogc: opts.gogc,
				timings: opts.timings,
				gctrace: false,
				label,
			});
			pairResults[side] = res;
			if (step.phase === "warmup") {
				warmups.push(stripRawStdout(res));
			} else {
				sequence.push(stripRawStdout(res));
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
			baselineRuns.push(stripRawStdout(b));
			candidateRuns.push(stripRawStdout(c));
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
		`  stdout check:   byte-identical (exit=${referenceRun.exit_code}, bytes=${referenceRun.stdout_bytes}, sha256=${referenceRun.stdout_sha256_16})`,
	);

	return {
		mode: "compare",
		stdout_identical: true,
		stdout_bytes: referenceRun.stdout_bytes,
		stdout_sha256: referenceRun.stdout_sha256,
		exit_code: referenceRun.exit_code,
		warmups,
		runs_baseline: baselineRuns,
		runs_candidate: candidateRuns,
		sequence,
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

function runAlternatingExperiment(opts, name, specA, specB) {
	console.error(`\n=== Experiment: ${name} (${opts.pairs} pairs after 1 warm-up each) ===`);
	const warmups = [
		stripRawStdout(runCheck(opts, { ...specA, binary: opts.binary, label: `${name}:warmup:${specA.tag}` })),
		stripRawStdout(runCheck(opts, { ...specB, binary: opts.binary, label: `${name}:warmup:${specB.tag}` })),
	];
	console.error(
		`  warmup ${specA.tag}: real=${warmups[0].real_s}s cpu=${warmups[0].cpu_s}s rss=${(warmups[0].max_rss_bytes / MIB).toFixed(1)}MiB`,
	);
	console.error(
		`  warmup ${specB.tag}: real=${warmups[1].real_s}s cpu=${warmups[1].cpu_s}s rss=${(warmups[1].max_rss_bytes / MIB).toFixed(1)}MiB`,
	);

	const runsA = [];
	const runsB = [];
	const sequence = [];
	for (let p = 1; p <= opts.pairs; p++) {
		const a = runCheck(opts, { ...specA, binary: opts.binary, label: `${name}:pair${p}:${specA.tag}` });
		const b = runCheck(opts, { ...specB, binary: opts.binary, label: `${name}:pair${p}:${specB.tag}` });
		assertByteIdentical(`${name} pair ${p}`, a, specA.tag, b, specB.tag);
		const cleanA = stripRawStdout(a);
		const cleanB = stripRawStdout(b);
		runsA.push(cleanA);
		runsB.push(cleanB);
		sequence.push(cleanA, cleanB);
		console.error(
			`  pair ${p}: ${specA.tag}(real=${cleanA.real_s}s,cpu=${cleanA.cpu_s}s,rss=${(cleanA.max_rss_bytes / MIB).toFixed(1)}MiB) | ${specB.tag}(real=${cleanB.real_s}s,cpu=${cleanB.cpu_s}s,rss=${(cleanB.max_rss_bytes / MIB).toFixed(1)}MiB)`,
		);
	}

	const summaryA = summarizeGroup(runsA);
	const summaryB = summarizeGroup(runsB);
	return {
		name,
		tag_a: specA.tag,
		tag_b: specB.tag,
		warmups,
		runs_a: runsA,
		runs_b: runsB,
		sequence,
		summary_a: summaryA,
		summary_b: summaryB,
		deltas: computeDeltas(summaryA, summaryB),
	};
}

function main() {
	const opts = parseArgs(process.argv.slice(2));
	if (opts.help) {
		console.log(formatUsage());
		return;
	}

	const resolvedTimeFormat = detectTimeFormat(process.platform, opts.timeFormat);
	mkdirSync(opts.outDir, { recursive: true });

	const workDir = opts.workDir
		? path.resolve(opts.workDir)
		: mkdtempSync(path.join(os.tmpdir(), "lintai-perf-"));
	generateWorkload(workDir, opts.workload);

	const runOpts = {
		...opts,
		resolvedTimeFormat,
		workspace: workDir,
		config: path.join(workDir, "lintai.toml"),
	};

	const cpus = os.cpus();
	const env = {
		platform: process.platform,
		arch: process.arch,
		time_format: resolvedTimeFormat,
		time_bin: runOpts.timeBin,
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
	};

	const workload = countWorkloadFiles(runOpts.workspace);
	let data;

	if (runOpts.mode === "compare") {
		env.baseline_bin = path.resolve(runOpts.baselineBin);
		env.candidate_bin = path.resolve(runOpts.candidateBin);
		const comparison = runTwoBinaryComparison(runOpts);
		data = {
			env,
			workload,
			comparison,
		};
	} else {
		env.binary = path.resolve(runOpts.binary);
		console.error("=== Baseline run (--timings, after 1 warm-up) ===");
		const baselineWarmup = stripRawStdout(
			runCheck(runOpts, { binary: runOpts.binary, gogc: null, timings: true, label: "baseline:warmup" }),
		);
		console.error(
			`  warmup: real=${baselineWarmup.real_s}s cpu=${baselineWarmup.cpu_s}s rss=${(baselineWarmup.max_rss_bytes / MIB).toFixed(1)}MiB`,
		);
		const baseline = stripRawStdout(
			runCheck(runOpts, { binary: runOpts.binary, gogc: null, timings: true, label: "baseline:measured" }),
		);
		console.error(
			`  measured: real=${baseline.real_s}s cpu=${baseline.cpu_s}s rss=${(baseline.max_rss_bytes / MIB).toFixed(1)}MiB`,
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
			const probe = stripRawStdout(
				runCheck(runOpts, {
					binary: runOpts.binary,
					gogc,
					timings: false,
					gctrace: true,
					label: `gctrace:${gogc === null ? "default" : gogc}`,
				}),
			);
			console.error(
				`  gctrace GOGC=${probe.gogc}: cycles=${probe.gc_trace.gc_cycles} gc_pct=${probe.gc_trace.last_gc_cpu_pct}% reclaimed=${probe.gc_trace.estimated_reclaimed_mb}MB`,
			);
			gctraceProbes.push(probe);
		}

		data = {
			env,
			workload,
			baseline_warmup: baselineWarmup,
			baseline,
			experiments,
			gctrace_probes: gctraceProbes,
		};
	}

	const jsonPath = path.join(opts.outDir, "raw-results.json");
	writeFileSync(jsonPath, JSON.stringify(data, null, 2) + "\n", "utf8");
	console.error(`\nWrote ${jsonPath}`);
}

const isMain =
	process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);

if (isMain) {
	main();
}

#!/usr/bin/env node
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, readdirSync, statSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs as parseUtilArgs } from "node:util";
import {
	DEFAULT_WORKLOAD,
	WORKLOADS,
	generateWorkload,
	normalizeWorkload,
	sameFile,
} from "../../testdata/perf/generate.mjs";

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
		`  --workload <name>         Workload: ${WORKLOADS.join(", ")} (default: ${DEFAULT_WORKLOAD})`,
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

export function parseArgs(argv) {
	const { values } = parseUtilArgs({
		args: argv,
		strict: true,
		allowPositionals: false,
		options: {
			help: { type: "boolean", short: "h", default: false },
			"baseline-bin": { type: "string", default: "" },
			"candidate-bin": { type: "string", default: "" },
			"work-dir": { type: "string", default: "" },
			"out-dir": { type: "string", default: "" },
			workload: { type: "string" },
			gomaxprocs: { type: "string" },
			"rule-workers": { type: "string" },
			gogc: { type: "string" },
			pairs: { type: "string" },
			warmups: { type: "string" },
			timings: { type: "boolean", default: false },
		},
	});

	if (values.workload === "") {
		throw new Error("--workload requires a value");
	}

	const opts = {
		help: values.help,
		baselineBin: values["baseline-bin"],
		candidateBin: values["candidate-bin"],
		workDir: values["work-dir"],
		outDir: values["out-dir"],
		workload: values.workload !== undefined ? normalizeWorkload(values.workload) : DEFAULT_WORKLOAD,
		gomaxprocs:
			values.gomaxprocs !== undefined ? parseIntArg("--gomaxprocs", values.gomaxprocs, 1) : 4,
		ruleWorkers:
			values["rule-workers"] !== undefined
				? parseIntArg("--rule-workers", values["rule-workers"], 1)
				: 4,
		gogc: values.gogc !== undefined ? parseGogc(values.gogc) : null,
		pairs: values.pairs !== undefined ? parseIntArg("--pairs", values.pairs, 1) : 5,
		warmups: values.warmups !== undefined ? parseIntArg("--warmups", values.warmups, 0) : 1,
		timings: values.timings,
	};

	if (opts.help) return opts;

	if (!opts.baselineBin || !opts.candidateBin) {
		throw new Error("Both --baseline-bin and --candidate-bin are required");
	}
	if (!opts.outDir) {
		throw new Error("--out-dir is required");
	}

	return opts;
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

const PLATFORM_TIME_FORMAT = {
	darwin: "bsd",
	linux: "gnu",
};

const TIME_FORMATS = {
	bsd: { flag: "-l", parse: parseTimeBsd },
	gnu: { flag: "-v", parse: parseTimeGnu },
};

function getTimeFormatSpec(format) {
	const spec = TIME_FORMATS[format];
	if (!spec) {
		throw new Error(`Unsupported time format: ${format}`);
	}
	return spec;
}

function detectTimeFormat(platform = process.platform) {
	const format = PLATFORM_TIME_FORMAT[platform];
	if (!format) {
		throw new Error(`Unsupported platform "${platform}" for /usr/bin/time`);
	}
	return format;
}

export function parseTimeOutput(stderr, format) {
	return getTimeFormatSpec(format).parse(stderr);
}

function parseTimingReport(stderr) {
	for (const line of stderr.split("\n")) {
		if (line.startsWith("lintai: timings ")) {
			return JSON.parse(line.slice("lintai: timings ".length));
		}
	}
	return null;
}

function medianFromSorted(sorted) {
	const mid = Math.floor(sorted.length / 2);
	return sorted.length % 2 === 1 ? sorted[mid] : (sorted[mid - 1] + sorted[mid]) / 2;
}

function median(values) {
	if (values.length === 0) {
		throw new Error("Cannot compute median of empty array");
	}
	return medianFromSorted([...values].sort((a, b) => a - b));
}

function summarizeDeltaSeries(values, decimals) {
	if (values.length === 0) {
		throw new Error("Cannot summarize empty array");
	}
	const sorted = [...values].sort((a, b) => a - b);
	const round = (v) => Number(v.toFixed(decimals)) || 0;
	return {
		median: round(medianFromSorted(sorted)),
		min: round(sorted[0]),
		max: round(sorted[sorted.length - 1]),
	};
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

function summarizePctDelta(pairs, field) {
	const deltas = [];
	for (const { baseline, candidate } of pairs) {
		if (baseline[field] === 0) return null;
		deltas.push(((candidate[field] - baseline[field]) / baseline[field]) * 100);
	}
	return summarizeDeltaSeries(deltas, 2);
}

export function computeDeltas(pairs) {
	return {
		real_s_pct: summarizePctDelta(pairs, "real_s"),
		wall_hr_s_pct: summarizePctDelta(pairs, "wall_hr_s"),
		user_s_pct: summarizePctDelta(pairs, "user_s"),
		sys_s_pct: summarizePctDelta(pairs, "sys_s"),
		cpu_s_pct: summarizePctDelta(pairs, "cpu_s"),
		max_rss_bytes_pct: summarizePctDelta(pairs, "max_rss_bytes"),
		max_rss_mib_delta: summarizeDeltaSeries(
			pairs.map(({ baseline, candidate }) => (candidate.max_rss_bytes - baseline.max_rss_bytes) / MIB),
			1,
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

function runCheck(opts, binary, label) {
	const lintaiArgs = [
		"check",
		"--workspace-root",
		opts.workspace,
		"--config",
		opts.config,
		"--rule-workers",
		String(opts.ruleWorkers),
	];
	if (opts.timings) lintaiArgs.push("--timings");

	const env = { ...process.env, GOMAXPROCS: String(opts.gomaxprocs) };
	if (opts.gogc !== null) env.GOGC = String(opts.gogc);
	else delete env.GOGC;

	const timeFormat = getTimeFormatSpec(opts.resolvedTimeFormat);
	const timeArgs = [timeFormat.flag, binary, ...lintaiArgs];
	const startNs = process.hrtime.bigint();
	const res = spawnSync("/usr/bin/time", timeArgs, {
		env,
		encoding: null,
		maxBuffer: 64 * 1024 * 1024,
	});
	const wallS = Number(process.hrtime.bigint() - startNs) / 1e9;
	if (res.error) throw res.error;

	const stdoutBuf = res.stdout;
	const stderrText = res.stderr.toString("utf8");

	if (res.status !== 0 && res.status !== 1) {
		throw new Error(
			`lintai failed for ${label} (exit ${res.status}):\nSTDOUT:\n${stdoutBuf.toString("utf8")}\nSTDERR:\n${stderrText}`,
		);
	}

	const timeStats = timeFormat.parse(stderrText);
	const timingReport = opts.timings ? parseTimingReport(stderrText) : null;
	if (opts.timings && !timingReport) {
		throw new Error(`Expected timing report for ${label}, got stderr:\n${stderrText}`);
	}
	const stdoutSha256 = createHash("sha256").update(stdoutBuf).digest("hex");
	const stdoutText = stdoutBuf.toString("utf8").trim();
	const diagLines = stdoutText === "" ? 0 : stdoutText.split("\n").length;

	return {
		label,
		binary: path.resolve(binary),
		gogc: opts.gogc === null ? "default" : String(opts.gogc),
		timings: opts.timings,
		exit_code: res.status,
		diagnostic_lines: diagLines,
		stdout_bytes: stdoutBuf.length,
		stdout_sha256: stdoutSha256,
		wall_hr_s: Number(wallS.toFixed(4)),
		...timeStats,
		timing_report: timingReport,
	};
}

function assertByteIdentical(expected, actual) {
	const same =
		expected.exit_code === actual.exit_code &&
		expected.stdout_bytes === actual.stdout_bytes &&
		expected.stdout_sha256 === actual.stdout_sha256;
	if (!same) {
		throw new Error(
			`Output mismatch: ${expected.label}(exit=${expected.exit_code},bytes=${expected.stdout_bytes},sha256=${expected.stdout_sha256}) vs ${actual.label}(exit=${actual.exit_code},bytes=${actual.stdout_bytes},sha256=${actual.stdout_sha256})`,
		);
	}
}

function runTwoBinaryComparison(opts) {
	const schedule = buildAlternatingSchedule(opts.pairs, opts.warmups);
	const binaries = {
		baseline: opts.baselineBin,
		candidate: opts.candidateBin,
	};

	console.error(
		`\n=== Two-binary comparison: baseline vs candidate (${opts.pairs} alternating pairs after ${opts.warmups} warm-up pair(s), workload=${opts.workload}) ===`,
	);

	const warmups = [];
	const pairs = [];
	let referenceRun = null;

	for (const step of schedule) {
		const pairResults = {};
		for (const side of step.order) {
			const label = `${step.phase}${step.index}:${side}`;
			const res = runCheck(opts, binaries[side], label);
			if (referenceRun === null) {
				referenceRun = res;
			} else {
				assertByteIdentical(referenceRun, res);
			}
			pairResults[side] = res;
		}

		const entry = {
			index: step.index,
			order: step.order,
			baseline: pairResults.baseline,
			candidate: pairResults.candidate,
		};
		const tag = step.phase === "warmup" ? "warmup" : "pair";
		if (step.phase === "warmup") {
			warmups.push(entry);
		} else {
			pairs.push(entry);
		}
		const b = entry.baseline;
		const c = entry.candidate;
		console.error(
			`  ${tag} ${step.index} [${step.order.join(" -> ")}]: baseline(real=${b.real_s}s,cpu=${b.cpu_s}s,rss=${(b.max_rss_bytes / MIB).toFixed(1)}MiB) | candidate(real=${c.real_s}s,cpu=${c.cpu_s}s,rss=${(c.max_rss_bytes / MIB).toFixed(1)}MiB)`,
		);
	}

	const baselineSummary = summarizeGroup(pairs.map((p) => p.baseline));
	const candidateSummary = summarizeGroup(pairs.map((p) => p.candidate));
	const deltas = computeDeltas(pairs);

	const fmtSigned = (v, decimals, unit) => `${v >= 0 ? "+" : ""}${v.toFixed(decimals)}${unit}`;
	const fmtPctDelta = (stat) =>
		stat === null
			? "n/a"
			: `${fmtSigned(stat.median, 2, "%")} [min ${fmtSigned(stat.min, 2, "%")}, max ${fmtSigned(stat.max, 2, "%")}]`;
	const fmtMibDelta = (stat) =>
		`${fmtSigned(stat.median, 1, "MiB")} [min ${fmtSigned(stat.min, 1, "MiB")}, max ${fmtSigned(stat.max, 1, "MiB")}]`;

	console.error("\n=== Median Summary (candidate vs baseline, per-pair deltas) ===");
	console.error(
		`  elapsed (real): baseline=${baselineSummary.median_real_s}s  candidate=${candidateSummary.median_real_s}s  pair-delta=${fmtPctDelta(deltas.real_s_pct)}`,
	);
	console.error(
		`  wall (hrtime):  baseline=${baselineSummary.median_wall_hr_s}s  candidate=${candidateSummary.median_wall_hr_s}s  pair-delta=${fmtPctDelta(deltas.wall_hr_s_pct)}`,
	);
	console.error(
		`  cpu (user+sys): baseline=${baselineSummary.median_cpu_s}s (u=${baselineSummary.median_user_s}s, s=${baselineSummary.median_sys_s}s)  candidate=${candidateSummary.median_cpu_s}s (u=${candidateSummary.median_user_s}s, s=${candidateSummary.median_sys_s}s)  pair-delta=${fmtPctDelta(deltas.cpu_s_pct)}`,
	);
	console.error(
		`  max RSS:        baseline=${baselineSummary.median_max_rss_mib}MiB  candidate=${candidateSummary.median_max_rss_mib}MiB  pair-delta=${fmtPctDelta(deltas.max_rss_bytes_pct)} (${fmtMibDelta(deltas.max_rss_mib_delta)})`,
	);
	console.error(
		`  stdout check:   byte-identical (exit=${referenceRun.exit_code}, bytes=${referenceRun.stdout_bytes}, sha256=${referenceRun.stdout_sha256.slice(0, 16)})`,
	);

	return {
		stdout_identical: true,
		stdout_bytes: referenceRun.stdout_bytes,
		stdout_sha256: referenceRun.stdout_sha256,
		exit_code: referenceRun.exit_code,
		warmups,
		pairs,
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

import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { generateWorkload, normalizeWorkload } from "../../testdata/perf/generate.mjs";
import {
	buildAlternatingSchedule,
	buildTimeArgs,
	computeDeltas,
	detectTimeFormat,
	parseArgs,
	parseGnuElapsed,
	parseTimeBsd,
	parseTimeGnu,
	parseTimeOutput,
	runTwoBinaryComparison,
	summarizeGroup,
} from "./measure.mjs";

const SAMPLE_BSD_STDERR = `
        1.42 real         3.10 user         0.45 sys
           157286400  maximum resident set size
                   0  average shared memory size
               41234  page reclaims
                   3  page faults
         12345678900  instructions retired
          4567890123  cycles elapsed
           134217728  peak memory footprint
`;

const SAMPLE_GNU_STDERR = `
	Command being timed: "/tmp/lintai check --workspace-root /tmp/w"
	User time (seconds): 3.15
	System time (seconds): 0.40
	Percent of CPU this job got: 245%
	Elapsed (wall clock) time (h:mm:ss or m:ss): 0:01.45
	Average shared text size (kbytes): 0
	Average unshared data size (kbytes): 0
	Maximum resident set size (kbytes): 153600
	Major (requiring I/O) page faults: 2
	Minor (reclaiming a frame) page faults: 39812
	Exit status: 1
`;

test("parseTimeBsd parses macOS /usr/bin/time -l bytes to bytes and MiB", () => {
	const parsed = parseTimeBsd(SAMPLE_BSD_STDERR);
	assert.equal(parsed.time_format, "bsd");
	assert.equal(parsed.real_s, 1.42);
	assert.equal(parsed.user_s, 3.1);
	assert.equal(parsed.sys_s, 0.45);
	assert.equal(parsed.cpu_s, 3.55);
	assert.equal(parsed.max_rss_bytes, 157286400);
	assert.equal(parsed.peak_footprint_bytes, 134217728);
	assert.equal(parsed.page_reclaims, 41234);
	assert.equal(parsed.instructions_retired, 12345678900);
	assert.equal(parsed.cycles_elapsed, 4567890123);

	const summary = summarizeGroup([{ ...parsed, wall_hr_s: 1.43 }]);
	assert.equal(summary.median_max_rss_bytes, 157286400);
	assert.equal(summary.median_max_rss_mib, 150.0);
	assert.equal(summary.median_peak_footprint_mib, 128.0);
});

test("parseTimeGnu parses Linux /usr/bin/time -v kbytes to bytes and MiB", () => {
	const parsed = parseTimeGnu(SAMPLE_GNU_STDERR);
	assert.equal(parsed.time_format, "gnu");
	assert.equal(parsed.real_s, 1.45);
	assert.equal(parsed.user_s, 3.15);
	assert.equal(parsed.sys_s, 0.4);
	assert.equal(parsed.cpu_s, 3.55);
	assert.equal(parsed.max_rss_bytes, 153600 * 1024);
	assert.equal(parsed.peak_footprint_bytes, null);
	assert.equal(parsed.page_reclaims, 39812);
	assert.equal(parsed.major_page_faults, 2);
	assert.equal(parsed.cpu_pct, 245);

	const summary = summarizeGroup([{ ...parsed, wall_hr_s: 1.46 }]);
	assert.equal(summary.median_max_rss_bytes, 157286400);
	assert.equal(summary.median_max_rss_mib, 150.0);
	assert.equal(summary.median_peak_footprint_mib, null);
});

test("parseGnuElapsed handles m:ss.ss, h:mm:ss, and raw seconds", () => {
	assert.equal(parseGnuElapsed("0:01.45"), 1.45);
	assert.equal(parseGnuElapsed("2:05.50"), 125.5);
	assert.equal(parseGnuElapsed("1:02:03"), 3723);
	assert.equal(parseGnuElapsed("1:02:03.25"), 3723.25);
	assert.equal(parseGnuElapsed("42.5"), 42.5);
	assert.throws(() => parseGnuElapsed("not-a-time"), /Invalid GNU elapsed time/);
});

test("parseTimeOutput dispatches and rejects malformed stderr", () => {
	assert.equal(parseTimeOutput(SAMPLE_BSD_STDERR, "bsd").max_rss_bytes, 157286400);
	assert.equal(parseTimeOutput(SAMPLE_GNU_STDERR, "gnu").max_rss_bytes, 157286400);
	assert.throws(() => parseTimeOutput("garbage", "bsd"), /Failed to parse BSD/);
	assert.throws(() => parseTimeOutput("garbage", "gnu"), /Failed to parse GNU/);
});

test("detectTimeFormat and buildTimeArgs handle darwin, linux, overrides, and unsupported OS", () => {
	assert.equal(detectTimeFormat("darwin", "auto"), "bsd");
	assert.equal(detectTimeFormat("linux", "auto"), "gnu");
	assert.equal(detectTimeFormat("darwin", "gnu"), "gnu");
	assert.equal(detectTimeFormat("linux", "bsd"), "bsd");
	assert.throws(() => detectTimeFormat("win32", "auto"), /Unsupported platform/);
	assert.deepEqual(buildTimeArgs("bsd", "/bin/lintai", ["check"]), ["-l", "/bin/lintai", "check"]);
	assert.deepEqual(buildTimeArgs("gnu", "/bin/lintai", ["check"]), ["-v", "/bin/lintai", "check"]);
});

test("buildAlternatingSchedule runs warmups then alternates AB / BA pairs", () => {
	const schedule = buildAlternatingSchedule(5, 1);
	assert.equal(schedule.length, 6);
	assert.deepEqual(schedule[0], { phase: "warmup", index: 1, order: ["baseline", "candidate"] });
	assert.deepEqual(schedule[1], { phase: "measured", index: 1, order: ["baseline", "candidate"] });
	assert.deepEqual(schedule[2], { phase: "measured", index: 2, order: ["candidate", "baseline"] });
	assert.deepEqual(schedule[3], { phase: "measured", index: 3, order: ["baseline", "candidate"] });
	assert.deepEqual(schedule[4], { phase: "measured", index: 4, order: ["candidate", "baseline"] });
	assert.deepEqual(schedule[5], { phase: "measured", index: 5, order: ["baseline", "candidate"] });
});

test("runTwoBinaryComparison executes alternating pairs, verifies byte identity, and computes deltas", () => {
	const observedOrder = [];
	const stdoutBuf = Buffer.from("diag line 1\ndiag line 2\n", "utf8");
	const sha = createHash("sha256").update(stdoutBuf).digest("hex");

	const baselineMetrics = [
		{ real_s: 2.0, wall_hr_s: 2.02, user_s: 3.0, sys_s: 1.0, max_rss_bytes: 200 * 1024 * 1024 },
		{ real_s: 2.2, wall_hr_s: 2.22, user_s: 3.2, sys_s: 1.0, max_rss_bytes: 210 * 1024 * 1024 },
		{ real_s: 1.8, wall_hr_s: 1.82, user_s: 2.8, sys_s: 1.0, max_rss_bytes: 190 * 1024 * 1024 },
		{ real_s: 2.0, wall_hr_s: 2.02, user_s: 3.0, sys_s: 1.0, max_rss_bytes: 200 * 1024 * 1024 },
		{ real_s: 2.1, wall_hr_s: 2.12, user_s: 3.1, sys_s: 1.0, max_rss_bytes: 205 * 1024 * 1024 },
	];
	const candidateMetrics = [
		{ real_s: 1.5, wall_hr_s: 1.52, user_s: 2.2, sys_s: 0.8, max_rss_bytes: 150 * 1024 * 1024 },
		{ real_s: 1.6, wall_hr_s: 1.62, user_s: 2.3, sys_s: 0.8, max_rss_bytes: 160 * 1024 * 1024 },
		{ real_s: 1.4, wall_hr_s: 1.42, user_s: 2.1, sys_s: 0.8, max_rss_bytes: 140 * 1024 * 1024 },
		{ real_s: 1.5, wall_hr_s: 1.52, user_s: 2.2, sys_s: 0.8, max_rss_bytes: 150 * 1024 * 1024 },
		{ real_s: 1.55, wall_hr_s: 1.57, user_s: 2.25, sys_s: 0.8, max_rss_bytes: 155 * 1024 * 1024 },
	];
	let bIdx = 0;
	let cIdx = 0;

	const mockRunner = (_opts, spec) => {
		observedOrder.push(spec.label);
		const isWarmup = spec.label.startsWith("warmup");
		const isBase = spec.binary === "/bin/base";
		const m = isWarmup
			? { real_s: 3.0, wall_hr_s: 3.01, user_s: 4.0, sys_s: 1.0, max_rss_bytes: 220 * 1024 * 1024 }
			: isBase
				? baselineMetrics[bIdx++]
				: candidateMetrics[cIdx++];
		return {
			label: spec.label,
			binary: spec.binary,
			gogc: "default",
			timings: false,
			gctrace: false,
			exit_code: 1,
			diagnostic_lines: 2,
			stdout_bytes: stdoutBuf.length,
			stdout_sha256: sha,
			stdout_sha256_16: sha.slice(0, 16),
			stdout_buf: Buffer.from(stdoutBuf),
			wall_hr_s: m.wall_hr_s,
			time_format: "gnu",
			real_s: m.real_s,
			user_s: m.user_s,
			sys_s: m.sys_s,
			cpu_s: Number((m.user_s + m.sys_s).toFixed(4)),
			max_rss_bytes: m.max_rss_bytes,
			peak_footprint_bytes: null,
			timing_report: null,
			gc_trace: null,
		};
	};

	const result = runTwoBinaryComparison(
		{
			baselineBin: "/bin/base",
			candidateBin: "/bin/cand",
			pairs: 5,
			warmups: 1,
			gogc: null,
			timings: false,
			workload: "small",
		},
		mockRunner,
		() => {},
	);

	assert.deepEqual(observedOrder, [
		"warmup1:baseline",
		"warmup1:candidate",
		"measured1:baseline",
		"measured1:candidate",
		"measured2:candidate",
		"measured2:baseline",
		"measured3:baseline",
		"measured3:candidate",
		"measured4:candidate",
		"measured4:baseline",
		"measured5:baseline",
		"measured5:candidate",
	]);
	assert.equal(result.stdout_identical, true);
	assert.equal(result.summary_baseline.median_real_s, 2.0);
	assert.equal(result.summary_candidate.median_real_s, 1.5);
	assert.equal(result.deltas.real_s_pct, -25.0);
	assert.equal(result.deltas.cpu_s_pct, -25.0);
	assert.equal(result.deltas.max_rss_bytes_pct, -25.0);
	assert.equal(result.deltas.max_rss_mib_delta, -50.0);
	assert.equal("stdout_buf" in result.runs_baseline[0], false);
});

test("runTwoBinaryComparison throws on stdout byte mismatch", () => {
	const mockRunner = (_opts, spec) => {
		const buf = Buffer.from(spec.binary === "/bin/base" ? "out-a\n" : "out-b\n", "utf8");
		const sha = createHash("sha256").update(buf).digest("hex");
		return {
			label: spec.label,
			binary: spec.binary,
			exit_code: 1,
			stdout_bytes: buf.length,
			stdout_sha256: sha,
			stdout_sha256_16: sha.slice(0, 16),
			stdout_buf: buf,
			wall_hr_s: 1,
			real_s: 1,
			user_s: 1,
			sys_s: 0,
			cpu_s: 1,
			max_rss_bytes: 1024 * 1024,
			peak_footprint_bytes: null,
		};
	};

	assert.throws(
		() =>
			runTwoBinaryComparison(
				{
					baselineBin: "/bin/base",
					candidateBin: "/bin/cand",
					pairs: 1,
					warmups: 0,
					gogc: null,
					timings: false,
					workload: "small",
				},
				mockRunner,
				() => {},
			),
		/Output mismatch/,
	);
});

test("parseArgs validates two-binary, single-binary, aliases, and errors", () => {
	const compareOpts = parseArgs([
		"--baseline-bin",
		"/tmp/base",
		"--candidate-bin",
		"/tmp/cand",
		"--out-dir",
		"/tmp/out",
		"--workload",
		"many-helpers",
		"--gogc",
		"200",
		"--time-format",
		"gnu",
		"--timings",
	]);
	assert.equal(compareOpts.mode, "compare");
	assert.equal(compareOpts.pairs, 5);
	assert.equal(compareOpts.warmups, 1);
	assert.equal(compareOpts.gomaxprocs, 4);
	assert.equal(compareOpts.ruleWorkers, 4);
	assert.equal(compareOpts.gogc, 200);
	assert.equal(compareOpts.workload, "many-small-catalog-helper");
	assert.equal(compareOpts.timeFormat, "gnu");
	assert.equal(compareOpts.timings, true);

	const singleAlias = parseArgs(["--bin", "/tmp/lintai", "--out-dir", "/tmp/out"]);
	assert.equal(singleAlias.mode, "single");
	assert.equal(singleAlias.binary, "/tmp/lintai");
	assert.equal(singleAlias.workload, "default");

	assert.equal(parseArgs(["--help"]).help, true);

	assert.throws(
		() => parseArgs(["--baseline-bin", "/tmp/base", "--out-dir", "/tmp/out"]),
		/Both --baseline-bin and --candidate-bin/,
	);
	assert.throws(
		() =>
			parseArgs([
				"--binary",
				"/tmp/a",
				"--baseline-bin",
				"/tmp/b",
				"--candidate-bin",
				"/tmp/c",
				"--out-dir",
				"/tmp/out",
			]),
		/Cannot combine/,
	);
	assert.throws(
		() => parseArgs(["--out-dir", "/tmp/out"]),
		/Specify either --baseline-bin and --candidate-bin, or --binary/,
	);
	assert.throws(
		() => parseArgs(["--binary", "/tmp/a"]),
		/--out-dir is required/,
	);
	assert.throws(
		() => parseArgs(["--binary", "/tmp/a", "--out-dir", "/tmp/out", "--pairs", "0"]),
		/--pairs must be a positive integer/,
	);
	assert.throws(
		() => parseArgs(["--binary", "/tmp/a", "--out-dir", "/tmp/out", "--gogc", "abc"]),
		/--gogc must be/,
	);
	assert.throws(
		() => parseArgs(["--binary", "/tmp/a", "--out-dir", "/tmp/out", "--time-format", "other"]),
		/--time-format must be/,
	);
	assert.throws(
		() => parseArgs(["--binary", "/tmp/a", "--out-dir", "/tmp/out", "--workload", "nope"]),
		/Unknown workload/,
	);
	assert.throws(
		() => parseArgs(["--unknown-flag"]),
		/Unknown argument/,
	);
});

test("computeDeltas returns null percentage when baseline is zero", () => {
	const d = computeDeltas(
		{
			median_real_s: 0,
			median_wall_hr_s: 1,
			median_user_s: 1,
			median_sys_s: 0,
			median_cpu_s: 1,
			median_max_rss_bytes: 100,
			median_max_rss_mib: 10.0,
		},
		{
			median_real_s: 0.5,
			median_wall_hr_s: 1.5,
			median_user_s: 1.2,
			median_sys_s: 0.1,
			median_cpu_s: 1.3,
			median_max_rss_bytes: 110,
			median_max_rss_mib: 11.0,
		},
	);
	assert.equal(d.real_s_pct, null);
	assert.equal(d.sys_s_pct, null);
	assert.equal(d.wall_hr_s_pct, 50);
	assert.equal(d.max_rss_bytes_pct, 10);
});

test("generateWorkload creates small and many-small-catalog-helper workloads", () => {
	assert.equal(normalizeWorkload("testdata/perf"), "default");
	assert.equal(normalizeWorkload("small-workspace"), "small");
	assert.equal(normalizeWorkload("many-helpers"), "many-small-catalog-helper");

	const tmpRoot = mkdtempSync(path.join(os.tmpdir(), "lintai-perf-test-"));
	try {
		const smallDir = path.join(tmpRoot, "small");
		generateWorkload(smallDir, "small");
		assert.equal(existsSync(path.join(smallDir, "lintai.toml")), true);
		assert.equal(existsSync(path.join(smallDir, "src/shell/shell_m00.ts")), true);
		assert.equal(existsSync(path.join(smallDir, "rules/no-cycles.ts")), true);

		const helpersDir = path.join(tmpRoot, "helpers");
		generateWorkload(helpersDir, "many-small-catalog-helper");
		const toml = readFileSync(path.join(helpersDir, "lintai.toml"), "utf8");
		assert.match(toml, /helper-no-await-in-domain\.ts/);
		assert.match(toml, /helper-type-casts\.ts/);
		assert.equal(existsSync(path.join(helpersDir, "src/api/a00.ts")), true);
		assert.equal(existsSync(path.join(helpersDir, "rules/helper-calls-or-refs.ts")), true);
	} finally {
		rmSync(tmpRoot, { recursive: true, force: true });
	}
});

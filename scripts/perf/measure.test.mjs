import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, mkdtempSync, readFileSync, rmSync, symlinkSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { generateWorkload } from "../../testdata/perf/generate.mjs";
import {
	buildTimeArgs,
	computeDeltas,
	detectTimeFormat,
	parseArgs,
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

function makeRun(
	spec,
	{
		real = 1,
		wall = Number((real + 0.02).toFixed(4)),
		user = 1,
		sys = 0,
		rssMiB = 1,
		stdout = "diag line 1\ndiag line 2\n",
	} = {},
) {
	const buf = Buffer.from(stdout, "utf8");
	return {
		label: spec.label,
		binary: spec.binary,
		exit_code: 1,
		stdout_bytes: buf.length,
		stdout_sha256: createHash("sha256").update(buf).digest("hex"),
		wall_hr_s: wall,
		real_s: real,
		user_s: user,
		sys_s: sys,
		cpu_s: Number((user + sys).toFixed(4)),
		max_rss_bytes: rssMiB * 1024 * 1024,
		peak_footprint_bytes: null,
	};
}

test("parseTimeOutput parses BSD and GNU fixtures and rejects malformed stderr", () => {
	const bsd = parseTimeOutput(SAMPLE_BSD_STDERR, "bsd");
	assert.equal(bsd.time_format, "bsd");
	assert.equal(bsd.real_s, 1.42);
	assert.equal(bsd.user_s, 3.1);
	assert.equal(bsd.sys_s, 0.45);
	assert.equal(bsd.cpu_s, 3.55);
	assert.equal(bsd.max_rss_bytes, 157286400);
	assert.equal(bsd.peak_footprint_bytes, 134217728);
	assert.equal(bsd.page_reclaims, 41234);
	assert.equal(bsd.instructions_retired, 12345678900);
	assert.equal(bsd.cycles_elapsed, 4567890123);

	const bsdSummary = summarizeGroup([{ ...bsd, wall_hr_s: 1.43 }]);
	assert.equal(bsdSummary.median_max_rss_bytes, 157286400);
	assert.equal(bsdSummary.median_max_rss_mib, 150.0);
	assert.equal(bsdSummary.median_peak_footprint_mib, 128.0);

	const gnu = parseTimeOutput(SAMPLE_GNU_STDERR, "gnu");
	assert.equal(gnu.time_format, "gnu");
	assert.equal(gnu.real_s, 1.45);
	assert.equal(gnu.user_s, 3.15);
	assert.equal(gnu.sys_s, 0.4);
	assert.equal(gnu.cpu_s, 3.55);
	assert.equal(gnu.max_rss_bytes, 153600 * 1024);
	assert.equal(gnu.peak_footprint_bytes, null);
	assert.equal(gnu.page_reclaims, 39812);

	const gnuHours = parseTimeOutput(SAMPLE_GNU_STDERR.replace("0:01.45", "1:02:03.25"), "gnu");
	assert.equal(gnuHours.real_s, 3723.25);

	const gnuSummary = summarizeGroup([{ ...gnu, wall_hr_s: 1.46 }]);
	assert.equal(gnuSummary.median_max_rss_bytes, 157286400);
	assert.equal(gnuSummary.median_max_rss_mib, 150.0);
	assert.equal(gnuSummary.median_peak_footprint_mib, null);

	assert.throws(() => parseTimeOutput("garbage", "bsd"), /Failed to parse BSD/);
	assert.throws(() => parseTimeOutput("garbage", "gnu"), /Failed to parse GNU/);
});

test("detectTimeFormat and buildTimeArgs handle darwin, linux, and unsupported OS", () => {
	assert.equal(detectTimeFormat("darwin"), "bsd");
	assert.equal(detectTimeFormat("linux"), "gnu");
	assert.throws(() => detectTimeFormat("win32"), /Unsupported platform/);
	assert.deepEqual(buildTimeArgs("bsd", "/bin/lintai", ["check"]), ["-l", "/bin/lintai", "check"]);
	assert.deepEqual(buildTimeArgs("gnu", "/bin/lintai", ["check"]), ["-v", "/bin/lintai", "check"]);
});

test("runTwoBinaryComparison executes alternating pairs, verifies byte identity, and computes deltas", () => {
	const observedOrder = [];
	const baselineMetrics = [
		{ real: 2.0, user: 3.0, sys: 1.0, rssMiB: 200 },
		{ real: 2.2, user: 3.2, sys: 1.0, rssMiB: 210 },
		{ real: 1.8, user: 2.8, sys: 1.0, rssMiB: 190 },
	];
	const candidateMetrics = [
		{ real: 1.5, user: 2.2, sys: 0.8, rssMiB: 150 },
		{ real: 1.6, user: 2.3, sys: 0.8, rssMiB: 160 },
		{ real: 1.4, user: 2.1, sys: 0.8, rssMiB: 140 },
	];
	let bIdx = 0;
	let cIdx = 0;

	const mockRunner = (_opts, spec) => {
		observedOrder.push(spec.label);
		const isWarmup = spec.label.startsWith("warmup");
		const metrics = isWarmup
			? { real: 3.0, user: 4.0, sys: 1.0, rssMiB: 220 }
			: spec.binary === "/bin/base"
				? baselineMetrics[bIdx++]
				: candidateMetrics[cIdx++];
		return makeRun(spec, metrics);
	};

	const result = runTwoBinaryComparison(
		{
			baselineBin: "/bin/base",
			candidateBin: "/bin/cand",
			pairs: 3,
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
	]);
	assert.equal(result.stdout_identical, true);
	assert.equal(result.summary_baseline.median_real_s, 2.0);
	assert.equal(result.summary_candidate.median_real_s, 1.5);
	assert.equal(result.deltas.real_s_pct, -25.0);
	assert.equal(result.deltas.cpu_s_pct, -25.0);
	assert.equal(result.deltas.max_rss_bytes_pct, -25.0);
	assert.equal(result.deltas.max_rss_mib_delta, -50.0);
});

test("runTwoBinaryComparison throws on stdout byte mismatch", () => {
	const mockRunner = (_opts, spec) =>
		makeRun(spec, { stdout: spec.binary === "/bin/base" ? "out-a\n" : "out-b\n" });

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

test("parseArgs validates required options, defaults, and error partitions", () => {
	const opts = parseArgs([
		"--baseline-bin",
		"/tmp/base",
		"--candidate-bin",
		"/tmp/cand",
		"--out-dir",
		"/tmp/out",
		"--workload",
		"many-small-catalog-helper",
		"--gogc",
		"200",
		"--timings",
	]);
	assert.equal(opts.baselineBin, "/tmp/base");
	assert.equal(opts.candidateBin, "/tmp/cand");
	assert.equal(opts.pairs, 5);
	assert.equal(opts.warmups, 1);
	assert.equal(opts.gomaxprocs, 4);
	assert.equal(opts.ruleWorkers, 4);
	assert.equal(opts.gogc, 200);
	assert.equal(opts.workload, "many-small-catalog-helper");
	assert.equal(opts.timings, true);

	assert.equal(parseArgs(["--help"]).help, true);

	const base = ["--baseline-bin", "/tmp/base", "--candidate-bin", "/tmp/cand", "--out-dir", "/tmp/out"];
	assert.throws(
		() => parseArgs(["--baseline-bin", "/tmp/base", "--out-dir", "/tmp/out"]),
		/Both --baseline-bin and --candidate-bin are required/,
	);
	assert.throws(
		() => parseArgs(["--baseline-bin", "/tmp/base", "--candidate-bin", "/tmp/cand"]),
		/--out-dir is required/,
	);
	assert.throws(() => parseArgs([...base, "--pairs", "0"]), /--pairs must be an integer >= 1/);
	assert.throws(() => parseArgs([...base, "--gogc", "abc"]), /--gogc must be/);
	assert.throws(() => parseArgs([...base, "--workload", "nope"]), /Unknown workload/);
	assert.throws(() => parseArgs(["--unknown-flag"]), /Unknown argument/);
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

test("generateWorkload creates small and many-small-catalog-helper workloads and guards templateRoot", () => {
	const templatePerfDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../testdata/perf");
	assert.throws(
		() => generateWorkload(templatePerfDir, "many-small-catalog-helper"),
		/Refusing to generate/,
	);

	const tmpRoot = mkdtempSync(path.join(os.tmpdir(), "lintai-perf-test-"));
	try {
		const symlinkedTemplate = path.join(tmpRoot, "perf-link");
		symlinkSync(templatePerfDir, symlinkedTemplate);
		assert.throws(
			() => generateWorkload(symlinkedTemplate, "many-small-catalog-helper"),
			/Refusing to generate/,
		);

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

test("CLI entrypoints run through symlinks and reject --workload without a value", () => {
	const scriptsDir = path.dirname(fileURLToPath(import.meta.url));
	const repoDir = path.resolve(scriptsDir, "../..");
	const tmpRoot = mkdtempSync(path.join(os.tmpdir(), "lintai-perf-cli-"));
	try {
		const repoLink = path.join(tmpRoot, "repo-link");
		symlinkSync(repoDir, repoLink);

		const helpRes = spawnSync(process.execPath, [path.join(repoLink, "scripts/perf/measure.mjs"), "--help"], {
			encoding: "utf8",
		});
		assert.equal(helpRes.status, 0);
		assert.match(helpRes.stdout, /--baseline-bin/);

		const missingValRes = spawnSync(
			process.execPath,
			[path.join(repoLink, "testdata/perf/generate.mjs"), path.join(tmpRoot, "out"), "--workload"],
			{ encoding: "utf8" },
		);
		assert.notEqual(missingValRes.status, 0);
		assert.match(missingValRes.stderr, /--workload requires a value/);
	} finally {
		rmSync(tmpRoot, { recursive: true, force: true });
	}
});

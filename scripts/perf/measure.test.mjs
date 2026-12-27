import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
	existsSync,
	mkdirSync,
	mkdtempSync,
	readFileSync,
	rmSync,
	symlinkSync,
	writeFileSync,
} from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { WORKLOADS, generateWorkload } from "../../testdata/perf/generate.mjs";
import { computeDeltas, parseArgs, parseTimeOutput, summarizeGroup } from "./measure.mjs";

const MIB = 1024 * 1024;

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

function makeMetrics({ real, user, sys, rssMiB }) {
	return {
		real_s: real,
		wall_hr_s: real + 0.02,
		user_s: user,
		sys_s: sys,
		cpu_s: Number((user + sys).toFixed(4)),
		max_rss_bytes: rssMiB * MIB,
		peak_footprint_bytes: null,
	};
}

function makePair(baseline, candidate = baseline) {
	return { baseline: makeMetrics(baseline), candidate: makeMetrics(candidate) };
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

test("computeDeltas cancels linear drift across pairs even when group medians drift apart", () => {
	// Linear machine drift across pairs (1.0 -> 3.0s, 100 -> 180 MiB) with a single-pair
	// candidate spike in pair 1 that shifts the candidate group median onto the next drifted pair.
	const pairs = [
		makePair(
			{ real: 1.0, user: 1.6, sys: 0.4, rssMiB: 100 },
			{ real: 3.5, user: 5.6, sys: 1.4, rssMiB: 200 },
		),
		makePair({ real: 1.5, user: 2.4, sys: 0.6, rssMiB: 120 }),
		makePair({ real: 2.0, user: 3.2, sys: 0.8, rssMiB: 140 }),
		makePair({ real: 2.5, user: 4.0, sys: 1.0, rssMiB: 160 }),
		makePair({ real: 3.0, user: 4.8, sys: 1.2, rssMiB: 180 }),
	];

	const baseSummary = summarizeGroup(pairs.map((p) => p.baseline));
	const candSummary = summarizeGroup(pairs.map((p) => p.candidate));
	assert.equal(baseSummary.median_real_s, 2.0);
	assert.equal(candSummary.median_real_s, 2.5);
	assert.equal(baseSummary.median_max_rss_mib, 140.0);
	assert.equal(candSummary.median_max_rss_mib, 160.0);

	const deltas = computeDeltas(pairs);
	assert.deepEqual(deltas.real_s_pct, { median: 0, min: 0, max: 250 });
	assert.deepEqual(deltas.cpu_s_pct, { median: 0, min: 0, max: 250 });
	assert.deepEqual(deltas.max_rss_bytes_pct, { median: 0, min: 0, max: 100 });
	assert.deepEqual(deltas.max_rss_mib_delta, { median: 0, min: 0, max: 100 });
});

test("computeDeltas computes even-pair median, min, and max under linear drift", () => {
	const pairs = [
		makePair(
			{ real: 1.0, user: 1.5, sys: 0.5, rssMiB: 100 },
			{ real: 0.88, user: 1.32, sys: 0.44, rssMiB: 90 },
		),
		makePair(
			{ real: 2.0, user: 3.0, sys: 1.0, rssMiB: 120 },
			{ real: 1.8, user: 2.7, sys: 0.9, rssMiB: 105 },
		),
		makePair(
			{ real: 3.0, user: 4.5, sys: 1.5, rssMiB: 140 },
			{ real: 2.76, user: 4.14, sys: 1.38, rssMiB: 120 },
		),
		makePair(
			{ real: 4.0, user: 6.0, sys: 2.0, rssMiB: 160 },
			{ real: 3.76, user: 5.64, sys: 1.88, rssMiB: 135 },
		),
	];

	const deltas = computeDeltas(pairs);
	assert.deepEqual(deltas.real_s_pct, { median: -9, min: -12, max: -6 });
	assert.deepEqual(deltas.cpu_s_pct, { median: -9, min: -12, max: -6 });
	assert.deepEqual(deltas.max_rss_mib_delta, { median: -17.5, min: -25, max: -10 });
});

test("computeDeltas returns null for percentage fields when any pair has a zero baseline", () => {
	const pairs = [
		makePair(
			{ real: 1.0, user: 1.0, sys: 0, rssMiB: 100 },
			{ real: 0.9, user: 0.9, sys: 0.1, rssMiB: 90 },
		),
		makePair(
			{ real: 2.0, user: 2.0, sys: 0.5, rssMiB: 120 },
			{ real: 1.8, user: 1.8, sys: 0.4, rssMiB: 100 },
		),
	];

	const deltas = computeDeltas(pairs);
	assert.equal(deltas.sys_s_pct, null);
	assert.deepEqual(deltas.real_s_pct, { median: -10, min: -10, max: -10 });
	assert.deepEqual(deltas.user_s_pct, { median: -10, min: -10, max: -10 });
	assert.deepEqual(deltas.max_rss_mib_delta, { median: -15, min: -20, max: -10 });
});

test("parseArgs validates required options, defaults, and strict errors", () => {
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

	const base = [
		"--baseline-bin",
		"/tmp/base",
		"--candidate-bin",
		"/tmp/cand",
		"--out-dir",
		"/tmp/out",
	];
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
	assert.throws(() => parseArgs([...base, "--workload"]), /--workload.*argument missing/);
	assert.throws(() => parseArgs([...base, "--workload", ""]), /Unknown workload/);
	assert.throws(() => parseArgs(["--unknown-flag"]), /Unknown option/);
});

test("generateWorkload creates small and many-small-catalog-helper workloads and guards templateRoot", () => {
	const templatePerfDir = path.resolve(
		path.dirname(fileURLToPath(import.meta.url)),
		"../../testdata/perf",
	);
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

test("generate.mjs rejects an empty output directory without deleting files", () => {
	const tmpRoot = mkdtempSync(path.join(os.tmpdir(), "lintai-perf-empty-"));
	try {
		const sentinels = ["src/sentinel", "rules/sentinel"].map((name) => path.join(tmpRoot, name));
		for (const sentinel of sentinels) {
			mkdirSync(path.dirname(sentinel));
			writeFileSync(sentinel, "");
		}
		const script = fileURLToPath(new URL("../../testdata/perf/generate.mjs", import.meta.url));
		for (const outDir of ["", " "]) {
			const res = spawnSync(process.execPath, [script, outDir, "--workload", "small"], {
				cwd: tmpRoot,
				encoding: "utf8",
			});
			assert.notEqual(res.status, 0);
			assert.match(res.stderr, /non-empty output directory/);
			for (const sentinel of sentinels) assert.equal(existsSync(sentinel), true);
		}
	} finally {
		rmSync(tmpRoot, { recursive: true, force: true });
	}
});

test("measure.mjs alternates binaries, excludes warmups, and rejects different stdout", () => {
	const tmpRoot = mkdtempSync(path.join(os.tmpdir(), "lintai-perf-compare-"));
	try {
		const script = fileURLToPath(new URL("./measure.mjs", import.meta.url));
		const callLog = path.join(tmpRoot, "calls.log");
		const fakeBinary = (name, stdout) => {
			const file = path.join(tmpRoot, name);
			writeFileSync(file, `#!/bin/sh\necho ${name} >> "$CALL_LOG"\necho ${stdout}\n`, {
				mode: 0o755,
			});
			return file;
		};
		const compare = (baseline, candidate, outDir) =>
			spawnSync(
				process.execPath,
				[
					script,
					...["--baseline-bin", baseline, "--candidate-bin", candidate, "--out-dir", outDir],
					...["--work-dir", path.join(tmpRoot, "work"), "--workload", "small"],
					...["--pairs", "3", "--warmups", "1"],
				],
				{ encoding: "utf8", env: { ...process.env, CALL_LOG: callLog } },
			);

		const baseline = fakeBinary("baseline", "same");
		const outDir = path.join(tmpRoot, "out");
		const ok = compare(baseline, fakeBinary("candidate", "same"), outDir);
		assert.equal(ok.status, 0, ok.stderr);
		assert.deepEqual(readFileSync(callLog, "utf8").trim().split("\n"), [
			...["baseline", "candidate"],
			...["baseline", "candidate"],
			...["candidate", "baseline"],
			...["baseline", "candidate"],
		]);
		const { comparison } = JSON.parse(readFileSync(path.join(outDir, "raw-results.json"), "utf8"));
		assert.equal(comparison.warmups.length, 1);
		assert.equal(comparison.pairs.length, 3);
		assert.equal(comparison.summary_baseline.n, 3);
		for (const pair of comparison.pairs) {
			assert.equal(path.basename(pair.baseline.binary), "baseline");
			assert.equal(path.basename(pair.candidate.binary), "candidate");
		}

		const badOutDir = path.join(tmpRoot, "bad-out");
		const mismatch = compare(baseline, fakeBinary("different", "other"), badOutDir);
		assert.notEqual(mismatch.status, 0);
		assert.match(mismatch.stderr, /Output mismatch/);
		assert.equal(existsSync(path.join(badOutDir, "raw-results.json")), false);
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

		const helpRes = spawnSync(
			process.execPath,
			[path.join(repoLink, "scripts/perf/measure.mjs"), "--help"],
			{
				encoding: "utf8",
			},
		);
		assert.equal(helpRes.status, 0);
		assert.match(helpRes.stdout, /--baseline-bin/);

		const missingValRes = spawnSync(
			process.execPath,
			[path.join(repoLink, "testdata/perf/generate.mjs"), path.join(tmpRoot, "out"), "--workload"],
			{ encoding: "utf8" },
		);
		assert.notEqual(missingValRes.status, 0);
		assert.match(missingValRes.stderr, /--workload.*argument missing/);

		const genHelpRes = spawnSync(
			process.execPath,
			[path.join(repoLink, "testdata/perf/generate.mjs"), "--help"],
			{ encoding: "utf8" },
		);
		assert.equal(genHelpRes.status, 0);
		assert.match(genHelpRes.stdout, /vr-selective-root/);
		assert.match(genHelpRes.stdout, /vr-chain-mixed/);
	} finally {
		rmSync(tmpRoot, { recursive: true, force: true });
	}
});

test("virtual reachability workloads are accepted by parseArgs, generate valid layouts, and guard templateRoot", () => {
	const expectedVrWorkloads = [
		"vr-selective-root",
		"vr-selective-root-reversed",
		"vr-target-query",
		"vr-repeated-misses",
		"vr-overlapping-dense",
		"vr-full-enum",
		"vr-broad-1",
		"vr-broad-4",
		"vr-broad-16",
		"vr-unbound-1",
		"vr-unbound-4",
		"vr-unbound-16",
		"vr-chain-mixed",
	];
	for (const name of expectedVrWorkloads) {
		assert.equal(WORKLOADS.includes(name), true, `missing workload ${name}`);
		const opts = parseArgs([
			"--baseline-bin",
			"/tmp/base",
			"--candidate-bin",
			"/tmp/cand",
			"--out-dir",
			"/tmp/out",
			"--workload",
			name,
			"--fact-limit",
			"250000",
		]);
		assert.equal(opts.workload, name);
		assert.equal(opts.factLimit, 250000);
	}
	assert.throws(
		() =>
			parseArgs([
				"--baseline-bin",
				"/tmp/base",
				"--candidate-bin",
				"/tmp/cand",
				"--out-dir",
				"/tmp/out",
				"--fact-limit",
				"0",
			]),
		/--fact-limit must be an integer >= 1/,
	);

	const templatePerfDir = path.resolve(
		path.dirname(fileURLToPath(import.meta.url)),
		"../../testdata/perf",
	);
	assert.throws(
		() => generateWorkload(templatePerfDir, "vr-selective-root"),
		/Refusing to generate/,
	);

	const tmpRoot = mkdtempSync(path.join(os.tmpdir(), "lintai-vr-perf-test-"));
	try {
		const rootDir = path.join(tmpRoot, "vr-selective-root");
		generateWorkload(rootDir, "vr-selective-root");
		const revDir = path.join(tmpRoot, "vr-selective-root-reversed");
		generateWorkload(revDir, "vr-selective-root-reversed");

		assert.equal(
			readFileSync(path.join(rootDir, "src/entry/entry_00.ts"), "utf8"),
			readFileSync(path.join(revDir, "src/entry/entry_00.ts"), "utf8"),
		);
		const rootRule = readFileSync(path.join(rootDir, "rules/vr-selective-root.ts"), "utf8");
		const revRule = readFileSync(path.join(revDir, "rules/vr-selective-root-reversed.ts"), "utf8");
		assert.match(rootRule, /entrypoint\(A\),\s+ts\.calls_reach\(A, B\)\./);
		assert.match(revRule, /ts\.calls_reach\(A, B\),\s+entrypoint\(A\)\./);

		const broadDir = path.join(tmpRoot, "vr-broad-4");
		generateWorkload(broadDir, "vr-broad-4");
		const broadToml = readFileSync(path.join(broadDir, "lintai.toml"), "utf8");
		assert.equal((broadToml.match(/vr-broad-\d+\.ts/g) ?? []).length, 4);
		assert.match(
			readFileSync(path.join(broadDir, "rules/vr-broad-01.ts"), "utf8"),
			/broad_source\(A\),\s+ts\.calls_reach\(A, B\)/,
		);

		const unboundDir = path.join(tmpRoot, "vr-unbound-4");
		generateWorkload(unboundDir, "vr-unbound-4");
		const unboundToml = readFileSync(path.join(unboundDir, "lintai.toml"), "utf8");
		assert.equal((unboundToml.match(/vr-unbound-\d+\.ts/g) ?? []).length, 4);
		const unboundRule = readFileSync(path.join(unboundDir, "rules/vr-unbound-01.ts"), "utf8");
		assert.doesNotMatch(unboundRule, /broad_source/);
		assert.match(unboundRule, /reached_from\(A\) :-\s+ts\.calls_reach\(A, B\)/);

		const chainDir = path.join(tmpRoot, "vr-chain-mixed");
		generateWorkload(chainDir, "vr-chain-mixed");
		const chainToml = readFileSync(path.join(chainDir, "lintai.toml"), "utf8");
		for (const ruleFile of [
			"vr-chain-reverse-membership.ts",
			"vr-chain-constant.ts",
			"vr-chain-two-atoms.ts",
			"vr-chain-multihop-binder.ts",
		]) {
			assert.match(chainToml, new RegExp(ruleFile.replace(".", "\\.")));
			assert.equal(existsSync(path.join(chainDir, "rules", ruleFile)), true);
		}
		assert.equal(existsSync(path.join(chainDir, "src/chain/boot.ts")), true);
		assert.match(
			readFileSync(path.join(chainDir, "rules/vr-chain-multihop-binder.ts"), "utf8"),
			/ts\.calls_reach\(A, B\),\s+ts\.site_owner\(S, B\),\s+ts\.ambient_key\(S, _\)\./,
		);

		const smallDir = path.join(tmpRoot, "small");
		generateWorkload(smallDir, "small");
		assert.equal(
			readFileSync(path.join(smallDir, "lintai.toml"), "utf8"),
			readFileSync(path.join(templatePerfDir, "lintai.toml"), "utf8"),
		);
	} finally {
		rmSync(tmpRoot, { recursive: true, force: true });
	}
});

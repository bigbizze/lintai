import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { createHash } from "node:crypto";
import { once } from "node:events";
import {
	existsSync,
	mkdirSync,
	mkdtempSync,
	readFileSync,
	realpathSync,
	rmSync,
	writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import test, { type TestContext, mock } from "node:test";
import { fileURLToPath } from "node:url";
import { LintAIClient, type LintaiOptions, MissingRulePackError } from "./client.js";
import { FrameDecoder, encodeFrame } from "./frames.js";
import {
	type HostOptions,
	type HostRules,
	createBulkHint,
	createCapturedRules,
	createLintaiRules,
	createLintaiSession,
} from "./plugin.js";

// These tests own the semantics that both host plugins share: the rule
// registry, routing, the bulk hint and captures. The plugin packages test only
// what their host API adds.
const fakeLintai = new URL("../../../testdata/fake-lintai/lintai.mjs", import.meta.url).href;
const restartSuffix = " (restart the linter to configure this rule separately)";
const ranged = [1, 1, 1, 2];

type Config = Record<string, unknown>;

function isolateHints(t: TestContext) {
	const previous = process.env.LINTAI_SILENCE_HINTS;
	Reflect.deleteProperty(process.env, "LINTAI_SILENCE_HINTS");
	t.after(() => {
		if (previous === undefined) Reflect.deleteProperty(process.env, "LINTAI_SILENCE_HINTS");
		else process.env.LINTAI_SILENCE_HINTS = previous;
	});
}

// A temporary workspace whose fake lintai answers from fake-lintai.json.
function workspace(t: TestContext, config: Config = {}) {
	const root = realpathSync.native(mkdtempSync(path.join(tmpdir(), "lintai-host-rules-")));
	const binary = path.join(root, "lintai.mjs");
	const settings = path.join(root, "fake-lintai.json");
	const logged = path.join(root, "fake-lintai.log");
	writeFileSync(binary, `#!${process.execPath}\nimport ${JSON.stringify(fakeLintai)};\n`, {
		mode: 0o755,
	});
	writeFileSync(settings, JSON.stringify(config));
	mkdirSync(path.join(root, "src"));
	t.after(() => rmSync(root, { recursive: true, force: true }));
	const log = (): { command?: string; args?: string[]; method?: string }[] =>
		existsSync(logged)
			? readFileSync(logged, "utf8")
					.trim()
					.split("\n")
					.map((line) => JSON.parse(line))
			: [];
	return {
		root,
		binary,
		log,
		options: { workspaceRoot: root, binary },
		configure: (next: Config) => writeFileSync(settings, JSON.stringify(next)),
		source(name: string, text = "export const a = 1;\n") {
			writeFileSync(path.join(root, "src", name), text);
			return path.join(root, "src", name);
		},
		// How often the fake ran a command, or served a method.
		count: (name: string) =>
			log().filter((entry) => entry.command === name || entry.method === name).length,
	};
}
type Space = ReturnType<typeof workspace>;

function live(t: TestContext, space: Space, extra: LintaiOptions = {}, host: HostOptions = {}) {
	const rules = createLintaiRules({ ...space.options, ...extra }, host);
	t.after(() => rules.dispose());
	return rules;
}

const listed = (id: string, severity = "error") => ({
	id,
	path: `lintai-rules/${id}.ts`,
	severity,
});
const found = (overrides: Record<string, unknown> = {}) => ({
	ruleId: "arch.a",
	assertionId: "violation",
	kind: "architecture_violation",
	severity: "error",
	message: "m",
	...overrides,
});
const digestOf = (text: string) => createHash("sha256").update(text).digest("hex");

// A host visit: it creates every enabled listener, all with one SourceCode
// object, and then enters Program. Each rule reports on its own.
function visit(
	rules: HostRules,
	file: string,
	text = "export const a = 1;\n",
	only?: string[],
	trail: string[] = [],
) {
	const sourceCode = { text, hasBOM: false };
	const reports: Record<string, string[]> = {};
	const listeners = Object.entries(rules.rules)
		.filter(([name]) => !only || only.includes(name))
		.map(([name, rule]) => {
			reports[name] = [];
			const report = (item: { message: string }) => {
				reports[name].push(item.message);
				trail.push(`${name}: ${item.message}`);
			};
			return rule.create({ physicalFilename: file, sourceCode, report });
		});
	for (const listener of listeners) listener.Program();
	return reports;
}

test("the listing runs once at creation, with the workspace root and the lock when set", (t) => {
	const space = workspace(t, { listing: { rules: [listed("arch.a")], errors: [] } });
	live(t, space);
	const locked = live(t, space, { rulesLock: "approved.lock" });
	visit(locked, space.source("a.js"));
	visit(locked, space.source("a.js"));
	assert.deepEqual(
		space
			.log()
			.filter((entry) => entry.command === "rules")
			.map((entry) => entry.args),
		[
			["--json", "--workspace-root", space.root],
			["--json", "--workspace-root", space.root, "--rules-lock", "approved.lock"],
		],
	);
});

test("the registry follows the listing: ID order, levels, off rules, slash IDs, no rule for an ID that only failed", (t) => {
	const space = workspace(t, {
		listing: {
			rules: [
				listed("arch.c", "off"),
				listed("arch/no-foo"),
				listed("arch.a"),
				listed("arch.b", "warning"),
			],
			errors: [
				{ path: "lintai-rules/broken.ts", message: "SyntaxError: boom" },
				{ path: "lintai-rules/one.ts", id: "arch.dup", message: "duplicate" },
				{ path: "lintai-rules/two.ts", id: "arch.dup", message: "duplicate" },
			],
		},
		// arch.dup failed to load at startup and has loaded since.
		document: {
			problems: ["current analysis failure"],
			sourceDigest: "",
			findings: [found({ ruleId: "arch.dup", message: "recovered" })],
		},
	});
	const rules = live(t, space);
	assert.deepEqual(Object.keys(rules.rules), [
		"arch.a",
		"arch.b",
		"arch.c",
		"arch/no-foo",
		"analysis",
	]);
	assert.deepEqual(rules.levels, {
		"lintai/analysis": "error",
		"lintai/arch.a": "error",
		"lintai/arch.b": "warn",
		"lintai/arch.c": "off",
		"lintai/arch/no-foo": "error",
	});
	for (const name of ["a.js", "b.js"]) {
		const reports = visit(rules, space.source(name));
		assert.ok(reports.analysis.includes(`[arch.dup/violation] recovered${restartSuffix}`));
		assert.equal(
			reports.analysis.filter((message) => /current analysis failure/.test(message)).length,
			1,
		);
		assert.ok(
			reports.analysis.some((message) =>
				/registration was incomplete.*restart the linter/.test(message),
			),
		);
		assert.ok(!reports.analysis.some((message) => /SyntaxError: boom|duplicate/.test(message)));
	}
});

test("an incomplete listing keeps restart guidance but reports only current analysis errors", (t) => {
	const space = workspace(t, {
		listing: { rules: [listed("arch.a")], errors: [{ path: "broken.ts", message: "old error" }] },
		document: { problems: ["first error"], sourceDigest: "", findings: [] },
	});
	const rules = live(t, space);
	const file = space.source("a.js");
	const messages = () => visit(rules, file).analysis.join("\n");
	assert.match(messages(), /first error/);
	space.configure({ document: { problems: ["new error"], sourceDigest: "", findings: [] } });
	assert.match(messages(), /new error/);
	assert.doesNotMatch(messages(), /old error|first error/);
	space.configure({ document: { problems: [], sourceDigest: "", findings: [] } });
	assert.match(messages(), /registration was incomplete.*restart the linter/);
	assert.doesNotMatch(messages(), /old error|first error|new error/);
});

test("an invocation uses its captured analysis errors instead of the listing errors", (t) => {
	const listing = {
		rules: [listed("arch.a")],
		errors: [{ path: "broken.ts", message: "old listing error" }],
	};
	const space = workspace(t);
	const configure = (problems: string[]) =>
		space.configure({
			listing,
			workspace: { problems, physicalRoot: space.root, rules: [listed("arch.a")], files: [] },
		});
	configure(["current capture error"]);
	const rules = live(t, space, { operation: "invocation" });
	const file = space.source("a.js");
	const messages = (current: HostRules) => visit(current, file).analysis.join("\n");
	assert.match(messages(rules), /current capture error/);
	assert.doesNotMatch(messages(rules), /old listing error/);
	configure([]);
	assert.match(messages(rules), /current capture error/, "the invocation keeps its capture");
	const next = live(t, space, { operation: "invocation" });
	assert.match(messages(next), /registration was incomplete.*restart the linter/);
	assert.doesNotMatch(messages(next), /old listing error|current capture error/);
	assert.equal(space.count("diagnostics/workspace"), 2);
});

test("a disabled plugin starts no process and registers an inert analysis rule", () => {
	const rules = createLintaiRules({
		enabled: false,
		workspaceRoot: "/absent/workspace",
		binary: "/absent/lintai",
	});
	assert.deepEqual(Object.keys(rules.rules), ["analysis"]);
	assert.deepEqual(rules.levels, { "lintai/analysis": "off" });
	assert.deepEqual(visit(rules, "/absent/workspace/a.js"), { analysis: [] });
	rules.dispose();
	rules.dispose();
});

test("a failed or invalid listing throws during rule creation", (t) => {
	const space = workspace(t);
	const failures: [Config, RegExp][] = [
		[
			{ listingFailure: { status: 3, stderr: "rule broken.ts: boom\n" } },
			/status 3: rule broken\.ts: boom/,
		],
		[{ listingRaw: "not json" }, /invalid JSON/],
		[{ listing: "text" }, /it is not an object/],
		[
			{ listing: { rules: [{ id: "arch.a", path: "p" }], errors: [] } },
			/rules\[0\] has no severity/,
		],
		[{ listing: { rules: [] } }, /errors is not an array/],
		[{ listing: { rules: [], errors: [{ path: "p" }] } }, /errors\[0\] has no path and message/],
	];
	for (const [config, reason] of failures) {
		space.configure(config);
		assert.throws(() => createLintaiRules(space.options), reason);
	}
	assert.throws(
		() => createLintaiRules({ ...space.options, binary: "/absent/lintai" }),
		/lintai rules \(\/absent\/lintai\) failed/,
	);
	assert.equal(space.count("serve"), 0);
});

test("rule creation rethrows the original listing error", (t) => {
	const space = workspace(t);
	const failure = new Error("listing failed");
	const list = mock.method(LintAIClient.prototype, "listRules", () => {
		throw failure;
	});
	t.after(() => list.mock.restore());
	assert.throws(
		() => createLintaiRules(space.options),
		(error) => error === failure,
	);
});

test("with a rules lock and no pack on disk, creating the rules explains how to retry", (t) => {
	const space = workspace(t, { listingFailure: { status: 1, stderr: "rule pack is missing" } });
	const locked = { rulesLock: path.join(space.root, "lintai-rules.lock.json") };
	assert.throws(
		() => createLintaiRules({ ...space.options, ...locked }),
		(error: Error) =>
			error instanceof MissingRulePackError &&
			error.message.includes("Run lintai build-rules, then retry with the existing lock.") &&
			!/then lintai lock/.test(error.message) &&
			error.message.includes(path.join(space.root, ".lintai", "rules.json")),
	);
	// With the pack present, the same failure is an ordinary listing failure.
	mkdirSync(path.join(space.root, ".lintai"));
	writeFileSync(path.join(space.root, ".lintai", "rules.json"), "{}");
	assert.throws(() => createLintaiRules({ ...space.options, ...locked }), /rule pack is missing/);
});

test("a locked pack mismatch throws during rule creation without requesting diagnostics", (t) => {
	const space = workspace(t, {
		listingFailure: { status: 3, stderr: "rule pack digest changed; review and run lintai lock\n" },
	});
	mkdirSync(path.join(space.root, ".lintai"));
	writeFileSync(path.join(space.root, ".lintai", "rules.json"), "{}");
	for (const operation of [undefined, "live", "invocation"] as const) {
		assert.throws(
			() => createLintaiRules({ ...space.options, rulesLock: "approved.lock", operation }),
			/status 3: rule pack digest changed; review and run lintai lock/,
		);
	}
	assert.equal(space.count("rules"), 3);
	assert.equal(space.count("serve"), 0);
	assert.equal(space.count("diagnostics/document"), 0);
	assert.equal(space.count("diagnostics/workspace"), 0);
});

test("routing: lintai/<id> shows its violations and analysis shows everything else", (t) => {
	const text = "export const a = 1;\n";
	const space = workspace(t, {
		listing: { rules: [listed("arch.a"), listed("arch.b")], errors: [] },
		document: {
			problems: ["rule threw"],
			sourceDigest: digestOf(text),
			findings: [
				found({ message: "violation a", range: ranged }),
				found({ ruleId: "arch.b", message: "violation b" }),
				found({ kind: "unused_suppression", message: "unused", range: ranged }),
				found({ kind: "rule_execution_error", message: "failed", assertionId: "execution" }),
				found({ kind: "from_the_future", message: "new kind", ruleId: "arch.b" }),
				found({ ruleId: "arch.added", message: "orphan", range: ranged }),
			],
		},
	});
	const rules = live(t, space);
	const file = space.source("a.js", text);
	const reports = visit(rules, file, text);
	assert.deepEqual(reports["arch.a"], ["[arch.a/violation] violation a"]);
	assert.deepEqual(reports["arch.b"], ["[arch.b/violation] violation b"]);
	const analysis = [
		`[arch.added/violation] orphan${restartSuffix}`,
		"[arch.a/execution] failed",
		"[arch.a/violation] unused",
		"[arch.b/violation] new kind",
		`[lintai] Workspace ${space.root}: rule threw`,
	];
	assert.deepEqual([...reports.analysis].sort(), analysis.sort());
	// With every lintai/<id> disabled, analysis still reports the same.
	assert.deepEqual(visit(rules, file, text, ["analysis"]), { analysis: reports.analysis });
	// Text that differs from the analyzed text hides ranged findings. File-level
	// findings stay, and the notice comes through analysis.
	const edited = visit(rules, file, "edited text\n");
	assert.deepEqual(edited["arch.a"], []);
	assert.deepEqual(edited["arch.b"], ["[arch.b/violation] violation b"]);
	assert.equal(edited.analysis.length, 4);
	assert.ok(edited.analysis.some((message) => /does not match the analyzed text/.test(message)));
});

test("a located configuration problem is reported through analysis while lintai/<id> is off", (t) => {
	const problem =
		"lintai.toml:8:3: [arch.a/unresolved] This configured write cannot be resolved: missing export (option /writes/1)";
	const space = workspace(t, {
		listing: { rules: [listed("arch.a")], errors: [] },
		document: { problems: [problem], sourceDigest: "", findings: [] },
	});
	const rules = live(t, space);
	assert.deepEqual(visit(rules, space.source("a.ts"), undefined, ["analysis"]), {
		analysis: [`[lintai] Workspace ${space.root}: ${problem}`],
	});
});

test("findings are reported in the order lintai returned them, not grouped by rule", (t) => {
	// Oxlint emits diagnostics in rule registration order and each rule's report
	// order, so grouping by rule would reorder a file's findings.
	const space = workspace(t, {
		listing: { rules: [listed("arch.a"), listed("arch.b")], errors: [] },
		document: {
			problems: [],
			sourceDigest: "",
			findings: [
				found({ ruleId: "arch.b", message: "first" }),
				found({ ruleId: "arch.a", message: "second" }),
				found({ ruleId: "arch.added", message: "third" }),
				found({ kind: "unused_suppression", message: "fourth" }),
				found({ ruleId: "arch.b", message: "fifth" }),
			],
		},
	});
	const trail: string[] = [];
	visit(live(t, space), space.source("a.js"), undefined, undefined, trail);
	assert.deepEqual(trail, [
		"arch.b: [arch.b/violation] first",
		"arch.a: [arch.a/violation] second",
		`analysis: [arch.added/violation] third${restartSuffix}`,
		"analysis: [arch.a/violation] fourth",
		"arch.b: [arch.b/violation] fifth",
	]);
});

test("one file visit makes one request however many rules are enabled", (t) => {
	const ids = Array.from(
		{ length: 20 },
		(_, index) => `arch.rule${String(index).padStart(2, "0")}`,
	);
	const space = workspace(t, {
		listing: { rules: ids.map((id) => listed(id)), errors: [] },
		document: { problems: [], sourceDigest: "", findings: ids.map((id) => found({ ruleId: id })) },
	});
	const rules = live(t, space);
	assert.equal(Object.keys(rules.rules).length, 21);
	assert.equal(Object.values(visit(rules, space.source("a.js"))).flat().length, 20);
	assert.equal(space.count("diagnostics/document"), 1);
	visit(rules, space.source("a.js"));
	visit(rules, space.source("b.js"));
	assert.equal(space.count("diagnostics/document"), 3);
});

test("a rule named like an authoring rule gets no host rule and is reported by analysis", (t) => {
	const space = workspace(t, {
		listing: {
			rules: [listed("no-ambient-in-pure-phase"), listed("arch.a"), listed("analysis")],
			errors: [],
		},
		document: {
			problems: [],
			sourceDigest: "",
			findings: [found({ ruleId: "no-ambient-in-pure-phase", message: "collided" })],
		},
	});
	const rules = live(t, space, {}, { reserved: ["no-ambient-in-pure-phase"] });
	assert.deepEqual(Object.keys(rules.rules), ["arch.a", "analysis"]);
	assert.deepEqual(Object.keys(rules.levels), ["lintai/analysis", "lintai/arch.a"]);
	const text = visit(rules, space.source("a.js")).analysis.join("\n");
	assert.match(text, /\[no-ambient-in-pure-phase\/violation\] collided$/m);
	assert.match(
		text,
		/Rule no-ambient-in-pure-phase \(lintai-rules\/no-ambient-in-pure-phase\.ts\) has the name of the plugin rule lintai\/no-ambient-in-pure-phase/,
	);
	assert.match(
		text,
		/Rule analysis \(lintai-rules\/analysis\.ts\) has the name of the plugin rule lintai\/analysis/,
	);
	assert.ok(!text.includes(restartSuffix), "a restart does not fix a collision");
});

test("the bulk hint fires once for more than 25 distinct documents within 5 seconds", (t) => {
	isolateHints(t);
	const messages: string[] = [];
	let clock = 0;
	const hint = createBulkHint(
		(message) => messages.push(message),
		() => clock,
	);
	for (let i = 0; i < 100; i++) hint(`/w/${i % 25}.ts`);
	assert.deepEqual(messages, [], "25 distinct documents, many visits");
	hint("/w/25.ts");
	for (let i = 26; i < 80; i++) hint(`/w/${i}.ts`);
	assert.equal(messages.length, 1);
	assert.match(messages[0], /createCLILintaiPlugin.*LINTAI_SILENCE_HINTS=1/);

	const slow: string[] = [];
	const spaced = createBulkHint(
		(message) => slow.push(message),
		() => clock,
	);
	for (let i = 0; i < 100; i++, clock += 1000) spaced(`/w/${i}.ts`);
	assert.deepEqual(slow, [], "one document a second never adds up");

	process.env.LINTAI_SILENCE_HINTS = "1";
	const silent: string[] = [];
	const silenced = createBulkHint(
		(message) => silent.push(message),
		() => 0,
	);
	for (let i = 0; i < 30; i++) silenced(`/w/${i}.ts`);
	Reflect.deleteProperty(process.env, "LINTAI_SILENCE_HINTS");
	silenced("/w/another.ts");
	assert.deepEqual(silent, [], "silence remains effective after the threshold");
});

test("a live plugin, which is the default, warns once on stderr in a bulk run unless silenced, and an invocation plugin never does", (t) => {
	const space = workspace(t, {
		listing: { rules: [listed("arch.a")], errors: [] },
		document: { problems: [], sourceDigest: "", findings: [] },
		workspace: { problems: [], physicalRoot: "", rules: [listed("arch.a")], files: [] },
	});
	const files = Array.from({ length: 26 }, (_, i) => space.source(`f${i}.js`));
	isolateHints(t);
	const write = mock.method(process.stderr, "write", () => true);
	t.after(() => write.mock.restore());
	const hints = () =>
		write.mock.calls.filter((c) => String(c.arguments[0]).includes("createCLILintaiPlugin")).length;
	for (const [operation, silence, expected] of [
		["invocation", undefined, 0],
		["live", "1", 0],
		["live", undefined, 1],
		[undefined, undefined, 1],
	] as const) {
		if (silence) process.env.LINTAI_SILENCE_HINTS = silence;
		else Reflect.deleteProperty(process.env, "LINTAI_SILENCE_HINTS");
		const before = hints();
		const clock = mock.method(Date, "now", () => 0);
		let rules: HostRules;
		try {
			rules = live(t, space, { operation });
		} finally {
			clock.mock.restore();
		}
		for (const file of [...files, ...files]) visit(rules, file);
		assert.equal(hints() - before, expected, `${operation ?? "unset"} ${silence ?? ""}`);
	}
});

function failedCapture(t: TestContext) {
	const space = workspace(t, { workspaceError: { code: -32010, message: "invalid TOML" } });
	const session = createLintaiSession(space.options);
	t.after(() => session.dispose());
	return session.capture();
}

test("captures carry the rules of their analysis, and captured rules register them without a process", (t) => {
	const text = "export const a = 1;\n";
	const space = workspace(t);
	const file = space.source("a.js", text);
	const rules = [
		{ id: "arch.a", severity: "error" },
		{ id: "arch.b", severity: "warning" },
		{ id: "arch.off", severity: "off" },
		{ id: "no-ambient-in-pure-phase", severity: "error" },
	];
	space.configure({
		workspace: {
			problems: ["workspace trouble"],
			physicalRoot: space.root,
			rules,
			files: [
				{
					file: "src/a.js",
					sourceDigest: digestOf(text),
					findings: [
						found({ message: "violation" }),
						found({ ruleId: "no-ambient-in-pure-phase", message: "collided" }),
						found({ ruleId: "arch.added", message: "orphan" }),
						found({ kind: "unused_suppression", message: "unused" }),
					],
				},
			],
		},
	});
	const session = createLintaiSession(space.options);
	const capture = session.capture();
	session.dispose();
	rmSync(space.binary);
	const before = space.log().length;
	assert.deepEqual(capture.rules, rules);
	assert.ok(Object.isFrozen(capture.rules) && capture.rules.every((item) => Object.isFrozen(item)));

	const captured = createCapturedRules(capture, { reserved: ["no-ambient-in-pure-phase"] });
	assert.deepEqual(Object.keys(captured.rules), ["arch.a", "arch.b", "arch.off", "analysis"]);
	assert.deepEqual(captured.levels, {
		"lintai/analysis": "error",
		"lintai/arch.a": "error",
		"lintai/arch.b": "warn",
		"lintai/arch.off": "off",
	});
	const reports = visit(captured, file, text);
	assert.deepEqual(reports["arch.a"], ["[arch.a/violation] violation"]);
	assert.deepEqual(reports["arch.b"], []);
	assert.ok(reports.analysis.includes(`[arch.added/violation] orphan${restartSuffix}`));
	assert.ok(reports.analysis.includes("[arch.a/violation] unused"));
	assert.ok(reports.analysis.includes("[no-ambient-in-pure-phase/violation] collided"));
	assert.ok(
		reports.analysis.some((message) => message.includes("lintai/no-ambient-in-pure-phase")),
	);
	assert.ok(
		reports.analysis.includes("workspace trouble"),
		"the capture's problems, on every visit",
	);
	assert.equal(space.log().length, before, "no request after the session was disposed");

	// A failed capture has no rules, so only analysis is registered.
	const failed = failedCapture(t);
	assert.deepEqual(failed.rules, []);
	assert.match(failed.problems.join(), /invalid TOML/);
	const failedRules = createCapturedRules(failed);
	assert.deepEqual(Object.keys(failedRules.rules), ["analysis"]);
	assert.deepEqual(visit(failedRules, file).analysis, failed.problems);
	assert.throws(
		() => createCapturedRules({ problems: [], rules: [], files: [] }),
		/not a capture created by createLintaiSession/,
	);
});

// On Node 22, killing a child that did not start signals the whole process
// group of the caller. The child below has a group of its own, so a regression
// ends that process and not the test run.
async function exitOfDetached(args: string[], input?: Buffer) {
	const child = spawn(process.execPath, args, {
		detached: true,
		stdio: ["pipe", "pipe", "inherit"],
	});
	let stdout = "";
	child.stdout.on("data", (chunk) => {
		stdout += chunk;
	});
	child.stdin.on("error", () => {});
	// The relay exits when its input ends, after it has handled both messages.
	const ended = input ? setTimeout(() => child.stdin.end(), 500) : undefined;
	if (input) child.stdin.write(input);
	else child.stdin.end();
	const [code, signal] = await once(child, "close");
	clearTimeout(ended);
	return { code, signal, stdout };
}

test("a lintai binary that cannot start does not signal the process group of the host", async () => {
	const plugin = new URL("./plugin.js", import.meta.url).href;
	const script = `import { createLintaiSession } from ${JSON.stringify(plugin)};
		const session = createLintaiSession({ binary: "/absent/lintai", workspaceRoot: process.cwd() });
		try { session.capture(); } catch (error) { console.log(error.message); }
		session.dispose();
		console.log("survived");`;
	const result = await exitOfDetached(["--input-type=module", "-e", script]);
	assert.deepEqual([result.code, result.signal], [0, null], result.stdout);
	assert.match(result.stdout, /lintai serve \(\/absent\/lintai\) failed.*survived/s);
});

test("the Linux relay does not signal its process group when told to kill a process that did not start", async () => {
	const relay = fileURLToPath(new URL("./spawner-child.js", import.meta.url));
	const start = { type: "start", id: 1, command: "/absent/lintai", args: [], cwd: tmpdir() };
	const result = await exitOfDetached(
		[relay],
		Buffer.concat([encodeFrame(start), encodeFrame({ type: "kill", id: 1 })]),
	);
	assert.deepEqual([result.code, result.signal], [0, null]);
	const last = new FrameDecoder().push(Buffer.from(result.stdout)).at(-1) as {
		type: string;
		error: string;
	};
	assert.equal(last.type, "exit");
	assert.match(last.error, /ENOENT/);
});

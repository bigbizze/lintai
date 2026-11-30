import assert from "node:assert/strict";
import { createHash } from "node:crypto";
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
import test, { type TestContext } from "node:test";
import { rules as authoringRules } from "@lintai/authoring-rules";
import { RuleListingError } from "@lintai/client";
import { Linter } from "eslint";
import {
	createCLILintaiPlugin,
	createCapturedLintaiPlugin,
	createLintaiPlugin,
	createLintaiSession,
} from "./index.js";

// The registry, routing and hint semantics are tested once, in @lintai/client.
// These tests cover what ESLint adds: its plugin object, and how its
// configuration resolves, overrides and disables the rules.
const fakeLintai = new URL("../../../testdata/fake-lintai/lintai.mjs", import.meta.url).href;
const authoringNames = Object.keys(authoringRules);
const listed = (id: string, severity = "error") => ({ id, path: `${id}.ts`, severity });
const finding = (ruleId: string) => ({
	ruleId,
	assertionId: "violation",
	kind: "architecture_violation",
	severity: "error",
	message: "m",
	range: [2, 1, 2, 7],
});
const digestOf = (text: string) => createHash("sha256").update(text).digest("hex");

// A temporary workspace whose fake lintai answers from fake-lintai.json.
function workspace(t: TestContext, config: Record<string, unknown>) {
	const root = realpathSync.native(mkdtempSync(path.join(tmpdir(), "lintai-eslint-")));
	const binary = path.join(root, "lintai.mjs");
	const documents: Record<string, unknown> = {};
	const write = () =>
		writeFileSync(path.join(root, "fake-lintai.json"), JSON.stringify({ ...config, documents }));
	writeFileSync(binary, `#!${process.execPath}\nimport ${JSON.stringify(fakeLintai)};\n`, {
		mode: 0o755,
	});
	mkdirSync(path.join(root, "src"));
	write();
	t.after(() => rmSync(root, { recursive: true, force: true }));
	return {
		root,
		binary,
		options: { workspaceRoot: root, binary },
		linter: new Linter({ cwd: root }),
		// Writes a source file and the analysis of it.
		source(name: string, text: string, findings: unknown[] = [], problems: string[] = []) {
			writeFileSync(path.join(root, name), text);
			documents[path.join(root, name)] = { problems, sourceDigest: digestOf(text), findings };
			write();
			return name;
		},
		requests(method: string) {
			const log = path.join(root, "fake-lintai.log");
			const lines = existsSync(log) ? readFileSync(log, "utf8").trim().split("\n") : [];
			return lines.filter((line) => JSON.parse(line).method === method).length;
		},
	};
}

test("an infrastructure failure throws from capture", () => {
	const session = createLintaiSession({ binary: "/absent/lintai" });
	assert.throws(() => session.capture(), /lintai serve \(\/absent\/lintai\) failed/);
	session.dispose();
	session.dispose();
	assert.throws(() => session.capture(), /disposed/);
});

test("a listing failure reaches ESLint configuration even with a rule override", (t) => {
	const space = workspace(t, { listingFailure: { status: 3, stderr: "original build error\n" } });
	const text = "export const a = 1;\n";
	const file = space.source("src/a.js", text);
	for (const override of [false, true]) {
		assert.throws(
			() => {
				const plugin = createLintaiPlugin(space.options);
				try {
					space.linter.verify(
						text,
						[
							{ files: ["**/*.js"], ...plugin.configs.all },
							...(override
								? [{ files: ["src/*.js"], rules: { "lintai/arch.a": "error" as const } }]
								: []),
						],
						{ filename: file },
					);
				} finally {
					plugin.dispose();
				}
			},
			(error: Error) =>
				error instanceof RuleListingError && /status 3: original build error/.test(error.message),
		);
	}
	assert.equal(space.requests("diagnostics/document"), 0);
});

test("a live plugin reports a server failure on each ESLint visit", (t) => {
	const space = workspace(t, { protocolVersion: 99 });
	const text = "export const a = 1;\n";
	const file = space.source("src/a.js", text);
	const plugin = createLintaiPlugin(space.options);
	t.after(() => plugin.dispose());
	const verify = () =>
		space.linter.verify(text, [{ files: ["**/*.js"], ...plugin.configs.all }], { filename: file });
	for (let visit = 0; visit < 2; visit++) {
		const messages = verify();
		assert.ok(
			messages.some((message) => /incompatible lintai serve protocol/.test(message.message)),
		);
		assert.ok(messages.every((message) => message.ruleId === "lintai/analysis"));
	}
});

test("ESLint receives current analysis errors and restart guidance after an incomplete listing", (t) => {
	const space = workspace(t, {
		listing: {
			rules: [listed("arch.a")],
			errors: [{ path: "bad.ts", message: "stale listing error" }],
		},
	});
	const text = "// header\nexport const a = 1;\n";
	const file = space.source("src/a.js", text, [finding("arch.a")], ["current load error"]);
	const plugin = createLintaiPlugin(space.options);
	t.after(() => plugin.dispose());
	const lint = () =>
		space.linter.verify(text, [{ files: ["**/*.js"], ...plugin.configs.all }], { filename: file });
	const first = lint();
	assert.equal(first.filter((item) => item.message.includes("current load error")).length, 1);
	assert.ok(first.some((item) => item.ruleId === "lintai/arch.a"));
	assert.ok(
		first.some((item) => /registration was incomplete.*restart the linter/.test(item.message)),
	);
	assert.ok(first.every((item) => !item.message.includes("stale listing error")));

	space.source("src/a.js", text, [finding("arch.a"), finding("arch.recovered")]);
	const repaired = lint();
	assert.ok(repaired.every((item) => !/stale listing error|current load error/.test(item.message)));
	assert.ok(
		repaired.some(
			(item) =>
				item.ruleId === "lintai/analysis" &&
				/arch.recovered.*restart the linter/.test(item.message),
		),
	);
});

test("ESLint resolves lintai/<id>, applies its levels and overrides and honors inline disables", (t) => {
	const space = workspace(t, {
		listing: {
			rules: [listed("arch.b", "warning"), listed("arch.a"), listed("no-ambient-in-pure-phase")],
			errors: [],
		},
	});
	const plugin = createLintaiPlugin(space.options);
	t.after(() => plugin.dispose());
	// The plugin keeps its authoring rules when a pack rule has the same name.
	assert.deepEqual(Object.keys(plugin.rules), ["arch.a", "arch.b", "analysis", ...authoringNames]);
	assert.equal(
		plugin.rules["no-ambient-in-pure-phase"],
		authoringRules["no-ambient-in-pure-phase"],
	);
	assert.deepEqual(plugin.configs.all.rules, {
		"lintai/analysis": "error",
		"lintai/arch.a": "error",
		"lintai/arch.b": "warn",
	});
	assert.equal(plugin.configs.all.plugins.lintai, plugin);
	assert.deepEqual(
		Object.keys(plugin.configs.authoring.rules),
		authoringNames.map((name) => `lintai/${name}`),
	);

	const body = "export const b = 2;\n";
	const findings = [finding("arch.a"), finding("arch.b")];
	for (const [file, text] of [
		["plain", `// header\n${body}`],
		["off", `// header\n${body}`],
		["inline", `/* eslint-disable lintai/arch.a */\n${body}`],
	]) {
		space.source(`src/${file}.js`, text, findings);
	}
	const lint = (file: string) =>
		space.linter
			.verify(
				readFileSync(path.join(space.root, file), "utf8"),
				[
					{ files: ["**/*.js"], ...plugin.configs.all },
					{ files: ["src/off.js"], rules: { "lintai/arch.b": "off" } },
				],
				{ filename: file },
			)
			.map(({ ruleId, severity }) => `${ruleId}:${severity}`);
	// Analysis reports the authoring-name collision on every file.
	assert.deepEqual(lint("src/plain.js"), [
		"lintai/analysis:2",
		"lintai/arch.a:2",
		"lintai/arch.b:1",
	]);
	assert.deepEqual(lint("src/off.js"), ["lintai/analysis:2", "lintai/arch.a:2"]);
	assert.deepEqual(lint("src/inline.js"), ["lintai/analysis:2", "lintai/arch.b:1"]);
});

test("createCLILintaiPlugin analyzes the workspace once, whatever operation it is given", (t) => {
	const space = workspace(t, {
		listing: { rules: [listed("arch.a")], errors: [] },
		workspace: { problems: [], physicalRoot: "", rules: [listed("arch.a")], files: [] },
	});
	const plugin = createCLILintaiPlugin({ ...space.options, operation: "live" });
	t.after(() => plugin.dispose());
	for (const name of ["a", "b", "c"]) {
		const file = space.source(`src/${name}.js`, "export const a = 1;\n");
		space.linter.verify("export const a = 1;\n", [{ files: ["**/*.js"], ...plugin.configs.all }], {
			filename: file,
		});
	}
	assert.equal(space.requests("diagnostics/workspace"), 1);
	assert.equal(space.requests("diagnostics/document"), 0);
});

test("a repaired partial capture needs a new plugin before ESLint can configure its rule", (t) => {
	const text = "// header\nexport const a = 1;\n";
	const space = workspace(t, {});
	const file = space.source("src/a.js", text);
	const setCapture = (problems: string[], rules: { id: string; severity: string }[]) => {
		writeFileSync(
			path.join(space.root, "fake-lintai.json"),
			JSON.stringify({
				workspace: { problems, physicalRoot: space.root, rules, files: [] },
			}),
		);
	};
	setCapture(["current load error"], [{ id: "arch.a", severity: "error" }]);
	const session = createLintaiSession(space.options);
	t.after(() => session.dispose());
	const capture = session.capture();
	const plugin = createCapturedLintaiPlugin(capture);
	const lint = (configured: typeof plugin) =>
		space.linter.verify(
			text,
			[
				{ files: ["**/*.js"], ...configured.configs.all },
				{ files: ["src/*.js"], rules: { "lintai/arch.recovered": "error" } },
			],
			{ filename: file },
		);
	assert.match(capture.problems.join(), /current load error/);
	assert.throws(() => lint(plugin), /arch\.recovered/);

	setCapture(
		[],
		[
			{ id: "arch.a", severity: "error" },
			{ id: "arch.recovered", severity: "error" },
		],
	);
	const repaired = createCapturedLintaiPlugin(session.capture());
	assert.deepEqual(lint(repaired), []);
	assert.throws(() => lint(plugin), /arch\.recovered/);
});

test("a captured plugin loads in a configuration that names a rule with no findings and a rule set to off", (t) => {
	const text = "// header\nexport const b = 2;\n";
	const space = workspace(t, {});
	const file = space.source("src/a.js", text);
	const rules = ["arch.a", "arch.quiet", "arch.off"].map((id, index) => ({
		id,
		severity: ["error", "warning", "off"][index],
	}));
	writeFileSync(
		path.join(space.root, "fake-lintai.json"),
		JSON.stringify({
			workspace: {
				problems: [],
				physicalRoot: space.root,
				rules,
				files: [{ file, sourceDigest: digestOf(text), findings: [finding("arch.a")] }],
			},
		}),
	);
	const session = createLintaiSession(space.options);
	const capture = session.capture();
	session.dispose();
	rmSync(space.binary);
	const plugin = createCapturedLintaiPlugin(capture);
	assert.deepEqual(plugin.configs.all.rules, {
		"lintai/analysis": "error",
		"lintai/arch.a": "error",
		"lintai/arch.off": "off",
		"lintai/arch.quiet": "warn",
	});
	// ESLint throws for a rule that the plugin does not register.
	const named = Object.fromEntries(rules.map((rule) => [`lintai/${rule.id}`, "error"] as const));
	const messages = space.linter.verify(
		text,
		[{ files: ["**/*.js"], plugins: { lintai: plugin }, rules: named }],
		{ filename: file },
	);
	assert.deepEqual(
		messages.map((message) => message.ruleId),
		["lintai/arch.a"],
	);
});

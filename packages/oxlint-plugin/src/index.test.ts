import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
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
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import path from "node:path";
import test, { type TestContext } from "node:test";
import { rules as authoringRules } from "@lintai/authoring-rules";
import {
	createCLILintaiPlugin,
	createCapturedLintaiPlugin,
	createLintaiPlugin,
	createLintaiSession,
} from "./index.js";

// The registry, routing and hint semantics are tested once, in @lintai/client.
// These tests cover what Oxlint adds: its plugin object, and how its
// configuration resolves, overrides, disables and orders the rules.
const fakeLintai = new URL("../../../testdata/fake-lintai/lintai.mjs", import.meta.url).href;
const pluginUrl = new URL("./index.js", import.meta.url).href;
const oxlintBin = path.join(
	path.dirname(createRequire(import.meta.url).resolve("oxlint/package.json")),
	"bin",
	"oxlint",
);
const authoringNames = Object.keys(authoringRules);
const listed = (id: string, severity = "error") => ({ id, path: `${id}.ts`, severity });
const finding = (ruleId: string) => ({
	ruleId,
	assertionId: "violation",
	kind: "architecture_violation",
	severity: "error",
	message: ruleId,
	range: [2, 1, 2, 7],
});
const digestOf = (text: string) => createHash("sha256").update(text).digest("hex");

// A temporary workspace whose fake lintai answers from fake-lintai.json.
function workspace(t: TestContext, config: Record<string, unknown>) {
	const root = realpathSync.native(mkdtempSync(path.join(tmpdir(), "lintai-oxlint-")));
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
		// Writes a source file and the analysis of it.
		source(name: string, text: string, findings: unknown[] = []) {
			writeFileSync(path.join(root, name), text);
			documents[path.join(root, name)] = { problems: [], sourceDigest: digestOf(text), findings };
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

test("disabled integration supports authoring without a binary", () => {
	const plugin = createLintaiPlugin({
		enabled: false,
		workspaceRoot: "/absent/workspace",
		binary: "/absent/lintai",
	});
	assert.deepEqual(plugin.configs.all.rules, { "lintai/analysis": "off" });
	assert.equal(plugin.configs.authoring.rules["lintai/no-top-level-node-imports"], "error");
	plugin.dispose();
	plugin.dispose();
});

test("a session capture with an unavailable binary throws an infrastructure error", () => {
	const session = createLintaiSession({ binary: "/absent/lintai" });
	try {
		assert.throws(() => session.capture(), /lintai serve \(\/absent\/lintai\) failed/);
	} finally {
		session.dispose();
	}
});

test("the plugin object has no plugins entry, and the CLI and captured plugins wrap it", (t) => {
	const space = workspace(t, {
		listing: {
			rules: [listed("arch.b", "warning"), listed("arch.a"), listed("no-top-level-node-imports")],
			errors: [],
		},
		workspace: { problems: [], physicalRoot: "", rules: [listed("arch.q", "off")], files: [] },
	});
	const plugin = createLintaiPlugin(space.options);
	t.after(() => plugin.dispose());
	assert.deepEqual(Object.keys(plugin.rules), ["arch.a", "arch.b", "analysis", ...authoringNames]);
	// The plugin keeps its authoring rules when a pack rule has the same name.
	assert.equal(
		plugin.rules["no-top-level-node-imports"],
		authoringRules["no-top-level-node-imports"],
	);
	assert.deepEqual(plugin.configs.all.rules, {
		"lintai/analysis": "error",
		"lintai/arch.a": "error",
		"lintai/arch.b": "warn",
	});
	assert.ok(!("plugins" in plugin.configs.all));

	// createCLILintaiPlugin analyzes the workspace once, whatever operation it is given.
	const cli = createCLILintaiPlugin({ ...space.options, operation: "live" });
	t.after(() => cli.dispose());
	const context = (file: string) => ({
		physicalFilename: file,
		sourceCode: { text: "", hasBOM: false },
		report() {},
	});
	for (const name of ["a", "b"]) {
		const file = path.join(space.root, space.source(`src/${name}.js`, ""));
		(cli.rules.analysis.create(context(file) as never) as { Program(): void }).Program();
	}
	assert.equal(space.requests("diagnostics/workspace"), 1);
	assert.equal(space.requests("diagnostics/document"), 0);

	// A captured plugin registers every rule of its capture.
	const session = createLintaiSession(space.options);
	const capture = session.capture();
	session.dispose();
	assert.deepEqual(createCapturedLintaiPlugin(capture).configs.all.rules, {
		"lintai/analysis": "error",
		"lintai/arch.q": "off",
	});
});

// Runs the installed Oxlint on files of a workspace. It loads the plugin module as a JS plugin.
function oxlint(space: ReturnType<typeof workspace>, config: object, files: string[]) {
	writeFileSync(
		path.join(space.root, "lintai.oxlint.mjs"),
		`import { createLintaiPlugin } from ${JSON.stringify(pluginUrl)};
export default createLintaiPlugin({ workspaceRoot: import.meta.dirname, binary: ${JSON.stringify(space.binary)} });
`,
	);
	writeFileSync(
		path.join(space.root, "oxlint.json"),
		JSON.stringify({
			plugins: [],
			categories: { correctness: "off" },
			jsPlugins: ["./lintai.oxlint.mjs"],
			...config,
		}),
	);
	const run = spawnSync(
		process.execPath,
		[oxlintBin, "-c", "oxlint.json", "--format", "json", ...files],
		{ cwd: space.root, encoding: "utf8", timeout: 120_000 },
	);
	assert.ok([0, 1].includes(run.status ?? -1), `oxlint exited ${run.status}\n${run.stderr}`);
	const { diagnostics } = JSON.parse(run.stdout) as {
		diagnostics: { code: string; severity: string; filename: string }[];
	};
	return (file: string) =>
		diagnostics
			.filter((item) => item.filename.endsWith(file))
			.map(({ code, severity }) => `${code}:${severity}`);
}

test("Oxlint resolves lintai/<id>, applies levels, overrides and inline disables, and keeps lintai's order", (t) => {
	const space = workspace(t, {
		listing: {
			rules: [listed("arch.a"), listed("arch.b", "warning"), listed("arch/no-foo")],
			errors: [],
		},
	});
	// lintai returns the findings of arch.b before those of arch.a, and Oxlint
	// runs arch.a first. A file's diagnostics must follow lintai's order.
	const findings = [finding("arch.b"), finding("arch/no-foo"), finding("arch.a")];
	const body = "export const b = 2;\n";
	space.source("src/plain.js", `// header\n${body}`, findings);
	space.source("src/off.js", `// header\n${body}`, findings);
	space.source("src/inline.js", `// oxlint-disable-next-line lintai/arch.a\n${body}`, findings);
	space.source("src/slash.js", `// eslint-disable-next-line lintai/arch/no-foo\n${body}`, findings);
	const plugin = createLintaiPlugin(space.options);
	const levels = plugin.configs.all.rules;
	plugin.dispose();
	const at = oxlint(
		space,
		{
			rules: { ...levels, "lintai/arch/no-foo": "warn" },
			overrides: [{ files: ["src/off.js"], rules: { "lintai/arch.b": "off" } }],
		},
		["src/plain.js", "src/off.js", "src/inline.js", "src/slash.js"],
	);
	assert.deepEqual(at("src/plain.js"), [
		"lintai(arch.b):warning",
		"lintai(arch/no-foo):warning",
		"lintai(arch.a):error",
	]);
	assert.deepEqual(at("src/off.js"), ["lintai(arch/no-foo):warning", "lintai(arch.a):error"]);
	assert.deepEqual(at("src/inline.js"), ["lintai(arch.b):warning", "lintai(arch/no-foo):warning"]);
	assert.deepEqual(at("src/slash.js"), ["lintai(arch.b):warning", "lintai(arch.a):error"]);
	assert.equal(space.requests("diagnostics/document"), 4, "one request for each file");
});

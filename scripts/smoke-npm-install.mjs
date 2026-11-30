import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, realpathSync } from "node:fs";
import fs from "node:fs/promises";
import { createRequire } from "node:module";
import path from "node:path";
import { pathToFileURL } from "node:url";
import {
	assertStopped,
	cloneWorkspace,
	encodedSources,
	hostAnalysis,
	hostEnv,
	hostLateRule,
	hostRules,
	installed,
	largeResult,
	progress,
	trackServer,
} from "./smoke-host.mjs";

import { packConsumer } from "./smoke-pack.mjs";

// The ESLint under test is an npm spec. The primary leg runs ESLint 10. The
// Node 22 leg of CI sets exactly LINTAI_SMOKE_ESLINT=eslint@^9.0.0 and must
// install ESLint 9.
const eslintSpec = process.env.LINTAI_SMOKE_ESLINT || "eslint@^10.15.0";
assert.ok(
	eslintSpec.startsWith("eslint@"),
	`LINTAI_SMOKE_ESLINT must be an npm spec such as eslint@^9.0.0, got ${eslintSpec}`,
);

const repoDir = await packConsumer("npm-smoke", [
	{ name: "@lintai/cli", dir: "packages/lintai" },
	{ name: "@lintai/sdk", dir: "packages/sdk" },
	{ name: "@lintai/client", dir: "packages/client" },
	{ name: "@lintai/eslint-plugin", dir: "packages/eslint-plugin" },
	{ name: "@lintai/authoring-rules", dir: "packages/authoring-rules" },
]);
execFileSync(
	"pnpm",
	[
		"add",
		"-D",
		"@lintai/cli",
		"@lintai/sdk",
		"@lintai/eslint-plugin",
		eslintSpec,
		"@typescript-eslint/parser@^8.73.0",
		"typescript@^5.7.0",
	],
	{
		cwd: repoDir,
		stdio: "inherit",
	},
);

const eslintVersion = JSON.parse(
	await fs.readFile(path.join(repoDir, "node_modules/eslint/package.json"), "utf8"),
).version;
const step = progress("smoke:npm");
console.log(`smoke:npm runs eslint ${eslintVersion} (${eslintSpec}) on node ${process.version}`);
if (eslintSpec === "eslint@^9.0.0") {
	assert.equal(eslintVersion.split(".")[0], "9", `${eslintSpec} installed ${eslintVersion}`);
}

// A fresh checkout has no pack. Loading the host configuration builds it.
assert.ok(!existsSync(path.join(repoDir, ".lintai")), "expected a fresh checkout");
const observed = await trackServer(repoDir, "eslint.config.mjs");
const readRequests = observed.requests;
const eslintArgs = ["--no-cache", "-f", "json"];
function lint(file) {
	const result = installed(repoDir, "eslint", [...eslintArgs, file], {
		env: hostEnv({ LINTAI_HOST_OPERATION: "invocation" }),
	});
	assert.equal(result.status, 1, result.stderr);
	return JSON.parse(result.stdout).flatMap((group) => group.messages);
}
const findings = lint("src");
assert.deepEqual(
	findings.map(({ ruleId, severity, line, column }) => [ruleId, severity, line, column]),
	[
		["lintai/arch.actions-return-action-result", 1, 7, 1],
		["lintai/arch.no-async", 2, 1, 1],
	],
);
assert.match(findings[0].message, /\[arch.actions-return-action-result\/violation\] legacySave/);
assert.match(findings[1].message, /\[arch.no-async\/violation\] example/);
assert.ok(
	existsSync(path.join(repoDir, ".lintai/rules.json")),
	"loading the configuration should build the pack",
);
const requests = await readRequests();
assert.deepEqual(
	requests.filter((row) => row.method.startsWith("diagnostics/")).map((row) => row.method),
	["diagnostics/workspace"],
);
assert.deepEqual(await observed.launches(), ["rules", "serve"]);
await assertStopped(requests[0].pid);
step("a fresh checkout builds the pack and lints");

// The command rebuilds a missing pack too.
await fs.rm(path.join(repoDir, ".lintai"), { recursive: true });
const cli = installed(repoDir, "lintai", ["check", "--json"]);
assert.equal(
	cli.status,
	1,
	`expected lintai CLI to exit with diagnostics, got ${cli.status}\n${cli.stderr}`,
);
const cliDiagnostics = JSON.parse(cli.stdout);
assert.deepEqual(
	cliDiagnostics.map((diagnostic) => [
		diagnostic.rule_id,
		diagnostic.source_location?.file,
		diagnostic.source_location?.startLine,
	]),
	[
		["arch.actions-return-action-result", "src/actions/save.ts", 7],
		["arch.no-async", "src/disabled.ts", 2],
		["arch.no-async", "src/example.ts", 1],
		["arch.no-async", "src/legacy.ts", 1],
	],
);
// The structural type rule reports the action that does not return
// Promise<ActionResult<T>> and accepts the one that does.
assert.equal(
	cliDiagnostics[0].message,
	"legacySave must return Promise<ActionResult<T>>, but returns Promise<number>",
);
// Spec §4.4: function anchors cover the declared source range, including modifiers.
function sourceRange(location) {
	return [location.startLine, location.startColumn, location.endLine, location.endColumn];
}
assert.deepEqual(sourceRange(cliDiagnostics[0].source_location), [7, 1, 9, 2]);
assert.deepEqual(sourceRange(cliDiagnostics[2].source_location), [1, 1, 3, 2]);

const facts = spawnSync(
	"pnpm",
	["exec", "lintai", "facts", "--workspace-root", ".", "--relation", "ts.module"],
	{
		cwd: repoDir,
		encoding: "utf8",
	},
);
assert.equal(
	facts.status,
	0,
	`expected lintai facts to succeed through the launcher, got ${facts.status}\n${facts.stderr}`,
);
// Spec §3.4: TypeScript module IDs contain the module kind and canonical file identity.
assert.ok(facts.stdout.includes(`ts.module("ts:module:src/example.ts").`), facts.stdout);

const schema = spawnSync("pnpm", ["exec", "lintai", "schema"], { cwd: repoDir, encoding: "utf8" });
assert.equal(
	schema.status,
	0,
	`expected lintai schema to succeed, got ${schema.status}\n${schema.stderr}`,
);
assert.ok(
	schema.stdout.includes("Decl config_adjusted("),
	"expected the schema to declare config_adjusted",
);

const walked = spawnSync(
	"pnpm",
	[
		"exec",
		"lintai",
		"facts",
		"--workspace-root",
		".",
		"--files",
		"walk",
		"--exclude",
		"lintai-rules/**",
		"--relation",
		"ts.module",
	],
	{ cwd: repoDir, encoding: "utf8" },
);
assert.equal(
	walked.status,
	0,
	`expected lintai facts --files walk to succeed, got ${walked.status}\n${walked.stderr}`,
);
assert.equal(
	walked.stdout.trim(),
	[
		`ts.module("ts:module:src/actions/save.ts").`,
		`ts.module("ts:module:src/core/result.ts").`,
		`ts.module("ts:module:src/disabled.ts").`,
		`ts.module("ts:module:src/example.ts").`,
		`ts.module("ts:module:src/legacy.ts").`,
	].join("\n"),
);
step("lintai check, facts and schema");

// A packed native binary runs with no Node on PATH. It checks an approved pack,
// and in unlocked mode it rebuilds the pack after a rule edit.
const requireFromConsumer = createRequire(path.join(repoDir, "package.json"));
const load = async (name) => import(pathToFileURL(requireFromConsumer.resolve(name)).href);
const { resolveNativeBinary } = await load("@lintai/cli");
const lock = installed(repoDir, "lintai", ["lock"]);
assert.equal(lock.status, 0, lock.stderr);
const findingsOf = (entries) =>
	entries.map(({ rule_id, assertion_id, severity, message, source_location }) => [
		rule_id,
		assertion_id,
		severity,
		message,
		source_location,
	]);
const noNode = (...args) =>
	spawnSync(resolveNativeBinary(), ["check", "--json", ...args], {
		cwd: repoDir,
		env: { ...process.env, PATH: "" },
		encoding: "utf8",
	});
const locked = () => noNode("--rules-lock", "lintai-rules.lock.json");
const approved = locked();
assert.equal(approved.status, 1, approved.stderr);
assert.deepEqual(findingsOf(JSON.parse(approved.stdout)), findingsOf(cliDiagnostics));

const rulePath = path.join(repoDir, "lintai-rules/no-async.ts");
const ruleText = await fs.readFile(rulePath, "utf8");
const packPath = path.join(repoDir, ".lintai/rules.json");
const packDigest = async () =>
	createHash("sha256")
		.update(await fs.readFile(packPath))
		.digest("hex");
const approvedPack = await packDigest();
const editedRule = ruleText.replace("must not be async", "must not be async (edited)");
const messagesOf = (result) =>
	JSON.parse(result.stdout)
		.filter((item) => item.rule_id === "arch.no-async")
		.map((item) => item.message);
await fs.writeFile(rulePath, editedRule);
// A locked check keeps running the approved pack, and builds nothing.
const lockedAfterEdit = locked();
assert.equal(lockedAfterEdit.status, 1, lockedAfterEdit.stderr);
assert.deepEqual(findingsOf(JSON.parse(lockedAfterEdit.stdout)), findingsOf(cliDiagnostics));
assert.equal(await packDigest(), approvedPack);
// An unlocked check rebuilds the pack before it analyzes.
const unlocked = noNode();
assert.equal(unlocked.status, 1, unlocked.stderr);
assert.notEqual(await packDigest(), approvedPack);
assert.equal(messagesOf(unlocked).length, 3);
assert.ok(
	messagesOf(unlocked).every((message) => message.endsWith("must not be async (edited)")),
	messagesOf(unlocked).join("\n"),
);
// The approval no longer matches the pack, and a locked check rejects it
// before any rule runs.
const rejected = locked();
assert.equal(rejected.status, 3, rejected.stdout);
assert.deepEqual(
	[...new Set(JSON.parse(rejected.stdout).map((item) => item.rule_id))],
	["rules-lock"],
);
// The build is deterministic: the original source gives the approved pack again.
await fs.writeFile(rulePath, ruleText);
assert.equal(noNode().status, 1);
assert.equal(await packDigest(), approvedPack);
assert.equal(locked().status, 1);
// A locked check builds no missing pack. It rejects the project.
const approvedBytes = await fs.readFile(packPath);
await fs.rm(packPath);
assert.equal(locked().status, 3);
assert.ok(!existsSync(packPath), "a locked check must not build the pack");
await fs.writeFile(packPath, approvedBytes);
assert.equal(locked().status, 1);
step("locked and unlocked checks with no Node on PATH");

await encodedSources(repoDir, (file) => lint(file).map((item) => item.message), "eslint");
await largeResult(repoDir, (file) => lint(file).map((item) => item.message));
step("encoded and large host results");

// Both hosts run the same scenarios on small workspaces that share this install.
const eslintHost = {
	name: "eslint",
	entries: ["src", "lintai-rules", "lintai.toml", "package.json"],
	module: await load("@lintai/eslint-plugin"),
	disable: (id) => `// eslint-disable-next-line lintai/${id}`,
	unknownRule: (id) => new RegExp(`Could not find "${id}" in plugin "lintai"`),
	async configure(dir, { binary, operation, overrides }) {
		const factory = operation === "invocation" ? "createCLILintaiPlugin" : "createLintaiPlugin";
		const options = `workspaceRoot: import.meta.dirname${binary ? `, binary: ${JSON.stringify(binary)}` : ""}`;
		await fs.writeFile(
			path.join(dir, "eslint.config.mjs"),
			[
				`import { ${factory} } from "@lintai/eslint-plugin";`,
				'import tsParser from "@typescript-eslint/parser";',
				"",
				`const lintai = ${factory}({ ${options} });`,
				"",
				"export default [",
				'\t{ files: ["src/**/*.ts"], languageOptions: { parser: tsParser }, ...lintai.configs.all },',
				`\t...${JSON.stringify(overrides)},`,
				"];",
				"",
			].join("\n"),
		);
	},
	async configureCaptured(dir, { binary, rules }) {
		await fs.writeFile(
			path.join(dir, "eslint.config.mjs"),
			[
				'import { rmSync } from "node:fs";',
				'import { createCapturedLintaiPlugin, createLintaiSession } from "@lintai/eslint-plugin";',
				'import tsParser from "@typescript-eslint/parser";',
				"",
				`const session = createLintaiSession({ workspaceRoot: import.meta.dirname, binary: ${JSON.stringify(binary)} });`,
				"const capture = session.capture();",
				"session.dispose();",
				`rmSync(${JSON.stringify(binary)});`,
				"const lintai = createCapturedLintaiPlugin(capture);",
				"",
				"export default [",
				"\t{",
				'\t\tfiles: ["src/**/*.ts"],',
				"\t\tlanguageOptions: { parser: tsParser },",
				"\t\t...lintai.configs.all,",
				`\t\trules: { ...lintai.configs.all.rules, ...${JSON.stringify(rules)} },`,
				"\t},",
				"];",
				"",
			].join("\n"),
		);
	},
	lint(dir, files, env = {}) {
		const result = installed(dir, "eslint", [...eslintArgs, ...files], { env: hostEnv(env) });
		const root = realpathSync(dir);
		let messages = [];
		try {
			// ESLint reports its own findings, such as an unused disable comment,
			// without a rule. Only a fatal one, such as a parse error, matters here.
			messages = JSON.parse(result.stdout).flatMap((group) =>
				group.messages
					.filter((item) => item.ruleId !== null || item.fatal)
					.map((item) => ({
						file: path.relative(root, group.filePath),
						rule: item.ruleId ?? "(fatal)",
						severity: item.severity === 2 ? "error" : "warning",
						line: item.line,
						message: item.message,
					})),
			);
		} catch {
			// The caller checks the status and the output.
		}
		return { status: result.status, stdout: result.stdout, stderr: result.stderr, messages };
	},
};

// lintai serve also rebuilds a stale pack with no Node on PATH. The wrapper
// starts the native binary with an empty PATH.
{
	const wrapper = path.join(repoDir, "no-node-lintai.sh");
	await fs.writeFile(wrapper, `#!/bin/sh\nPATH= exec '${resolveNativeBinary()}' "$@"\n`, {
		mode: 0o755,
	});
	await fs.writeFile(rulePath, editedRule);
	const noNodeSession = eslintHost.module.createLintaiSession({
		workspaceRoot: repoDir,
		binary: wrapper,
	});
	try {
		const edited = noNodeSession
			.capture()
			.files.flatMap((file) => file.findings)
			.filter((item) => item.ruleId === "arch.no-async")
			.map((item) => item.message);
		assert.equal(edited.length, 3);
		assert.ok(
			edited.every((message) => message.endsWith("must not be async (edited)")),
			edited.join("\n"),
		);
	} finally {
		noNodeSession.dispose();
		await fs.writeFile(rulePath, ruleText);
	}
}
step("lintai serve rebuilds with no Node on PATH");

await hostRules(repoDir, eslintHost);
step("host rules, overrides, inline disables and captured plugin");
{
	const dir = await cloneWorkspace(repoDir, "host-listing-failure", eslintHost.entries);
	await fs.writeFile(path.join(dir, "lintai.toml"), "[workspace\n");
	for (const operation of ["live", "invocation"]) {
		await eslintHost.configure(dir, {
			operation,
			overrides: [{ files: ["src/example.ts"], rules: { "lintai/arch.no-async": "warn" } }],
		});
		const failed = eslintHost.lint(dir, ["src/example.ts"]);
		assert.equal(failed.status, 2, failed.stdout + failed.stderr);
		assert.match(failed.stderr, /lintai rules.*config/is);
		assert.doesNotMatch(failed.stderr, /Could not find .* in plugin/);
	}
}
step("listing failure with an explicit rule override");
await hostLateRule(repoDir, eslintHost);
step("a rule added after plugin creation");
await hostAnalysis(repoDir, eslintHost);
step("analysis problems with every rule off");

// A disable comment for lintai/<id> hides no analysis failure, not even in its
// own file, and a disable of lintai/analysis in one file leaves every other
// file's report alone. A host visit through a source-directory link finds the
// linked document.
{
	const configPath = path.join(repoDir, "lintai.toml");
	const eslintPath = path.join(repoDir, "eslint.config.mjs");
	const configText = await fs.readFile(configPath, "utf8");
	const eslintText = await fs.readFile(eslintPath, "utf8");
	const idOffPath = path.join(repoDir, "src/local-id-off.ts");
	const analysisOffPath = path.join(repoDir, "src/local-analysis-off.ts");
	const brokenPath = path.join(repoDir, "lintai-rules/broken.ts");
	const alias = path.join(repoDir, "alias");
	try {
		await fs.writeFile(
			idOffPath,
			"/* eslint-disable lintai/arch.no-async */\nexport const off = 1;\n",
		);
		await fs.writeFile(
			analysisOffPath,
			"/* eslint-disable lintai/analysis */\nexport const off = 1;\n",
		);
		await fs.writeFile(brokenPath, "throw new Error('invocation problem');");
		await fs.writeFile(
			configPath,
			configText.replace("entries = [", 'entries = ["lintai-rules/broken.ts", '),
		);
		const failed = installed(
			repoDir,
			"eslint",
			[...eslintArgs, "src/local-id-off.ts", "src/local-analysis-off.ts", "src/core/result.ts"],
			{ env: hostEnv({ LINTAI_HOST_OPERATION: "invocation" }) },
		);
		assert.equal(failed.status, 1, failed.stdout);
		const reports = JSON.parse(failed.stdout);
		const reported = (file) =>
			reports
				.find((report) => report.filePath.endsWith(file))
				.messages.map((item) => `${item.ruleId} ${item.message}`)
				.join("\n");
		assert.match(reported("src/core/result.ts"), /lintai\/analysis .*invocation problem/);
		assert.match(reported("src/local-id-off.ts"), /lintai\/analysis .*invocation problem/);
		assert.equal(reported("src/local-analysis-off.ts"), "");
		await fs.rm(brokenPath);
		await fs.writeFile(configPath, configText);
		await fs.rm(idOffPath);
		await fs.rm(analysisOffPath);

		await fs.symlink("src", alias);
		await fs.writeFile(
			configPath,
			`${configText}\n[workspace]\nsources = ["alias/example.ts"]\nexclude = ["src/**"]\n`,
		);
		await fs.writeFile(eslintPath, eslintText.replace('"src/**/*.ts"', '"{src,alias}/**/*.ts"'));
		for (const operation of ["live", "invocation"]) {
			const aliased = installed(repoDir, "eslint", [...eslintArgs, "alias/example.ts"], {
				env: hostEnv({ LINTAI_HOST_OPERATION: operation }),
			});
			assert.equal(aliased.status, 1, `${operation}: ${aliased.stdout}${aliased.stderr}`);
			assert.match(aliased.stdout, /\[arch.no-async\/violation\] example/);
		}
	} finally {
		await fs.rm(idOffPath, { force: true });
		await fs.rm(analysisOffPath, { force: true });
		await fs.rm(brokenPath, { force: true });
		await fs.rm(alias, { force: true });
		await fs.writeFile(configPath, configText);
		await fs.writeFile(eslintPath, eslintText);
	}
}
step("file-local disables and source links");

const {
	createCLILintaiPlugin,
	createCapturedLintaiPlugin,
	createLintaiPlugin,
	createLintaiSession,
} = eslintHost.module;
const { Linter } = await load("eslint");
const linter = new Linter({ cwd: repoDir });
const filename = "src/example.ts";
const sourcePath = path.join(repoDir, filename);
const original = await fs.readFile(sourcePath, "utf8");
const edited = original.replace("async function", "function");
const display = (capture, text, name = filename, cwdLinter = linter) =>
	cwdLinter.verify(
		text,
		[{ files: ["**/*.ts"], ...createCapturedLintaiPlugin(capture).configs.all }],
		{ filename: name },
	);
const messages = (items) => items.map((item) => item.message).join("\n");
const ruleIdsOf = (items) => items.map((item) => item.ruleId).sort();
const reportedBy = (items, rule) => messages(items.filter((item) => item.ruleId === rule));
const analyses = async () =>
	(await readRequests()).filter((row) => row.method.startsWith("diagnostics/")).length;
const config = path.join(repoDir, "lintai.toml");
const configText = await fs.readFile(config, "utf8");
const session = createLintaiSession({
	workspaceRoot: repoDir,
	binary: path.join(repoDir, "observe-serve.mjs"),
});
const otherDir = await fs.mkdtemp(path.join(path.dirname(repoDir), "lintai-other-"));
const otherFile = path.join(otherDir, "other.ts");
const otherSource = "export const other = 1;\n";
await fs.writeFile(otherFile, otherSource);
const boundRoot = await fs.realpath(repoDir);
function assertRawProblem(cause) {
	for (const operation of ["live", "invocation"]) {
		const plugin = createLintaiPlugin({
			workspaceRoot: repoDir,
			binary: path.join(repoDir, "observe-serve.mjs"),
			operation,
		});
		try {
			const outer = new Linter({ cwd: path.dirname(repoDir) });
			for (const [file, text] of [
				[sourcePath, original],
				[otherFile, otherSource],
			]) {
				const result = outer.verify(text, [{ files: ["**/*.ts"], ...plugin.configs.all }], {
					filename: file,
				});
				assert.ok(
					result.some(
						(item) =>
							item.ruleId === "lintai/analysis" &&
							item.message.includes(boundRoot) &&
							item.message.includes(cause),
					),
					messages(result),
				);
			}
		} finally {
			plugin.dispose();
		}
	}
}
try {
	await fs.writeFile(
		path.join(repoDir, "lintai-rules/broken.ts"),
		"throw new Error('capture problem');",
	);
	await fs.writeFile(
		config,
		configText.replace("entries = [", 'entries = ["lintai-rules/broken.ts", '),
	);
	const outer = new Linter({ cwd: path.dirname(repoDir) });
	const failed = session.capture();
	// The capture has its problems before any file visits it, and each detached
	// visit shows them under lintai/analysis, also for a file that the capture
	// does not list.
	assert.match(failed.problems.join(" "), /capture problem/);
	const unlisted = display(failed, otherSource, otherFile, outer);
	assert.deepEqual(ruleIdsOf(unlisted), ["lintai/analysis"]);
	assert.match(messages(unlisted), /capture problem/);
	// The edited buffer no longer matches the captured digest: one problem and
	// one save notice, and no stale range.
	const mismatched = display(failed, edited);
	assert.deepEqual(ruleIdsOf(mismatched), ["lintai/analysis", "lintai/analysis"]);
	assert.match(messages(mismatched), /capture problem/);
	assert.match(messages(mismatched), /Save the file/);
	// The successful rule keeps its own finding beside the problem.
	const matched = display(failed, original);
	assert.deepEqual(ruleIdsOf(matched), ["lintai/analysis", "lintai/arch.no-async"]);
	assert.match(reportedBy(matched, "lintai/analysis"), /capture problem/);
	assert.match(reportedBy(matched, "lintai/arch.no-async"), /\[arch.no-async\/violation\]/);
	assertRawProblem("capture problem");
	assert.equal(installed(repoDir, "lintai", ["check", "--json"]).status, 3);

	// A workspace that cannot be analyzed has its problem and no files. Its
	// captured plugin shows the problem on every visit. A raw plugin fails when
	// its initial listing reads the malformed configuration.
	await fs.writeFile(config, "[workspace\n");
	const broken = session.capture();
	assert.match(broken.problems.join(" "), /config/);
	assert.deepEqual(broken.files, []);
	assert.deepEqual(broken.rules, []);
	for (const shown of [display(broken, original), display(broken, otherSource, otherFile, outer)]) {
		assert.deepEqual(ruleIdsOf(shown), ["lintai/analysis"]);
		assert.match(messages(shown), /config/);
	}
	for (const operation of ["live", "invocation"]) {
		assert.throws(
			() => createLintaiPlugin({ workspaceRoot: repoDir, operation }),
			/lintai rules.*config/i,
		);
	}
	assert.equal(installed(repoDir, "lintai", ["check", "--json"]).status, 2);

	await fs.writeFile(config, configText);
	const before = session.capture();
	assert.deepEqual(before.problems, []);
	await fs.writeFile(sourcePath, edited);
	const after = session.capture();
	const requests = await analyses();
	session.dispose();
	// Both captures remain displayable after the edit and after disposal,
	// without another request or a read of the edited file.
	assert.match(messages(display(before, original)), /\[arch.no-async\/violation\]/);
	assert.match(messages(display(before, edited)), /Save the file/);
	assert.deepEqual(display(after, edited), []);
	assert.equal(await analyses(), requests);
	assert.throws(() => session.capture(), /disposed/);
} finally {
	session.dispose();
	await fs.rm(path.join(repoDir, "lintai-rules/broken.ts"), { force: true });
	await fs.writeFile(config, configText);
	await fs.writeFile(sourcePath, original);
	await fs.rm(otherDir, { recursive: true, force: true });
}
step("captures and problems");

// Bind before the first request, then reconnect after current moves. A and B
// import one physical document but apply different severity policies to it.
{
	const parent = await fs.mkdtemp(path.join(path.dirname(repoDir), "lintai-switch-"));
	const copyA = await cloneWorkspace(repoDir, "a", eslintHost.entries, parent);
	const copyB = await cloneWorkspace(repoDir, "b", eslintHost.entries, parent);
	const current = path.join(parent, "current");
	await fs.symlink(copyA, current);
	const shared = path.join(parent, "shared.ts");
	const sharedSource = "export function helper() { return 2; }\n";
	await fs.writeFile(shared, sharedSource);
	const documentRule =
		"import {dl,rule} from '@lintai/sdk'; export default rule('example.documents').version(1).program(dl`Decl violation(E). violation(E) :- ts.module(E). violation(E) :- ts.declaration_origin(E, /declaration_file, _).`).report('violation').message(() => 'located');";
	for (const [copy, sources, policy] of [
		[
			copyA,
			[path.join(current, "src/example.ts"), path.join(current, "src/shared-import.ts")],
			'\n[rule."example.documents"]\nseverity = "warning"\n',
		],
		[copyB, ["src/example.ts", "src/shared-import.ts"], ""],
	]) {
		await fs.writeFile(
			path.join(copy, "src/shared-import.ts"),
			'import { helper } from "../../shared";\nexport const value = helper();\n',
		);
		await fs.writeFile(path.join(copy, "lintai-rules/documents.ts"), documentRule);
		await fs.writeFile(
			path.join(copy, "lintai.toml"),
			`${configText.replace("entries = [", 'entries = ["lintai-rules/documents.ts", ')}\n[workspace]\nsources = ${JSON.stringify(sources)}\nexclude = ["lintai-rules/**"]\n[producers.ts]\nfiles = "walk"\n${policy}`,
		);
	}
	const switched = createLintaiSession({
		workspaceRoot: current,
		binary: path.join(repoDir, "observe-serve.mjs"),
	});
	try {
		await fs.rm(current);
		await fs.symlink(copyB, current);
		const capture = switched.capture();
		const fresh = createLintaiSession({
			workspaceRoot: current,
			binary: path.join(repoDir, "observe-serve.mjs"),
		});
		try {
			const currentCapture = fresh.capture();
			const outer = new Linter({ cwd: parent });
			const sharedA = display(capture, sharedSource, shared, outer);
			const sharedB = display(currentCapture, sharedSource, shared, outer);
			// The host rule of a capture sets the level that its lintai.toml names.
			assert.ok(
				sharedA.some(
					(item) =>
						item.ruleId === "lintai/example.documents" &&
						item.severity === 1 &&
						item.message.includes("example.documents"),
				),
				messages(sharedA),
			);
			assert.ok(
				sharedB.some(
					(item) =>
						item.ruleId === "lintai/example.documents" &&
						item.severity === 2 &&
						item.message.includes("example.documents"),
				),
				messages(sharedB),
			);
			await fs.writeFile(path.join(repoDir, "disconnect-serve"), "");
			assert.throws(() => switched.capture(), /lintai serve .* failed/);
			const reconnected = switched.capture();
			const sharedAgain = display(reconnected, sharedSource, shared, outer);
			assert.ok(
				sharedAgain.some(
					(item) =>
						item.ruleId === "lintai/example.documents" &&
						item.severity === 1 &&
						item.message.includes("example.documents"),
				),
				messages(sharedAgain),
			);
		} finally {
			fresh.dispose();
		}
		const requests = await analyses();
		const outer = new Linter({ cwd: parent });
		const atA = display(capture, original, path.join(copyA, filename), outer);
		const atB = display(capture, original, path.join(copyB, filename), outer);
		assert.match(messages(atA), /\[arch.no-async\/violation\]/);
		assert.deepEqual(atB, []);
		assert.equal(await analyses(), requests);
	} finally {
		switched.dispose();
		await fs.rm(parent, { recursive: true, force: true });
	}
}
step("workspace switching");

// On a case-insensitive volume, a workspace path typed in another letter case
// names the same documents in a live visit and in a capture.
{
	const base = path.basename(repoDir);
	const upper = base.toUpperCase();
	const respelled = path.join(path.dirname(repoDir), upper === base ? base.toLowerCase() : upper);
	const same = await Promise.all([fs.stat(repoDir), fs.stat(respelled).catch(() => undefined)]);
	if (same[1]?.ino !== same[0].ino) {
		console.log("skipping the letter-case check: the temporary volume is case-sensitive");
	} else {
		const options = { workspaceRoot: respelled, binary: path.join(repoDir, "observe-serve.mjs") };
		const respelledLinter = new Linter({ cwd: respelled });
		const respelledFile = path.join(respelled, filename);
		const livePlugin = createLintaiPlugin(options);
		const caseSession = createLintaiSession(options);
		try {
			const visited = respelledLinter.verify(
				original,
				[{ files: ["**/*.ts"], ...livePlugin.configs.all }],
				{ filename: respelledFile },
			);
			assert.match(messages(visited), /\[arch.no-async\/violation\] example/);
			const capture = caseSession.capture();
			assert.deepEqual(capture.problems, []);
			const captured = display(capture, original, respelledFile, respelledLinter);
			assert.match(messages(captured), /\[arch.no-async\/violation\] example/);
		} finally {
			livePlugin.dispose();
			caseSession.dispose();
		}
	}
}

// Lint one unchanged SourceCode object before and after an imported type
// changes. Every rule shares the file request on each independent visit.
const live = createLintaiPlugin({
	workspaceRoot: repoDir,
	binary: path.join(repoDir, "observe-serve.mjs"),
});
const imported = path.join(repoDir, "src/core/result.ts");
const typeSource = await fs.readFile(imported, "utf8");
const actionPath = path.join(repoDir, "src/actions/save.ts");
const parser = requireFromConsumer("@typescript-eslint/parser");
let sameSource;
const captureSource = {
	rules: {
		source: {
			meta: { schema: [] },
			create(context) {
				sameSource = context.sourceCode;
				return {};
			},
		},
	},
};
const actionConfig = [
	{
		files: ["**/*.ts"],
		languageOptions: { parser },
		plugins: { capture: captureSource, lintai: live },
		rules: { ...live.configs.all.rules, "capture/source": "error" },
	},
];
try {
	const before = (await readRequests()).length;
	const verifyAction = (text) =>
		linter
			.verify(text, actionConfig, { filename: actionPath })
			.filter((item) => item.ruleId === "lintai/arch.actions-return-action-result");
	assert.equal(verifyAction(await fs.readFile(actionPath, "utf8")).length, 1);
	await fs.writeFile(imported, "export type ActionResult<T> = number;\n");
	assert.equal(verifyAction(sameSource).length, 2);
	const documents = (await readRequests())
		.slice(before)
		.filter((row) => row.method.startsWith("diagnostics/"))
		.map((row) => [row.method, row.file]);
	const document = ["diagnostics/document", await fs.realpath(actionPath)];
	assert.deepEqual(documents, [document, document]);
} finally {
	live.dispose();
	await fs.writeFile(imported, typeSource);
}
step("one request for each file visit");

const invocation = createCLILintaiPlugin({
	workspaceRoot: repoDir,
	binary: path.join(repoDir, "observe-serve.mjs"),
});
try {
	const before = (await readRequests()).length;
	const added = "src/after-capture.ts";
	linter.verify(original, [{ files: ["**/*.ts"], ...invocation.configs.all }], { filename });
	await fs.writeFile(path.join(repoDir, added), original);
	assert.deepEqual(
		linter.verify(original, [{ files: ["**/*.ts"], ...invocation.configs.all }], {
			filename: added,
		}),
		[],
	);
	const requests = (await readRequests())
		.slice(before)
		.filter((row) => row.method.startsWith("diagnostics/"));
	assert.deepEqual(
		requests.map((row) => row.method),
		["diagnostics/workspace"],
	);
} finally {
	invocation.dispose();
}
step("invocation plugin");

// These fixtures exercise the installed packages. The observer forwards
// bytes verbatim to the real Go binary and records requests for assertions.
//
// The scenarios at the end of this file run against one installed linter. A
// host adapter describes it:
//   name        "eslint" or "oxlint"
//   entries     the files and directories that make a small workspace
//   module      the installed plugin package
//   disable(id) a comment that disables lintai/<id> on the next line
//   configure(dir, { binary, operation, overrides })  writes the host configuration
//   configureCaptured(dir, { binary, rules })  writes a configuration that
//               displays one capture of dir and sets the rules it names
//   unknownRule(id)  the pattern of the host's error for an unregistered lintai/<id>
//   lint(dir, files, env)  runs the host once with extra environment variables:
//                          { status, stdout, stderr, messages }
// A message is { file, rule, severity, line, message }.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs/promises";
import path from "node:path";
import { setTimeout } from "node:timers/promises";

export function installed(root, name, args, options = {}) {
	const result = spawnSync(path.join(root, "node_modules", ".bin", name), args, {
		cwd: root,
		encoding: "utf8",
		maxBuffer: 32 * 1024 * 1024,
		timeout: 120_000,
		...options,
	});
	if (result.error) throw result.error;
	return result;
}

// progress("smoke:npm") returns a function that prints each finished step with
// the seconds since the first call, so a CI log shows where the time goes.
export function progress(name) {
	const started = Date.now();
	return (step) => console.log(`${name}: ${step} (${Math.round((Date.now() - started) / 1000)}s)`);
}

// The environment of a host run. The bulk hint stays on unless the caller
// turns it off.
export function hostEnv(extra = {}) {
	return { ...process.env, LINTAI_SILENCE_HINTS: undefined, ...extra };
}

// observeServe writes a wrapper binary that logs every lintai run it starts and
// every request that a client sends it. requests() lists the requests,
// launches() the first argument of each run ("rules", "serve").
// beforeServe({ [absolute path]: text }) makes the next "serve" start write
// those files first, as an edit between plugin creation and the first request.
export async function observeServe(root) {
	const log = path.join(root, "lintai-requests.jsonl");
	await fs.writeFile(log, "");
	const binary = path.join(root, "observe-serve.mjs");
	const before = path.join(root, "before-serve.json");
	await fs.writeFile(
		binary,
		`#!/usr/bin/env node
import {spawn} from "node:child_process";
import {appendFileSync, existsSync, readFileSync, unlinkSync, writeFileSync} from "node:fs";
import {resolveNativeBinary} from "@lintai/cli";
if (process.argv[2] === "serve" && existsSync(${JSON.stringify(before)})) {
	for (const [file, text] of Object.entries(JSON.parse(readFileSync(${JSON.stringify(before)}, "utf8")))) writeFileSync(file, text);
	unlinkSync(${JSON.stringify(before)});
}
const child = spawn(resolveNativeBinary(), process.argv.slice(2), {stdio:["pipe","pipe","inherit"]});
appendFileSync(${JSON.stringify(log)}, JSON.stringify({pid:child.pid,run:process.argv[2]})+"\\n");
let pending = Buffer.alloc(0);
process.stdin.on("data", chunk => {
	pending = Buffer.concat([pending, chunk]);
	while (true) {
		const end = pending.indexOf("\\r\\n\\r\\n");
		if (end < 0) break;
		const size = Number(/Content-Length: (\\d+)/i.exec(pending.toString("ascii", 0, end))[1]);
		if (pending.length < end + 4 + size) break;
		const {method,params} = JSON.parse(pending.subarray(end + 4, end + 4 + size));
		appendFileSync(${JSON.stringify(log)}, JSON.stringify({pid:child.pid,method,file:params.file})+"\\n");
		if (method.startsWith("diagnostics/") && existsSync(${JSON.stringify(path.join(root, "disconnect-serve"))})) {
			unlinkSync(${JSON.stringify(path.join(root, "disconnect-serve"))});
			child.kill();
			process.exit(0);
		}
		pending = pending.subarray(end + 4 + size);
	}
});
process.stdin.pipe(child.stdin);
child.stdin.on("error", () => {});
process.stdout.on("error", err => {
	if (err.code !== "EPIPE") throw err;
	child.stdin.end();
});
child.stdout.pipe(process.stdout);
child.on("close", () => { process.stdin.destroy(); });
`,
		{ mode: 0o755 },
	);
	const rows = async () =>
		(await fs.readFile(log, "utf8"))
			.trim()
			.split("\n")
			.filter(Boolean)
			.map((line) => JSON.parse(line));
	return {
		binary,
		requests: async () => (await rows()).filter((row) => row.method),
		launches: async () => (await rows()).filter((row) => row.run).map((row) => row.run),
		beforeServe: (files) => fs.writeFile(before, JSON.stringify(files)),
	};
}

// trackServer makes the plugin configuration in root use the observer.
export async function trackServer(root, config) {
	const observed = await observeServe(root);
	const configPath = path.join(root, config);
	const source = await fs.readFile(configPath, "utf8");
	assert.ok(source.includes("workspaceRoot: import.meta.dirname"));
	await fs.writeFile(
		configPath,
		source.replace(
			"workspaceRoot: import.meta.dirname",
			`workspaceRoot: import.meta.dirname, binary: ${JSON.stringify(observed.binary)}`,
		),
	);
	return observed;
}

export async function assertStopped(pid) {
	for (let attempt = 0; attempt < 100; attempt++) {
		try {
			process.kill(pid, 0);
		} catch (err) {
			if (err.code === "ESRCH") return;
			throw err;
		}
		await setTimeout(50);
	}
	assert.fail(`lintai serve process ${pid} did not exit`);
}

// A normal result exceeding Node's default 1 MiB spawnSync buffer. Verify
// every semantic identity, so truncation or a partial projection fails.
export async function largeResult(root, lint) {
	const file = "src/large.ts";
	const source = Array.from(
		{ length: 1200 },
		(_, i) => `export async function large${i}() { return ${i}; }\n`,
	).join("");
	const rulePath = path.join(root, "lintai-rules/no-async.ts");
	const rule = await fs.readFile(rulePath, "utf8");
	await fs.writeFile(path.join(root, file), source);
	const padding = "x".repeat(1024);
	await fs.writeFile(rulePath, rule.replace("must not be async", padding));
	try {
		const messages = lint(file);
		assert.equal(messages.length, 1200);
		const expected = new Set(
			Array.from(
				{ length: 1200 },
				(_, i) => `[arch.no-async/violation] large${i} in ${file} ${padding}`,
			),
		);
		assert.deepEqual(new Set(messages), expected);
	} finally {
		await fs.unlink(path.join(root, file));
		await fs.writeFile(rulePath, rule);
	}
}

// Exercise the installed host's SourceCode.text and hasBOM together, with
// UTF-8 non-ASCII text and CRLF. A second BOM belongs to the source digest.
// ESLint decides whether that second BOM reaches SourceCode.text. The finding
// is shown when it does and the save notice when it does not. The plugin must
// not show anything else.
export async function encodedSources(root, lint, host) {
	const file = "src/encoding.ts";
	const finding = "[arch.no-async/violation] encoded in src/encoding.ts must not be async";
	const bom = String.fromCharCode(0xfeff);
	try {
		for (const prefix of ["", bom, `${bom}${bom}`]) {
			await fs.writeFile(
				path.join(root, file),
				`${prefix}// café 😀\r\nexport async function encoded() {}\r\n`,
			);
			const messages = lint(file);
			if (prefix.length === 2 && host === "eslint") {
				assert.equal(messages.length, 1);
				assert.ok(messages[0] === finding || /Save the file/.test(messages[0]), messages[0]);
			} else {
				assert.deepEqual(messages, [finding]);
			}
		}
	} finally {
		await fs.unlink(path.join(root, file));
	}
}

// A small workspace beside root, or in parent. It shares the installed
// packages of root, so a scenario needs no second install.
export async function cloneWorkspace(root, name, entries, parent = path.dirname(root)) {
	const dir = path.join(parent, name);
	await fs.mkdir(dir);
	for (const entry of entries) {
		await fs.cp(path.join(root, entry), path.join(dir, entry), { recursive: true });
	}
	await fs.symlink(path.join(root, "node_modules"), path.join(dir, "node_modules"), "dir");
	return dir;
}

// A rule that reports every exported function of the files that match glob.
export function exportedFnRule(id, { glob = "src/*.ts", message = "(row) => row.Name" } = {}) {
	return [
		'import { dl, rule } from "@lintai/sdk";',
		"",
		`export default rule(${JSON.stringify(id)})`,
		"\t.version(1)",
		"\t.program(dl`",
		"\t\tDecl violation(Fn, File, Name).",
		`\t\tviolation(Fn, File, Name) :- ts.fn(Fn, File, Name), ts.fn_exported(Fn), lintai.glob(File, ${JSON.stringify(glob)}).`,
		"\t`)",
		'\t.report("violation")',
		`\t.message(${message});`,
		"",
	].join("\n");
}

// addRules writes rule modules named by file, lists them in lintai.toml and
// appends policy to it.
export async function addRules(dir, rules, policy = "") {
	const entries = [];
	for (const [file, source] of Object.entries(rules)) {
		await fs.writeFile(path.join(dir, "lintai-rules", file), source);
		entries.push(JSON.stringify(`lintai-rules/${file}`));
	}
	const configPath = path.join(dir, "lintai.toml");
	const config = await fs.readFile(configPath, "utf8");
	assert.ok(config.includes("entries = ["));
	await fs.writeFile(
		configPath,
		`${config.replace("entries = [", `entries = [${entries.join(", ")}, `)}${policy}`,
	);
}

const rowsOf = (messages) =>
	messages.map((item) => `${item.file} ${item.rule} ${item.severity}`).sort();

// Behaviours 3 and 4, rule IDs that contain "/", and one request per file.
// arch/exported-fn reports the same functions as arch.no-async, so an inline
// disable or an override for one of them must leave the other alone.
export async function hostRules(root, host) {
	const dir = await cloneWorkspace(root, "host-rules", host.entries);
	const fillers = Array.from(
		{ length: 17 },
		(_, index) => `filler.r${String(index + 1).padStart(2, "0")}`,
	);
	await addRules(
		dir,
		{
			"exported.ts": exportedFnRule("arch/exported-fn"),
			"quiet.ts": exportedFnRule("arch.quiet"),
			...Object.fromEntries(
				fillers.map((id) => [`${id}.ts`, exportedFnRule(id, { glob: "none/**" })]),
			),
		},
		'\n[rule."arch.quiet"]\nseverity = "off"\n',
	);
	await fs.writeFile(
		path.join(dir, "src/slash-disabled.ts"),
		`${host.disable("arch/exported-fn")}\nexport async function slashDisabled() {\n\treturn 1;\n}\n`,
	);

	// configs.all takes each level from lintai.toml. A rule that is off stays
	// registered, so a configuration may still name it.
	const plugin = host.module.createLintaiPlugin({ workspaceRoot: dir });
	try {
		assert.deepEqual(plugin.configs.all.rules, {
			"lintai/analysis": "error",
			"lintai/arch.actions-return-action-result": "warn",
			"lintai/arch.no-async": "error",
			"lintai/arch.quiet": "off",
			"lintai/arch/exported-fn": "error",
			...Object.fromEntries(fillers.map((id) => [`lintai/${id}`, "error"])),
		});
		assert.ok(Object.hasOwn(plugin.rules, "arch.quiet"), "a rule that is off stays registered");
		assert.ok(Object.hasOwn(plugin.rules, "arch/exported-fn"));
		const enabled = Object.entries(plugin.configs.all.rules).filter(
			([name, level]) => name !== "lintai/analysis" && level !== "off",
		);
		assert.equal(enabled.length, 20);
	} finally {
		plugin.dispose();
	}

	const observed = await observeServe(dir);
	await host.configure(dir, {
		binary: observed.binary,
		operation: "live",
		overrides: [
			{
				files: ["src/legacy.ts"],
				rules: { "lintai/arch.no-async": "warn", "lintai/arch/exported-fn": "off" },
			},
			{ files: ["src/**/*.ts"], rules: { "lintai/arch.quiet": "error" } },
		],
	});
	const run = host.lint(dir, ["src"]);
	assert.equal(run.status, 1, run.stderr);
	assert.deepEqual(rowsOf(run.messages), [
		"src/actions/save.ts lintai/arch.actions-return-action-result warning",
		// The comment in disabled.ts silences arch.no-async only.
		"src/disabled.ts lintai/arch/exported-fn error",
		"src/example.ts lintai/arch.no-async error",
		"src/example.ts lintai/arch/exported-fn error",
		// The override makes arch.no-async a warning and turns arch/exported-fn off.
		"src/legacy.ts lintai/arch.no-async warning",
		// The comment in slash-disabled.ts silences arch/exported-fn only.
		"src/slash-disabled.ts lintai/arch.no-async error",
	]);

	// Twenty host rules share one request for each file, and one lintai
	// process lists the rules and serves the requests.
	const files = [];
	for (const entry of await fs.readdir(path.join(dir, "src"), { recursive: true })) {
		if (entry.endsWith(".ts")) files.push(await fs.realpath(path.join(dir, "src", entry)));
	}
	const requests = (await observed.requests()).filter((row) =>
		row.method.startsWith("diagnostics/"),
	);
	assert.deepEqual(
		requests.map((row) => `${row.method} ${row.file}`).sort(),
		files.map((file) => `diagnostics/document ${file}`).sort(),
	);
	assert.deepEqual(await observed.launches(), ["rules", "serve"]);

	// A captured plugin registers every rule of its capture. A configuration
	// may name a rule that has no findings and a rule that is off, and a
	// rule that the capture lacks still fails in the host. The configuration
	// creates the plugin after it disposed the session and removed the binary,
	// so a lintai process could not start. The log shows that none did.
	const capturing = await observeServe(dir);
	const named = { "lintai/arch.quiet": "error", "lintai/filler.r01": "warn" };
	await host.configureCaptured(dir, { binary: capturing.binary, rules: named });
	const captured = host.lint(dir, ["src/actions/save.ts", "src/example.ts", "src/legacy.ts"]);
	assert.equal(captured.status, 1, captured.stderr);
	assert.deepEqual(rowsOf(captured.messages), [
		"src/actions/save.ts lintai/arch.actions-return-action-result warning",
		"src/example.ts lintai/arch.no-async error",
		"src/example.ts lintai/arch/exported-fn error",
		"src/legacy.ts lintai/arch.no-async error",
		"src/legacy.ts lintai/arch/exported-fn error",
	]);
	assert.deepEqual(await capturing.launches(), ["serve"]);
	await host.configureCaptured(dir, {
		binary: (await observeServe(dir)).binary,
		rules: { ...named, "lintai/arch.absent": "error" },
	});
	const unknown = host.lint(dir, ["src/example.ts"]);
	assert.notEqual(unknown.status, 0);
	assert.match(`${unknown.stdout}${unknown.stderr}`, host.unknownRule("arch.absent"));
}

// A rule that joins the pack after the plugin listed it is reported under
// lintai/analysis, with the advice to restart the linter.
export async function hostLateRule(root, host) {
	const dir = await cloneWorkspace(root, "host-late", host.entries);
	const observed = await observeServe(dir);
	await host.configure(dir, { binary: observed.binary, operation: "live", overrides: [] });
	const configPath = path.join(dir, "lintai.toml");
	await observed.beforeServe({
		[path.join(dir, "lintai-rules/late.ts")]: exportedFnRule("arch.late", {
			glob: "src/example.ts",
		}),
		[configPath]: (await fs.readFile(configPath, "utf8")).replace(
			"entries = [",
			'entries = ["lintai-rules/late.ts", ',
		),
	});
	const run = host.lint(dir, ["src/example.ts"]);
	assert.equal(run.status, 1, run.stderr);
	assert.deepEqual(rowsOf(run.messages), [
		"src/example.ts lintai/analysis error",
		"src/example.ts lintai/arch.no-async error",
	]);
	const late = run.messages.find((item) => item.rule === "lintai/analysis");
	assert.match(
		late.message,
		/^\[arch\.late\/violation\] .* \(restart the linter to configure this rule separately\)$/,
	);
	assert.deepEqual(await observed.launches(), ["rules", "serve"]);
}

// Behaviour 5. With every lintai/<id> rule off, an unused suppression, a rule
// execution error and a workspace problem still reach lintai/analysis.
export async function hostAnalysis(root, host) {
	const dir = await cloneWorkspace(root, "host-analysis", host.entries);
	const check = (...args) => installed(dir, "lintai", ["check", "--json", ...args]);
	const recorded = check("--suppress-rule", "arch.no-async");
	assert.equal(recorded.status, 0, recorded.stdout + recorded.stderr);
	await fs.writeFile(
		path.join(dir, "src/example.ts"),
		"export function example() {\n\treturn 1;\n}\n",
	);
	const stale = JSON.parse(check().stdout).filter(
		(item) => item.diagnostic_kind === "unused_suppression",
	);
	assert.deepEqual(
		stale.map((item) => item.source_location.file),
		["src/example.ts"],
	);

	const off = (...ids) => [
		{
			files: ["src/**/*.ts"],
			rules: Object.fromEntries(ids.map((id) => [`lintai/${id}`, "off"])),
		},
	];
	const analysisOnly = (messages) => {
		assert.ok(messages.length > 0);
		assert.deepEqual([...new Set(messages.map((item) => item.rule))], ["lintai/analysis"]);
		return messages.map((item) => item.message).join("\n");
	};
	await host.configure(dir, {
		operation: "invocation",
		overrides: off("arch.no-async", "arch.actions-return-action-result"),
	});
	let run = host.lint(dir, ["src"]);
	assert.equal(run.status, 1, run.stderr);
	assert.match(
		analysisOnly(run.messages),
		/allows 1 for arch\.no-async\/violation in src\/example\.ts/,
	);

	await addRules(dir, {
		"boom.ts": exportedFnRule("arch.boom", {
			glob: "src/example.ts",
			message: '() => { throw new Error("boom"); }',
		}),
		"broken.ts": "throw new Error('analysis problem');\n",
	});
	assert.equal(check().status, 3);
	await host.configure(dir, {
		operation: "invocation",
		overrides: off("arch.no-async", "arch.actions-return-action-result", "arch.boom"),
	});
	run = host.lint(dir, ["src"]);
	const text = analysisOnly(run.messages);
	assert.match(text, /rule arch\.boom could not run/);
	assert.match(text, /analysis problem/);
}

// Section 8. A live host that serves many documents recommends the
// invocation plugin once. The hint can be turned off, and an invocation
// plugin does not need it. The live configuration creates the plugin with
// no operation option, as most configurations do.
export async function hostBulkHint(root, host) {
	const dir = await cloneWorkspace(root, "host-bulk", host.entries);
	await fs.mkdir(path.join(dir, "src/bulk"));
	for (let index = 0; index < 40; index++) {
		await fs.writeFile(
			path.join(dir, `src/bulk/file${index}.ts`),
			`export const value${index} = ${index};\n`,
		);
	}
	const hints = (run) => run.stderr.match(/createCLILintaiPlugin/g)?.length ?? 0;
	await host.configure(dir, { operation: "live", overrides: [] });
	const noisy = host.lint(dir, ["src/bulk"], {});
	assert.equal(noisy.status, 0, noisy.stderr);
	assert.equal(hints(noisy), 1, noisy.stderr);
	assert.equal(hints(host.lint(dir, ["src/bulk"], { LINTAI_SILENCE_HINTS: "1" })), 0);
	await host.configure(dir, { operation: "invocation", overrides: [] });
	assert.equal(hints(host.lint(dir, ["src/bulk"], {})), 0);
}

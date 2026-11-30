import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

import { dl } from "./index.js";
import { callDeclarationIssues, resolveExportedDecl, scopedCallSites } from "./ts.js";

const resolveOptions = {
	entries: "owner_entry",
	space: dl.name("type"),
	kinds: [dl.name("interface"), dl.name("class")],
	target: "owner",
	issue: "selection_issue",
	uncertain: "selection_uncertain",
};
const siteOptions = { scope: "policy_scope", out: "selected" };
const issueOptions = { sites: "selected", issue: "signature_issue" };

const program = (...lines: string[]) => `${lines.join("\n")}\n`;

test("resolveExportedDecl generates the program of the specification", () => {
	assert.equal(
		resolveExportedDecl(resolveOptions).text,
		program(
			"Decl owner__binding(Export).",
			"owner__binding(X) :- owner_entry(F, N), ts.module_path(M, F), ts.module_export(X, M, N, /type).",
			"Decl owner__bound(File, Name).",
			"owner__bound(F, N) :- owner_entry(F, N), ts.module_path(M, F), ts.module_export(_, M, N, /type).",
			"Decl owner__has_target(Export).",
			"owner__has_target(X) :- owner__binding(X), ts.export_target(X, _).",
			"Decl owner(Declaration).",
			"owner(D) :- owner__binding(X), ts.export_target(X, D), ts.declaration(D, _, /interface).",
			"owner(D) :- owner__binding(X), ts.export_target(X, D), ts.declaration(D, _, /class).",
			"Decl selection_issue(Reason).",
			'selection_issue("missing export") :- owner_entry(F, N), !owner__bound(F, N).',
			'selection_issue("export inventory incomplete") :- owner_entry(F, _), ts.module_path(M, F), ts.module_exports_incomplete(M, _).',
			'selection_issue("export incomplete") :- owner__binding(X), ts.export_incomplete(X, _).',
			'selection_issue("missing export target") :- owner__binding(X), !owner__has_target(X).',
			'selection_issue("missing or unsupported declaration") :- owner__binding(X), ts.export_target(X, D), !owner(D).',
			'selection_issue("declaration incomplete") :- owner(D), ts.declaration_metadata_incomplete(D, _).',
			"Decl selection_uncertain().",
			"selection_uncertain() :- selection_issue(_).",
		),
	);
});

test("resolveExportedDecl writes every option into the program", () => {
	const text = resolveExportedDecl({
		entries: "e",
		space: dl.name("value"),
		kinds: [dl.name("enum")],
		target: "t",
		issue: "i",
		uncertain: "u",
	}).text;
	for (const line of [
		"Decl t__binding(Export).",
		"t__binding(X) :- e(F, N), ts.module_path(M, F), ts.module_export(X, M, N, /value).",
		"t__bound(F, N) :- e(F, N), ts.module_path(M, F), ts.module_export(_, M, N, /value).",
		"t(D) :- t__binding(X), ts.export_target(X, D), ts.declaration(D, _, /enum).",
		'i("missing export") :- e(F, N), !t__bound(F, N).',
		'i("missing or unsupported declaration") :- t__binding(X), ts.export_target(X, D), !t(D).',
		"Decl u().",
		"u() :- i(_).",
	]) {
		assert.ok(text.split("\n").includes(line), `missing line: ${line}`);
	}
	assert.ok(!text.includes("owner") && !text.includes("selection"));
	assert.equal(text.split("\n").filter((line) => line.startsWith("t(D)")).length, 1);
});

test("resolveExportedDecl writes one clause for each distinct kind, in order", () => {
	const kinds = [dl.name("class"), dl.name("interface"), dl.name("class")];
	const clauses = resolveExportedDecl({ ...resolveOptions, kinds })
		.text.split("\n")
		.filter((line) => line.startsWith("owner(D)"));
	assert.deepEqual(clauses, [
		"owner(D) :- owner__binding(X), ts.export_target(X, D), ts.declaration(D, _, /class).",
		"owner(D) :- owner__binding(X), ts.export_target(X, D), ts.declaration(D, _, /interface).",
	]);
});

test("scopedCallSites generates the program of the specification", () => {
	assert.equal(
		scopedCallSites(siteOptions).text,
		program(
			"Decl selected(Site, File).",
			"selected(S, F) :- policy_scope(F), ts.location(S, F, _, _, _, _), ts.site_owner(S, _), ts.call_edge(S, _).",
			"selected(S, F) :- policy_scope(F), ts.location(S, F, _, _, _, _), ts.external_call(S, _, _, _).",
			"selected(S, F) :- policy_scope(F), ts.location(S, F, _, _, _, _), ts.call_unresolved(S).",
		),
	);
	assert.ok(
		scopedCallSites({ scope: "a", out: "b" }).text.includes("b(S, F) :- a(F), ts.location("),
	);
});

test("callDeclarationIssues generates the program of the specification", () => {
	assert.equal(
		callDeclarationIssues(issueOptions).text,
		program(
			"Decl signature_issue__declared(Site).",
			"signature_issue__declared(S) :- selected(S, _), ts.call_declaration(S, _).",
			"Decl signature_issue__incomplete(Site).",
			"signature_issue__incomplete(S) :- selected(S, _), ts.call_declaration_incomplete(S, _).",
			"Decl signature_issue(Site, File, Reason).",
			'signature_issue(S, F, "unresolved") :- selected(S, F), ts.call_declaration_incomplete(S, /unresolved).',
			'signature_issue(S, F, "synthetic") :- selected(S, F), ts.call_declaration_incomplete(S, /synthetic).',
			'signature_issue(S, F, "unsupported") :- selected(S, F), ts.call_declaration_incomplete(S, /unsupported).',
			'signature_issue(S, F, "missing declaration") :- selected(S, F), !signature_issue__declared(S), !signature_issue__incomplete(S).',
		),
	);
	assert.ok(
		callDeclarationIssues({ sites: "a", issue: "b" }).text.includes("b__declared(S) :- a(S, _),"),
	);
});

test("helpers return frozen fragments that dl inserts unchanged", () => {
	for (const fragment of [
		resolveExportedDecl(resolveOptions),
		scopedCallSites(siteOptions),
		callDeclarationIssues(issueOptions),
	]) {
		assert.ok(Object.isFrozen(fragment));
		assert.deepEqual(Object.keys(fragment).sort(), ["__lintaiKind", "text"]);
		assert.equal(fragment.__lintaiKind, "fragment");
		assert.equal(dl`a.\n${fragment}b.`.text, `a.\n${fragment.text}b.`);
	}
});

type Clause = { head: string; premises: string[] };

function splitTopLevel(text: string): string[] {
	const parts: string[] = [];
	let depth = 0;
	let current = "";
	for (const char of text) {
		if (char === "(") depth++;
		if (char === ")") depth--;
		if (char === "," && depth === 0) {
			parts.push(current.trim());
			current = "";
		} else {
			current += char;
		}
	}
	parts.push(current.trim());
	return parts;
}

function clausesOf(text: string): Clause[] {
	return text
		.split("\n")
		.filter((line) => line.includes(" :- "))
		.map((line) => {
			const [head = "", body = ""] = line.split(" :- ");
			return { head, premises: splitTopLevel(body.replace(/\.$/, "")) };
		});
}

function predicateOf(atom: string): string {
	const open = atom.indexOf("(");
	const args = atom.slice(open + 1, atom.lastIndexOf(")")).trim();
	return `${atom.slice(0, open)}/${args === "" ? 0 : splitTopLevel(args).length}`;
}

const helperPrograms = [
	{
		name: "resolveExportedDecl",
		text: resolveExportedDecl(resolveOptions).text,
		input: "owner_entry",
		output: "owner",
	},
	{ name: "scopedCallSites", text: scopedCallSites(siteOptions).text, input: "policy_scope" },
	{
		name: "callDeclarationIssues",
		text: callDeclarationIssues(issueOptions).text,
		input: "selected",
		output: "signature_issue",
	},
];

test("no clause reads a ts. relation before its scope or input predicate", () => {
	for (const { name, text } of helperPrograms) {
		const reading = clausesOf(text).filter(({ premises }) =>
			premises.some((premise) => premise.replace(/^!/, "").startsWith("ts.")),
		);
		assert.ok(reading.length > 0, `${name} has no clause that reads a ts. relation`);
		for (const { head, premises } of reading) {
			const [first = ""] = premises;
			assert.ok(
				!first.startsWith("ts.") && !first.startsWith("!"),
				`${name}: ${head} starts with ${first}, not with a scope`,
			);
		}
	}
});

test("a helper declares each predicate that it defines and no other", () => {
	for (const { name, text, input, output } of helperPrograms) {
		const declared = text
			.split("\n")
			.filter((line) => line.startsWith("Decl "))
			.map((line) => predicateOf(line.slice("Decl ".length).replace(/\.$/, "")));
		const defined = new Set(clausesOf(text).map(({ head }) => predicateOf(head)));
		assert.deepEqual([...defined].sort(), [...declared].sort(), name);
		assert.ok(!declared.some((predicate) => predicate.startsWith(`${input}/`)), name);
		for (const predicate of declared.filter((predicate) => predicate.includes("__"))) {
			assert.ok(predicate.startsWith(`${output}__`), `${name}: ${predicate}`);
		}
	}
});

const predicateOptions = [
	[
		"resolveExportedDecl",
		"entries",
		(value: unknown) => resolveExportedDecl({ ...resolveOptions, entries: value } as never),
	],
	[
		"resolveExportedDecl",
		"target",
		(value: unknown) => resolveExportedDecl({ ...resolveOptions, target: value } as never),
	],
	[
		"resolveExportedDecl",
		"issue",
		(value: unknown) => resolveExportedDecl({ ...resolveOptions, issue: value } as never),
	],
	[
		"resolveExportedDecl",
		"uncertain",
		(value: unknown) => resolveExportedDecl({ ...resolveOptions, uncertain: value } as never),
	],
	[
		"scopedCallSites",
		"scope",
		(value: unknown) => scopedCallSites({ ...siteOptions, scope: value } as never),
	],
	[
		"scopedCallSites",
		"out",
		(value: unknown) => scopedCallSites({ ...siteOptions, out: value } as never),
	],
	[
		"callDeclarationIssues",
		"sites",
		(value: unknown) => callDeclarationIssues({ ...issueOptions, sites: value } as never),
	],
	[
		"callDeclarationIssues",
		"issue",
		(value: unknown) => callDeclarationIssues({ ...issueOptions, issue: value } as never),
	],
] as const;

test("every option that names a predicate is validated and named in the error", () => {
	const invalid = [
		"",
		"Upper",
		"1st",
		"has-dash",
		"has space",
		"dotted.name",
		"ts.module",
		"two__underscores",
		"__leading",
		"trailing__",
		'quoted"name',
		"name\n",
		42,
		null,
		undefined,
		["name"],
		dl.name("name"),
	];
	for (const [helper, option, call] of predicateOptions) {
		for (const value of invalid) {
			assert.throws(
				() => call(value),
				(error: unknown) =>
					error instanceof TypeError && error.message.startsWith(`${helper}: option ${option} `),
				`${helper} ${option} accepted ${String(value)}`,
			);
		}
		for (const value of ["a", "a1", "a_b", "a_", "snake_case_2"]) {
			assert.doesNotThrow(() => call(value), `${helper} ${option} rejected ${value}`);
		}
	}
});

test("options must be an object", () => {
	for (const helper of [resolveExportedDecl, scopedCallSites, callDeclarationIssues]) {
		for (const value of [undefined, null, "options", 1, []]) {
			assert.throws(
				() => helper(value as never),
				(error: unknown) =>
					error instanceof TypeError &&
					error.message.startsWith(`${helper.name}: options must be an object`),
			);
		}
	}
});

test("space must be dl.name(type) or dl.name(value)", () => {
	for (const space of [
		"type",
		undefined,
		null,
		42,
		{ value: "type" },
		{ __lintaiKind: "fragment", text: "/type" },
		{ __lintaiKind: "name", value: "a b" },
		{ __lintaiKind: "name" },
		dl.name("types"),
		dl.name("namespace"),
	]) {
		assert.throws(
			() => resolveExportedDecl({ ...resolveOptions, space } as never),
			(error: unknown) =>
				error instanceof TypeError &&
				error.message.startsWith("resolveExportedDecl: option space "),
			`space accepted ${JSON.stringify(space)}`,
		);
	}
	for (const value of ["type", "value"]) {
		const text = resolveExportedDecl({ ...resolveOptions, space: dl.name(value) }).text;
		assert.ok(text.includes(`ts.module_export(X, M, N, /${value}).`));
	}
});

test("kinds must be a non-empty array of names", () => {
	for (const kinds of [
		[],
		undefined,
		null,
		"interface",
		dl.name("interface"),
		["interface"],
		[dl.name("interface"), "class"],
		[{ value: "interface" }],
		[{ __lintaiKind: "name", value: "a b" }],
		[dl.name("interface"), undefined],
		new Array(1),
	]) {
		assert.throws(
			() => resolveExportedDecl({ ...resolveOptions, kinds } as never),
			(error: unknown) =>
				error instanceof TypeError && error.message.startsWith("resolveExportedDecl: option kinds"),
			`kinds accepted ${JSON.stringify(kinds)}`,
		);
	}
	assert.throws(
		() =>
			resolveExportedDecl({ ...resolveOptions, kinds: [dl.name("interface"), "class"] } as never),
		/option kinds\[1\] must be a name made with dl\.name\(\)/,
	);
});

test("helpers use no Node API and import only the SDK entry", () => {
	const source = readFileSync(new URL("./ts.js", import.meta.url), "utf8");
	const specifiers = [...source.matchAll(/\bfrom\s+["']([^"']+)["']/g)].map((match) => match[1]);
	assert.deepEqual(specifiers, ["./index.js"]);
	assert.ok(!/\brequire\s*\(|\bimport\s*\(|\bprocess\./.test(source));
});

import assert from "node:assert/strict";
import test from "node:test";

import { dl } from "./index.js";
import { callDeclarationIssues, resolveExportedDecl, scopedCallSites, typeReaches } from "./ts.js";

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
const reachesOptions = { seed: "is_any", out: "reaches_any" };

const program = (...lines: string[]) => `${lines.join("\n")}\n`;

test("resolveExportedDecl generates the program of the specification", () => {
	assert.equal(
		resolveExportedDecl(resolveOptions).text,
		program(
			"Decl owner__binding(Entry, Export).",
			"owner__binding(E, X) :- owner_entry(E, F, N), ts.module_path(M, F), ts.module_export(X, M, N, /type).",
			"Decl owner__bound(Entry, File, Name).",
			"owner__bound(E, F, N) :- owner_entry(E, F, N), ts.module_path(M, F), ts.module_export(_, M, N, /type).",
			"Decl owner__has_target(Export).",
			"owner__has_target(X) :- owner__binding(_, X), ts.export_target(X, _).",
			"Decl owner(Entry, Declaration).",
			"owner(E, D) :- owner__binding(E, X), ts.export_target(X, D), ts.declaration(D, _, /interface).",
			"owner(E, D) :- owner__binding(E, X), ts.export_target(X, D), ts.declaration(D, _, /class).",
			"Decl selection_issue(Entry, Reason).",
			'selection_issue(E, "missing export") :- owner_entry(E, F, N), !owner__bound(E, F, N).',
			'selection_issue(E, "export inventory incomplete") :- owner_entry(E, F, _), ts.module_path(M, F), ts.module_exports_incomplete(M, _).',
			'selection_issue(E, "export incomplete") :- owner__binding(E, X), ts.export_incomplete(X, _).',
			'selection_issue(E, "missing export target") :- owner__binding(E, X), !owner__has_target(X).',
			'selection_issue(E, "missing or unsupported declaration") :- owner__binding(E, X), ts.export_target(X, D), !owner(E, D).',
			'selection_issue(E, "declaration incomplete") :- owner(E, D), ts.declaration_metadata_incomplete(D, _).',
			"Decl selection_uncertain().",
			"selection_uncertain() :- selection_issue(_, _).",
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
		"Decl t__binding(Entry, Export).",
		"t__binding(E, X) :- e(E, F, N), ts.module_path(M, F), ts.module_export(X, M, N, /value).",
		"t__bound(E, F, N) :- e(E, F, N), ts.module_path(M, F), ts.module_export(_, M, N, /value).",
		"t(E, D) :- t__binding(E, X), ts.export_target(X, D), ts.declaration(D, _, /enum).",
		'i(E, "missing export") :- e(E, F, N), !t__bound(E, F, N).',
		'i(E, "missing or unsupported declaration") :- t__binding(E, X), ts.export_target(X, D), !t(E, D).',
		"Decl u().",
		"u() :- i(_, _).",
	]) {
		assert.ok(text.split("\n").includes(line), `missing line: ${line}`);
	}
	assert.ok(!text.includes("owner") && !text.includes("selection"));
	assert.equal(text.split("\n").filter((line) => line.startsWith("t(E, D)")).length, 1);
});

test("resolveExportedDecl writes one clause for each distinct kind, in order", () => {
	const kinds = [dl.name("class"), dl.name("interface"), dl.name("class")];
	const clauses = resolveExportedDecl({ ...resolveOptions, kinds })
		.text.split("\n")
		.filter((line) => line.startsWith("owner(E, D)"));
	assert.deepEqual(clauses, [
		"owner(E, D) :- owner__binding(E, X), ts.export_target(X, D), ts.declaration(D, _, /class).",
		"owner(E, D) :- owner__binding(E, X), ts.export_target(X, D), ts.declaration(D, _, /interface).",
	]);
});

test("scopedCallSites generates the program of the specification", () => {
	assert.equal(
		scopedCallSites(siteOptions).text,
		program(
			"Decl selected(Site, File).",
			"selected(S, F) :- policy_scope(F), ts.site(S, F), ts.call_site(S).",
		),
	);
	assert.ok(scopedCallSites({ scope: "a", out: "b" }).text.includes("b(S, F) :- a(F), ts.site("));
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
			'signature_issue(S, F, Reason) :- selected(S, F), ts.call_declaration_incomplete(S, R), Reason = fn:string:replace(fn:name:to_string(R), "/", "", 1).',
			'signature_issue(S, F, "missing declaration") :- selected(S, F), !signature_issue__declared(S), !signature_issue__incomplete(S).',
		),
	);
	assert.ok(
		callDeclarationIssues({ sites: "a", issue: "b" }).text.includes("b__declared(S) :- a(S, _),"),
	);
});

test("typeReaches defaults to public properties and unary propagation", () => {
	assert.equal(
		typeReaches(reachesOptions).text,
		program(
			"Decl reaches_any__hidden_prop(Type, Name).",
			"reaches_any__hidden_prop(T, N) :- ts.type_prop_visibility(T, N, _).",
			"Decl reaches_any__child(Type, Child).",
			"reaches_any__child(T, C) :- ts.type_arg(T, _, C).",
			"reaches_any__child(T, C) :- ts.type_member(T, C).",
			"reaches_any__child(T, C) :- ts.type_prop(T, N, C), !reaches_any__hidden_prop(T, N).",
			"reaches_any__child(T, C) :- ts.type_sig_param(T, _, C).",
			"reaches_any__child(T, C) :- ts.type_sig_returns(T, C).",
			"Decl reaches_any(Type).",
			"reaches_any(T) :- is_any(T).",
			"reaches_any(T) :- reaches_any(C), reaches_any__child(T, C).",
		),
	);
});

test("typeReaches supports properties: all and carried columns", () => {
	assert.equal(
		typeReaches({
			seed: "forbidden_seed",
			out: "reaches_forbidden",
			properties: "all",
			carry: ["Reason"],
		}).text,
		program(
			"Decl reaches_forbidden(Type, Reason).",
			"reaches_forbidden(T, V1) :- forbidden_seed(T, V1).",
			"reaches_forbidden(T, V1) :- reaches_forbidden(C, V1), ts.type_child(T, C).",
		),
	);
	assert.equal(
		typeReaches({
			seed: "cap_seed",
			out: "reaches_cap",
			properties: "public",
			carry: ["Capability", "App"],
		}).text,
		program(
			"Decl reaches_cap__hidden_prop(Type, Name).",
			"reaches_cap__hidden_prop(T, N) :- ts.type_prop_visibility(T, N, _).",
			"Decl reaches_cap__child(Type, Child).",
			"reaches_cap__child(T, C) :- ts.type_arg(T, _, C).",
			"reaches_cap__child(T, C) :- ts.type_member(T, C).",
			"reaches_cap__child(T, C) :- ts.type_prop(T, N, C), !reaches_cap__hidden_prop(T, N).",
			"reaches_cap__child(T, C) :- ts.type_sig_param(T, _, C).",
			"reaches_cap__child(T, C) :- ts.type_sig_returns(T, C).",
			"Decl reaches_cap(Type, Capability, App).",
			"reaches_cap(T, V1, V2) :- cap_seed(T, V1, V2).",
			"reaches_cap(T, V1, V2) :- reaches_cap(C, V1, V2), reaches_cap__child(T, C).",
		),
	);
});

test("helpers return frozen fragments that dl inserts unchanged", () => {
	for (const fragment of [
		resolveExportedDecl(resolveOptions),
		scopedCallSites(siteOptions),
		callDeclarationIssues(issueOptions),
		typeReaches(reachesOptions),
	]) {
		assert.ok(Object.isFrozen(fragment));
		assert.deepEqual(Object.keys(fragment).sort(), ["__lintaiKind", "text"]);
		assert.equal(fragment.__lintaiKind, "fragment");
		assert.equal(dl`a.\n${fragment}b.`.text, `a.\n${fragment.text}b.`);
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
	[
		"typeReaches",
		"seed",
		(value: unknown) => typeReaches({ ...reachesOptions, seed: value } as never),
	],
	[
		"typeReaches",
		"out",
		(value: unknown) => typeReaches({ ...reachesOptions, out: value } as never),
	],
] as const;

test("every option that names a predicate is validated and named in the error", () => {
	for (const [helper, option, call] of predicateOptions) {
		for (const value of ["two__underscores", undefined]) {
			assert.throws(
				() => call(value),
				(error: unknown) =>
					error instanceof TypeError && error.message.startsWith(`${helper}: option ${option} `),
				`${helper} ${option} accepted ${String(value)}`,
			);
		}
	}
});

test("predicate names use the documented grammar", () => {
	for (const value of ["", "Upper", "1st", "has-dash", "ts.module", "name\n", 42]) {
		assert.throws(() => scopedCallSites({ ...siteOptions, scope: value } as never), TypeError);
	}
	for (const value of ["a", "a1", "a_b", "a_"]) {
		assert.doesNotThrow(() => scopedCallSites({ ...siteOptions, scope: value }));
	}
});

test("options must be an object", () => {
	for (const helper of [resolveExportedDecl, scopedCallSites, callDeclarationIssues, typeReaches]) {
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

test("typeReaches validates properties, carry, qualified seed, and aliases", () => {
	for (const properties of ["private", "", null, 42, []]) {
		assert.throws(
			() => typeReaches({ ...reachesOptions, properties } as never),
			(error: unknown) =>
				error instanceof TypeError && error.message.startsWith("typeReaches: option properties "),
			`properties accepted ${JSON.stringify(properties)}`,
		);
	}
	for (const carry of [
		"Reason",
		null,
		42,
		{},
		["reason"],
		["1Bad"],
		["Root"],
		["Node"],
		["Type"],
		["A", "A"],
		["A", undefined],
		new Array(1),
	]) {
		assert.throws(
			() => typeReaches({ ...reachesOptions, carry } as never),
			(error: unknown) =>
				error instanceof TypeError && error.message.startsWith("typeReaches: option carry"),
			`carry accepted ${JSON.stringify(carry)}`,
		);
	}
	assert.throws(
		() => typeReaches({ seed: "reaches_any", out: "reaches_any" }),
		(error: unknown) =>
			error instanceof TypeError && error.message.startsWith("typeReaches: option out "),
	);
	assert.throws(
		() => typeReaches({ seed: "is_any", out: "ts.reaches_any" }),
		(error: unknown) =>
			error instanceof TypeError && error.message.startsWith("typeReaches: option out "),
	);
	assert.ok(
		typeReaches({ seed: "ts.custom_seed", out: "reaches_custom", properties: "all" }).text.includes(
			"reaches_custom(T) :- ts.custom_seed(T).",
		),
	);
	assert.doesNotThrow(() => typeReaches({ ...reachesOptions, carry: [] }));
});

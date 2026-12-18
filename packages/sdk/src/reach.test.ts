import assert from "node:assert/strict";
import test from "node:test";

import * as sdk from "./index.js";
import { dl, reachesFrom, reachesTarget } from "./index.js";
import * as tsSdk from "./ts.js";

const program = (...lines: string[]) => `${lines.join("\n")}\n`;

test("reachesFrom defaults to strict 1+ step with keepRoot: true", () => {
	assert.equal(
		reachesFrom({ root: "entry", edge: "ts.calls", out: "from_entry" }).text,
		program(
			"Decl from_entry(Root, Node).",
			"from_entry(R, Next) :- entry(R), ts.calls(R, Next).",
			"from_entry(R, Next) :- from_entry(R, Curr), ts.calls(Curr, Next).",
		),
	);
});

test("reachesFrom supports includeRoot, keepRoot, qualified inputs, and carry", () => {
	assert.equal(
		reachesFrom({
			root: "ts.module",
			edge: "ts.module_imports",
			out: "mod_reach",
			includeRoot: true,
			keepRoot: true,
		}).text,
		program(
			"Decl mod_reach(Root, Node).",
			"mod_reach(R, R) :- ts.module(R).",
			"mod_reach(R, Next) :- mod_reach(R, Curr), ts.module_imports(Curr, Next).",
		),
	);
	assert.equal(
		reachesFrom({
			root: "entry",
			edge: "ts.calls",
			out: "reachable",
			includeRoot: false,
			keepRoot: false,
			carry: ["App"],
		}).text,
		program(
			"Decl reachable(Node, App).",
			"reachable(Next, V1) :- entry(R, V1), ts.calls(R, Next).",
			"reachable(Next, V1) :- reachable(Curr, V1), ts.calls(Curr, Next).",
		),
	);
	assert.equal(
		reachesFrom({
			root: "entry",
			edge: "ts.calls",
			out: "reachable",
			includeRoot: true,
			keepRoot: false,
			carry: ["App", "Scope"],
		}).text,
		program(
			"Decl reachable(Node, App, Scope).",
			"reachable(R, V1, V2) :- entry(R, V1, V2).",
			"reachable(Next, V1, V2) :- reachable(Curr, V1, V2), ts.calls(Curr, Next).",
		),
	);
	assert.equal(
		reachesFrom({
			root: "entry",
			edge: "ts.calls",
			out: "from_entry",
			includeRoot: true,
			keepRoot: true,
			carry: ["App"],
		}).text,
		program(
			"Decl from_entry(Root, Node, App).",
			"from_entry(R, R, V1) :- entry(R, V1).",
			"from_entry(R, Next, V1) :- from_entry(R, Curr, V1), ts.calls(Curr, Next).",
		),
	);
});

test("reachesTarget defaults to includeSeed: true and supports strict 1+ step and carry", () => {
	assert.equal(
		reachesTarget({ seed: "is_any", edge: "ts.type_child", out: "reaches_any" }).text,
		program(
			"Decl reaches_any(Node).",
			"reaches_any(P) :- is_any(P).",
			"reaches_any(P) :- reaches_any(C), ts.type_child(P, C).",
		),
	);
	assert.equal(
		reachesTarget({
			seed: "bad_fn",
			edge: "ts.calls",
			out: "calls_bad",
			includeSeed: false,
			carry: ["Reason"],
		}).text,
		program(
			"Decl calls_bad(Node, Reason).",
			"calls_bad(P, V1) :- bad_fn(C, V1), ts.calls(P, C).",
			"calls_bad(P, V1) :- calls_bad(C, V1), ts.calls(P, C).",
		),
	);
	assert.equal(
		reachesTarget({
			seed: "ts.module",
			edge: "ts.module_imports",
			out: "imports_mod",
			carry: ["Tag", "Scope"],
		}).text,
		program(
			"Decl imports_mod(Node, Tag, Scope).",
			"imports_mod(P, V1, V2) :- ts.module(P, V1, V2).",
			"imports_mod(P, V1, V2) :- imports_mod(C, V1, V2), ts.module_imports(P, C).",
		),
	);
});

test("reachesFrom and reachesTarget return frozen fragments that dl inserts unchanged", () => {
	for (const fragment of [
		reachesFrom({ root: "entry", edge: "ts.calls", out: "from_entry" }),
		reachesTarget({ seed: "target", edge: "ts.type_child", out: "reaches_target" }),
	]) {
		assert.ok(Object.isFrozen(fragment));
		assert.deepEqual(Object.keys(fragment).sort(), ["__lintaiKind", "text"]);
		assert.equal(fragment.__lintaiKind, "fragment");
		assert.equal(dl`a.\n${fragment}b.`.text, `a.\n${fragment.text}b.`);
	}
});

test("reachesFrom and reachesTarget enforce three-tier predicate validation", () => {
	for (const validInput of ["a", "a1", "a_b", "ts.calls", "ts.type_child", "app.edge_1"]) {
		assert.doesNotThrow(() =>
			reachesFrom({ root: validInput, edge: "e", out: "out_pred" }),
		);
		assert.doesNotThrow(() =>
			reachesFrom({ root: "r", edge: validInput, out: "out_pred" }),
		);
		assert.doesNotThrow(() =>
			reachesTarget({ seed: validInput, edge: "e", out: "out_pred" }),
		);
		assert.doesNotThrow(() =>
			reachesTarget({ seed: "s", edge: validInput, out: "out_pred" }),
		);
	}

	const badInputs = [
		"",
		"Upper",
		"1st",
		"has-dash",
		"a__b",
		"out__child",
		"ts.out__child",
		"a__b.c",
		"a.b.c",
		".a",
		"a.",
		"ts.Calls",
		"Ts.calls",
		"ts.1a",
		"name\n",
		42,
		undefined,
	];
	for (const bad of badInputs) {
		assert.throws(
			() => reachesFrom({ root: bad as never, edge: "ts.calls", out: "out_pred" }),
			(error: unknown) =>
				error instanceof TypeError && error.message.startsWith("reachesFrom: option root "),
		);
		assert.throws(
			() => reachesFrom({ root: "entry", edge: bad as never, out: "out_pred" }),
			(error: unknown) =>
				error instanceof TypeError && error.message.startsWith("reachesFrom: option edge "),
		);
		assert.throws(
			() => reachesTarget({ seed: bad as never, edge: "ts.type_child", out: "out_pred" }),
			(error: unknown) =>
				error instanceof TypeError && error.message.startsWith("reachesTarget: option seed "),
		);
		assert.throws(
			() => reachesTarget({ seed: "is_any", edge: bad as never, out: "out_pred" }),
			(error: unknown) =>
				error instanceof TypeError && error.message.startsWith("reachesTarget: option edge "),
		);
	}

	for (const badOut of ["ts.out", "out__child", "Upper", "", "has-dash", undefined, 1]) {
		assert.throws(
			() => reachesFrom({ root: "entry", edge: "ts.calls", out: badOut as never }),
			(error: unknown) =>
				error instanceof TypeError && error.message.startsWith("reachesFrom: option out "),
		);
		assert.throws(
			() => reachesTarget({ seed: "is_any", edge: "ts.type_child", out: badOut as never }),
			(error: unknown) =>
				error instanceof TypeError && error.message.startsWith("reachesTarget: option out "),
		);
	}
});

test("reachesFrom and reachesTarget reject output/input aliases", () => {
	assert.throws(
		() => reachesFrom({ root: "same", edge: "ts.calls", out: "same" }),
		(error: unknown) =>
			error instanceof TypeError && error.message.startsWith("reachesFrom: option out "),
	);
	assert.throws(
		() => reachesFrom({ root: "entry", edge: "same", out: "same" }),
		(error: unknown) =>
			error instanceof TypeError && error.message.startsWith("reachesFrom: option out "),
	);
	assert.throws(
		() => reachesTarget({ seed: "same", edge: "ts.type_child", out: "same" }),
		(error: unknown) =>
			error instanceof TypeError && error.message.startsWith("reachesTarget: option out "),
	);
	assert.throws(
		() => reachesTarget({ seed: "is_any", edge: "same", out: "same" }),
		(error: unknown) =>
			error instanceof TypeError && error.message.startsWith("reachesTarget: option out "),
	);
});

test("reachesFrom and reachesTarget validate boolean options, carry, and options object", () => {
	for (const helper of [reachesFrom, reachesTarget]) {
		for (const value of [undefined, null, "options", 1, []]) {
			assert.throws(
				() => helper(value as never),
				(error: unknown) =>
					error instanceof TypeError &&
					error.message.startsWith(`${helper.name}: options must be an object`),
			);
		}
	}

	for (const badBool of ["true", 1, null, {}]) {
		assert.throws(
			() => reachesFrom({ root: "r", edge: "e", out: "o", includeRoot: badBool as never }),
			(error: unknown) =>
				error instanceof TypeError && error.message.startsWith("reachesFrom: option includeRoot "),
		);
		assert.throws(
			() => reachesFrom({ root: "r", edge: "e", out: "o", keepRoot: badBool as never }),
			(error: unknown) =>
				error instanceof TypeError && error.message.startsWith("reachesFrom: option keepRoot "),
		);
		assert.throws(
			() => reachesTarget({ seed: "s", edge: "e", out: "o", includeSeed: badBool as never }),
			(error: unknown) =>
				error instanceof TypeError &&
				error.message.startsWith("reachesTarget: option includeSeed "),
		);
	}

	for (const badCarry of [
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
			() => reachesFrom({ root: "r", edge: "e", out: "o", carry: badCarry as never }),
			(error: unknown) =>
				error instanceof TypeError && error.message.startsWith("reachesFrom: option carry"),
		);
		assert.throws(
			() => reachesTarget({ seed: "s", edge: "e", out: "o", carry: badCarry as never }),
			(error: unknown) =>
				error instanceof TypeError && error.message.startsWith("reachesTarget: option carry"),
		);
	}
});

test("internal reachability builder is not part of public SDK exports", () => {
	assert.equal("buildReachesTarget" in sdk, false);
	assert.equal("buildReachesTarget" in tsSdk, false);
});

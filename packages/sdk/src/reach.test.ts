import assert from "node:assert/strict";
import test from "node:test";

import { reachesFrom, reachesTarget } from "./index.js";
import { typeReaches } from "./ts.js";

const program = (...lines: string[]) => `${lines.join("\n")}\n`;
const typeError = (prefix: string) => (error: unknown) =>
	error instanceof TypeError && error.message.startsWith(prefix);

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
			"reaches_any(R) :- is_any(R).",
			"reaches_any(Next) :- reaches_any(Curr), ts.type_child(Next, Curr).",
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
			"calls_bad(Next, V1) :- bad_fn(R, V1), ts.calls(Next, R).",
			"calls_bad(Next, V1) :- calls_bad(Curr, V1), ts.calls(Next, Curr).",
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
			"imports_mod(R, V1, V2) :- ts.module(R, V1, V2).",
			"imports_mod(Next, V1, V2) :- imports_mod(Curr, V1, V2), ts.module_imports(Next, Curr).",
		),
	);
});

test("reachesFrom and reachesTarget enforce three-tier predicate validation", () => {
	for (const validInput of ["a", "a1", "a_b", "ts.calls", "ts.type_child", "app.edge_1"]) {
		assert.doesNotThrow(() => reachesFrom({ root: validInput, edge: "e", out: "out_pred" }));
		assert.doesNotThrow(() => reachesFrom({ root: "r", edge: validInput, out: "out_pred" }));
		assert.doesNotThrow(() => reachesTarget({ seed: validInput, edge: "e", out: "out_pred" }));
		assert.doesNotThrow(() => reachesTarget({ seed: "s", edge: validInput, out: "out_pred" }));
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
			typeError("reachesFrom: option root "),
		);
		assert.throws(
			() => reachesFrom({ root: "entry", edge: bad as never, out: "out_pred" }),
			typeError("reachesFrom: option edge "),
		);
		assert.throws(
			() => reachesTarget({ seed: bad as never, edge: "ts.type_child", out: "out_pred" }),
			typeError("reachesTarget: option seed "),
		);
		assert.throws(
			() => reachesTarget({ seed: "is_any", edge: bad as never, out: "out_pred" }),
			typeError("reachesTarget: option edge "),
		);
	}

	for (const badOut of ["ts.out", "out__child", "Upper", "", "has-dash", undefined, 1]) {
		assert.throws(
			() => reachesFrom({ root: "entry", edge: "ts.calls", out: badOut as never }),
			typeError("reachesFrom: option out "),
		);
		assert.throws(
			() => reachesTarget({ seed: "is_any", edge: "ts.type_child", out: badOut as never }),
			typeError("reachesTarget: option out "),
		);
	}
});

test("reachesFrom and reachesTarget reject output/input aliases", () => {
	assert.throws(
		() => reachesFrom({ root: "same", edge: "ts.calls", out: "same" }),
		typeError("reachesFrom: option out "),
	);
	assert.throws(
		() => reachesFrom({ root: "entry", edge: "same", out: "same" }),
		typeError("reachesFrom: option out "),
	);
	assert.throws(
		() => reachesTarget({ seed: "same", edge: "ts.type_child", out: "same" }),
		typeError("reachesTarget: option out "),
	);
	assert.throws(
		() => reachesTarget({ seed: "is_any", edge: "same", out: "same" }),
		typeError("reachesTarget: option out "),
	);
});

test("reachability helpers validate boolean options and carry", () => {
	for (const badBool of ["true", 1, null, {}]) {
		assert.throws(
			() => reachesFrom({ root: "r", edge: "e", out: "o", includeRoot: badBool as never }),
			typeError("reachesFrom: option includeRoot "),
		);
		assert.throws(
			() => reachesFrom({ root: "r", edge: "e", out: "o", keepRoot: badBool as never }),
			typeError("reachesFrom: option keepRoot "),
		);
		assert.throws(
			() => reachesTarget({ seed: "s", edge: "e", out: "o", includeSeed: badBool as never }),
			typeError("reachesTarget: option includeSeed "),
		);
	}

	const carryHelpers = [
		[
			"reachesFrom",
			(carry: unknown) => reachesFrom({ root: "r", edge: "e", out: "o", carry: carry as never }),
		],
		[
			"reachesTarget",
			(carry: unknown) => reachesTarget({ seed: "s", edge: "e", out: "o", carry: carry as never }),
		],
		[
			"typeReaches",
			(carry: unknown) =>
				typeReaches({ seed: "is_any", out: "reaches_any", carry: carry as never }),
		],
	] as const;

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
		for (const [helper, call] of carryHelpers) {
			assert.throws(() => call(badCarry), typeError(`${helper}: option carry`));
		}
	}
});

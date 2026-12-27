import type { Fragment } from "./index.js";

const unqualifiedPredicatePattern = /^[a-z][a-z0-9_]*$/;
const qualifiedPredicatePattern = /^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)?$/;
const columnNamePattern = /^[A-Z][A-Za-z0-9_]*$/;
const reservedColumnNames = new Set(["Root", "Node", "Type"]);

/**
 * Options of `reachesFrom`. `out` must match `^[a-z][a-z0-9_]*$` and must not contain `__`.
 * `root` and `edge` may be qualified (`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)?$`) and must not
 * contain `__`. `out` must not equal `root` or `edge`.
 */
export type ReachesFromOptions = {
	/**
	 * A predicate whose first argument is a root node; any additional columns must match `carry`
	 * in order.
	 */
	readonly root: string;
	/** A binary edge predicate `edge(From, To)`. */
	readonly edge: string;
	/**
	 * The helper defines `out(Root, Node, ...carry)` when `keepRoot` is `true`, or
	 * `out(Node, ...carry)` when `keepRoot` is `false`.
	 */
	readonly out: string;
	/** Whether to include 0-step root rows (`false` by default for strict 1+ step reachability). */
	readonly includeRoot?: boolean;
	/** Whether to retain the `Root` column in `out` (`true` by default). */
	readonly keepRoot?: boolean;
	/**
	 * Optional extra column names carried from `root` to `out`. Each name must match
	 * `^[A-Z][A-Za-z0-9_]*$`, must not repeat, and must not be `"Root"`, `"Node"` or `"Type"`.
	 */
	readonly carry?: readonly string[];
};

/**
 * Options of `reachesTarget`. `out` must match `^[a-z][a-z0-9_]*$` and must not contain `__`.
 * `seed` and `edge` may be qualified (`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)?$`) and must not
 * contain `__`. `out` must not equal `seed` or `edge`.
 */
export type ReachesTargetOptions = {
	/**
	 * A predicate whose first argument is a target node; any additional columns must match `carry`
	 * in order.
	 */
	readonly seed: string;
	/** A binary edge predicate `edge(Parent, Child)`. */
	readonly edge: string;
	/** The helper defines `out(Node, ...carry)`. */
	readonly out: string;
	/** Whether to include 0-step seed rows (`true` by default). */
	readonly includeSeed?: boolean;
	/**
	 * Optional extra column names carried from `seed` to `out`. Each name must match
	 * `^[A-Z][A-Za-z0-9_]*$`, must not repeat, and must not be `"Root"`, `"Node"` or `"Type"`.
	 */
	readonly carry?: readonly string[];
};

export function show(value: unknown): string {
	if (typeof value === "string") return JSON.stringify(value);
	if (value === null) return "null";
	if (Array.isArray(value)) return "an array";
	return typeof value;
}

export function readOptions(helper: string, value: unknown): Record<string, unknown> {
	if (typeof value !== "object" || value === null || Array.isArray(value)) {
		throw new TypeError(`${helper}: options must be an object, got ${show(value)}`);
	}
	return value as Record<string, unknown>;
}

export function predicateName(
	helper: string,
	option: string,
	value: unknown,
	kind: "unqualified" | "qualified" = "unqualified",
): string {
	const pattern = kind === "qualified" ? qualifiedPredicatePattern : unqualifiedPredicatePattern;
	if (typeof value !== "string" || !pattern.test(value) || value.includes("__")) {
		throw new TypeError(
			`${helper}: option ${option} must be a predicate name that matches ${pattern} and has no "__", got ${show(value)}`,
		);
	}
	return value;
}

function booleanOption(helper: string, option: string, value: unknown, fallback: boolean): boolean {
	if (value === undefined) return fallback;
	if (typeof value === "boolean") return value;
	throw new TypeError(`${helper}: option ${option} must be a boolean, got ${show(value)}`);
}

export function rejectOutputAlias(
	helper: string,
	out: string,
	inputOption: string,
	input: string,
): void {
	if (out === input) {
		throw new TypeError(
			`${helper}: option out must not match option ${inputOption} (${JSON.stringify(out)})`,
		);
	}
}

export function carryColumns(helper: string, value: unknown): string[] {
	if (value === undefined) return [];
	if (!Array.isArray(value)) {
		throw new TypeError(
			`${helper}: option carry must be an array of column names, got ${show(value)}`,
		);
	}
	const seen = new Set<string>();
	const columns: string[] = [];
	for (let index = 0; index < value.length; index++) {
		const item: unknown = value[index];
		if (typeof item !== "string" || !columnNamePattern.test(item)) {
			throw new TypeError(
				`${helper}: option carry[${index}] must be a column name that matches ${columnNamePattern}, got ${show(item)}`,
			);
		}
		if (reservedColumnNames.has(item)) {
			throw new TypeError(`${helper}: option carry[${index}] must not be ${JSON.stringify(item)}`);
		}
		if (seen.has(item)) {
			throw new TypeError(
				`${helper}: option carry[${index}] duplicates column name ${JSON.stringify(item)}`,
			);
		}
		seen.add(item);
		columns.push(item);
	}
	return columns;
}

export function fragment(lines: readonly string[]): Fragment {
	return Object.freeze({ __lintaiKind: "fragment", text: `${lines.join("\n")}\n` });
}

export type PropagationSpec = {
	readonly seed: string;
	readonly edge: string;
	readonly out: string;
	readonly direction: "forward" | "backward";
	readonly includeSeed: boolean;
	readonly keepSeed: boolean;
	readonly carry: readonly string[];
	readonly seedColumn?: string;
	readonly nodeColumn?: string;
};

export function buildPropagation(spec: PropagationSpec): Fragment {
	const {
		seed,
		edge,
		out,
		direction,
		includeSeed,
		keepSeed,
		carry,
		seedColumn = "Root",
		nodeColumn = "Node",
	} = spec;
	const clauseVars = carry.map((_, index) => `V${index + 1}`);
	const declArgs = keepSeed ? [seedColumn, nodeColumn, ...carry] : [nodeColumn, ...carry];
	const outArgs = (node: string) =>
		(keepSeed ? ["R", node, ...clauseVars] : [node, ...clauseVars]).join(", ");
	const seedArgs = (node: string) => [node, ...clauseVars].join(", ");
	const edgeAtom = (from: string, to: string) =>
		direction === "forward" ? `${edge}(${from}, ${to})` : `${edge}(${to}, ${from})`;
	const baseClause = includeSeed
		? `${out}(${outArgs("R")}) :- ${seed}(${seedArgs("R")}).`
		: `${out}(${outArgs("Next")}) :- ${seed}(${seedArgs("R")}), ${edgeAtom("R", "Next")}.`;
	const recClause = `${out}(${outArgs("Next")}) :- ${out}(${outArgs("Curr")}), ${edgeAtom("Curr", "Next")}.`;
	return fragment([`Decl ${out}(${declArgs.join(", ")}).`, baseClause, recClause]);
}

/**
 * Generates root-seeded forward reachability over `edge(From, To)` without building an all-pairs
 * closure. Defines `out(Root, Node, ...carry)` when `keepRoot` is `true` (default), or
 * `out(Node, ...carry)` when `keepRoot` is `false`.
 */
export function reachesFrom(options: ReachesFromOptions): Fragment {
	const helper = "reachesFrom";
	const given = readOptions(helper, options);
	const root = predicateName(helper, "root", given.root, "qualified");
	const edge = predicateName(helper, "edge", given.edge, "qualified");
	const out = predicateName(helper, "out", given.out);
	rejectOutputAlias(helper, out, "root", root);
	rejectOutputAlias(helper, out, "edge", edge);
	const includeRoot = booleanOption(helper, "includeRoot", given.includeRoot, false);
	const keepRoot = booleanOption(helper, "keepRoot", given.keepRoot, true);
	const carry = carryColumns(helper, given.carry);
	return buildPropagation({
		seed: root,
		edge,
		out,
		direction: "forward",
		includeSeed: includeRoot,
		keepSeed: keepRoot,
		carry,
	});
}

/**
 * Generates target-propagated backward reachability over `edge(Parent, Child)` without building
 * an all-pairs closure. Defines `out(Node, ...carry)`.
 */
export function reachesTarget(options: ReachesTargetOptions): Fragment {
	const helper = "reachesTarget";
	const given = readOptions(helper, options);
	const seed = predicateName(helper, "seed", given.seed, "qualified");
	const edge = predicateName(helper, "edge", given.edge, "qualified");
	const out = predicateName(helper, "out", given.out);
	rejectOutputAlias(helper, out, "seed", seed);
	rejectOutputAlias(helper, out, "edge", edge);
	const includeSeed = booleanOption(helper, "includeSeed", given.includeSeed, true);
	const carry = carryColumns(helper, given.carry);
	return buildPropagation({
		seed,
		edge,
		out,
		direction: "backward",
		includeSeed,
		keepSeed: false,
		carry,
	});
}

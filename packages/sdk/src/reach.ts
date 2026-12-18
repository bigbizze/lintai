import type { Fragment } from "./index.js";

const outputPredicatePattern = /^[a-z][a-z0-9_]*$/;
const inputPredicatePattern = /^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)?$/;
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

export type InternalReachesTargetOptions = {
	readonly helper: string;
	readonly seed: unknown;
	readonly edge: unknown;
	readonly out: unknown;
	readonly includeSeed?: unknown;
	readonly carry?: unknown;
	readonly nodeColumn?: "Node" | "Type";
	readonly parentVar?: string;
	readonly childVar?: string;
	readonly allowInternalEdge?: boolean;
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

export function outputPredicateName(helper: string, option: string, value: unknown): string {
	if (typeof value !== "string" || !outputPredicatePattern.test(value) || value.includes("__")) {
		throw new TypeError(
			`${helper}: option ${option} must be a predicate name that matches ${outputPredicatePattern} and has no "__", got ${show(value)}`,
		);
	}
	return value;
}

export function inputPredicateName(helper: string, option: string, value: unknown): string {
	if (typeof value !== "string" || !inputPredicatePattern.test(value) || value.includes("__")) {
		throw new TypeError(
			`${helper}: option ${option} must be a predicate name that matches ${inputPredicatePattern} and has no "__", got ${show(value)}`,
		);
	}
	return value;
}

function internalEdgePredicateName(helper: string, option: string, value: unknown): string {
	if (typeof value !== "string" || !inputPredicatePattern.test(value)) {
		throw new TypeError(
			`${helper}: option ${option} must be a predicate name that matches ${inputPredicatePattern}, got ${show(value)}`,
		);
	}
	return value;
}

function booleanOption(helper: string, option: string, value: unknown, fallback: boolean): boolean {
	if (value === undefined) return fallback;
	if (typeof value === "boolean") return value;
	throw new TypeError(`${helper}: option ${option} must be a boolean, got ${show(value)}`);
}

function rejectOutputAlias(helper: string, out: string, inputOption: string, input: string): void {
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

/**
 * Generates root-seeded forward reachability over `edge(From, To)` without building an all-pairs
 * closure. Defines `out(Root, Node, ...carry)` when `keepRoot` is `true` (default), or
 * `out(Node, ...carry)` when `keepRoot` is `false`.
 */
export function reachesFrom(options: ReachesFromOptions): Fragment {
	const helper = "reachesFrom";
	const given = readOptions(helper, options);
	const root = inputPredicateName(helper, "root", given.root);
	const edge = inputPredicateName(helper, "edge", given.edge);
	const out = outputPredicateName(helper, "out", given.out);
	rejectOutputAlias(helper, out, "root", root);
	rejectOutputAlias(helper, out, "edge", edge);
	const includeRoot = booleanOption(helper, "includeRoot", given.includeRoot, false);
	const keepRoot = booleanOption(helper, "keepRoot", given.keepRoot, true);
	const carry = carryColumns(helper, given.carry);
	const clauseVars = carry.map((_, index) => `V${index + 1}`);
	const declArgs = keepRoot ? ["Root", "Node", ...carry] : ["Node", ...carry];
	const rootArgs = ["R", ...clauseVars].join(", ");
	if (keepRoot) {
		const baseClause = includeRoot
			? `${out}(${["R", "R", ...clauseVars].join(", ")}) :- ${root}(${rootArgs}).`
			: `${out}(${["R", "Next", ...clauseVars].join(", ")}) :- ${root}(${rootArgs}), ${edge}(R, Next).`;
		const recClause = `${out}(${["R", "Next", ...clauseVars].join(", ")}) :- ${out}(${["R", "Curr", ...clauseVars].join(", ")}), ${edge}(Curr, Next).`;
		return fragment([`Decl ${out}(${declArgs.join(", ")}).`, baseClause, recClause]);
	}
	const baseClause = includeRoot
		? `${out}(${rootArgs}) :- ${root}(${rootArgs}).`
		: `${out}(${["Next", ...clauseVars].join(", ")}) :- ${root}(${rootArgs}), ${edge}(R, Next).`;
	const recClause = `${out}(${["Next", ...clauseVars].join(", ")}) :- ${out}(${["Curr", ...clauseVars].join(", ")}), ${edge}(Curr, Next).`;
	return fragment([`Decl ${out}(${declArgs.join(", ")}).`, baseClause, recClause]);
}

export function buildReachesTarget(options: InternalReachesTargetOptions): Fragment {
	const helper = options.helper;
	const seed = inputPredicateName(helper, "seed", options.seed);
	const edge = options.allowInternalEdge
		? internalEdgePredicateName(helper, "edge", options.edge)
		: inputPredicateName(helper, "edge", options.edge);
	const out = outputPredicateName(helper, "out", options.out);
	rejectOutputAlias(helper, out, "seed", seed);
	rejectOutputAlias(helper, out, "edge", edge);
	const includeSeed = booleanOption(helper, "includeSeed", options.includeSeed, true);
	const carry = carryColumns(helper, options.carry);
	const nodeColumn = options.nodeColumn ?? "Node";
	const parentVar = options.parentVar ?? "P";
	const childVar = options.childVar ?? "C";
	const clauseVars = carry.map((_, index) => `V${index + 1}`);
	const declArgs = [nodeColumn, ...carry].join(", ");
	const parentArgs = [parentVar, ...clauseVars].join(", ");
	const childArgs = [childVar, ...clauseVars].join(", ");
	const baseClause = includeSeed
		? `${out}(${parentArgs}) :- ${seed}(${parentArgs}).`
		: `${out}(${parentArgs}) :- ${seed}(${childArgs}), ${edge}(${parentVar}, ${childVar}).`;
	const recClause = `${out}(${parentArgs}) :- ${out}(${childArgs}), ${edge}(${parentVar}, ${childVar}).`;
	return fragment([`Decl ${out}(${declArgs}).`, baseClause, recClause]);
}

/**
 * Generates target-propagated backward reachability over `edge(Parent, Child)` without building
 * an all-pairs closure. Defines `out(Node, ...carry)`.
 */
export function reachesTarget(options: ReachesTargetOptions): Fragment {
	const helper = "reachesTarget";
	const given = readOptions(helper, options);
	return buildReachesTarget({
		helper,
		seed: given.seed,
		edge: given.edge,
		out: given.out,
		includeSeed: given.includeSeed,
		carry: given.carry,
	});
}

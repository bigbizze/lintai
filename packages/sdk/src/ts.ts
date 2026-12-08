import { type Fragment, type Name, dl } from "./index.js";

const predicateNamePattern = /^[a-z][a-z0-9_]*$/;

/**
 * Options of `resolveExportedDecl`. Every option that names a predicate must match
 * `^[a-z][a-z0-9_]*$` and must not contain `__`. Helpers name their internal predicates
 * `<output>__<suffix>`, so `__` is reserved for them.
 */
export type ResolveExportedDeclOptions = {
	/** A predicate that you declare with three arguments: entry, file and exported name. */
	readonly entries: string;
	/** The export space to search: `dl.name("type")` or `dl.name("value")`. */
	readonly space: Name;
	/** The declaration kinds that an export may point to, for example `dl.name("interface")`. */
	readonly kinds: readonly Name[];
	/** The helper defines `target(Entry, Declaration)`. */
	readonly target: string;
	/** The helper defines `issue(Entry, Reason)`. */
	readonly issue: string;
	/** The helper defines `uncertain()`. It holds when `issue` has a row. */
	readonly uncertain: string;
};

/** Options of `scopedCallSites`. The naming rules of `ResolveExportedDeclOptions` apply. */
export type ScopedCallSitesOptions = {
	/** A predicate that you declare with one argument: file. */
	readonly scope: string;
	/** The helper defines `out(Site, File)`. */
	readonly out: string;
};

/** Options of `callDeclarationIssues`. The naming rules of `ResolveExportedDeclOptions` apply. */
export type CallDeclarationIssuesOptions = {
	/** A predicate with two arguments: site and file. Normally the `out` of `scopedCallSites`. */
	readonly sites: string;
	/** The helper defines `issue(Site, File, Reason)`. */
	readonly issue: string;
};

function show(value: unknown): string {
	if (typeof value === "string") return JSON.stringify(value);
	if (value === null) return "null";
	if (Array.isArray(value)) return "an array";
	return typeof value;
}

function readOptions(helper: string, value: unknown): Record<string, unknown> {
	if (typeof value !== "object" || value === null || Array.isArray(value)) {
		throw new TypeError(`${helper}: options must be an object, got ${show(value)}`);
	}
	return value as Record<string, unknown>;
}

// The caller's predicate names go into the text as they are. An interpolated string in `dl`
// would become a quoted constant.
function predicateName(helper: string, option: string, value: unknown): string {
	if (typeof value !== "string" || !predicateNamePattern.test(value) || value.includes("__")) {
		throw new TypeError(
			`${helper}: option ${option} must be a predicate name that matches ${predicateNamePattern} and has no "__", got ${show(value)}`,
		);
	}
	return value;
}

// A `Name` is a plain tagged object, so its value is checked again before it goes into the text.
function nameValue(helper: string, option: string, value: unknown): string {
	const raw =
		typeof value === "object" &&
		value !== null &&
		(value as { __lintaiKind?: unknown }).__lintaiKind === "name"
			? (value as { value?: unknown }).value
			: undefined;
	try {
		return dl.name(raw as string).value;
	} catch {
		throw new TypeError(
			`${helper}: option ${option} must be a name made with dl.name(), got ${show(value)}`,
		);
	}
}

function exportSpace(helper: string, value: unknown): string {
	const space = nameValue(helper, "space", value);
	if (space !== "type" && space !== "value") {
		throw new TypeError(
			`${helper}: option space must be dl.name("type") or dl.name("value"), got dl.name(${JSON.stringify(space)})`,
		);
	}
	return space;
}

function declarationKinds(helper: string, value: unknown): string[] {
	if (!Array.isArray(value) || value.length === 0) {
		throw new TypeError(
			`${helper}: option kinds must be a non-empty array of names made with dl.name()`,
		);
	}
	return [
		...new Set(Array.from(value, (kind, index) => nameValue(helper, `kinds[${index}]`, kind))),
	];
}

function fragment(lines: readonly string[]): Fragment {
	return Object.freeze({ __lintaiKind: "fragment", text: `${lines.join("\n")}\n` });
}

/**
 * Resolves exported names to declarations and reports each way in which the evidence can be
 * missing. Every `entries` row (entry, file, exported name) is checked on its own, and each
 * target and issue row carries the entry that it applies to.
 *
 * Defines `target`, `issue` and `uncertain`, and the internal predicates `target__binding`,
 * `target__bound` and `target__has_target`. The rows of `issue` are one of these reasons:
 * "missing export", "export inventory incomplete", "export incomplete", "missing export target",
 * "missing or unsupported declaration" and "declaration incomplete".
 */
export function resolveExportedDecl(options: ResolveExportedDeclOptions): Fragment {
	const helper = "resolveExportedDecl";
	const given = readOptions(helper, options);
	const entries = predicateName(helper, "entries", given.entries);
	const space = exportSpace(helper, given.space);
	const kinds = declarationKinds(helper, given.kinds);
	const target = predicateName(helper, "target", given.target);
	const issue = predicateName(helper, "issue", given.issue);
	const uncertain = predicateName(helper, "uncertain", given.uncertain);
	return fragment([
		`Decl ${target}__binding(Entry, Export).`,
		`${target}__binding(E, X) :- ${entries}(E, F, N), ts.module_path(M, F), ts.module_export(X, M, N, /${space}).`,
		`Decl ${target}__bound(Entry, File, Name).`,
		`${target}__bound(E, F, N) :- ${entries}(E, F, N), ts.module_path(M, F), ts.module_export(_, M, N, /${space}).`,
		`Decl ${target}__has_target(Export).`,
		`${target}__has_target(X) :- ${target}__binding(_, X), ts.export_target(X, _).`,
		`Decl ${target}(Entry, Declaration).`,
		...kinds.map(
			(kind) =>
				`${target}(E, D) :- ${target}__binding(E, X), ts.export_target(X, D), ts.declaration(D, _, /${kind}).`,
		),
		`Decl ${issue}(Entry, Reason).`,
		`${issue}(E, "missing export") :- ${entries}(E, F, N), !${target}__bound(E, F, N).`,
		`${issue}(E, "export inventory incomplete") :- ${entries}(E, F, _), ts.module_path(M, F), ts.module_exports_incomplete(M, _).`,
		`${issue}(E, "export incomplete") :- ${target}__binding(E, X), ts.export_incomplete(X, _).`,
		`${issue}(E, "missing export target") :- ${target}__binding(E, X), !${target}__has_target(X).`,
		`${issue}(E, "missing or unsupported declaration") :- ${target}__binding(E, X), ts.export_target(X, D), !${target}(E, D).`,
		`${issue}(E, "declaration incomplete") :- ${target}(E, D), ts.declaration_metadata_incomplete(D, _).`,
		`Decl ${uncertain}().`,
		`${uncertain}() :- ${issue}(_, _).`,
	]);
}

/**
 * Collects every supported call site in the files of `scope`, including module-level calls and
 * calls without an attributable owner. Defines `out(Site, File)`.
 */
export function scopedCallSites(options: ScopedCallSitesOptions): Fragment {
	const helper = "scopedCallSites";
	const given = readOptions(helper, options);
	const scope = predicateName(helper, "scope", given.scope);
	const out = predicateName(helper, "out", given.out);
	return fragment([
		`Decl ${out}(Site, File).`,
		`${out}(S, F) :- ${scope}(F), ts.site(S, F), ts.call_site(S).`,
	]);
}

/**
 * Reports the sites of `sites` whose declared callee is missing or not fully known. Defines
 * `issue(Site, File, Reason)` and the internal predicates `issue__declared` and
 * `issue__incomplete`. Incomplete reasons are passed through as strings without the leading
 * slash; a site with neither declaration nor incompleteness gets "missing declaration".
 */
export function callDeclarationIssues(options: CallDeclarationIssuesOptions): Fragment {
	const helper = "callDeclarationIssues";
	const given = readOptions(helper, options);
	const sites = predicateName(helper, "sites", given.sites);
	const issue = predicateName(helper, "issue", given.issue);
	return fragment([
		`Decl ${issue}__declared(Site).`,
		`${issue}__declared(S) :- ${sites}(S, _), ts.call_declaration(S, _).`,
		`Decl ${issue}__incomplete(Site).`,
		`${issue}__incomplete(S) :- ${sites}(S, _), ts.call_declaration_incomplete(S, _).`,
		`Decl ${issue}(Site, File, Reason).`,
		`${issue}(S, F, Reason) :- ${sites}(S, F), ts.call_declaration_incomplete(S, R), Reason = fn:string:replace(fn:name:to_string(R), "/", "", 1).`,
		`${issue}(S, F, "missing declaration") :- ${sites}(S, F), !${issue}__declared(S), !${issue}__incomplete(S).`,
	]);
}

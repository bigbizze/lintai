import { spawnSync } from "node:child_process";
import { constants, accessSync, existsSync, readFileSync, realpathSync, statSync } from "node:fs";
import path from "node:path";

import { FrameDecoder, encodeFrame } from "./frames.js";
import { type ServeTransport, spawnNativeServe } from "./transport.js";

/** The kind of a finding that a rule's violation produces. */
export const architectureViolation = "architecture_violation";

export type Finding = {
	ruleId: string;
	assertionId: string;
	/** The diagnostic kind. Kinds this client does not know are passed through. */
	kind: string;
	severity: "error" | "warning";
	message: string;
	range?: [number, number, number, number];
};

export type RuleSeverity = "error" | "warning" | "off";
export type RuleStatus = { id: string; severity: RuleSeverity };

export type LintaiOptions = {
	enabled?: boolean;
	operation?: "live" | "invocation";
	binary?: string;
	workspaceRoot?: string;
	factLimit?: number;
	ruleWorkers?: number;
	rulesLock?: string;
	suppressionsLocation?: string;
};

export type FileAnalysis = { file: string; sourceDigest: string; findings: Finding[] };
/**
 * Every document of one analysis, and every rule of the analyzed pack. A file
 * is relative to physicalRoot inside it.
 */
export type WorkspaceAnalysis = {
	problems: string[];
	physicalRoot: string;
	rules: RuleStatus[];
	files: FileAnalysis[];
};
/** One document of an analysis and its workspace problems. */
export type DocumentAnalysis = {
	problems: string[];
	sourceDigest: string;
	findings: Finding[];
};

export const protocolVersion = 7;
type Response = {
	jsonrpc: string;
	id: number;
	result?: unknown;
	error?: { code: number; message: string };
};
export type SpawnServe = (binary: string, args: string[], cwd: string) => ServeTransport;

/** A recoverable workspace analysis failure reported by the server. */
export class AnalysisError extends Error {}

/** One rule of the pack on disk, as `lintai rules --json` lists it. */
export type ListedRule = { id: string; path: string; severity: RuleSeverity };
/** A rule file that did not load. A duplicate or malformed rule carries its ID. */
export type RuleListError = { path: string; id?: string; message: string };
export type RuleListing = { rules: ListedRule[]; errors: RuleListError[] };

/** `lintai rules --json` failed or returned something that is not a listing. */
export class RuleListingError extends Error {}

/** A locked project has no rule pack, and a locked project never builds one. */
export class MissingRulePackError extends RuleListingError {}

const rulePackPath = path.join(".lintai", "rules.json");

export class LintAIClient {
	private transport?: ServeTransport;
	private executable?: string;
	private decoder = new FrameDecoder();
	private nextID = 1;
	private disposed = false;
	private readonly exit = () => this.dispose();
	private readonly options: LintaiOptions & { workspaceRoot: string; workspaceAlias: string };

	constructor(
		options: LintaiOptions & { workspaceRoot: string },
		private readonly spawnServe: SpawnServe = spawnNativeServe,
	) {
		const workspaceAlias = path.resolve(options.workspaceRoot);
		let workspaceRoot: string;
		try {
			workspaceRoot = realpathSync.native(workspaceAlias);
			if (!statSync(workspaceRoot).isDirectory()) throw new Error("is not a directory");
		} catch (error) {
			throw new Error(
				`workspace root ${workspaceAlias}: ${error instanceof Error ? error.message : error}`,
				{ cause: error },
			);
		}
		const rebase = (value: string | undefined) => {
			if (!value || !path.isAbsolute(value)) return value;
			const relative = path.relative(workspaceAlias, value);
			return relative !== ".." &&
				!relative.startsWith(`..${path.sep}`) &&
				!path.isAbsolute(relative)
				? path.join(workspaceRoot, relative)
				: value;
		};
		this.options = Object.freeze({
			...options,
			workspaceRoot,
			workspaceAlias,
			binary: rebase(options.binary),
			rulesLock: rebase(options.rulesLock),
			suppressionsLocation: rebase(options.suppressionsLocation),
		});
	}

	/** The physical directory selected when this client was constructed. */
	get workspaceRoot(): string {
		return this.options.workspaceRoot;
	}

	/** Analyzes the saved workspace once and returns every document. */
	getWorkspace(): WorkspaceAnalysis {
		return this.analyze("diagnostics/workspace", {}, isWorkspace);
	}

	/** Analyzes the saved workspace once and returns the document at a physical path. */
	getDocument(file: string): DocumentAnalysis {
		return this.analyze("diagnostics/document", { file }, isDocument);
	}

	/**
	 * Lists the rules of the pack with `lintai rules --json`, which starts no
	 * server. Without a rules lock the command rebuilds a stale pack first. With
	 * one it never builds and verifies the pack digest before listing.
	 */
	listRules(): RuleListing {
		if (this.disposed) throw new Error("lintai client is disposed");
		const { workspaceRoot, binary, rulesLock } = this.options;
		const executable = binary ?? findBinary(workspaceRoot);
		const args = ["rules", "--json", "--workspace-root", workspaceRoot];
		if (rulesLock) args.push("--rules-lock", rulesLock);
		const result = spawnSync(executable, args, {
			cwd: workspaceRoot,
			encoding: "utf8",
			maxBuffer: 64 * 1024 * 1024,
			timeout: 60_000,
			stdio: ["ignore", "pipe", "pipe"],
		});
		const command = `lintai rules (${executable})`;
		if (result.error) throw new RuleListingError(`${command} failed: ${result.error.message}`);
		if (result.status !== 0) {
			if (rulesLock && !existsSync(path.join(workspaceRoot, rulePackPath))) {
				throw new MissingRulePackError(
					`rulesLock is set, so lintai never builds the rule pack, and ${path.join(workspaceRoot, rulePackPath)} does not exist. Run lintai build-rules, then retry with the existing lock.`,
				);
			}
			const stderr = result.stderr.trim();
			throw new RuleListingError(
				`${command} ${result.status === null ? `stopped on signal ${result.signal}` : `exited with status ${result.status}`}${stderr ? `: ${stderr}` : ""}`,
			);
		}
		let listing: unknown;
		try {
			listing = JSON.parse(result.stdout);
		} catch (error) {
			throw new RuleListingError(
				`${command} returned invalid JSON: ${error instanceof Error ? error.message : error}`,
			);
		}
		const problem = listingProblem(listing);
		if (problem) throw new RuleListingError(`${command} returned an invalid listing: ${problem}`);
		return listing as RuleListing;
	}

	private analyze<T>(method: string, params: unknown, valid: (value: unknown) => value is T): T {
		if (this.disposed) throw new Error("lintai client is disposed");
		const {
			workspaceRoot,
			workspaceAlias,
			binary,
			ruleWorkers,
			factLimit,
			rulesLock,
			suppressionsLocation,
		} = this.options;
		try {
			if (!this.transport) {
				this.executable = binary ?? findBinary(workspaceRoot);
				this.transport = this.spawnServe(this.executable, ["serve"], workspaceRoot);
				process.once("exit", this.exit);
				const result = this.request("initialize", {
					protocolVersion,
					workspaceRoot,
					workspaceAlias,
					ruleWorkers,
					factLimit,
					rulesLock,
					suppressionsLocation,
				}) as { protocolVersion: number };
				if (result?.protocolVersion !== protocolVersion) {
					throw new Error(
						`incompatible lintai serve protocol: expected ${protocolVersion}, received ${result?.protocolVersion}`,
					);
				}
			}
			const result = this.request(method, params);
			if (!valid(result)) throw new Error(`invalid lintai ${method} response`);
			return result;
		} catch (error) {
			if (error instanceof AnalysisError) throw error;
			this.disconnect(true);
			throw new Error(
				`lintai serve (${this.executable ?? binary ?? "lintai"}) failed: ${error instanceof Error ? error.message : error}`,
				{ cause: error },
			);
		}
	}

	private request(method: string, params: unknown): unknown {
		const transport = this.transport;
		if (!transport) throw new Error("lintai serve is disconnected");
		const id = this.nextID++;
		const deadline = Date.now() + 60_000;
		transport.write(encodeFrame({ jsonrpc: "2.0", id, method, params }), deadline);
		while (Date.now() < deadline) {
			const messages = this.decoder.push(transport.read(deadline));
			if (!messages.length) continue;
			const response = messages[0] as Response;
			if (
				messages.length !== 1 ||
				response?.jsonrpc !== "2.0" ||
				response.id !== id ||
				(response.error === undefined) === (response.result === undefined)
			) {
				throw new Error(`invalid lintai serve response to ${method}`);
			}
			if (response.error !== undefined) {
				if (typeof response.error?.message !== "string" || typeof response.error?.code !== "number")
					throw new Error(`invalid lintai serve error for ${method}`);
				if (method.startsWith("diagnostics/") && response.error.code === -32010)
					throw new AnalysisError(response.error.message);
				throw new Error(`${method}: ${response.error.message}`);
			}
			return response.result;
		}
		throw new Error(`lintai serve ${method} timed out`);
	}

	private disconnect(failed: boolean) {
		process.off("exit", this.exit);
		if (this.transport) {
			if (!failed) {
				try {
					this.transport.write(
						encodeFrame({ jsonrpc: "2.0", id: this.nextID++, method: "shutdown", params: {} }),
						Date.now() + 1000,
					);
				} catch {
					/* Closing the pipe also ends the session. */
				}
			}
			this.transport.close(failed);
			this.transport = undefined;
			this.decoder = new FrameDecoder();
		}
	}

	dispose() {
		this.disposed = true;
		this.disconnect(false);
	}
}
const isString = (value: unknown): value is string => typeof value === "string";
const isFinding = (value: unknown): value is Finding => {
	const item = value as Finding;
	return (
		!!item &&
		typeof item === "object" &&
		isString(item.ruleId) &&
		isString(item.assertionId) &&
		isString(item.kind) &&
		(item.severity === "error" || item.severity === "warning") &&
		isString(item.message) &&
		(item.range === undefined ||
			(Array.isArray(item.range) &&
				item.range.length === 4 &&
				item.range.every((n) => Number.isInteger(n) && n >= 1) &&
				(item.range[0] < item.range[2] ||
					(item.range[0] === item.range[2] && item.range[1] <= item.range[3]))))
	);
};

const isDigest = (value: unknown) => isString(value) && /^([0-9a-f]{64})?$/.test(value);
const isProblems = (value: unknown) => Array.isArray(value) && value.every(isString);
const isFindings = (value: unknown) => Array.isArray(value) && value.every(isFinding);

function isDocument(value: unknown): value is DocumentAnalysis {
	const result = value as DocumentAnalysis;
	return (
		!!result &&
		isProblems(result.problems) &&
		isDigest(result.sourceDigest) &&
		isFindings(result.findings)
	);
}

const ruleSeverities: readonly unknown[] = ["error", "warning", "off"];
const isRuleSeverity = (value: unknown): value is RuleSeverity => ruleSeverities.includes(value);
const isRuleStatus = (value: unknown): value is RuleStatus => {
	const item = value as RuleStatus;
	return (
		!!item &&
		typeof item === "object" &&
		isString(item.id) &&
		item.id !== "" &&
		isRuleSeverity(item.severity)
	);
};

function isWorkspace(value: unknown): value is WorkspaceAnalysis {
	const result = value as WorkspaceAnalysis;
	return (
		!!result &&
		isProblems(result.problems) &&
		isString(result.physicalRoot) &&
		Array.isArray(result.rules) &&
		result.rules.every(isRuleStatus) &&
		Array.isArray(result.files) &&
		result.files.every(
			(group) =>
				!!group &&
				isString(group.file) &&
				group.file.trim() !== "" &&
				isDigest(group.sourceDigest) &&
				isFindings(group.findings),
		)
	);
}

// The first reason a value is not the output of `lintai rules --json`, or
// undefined when it is one.
function listingProblem(value: unknown): string | undefined {
	const listing = value as RuleListing;
	if (!listing || typeof listing !== "object") return "it is not an object";
	if (!Array.isArray(listing.rules)) return "rules is not an array";
	for (const [index, item] of listing.rules.entries()) {
		if (!item || typeof item !== "object" || !isString(item.id) || item.id === "")
			return `rules[${index}] has no id`;
		if (!isString(item.path)) return `rules[${index}] has no path`;
		if (!isRuleSeverity(item.severity))
			return `rules[${index}] has no severity of "error", "warning" or "off"`;
	}
	if (!Array.isArray(listing.errors)) return "errors is not an array";
	for (const [index, item] of listing.errors.entries()) {
		if (!item || typeof item !== "object" || !isString(item.path) || !isString(item.message))
			return `errors[${index}] has no path and message`;
		if (item.id !== undefined && !isString(item.id)) return `errors[${index}].id is not a string`;
	}
	return undefined;
}

export function findWorkspaceRoot(from: string): string {
	const markers = ["lintai.toml", "pnpm-workspace.yaml", "lerna.json", "nx.json"];
	let dir = from;
	while (true) {
		for (const marker of markers) {
			if (existsSync(path.join(dir, marker))) {
				return dir;
			}
		}
		if (existsSync(path.join(dir, "package.json"))) {
			try {
				const pkg = JSON.parse(readFileSync(path.join(dir, "package.json"), "utf8")) as {
					workspaces?: unknown;
				};
				if (pkg.workspaces) {
					return dir;
				}
			} catch {
				// ignore
			}
		}
		const parent = path.dirname(dir);
		if (parent === dir) {
			return from;
		}
		dir = parent;
	}
}

function isExecutableFile(file: string): boolean {
	try {
		if (!statSync(file).isFile()) return false;
		if (process.platform !== "win32") accessSync(file, constants.X_OK);
		return true;
	} catch {
		return false;
	}
}

export function findBinary(workspaceRoot: string): string {
	// 1. Local binary in workspace root
	const local = path.join(workspaceRoot, "lintai");
	if (isExecutableFile(local)) {
		return local;
	}
	// 2. Closest node_modules/.bin in or above the workspace root.
	let current = workspaceRoot;
	while (true) {
		const nmBin = path.join(current, "node_modules", ".bin", "lintai");
		if (isExecutableFile(nmBin)) {
			return nmBin;
		}
		const parent = path.dirname(current);
		if (parent === current) {
			break;
		}
		current = parent;
	}
	// 3. Search the current PATH without shell-specific helpers.
	const pathValue = process.env.PATH;
	if (pathValue) {
		for (const entry of pathValue.split(path.delimiter)) {
			const candidate = path.join(entry, "lintai");
			if (isExecutableFile(candidate)) {
				return candidate;
			}
		}
	}
	// 4. Give up — return "lintai" and let spawn fail with a clear error
	return "lintai";
}

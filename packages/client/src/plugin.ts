import { realpathSync } from "node:fs";
import path from "node:path";

import {
	AnalysisError,
	type DocumentAnalysis,
	type FileAnalysis,
	type Finding,
	LintAIClient,
	type LintaiOptions,
	MissingRulePackError,
	type RuleListing,
	type RuleSeverity,
	type RuleStatus,
	type WorkspaceAnalysis,
	architectureViolation,
	findWorkspaceRoot,
} from "./client.js";
import {
	type Report,
	mismatchMessage,
	programLocation,
	sourceDigest,
	toReport,
} from "./reports.js";
import { Spawner } from "./spawner.js";

export type FileContext = {
	physicalFilename: string;
	cwd?: string;
	sourceCode: { text: string; hasBOM: boolean };
	report(report: Report): void;
};

export type CapturedFile = {
	readonly file: string;
	readonly sourceDigest: string;
	readonly findings: readonly Readonly<Finding>[];
};

/** A detached, read-only result of one workspace analysis. */
export type LintaiCapture = {
	readonly problems: readonly string[];
	/** Every rule of the analyzed pack, sorted by ID. Empty when the analysis failed. */
	readonly rules: readonly Readonly<RuleStatus>[];
	readonly files: readonly CapturedFile[];
};

export type LintaiSession = {
	capture(): LintaiCapture;
	dispose(): void;
};

type Document = { readonly sourceDigest: string; readonly findings: readonly Readonly<Finding>[] };

// Each capture's documents by canonical physical path.
type Registered = { byPath: Map<string, CapturedFile> };
const documents = new WeakMap<LintaiCapture, Registered>();

function register(capture: LintaiCapture, registered: Registered) {
	documents.set(capture, registered);
	return capture;
}

function freezeCapture(response: WorkspaceAnalysis): LintaiCapture {
	const byPath = new Map<string, CapturedFile>();
	const files = response.files.map((group: FileAnalysis) => {
		const file: CapturedFile = Object.freeze({
			file: group.file,
			sourceDigest: group.sourceDigest,
			findings: Object.freeze(
				group.findings.map((item) =>
					Object.freeze({
						...item,
						...(item.range ? { range: Object.freeze([...item.range]) } : {}),
					}),
				),
			),
		}) as CapturedFile;
		byPath.set(path.resolve(response.physicalRoot, group.file), file);
		return file;
	});
	const capture = Object.freeze({
		problems: Object.freeze([...response.problems]),
		rules: Object.freeze(
			response.rules.map((item) => Object.freeze({ id: item.id, severity: item.severity })),
		),
		files: Object.freeze(files),
	});
	return register(capture, { byPath });
}

function failedCapture(message: string): LintaiCapture {
	return register(
		Object.freeze({
			problems: Object.freeze([message]),
			rules: Object.freeze([]),
			files: Object.freeze([]),
		}),
		{ byPath: new Map() },
	);
}

// The document the host file names when the callback runs: its canonical
// physical path, or undefined when no file exists there. A relative name is
// based at the host's working directory.
function documentOf(context: FileContext): string | undefined {
	try {
		return realpathSync.native(path.resolve(context.cwd ?? "", context.physicalFilename));
	} catch {
		return undefined;
	}
}

const analysisProblem = (error: unknown) =>
	`[lintai] Could not analyze the workspace: ${error instanceof Error ? error.message : error}`;
const disposedError = (error: unknown) =>
	error instanceof Error && error.message === "lintai session is disposed";

function openSession(options: LintaiOptions, linuxSpawner: boolean, active = true) {
	let relay: Spawner | undefined;
	const useRelay = active && linuxSpawner && process.platform === "linux";
	const client = active
		? new LintAIClient(
				{ ...options, workspaceRoot: options.workspaceRoot ?? findWorkspaceRoot(process.cwd()) },
				useRelay
					? (...args) => {
							if (!relay) throw new Error("lintai helper is unavailable");
							return relay.spawn(...args);
						}
					: undefined,
			)
		: undefined;
	const settings = Object.freeze({ ...options, workspaceRoot: client?.workspaceRoot });
	// The Linux Oxlint helper must start before the host enters rule callbacks,
	// where starting a child can fail.
	if (useRelay) relay = new Spawner();
	let disposed = false;
	const connect = () => {
		if (disposed) throw new Error("lintai session is disposed");
		if (!client) throw new Error("lintai session is disabled");
		return client;
	};
	return {
		settings,
		capture(): LintaiCapture {
			const connected = connect();
			try {
				return freezeCapture(connected.getWorkspace());
			} catch (error) {
				if (error instanceof AnalysisError) return failedCapture(analysisProblem(error));
				throw error;
			}
		},
		document(file: string): DocumentAnalysis {
			return connect().getDocument(file);
		},
		list(): RuleListing {
			return connect().listRules();
		},
		dispose() {
			if (disposed) return;
			disposed = true;
			client?.dispose();
			relay?.dispose();
		},
	};
}

/** Creates a reusable session whose captures are independent detached results. */
export function createLintaiSession(options: LintaiOptions = {}): LintaiSession {
	const session = openSession(options, false);
	return { capture: session.capture, dispose: session.dispose };
}

type Visit = { document?: Document; problems: readonly string[]; mismatch: boolean };

// Ranged findings are shown only when the host text has the captured digest.
// A document without a digest cannot verify its ranges.
function visitDocument(
	problems: readonly string[],
	document: Document | undefined,
	context: FileContext,
): Visit {
	const mismatch = document?.sourceDigest
		? sourceDigest(context.sourceCode) !== document.sourceDigest
		: !!document?.findings.some((item) => item.range);
	return { document, problems, mismatch };
}

function visitCapture(
	capture: LintaiCapture,
	context: FileContext,
	problems: readonly string[],
): Visit {
	const registered = documents.get(capture);
	if (!registered) throw new Error("lintai: not a capture created by createLintaiSession");
	const file = documentOf(context);
	if (file === undefined) return { problems, mismatch: true };
	return visitDocument(problems, registered.byPath.get(file), context);
}

type Level = "error" | "warn" | "off";
const levelOf: Record<RuleSeverity, Level> = { error: "error", warning: "warn", off: "off" };

const analysisName = "analysis";
const orphanSuffix = " (restart the linter to configure this rule separately)";

export type HostRule = {
	meta: { type: "problem"; docs: { description: string }; schema: [] };
	create(context: FileContext): { Program(): void };
};

export type HostRules = {
	/** One rule for each lintai rule in ID order, then `analysis`. Names have no plugin prefix. */
	rules: Record<string, HostRule>;
	/** The levels of a configuration that names every rule, with the `lintai/` prefix. */
	levels: Record<string, Level>;
};

export type HostOptions = {
	/**
	 * Names of the rules the host plugin registers itself. A lintai rule with
	 * one of these IDs gets no host rule, and lintai/analysis reports its findings.
	 */
	reserved?: readonly string[];
	/** Start lintai through the Linux Oxlint helper process. */
	linuxSpawner?: boolean;
};

type Registry = {
	// Rules that get a host rule, sorted by ID.
	rules: readonly RuleStatus[];
	// IDs that the plugin could not register because it uses the name.
	collisions: ReadonlySet<string>;
	// Messages about the plugin's own rules, shown on every file.
	problems: readonly string[];
};

const byId = (left: RuleStatus, right: RuleStatus) =>
	left.id < right.id ? -1 : left.id > right.id ? 1 : 0;

function registryOf(
	entries: readonly (RuleStatus & { path?: string })[],
	problems: readonly string[],
	reserved: ReadonlySet<string>,
): Registry {
	const rules = new Map<string, RuleStatus>();
	const collisions = new Set<string>();
	const messages = [...problems];
	for (const { id, severity, path: file } of entries) {
		if (reserved.has(id) || id === analysisName) {
			if (!collisions.has(id)) {
				collisions.add(id);
				messages.push(
					`[lintai] Rule ${id}${file ? ` (${file})` : ""} has the name of the plugin rule lintai/${id}, so the plugin registers no rule for it and lintai/${analysisName} reports its findings. Rename the rule.`,
				);
			}
		} else if (!rules.has(id)) {
			rules.set(id, { id, severity });
		}
	}
	return { rules: [...rules.values()].sort(byId), collisions, problems: messages };
}

// A rule that failed to load keeps its host rule, so that a configuration
// naming it still loads. lintai/analysis reports the failure.
function registryOfListing(listing: RuleListing, reserved: ReadonlySet<string>): Registry {
	const loaded = new Set(listing.rules.map((item) => item.id));
	const failed = listing.errors.flatMap((item) =>
		item.id && !loaded.has(item.id)
			? [{ id: item.id, severity: "error" as const, path: item.path }]
			: [],
	);
	const messages = listing.errors.map((item) =>
		item.path
			? `[lintai] rule file ${item.path} could not be loaded: ${item.message}`
			: `[lintai] ${item.message}`,
	);
	return registryOf([...listing.rules, ...failed], messages, reserved);
}

// The rules of one file visit share one resolved result, so a visit makes one
// request however many rules are enabled. The first rule to enter Program also
// reports for the others, in the order lintai returned the findings, each
// through the context of the rule that owns it. A host that groups diagnostics
// by rule, as Oxlint does, then still shows a file's findings in lintai's order.
function createRules(
	registry: Registry,
	enabled: boolean,
	resolve: (context: FileContext) => Visit,
): HostRules {
	type Pass = { contexts: Map<string, FileContext>; shown: boolean };
	const passes = new WeakMap<object, Pass>();
	const registered = new Set(registry.rules.map((item) => item.id));
	const show = (contexts: ReadonlyMap<string, FileContext>, visit: Visit) => {
		const analysis = contexts.get(analysisName);
		// Repeat operation-wide problems on every file: a file-local host
		// suppression must not hide a failure of the whole analysis.
		for (const message of registry.problems) analysis?.report({ loc: programLocation, message });
		for (const message of visit.problems) analysis?.report({ loc: programLocation, message });
		if (visit.mismatch) analysis?.report({ loc: programLocation, message: mismatchMessage });
		for (const item of visit.document?.findings ?? []) {
			if (visit.mismatch && item.range) continue;
			const violation = item.kind === architectureViolation;
			if (violation && registered.has(item.ruleId))
				contexts.get(item.ruleId)?.report(toReport(item));
			else
				analysis?.report(
					toReport(item, violation && !registry.collisions.has(item.ruleId) ? orphanSuffix : ""),
				);
		}
	};
	const hostRule = (name: string, description: string): HostRule => ({
		meta: { type: "problem", docs: { description }, schema: [] },
		create(context) {
			// Both hosts create all enabled listeners before entering Program,
			// including when they reuse the same SourceCode object on a later visit.
			let pass = passes.get(context.sourceCode);
			if (!pass || pass.shown || pass.contexts.has(name)) {
				pass = { contexts: new Map(), shown: false };
				passes.set(context.sourceCode, pass);
			}
			pass.contexts.set(name, context);
			const current = pass;
			return {
				Program() {
					if (current.shown) return;
					const visit = resolve(context);
					current.shown = true;
					show(current.contexts, visit);
				},
			};
		},
	});
	const rules: Record<string, HostRule> = {};
	const levels: Record<string, Level> = { [`lintai/${analysisName}`]: enabled ? "error" : "off" };
	for (const { id, severity } of registry.rules) {
		rules[id] = hostRule(id, `Report violations of the lintai rule ${id}`);
		levels[`lintai/${id}`] = levelOf[severity];
	}
	rules[analysisName] = hostRule(
		analysisName,
		"Report lintai analysis failures and findings that no lintai/<id> rule reports",
	);
	return { rules, levels };
}

const bulkWindowMs = 5000;
const bulkDocuments = 25;
const bulkMessage = `[lintai] This process validated the workspace for more than ${bulkDocuments} different files within ${bulkWindowMs / 1000} seconds in live mode. For a command-line run, create the plugin with createCLILintaiPlugin: it analyzes the workspace once. Set LINTAI_SILENCE_HINTS=1 to hide this message.`;

/**
 * Counts the documents a live plugin serves. It writes one message when more
 * than 25 distinct documents are served within 5 seconds, and nothing after
 * that. LINTAI_SILENCE_HINTS=1 turns the message off.
 */
export function createBulkHint(
	write: (message: string) => void = (message) => process.stderr.write(`${message}\n`),
	now: () => number = Date.now,
) {
	const served = new Map<string, number>();
	let done = false;
	return (file: string) => {
		if (done) return;
		const time = now();
		served.set(file, time);
		if (served.size <= bulkDocuments) return;
		for (const [name, at] of served) if (time - at > bulkWindowMs) served.delete(name);
		if (served.size <= bulkDocuments) return;
		done = true;
		served.clear();
		if (process.env.LINTAI_SILENCE_HINTS !== "1") write(bulkMessage);
	};
}

const failedListing = (detail: string) =>
	`lintai rules failed, so the plugin registered no lintai/<id> rule. Fix the problem, then restart the linter or the editor's language server: ${detail}`;

/**
 * Rules that analyze live (one validated request per visit) or once per
 * invocation. They read the rule IDs once, with `lintai rules --json`, when
 * they are created. With a rules lock and no pack on disk, that throws.
 */
export function createLintaiRules(options: LintaiOptions, host: HostOptions = {}) {
	const session = openSession(options, host.linuxSpawner ?? false, options.enabled !== false);
	const { operation } = session.settings;
	const enabled = session.settings.enabled !== false;
	const problemsForHost = (problems: readonly string[]) =>
		problems.map(
			(message) =>
				`[lintai] Workspace ${session.settings.workspaceRoot}: ${message.replace(/^\[lintai\] /, "")}`,
		);
	const reserved = new Set(host.reserved);
	const readRegistry = (): Registry => {
		let listing: RuleListing;
		try {
			listing = session.list();
		} catch (error) {
			if (error instanceof MissingRulePackError) throw error;
			const detail = error instanceof Error ? error.message : String(error);
			return registryOf([], problemsForHost([failedListing(detail)]), reserved);
		}
		const read = registryOfListing(listing, reserved);
		return { ...read, problems: problemsForHost(read.problems) };
	};
	let registry: Registry;
	try {
		registry = enabled ? readRegistry() : registryOf([], [], reserved);
	} catch (error) {
		session.dispose();
		throw error;
	}
	let invocation: LintaiCapture | undefined;
	// An unset operation is live.
	const served = operation !== "invocation" && enabled ? createBulkHint() : undefined;
	const rules = createRules(registry, enabled, (context) => {
		if (!enabled) return { problems: [], mismatch: false };
		if (operation === "invocation") {
			try {
				invocation ??= session.capture();
			} catch (error) {
				if (disposedError(error)) throw error;
				invocation = failedCapture(analysisProblem(error));
			}
			return visitCapture(invocation, context, problemsForHost(invocation.problems));
		}
		const file = documentOf(context);
		if (file === undefined) return { problems: [], mismatch: true };
		served?.(file);
		try {
			const response = session.document(file);
			return visitDocument(problemsForHost(response.problems), response, context);
		} catch (error) {
			if (disposedError(error)) throw error;
			return { problems: problemsForHost([analysisProblem(error)]), mismatch: false };
		}
	});
	return {
		...rules,
		dispose() {
			invocation = undefined;
			session.dispose();
		},
	};
}

/**
 * Rules bound to one capture. They never start a lintai process. A failed
 * capture has no rules. lintai/analysis shows the capture's problems on every
 * visit, and the capture keeps them for direct access.
 */
export function createCapturedRules(capture: LintaiCapture, host: HostOptions = {}) {
	if (!documents.has(capture))
		throw new Error("lintai: not a capture created by createLintaiSession");
	const registry = registryOf(capture.rules, [], new Set(host.reserved));
	return createRules(registry, true, (context) => visitCapture(capture, context, capture.problems));
}

import { rules as authoringRules } from "@lintai/authoring-rules";
import {
	type LintaiCapture,
	type LintaiOptions,
	createCapturedRules,
	createLintaiRules,
} from "@lintai/client";

export {
	createLintaiSession,
	type CapturedFile,
	type LintaiCapture,
	type LintaiOptions,
	type LintaiSession,
	type RuleSeverity,
	type RuleStatus,
} from "@lintai/client";

type Analysis = ReturnType<typeof createCapturedRules>;
type Config = { rules: Record<string, "off" | "warn" | "error"> };
export type LintaiPlugin = {
	meta: { name: "lintai" };
	rules: Record<
		string,
		Analysis["rules"][string] | (typeof authoringRules)[keyof typeof authoringRules]
	>;
	configs: { all: Config; authoring: Config };
	dispose(): void;
};

const host = { reserved: Object.keys(authoringRules) };

function plugin(analysis: Analysis, dispose: () => void): LintaiPlugin {
	return {
		meta: { name: "lintai" },
		rules: { ...analysis.rules, ...authoringRules },
		dispose,
		configs: {
			all: { rules: analysis.levels },
			authoring: {
				rules: Object.fromEntries(
					Object.keys(authoringRules).map((name) => [`lintai/${name}`, "error" as const]),
				),
			},
		},
	};
}

/**
 * Registers `lintai/<id>` for each rule of the pack, `lintai/analysis` and the
 * authoring rules. It reads the rule IDs once, when it is created.
 */
export function createLintaiPlugin(options: LintaiOptions = {}): LintaiPlugin {
	const analysis = createLintaiRules(options, { ...host, linuxSpawner: true });
	return plugin(analysis, analysis.dispose);
}

/** A plugin for a command-line run: it analyzes the workspace once. */
export function createCLILintaiPlugin(options: LintaiOptions = {}): LintaiPlugin {
	return createLintaiPlugin({ ...options, operation: "invocation" });
}

/** A plugin that displays one capture. It never starts a lintai process. */
export function createCapturedLintaiPlugin(capture: LintaiCapture): LintaiPlugin {
	return plugin(createCapturedRules(capture, host), () => {});
}

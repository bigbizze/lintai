import { rules as authoringRules } from "@lintai/authoring-rules";
import {
	type LintaiCapture,
	type LintaiOptions,
	createCapturedRules,
	createLintaiRules,
} from "@lintai/client";
import type { ESLint, Rule } from "eslint";

export {
	createLintaiSession,
	type CapturedFile,
	type LintaiCapture,
	type LintaiOptions,
	type LintaiSession,
	type RuleSeverity,
	type RuleStatus,
} from "@lintai/client";

type LintaiConfig = {
	plugins: { lintai: ESLint.Plugin };
	rules: Record<string, "error" | "warn" | "off">;
};
export type LintaiPlugin = {
	meta: { name: "lintai" };
	rules: Record<string, Rule.RuleModule>;
	configs: { all: LintaiConfig; authoring: LintaiConfig };
	dispose(): void;
};

const host = { reserved: Object.keys(authoringRules) };

function plugin(
	analysis: ReturnType<typeof createCapturedRules>,
	dispose: () => void,
): LintaiPlugin {
	const result: LintaiPlugin = {
		meta: { name: "lintai" },
		rules: { ...analysis.rules, ...authoringRules },
		dispose,
		configs: {} as LintaiPlugin["configs"],
	};
	result.configs.all = { plugins: { lintai: result }, rules: analysis.levels };
	result.configs.authoring = {
		plugins: { lintai: result },
		rules: Object.fromEntries(
			Object.keys(authoringRules).map((name) => [`lintai/${name}`, "error"]),
		),
	};
	return result;
}

/**
 * Registers `lintai/<id>` for each rule of the pack, `lintai/analysis` and the
 * authoring rules. It reads the rule IDs once, when it is created.
 */
export function createLintaiPlugin(options: LintaiOptions = {}): LintaiPlugin {
	const analysis = createLintaiRules(options, host);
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

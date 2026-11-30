import { createCLILintaiPlugin, createLintaiPlugin } from "@lintai/eslint-plugin";
import tsParser from "@typescript-eslint/parser";

const create =
	process.env.LINTAI_HOST_OPERATION === "invocation" ? createCLILintaiPlugin : createLintaiPlugin;
const lintai = create({ workspaceRoot: import.meta.dirname });

export default [
	{
		files: ["src/**/*.ts"],
		languageOptions: {
			parser: tsParser,
		},
		...lintai.configs.all,
	},
	{
		files: ["src/legacy.ts"],
		rules: { "lintai/arch.no-async": "off" },
	},
];

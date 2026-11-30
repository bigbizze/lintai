import { defineConfig } from "oxlint";
import lintai from "./lintai.oxlint.mjs";

export default defineConfig({
	jsPlugins: ["./lintai.oxlint.mjs"],
	rules: lintai.configs.all.rules,
	overrides: [
		{ files: ["src/legacy.ts"], rules: { "lintai/arch.no-async": "off" } },
		{
			files: ["lintai-rules/**/*.ts"],
			rules: {
				"lintai/no-ambient-in-pure-phase": "error",
				"lintai/no-top-level-node-imports": "error",
			},
		},
	],
});

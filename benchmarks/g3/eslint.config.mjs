import { eslintConfig, installed, options } from "./settings.mjs";

const { createCLILintaiPlugin } = installed("@lintai/eslint-plugin");
export default eslintConfig(createCLILintaiPlugin(options("invocation")));

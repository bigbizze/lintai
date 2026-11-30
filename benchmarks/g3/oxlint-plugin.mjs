import { installed, options } from "./settings.mjs";

const { createCLILintaiPlugin } = installed("@lintai/oxlint-plugin");
export default createCLILintaiPlugin(options("invocation"));

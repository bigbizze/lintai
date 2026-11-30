import { createCLILintaiPlugin, createLintaiPlugin } from "@lintai/oxlint-plugin";

const create =
	process.env.LINTAI_HOST_OPERATION === "invocation" ? createCLILintaiPlugin : createLintaiPlugin;

export default create({ workspaceRoot: import.meta.dirname });

import { builtinModules } from "node:module";
import type { Rule } from "eslint";

const forbiddenIdentifiers = new Set([
	"process",
	"require",
	"fetch",
	"setTimeout",
	"setInterval",
	"Date",
]);

// builtinModules depends on the Node version. Node 22 lists the deprecated
// _stream_* modules and no module that exists only behind the node: scheme, and
// Node 26 lists the reverse. Every node: specifier names a built-in, so the
// scheme matches, and the deprecated names are added for Node 26.
const bareBuiltins = new Set([
	...builtinModules,
	...["duplex", "passthrough", "readable", "transform", "wrap", "writable"].map(
		(name) => `_stream_${name}`,
	),
]);
const isNodeBuiltin = (specifier: string) =>
	specifier.startsWith("node:") || bareBuiltins.has(specifier);

const noAmbientInPurePhase: Rule.RuleModule = {
	meta: {
		type: "problem",
		docs: {
			description: "forbid ambient API references in pure rule modules",
		},
		schema: [],
	},
	create(context) {
		return {
			Identifier(node) {
				if (!forbiddenIdentifiers.has(node.name) && node.name !== "Math") return;
				const { references } = context.sourceCode.getScope(node);
				const reference = references.find((item) => item.identifier === node);
				if (!reference || reference.resolved?.defs.length) return;

				if (node.name !== "Math") {
					context.report({
						node,
						message: `Ambient API "${node.name}" is not allowed inside the pure runtime`,
					});
					return;
				}

				const member = node.parent;
				if (member.type !== "MemberExpression" || member.object !== node) return;
				const property = member.property;
				const random = member.computed
					? property.type === "Literal" && property.value === "random"
					: property.type === "Identifier" && property.name === "random";
				if (random) {
					context.report({
						node: member,
						message: "Math.random is not allowed inside the pure runtime",
					});
				}
			},
		};
	},
};

const noTopLevelNodeImports: Rule.RuleModule = {
	meta: {
		type: "problem",
		docs: {
			description: "forbid top-level Node built-in imports in rule modules",
		},
		schema: [],
	},
	create(context) {
		return {
			ImportDeclaration(node) {
				const specifier = node.source.value;
				if (typeof specifier !== "string" || !isNodeBuiltin(specifier)) {
					return;
				}
				context.report({
					node: node.source,
					message: `Top-level Node built-in import "${specifier}" is not allowed in pure rule modules`,
				});
			},
		};
	},
};

export const rules = {
	"no-ambient-in-pure-phase": noAmbientInPurePhase,
	"no-top-level-node-imports": noTopLevelNodeImports,
};

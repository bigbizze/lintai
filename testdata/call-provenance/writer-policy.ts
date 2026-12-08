import { dl, rule } from "@lintai/sdk";
import { callDeclarationIssues, resolveExportedDecl, scopedCallSites } from "@lintai/sdk/ts";

export default rule("arch.no-writer-write")
	.version(1)
	.facts(() => ({
		policy_scope: [["calls.ts"]],
		owner_entry: [["PublicWriter", "contracts.ts", "PublicWriter"]],
	}))
	.program(dl`
		Decl policy_scope(File) descr [extensional()].
		Decl owner_entry(Entry, File, Name) descr [extensional()].

		${resolveExportedDecl({
			entries: "owner_entry",
			space: dl.name("type"),
			kinds: [dl.name("interface"), dl.name("class")],
			target: "owner",
			issue: "selection_issue",
			uncertain: "selection_uncertain",
		})}
		${scopedCallSites({ scope: "policy_scope", out: "selected" })}
		${callDeclarationIssues({ sites: "selected", issue: "signature_issue" })}

		Decl forbidden(Site).
		forbidden(S) :- selected(S, _), !selection_uncertain(), ts.call_declaration(S, D),
			ts.declaration_member(D, O, "write"), owner(_, O).
		Decl indeterminate(Anchor, File, Reason).
		indeterminate(S, F, Reason) :- signature_issue(S, F, Reason).
		indeterminate(M, F, Reason) :- policy_scope(F), ts.module_path(M, F), selection_issue(_, Reason).
	`)
	.report("forbidden", "indeterminate")
	.message((row, ctx) =>
		ctx.assertion_id === "forbidden"
			? "Forbidden member: Writer.write"
			: `Cannot establish Writer.write policy: ${row.Reason}`,
	);

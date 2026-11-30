import { dl, rule } from "@lintai/sdk";

export default rule("arch.no-writer-write")
	.version(1)
	.facts(() => ({
		policy_scope: [["calls.ts"]],
		owner_entry: [["contracts.ts", "PublicWriter"]],
	}))
	.program(dl`
		Decl policy_scope(File) descr [extensional()].
		Decl owner_entry(File, Name) descr [extensional()].
		Decl binding(Export).
		binding(E) :- owner_entry(F, N), ts.module_path(M, F), ts.module_export(E, M, N, /type).
		Decl has_binding().
		has_binding() :- binding(_).
		Decl has_target(Export).
		has_target(E) :- binding(E), ts.export_target(E, _).
		Decl owner(Owner).
		owner(D) :- binding(E), ts.export_target(E, D), ts.declaration(D, _, /interface).
		owner(D) :- binding(E), ts.export_target(E, D), ts.declaration(D, _, /class).

		Decl selection_issue(Reason).
		selection_issue("missing export") :- owner_entry(_, _), !has_binding().
		selection_issue("export inventory incomplete") :- owner_entry(F, _), ts.module_path(M, F), ts.module_exports_incomplete(M, _).
		selection_issue("export incomplete") :- binding(E), ts.export_incomplete(E, _).
		selection_issue("missing export target") :- binding(E), !has_target(E).
		selection_issue("missing or unsupported owner") :- binding(E), ts.export_target(E, D), !owner(D).
		selection_issue("owner incomplete") :- owner(O), ts.declaration_metadata_incomplete(O, _).
		Decl selection_uncertain().
		selection_uncertain() :- selection_issue(_).

		# Select all supported invocation sites in the policy scope.
		Decl selected(Site).
		selected(S) :- policy_scope(F), ts.site(S, F), ts.call_site(S).
		Decl has_declaration(Site).
		has_declaration(S) :- selected(S), ts.call_declaration(S, _).
		Decl signature_issue(Site, Reason).
		signature_issue(S, Reason) :- selected(S), ts.call_declaration_incomplete(S, R),
			Reason = fn:string:replace(fn:name:to_string(R), "/", "", 1).
		signature_issue(S, "missing declaration") :- selected(S), !has_declaration(S), !has_incomplete(S).
		Decl has_incomplete(Site).
		has_incomplete(S) :- selected(S), ts.call_declaration_incomplete(S, _).

		Decl forbidden(Site).
		forbidden(S) :- selected(S), !selection_uncertain(), ts.call_declaration(S, D),
			ts.declaration_member(D, O, "write"), owner(O).
		Decl indeterminate(Anchor, File, Reason).
		indeterminate(S, F, Reason) :- signature_issue(S, Reason), ts.location(S, F, _, _, _, _).
		indeterminate(M, F, Reason) :- policy_scope(F), ts.module_path(M, F), selection_issue(Reason).
	`)
	.report("forbidden", "indeterminate")
	.message((row, ctx) => {
		if (ctx.assertion_id === "forbidden") {
			return "Forbidden member: Writer.write";
		}
		return `Cannot establish Writer.write policy: ${row.Reason}`;
	});

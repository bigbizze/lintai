import { dl, rule } from "@lintai/sdk";

// A function with a mint parameter must pass that parameter to confirm or covers.
export default rule("semantic.mint-confirmed")
	.version(2)
	.program(dl`
		Decl mint_type(Type).
		mint_type(Type) :- ts.type_named(Type, "semantic-values", "Mint").

		Decl check_member(Member).
		check_member(Member) :- ts.declaration_member(Member, Owner, "confirm"),
			ts.declaration_origin(Owner, /package, "semantic-values").
		check_member(Member) :- ts.declaration_member(Member, Owner, "covers"),
			ts.declaration_origin(Owner, /package, "semantic-values").
		Decl check_call(Site).
		check_call(Site) :- ts.call_declaration(Site, Member), check_member(Member).

		Decl mint_param(Fn, File, Name, Position).
		mint_param(Fn, File, Name, Position) :- ts.fn(Fn, File, Name), ts.fn_signature(Fn, Signature),
			ts.signature_param(Signature, Position, Type), mint_type(Type).

		Decl confirmed(Fn, Position).
		confirmed(Fn, Position) :- check_call(Site), ts.call_arg(Site, 0, Arg), ts.param_ref(Arg, Fn, Position).

		Decl unknown_check(Fn).
		unknown_check(Fn) :- check_call(Site), ts.site_within_fn(Site, Fn), ts.call_arg(Site, 0, Arg),
			ts.param_ref_unsupported(Arg, _).
		unknown_check(Fn) :- check_call(Site), ts.site_within_fn(Site, Fn), ts.call_args_incomplete(Site, _).

		Decl violation(Fn, File, Name, Position).
		violation(Fn, File, Name, Position) :- mint_param(Fn, File, Name, Position),
			!confirmed(Fn, Position), !ts.param_assigned(Fn, Position), !unknown_check(Fn).
		Decl indeterminate(Fn, File, Name, Position).
		indeterminate(Fn, File, Name, Position) :- mint_param(Fn, File, Name, Position),
			!confirmed(Fn, Position), unknown_check(Fn).
		indeterminate(Fn, File, Name, Position) :- mint_param(Fn, File, Name, Position),
			ts.param_assigned(Fn, Position).
	`)
	.report("violation", "indeterminate")
	.message((row, ctx) =>
		ctx.assertion_id === "violation"
			? `${row.Name} in ${row.File} never confirms the mint in parameter ${row.Position}`
			: `Cannot tell if ${row.Name} in ${row.File} confirms the mint in parameter ${row.Position}`,
	);

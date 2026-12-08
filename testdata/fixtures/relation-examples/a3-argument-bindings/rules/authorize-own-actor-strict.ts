import { dl, rule } from "@lintai/sdk";

// An operation authorizes with the actor that called it, not with another value.
export default rule("arch.authorize-own-actor-strict")
	.version(1)
	.program(dl`
		Decl operation(Fn).
		operation(Fn) :- ts.fn(Fn, File, _), ts.fn_exported(Fn), lintai.glob(File, "src/operations/**").
		Decl actor_type(Type).
		actor_type(T) :- ts.type_named(T, Origin, "Actor"), ts.type_origin_kind(T, /source_file),
			lintai.glob(Origin, "src/auth/**").
		Decl actor_param(Fn, Position).
		actor_param(Fn, P) :- operation(Fn), ts.fn_signature(Fn, Signature),
			ts.signature_param(Signature, P, T), actor_type(T).

		Decl authorize_call(Site, Op).
		authorize_call(Site, Op) :- ts.call_edge(Site, Callee), ts.fn(Callee, "src/auth/authorize.ts", "authorize"),
			ts.site_within_fn(Site, Op), actor_param(Op, _).

		Decl own_actor(Site).
		own_actor(Site) :- authorize_call(Site, Op), ts.call_arg(Site, 0, Arg), ts.param_ref(Arg, Op, P),
			actor_param(Op, P), !ts.param_assigned(Op, P).
		Decl unknown_actor(Site).
		unknown_actor(Site) :- authorize_call(Site, _), ts.call_arg(Site, 0, Arg), ts.param_ref_unsupported(Arg, _).
		unknown_actor(Site) :- authorize_call(Site, _), ts.call_args_incomplete(Site, _).
		unknown_actor(Site) :- authorize_call(Site, Op), ts.call_arg(Site, 0, Arg), ts.param_ref(Arg, Op, P),
			actor_param(Op, P), ts.param_assigned(Op, P).

		Decl violation(Site).
		violation(Site) :- authorize_call(Site, _), !own_actor(Site), !unknown_actor(Site).
		Decl indeterminate(Site).
		indeterminate(Site) :- unknown_actor(Site), !own_actor(Site).
	`)
	.report("violation", "indeterminate")
	.expectNonEmpty("actor_type")
	.message((_row, ctx) =>
		ctx.assertion_id === "violation"
			? "Pass the operation's own actor parameter to authorize"
			: "Cannot tell which actor this authorize call uses",
	);

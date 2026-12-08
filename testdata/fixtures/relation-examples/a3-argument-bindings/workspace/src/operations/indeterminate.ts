import type { Actor } from "../auth/actor";
import { authorize } from "../auth/authorize";

export function refundAlias(actor: Actor) {
	const who = actor;
	authorize(who, "refund");
}
export function refundReassigned(actor: Actor, other: Actor) {
	actor = other;
	authorize(actor, "refund");
}
export function refundSpread(actor: Actor, args: [Actor, string]) {
	authorize(...args);
}

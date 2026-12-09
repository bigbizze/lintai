import { type Actor, SYSTEM_ACTOR } from "../auth/actor";
import { authorize } from "../auth/authorize";

declare function loadActor(): Actor;

export function refundSystem(actor: Actor) {
	authorize(SYSTEM_ACTOR, "refund");
}
export function refundContext(actor: Actor, context: { actor: Actor }) {
	authorize(context.actor, "refund");
}
export function refundLoaded(actor: Actor) {
	authorize(loadActor(), "refund");
}

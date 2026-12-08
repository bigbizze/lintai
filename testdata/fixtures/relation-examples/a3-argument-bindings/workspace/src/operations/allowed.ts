import type { Actor } from "../auth/actor";
import { authorize } from "../auth/authorize";

export function refund(actor: Actor, id: string) {
	authorize(actor, "refund");
}
export function refundJobs(actor: Actor, jobs: { kind: string }[]) {
	jobs.forEach((job) => authorize(actor, job.kind));
}
export function refundRequest({ actor }: { actor: Actor }) {
	authorize(actor, "refund");
}
export function refundNothing(actor: Actor) {}

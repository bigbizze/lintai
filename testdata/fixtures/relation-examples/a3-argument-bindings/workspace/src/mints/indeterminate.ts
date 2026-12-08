import type { Mint } from "semantic-values";
import { Approved } from "../auth/approved";

declare function loadOther(): Mint<"approved">;

export function aliased(approval: Mint<"approved">, subject: string) {
	const copy = approval;
	Approved.confirm(copy, subject);
}
export function reassigned(approval: Mint<"approved">, subject: string) {
	approval = loadOther();
	Approved.confirm(approval, subject);
}
export function spread(approval: Mint<"approved">, args: [Mint<"approved">, string]) {
	Approved.confirm(...args);
}

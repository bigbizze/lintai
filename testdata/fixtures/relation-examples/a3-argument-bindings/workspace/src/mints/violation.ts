import type { Mint } from "semantic-values";
import { Approved } from "../auth/approved";

declare function loadOther(): Mint<"approved">;

export function twoMints(first: Mint<"approved">, second: Mint<"approved">, subject: string) {
	Approved.confirm(first, subject);
}
export function otherValue(approval: Mint<"approved">, subject: string) {
	Approved.confirm(loadOther(), subject);
}

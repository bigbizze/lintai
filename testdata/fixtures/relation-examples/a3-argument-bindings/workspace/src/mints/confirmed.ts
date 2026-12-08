import type { Mint } from "semantic-values";
import { Approved } from "../auth/approved";

export function direct(approval: Mint<"approved">, subject: string) {
	Approved.confirm(approval, subject);
}
export function inCallback(approval: Mint<"approved">, items: string[]) {
	items.map((item) => Approved.confirm(approval, item));
}
export function asserted(approval: Mint<"approved">, subject: string) {
	Approved.confirm(approval as Mint<"approved">, subject);
}

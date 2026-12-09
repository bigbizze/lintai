import { insert } from "../db/client";

export function pay(): void {
	insert("payment");
}

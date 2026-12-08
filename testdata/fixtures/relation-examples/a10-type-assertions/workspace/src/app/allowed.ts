import type { Order } from "../domain/order";
import type { UserId } from "../semantic/user-id";
declare const maybeId: UserId | undefined;
declare const value: { id: string; total: number };
export const definite = maybeId!;
export const checked = value satisfies Order;
export const frozen = { a: 1 } as const;
export const narrowed = maybeId as UserId;

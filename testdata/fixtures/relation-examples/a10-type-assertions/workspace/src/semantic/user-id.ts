import type { Brand } from "semantic-values";
declare const userIdIdentity: unique symbol;
export type UserId = Brand<string, typeof userIdIdentity>;
export const systemUser = "usr_system" as UserId;

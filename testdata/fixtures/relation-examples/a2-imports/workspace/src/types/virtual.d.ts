declare module "virtual:env" {
	export const mode: string;
}

declare module "virtual:approved" {
	export const ready: boolean;
}

declare module "node:fs" {
	export function readFileSync(path: string): string;
}

declare module "*.css";

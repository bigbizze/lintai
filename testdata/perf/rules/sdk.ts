export type Fragment = { readonly __lintaiKind: "fragment"; readonly text: string };
export type Name = { readonly __lintaiKind: "name"; readonly value: string };
export type Row = Record<string, string | number>;
export type MessageContext = { assertion_id: string };

export function dl(strings: TemplateStringsArray, ...values: Array<string | number | Fragment | Name>): Fragment {
	let text = strings[0] ?? "";
	for (let i = 0; i < values.length; i++) {
		const v = values[i];
		if (typeof v === "string") text += JSON.stringify(v);
		else if (typeof v === "number") text += String(v);
		else if (v.__lintaiKind === "fragment") text += v.text;
		else text += "/" + v.value;
		text += strings[i + 1] ?? "";
	}
	return Object.freeze({ __lintaiKind: "fragment", text });
}

class RuleBuilder {
	readonly id: string;
	readonly versionValue?: number;
	readonly programValue?: Fragment;
	readonly reportPredicates?: readonly string[];
	readonly messageFn?: (row: Row, ctx: MessageContext) => string;

	constructor(private readonly spec: {
		id: string;
		versionValue?: number;
		programValue?: Fragment;
		reportPredicates?: readonly string[];
		messageFn?: (row: Row, ctx: MessageContext) => string;
	}) {
		this.id = spec.id;
		this.versionValue = spec.versionValue;
		this.programValue = spec.programValue;
		this.reportPredicates = spec.reportPredicates;
		this.messageFn = spec.messageFn;
	}

	version(versionValue: number): RuleBuilder {
		return new RuleBuilder({ ...this.spec, versionValue });
	}

	program(programValue: Fragment): RuleBuilder {
		return new RuleBuilder({ ...this.spec, programValue });
	}

	report(...reportPredicates: string[]): RuleBuilder {
		return new RuleBuilder({ ...this.spec, reportPredicates });
	}

	message(messageFn: (row: Row, ctx: MessageContext) => string): RuleBuilder {
		return new RuleBuilder({ ...this.spec, messageFn });
	}
}

export function rule(id: string): RuleBuilder {
	return new RuleBuilder({ id });
}

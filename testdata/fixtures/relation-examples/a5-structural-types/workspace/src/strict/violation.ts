interface Secret<T> { secret: T }
export function greet(value: Secret<string>): string { return value.secret; }
export function unsafe(value: { payload: any }): string { return String(value.payload); }

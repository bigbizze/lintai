export type Row = { id: string };
type Write = (row: Row) => void;

declare function memo<T>(fn: T): T;
const db = { put(row: Row): void {} };

export const insert = (row: Row) => db.put(row);
export const insertExpression = function (row: Row) {
	db.put(row);
};
export const insertSatisfies = ((row: Row) => db.put(row)) satisfies Write;
export const insertAnnotated: Write = (row) => db.put(row);
export const insertMemo = memo((row: Row) => db.put(row));

import { type Row, insert, insertAnnotated, insertExpression, insertMemo, insertSatisfies } from "../store";

export function save(row: Row) {
	insert(row);
	insertExpression(row);
	insertSatisfies(row);
	insertAnnotated(row);
	insertMemo(row);
}

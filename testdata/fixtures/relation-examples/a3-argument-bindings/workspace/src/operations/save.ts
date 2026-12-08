import { type Row, insert, insertAnnotated, insertExpression, insertSatisfies } from "../store";

export function saveInOperation(row: Row) {
	insert(row);
	insertExpression(row);
	insertSatisfies(row);
	insertAnnotated(row);
}

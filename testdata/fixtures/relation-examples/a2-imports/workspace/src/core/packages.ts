import { approved } from "approved-lib";
import { forbidden } from "forbidden-lib";
import { mode } from "virtual:env";
import { readFileSync } from "node:fs";
import { ready } from "virtual:approved";
import "./styles.css";
export const packageValues = [approved, forbidden, mode, readFileSync, ready];

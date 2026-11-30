// A stand-in for the lintai binary in package tests. It answers `rules --json`
// and `serve` from fake-lintai.json in its working directory, which it reads
// again for every request, and appends each command and request to
// fake-lintai.log in the same directory.
//
// fake-lintai.json:
//   listing         the output of `lintai rules --json`
//   listingRaw      text that `lintai rules` prints instead of JSON
//   listingFailure  { status, stderr }: `lintai rules` fails instead
//   protocolVersion the version `initialize` returns (default 7)
//   workspace       the result of diagnostics/workspace
//   workspaceError  { code, message }: diagnostics/workspace fails instead
//   document        the result of diagnostics/document (default: nothing)
//   documents       results of diagnostics/document by requested path
import fs from "node:fs";

const read = () => JSON.parse(fs.readFileSync("fake-lintai.json", "utf8"));
const record = (entry) => fs.appendFileSync("fake-lintai.log", `${JSON.stringify(entry)}\n`);
const [command, ...args] = process.argv.slice(2);
record({ command, args });

if (command === "rules") {
	const config = read();
	if (config.listingFailure) {
		process.stderr.write(config.listingFailure.stderr ?? "");
		process.exit(config.listingFailure.status ?? 3);
	}
	process.stdout.write(
		config.listingRaw ?? JSON.stringify(config.listing ?? { rules: [], errors: [] }),
		() => process.exit(0),
	);
} else if (command === "serve") {
	const answer = (request) => {
		const config = read();
		switch (request.method) {
			case "initialize":
				return { result: { protocolVersion: config.protocolVersion ?? 7 } };
			case "diagnostics/workspace":
				return config.workspaceError
					? { error: config.workspaceError }
					: { result: config.workspace };
			case "diagnostics/document":
				return {
					result: config.documents?.[request.params.file] ??
						config.document ?? { problems: [], sourceDigest: "", findings: [] },
				};
			default:
				return { error: { code: -32601, message: `unknown method ${request.method}` } };
		}
	};
	let pending = Buffer.alloc(0);
	process.stdin.on("data", (chunk) => {
		pending = Buffer.concat([pending, chunk]);
		for (;;) {
			const end = pending.indexOf("\r\n\r\n");
			if (end < 0) return;
			const length = Number(/Content-Length: (\d+)/i.exec(pending.toString("ascii", 0, end))[1]);
			if (pending.length < end + 4 + length) return;
			const request = JSON.parse(pending.subarray(end + 4, end + 4 + length).toString("utf8"));
			pending = pending.subarray(end + 4 + length);
			if (request.method === "shutdown") process.exit(0);
			record({ method: request.method, params: request.params });
			const payload = Buffer.from(
				JSON.stringify({ jsonrpc: "2.0", id: request.id, ...answer(request) }),
			);
			process.stdout.write(
				Buffer.concat([Buffer.from(`Content-Length: ${payload.length}\r\n\r\n`), payload]),
			);
		}
	});
} else {
	process.stderr.write(`fake lintai: unsupported command ${command}\n`);
	process.exit(2);
}

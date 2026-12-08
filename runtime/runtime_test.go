package runtime

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dop251/goja"
)

func TestInspectPureBundle(t *testing.T) {
	base := `({
		id: "fixture.rule", versionValue: 1,
		programValue: {__lintaiKind: "fragment", text: "Decl violation(Entity)."},
		factsFn: () => { throw new Error("facts called during inspection") },
		messageFn: () => { throw new Error("message called during inspection") },
		reportPredicates: ["violation"], expectNonEmptyPredicates: ["violation"],
		suppressionDeclarations: [{assertion: "violation", options: {}}]
	})`
	tests := []struct {
		name, script, wantError string
		knownID                 bool
		wantID                  string
	}{
		{name: "fragment", script: `globalThis.LintAIPureModule = {default: base};`},
		{name: "callback", script: `base.programValue = () => { throw new Error("program called during inspection") }; globalThis.LintAIPureModule = {default: base};`},
		{name: "each property read once", script: `let seen = {}; globalThis.LintAIPureModule = {default: new Proxy(base, {get(target, key) { if (seen[key]) throw new Error("property read twice: " + key); seen[key] = true; return target[key] }})};`},
		{name: "helper", script: `globalThis.LintAIPureModule = {};`, wantError: "default-export"},
		{name: "invalid id", script: `base.id = "Invalid ID"; globalThis.LintAIPureModule = {default: base};`, wantError: "not valid"},
		{name: "reserved id", script: `base.id = "analysis"; globalThis.LintAIPureModule = {default: base};`, wantError: "reserved for the host rule lintai/analysis"},
		{name: "id that only contains the reserved id", script: `base.id = "analysis.imports"; globalThis.LintAIPureModule = {default: base};`, wantID: "analysis.imports"},
		{name: "invalid version", script: `base.versionValue = 9007199254740992; globalThis.LintAIPureModule = {default: base};`, wantError: "positive integer", knownID: true},
		{name: "missing program", script: `delete base.programValue; globalThis.LintAIPureModule = {default: base};`, wantError: "missing program", knownID: true},
		{name: "missing message", script: `delete base.messageFn; globalThis.LintAIPureModule = {default: base};`, wantError: "missing message", knownID: true},
		{name: "invalid facts", script: `base.factsFn = 2; globalThis.LintAIPureModule = {default: base};`, wantError: "facts()", knownID: true},
		{name: "empty report", script: `base.reportPredicates = []; globalThis.LintAIPureModule = {default: base};`, wantError: "missing report", knownID: true},
		{name: "invalid report", script: `base.reportPredicates = {}; globalThis.LintAIPureModule = {default: base};`, wantError: "report()", knownID: true},
		{name: "non-string list item", script: `base.reportPredicates = [1]; globalThis.LintAIPureModule = {default: base};`, wantError: "item 0 must be a string", knownID: true},
		{name: "unreported configuration predicate", script: `base.reportPredicates = ["v"]; base.reportConfigPredicates = ["c"]; globalThis.LintAIPureModule = {default: base};`, wantError: "is not reported", knownID: true},
		{name: "configuration predicate also reported", script: `base.reportPredicates = ["a", "a"]; base.reportConfigPredicates = ["a"]; globalThis.LintAIPureModule = {default: base};`, wantError: "is passed to both report() and reportConfig()", knownID: true},
		{name: "configuration predicate listed twice", script: `base.reportPredicates = ["a", "a"]; base.reportConfigPredicates = ["a", "a"]; globalThis.LintAIPureModule = {default: base};`, wantError: `reportConfig() predicate "a" is listed twice`, knownID: true},
		{name: "invalid expectation", script: `base.expectNonEmptyPredicates = {}; globalThis.LintAIPureModule = {default: base};`, wantError: "expectNonEmpty()", knownID: true},
		{name: "invalid suppression", script: `base.suppressionDeclarations = "bad"; globalThis.LintAIPureModule = {default: base};`, wantError: "suppression()", knownID: true},
		{name: "invalid suppression item", script: `base.suppressionDeclarations = [null]; globalThis.LintAIPureModule = {default: base};`, wantError: "assertion string", knownID: true},
		{name: "throwing rule getter", script: `Object.defineProperty(base, "versionValue", {get() {throw new Error("getter failed")}}); globalThis.LintAIPureModule = {default: base};`, wantError: "getter failed", knownID: true},
		{name: "throwing export", script: `base.suppressionDeclarations = [{get assertion() {throw new Error("export failed")}}]; globalThis.LintAIPureModule = {default: base};`, wantError: "export failed", knownID: true},
		{name: "throwing module getter", script: `Object.defineProperty(globalThis, "LintAIPureModule", {get() {throw new Error("module getter failed")}});`, wantError: "module getter failed"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			code := "const base = " + base + ";\n" + test.script
			inspection, err := Inspect(context.Background(), code)
			if test.wantError != "" {
				if inspection.Rule != nil || err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("invalid rule inspection: %+v %v", inspection, err)
				}
				if test.knownID && inspection.Metadata.ID != "fixture.rule" {
					t.Fatalf("known rule ID lost: %+v", inspection.Metadata)
				}
				return
			}
			if inspection.Rule == nil || err != nil {
				t.Fatalf("valid rule rejected: %+v %v", inspection, err)
			}
			metadata := inspection.Metadata
			if metadata.ID != cmp.Or(test.wantID, "fixture.rule") || metadata.Version != 1 ||
				len(metadata.Report) != 1 || metadata.Report[0] != "violation" || len(metadata.ExpectNonEmpty) != 1 || metadata.ExpectNonEmpty[0] != "violation" || len(metadata.Suppressions) != 1 || metadata.Suppressions[0].Assertion != "violation" {
				t.Fatalf("incorrect metadata: %+v", metadata)
			}
		})
	}
}

func TestPureExecutionStateAndExceptions(t *testing.T) {
	code := `let state = "fresh";
	globalThis.LintAIPureModule = {default: {
		get id() { state += ":inspected"; return "fixture.state" }, versionValue: 1,
		factsFn: () => { state += ":facts"; return {} },
		programValue: () => { state += ":program"; return {__lintaiKind: "fragment", text: "Decl violation(Entity)."} },
		messageFn: () => state, reportPredicates: ["violation"], expectNonEmptyPredicates: [], suppressionDeclarations: []
	}};`
	first, err := Inspect(context.Background(), code)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Rule.Program(); err != nil {
		t.Fatal(err)
	}
	if got, err := first.Rule.Message(nil, "violation"); err != nil || got != "fresh:inspected:facts:program" {
		t.Fatalf("same-run state: %q %v", got, err)
	}
	second, err := Inspect(context.Background(), code)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := second.Rule.Message(nil, "violation"); err != nil || got != "fresh:inspected" {
		t.Fatalf("next-run state: %q %v", got, err)
	}

	throwing := strings.Replace(code, `return {__lintaiKind: "fragment", text: "Decl violation(Entity)."}`, `return {get __lintaiKind() { throw new Error("fragment getter failed") }}`, 1)
	rule, err := Inspect(context.Background(), throwing)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rule.Rule.Program(); err == nil || !strings.Contains(err.Error(), "fragment getter failed") {
		t.Fatalf("program getter error: %v", err)
	}
	throwingMessage := strings.Replace(code, `messageFn: () => state`, `messageFn: () => ({toString() {throw new Error("message conversion failed")}})`, 1)
	rule, err = Inspect(context.Background(), throwingMessage)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rule.Rule.Message(nil, "violation"); err == nil || !strings.Contains(err.Error(), "must return a string") {
		t.Fatalf("message conversion error: %v", err)
	}
	for _, tc := range []struct{ name, from, to, want string }{
		{"async facts", `factsFn: () => { state += ":facts"; return {} }`, `factsFn: async () => ({violation: [["/a.js"]]})`, "facts(): returned a Promise"},
		{"async message", `messageFn: () => state`, `messageFn: async () => "late"`, "message() returned a Promise"},
	} {
		rule, err := Inspect(context.Background(), strings.Replace(code, tc.from, tc.to, 1))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if tc.name == "async facts" {
			_, err = rule.Rule.Program()
		} else {
			_, err = rule.Rule.Message(nil, "violation")
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestPureConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, parse string
		valid       bool
		issues      []ConfigIssue
		wantError   string
	}{
		{"plain JSON", `v => ({items:[v,null,1]})`, true, nil, ""},
		{"date check", `v => ({isDate:v instanceof Date})`, true, nil, ""},
		{"date call", `() => Date()`, false, nil, ""}, {"date constructor", `() => new Date()`, false, nil, ""},
		{"clock", `() => Date.now()`, false, nil, ""}, {"random", `() => Math.random()`, false, nil, ""},
		{"promise", `async () => ({})`, false, nil, ""}, {"undefined", `() => ({a:undefined})`, false, nil, ""},
		{"cycle", `() => { const a={}; a.a=a; return a }`, false, nil, ""},
		{"sparse", `() => Array(2)`, false, nil, ""}, {"symbol", `() => ({[Symbol()]: 1})`, false, nil, ""},
		{"infinity", `() => [Infinity]`, false, nil, ""}, {"nan", `() => NaN`, false, nil, ""},
		{name: "issue list", parse: `() => { throw {message: "x", issues: [{path: ["writes", 1, "member"], message: "Required"}, {path: [], message: "Bad"}]} }`,
			issues: []ConfigIssue{{Pointer: "", Message: "Bad"}, {Pointer: "/writes/1/member", Message: "Required"}}},
		{name: "negative issue path", parse: `() => { throw {message: "bad", issues: [{path: [-1], message: "Bad"}]} }`},
		{name: "empty issue list", parse: `() => { throw {message: "bad", issues: []} }`},
		{name: "impure issue getter", parse: `() => { throw {message: "bad", get issues() { return Date.now() }} }`, wantError: "Date is disabled in the pure runtime"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code := `var LintAIPureModule={config:{parse:` + tc.parse + `},default:{
				id:"pure",versionValue:1,reportPredicates:["v"],messageFn:()=>"ok",
				programValue:({env})=>({__lintaiKind:"fragment",text:String(Object.isFrozen(env) && (!env.items || Object.isFrozen(env.items)))})
			}};`
			inspection, err := Inspect(context.Background(), code)
			if err != nil {
				t.Fatal(err)
			}
			defer inspection.Rule.Close()
			err = inspection.Rule.Configure(map[string]any{"key": "value"})
			if (err == nil) != tc.valid {
				t.Fatalf("config.parse returned %v", err)
			}
			var issuesErr *ConfigIssuesError
			if errors.As(err, &issuesErr) != (tc.issues != nil) || (issuesErr != nil && !slices.Equal(issuesErr.Issues, tc.issues)) {
				t.Fatalf("config.parse issues: got %#v, want %#v", err, tc.issues)
			}
			if tc.wantError != "" && !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("config.parse error %q does not contain %q", err, tc.wantError)
			}
			if tc.valid {
				output, err := inspection.Rule.Program()
				if err != nil || output.Text != "true" {
					t.Fatalf("configuration freeze: %+v %v", output, err)
				}
			}
		})
	}
}

func TestInspectionCancellationInterruptsMetadataGetter(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := Inspect(ctx, `var LintAIPureModule={default:{get id(){ for (;;) {} }}};`)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("getter did not stop on cancellation: %v", err)
	}
}

func TestDecodeFactsReadsReturnValueOnce(t *testing.T) {
	vm := goja.New()
	cases := []struct {
		name   string
		source string
		rows   int
		err    string
	}{
		{"single-use getter", `({ get deny() { return Array.from([["/a.js"]].values()) } })`, 1, ""},
		{"iterator-backed rows", `(() => { const rows = [["/a.js"]].values(); return { get deny() { return Array.from(rows) } } })()`, 1, ""},
		{"null relation", `({ deny: null })`, 0, "deny must be an array of rows"},
		{"null row", `({ deny: [null] })`, 0, "deny[0] is not an array"},
		{"empty tuple", `({ deny: [[]] })`, 1, ""},
		{"class instance", `(() => { class Facts { get deny() { return [["/a.js"]] } } return new Facts() })()`, 0, "plain object"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			value, err := vm.RunString(tc.source)
			if err != nil {
				t.Fatal(err)
			}
			facts, err := decodeFacts(vm, value)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("error = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(facts["deny"]) != tc.rows {
				t.Fatalf("deny = %v, want %d rows", facts["deny"], tc.rows)
			}
		})
	}
}

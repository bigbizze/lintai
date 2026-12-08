package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/bigbizze/lintai/backend/typescript"
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/engine"
	"github.com/bigbizze/lintai/internal/testpack"
	"github.com/bigbizze/lintai/internal/workspace"
	"github.com/bigbizze/lintai/jsonrpc"
)

type analyzer struct {
	files       []string
	all, closed int
	fail        bool
}

func (a *analyzer) result(names ...string) engine.FilesResult {
	groups := make([]engine.FileGroup, len(names))
	for i, name := range names {
		groups[i] = engine.FileGroup{File: name, SourceDigest: "digest"}
	}
	return engine.FilesResult{Files: groups, PhysicalRoot: "/workspace", FactRevision: "snapshot", WorkspaceProblems: []diagnostics.Diagnostic{{DiagnosticKind: diagnostics.KindRuleExecutionError, RuleID: "broken", Phase: "config", Message: "invalid"}}}
}

func (a *analyzer) RefreshFile(_ context.Context, name string) (engine.FilesResult, error) {
	a.files = append(a.files, name)
	if a.fail {
		a.fail = false
		return engine.FilesResult{}, errors.New("broken input")
	}
	return a.result(name), nil
}
func (a *analyzer) RefreshAll(context.Context) (engine.FilesResult, error) {
	a.all++
	return a.result("a.ts", "b.ts"), nil
}
func (a *analyzer) Close() error { a.closed++; return nil }

func TestFramedOperations(t *testing.T) {
	a := &analyzer{fail: true}
	var input, output bytes.Buffer
	id := 0
	write := func(method string, params any) {
		id++
		payload, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&input, "Content-Length: %d\r\n\r\n%s", len(payload), payload)
	}
	write("initialize", InitializeParams{ProtocolVersion: ProtocolVersion - 1, WorkspaceRoot: "/workspace"})
	write("diagnostics/workspace", map[string]any{})
	write("initialize", InitializeParams{ProtocolVersion: ProtocolVersion, WorkspaceRoot: "/missing"})
	write("initialize", InitializeParams{ProtocolVersion: ProtocolVersion, WorkspaceRoot: "/workspace"})
	write("initialize", InitializeParams{ProtocolVersion: ProtocolVersion, WorkspaceRoot: "/other"})
	write("diagnostics/document", map[string]any{"file": " "})
	write("diagnostics/document", map[string]any{"file": "/workspace/a.ts"})
	write("diagnostics/document", map[string]any{"file": "/workspace/a.ts"})
	write("diagnostics/workspace", map[string]any{})
	write("diagnostics/files", map[string]any{"files": "all"})
	write("shutdown", map[string]any{})
	var bound []string
	factory := func(params InitializeParams) (Analyzer, error) {
		if params.WorkspaceRoot == "/missing" {
			return nil, errors.New("workspace root /missing does not exist")
		}
		bound = append(bound, params.WorkspaceRoot)
		return a, nil
	}
	if err := NewWithFactory(factory).Serve(context.Background(), &input, &output); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(&output)
	problems := []string{"[lintai] rule broken could not run (phase config): invalid"}
	// An old version and a failed bind leave the connection unbound. A second
	// initialize cannot replace the bound workspace.
	for i, code := range []int{errCodeInvalidParams, errCodeNotInitialized, errCodeAnalysis, 0, errCodeInvalidRequest, errCodeInvalidParams, errCodeAnalysis, 0, 0, errCodeMethodNotFound, 0} {
		response, err := jsonrpc.ReadResponse(reader)
		if err != nil {
			t.Fatal(err)
		}
		if code != 0 {
			if response.Error == nil || response.Error.Code != code || response.Result != nil {
				t.Fatalf("request %d: %+v", i, response)
			}
			continue
		}
		if response.Error != nil {
			t.Fatalf("request %d: %+v", i, response.Error)
		}
		body, err := json.Marshal(response.Result)
		if err != nil {
			t.Fatal(err)
		}
		switch i {
		case 3:
			if response.Result.(map[string]any)["protocolVersion"] != float64(ProtocolVersion) {
				t.Fatal(response)
			}
		case 7:
			var result DocumentResult
			if err := json.Unmarshal(body, &result); err != nil || result.SourceDigest != "digest" || result.Findings == nil || !reflect.DeepEqual(result.Problems, problems) || bytes.Contains(body, []byte("physicalRoot")) || bytes.Contains(body, []byte("rules")) {
				t.Fatalf("document: %s", body)
			}
		case 8:
			var result WorkspaceResult
			// The field is required, so an analysis without rules sends an empty array.
			if err := json.Unmarshal(body, &result); err != nil || len(result.Files) != 2 || result.Files[1].File != "b.ts" || result.PhysicalRoot != "/workspace" || !reflect.DeepEqual(result.Problems, problems) || !bytes.Contains(body, []byte(`"rules":[]`)) {
				t.Fatalf("workspace: %s", body)
			}
		}
	}
	if a.all != 1 || len(a.files) != 2 || a.closed != 1 || !reflect.DeepEqual(bound, []string{"/workspace"}) {
		t.Fatalf("unexpected analyzer calls: %+v", a)
	}
}

// A real analysis behind the framed protocol reports the rule outcomes that a
// host has to tell apart: findings, none, off, a failure, and an allowance that
// the run no longer needs.
func TestServeReportsRulesAndKindsOfARealAnalysis(t *testing.T) {
	repo, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	write := func(name, contents string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rule := func(file, id, program, message string) {
		t.Helper()
		write("lintai-rules/"+file, "import { dl, rule } from \"@lintai/sdk\";\nexport default rule(\""+id+"\").version(1)\n\t.program(dl`"+program+"`)\n\t.report(\"v\").message("+message+");\n")
	}
	const async = "Decl v(Fn). v(Fn) :- ts.fn_async(Fn)."
	write("src/a.ts", "export async function a() {}\n")
	// The rule files are in the reverse of the ID order.
	rule("a.ts", "arch.broken", "Decl v(M). v(M) :- ts.module(M).", `() => { throw new Error("message failed"); }`)
	rule("b.ts", "arch.off", async, `() => "off"`)
	rule("c.ts", "arch.quiet", `Decl v(M). v(M) :- ts.module(M), ts.module_path(M, "never.ts").`, `() => "quiet"`)
	rule("d.ts", "arch.no-async", async, `() => "no async"`)
	write("lintai-rules/e.ts", "import { dl, rule } from \"@lintai/sdk\";\nexport default rule(\"arch.configured\").version(1)\n\t.program(dl`Decl v(M). v(M) :- ts.module_path(M, \"never.ts\"). Decl problem(Entry). problem(\"/items/0\") :- ts.module_path(_, _).`)\n\t.report(\"v\").reportConfig(\"problem\").message(() => \"configured problem\");\n")
	write("lintai.toml", "[rule.\"arch.configured\".options]\nitems = [\"x\"]\n")
	locations, err := workspace.LoadWorkspaceConfig(filepath.Join(root, "lintai.toml"), false)
	if err != nil {
		t.Fatal(err)
	}
	config := engine.Config{
		WorkspaceRoot: testpack.Build(t, repo, root, "lintai-rules/*.ts"),
		Rule:          map[string]engine.RulePolicy{"arch.off": {Severity: "off"}, "arch.quiet": {Severity: "warning"}},

		ConfigLocations: locations.Locations,
	}
	session, err := engine.Open(config, typescript.New(typescript.Options{Files: typescript.FileScopeWalk}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	// Allow the async function of a.ts, then fix it and add another one in b.ts.
	if recorded, err := session.UpdateSuppressions(context.Background(), engine.SuppressionUpdate{Rules: []string{"arch.no-async"}}); err != nil || !recorded.SuppressionsWritten {
		t.Fatalf("allowance was not recorded: %v %v", recorded.Warnings, err)
	}
	write("src/a.ts", "export function a() {}\n")
	write("src/b.ts", "export async function b() {}\n")

	var input, output bytes.Buffer
	for i, request := range []struct {
		method string
		params any
	}{
		{"initialize", InitializeParams{ProtocolVersion: ProtocolVersion, WorkspaceRoot: config.WorkspaceRoot}},
		{"diagnostics/workspace", map[string]any{}},
		{"diagnostics/document", map[string]any{"file": "src/b.ts"}},
	} {
		payload, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": i + 1, "method": request.method, "params": request.params})
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&input, "Content-Length: %d\r\n\r\n%s", len(payload), payload)
	}
	factory := func(InitializeParams) (Analyzer, error) { return session, nil }
	if err := NewWithFactory(factory).Serve(context.Background(), &input, &output); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(&output)
	var bodies []string
	for range 3 {
		response, err := jsonrpc.ReadResponse(reader)
		if err != nil || response.Error != nil {
			t.Fatalf("response: %+v %v", response, err)
		}
		body, err := json.Marshal(response.Result)
		if err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, string(body))
	}

	if bodies[0] != `{"protocolVersion":7}` {
		t.Fatalf("handshake: %s", bodies[0])
	}
	// The list is sorted by ID and has the quiet, the disabled and the failed rule.
	const wantRules = `"rules":[{"id":"arch.broken","severity":"error"},{"id":"arch.configured","severity":"error"},{"id":"arch.no-async","severity":"error"},{"id":"arch.off","severity":"off"},{"id":"arch.quiet","severity":"warning"}]`
	if !strings.Contains(bodies[1], wantRules) || !strings.Contains(bodies[1], "rule arch.broken could not run") {
		t.Fatalf("rules or problems: %s", bodies[1])
	}
	// The violation in b.ts and the unused allowance for a.ts name the same rule,
	// so the kind is what tells them apart.
	for _, kind := range []string{"architecture_violation", "unused_suppression"} {
		if !strings.Contains(bodies[1], `"kind":"`+kind+`"`) {
			t.Errorf("no finding of kind %s: %s", kind, bodies[1])
		}
	}
	// A configuration finding is a located problem of every document and a
	// finding of none.
	var document DocumentResult
	if err := json.Unmarshal([]byte(bodies[2]), &document); err != nil {
		t.Fatal(err)
	}
	const problem = "lintai.toml:2:10: [arch.configured/problem] configured problem (option /items/0)"
	if !slices.Contains(document.Problems, problem) || strings.Contains(bodies[1], "rule_configuration_error") {
		t.Fatalf("configuration finding of src/b.ts: %s\nworkspace: %s", bodies[2], bodies[1])
	}
	for _, finding := range document.Findings {
		if finding.Kind == string(diagnostics.KindRuleConfigurationError) {
			t.Fatalf("configuration finding in the findings of src/b.ts: %+v", finding)
		}
	}
}

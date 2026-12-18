package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbizze/lintai/engine"
	"github.com/bigbizze/lintai/internal/testpack"
)

const timingLinePrefix = "lintai: timings "

func parseTimingsLine(t *testing.T, stderr string) (engine.TimingReport, int) {
	t.Helper()
	var reports []engine.TimingReport
	for _, line := range strings.Split(stderr, "\n") {
		payload, ok := strings.CutPrefix(line, timingLinePrefix)
		if !ok {
			continue
		}
		var report engine.TimingReport
		if err := json.Unmarshal([]byte(payload), &report); err != nil {
			t.Fatalf("invalid timings JSON %q: %v", payload, err)
		}
		reports = append(reports, report)
	}
	if len(reports) == 0 {
		return engine.TimingReport{}, 0
	}
	return reports[0], len(reports)
}

func runCLIWithStderr(args []string) (int, []byte, string) {
	var stdout, stderr bytes.Buffer
	err := runWithStderr(context.Background(), args, &stdout, &stderr)
	code := exitCode(err, &stderr)
	return code, stdout.Bytes(), stderr.String()
}

func TestCLITimingsParityAndModes(t *testing.T) {
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeFiles(t, workspace, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"strict":true},"include":["src"]}`,
		"src/a.ts":      "export async function alpha() { return 1; }\nexport function beta() { return 2; }\n",
		"lintai-rules/no-async.ts": `import { dl, rule } from "@lintai/sdk";
export default rule("timing.no-async").version(1)
	.program(dl` + "`" + `
		Decl violation(Fn, Name).
		violation(Fn, Name) :- ts.fn_async(Fn), ts.fn(Fn, _, Name).
	` + "`" + `)
	.report("violation")
	.message((row) => "async " + row.Name);
`,
	})
	testpack.Build(t, repoRoot, workspace, "lintai-rules/no-async.ts")

	// Create a rules lock so locked checks are also verified.
	lockPath := filepath.Join(workspace, "lintai-rules.lock.json")
	if code, _, stderr := runCLIWithStderr([]string{"lock", "--workspace-root", workspace, "--lock-file", lockPath}); code != exitClean {
		t.Fatalf("lintai lock failed (exit %d): %s", code, stderr)
	}

	cases := []struct {
		name string
		args []string
		want int
	}{
		{
			name: "text explicit check",
			args: []string{"check", "--workspace-root", workspace},
			want: exitViolations,
		},
		{
			name: "implicit check json explain",
			args: []string{"--json", "--explain", "--workspace-root", workspace},
			want: exitViolations,
		},
		{
			name: "locked check json",
			args: []string{"check", "--rules-lock", lockPath, "--json", "--workspace-root", workspace},
			want: exitViolations,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			codeOff, outOff, errOff := runCLIWithStderr(tc.args)
			if codeOff != tc.want {
				t.Fatalf("off exit %d, want %d (stderr: %s)", codeOff, tc.want, errOff)
			}
			if _, count := parseTimingsLine(t, errOff); count != 0 {
				t.Fatalf("unexpected timings line when flag is off: %s", errOff)
			}

			codeOn, outOn, errOn := runCLIWithStderr(append(append([]string(nil), tc.args...), "--timings"))
			if codeOn != codeOff {
				t.Fatalf("exit code changed with --timings: got %d want %d", codeOn, codeOff)
			}
			if !bytes.Equal(outOn, outOff) {
				t.Fatalf("stdout bytes differed with --timings:\noff:\n%s\non:\n%s", outOff, outOn)
			}
			report, count := parseTimingsLine(t, errOn)
			if count != 1 {
				t.Fatalf("expected 1 timings line on stderr, got %d:\n%s", count, errOn)
			}
			if report.Version != 1 || !report.Complete || len(report.Rules) != 1 || report.Rules[0].ID != "timing.no-async" || report.Rules[0].Status != engine.TimingStatusCompleted {
				t.Fatalf("unexpected timing report: %+v", report)
			}
		})
	}

	// Suppression write effects must be byte-identical with timings on vs off.
	supOff := filepath.Join(t.TempDir(), "off.json")
	supOn := filepath.Join(t.TempDir(), "on.json")
	codeOff, outOff, _ := runCLIWithStderr([]string{"check", "--workspace-root", workspace, "--json", "--suppress-all", "--suppressions-location", supOff})
	codeOn, outOn, errOn := runCLIWithStderr([]string{"check", "--workspace-root", workspace, "--json", "--suppress-all", "--suppressions-location", supOn, "--timings"})
	if codeOff != exitClean || codeOn != codeOff || !bytes.Equal(outOn, outOff) {
		t.Fatalf("suppression check mismatch: off=(%d,%q) on=(%d,%q)", codeOff, outOff, codeOn, outOn)
	}
	bytesOff, err := os.ReadFile(supOff)
	if err != nil {
		t.Fatal(err)
	}
	bytesOn, err := os.ReadFile(supOn)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytesOff, bytesOn) {
		t.Fatalf("suppression files differed:\noff:\n%s\non:\n%s", bytesOff, bytesOn)
	}
	if _, count := parseTimingsLine(t, errOn); count != 1 {
		t.Fatalf("expected timings line on suppression update, stderr:\n%s", errOn)
	}

	for _, preErrArgs := range [][]string{
		{"check", "--timings", "--explain", "--workspace-root", workspace},
		{"check", "--timings", "--suppress-all", "--prune-suppressions", "--workspace-root", workspace},
	} {
		codeErr, _, errPre := runCLIWithStderr(preErrArgs)
		if codeErr != exitUsage {
			t.Fatalf("pre-engine error (%v) exit = %d, want %d", preErrArgs, codeErr, exitUsage)
		}
		if _, count := parseTimingsLine(t, errPre); count != 0 {
			t.Fatalf("pre-engine failure (%v) must not emit timings line, got:\n%s", preErrArgs, errPre)
		}
	}
}

func TestCLITimingsParsedIndependentlyOfWarningsAndParallelWorkers(t *testing.T) {
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	writeFiles(t, workspace, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"strict":true},"include":["src"]}`,
		"src/a.ts":      "export async function alpha() { return 1; }\n",
		"lintai-rules/ok.ts": `import { dl, rule } from "@lintai/sdk";
export default rule("timing.alpha").version(1)
	.program(dl` + "`" + `
		Decl violation(Fn).
		violation(Fn) :- ts.fn_async(Fn).
	` + "`" + `)
	.report("violation")
	.message(() => "async");
`,
		"lintai-rules/fail.ts": `import { dl, rule } from "@lintai/sdk";
export default rule("timing.beta-fail").version(1)
	.program(dl` + "`" + `
		Decl missing(Fn).
		Decl violation(Fn).
		violation(Fn) :- missing(Fn).
	` + "`" + `)
	.report("violation")
	.expectNonEmpty("missing")
	.message(() => "unreachable");
`,
	})
	testpack.Build(t, repoRoot, workspace, "lintai-rules/*.ts")

	supPath := filepath.Join(t.TempDir(), "suppressions.json")
	args := []string{
		"check", "--workspace-root", workspace, "--json",
		"--rule-workers", "2", "--suppress-all", "--suppressions-location", supPath,
	}
	codeOff, outOff, _ := runCLIWithStderr(args)
	codeOn, outOn, errOn := runCLIWithStderr(append(append([]string(nil), args...), "--timings"))
	if codeOff != exitRuleError || codeOn != codeOff {
		t.Fatalf("exit codes: off=%d on=%d, want %d", codeOff, codeOn, exitRuleError)
	}
	if !bytes.Equal(outOn, outOff) {
		t.Fatalf("stdout differed with --timings:\noff:\n%s\non:\n%s", outOff, outOn)
	}
	if !strings.Contains(errOn, "because selected rules failed") {
		t.Fatalf("expected suppression warning on stderr alongside timings, got:\n%s", errOn)
	}
	report, count := parseTimingsLine(t, errOn)
	if count != 1 {
		t.Fatalf("expected 1 timings line on stderr, got %d:\n%s", count, errOn)
	}
	if report.Version != 1 || !report.Complete || len(report.Rules) != 2 {
		t.Fatalf("unexpected report: %+v", report)
	}
	if report.Rules[0].ID != "timing.alpha" || report.Rules[0].Status != engine.TimingStatusCompleted {
		t.Fatalf("unexpected rule 0: %+v", report.Rules[0])
	}
	if report.Rules[1].ID != "timing.beta-fail" || report.Rules[1].Status != engine.TimingStatusFailed {
		t.Fatalf("unexpected rule 1: %+v", report.Rules[1])
	}
}

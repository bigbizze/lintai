package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"testing"

	"github.com/bigbizze/lintai/internal/tsgo/lintaiapi"
)

func TestExitCodeForExtractionPanic(t *testing.T) {
	recovered := fmt.Errorf("%w in %q: %s", lintaiapi.ErrExtractionPanic, "src/main.ts", "simulated compiler panic")
	panicErr := fmt.Errorf("prepare producer %q: %w", "ts", recovered)
	for _, tc := range []struct {
		name, wantStderr string
		err              error
		want             int
	}{
		{"wrapped extraction panic", panicErr.Error() + "\n", panicErr, exitRuleError},
		{"ordinary error", "invalid configuration\n", errors.New("invalid configuration"), exitUsage},
		{"explicit exit code", "explicit failure: " + panicErr.Error() + "\n", fmt.Errorf("%w: %w", &exitError{code: exitViolations, message: "explicit failure"}, panicErr), exitViolations},
		{"help", "", fmt.Errorf("%w: %w", flag.ErrHelp, panicErr), exitClean},
		{"success", "", nil, exitClean},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			if code := exitCode(tc.err, &stderr); code != tc.want {
				t.Errorf("exit=%d, want %d", code, tc.want)
			}
			if stderr.String() != tc.wantStderr {
				t.Errorf("stderr=%q, want %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}

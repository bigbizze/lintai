package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/bigbizze/lintai/backend"
	"github.com/bigbizze/lintai/backend/typescript"
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/engine"
	"github.com/bigbizze/lintai/internal/rulepack"
	"github.com/bigbizze/lintai/internal/workspace"
	"github.com/bigbizze/lintai/runtime"
	"github.com/bigbizze/lintai/server"
	"github.com/bigbizze/lintai/suppressions"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// ruleSuite is a parsed test-rules manifest. dir is the physical directory of
// the manifest; base and overlay directories are relative to it.
type ruleSuite struct {
	dir    string
	Entry  string     `json:"entry"`
	RuleID string     `json:"rule_id"`
	Base   string     `json:"base"`
	Cases  []ruleCase `json:"cases"`
}

type ruleCase struct {
	Name    string            `json:"name"`
	Overlay *string           `json:"overlay"`
	Analyze []string          `json:"analyze"`
	Expect  []expectedFinding `json:"expect"`
}

type expectedFinding struct {
	AssertionID string `json:"assertion_id"`
	File        string `json:"file"`
}

// findingKey is the identity that a test compares. Messages, proofs, lines
// and fact revisions do not take part.
type findingKey struct {
	ruleID, assertionID, file string
}

func (k findingKey) String() string {
	return fmt.Sprintf("%s/%s %s", k.ruleID, k.assertionID, k.file)
}

func runTestRules(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("lintai test-rules", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	suitePath := flags.String("suite", "", "suite manifest (JSON), relative to the invocation directory")
	root := flags.String("workspace-root", ".", "workspace containing lintai.toml and the rule entry")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected test-rules arguments: %v", flags.Args())
	}
	if *suitePath == "" {
		return fmt.Errorf("lintai test-rules requires --suite <suite.json>")
	}
	// The first interrupt or termination cancels the run so that the case
	// directories are removed; a second one ends the process at once.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop)

	physical, err := bindWorkspace(*root)
	if err != nil {
		return err
	}
	suite, err := loadRuleSuite(*suitePath)
	if err != nil {
		return err
	}
	config, err := workspace.LoadWorkspaceConfig(filepath.Join(physical, "lintai.toml"), false)
	if err != nil {
		return err
	}
	if !slices.Contains(config.Entries, suite.Entry) {
		return fmt.Errorf("suite entry %s is not in [rules].entries of %s", suite.Entry, filepath.Join(physical, "lintai.toml"))
	}
	var policy map[string]engine.RulePolicy
	if rulePolicy, ok := config.Rule[suite.RuleID]; ok {
		if rulePolicy.Severity == string(diagnostics.SeverityOff) {
			return fmt.Errorf("rule %s has severity off in lintai.toml; a disabled rule cannot be tested", suite.RuleID)
		}
		policy = map[string]engine.RulePolicy{suite.RuleID: rulePolicy}
	}
	if err := workspace.ValidatePatterns(workspace.ScopeOptions{Exclude: config.Exclude, Include: config.Include}); err != nil {
		return err
	}
	settings, err := typeScriptSettings(config, "", "", "", false, "", false, nil, nil)
	if err != nil {
		return err
	}
	tempParent, err := testRulesTempParent(physical, suite.dir)
	if err != nil {
		return err
	}
	trees, err := buildCaseTrees(suite, config)
	if err != nil {
		return err
	}

	pack, err := rulepack.Compile(ctx, physical, []string{suite.Entry})
	if err != nil {
		return &exitError{code: exitRuleError, message: "lintai test-rules: cannot compile " + suite.Entry + ": " + err.Error()}
	}
	packCtx := rulepack.WithOperationPack(ctx, pack)
	list, err := engine.ListRules(packCtx, physical)
	if err != nil {
		return &exitError{code: exitRuleError, message: "lintai test-rules: cannot load rule metadata: " + err.Error()}
	}
	if len(list.Errors) > 0 {
		lines := []string{"lintai test-rules: cannot load rule metadata:"}
		for _, item := range list.Errors {
			lines = append(lines, fmt.Sprintf("  %s: %s", item.Path, item.Message))
		}
		return &exitError{code: exitRuleError, message: strings.Join(lines, "\n")}
	}
	if len(list.Rules) != 1 || list.Rules[0].ID != suite.RuleID {
		ids := make([]string, 0, len(list.Rules))
		for _, item := range list.Rules {
			ids = append(ids, item.ID)
		}
		return fmt.Errorf("entry %s declares rule %s, not %s", suite.Entry, strings.Join(ids, ", "), suite.RuleID)
	}

	failed, errored := 0, 0
	for index, item := range suite.Cases {
		if err := ctx.Err(); err != nil {
			return &exitError{code: exitRuleError, message: "lintai test-rules: cancelled"}
		}
		report := runRuleCase(packCtx, tempParent, settings, policy, suite.RuleID, item, trees[index])
		report.print(stdout)
		switch {
		case len(report.errors) > 0:
			errored++
		case !report.passed():
			failed++
		}
	}
	if err := ctx.Err(); err != nil {
		return &exitError{code: exitRuleError, message: "lintai test-rules: cancelled"}
	}
	total := len(suite.Cases)
	switch {
	case errored > 0:
		return &exitError{code: exitRuleError, message: fmt.Sprintf("lintai test-rules: %d of %d cases could not run, %d failed", errored, total, failed)}
	case failed > 0:
		return &exitError{code: exitViolations, message: fmt.Sprintf("lintai test-rules: %d of %d cases failed", failed, total)}
	}
	_, err = fmt.Fprintf(stdout, "lintai test-rules: %d cases passed\n", total)
	return err
}

// caseReport is the outcome of one case. errors are run errors: an analysis
// failure, a rule execution error or a result that the comparison cannot use.
type caseReport struct {
	name               string
	missingAnalyzed    []string
	missing            []countedFinding
	unexpected         []countedFinding
	errors             []string
	warnings, logLines []string
}

type countedFinding struct {
	key   findingKey
	count int
}

func (r caseReport) passed() bool {
	return len(r.errors) == 0 && len(r.missingAnalyzed) == 0 && len(r.missing) == 0 && len(r.unexpected) == 0
}

func (r caseReport) print(stdout io.Writer) {
	for _, line := range r.logLines {
		fmt.Fprintf(os.Stderr, "lintai test-rules: case %q: %s\n", r.name, line)
	}
	for _, warning := range r.warnings {
		fmt.Fprintf(os.Stderr, "lintai test-rules: case %q: warning: %s\n", r.name, warning)
	}
	switch {
	case len(r.errors) > 0:
		fmt.Fprintf(stdout, "ERROR %q\n", r.name)
	case r.passed():
		fmt.Fprintf(stdout, "PASS %q\n", r.name)
		return
	default:
		fmt.Fprintf(stdout, "FAIL %q\n", r.name)
	}
	for _, message := range r.errors {
		fmt.Fprintf(stdout, "  error: %s\n", message)
	}
	for _, file := range r.missingAnalyzed {
		fmt.Fprintf(stdout, "  not analyzed: %s\n", file)
	}
	for _, item := range r.missing {
		fmt.Fprintf(stdout, "  missing %d: %s\n", item.count, item.key)
	}
	for _, item := range r.unexpected {
		fmt.Fprintf(stdout, "  unexpected %d: %s\n", item.count, item.key)
	}
}

// runRuleCase materializes the case, checks it in a fresh session and removes
// the case directory again.
func runRuleCase(ctx context.Context, tempParent string, settings []typescript.Options, policy map[string]engine.RulePolicy, ruleID string, item ruleCase, tree *fixtureTree) caseReport {
	report := caseReport{name: item.Name}
	fail := func(format string, args ...any) caseReport {
		report.errors = append(report.errors, fmt.Sprintf(format, args...))
		return report
	}
	dir, err := os.MkdirTemp(tempParent, "lintai-test-rules-")
	if err != nil {
		return fail("create the case directory: %v", err)
	}
	defer os.RemoveAll(dir)
	caseRoot, err := tree.materialize(dir)
	if err != nil {
		return fail("materialize the case: %v", err)
	}
	var log bytes.Buffer
	producers := make([]backend.Producer, 0, len(settings))
	for _, setting := range settings {
		producer := typescript.New(setting)
		producer.Log = &log
		producers = append(producers, producer)
	}
	session, err := openSession(engine.Config{WorkspaceRoot: caseRoot, Rule: policy, FactLimit: engine.DefaultFactLimit}, producers...)
	if err != nil {
		return fail("analysis failed: %v", err)
	}
	result, err := session.Check(ctx)
	closeErr := session.Close()
	if text := strings.TrimRight(log.String(), "\n"); text != "" {
		report.logLines = strings.Split(text, "\n")
	}
	if err != nil {
		return fail("analysis failed: %v", err)
	}
	if closeErr != nil {
		return fail("analysis failed: %v", closeErr)
	}
	report.warnings = result.Warnings
	if len(result.Suppressed) > 0 || len(result.UnusedSuppressions) > 0 {
		report.errors = append(report.errors, "the run applied suppressions; a case must not have any")
	}
	for _, file := range item.Analyze {
		if !slices.Contains(result.AnalyzedFiles, file) {
			report.missingAnalyzed = append(report.missingAnalyzed, file)
		}
	}
	actual := make(map[findingKey]int)
	for _, found := range result.Diagnostics {
		switch found.DiagnosticKind {
		case diagnostics.KindArchitectureViolation:
			if found.SourceLocation == nil || found.SourceLocation.File == "" || found.AssertionID == "" {
				report.errors = append(report.errors, fmt.Sprintf("violation of %s/%s has no location", found.RuleID, found.AssertionID))
				continue
			}
			actual[findingKey{found.RuleID, found.AssertionID, found.SourceLocation.File}]++
		case diagnostics.KindRuleExecutionError:
			report.errors = append(report.errors, fmt.Sprintf("rule %s failed in phase %s: %s", found.RuleID, found.Phase, found.Message))
		case diagnostics.KindRuleConfigurationError:
			report.errors = append(report.errors, fmt.Sprintf("rule %s/%s reported a configuration error: %s%s", found.RuleID, found.AssertionID, found.Message, server.ConfigEntrySuffix(found)))
		default:
			report.errors = append(report.errors, fmt.Sprintf("unexpected diagnostic kind %q from rule %s: %s", found.DiagnosticKind, found.RuleID, found.Message))
		}
	}
	expected := make(map[findingKey]int)
	for _, finding := range item.Expect {
		expected[findingKey{ruleID, finding.AssertionID, finding.File}]++
	}
	report.missing = findingDifference(expected, actual)
	report.unexpected = findingDifference(actual, expected)
	return report
}

// findingDifference returns the findings of want that got lacks, with the
// number lacking, in sorted order.
func findingDifference(want, got map[findingKey]int) []countedFinding {
	var difference []countedFinding
	for key, count := range want {
		if lacking := count - got[key]; lacking > 0 {
			difference = append(difference, countedFinding{key, lacking})
		}
	}
	slices.SortFunc(difference, func(a, b countedFinding) int {
		return strings.Compare(a.key.ruleID+"\x00"+a.key.assertionID+"\x00"+a.key.file, b.key.ruleID+"\x00"+b.key.assertionID+"\x00"+b.key.file)
	})
	return difference
}

// testRulesTempParent returns the physical temporary directory, which must be
// outside the author workspace and the suite directory.
func testRulesTempParent(workspaceRoot, suiteDir string) (string, error) {
	absolute, err := filepath.Abs(os.TempDir())
	if err != nil {
		return "", fmt.Errorf("temporary directory %s: %w", os.TempDir(), err)
	}
	parent, err := workspace.PhysicalPath(absolute)
	if err != nil {
		return "", fmt.Errorf("temporary directory %s: %w", os.TempDir(), err)
	}
	info, err := os.Stat(parent)
	if err != nil {
		return "", fmt.Errorf("temporary directory %s: %w", parent, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("the temporary directory %s is not a directory", parent)
	}
	for _, root := range []string{workspaceRoot, suiteDir} {
		relative, err := filepath.Rel(root, parent)
		if err != nil {
			return "", fmt.Errorf("compare the temporary directory %s with %s: %w", parent, root, err)
		}
		if filepath.IsLocal(relative) {
			return "", fmt.Errorf("the temporary directory %s is inside %s; set TMPDIR to a directory outside the workspace and the suite", parent, root)
		}
	}
	return parent, nil
}

func inheritedInputPath(value string) (string, error) {
	switch {
	case value == "":
		return "", errors.New("the path is empty")
	case filepath.IsAbs(value) || strings.HasPrefix(value, "/") || filepath.VolumeName(value) != "" || strings.Contains(value, ":"):
		return "", errors.New("test-rules requires a path relative to the workspace root")
	case strings.Contains(value, `\`):
		return "", errors.New("the path must use / separators")
	case slices.Contains(strings.Split(value, "/"), ".."):
		return "", errors.New("the path must not contain ..")
	}
	cleaned := path.Clean(value)
	if cleaned == "." {
		return "", errors.New("the path names the workspace root")
	}
	return cleaned, nil
}

// loadRuleSuite reads the manifest through its physical path.
func loadRuleSuite(name string) (ruleSuite, error) {
	absolute, err := filepath.Abs(name)
	if err != nil {
		return ruleSuite{}, fmt.Errorf("suite %s: %w", name, err)
	}
	physical, err := workspace.PhysicalPath(absolute)
	if err != nil {
		return ruleSuite{}, fmt.Errorf("suite %s: %w", name, err)
	}
	info, err := os.Stat(physical)
	if err != nil {
		return ruleSuite{}, fmt.Errorf("suite %s: %w", name, err)
	}
	if !info.Mode().IsRegular() {
		return ruleSuite{}, fmt.Errorf("suite %s is not a regular file", name)
	}
	data, err := os.ReadFile(physical)
	if err != nil {
		return ruleSuite{}, fmt.Errorf("suite %s: %w", name, err)
	}
	suite, err := parseRuleSuite(data)
	if err != nil {
		return ruleSuite{}, fmt.Errorf("suite %s: %w", name, err)
	}
	suite.dir = filepath.Dir(physical)
	return suite, nil
}

// parseRuleSuite accepts exactly one JSON object with the manifest fields.
// encoding/json/v2 rejects invalid UTF-8, duplicate keys, keys in another
// letter case and data after the object; null is rejected before decoding.
func parseRuleSuite(data []byte) (ruleSuite, error) {
	decoder := jsontext.NewDecoder(bytes.NewReader(data))
	for {
		token, err := decoder.ReadToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return ruleSuite{}, fmt.Errorf("invalid JSON: %w", err)
		}
		if token.Kind() == 'n' {
			return ruleSuite{}, fmt.Errorf("invalid JSON: null at %s", decoder.StackPointer())
		}
	}
	var suite ruleSuite
	if err := jsonv2.Unmarshal(data, &suite, jsonv2.RejectUnknownMembers(true)); err != nil {
		return ruleSuite{}, fmt.Errorf("invalid JSON: %w", err)
	}
	if suite.Entry == "" {
		return ruleSuite{}, errors.New(`"entry" must not be empty`)
	}
	if err := runtime.ValidateRuleID(suite.RuleID); err != nil {
		return ruleSuite{}, fmt.Errorf(`"rule_id": %w`, err)
	}
	if err := checkCasePath(suite.Base); err != nil {
		return ruleSuite{}, fmt.Errorf(`"base" %q: %w`, suite.Base, err)
	}
	if len(suite.Cases) == 0 {
		return ruleSuite{}, errors.New(`"cases" must not be empty`)
	}
	names := make(map[string]struct{}, len(suite.Cases))
	positive := false
	for index, item := range suite.Cases {
		where := fmt.Sprintf("cases[%d]", index)
		if item.Name == "" {
			return ruleSuite{}, fmt.Errorf(`%s: "name" must not be empty`, where)
		}
		if _, duplicate := names[item.Name]; duplicate {
			return ruleSuite{}, fmt.Errorf("%s: duplicate case name %q", where, item.Name)
		}
		names[item.Name] = struct{}{}
		if item.Overlay != nil {
			if err := checkCasePath(*item.Overlay); err != nil {
				return ruleSuite{}, fmt.Errorf(`%s: "overlay" %q: %w`, where, *item.Overlay, err)
			}
		}
		if len(item.Analyze) == 0 {
			return ruleSuite{}, fmt.Errorf(`%s: "analyze" must not be empty`, where)
		}
		for i, file := range item.Analyze {
			if err := checkCasePath(file); err != nil {
				return ruleSuite{}, fmt.Errorf(`%s: "analyze"[%d] %q: %w`, where, i, file, err)
			}
			if slices.Contains(item.Analyze[:i], file) {
				return ruleSuite{}, fmt.Errorf(`%s: "analyze" lists %s twice`, where, file)
			}
		}
		if item.Expect == nil {
			return ruleSuite{}, fmt.Errorf(`%s: missing field "expect"`, where)
		}
		for i, finding := range item.Expect {
			at := fmt.Sprintf(`%s: "expect"[%d]`, where, i)
			if finding.AssertionID == "" {
				return ruleSuite{}, fmt.Errorf(`%s: "assertion_id" must not be empty`, at)
			}
			if err := checkCasePath(finding.File); err != nil {
				return ruleSuite{}, fmt.Errorf(`%s: "file" %q: %w`, at, finding.File, err)
			}
		}
		positive = positive || len(item.Expect) > 0
	}
	if !positive {
		return ruleSuite{}, errors.New("the suite has no positive expectation; at least one case must expect a finding")
	}
	return suite, nil
}

// checkCasePath accepts a canonical, slash-separated relative path with no
// empty, "." or ".." component.
func checkCasePath(value string) error {
	if value == "" {
		return errors.New("the path is empty")
	}
	if !fs.ValidPath(value) || value == "." || strings.ContainsAny(value, "\\\x00") {
		return errors.New("expected a canonical relative path with / separators and no . or .. components")
	}
	if _, err := filepath.Localize(value); err != nil {
		return err
	}
	return nil
}

// fixtureLayer is the content of a base or overlay directory under its
// destination names.
type fixtureLayer struct {
	dirs  []string
	files map[string][]byte
}

// fixtureTree is the workspace of one case: the base with its overlay.
type fixtureTree struct {
	// entries maps the folded spelling of every path to its exact spelling
	// and kind, so two spellings of one name on a case-insensitive or
	// normalizing file system are rejected.
	entries map[string]fixtureEntry
	files   map[string][]byte
	dirs    []string
}

type fixtureEntry struct {
	spelling string
	dir      bool
}

var reservedRootNames = []string{"lintai.toml", suppressions.DefaultFile, engine.DefaultRulesLockFile, ".lintai"}

func foldName(name string) string {
	return cases.Fold().String(norm.NFC.String(name))
}

// buildCaseTrees reads every layer once and composes the tree of each case.
// It checks the inputs that the configuration makes every case supply.
func buildCaseTrees(suite ruleSuite, config workspace.WorkspaceConfig) ([]*fixtureTree, error) {
	root, err := os.OpenRoot(suite.dir)
	if err != nil {
		return nil, fmt.Errorf("suite directory %s: %w", suite.dir, err)
	}
	defer root.Close()
	layerNames := []string{suite.Base}
	for _, item := range suite.Cases {
		if item.Overlay == nil {
			continue
		}
		if *item.Overlay == suite.Base {
			return nil, fmt.Errorf("case %q: the overlay is the base directory %s", item.Name, *item.Overlay)
		}
		if !slices.Contains(layerNames, *item.Overlay) {
			layerNames = append(layerNames, *item.Overlay)
		}
	}
	for i, first := range layerNames {
		for _, second := range layerNames[i+1:] {
			if overlaps(root, first, second) {
				return nil, fmt.Errorf("fixture directories %s and %s overlap; base and overlay directories must be distinct and not nested", first, second)
			}
		}
	}
	layers := make(map[string]*fixtureLayer, len(layerNames))
	for _, name := range layerNames {
		if layers[name], err = readFixtureLayer(root, name); err != nil {
			return nil, err
		}
	}
	trees := make([]*fixtureTree, 0, len(suite.Cases))
	for _, item := range suite.Cases {
		tree := &fixtureTree{entries: make(map[string]fixtureEntry), files: make(map[string][]byte)}
		if err := tree.add(layers[suite.Base]); err != nil {
			return nil, fmt.Errorf("case %q: base %s: %w", item.Name, suite.Base, err)
		}
		if item.Overlay != nil {
			if err := tree.add(layers[*item.Overlay]); err != nil {
				return nil, fmt.Errorf("case %q: overlay %s: %w", item.Name, *item.Overlay, err)
			}
		}
		if err := tree.requireInherited(config); err != nil {
			return nil, fmt.Errorf("case %q: %w", item.Name, err)
		}
		trees = append(trees, tree)
	}
	return trees, nil
}

// overlaps reports whether one directory is the other or contains it. Both
// names passed checkCasePath; ancestors are compared by file identity, so a
// case-insensitive spelling of the same directory also overlaps.
func overlaps(root *os.Root, first, second string) bool {
	within := func(inner, outer string) bool {
		outerInfo, err := root.Stat(filepath.FromSlash(outer))
		if err != nil {
			return false
		}
		for current := inner; current != "."; current = path.Dir(current) {
			if info, err := root.Stat(filepath.FromSlash(current)); err == nil && os.SameFile(info, outerInfo) {
				return true
			}
		}
		return false
	}
	return within(first, second) || within(second, first)
}

// readFixtureLayer reads a directory of the suite. Every component of its name
// must be a directory, not a link; it may contain only directories and
// regular files named <destination>.fixture.
func readFixtureLayer(root *os.Root, dir string) (*fixtureLayer, error) {
	parts := strings.Split(dir, "/")
	for i := range parts {
		current := strings.Join(parts[:i+1], "/")
		info, err := root.Lstat(filepath.FromSlash(current))
		if err != nil {
			return nil, fmt.Errorf("fixture directory %s: %w", dir, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("fixture directory %s: %s is not a directory", dir, current)
		}
	}
	layer := &fixtureLayer{files: make(map[string][]byte)}
	if err := layer.read(root, dir, ""); err != nil {
		return nil, fmt.Errorf("fixture directory %s: %w", dir, err)
	}
	return layer, nil
}

func (l *fixtureLayer) read(root *os.Root, source, destination string) error {
	directory, err := root.Open(filepath.FromSlash(source))
	if err != nil {
		return err
	}
	entries, err := directory.ReadDir(-1)
	directory.Close()
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		sourceName := path.Join(source, name)
		mode := entry.Type()
		switch {
		case mode.IsDir():
			if err := checkDestinationName(name); err != nil {
				return fmt.Errorf("%s: %w", sourceName, err)
			}
			target := path.Join(destination, name)
			l.dirs = append(l.dirs, target)
			if err := l.read(root, sourceName, target); err != nil {
				return err
			}
		case mode.IsRegular():
			target, ok := strings.CutSuffix(name, ".fixture")
			if !ok {
				return fmt.Errorf("%s: a fixture file name must end in .fixture", sourceName)
			}
			if err := checkDestinationName(target); err != nil {
				return fmt.Errorf("%s: %w", sourceName, err)
			}
			data, err := root.ReadFile(filepath.FromSlash(sourceName))
			if err != nil {
				return err
			}
			l.files[path.Join(destination, target)] = data
		case mode&fs.ModeSymlink != 0:
			return fmt.Errorf("%s is a symbolic link; fixtures may contain only directories and regular files", sourceName)
		default:
			return fmt.Errorf("%s is not a regular file or directory", sourceName)
		}
	}
	return nil
}

func checkDestinationName(name string) error {
	switch {
	case name == "" || name == "." || name == "..":
		return fmt.Errorf("invalid destination name %q", name)
	case !utf8.ValidString(name) || strings.ContainsAny(name, "\\\x00"):
		return fmt.Errorf("destination name %q must be UTF-8 without \\ or NUL", name)
	}
	return nil
}

// add places a layer in the tree. A later layer can replace a file of an
// earlier layer only under the exact same path.
func (t *fixtureTree) add(layer *fixtureLayer) error {
	for _, dir := range layer.dirs {
		if err := t.place(dir, true); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(layer.files)) {
		if err := t.place(name, false); err != nil {
			return err
		}
		t.files[name] = layer.files[name]
	}
	return nil
}

func (t *fixtureTree) place(name string, dir bool) error {
	parts := strings.Split(name, "/")
	if folded := foldName(parts[0]); slices.ContainsFunc(reservedRootNames, func(reserved string) bool { return foldName(reserved) == folded }) {
		return fmt.Errorf("%s: %s is reserved at the workspace root", name, parts[0])
	}
	for i := range parts {
		prefix := strings.Join(parts[:i+1], "/")
		isDir := dir || i < len(parts)-1
		key := foldName(prefix)
		existing, found := t.entries[key]
		switch {
		case !found:
			t.entries[key] = fixtureEntry{spelling: prefix, dir: isDir}
			if isDir {
				t.dirs = append(t.dirs, prefix)
			}
		case existing.spelling != prefix:
			return fmt.Errorf("%s collides with %s", prefix, existing.spelling)
		case existing.dir != isDir:
			return fmt.Errorf("%s is both a file and a directory", prefix)
		}
	}
	return nil
}

// requireInherited checks that the case supplies the exact sources, the
// source-link files and their source configurations that lintai.toml names.
func (t *fixtureTree) requireInherited(config workspace.WorkspaceConfig) error {
	for _, source := range config.Sources {
		name, err := inheritedInputPath(source)
		if err != nil {
			return fmt.Errorf("[workspace].sources entry %q: %w", source, err)
		}
		if _, ok := t.files[name]; !ok {
			return fmt.Errorf("the case does not supply %s, an exact source in [workspace].sources", name)
		}
	}
	for _, namespace := range slices.Sorted(maps.Keys(config.Producers)) {
		links := config.Producers[namespace].SourceLinks
		if links == "" {
			continue
		}
		name, err := inheritedInputPath(links)
		if err != nil {
			return fmt.Errorf("[producers.%s].source_links %q: %w", namespace, links, err)
		}
		data, ok := t.files[name]
		if !ok {
			return fmt.Errorf("the case does not supply %s, the source links of producer %s", name, namespace)
		}
		// The producer validates the document itself; only the configurations
		// that it names must exist in the case.
		var document struct {
			Entries []struct {
				SourceTsconfig any `json:"sourceTsconfig"`
			} `json:"entries"`
		}
		if json.Unmarshal(data, &document) != nil {
			continue
		}
		for _, entry := range document.Entries {
			config, ok := entry.SourceTsconfig.(string)
			if !ok {
				continue
			}
			configName, err := inheritedInputPath(config)
			if err != nil {
				return fmt.Errorf("%s sourceTsconfig %q: %w", name, config, err)
			}
			if _, ok := t.files[configName]; !ok {
				return fmt.Errorf("the case does not supply %s, a sourceTsconfig named by %s", configName, name)
			}
		}
	}
	return nil
}

// materialize writes the tree into the empty directory dir and returns its
// physical path. Files are created exclusively, so a name that the host file
// system treats as an existing one is an error, not a replacement.
func (t *fixtureTree) materialize(dir string) (string, error) {
	physical, err := workspace.PhysicalPath(dir)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(physical)
	if err != nil {
		return "", err
	}
	defer root.Close()
	for _, name := range t.dirs {
		if err := root.Mkdir(filepath.FromSlash(name), 0o755); err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(t.files)) {
		file, err := root.OpenFile(filepath.FromSlash(name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return "", fmt.Errorf("%s collides on the host file system: %w", name, err)
		}
		_, writeErr := file.Write(t.files[name])
		closeErr := file.Close()
		if err := errors.Join(writeErr, closeErr); err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
	}
	return physical, nil
}

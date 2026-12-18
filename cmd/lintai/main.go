package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/bigbizze/lintai/backend"
	"github.com/bigbizze/lintai/backend/typescript"
	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/engine"
	"github.com/bigbizze/lintai/internal/rulepack"
	"github.com/bigbizze/lintai/internal/tsgo/lintaiapi"
	"github.com/bigbizze/lintai/internal/workspace"
	"github.com/bigbizze/lintai/observe"
	"github.com/bigbizze/lintai/server"
)

// Exit codes. CI can tell "the rules found violations" apart from "lintai
// could not check the workspace".
const (
	exitClean      = 0
	exitViolations = 1
	exitUsage      = 2
	exitRuleError  = 3
)

// exitError carries an exit code. An error without one is a usage or
// configuration error.
type exitError struct {
	code    int
	message string
}

func (e *exitError) Error() string {
	return e.message
}

func main() {
	os.Exit(exitCode(run(context.Background(), os.Args[1:], os.Stdout), os.Stderr))
}

func exitCode(err error, stderr io.Writer) int {
	if err == nil {
		return exitClean
	}
	if errors.Is(err, flag.ErrHelp) {
		return exitClean
	}
	fmt.Fprintln(stderr, err.Error())
	var coded *exitError
	if errors.As(err, &coded) {
		return coded.code
	}
	if errors.Is(err, lintaiapi.ErrExtractionPanic) {
		return exitRuleError
	}
	return exitUsage
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	return runWithStderr(ctx, args, stdout, os.Stderr)
}

func runWithStderr(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "build-rules":
			return runBuildRules(ctx, args[1:])
		case "check":
			return runOnce(ctx, args[1:], stdout, stderr)
		case "serve":
			if len(args) != 1 {
				return fmt.Errorf("unexpected serve arguments: %v", args[1:])
			}
			return runServe(ctx)
		case "schema":
			return runSchema(ctx, args[1:], stdout)
		case "facts":
			return runFacts(ctx, args[1:], stdout)
		case "scope":
			return runScope(ctx, args[1:], stdout)
		case "lock":
			return runLock(ctx, args[1:], stdout)
		case "rules":
			return runRules(ctx, args[1:], stdout)
		case "test-rules":
			return runTestRules(ctx, args[1:], stdout)
		}
	}
	return runOnce(ctx, args, stdout, stderr)
}

func runBuildRules(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("lintai build-rules", flag.ContinueOnError)
	root := flags.String("workspace-root", ".", "workspace containing lintai.toml")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected build-rules arguments: %v", flags.Args())
	}
	physical, err := bindWorkspace(*root)
	if err != nil {
		return err
	}
	config, err := workspace.LoadWorkspaceConfig(filepath.Join(physical, "lintai.toml"), false)
	if err != nil {
		return err
	}
	return rulepack.Build(ctx, physical, config.Entries)
}

// The CLI constructs these producers for this session. Release them if
// validation fails before Open can take ownership.
func openSession(options engine.Config, producers ...backend.Producer) (*engine.Session, error) {
	session, err := engine.Open(options, producers...)
	if err != nil {
		for _, producer := range producers {
			_ = producer.Close()
		}
	}
	return session, err
}

func runSchema(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("lintai schema", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	workspaceRoot := flags.String("workspace-root", ".", "workspace root whose configured producer catalog to print")
	configPath := flags.String("config", "", "lintai.toml file (relative to the invocation directory)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	settings, _, physical, err := captureTypeScriptSettings(*workspaceRoot, *configPath, "", false, "", false, nil, nil)
	if err != nil {
		return err
	}
	producers := make([]backend.Producer, 0, len(settings))
	for _, item := range settings {
		producers = append(producers, newBackend(item))
	}
	session, err := openSession(engine.Config{WorkspaceRoot: physical}, producers...)
	if err != nil {
		return err
	}
	defer session.Close()
	schema, err := session.Schema(ctx)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, schema)
	return err
}

type stringList []string

func (l *stringList) String() string {
	return strings.Join(*l, ",")
}

func (l *stringList) Set(value string) error {
	*l = append(*l, value)
	return nil
}

func runFacts(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("lintai facts", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	workspaceRoot := flags.String("workspace-root", ".", "workspace root to analyze")
	configPath := flags.String("config", "", "lintai.toml file (relative to the invocation directory)")
	var excludes stringList
	flags.Var(&excludes, "exclude", "glob of workspace files to leave out of the snapshot (repeatable)")
	var sources stringList
	flags.Var(&sources, "source", "exact workspace source file to select (repeatable)")
	files := flags.String("files", "", "files in the snapshot: tsconfig (files that tsc compiles) or walk (every walked file)")
	sourceLinks := flags.String("source-links", "", "JSON source-entry associations, relative to --workspace-root")
	var relations stringList
	flags.Var(&relations, "relation", "qualified base relation to print (repeatable; default: all)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	settings, _, physical, err := captureTypeScriptSettings(*workspaceRoot, *configPath, *files, flagProvided(flags, "files"), *sourceLinks, flagProvided(flags, "source-links"), excludes, sources)
	if err != nil {
		return err
	}
	producers := make([]backend.Producer, 0, len(settings))
	for _, item := range settings {
		producers = append(producers, newBackend(item))
	}
	session, err := openSession(engine.Config{WorkspaceRoot: physical}, producers...)
	if err != nil {
		return err
	}
	defer session.Close()
	output, err := session.Facts(ctx, relations)
	if err != nil {
		return err
	}
	if output != "" {
		fmt.Fprintln(stdout, output)
	}
	return nil
}

func runServe(ctx context.Context) error {
	instance := server.NewWithFactory(func(params server.InitializeParams) (server.Analyzer, error) {
		return bindServeSession(params)
	})
	instance.Log = os.Stderr
	return instance.Serve(ctx, os.Stdin, os.Stdout)
}

// bindWorkspace resolves a workspace path to the existing physical directory,
// in its on-disk letter case, that a command or connection uses until it ends.
func bindWorkspace(root string) (string, error) {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("workspace root %s: %w", root, err)
	}
	physical, err := workspace.PhysicalPath(absolute)
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("workspace root %s does not exist", absolute)
	}
	if err != nil {
		return "", fmt.Errorf("workspace root %s: %w", absolute, err)
	}
	info, err := os.Stat(physical)
	if err != nil {
		return "", fmt.Errorf("workspace root %s: %w", absolute, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("workspace root %s is not a directory", absolute)
	}
	return physical, nil
}

// serveSession serves the workspace its connection bound. It owns the
// configuration receipt and the engine opened from it, and replaces the engine
// when the configuration changes. alias is the client's spelling of the
// workspace; absolute settings under it are rebased onto root.
type serveSession struct {
	params  server.InitializeParams
	root    string
	alias   string
	config  workspace.WorkspaceConfig
	session *engine.Session
	// rules keeps the rule inputs it validated, so that later requests can use
	// stat hints instead of hashing every input again.
	rules rulepack.Ensurer
}

func bindServeSession(params server.InitializeParams) (*serveSession, error) {
	root, err := bindWorkspace(params.WorkspaceRoot)
	if err != nil {
		return nil, err
	}
	alias := params.WorkspaceAlias
	if alias == "" {
		alias = params.WorkspaceRoot
	}
	return &serveSession{params: params, root: root, alias: alias}, nil
}

// configure keeps the engine while the configuration it read is unchanged and
// otherwise opens a new engine on the same bound directory.
func (s *serveSession) configure(ctx context.Context) (err error) {
	defer func() {
		if err != nil {
			_ = s.release()
		}
	}()
	if err = ctx.Err(); err != nil {
		return err
	}
	if s.session != nil && len(s.config.Observations.Records()) != 0 {
		var changed *observe.Record
		changed, err = s.config.Observations.Changed(ctx, observe.Quick)
		if err != nil {
			return fmt.Errorf("validate workspace configuration: %w", err)
		}
		if changed == nil {
			return ctx.Err()
		}
	}
	settings, config, err := readProjectSettings(s.root, s.alias, "", "", false, "", false, nil, nil)
	if err != nil {
		return fmt.Errorf("load workspace configuration: %w", err)
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = s.release(); err != nil {
		return err
	}
	producers := make([]backend.Producer, 0, len(settings))
	for _, item := range settings {
		producers = append(producers, newBackend(item))
	}
	s.session, err = openSession(engine.Config{
		WorkspaceRoot: s.root, Rule: config.Rule, FactLimit: s.params.FactLimit, RuleWorkers: s.params.RuleWorkers,
		RulesLock: engine.RebasePath(s.alias, s.root, s.params.RulesLock), SuppressionsLocation: engine.RebasePath(s.alias, s.root, s.params.SuppressionsLocation),
		ConfigLocations: config.Locations,
	}, producers...)
	if err != nil {
		return err
	}
	s.config = config
	return nil
}

// ensureRules makes the rule pack current for the configuration that configure
// just read and returns its identity for the engine's next operation. A rules
// lock turns this step off, because a locked pack is verified and never rebuilt.
func (s *serveSession) ensureRules(ctx context.Context) (string, error) {
	if s.params.RulesLock != "" {
		return "", nil
	}
	digest, err := s.rules.EnsureDigest(ctx, s.root, s.config.Entries, observe.Quick)
	if failedRebuild(ctx, err) {
		return "", fmt.Errorf("cannot rebuild the rule pack: %w", err)
	}
	return digest, err
}

func (s *serveSession) RefreshFile(ctx context.Context, file string) (engine.FilesResult, error) {
	if err := s.configure(ctx); err != nil {
		return engine.FilesResult{}, err
	}
	digest, err := s.ensureRules(ctx)
	if err != nil {
		return engine.FilesResult{}, err
	}
	return s.session.RefreshFile(rulepack.WithExpectedDigest(ctx, digest), file)
}

func (s *serveSession) RefreshAll(ctx context.Context) (engine.FilesResult, error) {
	if err := s.configure(ctx); err != nil {
		return engine.FilesResult{}, err
	}
	digest, err := s.ensureRules(ctx)
	if err != nil {
		return engine.FilesResult{}, err
	}
	return s.session.RefreshAll(rulepack.WithExpectedDigest(ctx, digest))
}

// release closes the engine. The session keeps its bound directory.
func (s *serveSession) release() error {
	s.config = workspace.WorkspaceConfig{}
	if s.session == nil {
		return nil
	}
	session := s.session
	s.session = nil
	return session.Close()
}

func (s *serveSession) Close() error { return s.release() }

func flagProvided(flags *flag.FlagSet, name string) bool {
	provided := false
	flags.Visit(func(item *flag.Flag) {
		if item.Name == name {
			provided = true
		}
	})
	return provided
}

// captureTypeScriptSettings binds the workspace path to its physical directory
// before it reads the configuration, and returns the settings read through
// that directory with the directory.
func captureTypeScriptSettings(workspaceRoot, explicitConfig, filesOverride string, filesSet bool, sourceLinksOverride string, sourceLinksSet bool, invocationExcludes, invocationSources []string) ([]typescript.Options, workspace.WorkspaceConfig, string, error) {
	physical, err := bindWorkspace(workspaceRoot)
	if err != nil {
		return nil, workspace.WorkspaceConfig{}, "", err
	}
	settings, config, err := readProjectSettings(physical, workspaceRoot, explicitConfig, filesOverride, filesSet, sourceLinksOverride, sourceLinksSet, invocationExcludes, invocationSources)
	return settings, config, physical, err
}

// readProjectSettings reads the configuration of the bound physical directory.
// Absolute paths under alias, the caller's spelling of the workspace, are
// rebased onto that directory. alias never selects the workspace.
func readProjectSettings(physical, alias, explicitConfig, filesOverride string, filesSet bool, sourceLinksOverride string, sourceLinksSet bool, invocationExcludes, invocationSources []string) ([]typescript.Options, workspace.WorkspaceConfig, error) {
	invocationDir, err := os.Getwd()
	if err != nil {
		return nil, workspace.WorkspaceConfig{}, err
	}
	configPath, optional, err := workspace.ResolveConfigPath(physical, invocationDir, explicitConfig)
	if err != nil {
		return nil, workspace.WorkspaceConfig{}, err
	}
	config, err := workspace.LoadWorkspaceConfig(engine.RebasePath(alias, physical, configPath), optional)
	if err != nil {
		return nil, workspace.WorkspaceConfig{}, err
	}
	settings, err := typeScriptSettings(config, physical, alias, filesOverride, filesSet, sourceLinksOverride, sourceLinksSet, invocationExcludes, invocationSources)
	if err != nil {
		return nil, workspace.WorkspaceConfig{}, err
	}
	return settings, config, nil
}

// typeScriptSettings binds a loaded configuration to the producer settings of
// the analysis root physical. Absolute paths under alias are rebased onto it.
func typeScriptSettings(config workspace.WorkspaceConfig, physical, alias, filesOverride string, filesSet bool, sourceLinksOverride string, sourceLinksSet bool, invocationExcludes, invocationSources []string) ([]typescript.Options, error) {
	producers := config.Producers
	if len(producers) == 0 {
		producers = map[string]workspace.ProducerConfig{"ts": {}}
	}
	namespaces := make([]string, 0, len(producers))
	for namespace := range producers {
		namespaces = append(namespaces, namespace)
	}
	sort.Strings(namespaces)
	if len(namespaces) > 1 && (filesSet || sourceLinksSet) {
		return nil, fmt.Errorf("TypeScript command-line scope flags are ambiguous with multiple TypeScript producers; configure them in lintai.toml")
	}
	settings := make([]typescript.Options, 0, len(namespaces))
	for _, namespace := range namespaces {
		producerConfig := producers[namespace]
		implementation := producerConfig.Implementation
		if implementation == "" && namespace == "ts" {
			implementation = "lintai.typescript"
		}
		if implementation != "lintai.typescript" {
			return nil, fmt.Errorf("unknown implementation %q for producer %q", implementation, namespace)
		}
		fileMode := producerConfig.Files
		if fileMode == "" {
			fileMode = string(typescript.FileScopeTsconfig)
		}
		if filesSet {
			fileMode = filesOverride
		}
		scope, err := typescript.ParseFileScope(fileMode)
		if err != nil {
			return nil, err
		}
		sourceLinks := producerConfig.SourceLinks
		if sourceLinksSet {
			sourceLinks = sourceLinksOverride
		}
		sources := append(slices.Clone(config.Sources), invocationSources...)
		for i, source := range sources {
			sources[i] = engine.RebasePath(alias, physical, source)
		}
		settings = append(settings, typescript.Options{
			Namespace: namespace, WorkspaceExcludes: config.Exclude,
			Includes: config.Include, Sources: sources,
			Excludes: invocationExcludes, Files: scope, SourceLinks: engine.RebasePath(alias, physical, sourceLinks),
		})
	}
	return settings, nil
}

type producerScope struct {
	Producer string                      `json:"producer"`
	Files    string                      `json:"files"`
	Scope    typescript.ScopeExplanation `json:"scope"`
}

func explainScopes(ctx context.Context, physical string, settings []typescript.Options) ([]producerScope, error) {
	reports := make([]producerScope, 0, len(settings))
	for _, item := range settings {
		report, err := typescript.ExplainScope(ctx, physical, item)
		if err != nil {
			return nil, err
		}
		reports = append(reports, producerScope{Producer: item.Namespace, Files: string(item.Files), Scope: report})
	}
	return reports, nil
}

func runScope(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("lintai scope", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	workspaceRoot := flags.String("workspace-root", ".", "workspace root to inspect")
	configPath := flags.String("config", "", "lintai.toml file (relative to the invocation directory)")
	explain := flags.Bool("explain", false, "explain the production source and compiler scope")
	jsonOutput := flags.Bool("json", false, "print the scope explanation as JSON")
	var excludes stringList
	flags.Var(&excludes, "exclude", "exclude a workspace pattern at invocation priority (repeatable)")
	var sources stringList
	flags.Var(&sources, "source", "select an exact workspace source file (repeatable)")
	files := flags.String("files", "", "files in scope: tsconfig or walk")
	sourceLinks := flags.String("source-links", "", "JSON source-entry associations, relative to --workspace-root")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if !*explain {
		return fmt.Errorf("lintai scope requires --explain")
	}
	settings, _, physical, err := captureTypeScriptSettings(*workspaceRoot, *configPath, *files, flagProvided(flags, "files"), *sourceLinks, flagProvided(flags, "source-links"), excludes, sources)
	if err != nil {
		return err
	}
	reports, err := explainScopes(ctx, physical, settings)
	if err != nil {
		return err
	}
	if *jsonOutput {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(reports)
	}
	for index, report := range reports {
		if index > 0 {
			fmt.Fprintln(stdout)
		}
		fmt.Fprintf(stdout, "producer: %s\nfiles: %s\n", report.Producer, report.Files)
		fmt.Fprintf(stdout, "exclude: %v\ninclude: %v\n", report.Scope.WorkspaceExclude, report.Scope.WorkspaceInclude)
		fmt.Fprintf(stdout, "exact sources: %v\n", report.Scope.ExactSources)
		fmt.Fprintf(stdout, "selected files: %d\n", len(report.Scope.Selected))
		for _, item := range report.Scope.Selected {
			fmt.Fprintf(stdout, "  %s", item.Path)
			if item.Exact {
				fmt.Fprint(stdout, " [exact]")
			}
			if len(item.IncludePatterns) > 0 {
				fmt.Fprintf(stdout, " [include: %s]", strings.Join(item.IncludePatterns, ", "))
			}
			if len(item.ExcludePatterns) > 0 {
				fmt.Fprintf(stdout, " [excluded then included: %s]", strings.Join(item.ExcludePatterns, ", "))
			}
			fmt.Fprintln(stdout)
		}
		fmt.Fprintf(stdout, "compiler eligible: %v\ncompiler excluded: %v\nconfigurations: %v\npruned boundaries: %v\n",
			report.Scope.CompilerEligible, report.Scope.CompilerExcluded, report.Scope.Configurations, report.Scope.PrunedBoundaries)
		for _, file := range report.Scope.CompilerFiles {
			selected, owner, kind := "none", "none", "none"
			if file.SelectedConfig != nil {
				selected = *file.SelectedConfig
			}
			if file.OwnerConfig != nil {
				owner = *file.OwnerConfig
			}
			if file.OwnerKind != nil {
				kind = *file.OwnerKind
			}
			fmt.Fprintf(stdout, "  %s: eligible=%t selected=%s owner=%s (%s) roots=%v\n", file.Path, file.Eligible, selected, owner, kind, file.RootConfigs)
		}
	}
	return nil
}

type projectFlags struct {
	flags                                          *flag.FlagSet
	root, config, files, sourceLinks, suppressions *string
	factLimit                                      *int
	excludes, sources                              stringList
	// beforeOpen runs after the configuration is read and before the session
	// opens. A command uses it for work that needs the configuration, such as
	// keeping the rule pack current. It returns the pack identity for the
	// operation that consumes it.
	beforeOpen func(physical string, config workspace.WorkspaceConfig) (string, error)
	packDigest string
	stderr     io.Writer
}

func newProjectFlags(flags *flag.FlagSet) *projectFlags {
	p := &projectFlags{flags: flags}
	p.root = flags.String("workspace-root", ".", "workspace to analyze")
	p.config = flags.String("config", "", "lintai.toml file relative to invocation directory")
	p.files = flags.String("files", "", "source selection mode: tsconfig or walk")
	p.sourceLinks = flags.String("source-links", "", "source-entry associations relative to workspace")
	p.suppressions = flags.String("suppressions-location", "", "suppressions file relative to workspace")
	p.factLimit = flags.Int("fact-limit", engine.DefaultFactLimit, "maximum derived facts per rule")
	flags.Var(&p.excludes, "exclude", "exclude a workspace pattern (repeatable)")
	flags.Var(&p.sources, "source", "select an exact workspace source file (repeatable)")
	return p
}

// open binds every parsed setting into the session configuration. The caller
// supplies execution settings such as workers, explanations and lock selection.
func (p *projectFlags) open(options engine.Config) (*engine.Session, engine.Config, error) {
	if *p.factLimit <= 0 {
		return nil, engine.Config{}, fmt.Errorf("--fact-limit must be positive")
	}
	settings, config, physical, err := captureTypeScriptSettings(*p.root, *p.config, *p.files, flagProvided(p.flags, "files"), *p.sourceLinks, flagProvided(p.flags, "source-links"), p.excludes, p.sources)
	if err != nil {
		return nil, engine.Config{}, err
	}
	p.packDigest = ""
	if p.beforeOpen != nil {
		p.packDigest, err = p.beforeOpen(physical, config)
		if err != nil {
			return nil, engine.Config{}, err
		}
	}
	options.WorkspaceRoot, options.Rule, options.FactLimit = physical, config.Rule, *p.factLimit
	options.ConfigLocations = config.Locations
	options.SuppressionsLocation = engine.RebasePath(*p.root, physical, *p.suppressions)
	options.RulesLock = engine.RebasePath(*p.root, physical, options.RulesLock)
	producers := make([]backend.Producer, 0, len(settings))
	for _, setting := range settings {
		producer := newBackend(setting)
		if p.stderr != nil {
			producer.Log = p.stderr
		}
		producers = append(producers, producer)
	}
	session, err := openSession(options, producers...)
	return session, options, err
}

// afterPackPreparationKey is a test synchronization point between preparation
// and consumption through the command's normal check path.
type afterPackPreparationKey struct{}

func runOnce(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if stderr == nil {
		stderr = os.Stderr
	}
	flags := flag.NewFlagSet("lintai", flag.ContinueOnError)
	flags.SetOutput(stderr)
	project := newProjectFlags(flags)
	project.stderr = stderr
	jsonOutput := flags.Bool("json", false, "emit diagnostics as JSON")
	explain := flags.Bool("explain", false, "attach the proof of each violation to JSON diagnostics (requires --json)")
	timings := flags.Bool("timings", false, "emit a timing report JSON line on stderr")
	ruleWorkers := flags.Int("rule-workers", 0, "maximum concurrent rule jobs (0 uses GOMAXPROCS)")
	rulesLock := flags.String("rules-lock", "", "rules lock file to enforce (see lintai lock); a changed, new or removed rule is a rule error with phase integrity")
	suppressAll := flags.Bool("suppress-all", false, "record every error-severity violation in the suppressions file")
	var suppressRules stringList
	flags.Var(&suppressRules, "suppress-rule", "record the error-severity violations of this rule in the suppressions file (repeatable)")
	pruneSuppressions := flags.Bool("prune-suppressions", false, "lower or remove the suppressions that allow more violations than the run found")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %v", flags.Args())
	}
	if *explain && !*jsonOutput {
		return fmt.Errorf("--explain requires --json")
	}
	var operationPack []byte
	project.beforeOpen = func(physical string, config workspace.WorkspaceConfig) (string, error) {
		if *rulesLock != "" {
			return "", nil
		}
		if *project.config != "" && config.Entries != nil {
			var err error
			operationPack, err = rulepack.Compile(ctx, physical, config.Entries)
			if failedRebuild(ctx, err) {
				return "", &exitError{code: exitRuleError, message: "lintai: cannot rebuild the rule pack: " + err.Error()}
			}
			return "", err
		}
		return ensureRulePack(ctx, physical, config.Entries, observe.Full)
	}
	runner, _, err := project.open(engine.Config{RuleWorkers: *ruleWorkers, Explain: *explain, RulesLock: *rulesLock})
	if err != nil {
		return err
	}
	defer runner.Close()
	ctx = rulepack.WithExpectedDigest(ctx, project.packDigest)
	if operationPack != nil {
		ctx = rulepack.WithOperationPack(ctx, operationPack)
	}
	if hook, ok := ctx.Value(afterPackPreparationKey{}).(func()); ok {
		hook()
	}
	var timingReport *engine.TimingReport
	if *timings {
		ctx = engine.WithTimingSink(ctx, func(report engine.TimingReport) {
			timingReport = &report
		})
	}
	update := engine.SuppressionUpdate{All: *suppressAll, Rules: suppressRules, Prune: *pruneSuppressions}
	var result engine.Result
	if update.All || len(update.Rules) > 0 || update.Prune {
		result, err = runner.UpdateSuppressions(ctx, update)
	} else {
		result, err = runner.Check(ctx)
	}
	if timingReport != nil {
		if encoded, marshalErr := json.Marshal(timingReport); marshalErr == nil {
			fmt.Fprintf(stderr, "lintai: timings %s\n", encoded)
		}
	}
	if err != nil {
		return packConsumptionError(err)
	}
	for _, warning := range result.Warnings {
		fmt.Fprintln(stderr, warning)
	}
	if result.SuppressionsWritten {
		fmt.Fprintf(stderr, "lintai: wrote %s\n", result.SuppressionsPath)
	}
	if *jsonOutput {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(result.Diagnostics); err != nil {
			return err
		}
	} else {
		for _, item := range result.Diagnostics {
			location := ""
			if item.SourceLocation != nil {
				location = fmt.Sprintf("%s:%d:%d: ", item.SourceLocation.File, item.SourceLocation.StartLine, item.SourceLocation.StartColumn)
			}
			fmt.Fprintf(stdout, "%s%s [%s/%s] %s%s\n", location, item.Severity, item.RuleID, item.AssertionID, item.Message, server.ConfigEntrySuffix(item))
		}
	}
	if err := diagnosticsOutcome(result.Diagnostics); err != nil {
		return err
	}
	return suppressionsOutcome(result)
}

// diagnosticsOutcome returns a rule error when a rule could not run, a usage
// error when a rule reported a problem in its configuration, and a violation
// error when a rule reported an error-severity violation, in that order of
// priority. Warnings do not change the exit code.
func diagnosticsOutcome(items []diagnostics.Diagnostic) error {
	ruleErrors, configErrors, violations := 0, 0, 0
	for _, item := range items {
		switch {
		case item.DiagnosticKind == diagnostics.KindRuleExecutionError:
			ruleErrors++
		case item.DiagnosticKind == diagnostics.KindRuleConfigurationError:
			configErrors++
		case item.DiagnosticKind == diagnostics.KindUnusedSuppression:
		case item.Severity == diagnostics.SeverityError:
			violations++
		}
	}
	switch {
	case ruleErrors > 0 && configErrors > 0:
		return &exitError{code: exitRuleError, message: fmt.Sprintf("lintai: %d rule errors, %d configuration errors and %d violations", ruleErrors, configErrors, violations)}
	case ruleErrors > 0:
		return &exitError{code: exitRuleError, message: fmt.Sprintf("lintai: %d rule errors and %d violations", ruleErrors, violations)}
	case configErrors > 0:
		return &exitError{code: exitUsage, message: fmt.Sprintf("lintai: %d configuration errors and %d violations", configErrors, violations)}
	case violations > 0:
		return &exitError{code: exitViolations, message: fmt.Sprintf("lintai: %d violations", violations)}
	}
	return nil
}

// suppressionsOutcome returns a policy failure (exit 1) when the
// suppressions file allows more violations than the run found.
// diagnosticsOutcome runs first so execution failures take priority.
func suppressionsOutcome(result engine.Result) error {
	if len(result.UnusedSuppressions) == 0 {
		return nil
	}
	lines := make([]string, 0, len(result.UnusedSuppressions)+1)
	lines = append(lines, fmt.Sprintf("lintai: %d unused suppressions in %s. The run found fewer violations than these entries allow:", len(result.UnusedSuppressions), result.SuppressionsPath))
	for _, unused := range result.UnusedSuppressions {
		lines = append(lines, fmt.Sprintf("  %s %s/%s (%s): allows %d, found %d", unused.File, unused.RuleID, unused.Assertion.Name, unused.Description, unused.Allowed, unused.Found))
	}
	lines = append(lines, "Run lintai --prune-suppressions to remove them.")
	return &exitError{code: exitViolations, message: strings.Join(lines, "\n")}
}

func runLock(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("lintai lock", flag.ContinueOnError)
	project := newProjectFlags(flags)
	path := flags.String("lock-file", engine.DefaultRulesLockFile, "approval file relative to the workspace root")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %v", flags.Args())
	}
	project.beforeOpen = func(physical string, config workspace.WorkspaceConfig) (string, error) {
		reason, digest, err := rulepack.StaleDigest(ctx, physical, config.Entries)
		if err != nil {
			return "", err
		}
		if reason != "" {
			return "", fmt.Errorf("the rule pack is stale: %s; run lintai build-rules first, so that the lock approves the current rules", reason)
		}
		if digest == "" {
			return "", fmt.Errorf("rule pack %s is missing; run lintai build-rules", rulepack.Path)
		}
		return digest, nil
	}
	session, options, err := project.open(engine.Config{})
	if err != nil {
		return err
	}
	defer session.Close()
	lock, err := session.ApproveRules(rulepack.WithExpectedDigest(ctx, project.packDigest), engine.RebasePath(*project.root, options.WorkspaceRoot, *path))
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "pack %s\npolicy %s\n", lock.PackDigest, lock.PolicyDigest)
	return err
}

// newBackend returns the TypeScript backend that reports adjusted tsconfigs
// on stderr.
func newBackend(settings ...typescript.Options) *typescript.Backend {
	producer := typescript.New(settings...)
	producer.Log = os.Stderr
	return producer
}

// failedRebuild reports whether err means that the rule pack could not be made
// current. A workspace without [rules].entries gets its own complete error, and
// a canceled command has nothing to explain.
func failedRebuild(ctx context.Context, err error) bool {
	return err != nil && ctx.Err() == nil && !errors.Is(err, rulepack.ErrNoEntries)
}

// ensureRulePack makes the rule pack current before an unlocked command reads
// it. A pack that cannot be rebuilt stops the command: lintai does not check
// with rules it knows are out of date. That is a rule error.
func ensureRulePack(ctx context.Context, root string, entries []string, mode observe.Mode) (string, error) {
	digest, err := rulepack.EnsureDigest(ctx, root, entries, mode)
	if failedRebuild(ctx, err) {
		return "", &exitError{code: exitRuleError, message: "lintai: cannot rebuild the rule pack: " + err.Error()}
	}
	return digest, err
}

func packConsumptionError(err error) error {
	if errors.Is(err, rulepack.ErrPackChanged) {
		return &exitError{code: exitRuleError, message: "lintai: " + err.Error()}
	}
	return err
}

// listedRule is a rule of the pack with the severity that lintai.toml gives it.
type listedRule struct {
	engine.ListedRule
	Severity string `json:"severity"`
}

type ruleListing struct {
	Rules  []listedRule           `json:"rules"`
	Errors []engine.RuleLoadError `json:"errors"`
}

// runRules prints the metadata of the published pack. Unlocked, it first makes
// the pack current, as check does. With --rules-lock it verifies the pack
// digest before inspecting the pack on disk and never rebuilds it.
func runRules(ctx context.Context, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("lintai rules", flag.ContinueOnError)
	root := flags.String("workspace-root", ".", "workspace containing lintai.toml and the rule pack")
	jsonOutput := flags.Bool("json", false, "print rules and errors as JSON")
	rulesLock := flags.String("rules-lock", "", "rules lock file in use: verify the pack digest before listing, never rebuild")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %v", flags.Args())
	}
	physical, err := bindWorkspace(*root)
	if err != nil {
		return err
	}
	invocationDir, err := os.Getwd()
	if err != nil {
		return err
	}
	configPath, optional, err := workspace.ResolveConfigPath(physical, invocationDir, "")
	if err != nil {
		return err
	}
	config, err := workspace.LoadWorkspaceConfig(configPath, optional)
	if err != nil {
		return err
	}
	var digest, lockPath string
	if *rulesLock == "" {
		digest, err = ensureRulePack(ctx, physical, config.Entries, observe.Full)
		if err != nil {
			return err
		}
	} else {
		lockPath = engine.ResolveRulesLockPath(physical, engine.RebasePath(*root, physical, *rulesLock))
		lock, lockErr := engine.ReadRulesLock(lockPath)
		if lockErr != nil {
			return &exitError{code: exitRuleError, message: "lintai: " + lockErr.Error()}
		}
		digest = lock.PackDigest
	}
	list, err := engine.ListRules(rulepack.WithExpectedDigest(ctx, digest), physical)
	if *rulesLock != "" {
		if errors.Is(err, rulepack.ErrPackChanged) {
			return &exitError{code: exitRuleError, message: fmt.Sprintf("lintai: rule pack digest changed (approved %s in rules lock %s); review and run lintai lock", digest, lockPath)}
		}
		if err != nil && ctx.Err() == nil {
			return &exitError{code: exitRuleError, message: "lintai: " + err.Error()}
		}
	}
	if err != nil {
		return packConsumptionError(err)
	}
	if *jsonOutput {
		rules := make([]listedRule, 0, len(list.Rules))
		for _, item := range list.Rules {
			severity := config.Rule[item.ID].Severity
			if severity == "" {
				severity = string(diagnostics.SeverityError)
			}
			rules = append(rules, listedRule{ListedRule: item, Severity: severity})
		}
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(ruleListing{rules, list.Errors})
	}
	for _, item := range list.Rules {
		fmt.Fprintf(stdout, "%s %s\n", item.ID, item.Path)
	}
	for _, item := range list.Errors {
		fmt.Fprintf(os.Stderr, "%s: %s\n", item.Path, item.Message)
	}
	return nil
}

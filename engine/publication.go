package engine

import (
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"

	"github.com/bigbizze/lintai/diagnostics"
	"github.com/bigbizze/lintai/internal/canonical"
	"github.com/bigbizze/lintai/internal/workspace"
	"github.com/bigbizze/lintai/observe"
)

// FileGroup is one document: its name relative to the physical workspace root
// inside it or its clean absolute name outside it, the SHA-256 of the analyzed
// logical text in lowercase hexadecimal (empty when no source identity was
// verified), and its findings.
type FileGroup struct {
	File         string
	SourceDigest string
	Diagnostics  []diagnostics.Diagnostic
}

// RuleStatus is one rule of an analyzed pack and the severity the session's
// policy gives it. Severity is error, warning or off.
type RuleStatus struct {
	ID       string
	Severity diagnostics.Severity
}

// FilesResult contains document groups and workspace problems from one
// completed publication. Workspace problems are the diagnostics without a
// location, rule errors and configuration findings; no document group holds
// them. PhysicalRoot is the session's workspace directory.
// Rules lists, sorted by ID, every pack entry that has a valid ID that no other
// entry uses, whatever its severity and whether or not its evaluation
// succeeded. It is empty when the pack was not analyzed, for example when a
// rules lock rejects it.
type FilesResult struct {
	Files             []FileGroup
	PhysicalRoot      string
	WorkspaceProblems []diagnostics.Diagnostic
	FactRevision      string
	RulesLoaded       int
	Rules             []RuleStatus
	Warnings          []string
}

type publishedResult struct {
	result        Result
	sourceDigests map[string]string
	observations  observe.Set
	packDigest    string
	reusable      bool
}

// fileIndex groups the diagnostics of one completed result by document. It
// is built once and read by every lookup of that result.
type fileIndex struct {
	root   string
	byFile map[string][]int
	// workspace holds the diagnostics without a location, the rule errors
	// and the configuration findings.
	workspace []int
}

const maxFactLimit = math.MaxInt / 2

// normalizeConfig detaches the session policy and resolves its paths once.
func normalizeConfig(config Config) (Config, error) {
	if config.RuleWorkers < 0 {
		return Config{}, fmt.Errorf("rule workers must be zero or a positive integer")
	}
	given, err := filepath.Abs(config.WorkspaceRoot)
	if err != nil {
		return Config{}, err
	}
	physical, err := workspace.PhysicalPath(given)
	if err != nil {
		return Config{}, fmt.Errorf("workspace root: %w", err)
	}
	if info, err := os.Stat(physical); err != nil {
		return Config{}, fmt.Errorf("workspace root: %w", err)
	} else if !info.IsDir() {
		return Config{}, fmt.Errorf("workspace root %s is not a directory", given)
	}
	config.WorkspaceRoot = physical
	if config.RulesLock != "" {
		config.RulesLock = filepath.Clean(RebasePath(given, config.WorkspaceRoot, ResolveRulesLockPath(config.WorkspaceRoot, config.RulesLock)))
	}
	if config.SuppressionsLocation != "" {
		config.SuppressionsLocation = filepath.Clean(RebasePath(given, config.WorkspaceRoot, ResolveRulesLockPath(config.WorkspaceRoot, config.SuppressionsLocation)))
	}
	if config.FactLimit <= 0 {
		config.FactLimit = DefaultFactLimit
	} else if config.FactLimit > maxFactLimit {
		config.FactLimit = maxFactLimit
	}
	policies := make(map[string]RulePolicy, len(config.Rule))
	for id, policy := range config.Rule {
		if policy.Severity == "" {
			policy.Severity = "error"
		}
		if _, err := diagnostics.ParseSeverity(policy.Severity); err != nil {
			return Config{}, fmt.Errorf("rule %s: %w", id, err)
		}
		if policy.Options == nil {
			policy.Options = map[string]any{}
		}
		raw, err := canonical.NormalizeStructured(policy.Options)
		if err != nil {
			return Config{}, fmt.Errorf("rule %s options: %w", id, err)
		}
		policy.Options = raw.(map[string]any)
		policies[id] = policy
	}
	config.Rule = policies
	return config, nil
}

func newPublishedResult(result Result, root string, sourceDigests map[string]string, observations observe.Set, reusable bool) *publishedResult {
	index := &fileIndex{root: root, byFile: make(map[string][]int)}
	for _, file := range result.AnalyzedFiles {
		index.byFile[documentName(root, file)] = nil
	}
	for i, item := range result.Diagnostics {
		if item.DiagnosticKind == diagnostics.KindRuleExecutionError {
			reusable = false
		}
		if item.SourceLocation == nil || item.DiagnosticKind == diagnostics.KindRuleExecutionError || item.DiagnosticKind == diagnostics.KindRuleConfigurationError {
			index.workspace = append(index.workspace, i)
		} else {
			file := documentName(root, item.SourceLocation.File)
			index.byFile[file] = append(index.byFile[file], i)
		}
	}
	result.index = index
	return &publishedResult{result: result, sourceDigests: sourceDigests, observations: observations, reusable: reusable}
}

// verifiedSourceDigests keeps a document's digest only when every producer
// that owns a reported range in it captured the same text. Otherwise the host
// receives no digest and treats the group as unverified.
func verifiedSourceDigests(result Result, root string, evidence *executionEvidence) map[string]string {
	verified := maps.Clone(evidence.sourceDigests)
	for _, item := range result.Diagnostics {
		if item.SourceLocation == nil || item.EntityIdentity == nil {
			continue
		}
		owner, anchored := evidence.anchorOwners[item.EntityIdentity.SemanticKey]
		if !anchored {
			continue
		}
		file := documentName(root, item.SourceLocation.File)
		if _, captured := evidence.digestOwners[file][owner]; !captured {
			delete(verified, file)
		}
	}
	return verified
}

// documentName names a file under the physical workspace root: relative to
// the root inside it, otherwise its clean absolute path, with forward slashes.
// A relative name is based at the root.
func documentName(root, file string) string {
	name := filepath.Clean(filepath.FromSlash(file))
	if !filepath.IsAbs(name) {
		name = filepath.Join(root, name)
	}
	if relative, err := filepath.Rel(root, name); err == nil && filepath.IsLocal(relative) {
		name = relative
	}
	return filepath.ToSlash(name)
}

// reportingName names a document in native output and saved allowances:
// relative to the root, with ".." elements for a file outside it, or the
// clean absolute path when no relative path exists, as for a file on another
// volume. A relative name is based at the root.
func reportingName(root, file string) string {
	name := documentName(root, file)
	if filepath.IsAbs(filepath.FromSlash(name)) {
		if relative, err := filepath.Rel(root, filepath.FromSlash(name)); err == nil {
			return filepath.ToSlash(relative)
		}
	}
	return name
}

func (p *publishedResult) group(file string) FileGroup {
	index := p.result.index
	group := FileGroup{File: file, Diagnostics: []diagnostics.Diagnostic{}}
	indexes, captured := index.byFile[file]
	if captured {
		group.SourceDigest = p.sourceDigests[file]
	}
	for _, i := range indexes {
		group.Diagnostics = append(group.Diagnostics, p.result.Diagnostics[i])
	}
	group.Diagnostics = cloneDiagnostics(group.Diagnostics)
	return group
}

// project returns the named documents, or every document when all is set,
// with the workspace problems of the publication.
func (p *publishedResult) project(files []string, all bool) FilesResult {
	index := p.result.index
	if all {
		files = slices.Sorted(maps.Keys(index.byFile))
	}
	result := FilesResult{
		Files: make([]FileGroup, 0, len(files)), PhysicalRoot: index.root,
		FactRevision: p.result.FactRevision, RulesLoaded: p.result.RulesLoaded,
		Rules:    slices.Clone(p.result.rules),
		Warnings: slices.Clone(p.result.Warnings),
	}
	for _, file := range files {
		result.Files = append(result.Files, p.group(file))
	}
	for _, i := range index.workspace {
		result.WorkspaceProblems = append(result.WorkspaceProblems, p.result.Diagnostics[i])
	}
	result.WorkspaceProblems = cloneDiagnostics(result.WorkspaceProblems)
	return result
}

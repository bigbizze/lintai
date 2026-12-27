package lintaiapi

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bigbizze/lintai/internal/tsgo/internal/ast"
	"github.com/bigbizze/lintai/internal/tsgo/internal/compiler"
	"github.com/bigbizze/lintai/internal/tsgo/internal/core"
	"github.com/bigbizze/lintai/internal/tsgo/internal/module"
	"github.com/bigbizze/lintai/internal/tsgo/internal/tsoptions"
	"github.com/bigbizze/lintai/internal/tsgo/internal/tspath"
)

// ordinaryPlan fixes the prepared program responsible for each selected file
// before any semantic collector runs. A planned program is a distinct context
// even if another program has the same config path.
type ordinaryPlan struct {
	files               []ordinaryFile
	programs            []*ordinaryProgram
	owners              map[string]*ordinaryProgram
	ownedByKey          map[tspath.PathKey]string
	membershipCollected bool
}

func (p *ordinaryPlan) ownedPath(file *ast.SourceFile) (string, bool) {
	if p == nil || file == nil {
		return "", false
	}
	path, ok := p.ownedByKey[file.PathKey()]
	return path, ok
}

type ordinaryFile struct {
	path           string
	selectedConfig string
	owner          *ordinaryProgram
	rootConfigs    []string
}

type ordinaryProgram struct {
	group    configGroup
	prepared groupProgram
}

type incompleteCompilerMembership struct{ file string }

func (err *incompleteCompilerMembership) Error() string {
	return fmt.Sprintf("compiler membership is incomplete for %s", err.file)
}

func planOrdinary(ctx context.Context, host compiler.CompilerHost, root string, files, exactFiles []string, tsconfigFiles, membership bool, configs *configCache, timing *extractTiming) (*ordinaryPlan, error) {
	groups, err := discoverConfigGroups(root, files, exactFiles, configs)
	if err != nil {
		return nil, err
	}
	plan := &ordinaryPlan{membershipCollected: membership, owners: make(map[string]*ordinaryProgram, len(files))}
	byPath := make(map[string]*ordinaryFile, len(files))
	for _, file := range files {
		plan.files = append(plan.files, ordinaryFile{path: file})
	}
	for i := range plan.files {
		byPath[plan.files[i].path] = &plan.files[i]
	}
	var fallbackFiles []string
	for _, group := range groups {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		prepared, err := prepareGroupProgram(host, root, group, timing)
		if err != nil {
			return nil, err
		}
		owner := &ordinaryProgram{group: group, prepared: prepared}
		owner.group.PrimaryFiles = nil
		for _, file := range group.PrimaryFiles {
			item := byPath[file]
			item.selectedConfig = group.ConfigPath
			if prepared.program.GetSourceFile(tspath.RootedFilePathFromAbsolute(file)) != nil {
				item.owner = owner
				owner.group.PrimaryFiles = append(owner.group.PrimaryFiles, file)
			} else if group.ConfigPath == "" {
				return nil, &incompleteCompilerMembership{file: file}
			} else if !tsconfigFiles {
				fallbackFiles = append(fallbackFiles, file)
			}
		}
		if len(owner.group.PrimaryFiles) > 0 {
			plan.programs = append(plan.programs, owner)
		}
	}
	if len(fallbackFiles) > 0 {
		slices.Sort(fallbackFiles)
		group := configGroup{PrimaryFiles: fallbackFiles}
		prepared, err := prepareGroupProgram(host, root, group, timing)
		if err != nil {
			return nil, err
		}
		owner := &ordinaryProgram{group: group, prepared: prepared}
		for _, file := range fallbackFiles {
			if prepared.program.GetSourceFile(tspath.RootedFilePathFromAbsolute(file)) == nil {
				return nil, &incompleteCompilerMembership{file: file}
			}
			byPath[file].owner = owner
		}
		plan.programs = append(plan.programs, owner)
	}
	if membership {
		inventory := make(map[string]bool)
		var visit func(string) error
		visit = func(path string) error {
			if path == "" || inventory[path] {
				return nil
			}
			inventory[path] = true
			parsed, err := configs.load(path)
			if err != nil {
				return err
			}
			for _, reference := range parsed.references {
				if err := visit(reference); err != nil {
					return err
				}
			}
			return nil
		}
		for _, file := range files {
			nearest, err := configs.findNearestConfigPath(root, file)
			if err != nil {
				return nil, err
			}
			if err := visit(nearest); err != nil {
				return nil, err
			}
		}
		for path := range inventory {
			parsed := configs.configs[path]
			for i := range plan.files {
				if _, ok := parsed.rootFiles[configs.pathKey(plan.files[i].path)]; ok {
					plan.files[i].rootConfigs = append(plan.files[i].rootConfigs, path)
				}
			}
		}
		for i := range plan.files {
			slices.Sort(plan.files[i].rootConfigs)
		}
	}
	sensitivity := host.FS().CaseSensitivity()
	plan.ownedByKey = make(map[tspath.PathKey]string, len(plan.files))
	for _, file := range plan.files {
		if file.owner != nil {
			plan.owners[file.path] = file.owner
			plan.ownedByKey[sensitivity.PathKey(tspath.RootedPathFromAbsolute(file.path))] = file.path
		}
	}
	return plan, nil
}

type configGroup struct {
	ConfigPath   string
	Config       *tsoptions.ParsedCommandLine
	PrimaryFiles []string
}

type groupProgram struct {
	program  *compiler.Program
	resolver module.Resolver
}

func prepareGroupProgram(host compiler.CompilerHost, workspaceRoot string, group configGroup, timing *extractTiming) (groupProgram, error) {
	programStarted := time.Now()
	timing.programs++
	config := group.Config
	if config == nil {
		synthetic, err := syntheticConfig(host, workspaceRoot, group.PrimaryFiles)
		if err != nil {
			return groupProgram{}, err
		}
		config = synthetic
	}
	var resolver module.Resolver
	program := compiler.NewProgram(compiler.ProgramOptions{
		ProgramConfig: compiler.ProgramConfig{Config: config, UseSourceOfProjectReference: true},
		ProgramHosts:  compiler.ProgramHosts{Host: host},
		ProgramFactories: compiler.ProgramFactories{
			CreateModuleResolver: func(options module.ResolverOptions) module.Resolver {
				resolver = module.NewResolver(options)
				return resolver
			},
		},
	})
	if diags := program.GetConfigFileParsingDiagnostics(); len(diags) > 0 {
		return groupProgram{}, fmt.Errorf("tsgo config diagnostics: %s", joinDiagnostics(diags))
	}
	program.BindSourceFiles()
	timing.program += time.Since(programStarted)
	return groupProgram{program: program, resolver: resolver}, nil
}

// parsedConfig is a parsed tsconfig file, the set of its root files and the
// paths of its project references that exist.
type parsedConfig struct {
	// original is the tsconfig as the project wrote it. command is the
	// command line to build the program with: the original, or an adjusted
	// copy when TypeScript 7 rejects options of the original. command is nil
	// until program is called for the config.
	original    *tsoptions.ParsedCommandLine
	command     *tsoptions.ParsedCommandLine
	adjustments []ConfigAdjustment
	rootFiles   map[string]struct{}
	references  []string
}

type configCache struct {
	host    compiler.CompilerHost
	configs map[string]*parsedConfig
	errors  map[string]error
}

func newConfigCache(host compiler.CompilerHost) *configCache {
	return &configCache{host: host, configs: make(map[string]*parsedConfig), errors: make(map[string]error)}
}

func (c *configCache) pathKey(path string) string {
	return c.host.FS().CaseSensitivity().PathKey(tspath.RootedPath(path)).AsString()
}

func (c *configCache) load(configPath string) (*parsedConfig, error) {
	if parsed, ok := c.configs[configPath]; ok {
		return parsed, nil
	}
	if err, ok := c.errors[configPath]; ok {
		return nil, err
	}
	command, diags := tsoptions.GetParsedCommandLineOfConfigFile(tspath.RootedFilePathFromAbsolute(configPath), &core.CompilerOptions{}, nil, c.host.FS(), nil)
	if command != nil {
		diags = append(diags, command.GetConfigFileParsingDiagnostics()...)
		// References can affect later owner selection even if this config has
		// diagnostics, so probe them before rejecting the parse.
		for _, reference := range command.ResolvedProjectReferencePaths() {
			c.host.FS().FileExists(reference)
		}
	}
	if len(diags) > 0 {
		err := fmt.Errorf("tsconfig diagnostics: %s", joinDiagnostics(diags))
		c.errors[configPath] = err
		return nil, err
	}
	rootFiles := make(map[string]struct{}, len(command.FileNames()))
	for _, fileName := range command.FileNames() {
		rootFiles[c.pathKey(normalizeSlash(fileName.AsString()))] = struct{}{}
	}
	references := make([]string, 0, len(command.ProjectReferences()))
	for _, reference := range command.ResolvedProjectReferencePaths() {
		referencePath := normalizeSlash(reference.AsString())
		if c.host.FS().FileExists(reference) {
			references = append(references, referencePath)
		}
	}
	parsed := &parsedConfig{original: command, rootFiles: rootFiles, references: references}
	c.configs[configPath] = parsed
	return parsed, nil
}

// program returns the config that the program of a group uses: the loaded
// config, adjusted when TypeScript 7 rejects some of its options. Only
// program configs are adjusted, so a referenced config that cannot be
// adjusted does not stop the groups of other configs.
func (c *configCache) program(configPath string) (*tsoptions.ParsedCommandLine, error) {
	parsed, err := c.load(configPath)
	if err != nil {
		return nil, err
	}
	if parsed.command != nil {
		return parsed.command, nil
	}
	adjusted, adjustments, err := adjustForTypeScript7(c.host, configPath, parsed.original)
	if err != nil {
		return nil, err
	}
	parsed.command = adjusted
	parsed.adjustments = adjustments
	return adjusted, nil
}

// adjustmentsFor returns option changes only for programs used in the domain.
func (c *configCache) adjustmentsFor(selected map[string]bool) []ConfigAdjustment {
	paths := slices.Sorted(maps.Keys(selected))
	var result []ConfigAdjustment
	for _, configPath := range paths {
		if parsed := c.configs[configPath]; parsed != nil {
			result = append(result, parsed.adjustments...)
		}
	}
	return result
}

// owningConfig returns the config that lists file as a root file: the
// nearest config, or else the first config in its project references, in
// depth-first order. A solution-style tsconfig.json, with "files": [] and
// references, lists no files itself. When no config lists the file, it
// returns the nearest config. A reference to a config that does not exist
// is skipped.
func (c *configCache) owningConfig(nearestPath string, file string) (string, error) {
	visited := make(map[string]struct{})
	var search func(configPath string) (string, error)
	search = func(configPath string) (string, error) {
		if _, seen := visited[configPath]; seen {
			return "", nil
		}
		visited[configPath] = struct{}{}
		parsed, err := c.load(configPath)
		if err != nil {
			return "", err
		}
		if _, ok := parsed.rootFiles[c.pathKey(file)]; ok {
			return configPath, nil
		}
		for _, reference := range parsed.references {
			owner, err := search(reference)
			if err != nil || owner != "" {
				return owner, err
			}
		}
		return "", nil
	}
	owner, err := search(nearestPath)
	if err != nil || owner != "" {
		return owner, err
	}
	return nearestPath, nil
}

func syntheticConfig(host compiler.CompilerHost, workspaceRoot string, files []string) (*tsoptions.ParsedCommandLine, error) {
	syntheticPath := filepath.Join(workspaceRoot, "tsconfig.lintai.synthetic.json")
	relativeFiles := make([]any, 0, len(files))
	for _, file := range files {
		relative, err := filepath.Rel(workspaceRoot, filepath.FromSlash(file))
		if err != nil {
			return nil, err
		}
		relativeFiles = append(relativeFiles, filepath.ToSlash(relative))
	}
	jsonConfig := map[string]any{
		"files": relativeFiles,
		"compilerOptions": map[string]any{
			"allowJs":          true,
			"checkJs":          false,
			"noEmit":           true,
			"jsx":              "preserve",
			"target":           "es2022",
			"module":           "preserve",
			"moduleResolution": "bundler",
		},
	}
	parsed := tsoptions.ParseJsonConfigFileContent(
		jsonConfig,
		host.FS(),
		tspath.RootedDirectoryPathFromAbsolute(workspaceRoot),
		nil,
		tspath.RootedFilePathFromAbsolute(syntheticPath),
		nil,
		nil,
	)
	if diags := parsed.GetConfigFileParsingDiagnostics(); len(diags) > 0 {
		return nil, fmt.Errorf("synthetic tsconfig diagnostics: %s", joinDiagnostics(diags))
	}
	return parsed, nil
}

func discoverConfigGroups(workspaceRoot string, files, exactFiles []string, configs *configCache) ([]configGroup, error) {
	grouped := make(map[string][]string)
	exact := make(map[string]struct{}, len(exactFiles))
	for _, file := range exactFiles {
		exact[normalizeSlash(file)] = struct{}{}
	}
	for _, file := range files {
		configPath, err := configs.findNearestConfigPath(workspaceRoot, file)
		if err != nil {
			return nil, err
		}
		if configPath != "" {
			configPath, err = configs.owningConfig(configPath, file)
			if err != nil {
				return nil, err
			}
		}
		grouped[configPath] = append(grouped[configPath], file)
	}
	keys := make([]string, 0, len(grouped))
	for key := range grouped {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	groups := make([]configGroup, 0, len(keys))
	for _, key := range keys {
		primaryFiles := grouped[key]
		slices.Sort(primaryFiles)
		group := configGroup{ConfigPath: key, PrimaryFiles: primaryFiles}
		if key != "" {
			command, err := configs.program(key)
			if err != nil {
				return nil, err
			}
			rootFiles := slices.Clone(command.FileNames())
			knownRoots := make(map[string]struct{}, len(rootFiles))
			for _, file := range rootFiles {
				knownRoots[normalizeSlash(file.AsString())] = struct{}{}
			}
			for _, file := range primaryFiles {
				if _, isExact := exact[file]; !isExact {
					continue
				}
				if _, exists := knownRoots[file]; exists {
					continue
				}
				rootFiles = append(rootFiles, tspath.RootedFilePathFromAbsolute(file))
			}
			command = command.WithFileNames(rootFiles)
			group.Config = command
		}
		groups = append(groups, group)
	}
	return groups, nil
}

func (c *configCache) findNearestConfigPath(workspaceRoot string, file string) (string, error) {
	rootPath := filepath.Clean(filepath.FromSlash(workspaceRoot))
	current := filepath.Dir(filepath.FromSlash(file))
	for {
		candidate := normalizeSlash(filepath.Join(current, "tsconfig.json"))
		_, statErr := os.Stat(candidate)
		exists := c.host.FS().FileExists(tspath.RootedFilePathFromAbsolute(candidate))
		if statErr == nil && exists {
			return candidate, nil
		} else if statErr != nil && !os.IsNotExist(statErr) {
			return "", statErr
		}
		// Creation of a checked candidate can change the selected config.
		if current == rootPath {
			return "", nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", nil
		}
		relative, err := filepath.Rel(rootPath, parent)
		if err != nil {
			return "", err
		}
		if strings.HasPrefix(relative, "..") {
			return "", nil
		}
		current = parent
	}
}

func joinDiagnostics(diags []*ast.Diagnostic) string {
	parts := make([]string, 0, len(diags))
	for _, diag := range diags {
		if diag == nil {
			continue
		}
		parts = append(parts, diag.String())
	}
	return strings.Join(parts, "; ")
}

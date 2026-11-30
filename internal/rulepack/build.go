// Package rulepack compiles rules into a single explicitly published workspace artifact.
package rulepack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dop251/goja"
	"github.com/evanw/esbuild/pkg/api"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const Path = ".lintai/rules.json"
const Format = "lintai-rules-v1"
const ABI = "lintai-pure-v1"

type Pack struct {
	Format  string  `json:"format"`
	ABI     string  `json:"abi"`
	Entries []Entry `json:"entries"`
}
type Entry struct {
	Entry string `json:"entry"`
	Code  string `json:"code"`
}

type entryNames map[string]struct{}

func (names entryNames) add(name string) error {
	if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:\x00") || strings.EqualFold(strings.Split(name, "/")[0], ".lintai") {
		return fmt.Errorf("invalid rule entry %q: expected a portable workspace-relative file name", name)
	}
	if _, err := filepath.Localize(name); err != nil {
		return err
	}
	key := cases.Fold().String(norm.NFC.String(name))
	if _, exists := names[key]; exists {
		return fmt.Errorf("duplicate or case-colliding rule entry %q", name)
	}
	names[key] = struct{}{}
	return nil
}

// ErrNoEntries is the error for a workspace whose configuration does not say
// which files are rules.
var ErrNoEntries = errors.New("configure [rules].entries in lintai.toml (use [] for an empty pack)")

// buildAttempts bounds how often a build starts over when an input changes
// while it runs.
const buildAttempts = 3

// afterCompile is a test hook that runs once every entry has compiled and
// before the inputs are verified.
var afterCompile func()

// Build compiles the entries into the pack and records the inputs it used.
// It writes nothing until every entry has compiled. The pack is written first
// and the inputs record second, each as one atomic replacement. A crash between
// them leaves a record whose pack digest does not match, which counts as stale.
func Build(ctx context.Context, root string, names []string) error {
	_, err := build(ctx, root, names)
	return err
}

// Compile builds a pack for one operation without publishing it or a sidecar.
func Compile(ctx context.Context, root string, names []string) ([]byte, error) {
	data, _, err := compilePack(ctx, root, names)
	return data, err
}

// build returns the identity of the bytes it published, even if another
// builder replaces the shared path before this call returns.
func build(ctx context.Context, root string, names []string) (string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	data, record, err := compilePack(ctx, root, names)
	if err != nil {
		return "", err
	}
	output := filepath.Join(root, Path)
	if err := os.MkdirAll(filepath.Dir(output), 0755); err != nil {
		return "", fmt.Errorf("update %s: %w", output, err)
	}
	if err := publish(ctx, output, data, "rule pack"); err != nil {
		return "", err
	}
	encoded, err := encodeInputs(record)
	if err != nil {
		return "", err
	}
	if err := publish(ctx, filepath.Join(root, InputsPath), encoded, "rule inputs"); err != nil {
		return "", err
	}
	return record.Pack, nil
}

func compilePack(ctx context.Context, root string, names []string) ([]byte, inputsRecord, error) {
	if names == nil {
		return nil, inputsRecord{}, ErrNoEntries
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, inputsRecord{}, err
	}
	workspace, err := os.OpenRoot(root)
	if err != nil {
		return nil, inputsRecord{}, err
	}
	defer workspace.Close()
	names = slices.Sorted(slices.Values(names))
	seen := make(entryNames)
	for _, name := range names {
		if err := seen.add(name); err != nil {
			return nil, inputsRecord{}, err
		}
	}
	var pack Pack
	var files *loadedFiles
	for attempt := 1; ; attempt++ {
		pack, files, err = compileEntries(ctx, root, workspace, names)
		if !errors.Is(err, errInputsChanged) || attempt == buildAttempts {
			break
		}
	}
	if err != nil {
		return nil, inputsRecord{}, err
	}
	data, err := json.Marshal(pack)
	if err != nil {
		return nil, inputsRecord{}, err
	}
	data = append(data, '\n')
	if err := ctx.Err(); err != nil {
		return nil, inputsRecord{}, err
	}
	record := inputsRecord{
		Format: InputsFormat, Builder: BuilderVersion, ABI: ABI,
		Entries: append([]string{}, names...), Pack: packDigest(data), Inputs: files.files(workspaceRoots(root)),
	}
	return data, record, nil
}

// compileEntries compiles every entry and returns the files esbuild loaded, with
// the digest of the bytes it read. It returns errInputsChanged when a file
// changed while the entries compiled.
func compileEntries(ctx context.Context, root string, workspace *os.Root, names []string) (Pack, *loadedFiles, error) {
	pack := Pack{Format: Format, ABI: ABI, Entries: make([]Entry, 0, len(names))}
	files := newLoadedFiles()
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return Pack{}, nil, err
		}
		if info, err := workspace.Stat(filepath.FromSlash(name)); err != nil {
			return Pack{}, nil, fmt.Errorf("rule entry %s: %w", name, err)
		} else if !info.Mode().IsRegular() {
			return Pack{}, nil, fmt.Errorf("rule entry %s must be a regular file", name)
		}
		code, err := compile(root, name, files)
		if err != nil {
			return Pack{}, nil, err
		}
		pack.Entries = append(pack.Entries, Entry{name, code})
	}
	if afterCompile != nil {
		afterCompile()
	}
	if err := files.verify(workspaceRoots(root)); err != nil {
		return Pack{}, nil, err
	}
	return pack, files, nil
}

// buildOptions are the esbuild options of every entry. The same options with
// no plugin must give the same code: the inputs observer changes nothing.
func buildOptions(root, name string) api.BuildOptions {
	return api.BuildOptions{
		AbsWorkingDir: root,
		EntryPoints:   []string{"./" + name},
		Bundle:        true,
		Format:        api.FormatIIFE,
		GlobalName:    "LintAIPureModule",
		Platform:      api.PlatformNeutral,
		MainFields:    []string{"module", "main"},
		Conditions:    []string{"default"},
		Target:        api.ES2022,
		TsconfigRaw:   `{"compilerOptions":{"useDefineForClassFields":true}}`,
		Charset:       api.CharsetASCII,
		LegalComments: api.LegalCommentsNone,
		// Omit esbuild's profiling labels, which may include a real path
		// when pnpm resolves a linked package outside the workspace.
		MinifyIdentifiers: true,
		KeepNames:         true,
		MinifyWhitespace:  true,
		LogLevel:          api.LogLevelSilent,
		Metafile:          true,
		LogOverride: map[string]api.LogLevel{
			"indirect-require":             api.LogLevelError,
			"require-resolve-not-external": api.LogLevelError,
			"unsupported-require-call":     api.LogLevelError,
			"unsupported-dynamic-import":   api.LogLevelError,
		},
	}
}

func compile(root, name string, files *loadedFiles) (string, error) {
	options := buildOptions(root, name)
	options.Plugins = []api.Plugin{files.plugin()}
	result := api.Build(options)
	if len(result.Errors) > 0 {
		return "", fmt.Errorf("build %s: %s", name, strings.Join(api.FormatMessages(result.Errors, api.FormatMessagesOptions{Kind: api.ErrorMessage}), ""))
	}
	if len(result.OutputFiles) != 1 {
		return "", fmt.Errorf("build %s: expected one JavaScript output", name)
	}
	// esbuild can leave optional imports unresolved (for example a literal
	// require inside a try block) without issuing a build error.
	var meta struct {
		Outputs map[string]struct {
			Imports []struct {
				Path     string
				External bool
			}
		}
	}
	if err := json.Unmarshal([]byte(result.Metafile), &meta); err != nil {
		return "", err
	}
	for _, out := range meta.Outputs {
		for _, imp := range out.Imports {
			if imp.External {
				return "", fmt.Errorf("build %s: unsupported runtime import %q", name, imp.Path)
			}
		}
	}
	code := string(result.OutputFiles[0].Contents)
	if _, err := goja.Compile(name, code, false); err != nil {
		return "", fmt.Errorf("build %s: unsupported pure JavaScript: %w", name, err)
	}
	return code, nil
}

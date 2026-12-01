package rulepack

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/bigbizze/lintai/internal/atomicfile"
	"github.com/bigbizze/lintai/observe"
	"github.com/evanw/esbuild/pkg/api"
)

// InputsPath is the local record of what the pack on disk was built from.
// It is not part of the pack, its digest or a rules lock.
const InputsPath = ".lintai/rules.inputs.json"
const InputsFormat = "lintai-rules-inputs-v1"

// BuilderVersion is the lintai version that writes the inputs record. A record
// from another version is stale, because the bundler or its options may differ.
// packages/lintai/package.json carries the same version.
const BuilderVersion = "0.11.2"

type inputsRecord struct {
	Format  string      `json:"format"`
	Builder string      `json:"builder"`
	ABI     string      `json:"abi"`
	Entries []string    `json:"entries"`
	Pack    string      `json:"pack"`
	Inputs  []inputFile `json:"inputs"`
}

// inputFile is a file that went into the pack: workspace-relative with "/"
// separators inside the workspace, absolute outside it.
type inputFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

var errInputsChanged = errors.New("rule inputs changed while the rule pack was being built")

// loadedFiles records the digest of every file esbuild loads. An observing
// plugin takes each digest just before esbuild reads the file itself and
// supplies no contents, so esbuild keeps its own loader selection, import
// attribute handling and resolve directory. verify then reads every file
// again: a digest that still matches describes the bytes esbuild compiled.
type loadedFiles struct {
	mu      sync.Mutex
	digests map[string]string
	torn    string
}

func newLoadedFiles() *loadedFiles { return &loadedFiles{digests: make(map[string]string)} }

func (l *loadedFiles) plugin() api.Plugin {
	return api.Plugin{Name: "lintai-rule-inputs", Setup: func(build api.PluginBuild) {
		build.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: "file"}, func(args api.OnLoadArgs) (api.OnLoadResult, error) {
			l.record(args.Path, digestFile(args.Path))
			return api.OnLoadResult{}, nil
		})
	}}
}

// digestFile returns "" when the file cannot be read; no verified digest is "".
func digestFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (l *loadedFiles) record(path, digest string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if old, seen := l.digests[path]; !seen {
		l.digests[path] = digest
	} else if old != digest && l.torn == "" {
		l.torn = path
	}
}

// verify fails when a file changed after esbuild may have read it, or between
// two loads of it during the build.
func (l *loadedFiles) verify(roots []string) error {
	if l.torn != "" {
		return fmt.Errorf("%w: %s", errInputsChanged, inputName(roots, l.torn))
	}
	for _, path := range slices.Sorted(maps.Keys(l.digests)) {
		if want := l.digests[path]; want == "" || digestFile(path) != want {
			return fmt.Errorf("%w: %s", errInputsChanged, inputName(roots, path))
		}
	}
	return nil
}

// files returns the inputs in path order.
func (l *loadedFiles) files(roots []string) []inputFile {
	files := make([]inputFile, 0, len(l.digests))
	for path, digest := range l.digests {
		files = append(files, inputFile{Path: inputName(roots, path), SHA256: digest})
	}
	slices.SortFunc(files, func(a, b inputFile) int { return strings.Compare(a.Path, b.Path) })
	return files
}

// workspaceRoots returns the spellings of the workspace root under which a
// file can be named. esbuild reports the physical path of a file, which differs
// from the root when the root is reached through a link.
func workspaceRoots(root string) []string {
	if physical, err := filepath.EvalSymlinks(root); err == nil && physical != root {
		return []string{root, physical}
	}
	return []string{root}
}

// inputName names a file relative to the workspace with "/" separators when it
// is under the workspace and by its absolute path otherwise.
func inputName(roots []string, path string) string {
	for _, root := range roots {
		if relative, err := filepath.Rel(root, path); err == nil && filepath.IsLocal(relative) {
			return filepath.ToSlash(relative)
		}
	}
	return filepath.ToSlash(path)
}

func inputPath(root, name string) (string, bool) {
	path := filepath.FromSlash(name)
	if filepath.IsAbs(path) {
		return filepath.Clean(path), true
	}
	if !filepath.IsLocal(path) {
		return "", false
	}
	return filepath.Join(root, path), true
}

// publish replaces path with data. The destination is read just before the
// replacement, so a builder that publishes the same bytes concurrently is not
// an error: the last writer wins with identical bytes.
func publish(ctx context.Context, path string, data []byte, what string) error {
	previous, err := atomicfile.Read(path)
	if err != nil {
		return fmt.Errorf("update %s: %w", path, err)
	}
	if err := atomicfile.Write(ctx, path, previous, data, what, "", atomicfile.Snapshot{}, ""); err != nil {
		if now, readErr := atomicfile.Read(path); readErr == nil && now.Exists && bytes.Equal(now.Data, data) {
			return nil
		}
		return fmt.Errorf("update %s: %w", path, err)
	}
	return nil
}

func packDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func encodeInputs(record inputsRecord) ([]byte, error) {
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// parseInputs reads an inputs record written by this lintai. The error says
// why the record cannot be used. The set holds the content records that must
// still hold for the pack to be current: the pack itself and every input.
func parseInputs(root string, data []byte) (inputsRecord, observe.Set, error) {
	var record inputsRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return inputsRecord{}, observe.Set{}, errors.New("the inputs record is not valid JSON")
	}
	switch {
	case record.Format != InputsFormat:
		return inputsRecord{}, observe.Set{}, fmt.Errorf("the inputs record has format %q", record.Format)
	case record.Builder != BuilderVersion:
		return inputsRecord{}, observe.Set{}, fmt.Errorf("the pack was built by lintai %s, not %s", record.Builder, BuilderVersion)
	case record.ABI != ABI:
		return inputsRecord{}, observe.Set{}, fmt.Errorf("the inputs record has ABI %q", record.ABI)
	}
	digest, ok := strings.CutPrefix(record.Pack, "sha256:")
	if !ok {
		return inputsRecord{}, observe.Set{}, fmt.Errorf("the inputs record has pack digest %q", record.Pack)
	}
	records := []observe.Record{{Kind: observe.Content, Path: filepath.Join(root, filepath.FromSlash(Path)), Value: observe.Value(digest)}}
	for _, input := range record.Inputs {
		path, ok := inputPath(root, input.Path)
		if !ok {
			return inputsRecord{}, observe.Set{}, fmt.Errorf("the inputs record has input path %q", input.Path)
		}
		records = append(records, observe.Record{Kind: observe.Content, Path: path, Value: observe.Value(input.SHA256)})
	}
	set, err := observe.New(records)
	if err != nil {
		return inputsRecord{}, observe.Set{}, fmt.Errorf("the inputs record is invalid: %w", err)
	}
	return record, set, nil
}

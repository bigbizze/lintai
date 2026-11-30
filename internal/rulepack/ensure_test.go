package rulepack

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbizze/lintai/observe"
	"github.com/dop251/goja"
	"github.com/evanw/esbuild/pkg/api"
)

func put(t *testing.T, root, name, contents string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, root, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func sha(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// rulesWorkspace has one entry that imports a JSON file.
func rulesWorkspace(t *testing.T) (string, []string) {
	t.Helper()
	root := t.TempDir()
	put(t, root, "lintai-rules/a.ts", `import data from "./data.json"; export default data.label`)
	put(t, root, "lintai-rules/data.json", `{"label":"one"}`)
	return root, []string{"lintai-rules/a.ts"}
}

func builtWorkspace(t *testing.T) (string, []string) {
	t.Helper()
	root, entries := rulesWorkspace(t)
	if err := Build(t.Context(), root, entries); err != nil {
		t.Fatal(err)
	}
	return root, entries
}

func readInputs(t *testing.T, root string) inputsRecord {
	t.Helper()
	var record inputsRecord
	if err := json.Unmarshal(get(t, root, InputsPath), &record); err != nil {
		t.Fatal(err)
	}
	return record
}

// label runs the first entry of the pack and returns what it exports.
func label(t *testing.T, root string) string {
	t.Helper()
	pack, err := Decode(get(t, root, Path))
	if err != nil || len(pack.Entries) == 0 {
		t.Fatalf("decode: %v %+v", err, pack)
	}
	value, err := goja.New().RunString(pack.Entries[0].Code + "; LintAIPureModule.default")
	if err != nil {
		t.Fatal(err)
	}
	return value.String()
}

// published returns the pack and the inputs record as files, to see whether a
// later call replaced either of them.
func published(t *testing.T, root string) [2]os.FileInfo {
	t.Helper()
	var infos [2]os.FileInfo
	for i, name := range []string{Path, InputsPath} {
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		infos[i] = info
	}
	return infos
}

func requireUntouched(t *testing.T, root string, before [2]os.FileInfo) {
	t.Helper()
	after := published(t, root)
	for i := range before {
		if !os.SameFile(before[i], after[i]) {
			t.Fatalf("file %d was replaced", i)
		}
	}
}

func TestBuildRecordsInputs(t *testing.T) {
	root, _ := rulesWorkspace(t)
	put(t, root, "lintai-rules/b.ts", `import data from "./data.json"; export default data.label + "b"`)
	if err := Build(t.Context(), root, []string{"lintai-rules/b.ts", "lintai-rules/a.ts"}); err != nil {
		t.Fatal(err)
	}
	record := readInputs(t, root)
	want := inputsRecord{
		Format: InputsFormat, Builder: BuilderVersion, ABI: ABI,
		Entries: []string{"lintai-rules/a.ts", "lintai-rules/b.ts"},
		Pack:    "sha256:" + sha(get(t, root, Path)),
		Inputs: []inputFile{
			{"lintai-rules/a.ts", sha(get(t, root, "lintai-rules/a.ts"))},
			{"lintai-rules/b.ts", sha(get(t, root, "lintai-rules/b.ts"))},
			{"lintai-rules/data.json", sha(get(t, root, "lintai-rules/data.json"))},
		},
	}
	if record.Format != want.Format || record.Builder != want.Builder || record.ABI != want.ABI || record.Pack != want.Pack ||
		!slices.Equal(record.Entries, want.Entries) || !slices.Equal(record.Inputs, want.Inputs) {
		t.Fatalf("inputs record:\ngot  %+v\nwant %+v", record, want)
	}
}

// A path under the workspace root is relative; any other path is absolute.
func TestBuildRecordsInputsOutsideTheWorkspaceAsAbsolute(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(t.TempDir(), "store")
	for _, dir := range []string{filepath.Join(root, "node_modules"), filepath.Join(store, "node_modules", "policy"), filepath.Join(store, "node_modules", "shared")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(store, "node_modules", "policy"), filepath.Join(root, "node_modules", "policy")); err != nil {
		t.Fatal(err)
	}
	put(t, root, "entry.ts", "import policy from 'policy'; export default policy")
	put(t, store, "node_modules/policy/index.js", "module.exports = require('shared')")
	put(t, store, "node_modules/shared/index.js", "module.exports = function allowed(){}")
	if err := Build(t.Context(), root, []string{"entry.ts"}); err != nil {
		t.Fatal(err)
	}
	var relative, absolute []string
	for _, input := range readInputs(t, root).Inputs {
		if filepath.IsAbs(filepath.FromSlash(input.Path)) {
			absolute = append(absolute, input.Path)
			if data, err := os.ReadFile(filepath.FromSlash(input.Path)); err != nil || sha(data) != input.SHA256 {
				t.Errorf("digest of %s: %v", input.Path, err)
			}
		} else {
			relative = append(relative, input.Path)
		}
	}
	physical := func(path string) string {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		return resolved
	}
	wantAbsolute := []string{
		physical(filepath.Join(store, "node_modules", "policy", "index.js")),
		physical(filepath.Join(store, "node_modules", "shared", "index.js")),
	}
	slices.Sort(wantAbsolute)
	for i := range absolute {
		absolute[i] = physical(filepath.FromSlash(absolute[i]))
	}
	slices.Sort(absolute)
	if !slices.Equal(relative, []string{"entry.ts"}) || !slices.Equal(absolute, wantAbsolute) {
		t.Fatalf("relative %q, absolute %q; want absolute %q", relative, absolute, wantAbsolute)
	}
}

// The constant and the published package change together, so that an upgraded
// binary rebuilds a pack that an older binary built.
func TestBuilderVersionMatchesCLIPackage(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "packages", "lintai", "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Version != BuilderVersion {
		t.Fatalf("rulepack.BuilderVersion is %q but packages/lintai/package.json has version %q; bump them together", BuilderVersion, manifest.Version)
	}
}

func TestEnsureBuildsAFreshWorkspaceAndThenLeavesItAlone(t *testing.T) {
	root, entries := rulesWorkspace(t)
	if err := Ensure(t.Context(), root, entries, observe.Full); err != nil {
		t.Fatal(err)
	}
	if got := label(t, root); got != "one" {
		t.Fatalf("label %q", got)
	}
	before := published(t, root)
	for _, mode := range []observe.Mode{observe.Full, observe.Quick} {
		if err := Ensure(t.Context(), root, entries, mode); err != nil {
			t.Fatal(err)
		}
		requireUntouched(t, root, before)
	}
	// The order of the configured entries does not matter.
	put(t, root, "lintai-rules/b.ts", `export default "b"`)
	if err := Build(t.Context(), root, []string{"lintai-rules/b.ts", "lintai-rules/a.ts"}); err != nil {
		t.Fatal(err)
	}
	before = published(t, root)
	if err := Ensure(t.Context(), root, []string{"lintai-rules/a.ts", "lintai-rules/b.ts"}, observe.Full); err != nil {
		t.Fatal(err)
	}
	requireUntouched(t, root, before)
}

func TestEnsureRebuildsWhenStale(t *testing.T) {
	rewrite := func(t *testing.T, root string, change func(map[string]any)) {
		t.Helper()
		var fields map[string]any
		if err := json.Unmarshal(get(t, root, InputsPath), &fields); err != nil {
			t.Fatal(err)
		}
		change(fields)
		data, _ := json.Marshal(fields)
		put(t, root, InputsPath, string(data))
	}
	cases := []struct {
		name    string
		entries []string
		stale   func(t *testing.T, root string)
		check   func(t *testing.T, root string)
	}{
		{"inputs record missing", nil, func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, InputsPath)); err != nil {
				t.Fatal(err)
			}
		}, nil},
		{"another builder", nil, func(t *testing.T, root string) {
			rewrite(t, root, func(f map[string]any) { f["builder"] = "0.0.1" })
		}, func(t *testing.T, root string) {
			if got := readInputs(t, root).Builder; got != BuilderVersion {
				t.Fatalf("builder %q", got)
			}
		}},
		{"another format", nil, func(t *testing.T, root string) {
			rewrite(t, root, func(f map[string]any) { f["format"] = "lintai-rules-inputs-v0" })
		}, nil},
		{"another ABI", nil, func(t *testing.T, root string) {
			rewrite(t, root, func(f map[string]any) { f["abi"] = "lintai-pure-v0" })
		}, nil},
		{"malformed inputs record", nil, func(t *testing.T, root string) { put(t, root, InputsPath, "{") }, nil},
		// An empty file is a truncated record. With no entries it must not match
		// the zero record that a new Ensurer holds.
		{"empty inputs record with no entries", []string{}, func(t *testing.T, root string) { put(t, root, InputsPath, "") }, func(t *testing.T, root string) {
			if pack, err := Decode(get(t, root, Path)); err != nil || len(pack.Entries) != 0 {
				t.Fatalf("the empty pack was not rebuilt: %v %+v", err, pack)
			}
			if record := readInputs(t, root); record.Format != InputsFormat || record.Entries == nil || len(record.Entries) != 0 {
				t.Fatalf("the truncated record was kept: %+v", record)
			}
		}},
		{"input with a path outside the workspace", nil, func(t *testing.T, root string) {
			rewrite(t, root, func(f map[string]any) {
				f["inputs"] = []any{map[string]any{"path": "../x.ts", "sha256": strings.Repeat("0", 64)}}
			})
		}, nil},
		{"pack deleted", nil, func(t *testing.T, root string) {
			if err := os.Remove(filepath.Join(root, Path)); err != nil {
				t.Fatal(err)
			}
		}, nil},
		{"pack changed", nil, func(t *testing.T, root string) { put(t, root, Path, string(get(t, root, Path))+" ") }, nil},
		{"rule file edited", nil, func(t *testing.T, root string) {
			put(t, root, "lintai-rules/a.ts", `import data from "./data.json"; export default data.label + "!"`)
		}, func(t *testing.T, root string) {
			if got := label(t, root); got != "one!" {
				t.Fatalf("label %q", got)
			}
		}},
		{"imported JSON edited", nil, func(t *testing.T, root string) {
			put(t, root, "lintai-rules/data.json", `{"label":"two"}`)
		}, func(t *testing.T, root string) {
			if got := label(t, root); got != "two" {
				t.Fatalf("label %q", got)
			}
		}},
		{"imported JSON deleted and rule changed to not need it", nil, func(t *testing.T, root string) {
			put(t, root, "lintai-rules/a.ts", `export default "standalone"`)
			if err := os.Remove(filepath.Join(root, "lintai-rules/data.json")); err != nil {
				t.Fatal(err)
			}
		}, func(t *testing.T, root string) {
			if got := label(t, root); got != "standalone" {
				t.Fatalf("label %q", got)
			}
		}},
		{"entry added", []string{"lintai-rules/a.ts", "lintai-rules/b.ts"}, func(t *testing.T, root string) {
			put(t, root, "lintai-rules/b.ts", `export default "b"`)
		}, func(t *testing.T, root string) {
			if pack, err := Decode(get(t, root, Path)); err != nil || len(pack.Entries) != 2 {
				t.Fatalf("pack: %v %+v", err, pack)
			}
		}},
		{"entry removed", []string{}, func(t *testing.T, root string) {}, func(t *testing.T, root string) {
			if pack, err := Decode(get(t, root, Path)); err != nil || len(pack.Entries) != 0 {
				t.Fatalf("pack: %v %+v", err, pack)
			}
		}},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			root, entries := builtWorkspace(t)
			if item.entries != nil {
				entries = item.entries
			}
			item.stale(t, root)
			if err := Ensure(t.Context(), root, entries, observe.Full); err != nil {
				t.Fatal(err)
			}
			if item.check != nil {
				item.check(t, root)
			}
			if reason, err := Stale(t.Context(), root, entries); err != nil || reason != "" {
				t.Fatalf("still stale after Ensure: %q %v", reason, err)
			}
			if _, err := os.Stat(filepath.Join(root, InputsPath)); err != nil {
				t.Fatalf("inputs record missing after Ensure: %v", err)
			}
		})
	}
}

func TestStaleJudgesOnlyByAnExistingInputsRecord(t *testing.T) {
	root, entries := rulesWorkspace(t)
	if err := Build(t.Context(), root, entries); err != nil {
		t.Fatal(err)
	}
	put(t, root, "lintai-rules/data.json", `{"label":"two"}`)
	reason, err := Stale(t.Context(), root, entries)
	if err != nil || !strings.Contains(reason, "lintai-rules/data.json") {
		t.Fatalf("edited input: %q %v", reason, err)
	}
	if reason, err := Stale(t.Context(), root, nil); err != nil || !strings.Contains(reason, "[rules].entries") {
		t.Fatalf("no configured entries: %q %v", reason, err)
	}
	if err := os.Remove(filepath.Join(root, InputsPath)); err != nil {
		t.Fatal(err)
	}
	for _, configured := range [][]string{entries, nil} {
		if reason, err := Stale(t.Context(), root, configured); err != nil || reason != "" {
			t.Fatalf("no inputs record, entries %v: %q %v", configured, reason, err)
		}
	}
}

func TestEnsureWithoutConfiguredEntries(t *testing.T) {
	root, _ := builtWorkspace(t)
	if err := os.WriteFile(filepath.Join(root, InputsPath), []byte("not even JSON"), 0o644); err != nil {
		t.Fatal(err)
	}
	put(t, root, "lintai-rules/data.json", `{"label":"changed"}`)
	before := published(t, root)
	for _, mode := range []observe.Mode{observe.Full, observe.Quick} {
		if err := Ensure(t.Context(), root, nil, mode); err != nil {
			t.Fatalf("prebuilt pack without entries: %v", err)
		}
	}
	requireUntouched(t, root, before)
	if string(get(t, root, InputsPath)) != "not even JSON" || label(t, root) != "one" {
		t.Fatal("a pack without configured entries was rebuilt or its record read")
	}
}

// Quick trusts a stat hint that was certified outside the racy window, and only
// an Ensurer that lives across calls keeps the hints. A one-shot Ensure and a
// Full check hash the content.
func TestEnsurerKeepsValidatedInputsForQuickChecks(t *testing.T) {
	root, entries := rulesWorkspace(t)
	hour := time.Now().Add(-time.Hour)
	for _, name := range []string{"lintai-rules/a.ts", "lintai-rules/data.json"} {
		if err := os.Chtimes(filepath.Join(root, name), hour, hour); err != nil {
			t.Fatal(err)
		}
	}
	if err := Build(t.Context(), root, entries); err != nil {
		t.Fatal(err)
	}
	var ensurer Ensurer
	for i := 0; i < 2; i++ {
		before := published(t, root)
		if err := ensurer.Ensure(t.Context(), root, entries, observe.Quick); err != nil {
			t.Fatal(err)
		}
		requireUntouched(t, root, before)
	}
	data := filepath.Join(root, "lintai-rules/data.json")
	put(t, root, "lintai-rules/data.json", `{"label":"TWO"}`)
	if err := os.Chtimes(data, hour, hour); err != nil {
		t.Fatal(err)
	}
	if reason, err := Stale(t.Context(), root, entries); err != nil || !strings.Contains(reason, "data.json") {
		t.Fatalf("a Full check hashes the content: %q %v", reason, err)
	}
	before := published(t, root)
	if err := ensurer.Ensure(t.Context(), root, entries, observe.Quick); err != nil {
		t.Fatal(err)
	}
	requireUntouched(t, root, before)
	if err := new(Ensurer).Ensure(t.Context(), root, entries, observe.Quick); err != nil || label(t, root) != "TWO" {
		t.Fatalf("a new Ensurer has no hints and must hash the content: %q %v", label(t, root), err)
	}
	// A real edit changes the size and the time, and Quick sees it.
	put(t, root, "lintai-rules/data.json", `{"label":"three"}`)
	if err := ensurer.Ensure(t.Context(), root, entries, observe.Quick); err != nil || label(t, root) != "three" {
		t.Fatalf("edit: %v", err)
	}
}

func TestEnsureConcurrentBuildsLeaveOneCompletePack(t *testing.T) {
	root, entries := rulesWorkspace(t)
	var group sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		group.Add(1)
		go func() {
			defer group.Done()
			errs[i] = Ensure(t.Context(), root, entries, observe.Full)
		}()
	}
	group.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if reason, err := Stale(t.Context(), root, entries); err != nil || reason != "" {
		t.Fatalf("stale after concurrent builds: %q %v", reason, err)
	}
	if label(t, root) != "one" {
		t.Fatal("incomplete pack")
	}
	files, err := os.ReadDir(filepath.Join(root, ".lintai"))
	if err != nil || len(files) != 2 {
		t.Fatalf("expected the pack and the inputs record only: %v %v", files, err)
	}
}

// A file that changes between esbuild reading it and the build ending must not
// be recorded as compiled.
func TestBuildStartsOverWhenAnInputChangesWhileBuilding(t *testing.T) {
	root, entries := rulesWorkspace(t)
	calls := 0
	afterCompile = func() {
		calls++
		if calls == 1 {
			put(t, root, "lintai-rules/data.json", `{"label":"two"}`)
		}
	}
	t.Cleanup(func() { afterCompile = nil })
	if err := Build(t.Context(), root, entries); err != nil {
		t.Fatal(err)
	}
	if calls != 2 || label(t, root) != "two" {
		t.Fatalf("calls %d, label %q", calls, label(t, root))
	}
	for _, input := range readInputs(t, root).Inputs {
		if input.Path == "lintai-rules/data.json" && input.SHA256 != sha(get(t, root, input.Path)) {
			t.Fatal("the record holds a digest of bytes that were not compiled")
		}
	}
}

func TestBuildFailsWhenInputsKeepChanging(t *testing.T) {
	root, entries := rulesWorkspace(t)
	calls := 0
	afterCompile = func() {
		calls++
		put(t, root, "lintai-rules/data.json", fmt.Sprintf(`{"label":"%d"}`, calls))
	}
	t.Cleanup(func() { afterCompile = nil })
	err := Build(t.Context(), root, entries)
	if !errors.Is(err, errInputsChanged) || !strings.Contains(err.Error(), "lintai-rules/data.json") || calls != buildAttempts {
		t.Fatalf("calls %d: %v", calls, err)
	}
	if _, statErr := os.Stat(filepath.Join(root, Path)); statErr == nil {
		t.Fatal("a build that could not settle published a pack")
	}
}

// The observer records digests and returns no contents, so esbuild keeps its
// own loaders, import attribute handling and resolve directories.
func TestInputsObserverLeavesEsbuildOutputUnchanged(t *testing.T) {
	root := t.TempDir()
	put(t, root, "plain.json", `{"a":1,"b":[true,null]}`)
	put(t, root, "attr.json", `{"kind":"attributed"}`)
	put(t, root, "note.txt", "plain text\n")
	put(t, root, "esm.mjs", "export const esm = 1")
	put(t, root, "cjs.cjs", "module.exports = { cjs: 2 }")
	put(t, root, "generic.mts", "export const id = <T,>(value: T): T => value")
	put(t, root, "bom.ts", "\xef\xbb\xbfexport const bom = 3\r\n")
	put(t, root, "entry.ts", `import plain, { a } from "./plain.json"
import attr from "./attr.json" with { type: "json" }
import note from "./note.txt"
import { esm } from "./esm.mjs"
import cjs from "./cjs.cjs"
import { id } from "./generic.mts"
import { bom } from "./bom.ts"
import "data:text/javascript,globalThis.fromData=1"
export default [plain, a, attr, note, esm, cjs, id(1), bom]`)
	want := api.Build(buildOptions(root, "entry.ts"))
	if len(want.Errors) > 0 || len(want.OutputFiles) != 1 {
		t.Fatalf("fixture does not build: %+v", want.Errors)
	}
	files := newLoadedFiles()
	got, err := compile(root, "entry.ts", files)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want.OutputFiles[0].Contents) {
		t.Fatalf("the observer changed the bundle:\n--- without\n%s\n--- with\n%s", want.OutputFiles[0].Contents, got)
	}

	// The recorded files are the files of the metafile, bar the virtual module.
	var meta struct {
		Inputs map[string]json.RawMessage `json:"inputs"`
	}
	if err := json.Unmarshal([]byte(want.Metafile), &meta); err != nil {
		t.Fatal(err)
	}
	var wantInputs, gotInputs []string
	for name := range meta.Inputs {
		if !strings.HasPrefix(name, "<") {
			wantInputs = append(wantInputs, name)
		}
	}
	for _, input := range files.files(workspaceRoots(root)) {
		gotInputs = append(gotInputs, input.Path)
	}
	slices.Sort(wantInputs)
	if !slices.Equal(gotInputs, wantInputs) || len(gotInputs) != 8 {
		t.Fatalf("inputs %q, metafile %q", gotInputs, wantInputs)
	}

	// A rejected import attribute is still rejected: a plugin that supplied the
	// contents would have skipped esbuild's attribute check.
	put(t, root, "bad.ts", `import x from "./plain.json" with { type: "css" }; export default x`)
	rejected := api.Build(buildOptions(root, "bad.ts"))
	if len(rejected.Errors) == 0 {
		t.Fatal("esbuild accepted the unsupported import attribute")
	}
	_, err = compile(root, "bad.ts", newLoadedFiles())
	if err == nil || !strings.Contains(err.Error(), rejected.Errors[0].Text) {
		t.Fatalf("with the observer: %v; esbuild: %s", err, rejected.Errors[0].Text)
	}
}

// Every fixture rule gives the same bytes with and without the observer.
func TestInputsObserverLeavesFixtureRulePacksUnchanged(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	zod, err := filepath.EvalSymlinks(filepath.Join(repo, "node_modules", "zod"))
	if err != nil {
		t.Fatalf("the fixture rules need zod; run pnpm install: %v", err)
	}
	root := t.TempDir()
	put(t, root, "node_modules/@lintai/sdk/index.ts", string(get(t, repo, "packages/sdk/src/index.ts")))
	if err := os.Symlink(zod, filepath.Join(root, "node_modules", "zod")); err != nil {
		t.Fatal(err)
	}
	var entries []string
	for _, pattern := range []string{"testdata/fixtures/rules", "testdata/fixtures/relation-examples/*/rules"} {
		dirs, err := filepath.Glob(filepath.Join(repo, filepath.FromSlash(pattern)))
		if err != nil || len(dirs) == 0 {
			t.Fatalf("%s: %v", pattern, err)
		}
		for _, dir := range dirs {
			relative, _ := filepath.Rel(repo, dir)
			files, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, file := range files {
				name := filepath.ToSlash(filepath.Join("fixtures", relative, file.Name()))
				put(t, root, name, string(get(t, dir, file.Name())))
				if filepath.Ext(file.Name()) == ".ts" {
					entries = append(entries, name)
				}
			}
		}
	}
	if len(entries) < 20 {
		t.Fatalf("only %d fixture rules", len(entries))
	}
	for _, name := range entries {
		want := api.Build(buildOptions(root, name))
		if len(want.Errors) > 0 {
			t.Fatalf("%s: %+v", name, want.Errors)
		}
		got, err := compile(root, name, newLoadedFiles())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != string(want.OutputFiles[0].Contents) {
			t.Errorf("%s: the observer changed the bundle", name)
		}
	}
}

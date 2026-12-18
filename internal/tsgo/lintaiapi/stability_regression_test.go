package lintaiapi

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bigbizze/lintai/internal/tsgo/internal/core"
	"github.com/bigbizze/lintai/internal/tsgo/internal/sourcemap"
	"github.com/bigbizze/lintai/internal/tsgo/internal/tspath"
)

func TestBindingPatternAndComputedNameDoNotPanic(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		wantNames    []string
		anonymous    string
	}{
		{"object", `export function p() { const { a } = { a: () => 1 }; return a; }`, []string{"p", "p.a"}, ""},
		{"nested object", `export function q() { const { nested: { a } } = { nested: { a: () => 1 } }; return a; }`, []string{"q", "q.nested.a"}, ""},
		{"class expression", `export function r() { const { prototype } = class { m() {} }; return prototype; }`, []string{"r", "r.m"}, ""},
		{"arrow initializer", `export function s() { const { name } = () => 1; return name; }`, []string{"s"}, "arrow_function"},
		{"function initializer", `export function t() { const { length } = function () {}; return length; }`, []string{"t"}, "function_expression"},
		{"array", `export function u() { const [a] = [() => 1]; return a; }`, []string{"u"}, "arrow_function"},
		{"array function initializer", `export function v() { const [first] = () => [1]; return first; }`, []string{"v"}, "arrow_function"},
		{"named function initializer", `export function w() { const { length } = function inner() {}; return length; }`, []string{"w", "w.inner"}, ""},
		{"wrapped arrow initializer", `export function x() { const { name } = (() => 1) as any; return name; }`, []string{"x"}, "arrow_function"},
		{"identifier controls", `export function names() { const registry = { a: () => 1 }; const Box = class { m() {} }; const direct = () => 1; return [registry, Box, direct]; }`, []string{"names", "names.registry.a", "names.Box.m", "names.direct"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := buildTestSnapshot(t, map[string]string{"src/main.ts": tc.source})
			for _, name := range tc.wantNames {
				if !slices.ContainsFunc(snapshot.Functions, func(fn Function) bool { return fn.Name == name }) {
					t.Errorf("missing function %q: %+v", name, snapshot.Functions)
				}
			}
			if tc.anonymous != "" && !slices.ContainsFunc(snapshot.Functions, func(fn Function) bool {
				return fn.Kind == tc.anonymous && strings.HasPrefix(fn.Name, "<anonymous@") && fn.SignatureOmitted
			}) {
				t.Errorf("expected an anonymous %s with omitted signature: %+v", tc.anonymous, snapshot.Functions)
			}
		})
	}

	for _, tc := range []struct {
		name, sourceMethod string
		wantLink           bool
	}{
		{"matching computed declaration", "Symbol.iterator", true},
		{"different computed declaration", "Symbol.asyncIterator", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			generated := filepath.Join(root, "dist/iterable.d.ts")
			source := filepath.Join(root, "source/iterable.ts")
			generator := sourcemap.NewGenerator("iterable.d.ts", "", tspath.RootedDirectoryPathFromAbsolute(filepath.Dir(generated)), tspath.CaseSensitive)
			sourceIndex := generator.AddSource(tspath.RootedFilePathFromAbsolute(source))
			for _, anchor := range [][2]int{{0, 0}, {1, 2}} {
				if err := generator.AddSourceMapping(anchor[0], core.UTF16Offset(anchor[1]), sourceIndex, anchor[0], core.UTF16Offset(anchor[1])); err != nil {
					t.Fatal(err)
				}
			}
			mapJSON, err := json.Marshal(generator.RawSourceMap())
			if err != nil {
				t.Fatal(err)
			}
			writeWorkspace(t, root, map[string]string{
				"tsconfig.json": strictConfig,
				"src/main.ts": `import { Iterable } from "../dist/iterable";
export function run(value: Iterable) { return value[Symbol.iterator](); }`,
				"dist/iterable.d.ts":     "export declare class Iterable {\n  [Symbol.iterator](): number;\n}\n//# sourceMappingURL=iterable.d.ts.map\n",
				"dist/iterable.d.ts.map": string(mapJSON),
				"source/iterable.ts":     "export class Iterable {\n  [" + tc.sourceMethod + "]() { return 1; }\n}\n",
			})
			snapshot, err := BuildSnapshot(context.Background(), BuildSnapshotRequest{WorkspaceRoot: root, Files: []string{filepath.Join(root, "src/main.ts")}})
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, link := range snapshot.DeclarationSources {
				checked := sourceEndpoint(t, snapshot, link.CheckedDecl)
				source := sourceEndpoint(t, snapshot, link.SourceDecl)
				if checked.Kind == "method" && source.Kind == "method" && checked.Location.File == "dist/iterable.d.ts" && source.Location.File == "source/iterable.ts" {
					found = true
				}
			}
			if found != tc.wantLink {
				t.Fatalf("computed method link found=%t, want %t: links=%+v outcomes=%+v endpoints=%+v calls=%+v", found, tc.wantLink, snapshot.DeclarationSources, snapshot.DeclarationSourceOutcomes, snapshot.SourceEndpoints, snapshot.CallDeclarations)
			}
		})
	}
}

type panicContext struct{ context.Context }

func (panicContext) Err() error { panic("simulated extraction panic") }

func TestBuildSnapshotRecoversUnexpectedPanic(t *testing.T) {
	root := t.TempDir()
	files := writeWorkspace(t, root, map[string]string{"src/main.ts": "export function works() { return 1; }"})
	req := BuildSnapshotRequest{WorkspaceRoot: root, Files: files}
	snapshot, err := BuildSnapshot(panicContext{context.Background()}, req)
	if err == nil || !errors.Is(err, ErrExtractionPanic) || !strings.Contains(err.Error(), "simulated extraction panic") || snapshot != nil {
		t.Fatalf("panic returned snapshot=%+v error=%v", snapshot, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if snapshot, err = BuildSnapshot(ctx, req); snapshot != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation returned snapshot=%+v error=%v", snapshot, err)
	}
	if snapshot, err = BuildSnapshot(context.Background(), req); err != nil || !slices.ContainsFunc(snapshot.Functions, func(fn Function) bool { return fn.Name == "works" }) {
		t.Fatalf("later extraction returned snapshot=%+v error=%v", snapshot, err)
	}
}

func TestSnapshotRecoveryReportsCurrentFile(t *testing.T) {
	for _, tc := range []struct {
		name, wantFile, staleFile string
	}{
		{"active file", "source/current.ts", "source/finished.ts"},
		{"between files", "", "source/finished.ts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot, err := runSnapshotAttempt(func(extraction *snapshotExtraction) (*Snapshot, error) {
				extraction.withFile(tc.staleFile, func() {})
				if tc.wantFile != "" {
					extraction.withFile(tc.wantFile, func() { panic(42) })
				}
				panic(42)
			})
			if snapshot != nil || err == nil || !errors.Is(err, ErrExtractionPanic) || !strings.Contains(err.Error(), "42") || strings.Contains(err.Error(), tc.staleFile) || tc.wantFile != "" && !strings.Contains(err.Error(), tc.wantFile) {
				t.Fatalf("panic returned snapshot=%+v error=%v, want file %q and no stale file", snapshot, err, tc.wantFile)
			}
		})
	}
}

type panicDuringFileContext struct {
	context.Context
	extraction *snapshotExtraction
	file       string
}

func (c *panicDuringFileContext) Err() error {
	if c.extraction.file == c.file {
		panic("simulated file processing panic")
	}
	return nil
}

func TestBuildSnapshotRecoveryReportsActiveFile(t *testing.T) {
	root := t.TempDir()
	files := writeWorkspace(t, root, map[string]string{
		"tsconfig.json": `{"include":["src"]}`,
		"src/first.ts":  `export const first = 1;`,
		"src/second.ts": `export const second = 2;`,
	})
	ctx := &panicDuringFileContext{Context: context.Background(), file: files[1]}
	snapshot, err := runSnapshotAttempt(func(extraction *snapshotExtraction) (*Snapshot, error) {
		ctx.extraction = extraction
		return buildSnapshotAttempt(ctx, BuildSnapshotRequest{WorkspaceRoot: root, Files: files}, extraction, nil)
	})
	if snapshot != nil || !errors.Is(err, ErrExtractionPanic) || !strings.Contains(err.Error(), "simulated file processing panic") || !strings.Contains(err.Error(), files[1]) || strings.Contains(err.Error(), files[0]) {
		t.Fatalf("panic returned snapshot=%+v error=%v, want current file %q", snapshot, err, files[1])
	}
}

func TestSharedExtractionStateRetainsPanicFile(t *testing.T) {
	var nilShared *SharedExtractionState
	called := false
	nilShared.withFile("ignored.ts", func() { called = true })
	if !called {
		t.Fatal("nil SharedExtractionState.withFile did not invoke callback")
	}

	snapshot, err := runSnapshotAttempt(func(extraction *snapshotExtraction) (*Snapshot, error) {
		shared := &SharedExtractionState{extraction: extraction}
		shared.withFile("outer.ts", func() {
			shared.withFile("inner.ts", func() {
				panic("inner failure")
			})
		})
		return nil, nil
	})
	if snapshot != nil || !errors.Is(err, ErrExtractionPanic) || !strings.Contains(err.Error(), "inner.ts") || strings.Contains(err.Error(), "outer.ts") {
		t.Fatalf("nested panic returned snapshot=%+v error=%v, want inner.ts retained", snapshot, err)
	}

	snapshot, err = runSnapshotAttempt(func(extraction *snapshotExtraction) (*Snapshot, error) {
		shared := &SharedExtractionState{extraction: extraction}
		shared.withFile("outer.ts", func() {
			shared.withFile("completed.ts", func() {})
			panic("outer failure")
		})
		return nil, nil
	})
	if snapshot != nil || !errors.Is(err, ErrExtractionPanic) || !strings.Contains(err.Error(), "outer.ts") || strings.Contains(err.Error(), "completed.ts") {
		t.Fatalf("post-nested panic returned snapshot=%+v error=%v, want outer.ts restored", snapshot, err)
	}
}

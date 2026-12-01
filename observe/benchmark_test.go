package observe

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// BenchmarkChangedResolved exercises warm validation with many files sharing
// directories, including paths reached through directory symlinks.
func BenchmarkChangedResolved(b *testing.B) {
	const directories, filesPerDirectory = 40, 100
	root := b.TempDir()
	records := make([]Record, 0, directories*filesPerDirectory)
	for i := range directories {
		dir := filepath.Join(root, "workspace", "packages", fmt.Sprintf("package-%02d", i), "src")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			b.Fatal(err)
		}
		pathDir := dir
		if i%4 == 0 {
			pathDir = filepath.Join(root, fmt.Sprintf("linked-package-%02d", i))
			if err := os.Symlink(dir, pathDir); err != nil {
				b.Fatal(err)
			}
		}
		realDir, err := filepath.EvalSymlinks(pathDir)
		if err != nil {
			b.Fatal(err)
		}
		for j := range filesPerDirectory {
			name := fmt.Sprintf("file-%03d.ts", j)
			if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
				b.Fatal(err)
			}
			records = append(records, Record{
				Kind: Resolved, Path: filepath.Join(pathDir, name), Value: Value(filepath.Join(realDir, name)),
			})
		}
	}
	set, err := New(records)
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		changed, err := set.Changed(ctx, Quick)
		if err != nil || changed != nil {
			b.Fatalf("Changed = %v, %v; want nil, nil", changed, err)
		}
	}
}

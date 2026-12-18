package lintaiapi

import (
	"reflect"
	"strings"
	"testing"
)

func TestMergeSnapshotTrackingConflictVsSourceTrackingFirstWins(t *testing.T) {
	t.Run("tracking allows deep-equal entries", func(t *testing.T) {
		merged := &Snapshot{}
		first := TrackingSupport{
			Description: `function "run"`,
			Data:        map[string]any{"category": "function", "subject": []any{"named", "run"}},
		}
		second := TrackingSupport{
			Description: `function "run"`,
			Data:        map[string]any{"category": "function", "subject": []any{"named", "run"}},
		}
		if err := mergeSnapshot(merged, &validatedContribution{Snapshot: &Snapshot{
			Tracking: map[string]TrackingSupport{"fn:1": first},
		}}); err != nil {
			t.Fatal(err)
		}
		if err := mergeSnapshot(merged, &validatedContribution{Snapshot: &Snapshot{
			Tracking: map[string]TrackingSupport{"fn:1": second},
		}}); err != nil {
			t.Fatal(err)
		}
		if merged.trackingConflict != "" {
			t.Fatalf("unexpected tracking conflict for equal entries: %q", merged.trackingConflict)
		}
		if !reflect.DeepEqual(merged.Tracking["fn:1"], first) {
			t.Fatalf("merged tracking = %+v, want %+v", merged.Tracking["fn:1"], first)
		}
	})

	t.Run("tracking rejects conflicting entries", func(t *testing.T) {
		merged := &Snapshot{}
		first := TrackingSupport{
			Description: `function "run"`,
			Data:        map[string]any{"category": "function", "subject": []any{"named", "run"}},
		}
		second := TrackingSupport{
			Description: `function "other"`,
			Data:        map[string]any{"category": "function", "subject": []any{"named", "other"}},
		}
		if err := mergeSnapshot(merged, &validatedContribution{Snapshot: &Snapshot{
			Tracking: map[string]TrackingSupport{"fn:1": first},
		}}); err != nil {
			t.Fatal(err)
		}
		if err := mergeSnapshot(merged, &validatedContribution{Snapshot: &Snapshot{
			Tracking: map[string]TrackingSupport{"fn:1": second},
		}}); err != nil {
			t.Fatal(err)
		}
		if merged.trackingConflict != "fn:1" {
			t.Fatalf("trackingConflict = %q, want %q", merged.trackingConflict, "fn:1")
		}
		err := finalizeSnapshot(merged, "", nil, nil, 0, nil, nil, nil, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "inconsistent TypeScript tracking support for fn:1") {
			t.Fatalf("finalizeSnapshot error = %v, want tracking conflict for fn:1", err)
		}
	})

	t.Run("source tracking keeps first entry on conflict", func(t *testing.T) {
		merged := &Snapshot{}
		first := TrackingSupport{
			Description: `declaration "first"`,
			Data:        map[string]any{"category": "declaration", "subject": []any{"named", "first"}},
		}
		second := TrackingSupport{
			Description: `declaration "second"`,
			Data:        map[string]any{"category": "declaration", "subject": []any{"named", "second"}},
		}
		if err := mergeSnapshot(merged, &validatedContribution{Snapshot: &Snapshot{
			SourceTracking: map[string]TrackingSupport{"decl:1": first},
		}}); err != nil {
			t.Fatal(err)
		}
		if err := mergeSnapshot(merged, &validatedContribution{Snapshot: &Snapshot{
			SourceTracking: map[string]TrackingSupport{"decl:1": second},
		}}); err != nil {
			t.Fatal(err)
		}
		if merged.trackingConflict != "" {
			t.Fatalf("SourceTracking conflict set trackingConflict = %q", merged.trackingConflict)
		}
		if !reflect.DeepEqual(merged.SourceTracking["decl:1"], first) {
			t.Fatalf("SourceTracking[decl:1] = %+v, want first entry %+v", merged.SourceTracking["decl:1"], first)
		}
	})
}

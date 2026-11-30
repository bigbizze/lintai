package rulepack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/bigbizze/lintai/observe"
)

// Ensurer makes the pack current and keeps the inputs it validated, so that
// later Quick checks can use stat hints. The zero value is ready to use.
type Ensurer struct {
	raw    []byte
	record inputsRecord
	set    observe.Set
	// loaded is true once raw was parsed into record and set. Without it, an
	// empty file would equal the zero raw, and the zero record and set would
	// pass for a valid record of an empty pack.
	loaded bool
}

// Ensure makes the pack at root current for entries and rebuilds it when the
// inputs record says it is stale. After a failed rebuild it returns the build
// error, so the caller never analyses with the old pack.
//
// A nil entries means the configuration names none. An existing pack is then
// left alone and its inputs record is not read. Without a pack, Ensure returns
// ErrNoEntries. An empty list is not nil and builds an empty pack.
func Ensure(ctx context.Context, root string, entries []string, mode observe.Mode) error {
	return new(Ensurer).Ensure(ctx, root, entries, mode)
}

// Ensure is the form for a caller that checks repeatedly, as serve does.
func (e *Ensurer) Ensure(ctx context.Context, root string, entries []string, mode observe.Mode) error {
	_, err := e.EnsureDigest(ctx, root, entries, mode)
	return err
}

// EnsureDigest returns the identity of the pack it built or validated. With no
// configured entries it hashes the prebuilt pack without reading the inputs
// record, so consumption can detect a replacement after preparation.
func EnsureDigest(ctx context.Context, root string, entries []string, mode observe.Mode) (string, error) {
	return new(Ensurer).EnsureDigest(ctx, root, entries, mode)
}

// EnsureDigest is the form for a caller that checks repeatedly, as serve does.
func (e *Ensurer) EnsureDigest(ctx context.Context, root string, entries []string, mode observe.Mode) (string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if entries == nil {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(Path)))
		switch {
		case err == nil:
			return packDigest(data), nil
		case errors.Is(err, fs.ErrNotExist):
			return "", ErrNoEntries
		}
		return "", err
	}
	reason, _, err := e.assess(ctx, root, entries, mode)
	if err != nil {
		return "", err
	}
	if reason == "" {
		return e.record.Pack, nil
	}
	return build(ctx, root, entries)
}

// Stale says why the inputs record shows the pack out of date for entries. It
// returns "" when the pack is current, and when there is no record to judge it
// by. Unlike Ensure, it judges a nil entries like an empty list, so a record of
// other entries shows the pack stale.
func Stale(ctx context.Context, root string, entries []string) (string, error) {
	reason, _, err := StaleDigest(ctx, root, entries)
	return reason, err
}

// StaleDigest also returns the validated pack identity. Without a record it
// hashes the prebuilt pack, while leaving its freshness unrestricted.
func StaleDigest(ctx context.Context, root string, entries []string) (reason, digest string, err error) {
	root, err = filepath.Abs(root)
	if err != nil {
		return "", "", err
	}
	ensurer := new(Ensurer)
	reason, found, err := ensurer.assess(ctx, root, entries, observe.Full)
	if !found {
		if err != nil {
			return "", "", err
		}
		data, readErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(Path)))
		if errors.Is(readErr, fs.ErrNotExist) {
			return "", "", nil // The consumer reports the missing pack.
		}
		if readErr != nil {
			return "", "", readErr
		}
		return "", packDigest(data), nil
	}
	if reason != "" || err != nil {
		return reason, "", err
	}
	return "", ensurer.record.Pack, nil
}

// assess returns why the pack must be rebuilt, or "" when it is current. found
// is false when there is no inputs record.
func (e *Ensurer) assess(ctx context.Context, root string, entries []string, mode observe.Mode) (reason string, found bool, err error) {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(InputsPath)))
	if errors.Is(err, fs.ErrNotExist) {
		return "the inputs record is missing", false, nil
	}
	if err != nil {
		return fmt.Sprintf("the inputs record is unreadable: %v", err), true, nil
	}
	if !e.loaded || !bytes.Equal(data, e.raw) {
		record, set, err := parseInputs(root, data)
		if err != nil {
			return err.Error(), true, nil
		}
		e.raw, e.record, e.set, e.loaded = data, record, set, true
	}
	if !slices.Equal(e.record.Entries, slices.Sorted(slices.Values(entries))) {
		return "[rules].entries changed", true, nil
	}
	changed, err := e.set.Changed(ctx, mode)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", true, ctxErr
	}
	switch {
	case err != nil:
		return fmt.Sprintf("an input cannot be validated: %v", err), true, nil
	case changed != nil && changed.Path == filepath.Join(root, filepath.FromSlash(Path)):
		return "the pack changed since it was built", true, nil
	case changed != nil:
		return fmt.Sprintf("rule input %s changed", inputName(workspaceRoots(root), changed.Path)), true, nil
	}
	return "", true, nil
}

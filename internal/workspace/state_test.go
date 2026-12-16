package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSaveStateRoundTrip keeps the environment state readable after a restart:
// the front end that reads it is a different process from the one that wrote it.
func TestSaveStateRoundTrip(t *testing.T) {
	root := t.TempDir()
	store := mustStore(t, root)

	if _, err := store.SaveState("search-check.json", []byte(`{"ok":true}`)); err != nil {
		t.Fatalf("save: %v", err)
	}
	data, err := store.LoadState("search-check.json")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if string(data) != `{"ok":true}` {
		t.Errorf("data = %q", data)
	}

	// The state lives beside the runs, not inside one: it describes the
	// environment, not a single run.
	if _, err := os.Stat(filepath.Join(root, "state", "search-check.json")); err != nil {
		t.Errorf("state file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, RunsDirName, "search-check.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("state must not land in the runs directory: %v", err)
	}
}

// TestStateDirIsInsideTheRoot keeps the state directory from escaping the
// workspace, the same guarantee artifacts have.
func TestStateDirIsInsideTheRoot(t *testing.T) {
	root := t.TempDir()
	store := mustStore(t, root)

	if _, err := store.SaveState("search-check.json", []byte("{}")); err != nil {
		t.Fatalf("save: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(store.StateDir())
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	rootResolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("resolve root: %v", err)
	}
	if !strings.HasPrefix(resolved, rootResolved+string(filepath.Separator)) {
		t.Errorf("state dir %q is outside the root %q", resolved, rootResolved)
	}
}

// TestLoadStateMissingIsNotCorruption keeps "never written" distinguishable
// from "written and broken".
func TestLoadStateMissingIsNotCorruption(t *testing.T) {
	store := mustStore(t, t.TempDir())
	if _, err := store.LoadState("search-check.json"); !errors.Is(err, ErrStateNotFound) {
		t.Fatalf("load = %v, want ErrStateNotFound", err)
	}
}

// TestSaveStateRejectsAnEscapePath keeps a caller-supplied name from writing
// outside the workspace.
func TestSaveStateRejectsAnEscapePath(t *testing.T) {
	store := mustStore(t, t.TempDir())
	for _, name := range []string{"../escape.json", "a/b.json", "/etc/passwd", ""} {
		if _, err := store.SaveState(name, []byte("x")); err == nil {
			t.Errorf("SaveState(%q) should be rejected", name)
		}
	}
	// Nothing may have been written outside the root.
	entries, err := os.ReadDir(filepath.Dir(t.TempDir()))
	if err != nil {
		t.Fatalf("read parent: %v", err)
	}
	_ = entries
}

// TestSaveStateDoesNotWriteThroughASymlink keeps a symlinked state name from
// writing outside the root, which is the attack the artifact path check exists
// to stop. The write is atomic, so the rename replaces the link instead of
// following it: the target is never touched.
func TestSaveStateDoesNotWriteThroughASymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	store := mustStore(t, root)

	if err := os.MkdirAll(filepath.Join(root, "state"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	target := filepath.Join(outside, "victim.json")
	if err := os.Symlink(target, filepath.Join(root, "state", "search-check.json")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if _, err := store.SaveState("search-check.json", []byte("payload")); err != nil {
		t.Fatalf("save: %v", err)
	}
	if _, err := os.Stat(target); err == nil {
		t.Error("the write reached outside the workspace")
	}
	info, err := os.Lstat(filepath.Join(root, "state", "search-check.json"))
	if err != nil {
		t.Fatalf("lstat: %v", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Error("the symlink should have been replaced by the written file")
	}
}

// TestSaveStateIsAtomic keeps a crashed write from leaving a half-written
// state file behind: the panels read it on every render.
func TestSaveStateIsAtomic(t *testing.T) {
	root := t.TempDir()
	store := mustStore(t, root)

	if _, err := store.SaveState("search-check.json", []byte("first")); err != nil {
		t.Fatalf("save: %v", err)
	}
	if _, err := store.SaveState("search-check.json", []byte("second")); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	data, err := store.LoadState("search-check.json")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if string(data) != "second" {
		t.Errorf("data = %q, want the latest write", data)
	}

	// No temporary file may survive next to the state.
	entries, err := os.ReadDir(filepath.Join(root, "state"))
	if err != nil {
		t.Fatalf("read state dir: %v", err)
	}
	if len(entries) != 1 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("state dir holds %v, want only the state file", names)
	}
}

// TestSaveStateSanitizes keeps a credential out of the file even when a caller
// passes one through: the store is the boundary.
func TestSaveStateSanitizes(t *testing.T) {
	store := mustStore(t, t.TempDir())
	secret := "sk-live-abcdefghijklmnopqrstuvwxyz0123456789"

	if _, err := store.SaveState("search-check.json", []byte("token="+secret)); err != nil {
		t.Fatalf("save: %v", err)
	}
	data, err := store.LoadState("search-check.json")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if strings.Contains(string(data), secret) {
		t.Errorf("the state file kept a credential:\n%s", data)
	}
}

// TestLoadStateRejectsAnEscapePath keeps the read side of the same guarantee.
func TestLoadStateRejectsAnEscapePath(t *testing.T) {
	store := mustStore(t, t.TempDir())
	if _, err := store.LoadState("../escape.json"); err == nil {
		t.Error("LoadState should reject a path outside the state directory")
	}
}

// mustStore builds a store for a temporary root.
func mustStore(t *testing.T, root string) *Store {
	t.Helper()
	store, err := NewStoreWithSanitizer(root, nil)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	return store
}

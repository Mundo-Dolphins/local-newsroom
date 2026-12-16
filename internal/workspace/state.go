package workspace

// This file adds workspace-level state to the run store: persisted facts that
// belong to the environment rather than to a single run.
//
// # Why state rather than an artifact
//
// A run artifact answers "what happened during this run?". The last search
// check answers "what is this environment doing right now?", which outlives
// every run and precedes them all. Putting it under <root>/runs/ would make it
// belong to a run that never happened; putting it in memory would make the
// answer disappear when the CLI exited.
//
// So state lives beside the runs:
//
//	<workspace root>/
//	  runs/<run-id>/...
//	  state/<name>
//
// # Guarantees
//
// The state files get exactly the guarantees artifacts get, because they are
// written by the same code path: atomic write through a temporary file in the
// same directory, sanitization by the store's boundary with fail-closed
// semantics (ErrSanitization rather than a partial write), explicit
// permissions independent of the umask, and path re-validation after symlink
// resolution.
//
// The state directory is created lazily, on the first write, so a workspace
// whose owner never uses the feature keeps the layout it has today.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// StateDirName is the directory under the workspace root that holds
// workspace-level state that belongs to no single run.
const StateDirName = "state"

// ErrStateNotFound reports a state file that does not exist. A missing state
// file is a normal condition — the feature has simply not been used yet — so
// callers test for it with errors.Is rather than treating it as a failure.
var ErrStateNotFound = errors.New("workspace state not found")

// maxStateNameLen bounds a state file name.
const maxStateNameLen = 128

// StateDir returns the absolute path of the state directory, without creating
// it.
func (s *Store) StateDir() string {
	return filepath.Join(s.root, StateDirName)
}

// SaveState writes data to <root>/state/<name>, replacing any previous
// content.
//
// The name must be a single file name: no separator, no "." or "..", no
// leading dot. State is addressed by a fixed set of well-known names, and a
// caller-supplied name that could escape the directory would defeat the path
// validation the rest of the store relies on.
//
// The write is atomic and sanitized exactly like an artifact; a payload that
// still contains a secret after sanitization is not written.
func (s *Store) SaveState(name string, data []byte) (string, error) {
	if err := validateStateName(name); err != nil {
		return "", err
	}
	dir := s.StateDir()
	if err := s.assertInsideRoot(dir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return "", fmt.Errorf("creating state directory %s: %w", dir, err)
	}
	if err := os.Chmod(dir, dirPerm); err != nil {
		return "", fmt.Errorf("setting permissions on %s: %w", dir, err)
	}

	full := filepath.Join(dir, name)
	if err := s.assertInsideRoot(full); err != nil {
		return "", err
	}

	sanitized, _, err := s.sanitizeForPersistence(data)
	if err != nil {
		// Fail closed, as for artifacts: the state is not written.
		return "", fmt.Errorf("persisting state %s: %w", name, err)
	}
	if err := atomicWrite(dir, name, sanitized, filePerm); err != nil {
		return "", fmt.Errorf("writing state %s: %w", name, err)
	}
	return filepath.Join(StateDirName, name), nil
}

// LoadState reads <root>/state/<name>.
//
// It returns ErrStateNotFound when the file does not exist, so a caller can
// distinguish "never written" from "unreadable". The joined path is
// re-validated after symlink resolution, as every read in this store is.
func (s *Store) LoadState(name string) ([]byte, error) {
	if err := validateStateName(name); err != nil {
		return nil, err
	}
	dir := s.StateDir()
	if err := s.assertInsideRoot(dir); err != nil {
		return nil, err
	}

	full := filepath.Join(dir, name)
	if err := s.assertInsideRoot(full); err != nil {
		return nil, err
	}
	// #nosec:G304 -- name is validated by validateStateName (a single file
	// name, no traversal) and the joined path is re-validated by
	// assertInsideRoot (symlink-resolved, inside the workspace root) above.
	data, err := os.ReadFile(full)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrStateNotFound, name)
		}
		return nil, fmt.Errorf("reading state %s: %w", name, err)
	}
	return data, nil
}

// validateStateName rejects anything that is not a plain file name.
func validateStateName(name string) error {
	if name == "" {
		return fmt.Errorf("%w: state name is required", ErrStatePath)
	}
	if len(name) > maxStateNameLen {
		return fmt.Errorf("%w: state name is too long (%d > %d)", ErrStatePath, len(name), maxStateNameLen)
	}
	if name != filepath.Base(name) || name == "." || name == ".." || strings.HasPrefix(name, ".") {
		return fmt.Errorf("%w: state name must be a plain file name: %q", ErrStatePath, name)
	}
	if strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, 0) {
		return fmt.Errorf("%w: state name must not contain path separators: %q", ErrStatePath, name)
	}
	return nil
}

package writer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// captureWriter is opt-in. It stores the system prompt, the user prompt and
// the validated artifact of one generation in DOLPHINS_WRITER_INBOX so the
// dolphins-writer project can build fine-tuning examples. It is only called
// after parseAndValidateResponse and validateClaimReferences succeed, so a
// capture never leaks an invalid artifact. Capture failures are never
// propagated: writing must not fail because of the inbox.
func captureWriter(task, system, user string, answer json.RawMessage, model string) error {
	dir := os.Getenv("DOLPHINS_WRITER_INBOX")
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil { // #nosec G703 -- dir is the operator-supplied inbox path (DOLPHINS_WRITER_INBOX), documented as a private absolute path; no user content reaches it.
		return err
	}
	f, err := os.CreateTemp(dir, ".draft-*") // #nosec G703 -- the template is a constant and dir is the operator-supplied inbox path.
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }() // #nosec G703 -- best-effort cleanup; f.Name() is CreateTemp's own file inside the operator-supplied inbox dir.
	err = json.NewEncoder(f).Encode(map[string]any{
		"version": 1, "task": task, "system": system, "user": user,
		"answer": answer, "provider": model,
		"created": time.Now().UTC(),
	})
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), filepath.Join(dir, filepath.Base(f.Name())[1:]+".json")) // #nosec G703 -- both paths are built from the operator-supplied inbox dir; the file name is CreateTemp's own, prefix-stripped.
}

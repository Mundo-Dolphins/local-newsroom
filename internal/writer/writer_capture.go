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
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".draft-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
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
	return os.Rename(f.Name(), filepath.Join(dir, filepath.Base(f.Name())[1:]+".json"))
}

package writer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestCaptureWriter(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOLPHINS_WRITER_INBOX", dir)
	answer := json.RawMessage(`{"artifact_type":"article","body":"hola"}`)
	if err := captureWriter("article", "system prompt", "user prompt", answer, "fake-model"); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("want one capture, got %d (%v)", len(entries), err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	if err := json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	if row["task"] != "article" || row["version"] != float64(1) {
		t.Fatalf("unexpected row: %v", row)
	}
	if _, ok := row["answer"].(map[string]any); !ok {
		t.Fatalf("answer must be a JSON object, got %T", row["answer"])
	}
}

func TestCaptureWriterDisabled(t *testing.T) {
	t.Setenv("DOLPHINS_WRITER_INBOX", "")
	dir := t.TempDir()
	if err := captureWriter("article", "system", "user", json.RawMessage(`{}`), "fake-model"); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("no capture expected, got %d files", len(entries))
	}
}

package webapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
)

// TestInfoOmitsTheSearchCheckWhenNeverRun keeps "never checked" visible as an
// absence: a browser must be able to tell it apart from a failed check without
// inventing a sentinel value.
func TestInfoOmitsTheSearchCheckWhenNeverRun(t *testing.T) {
	svc := baseService()
	srv := newServer(t, svc)

	_, body := get(t, srv, APIVersion+"/info")
	if strings.Contains(string(body), "search_check") {
		t.Errorf("an unchecked workspace should omit the field: %s", body)
	}
}

// TestInfoServesTheRecordedSearchCheck keeps the panel's evidence on the wire:
// the verdict, the backend it covers and when it was verified.
func TestInfoServesTheRecordedSearchCheck(t *testing.T) {
	svc := baseService()
	svc.info.SearchCheck = &app.SearchCheckInfo{
		CheckedAt: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC),
		Provider:  "scrapping-service",
		Status:    "degraded",
		OK:        true,
	}
	srv := newServer(t, svc)

	_, body := get(t, srv, APIVersion+"/info")
	got := decode[InfoResponse](t, body)
	if got.SearchCheck == nil {
		t.Fatalf("search_check is missing: %s", body)
	}
	if got.SearchCheck.CheckedAt != "2026-12-16T12:00:00Z" {
		t.Errorf("checked_at = %q", got.SearchCheck.CheckedAt)
	}
	if got.SearchCheck.Provider != "scrapping-service" {
		t.Errorf("provider = %q", got.SearchCheck.Provider)
	}
	if got.SearchCheck.Status != "degraded" || !got.SearchCheck.OK {
		t.Errorf("check = %+v", got.SearchCheck)
	}
}

// TestSearchCheckResponseCarriesNoCredential is the structural guard for the
// panel: the field set is exactly the documented one, so a key cannot be
// surfaced by the browser without a code change.
func TestSearchCheckResponseCarriesNoCredential(t *testing.T) {
	data, err := json.Marshal(searchCheckResponse(&app.SearchCheckInfo{
		CheckedAt: time.Now(),
		Provider:  "searxng",
		Status:    "ok",
		OK:        true,
	}))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	want := map[string]bool{"checked_at": true, "provider": true, "status": true, "ok": true}
	if len(raw) != len(want) {
		t.Fatalf("fields = %v, want exactly %v", raw, want)
	}
	for k := range raw {
		if !want[k] {
			t.Errorf("unexpected field %q", k)
		}
	}
	for _, bad := range []string{"key", "token", "secret", "password", "authorization"} {
		if strings.Contains(strings.ToLower(string(data)), bad) {
			t.Errorf("the response mentions %q: %s", bad, data)
		}
	}
}

// TestSearchCheckResponseOfNilStaysAbsent keeps the mapping total: a nil input
// must not produce an empty object a browser would render as a passed check.
func TestSearchCheckResponseOfNilStaysAbsent(t *testing.T) {
	if got := searchCheckResponse(nil); got != nil {
		t.Errorf("got %+v, want nil", got)
	}
}

// TestInfoEndpointStillServesTheShell keeps the existing contract intact after
// the new optional field was added.
func TestInfoEndpointStillServesTheShell(t *testing.T) {
	srv := newServer(t, baseService())
	res, body := get(t, srv, APIVersion+"/info")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d (%s)", res.StatusCode, body)
	}
	got := decode[InfoResponse](t, body)
	if got.Workspace != "/tmp/runs" || !got.SearchConfigured {
		t.Errorf("info = %+v", got)
	}
}

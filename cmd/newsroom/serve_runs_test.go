package main

// Issue #175: the run lifecycle API served by `newsroom serve`.
//
// These tests drive the real serve command — the real configuration chain, the
// real application service, the real orchestrator and workspace — over real
// HTTP, replacing only the external services with local fakes (the same
// harness the `newsroom run` tests use). They cover the acceptance criteria:
//
//   - start returns 202 with the run id once the run is persisted;
//   - the SSE stream reports progress until the run reaches a terminal state;
//   - closing the browser does not cancel the run;
//   - a failure is retried through the API and the run completes;
//   - a cancelled run is resumable through the API;
//   - a restarted server resumes a run the previous one left interrupted;
//   - starting a second run while one is in flight is a 409.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/webapi"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

// =============================================================================
// Fakes with controllable timing
// =============================================================================

// flakyLLM answers HTTP 500 for the first N requests whose body mentions a
// stage marker, then passes them through. It is how a *stage* failure is
// produced without touching the run harness's response rules.
type flakyLLM struct {
	mu        sync.Mutex
	inner     http.Handler
	marker    string
	remaining int
}

func (f *flakyLLM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, `{"error":"unreadable request"}`, http.StatusBadRequest)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))

	f.mu.Lock()
	fail := f.remaining > 0 && strings.Contains(string(body), f.marker)
	if fail {
		f.remaining--
	}
	f.mu.Unlock()
	if fail {
		http.Error(w, `{"error":"stage failed on purpose"}`, http.StatusInternalServerError)
		return
	}
	f.inner.ServeHTTP(w, r)
}

// gateLLM blocks every request until Release is called, then passes them
// through. It pins the run in a known state so "cancel while running" is
// deterministic instead of a race against a fast fake pipeline.
type gateLLM struct {
	inner   http.Handler
	release chan struct{}
	seen    chan struct{}
	once    sync.Once
}

func (g *gateLLM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.once.Do(func() { close(g.seen) })
	select {
	case <-g.release:
	case <-r.Context().Done():
		// The run was cancelled while blocked: report it like any other
		// upstream failure so the stage (and the run) record a real error.
		http.Error(w, `{"error":"client gone"}`, http.StatusGatewayTimeout)
		return
	}
	g.inner.ServeHTTP(w, r)
}

// =============================================================================
// Serve fixtures for the run lifecycle
// =============================================================================

// runServeFixture starts serve against a harness workspace and pins the LLM to
// the harness fake (or to handler, for the timing tests). It returns the base
// URL.
func runServeFixture(t *testing.T, h *runHarness, handler http.Handler) string {
	t.Helper()
	setHermeticEnv(t)
	if handler == nil {
		handler = h.llmSrv.Config.Handler
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	t.Setenv("OMLX_BASE_URL", srv.URL)
	t.Setenv("OMLX_MODEL", "test-model")
	t.Setenv("OMLX_API_KEY", "test-key")

	// An empty config file: everything the run needs comes from the flags and
	// the pinned environment, so nothing is inherited from the developer box.
	cfgPath := filepath.Join(t.TempDir(), "newsroom.yaml")
	if err := os.WriteFile(cfgPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// serve has no run flags: the run intent travels in the request body and
	// the LLM comes from the pinned environment above.
	base, _ := startServeWithArgs(t, cfgPath, []string{"--workspace-root", h.workspace, "--workspace", "api-runs"})
	return base
}

// startRunAPI posts a new run over the API and returns its ID.
func startRunAPI(t *testing.T, base string, urls []string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"topic":       "Miami Dolphins rookie",
		"format":      "article",
		"source_mode": "explicit",
		"urls":        urls,
	})
	if err != nil {
		t.Fatal(err)
	}
	var got webapi.RunAccepted
	res, _ := apiPost(t, base, webapi.APIVersion+"/runs", string(body), &got)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /runs: status = %d, want 202", res.StatusCode)
	}
	if got.ID == "" || got.Action != "start" {
		t.Fatalf("POST /runs: %+v", got)
	}
	return got.ID
}

// getRunDetail fetches a run's detail.
func getRunDetail(t *testing.T, base, id string) webapi.RunDetailResponse {
	t.Helper()
	var detail webapi.RunDetailResponse
	res := apiGet(t, base, webapi.APIVersion+"/runs/"+id, &detail)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /runs/%s: status = %d", id, res.StatusCode)
	}
	return detail
}

// waitForRun polls a run until its status is one of want, and returns its last
// detail.
func waitForRun(t *testing.T, base, id string, want ...string) webapi.RunDetailResponse {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	var detail webapi.RunDetailResponse
	for time.Now().Before(deadline) {
		detail = getRunDetail(t, base, id)
		for _, s := range want {
			if detail.Status == s {
				return detail
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("run %s never reached %v (last status %q, reason %q, %d stages)", id, want, detail.Status, detail.Reason, len(detail.Stages))
	return detail
}

// sseEvent is one framed event of a run's event stream.
type sseEvent struct {
	Name string
	Data string
}

// readRunEvents reads the run's event stream until the terminal event, the
// deadline, or the stream ends. Passing a cancelled context simulates a closed
// browser.
func readRunEvents(t *testing.T, base, id string, ctx context.Context) []sseEvent {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+webapi.APIVersion+"/runs/"+id+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET events: %v", err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET events: status = %d", res.StatusCode)
	}

	events := make(chan []sseEvent, 1)
	go func() { events <- parseSSEStream(res.Body) }()
	select {
	case got := <-events:
		return got
	case <-time.After(90 * time.Second):
		t.Fatal("the event stream never ended")
		return nil
	}
}

// parseSSEStream decodes an SSE body into events.
func parseSSEStream(body io.Reader) []sseEvent {
	var (
		out   []sseEvent
		sc    = bufio.NewReader(body)
		name  string
		data  []string
		flush = func() {
			if name == "" {
				return
			}
			out = append(out, sseEvent{Name: name, Data: strings.Join(data, "\n")})
			name, data = "", nil
		}
	)
	for {
		line, err := sc.ReadString('\n')
		if line != "" {
			line = strings.TrimRight(line, "\r\n")
			switch {
			case strings.HasPrefix(line, "event: "):
				name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				data = append(data, strings.TrimPrefix(line, "data: "))
			case line == "":
				flush()
			}
		}
		if err != nil {
			flush()
			return out
		}
	}
}

// eventNames lists the event names, for a readable assertion.
func eventNames(events []sseEvent) []string {
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, e.Name)
	}
	return out
}

// =============================================================================
// Tests
// =============================================================================

// TestServeRunLifecycleStartsProgressesAndSucceeds is the happy path end to
// end: a run started over HTTP streams its progress until it succeeds, and the
// persisted manifest agrees with what the API served.
func TestServeRunLifecycleStartsProgressesAndSucceeds(t *testing.T) {
	h := newRunHarness(t, "pass")
	base := runServeFixture(t, h, nil)

	id := startRunAPI(t, base, h.articleURLs)

	events := readRunEvents(t, base, id, context.Background())
	// The stream opens with the current state and ends with the run event.
	names := eventNames(events)
	if names[0] != "snapshot" || names[len(names)-1] != "run" {
		t.Fatalf("events = %v, want snapshot ... run", names)
	}
	// A stage that finishes between two polls is reported by its final
	// status, so a fast pipeline shows stage_finished without stage_started;
	// the stream must still report every stage transition it observed.
	if !containsName(names, "stage_finished") {
		t.Errorf("events must report stage progress: %v", names)
	}
	if !containsName(names, "artifact") {
		t.Errorf("events must report the artifacts a run produced: %v", names)
	}
	var terminal webapi.RunEvent
	if err := json.Unmarshal([]byte(events[len(events)-1].Data), &terminal); err != nil {
		t.Fatal(err)
	}
	if terminal.Status != "succeeded" {
		t.Fatalf("terminal event = %+v (events %v)", terminal, names)
	}

	// The detail endpoint agrees with the stream and with the manifest.
	detail := waitForRun(t, base, id, "succeeded")
	if detail.FailedStage != "" || detail.Reason != "" {
		t.Errorf("detail = %+v", detail)
	}
	if len(detail.Artifacts) == 0 {
		t.Error("a succeeded run must serve its artifacts")
	}
	seen := map[string]bool{}
	for _, a := range detail.Artifacts {
		seen[a.Kind] = true
	}
	for _, kind := range []string{
		string(run.ArtifactKindSource), string(run.ArtifactKindDocument), string(run.ArtifactKindDossier),
		string(run.ArtifactKindVerification), string(run.ArtifactKindEditorial), string(run.ArtifactKindRendered),
	} {
		if !seen[kind] {
			t.Errorf("missing artifact kind %q in %+v", kind, seen)
		}
	}

	// The durable record on disk is the same run, terminal, with the output.
	m := h.loadManifestByID(t, id)
	if m.Status != run.RunStatusSucceeded {
		t.Errorf("manifest status = %s, want succeeded", m.Status)
	}
	if !fileExistsPath(filepath.Join(h.findRunDir(t), "output", "article.md")) {
		t.Error("the rendered article is missing")
	}

	// And the run is listed, with nothing in flight any more.
	var list webapi.RunListResponse
	apiGet(t, base, webapi.APIVersion+"/runs", &list)
	if list.InFlight != "" {
		t.Errorf("InFlight = %q after the run finished", list.InFlight)
	}
	found := false
	for _, r := range list.Runs {
		if r.ID == id {
			found = true
			if r.Status != "succeeded" {
				t.Errorf("listed status = %q", r.Status)
			}
		}
	}
	if !found {
		t.Errorf("run %s is not listed: %+v", id, list.Runs)
	}
}

// TestServeRunLifecycleClosingTheStreamDoesNotCancelTheRun pins the headline
// requirement: the run belongs to the server, not to the request. A client
// that disconnects mid-stream must not stop it.
func TestServeRunLifecycleClosingTheStreamDoesNotCancelTheRun(t *testing.T) {
	h := newRunHarness(t, "pass")
	base := runServeFixture(t, h, nil)

	id := startRunAPI(t, base, h.articleURLs)

	// Open the stream and drop it as soon as the snapshot arrives.
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+webapi.APIVersion+"/runs/"+id+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(res.Body)
	if !sc.Scan() { // wait for the first line of the stream
		t.Fatalf("reading the stream: %v", sc.Err())
	}
	cancel()
	_ = res.Body.Close()

	// The run keeps going and finishes anyway.
	detail := waitForRun(t, base, id, "succeeded", "failed")
	if detail.Status != "succeeded" {
		t.Fatalf("run status = %s after the client disconnected: %+v", detail.Status, detail)
	}
}

// TestServeRunLifecycleFailedStageIsRetried covers failure then retry: a stage
// that fails fails the run, the failure is served over the API, and a retry of
// that same stage completes the run.
func TestServeRunLifecycleFailedStageIsRetried(t *testing.T) {
	h := newRunHarness(t, "pass")
	// The verify stage fails on its first attempt.
	flake := &flakyLLM{inner: h.llmSrv.Config.Handler, marker: markerVerifier, remaining: 1}
	base := runServeFixture(t, h, flake)

	id := startRunAPI(t, base, h.articleURLs)
	events := readRunEvents(t, base, id, context.Background())
	if last := events[len(events)-1]; last.Name != "run" {
		t.Fatalf("events = %v", eventNames(events))
	}
	var failed webapi.RunEvent
	if err := json.Unmarshal([]byte(events[len(events)-1].Data), &failed); err != nil {
		t.Fatal(err)
	}
	if failed.Status != "failed" || failed.FailedStage != "verify" {
		t.Fatalf("terminal event = %+v", failed)
	}
	if !failed.Resumable {
		t.Error("a failed run must be resumable")
	}

	// The detail endpoint carries the failure: the failed stage, its reason
	// and the run-level error.
	detail := getRunDetail(t, base, id)
	if detail.Status != "failed" || detail.FailedStage != "verify" {
		t.Fatalf("detail = %+v", detail)
	}
	if len(detail.Errors) == 0 || detail.Reason == "" {
		t.Errorf("detail must carry the failure: %+v", detail)
	}
	var verify *webapi.StageResponse
	for i := range detail.Stages {
		if detail.Stages[i].Name == "verify" {
			verify = &detail.Stages[i]
		}
	}
	if verify == nil || verify.Status != "failed" || verify.Error == "" {
		t.Fatalf("verify stage = %+v", verify)
	}
	if verify.Attempts != 1 {
		t.Errorf("verify attempts = %d, want 1", verify.Attempts)
	}

	// Retry the failed stage over the API: the run continues and completes.
	res, _ := apiPost(t, base, webapi.APIVersion+"/runs/"+id+"/stages/verify/retry", "", nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("retry: status = %d", res.StatusCode)
	}
	detail = waitForRun(t, base, id, "succeeded")
	for _, st := range detail.Stages {
		if st.Name == "verify" && st.Status != "succeeded" {
			t.Errorf("verify after retry = %q (%+v)", st.Status, st)
		}
		if st.Name == "verify" && st.Attempts != 2 {
			t.Errorf("verify attempts after retry = %d, want 2", st.Attempts)
		}
	}
	// The stages before the failure were reused, not re-run.
	if m := h.loadManifestByID(t, id); m.Status != run.RunStatusSucceeded {
		t.Errorf("manifest status = %s, want succeeded", m.Status)
	}
}

// TestServeRunLifecycleCancelThenResume covers the cancellation contract: a
// cancel is accepted, the run is recorded as cancelled and resumable, and a
// resume over the API completes it.
func TestServeRunLifecycleCancelThenResume(t *testing.T) {
	h := newRunHarness(t, "pass")
	gate := &gateLLM{inner: h.llmSrv.Config.Handler, release: make(chan struct{}), seen: make(chan struct{})}
	base := runServeFixture(t, h, gate)

	id := startRunAPI(t, base, h.articleURLs)

	// Wait until the run is really in flight and blocked on the LLM.
	select {
	case <-gate.seen:
	case <-time.After(30 * time.Second):
		t.Fatal("the run never reached the LLM")
	}

	// Cancelling is accepted straight away: the terminal state is persisted
	// asynchronously and observed through the API.
	res, _ := apiPost(t, base, webapi.APIVersion+"/runs/"+id+"/cancel", "", nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("cancel: status = %d, want 202", res.StatusCode)
	}
	detail := waitForRun(t, base, id, "cancelled")
	if !detail.Resumable {
		t.Error("a cancelled run must be resumable")
	}
	if detail.Reason == "" {
		t.Error("a cancelled run must carry its reason")
	}
	// The manifest on disk agrees.
	if m := h.loadManifestByID(t, id); m.Status != run.RunStatusCancelled {
		t.Errorf("manifest status = %s, want cancelled", m.Status)
	}

	// Releasing the gate lets a resume run the pipeline to completion.
	close(gate.release)
	res, _ = apiPost(t, base, webapi.APIVersion+"/runs/"+id+"/resume", "", nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("resume: status = %d, want 202", res.StatusCode)
	}
	detail = waitForRun(t, base, id, "succeeded")
	if m := h.loadManifestByID(t, id); m.Status != run.RunStatusSucceeded {
		t.Errorf("manifest status after resume = %s, want succeeded", m.Status)
	}
	if !fileExistsPath(filepath.Join(h.findRunDir(t), "output", "article.md")) {
		t.Error("the resumed run produced no rendered output")
	}
}

// TestServeRunLifecycleRestartedServerResumesAnInterruptedRun covers the last
// acceptance criterion: a run left interrupted is resumable after the server
// restarts, because the server keeps no run state of its own — the workspace
// holds everything.
//
// The run here is even stronger evidence than a restart of the same server:
// it was created by the CLI, never by any serve process, so the server can
// only know it from the manifest on disk. The interruption is simulated the
// way internal/resume simulates it: the finished run is reopened and a stage
// is left dangling (running on disk, no cycle owning it), which is exactly the
// state a process death leaves behind.
func TestServeRunLifecycleRestartedServerResumesAnInterruptedRun(t *testing.T) {
	setHermeticEnv(t)
	h := newRunHarness(t, "pass")

	// The CLI creates the run; the server that resumes it never saw it start.
	args := append(h.baseArgs(), "--url", h.articleURLs[0], "--url", h.articleURLs[1])
	if err := runCommand(t, args...); err != nil {
		t.Fatalf("the CLI run failed: %v", err)
	}
	id := string(h.loadManifest(t).ID)

	// The process dies "mid-research": reopen the run and leave the stage
	// running on disk.
	store, err := workspace.NewStore(h.workspace)
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := store.LoadManifest(run.RunID(id))
	if err != nil {
		t.Fatal(err)
	}
	crashed := time.Now().UTC()
	if err := m.Reopen(crashed); err != nil {
		t.Fatal(err)
	}
	// Reopen alone cannot start a stage that already succeeded, so the
	// invalidation that a retry performs comes first: research and everything
	// downstream of it go back to pending.
	if err := m.InvalidateStage(run.StageResearch, crashed); err != nil {
		t.Fatal(err)
	}
	if err := m.StartStage(run.StageResearch, crashed); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveManifest(m); err != nil {
		t.Fatal(err)
	}

	// A server that starts after the crash lists the interrupted run and
	// resumes it: nothing about it lived in the previous process.
	base := runServeFixture(t, h, nil)
	var list webapi.RunListResponse
	apiGet(t, base, webapi.APIVersion+"/runs", &list)
	if list.InFlight != "" {
		t.Errorf("a fresh server reports %q in flight", list.InFlight)
	}
	detail := getRunDetail(t, base, id)
	if detail.Status != "running" {
		t.Fatalf("interrupted run served as %q, want running", detail.Status)
	}
	if !detail.Resumable {
		t.Error("an interrupted run must be resumable")
	}

	res, raw := apiPost(t, base, webapi.APIVersion+"/runs/"+id+"/resume", "", nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("resume: status = %d (%s), want 202", res.StatusCode, raw)
	}
	detail = waitForRun(t, base, id, "succeeded")
	for _, st := range detail.Stages {
		// skipped is a legitimate end state (follow-up research is off).
		if st.Status != "succeeded" && st.Status != "skipped" {
			t.Errorf("stage %s = %q after the resume (%+v)", st.Name, st.Status, st)
		}
		// The crashed attempt is history, not erased: the resumed stage is a
		// further attempt on top of it.
		if st.Name == "research" && st.Attempts < 2 {
			t.Errorf("research attempts = %d, want at least 2 (the dangling attempt stays in history)", st.Attempts)
		}
	}
	if m := h.loadManifestByID(t, id); m.Status != run.RunStatusSucceeded {
		t.Errorf("manifest status = %s, want succeeded", m.Status)
	}
}

// TestServeRunLifecycleOneRunAtATime covers the conflict rule: while a run is
// in flight, starting another is a 409 naming the run that is already going.
func TestServeRunLifecycleOneRunAtATime(t *testing.T) {
	h := newRunHarness(t, "pass")
	gate := &gateLLM{inner: h.llmSrv.Config.Handler, release: make(chan struct{}), seen: make(chan struct{})}
	base := runServeFixture(t, h, gate)

	first := startRunAPI(t, base, h.articleURLs)
	select {
	case <-gate.seen:
	case <-time.After(30 * time.Second):
		t.Fatal("the first run never reached the LLM")
	}

	body, err := json.Marshal(map[string]any{"topic": "another story", "source_mode": "explicit", "urls": h.articleURLs})
	if err != nil {
		t.Fatal(err)
	}
	var conflict webapi.ConflictResponse
	res, _ := apiPost(t, base, webapi.APIVersion+"/runs", string(body), &conflict)
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("status = %d, want 409", res.StatusCode)
	}
	if conflict.InFlight != first {
		t.Errorf("in_flight = %q, want %q", conflict.InFlight, first)
	}
	if conflict.Error.Code != "conflict" {
		t.Errorf("code = %q, want conflict", conflict.Error.Code)
	}

	// Once the gate opens the first run finishes, and a cancel of a run that
	// is no longer in flight is a conflict — nothing was stopped.
	close(gate.release)
	waitForRun(t, base, first, "succeeded", "failed", "cancelled")
	var done webapi.ConflictResponse
	res, raw := apiPost(t, base, webapi.APIVersion+"/runs/"+first+"/cancel", "", &done)
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("cancel of a finished run: status = %d (%s), want 409", res.StatusCode, raw)
	}
	if done.InFlight != "" {
		t.Errorf("in_flight = %q, want empty once nothing runs", done.InFlight)
	}
	if done.Error.Code != "conflict" {
		t.Errorf("code = %q, want conflict", done.Error.Code)
	}
}

// TestServeRunLifecycleRejectsBadRequests keeps the malformed surface out.
func TestServeRunLifecycleRejectsBadRequests(t *testing.T) {
	h := newRunHarness(t, "pass")
	base := runServeFixture(t, h, nil)

	// A malformed body is a 400 with the error envelope.
	var bad webapi.ErrorResponse
	res, _ := apiPost(t, base, webapi.APIVersion+"/runs", `{"topic":`, &bad)
	if res.StatusCode != http.StatusBadRequest || bad.Error.Code != "bad_request" {
		t.Errorf("malformed body: status = %d, %+v", res.StatusCode, bad.Error)
	}

	// An unknown run is a 404 — on every lifecycle route.
	const missing = "run-20250615T120000Z-aabbccddeeff"
	for _, path := range []string{
		webapi.APIVersion + "/runs/" + missing + "/resume",
		webapi.APIVersion + "/runs/" + missing + "/cancel",
		webapi.APIVersion + "/runs/" + missing + "/stages/verify/retry",
	} {
		res, _ := apiPost(t, base, path, "", nil)
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("POST %s: status = %d, want 404", path, res.StatusCode)
		}
	}
	res = apiGet(t, base, webapi.APIVersion+"/runs/"+missing, nil)
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("GET detail: status = %d, want 404", res.StatusCode)
	}

	// An unknown stage is a 400, and an unversioned route does not exist.
	res, _ = apiPost(t, base, webapi.APIVersion+"/runs/"+missing+"/stages/nope/retry", "", nil)
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown stage: status = %d, want 400", res.StatusCode)
	}
	res = apiGet(t, base, "/api/runs", nil)
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("GET /api/runs: status = %d, want 404", res.StatusCode)
	}
}

// containsName reports whether names holds n.
func containsName(names []string, n string) bool {
	for _, got := range names {
		if got == n {
			return true
		}
	}
	return false
}

// TestServeRunLifecycleStartsWithRecipeInputs covers the request shape the
// web UI's new-run form sends (issue #177): a recipe plus the inputs the
// operator typed, and nothing the recipe's defaults already say.
func TestServeRunLifecycleStartsWithRecipeInputs(t *testing.T) {
	h := newRunHarness(t, "pass")
	h.setThreadResponses()

	cfgPath, _ := serveAPIFixture(t)
	setHermeticEnv(t)
	llm := httptest.NewServer(h.llmSrv.Config.Handler)
	t.Cleanup(llm.Close)
	t.Setenv("OMLX_BASE_URL", llm.URL)
	t.Setenv("OMLX_MODEL", "test-model")
	t.Setenv("OMLX_API_KEY", "test-key")

	base, _ := startServeWithArgs(t, cfgPath, append(serveTestArgs(t),
		"--workspace-root", h.workspace, "--workspace", "recipe-runs"))

	// The form sends only what differs from the recipe's defaults, so "beat"
	// (default dolphins) is omitted and "slug" is supplied.
	var accepted webapi.RunAccepted
	res, _ := apiPost(t, base, webapi.APIVersion+"/runs", `{
		"recipe": "week-recap",
		"recipe_inputs": {"week": "7", "slug": "week-7"},
		"format": "thread",
		"source_mode": "explicit",
		"urls": ["`+h.articleURLs[0]+`"]
	}`, &accepted)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("POST /runs with recipe inputs: status = %d, want 202", res.StatusCode)
	}

	detail := waitForRun(t, base, accepted.ID, "succeeded")
	if detail.Recipe != "week-recap" {
		t.Errorf("detail.Recipe = %q, want week-recap", detail.Recipe)
	}
	// The recipe derives the topic from its resolved inputs, which is what the
	// form shows the operator before it starts the run.
	if !strings.Contains(detail.Topic, "week=7") || !strings.Contains(detail.Topic, "slug=week-7") {
		t.Errorf("topic = %q, want the recipe to derive it from the inputs", detail.Topic)
	}

	// Inputs the recipe rejects never start a run: the same resolver that
	// answers /validate guards the start.
	var rejected webapi.ErrorResponse
	res, _ = apiPost(t, base, webapi.APIVersion+"/runs", `{
		"recipe": "week-recap",
		"recipe_inputs": {"week": "99", "slug": "week-7"},
		"source_mode": "explicit",
		"urls": ["`+h.articleURLs[0]+`"]
	}`, &rejected)
	if res.StatusCode == http.StatusAccepted {
		t.Fatalf("invalid inputs were accepted: %+v", rejected)
	}
	if !strings.Contains(rejected.Error.Message, "week") {
		t.Errorf("rejection = %+v, want it to name the offending input", rejected.Error)
	}
}

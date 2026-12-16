package webapi

// Issue #175: the run lifecycle transport.
//
// These tests drive the handlers against the fake Service: they pin the status
// codes, the envelopes and the event framing. The end-to-end behaviour over a
// real pipeline lives in cmd/newsroom (the fake LLM/search harness).

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/discovery"
	"github.com/Mundo-Dolphins/local-newsroom/internal/workspace"
)

// runService is a fake wired for the lifecycle tests.
func runService() *fakeService {
	return &fakeService{
		startID: "run-20250615T120000Z-aabbccddeeff",
		runDetail: app.RunDetail{
			RunInfo: app.RunInfo{
				ID:     "run-20250615T120000Z-aabbccddeeff",
				Topic:  "Miami Dolphins rookie",
				Status: "running",
			},
			Stages: []app.StageInfo{
				{Name: "fetch", Status: "succeeded", Attempts: 1},
				{Name: "research", Status: "running", Attempts: 1},
			},
			Warnings:  []string{"source alpha was thin"},
			Artifacts: []app.ArtifactInfo{{Kind: "sources", Path: "/tmp/runs/sources/index.json", Size: 12}},
		},
	}
}

// fastServer builds a server whose event stream polls quickly, so a test does
// not wait a second per snapshot.
func fastServer(t *testing.T, svc Service) *httptest.Server {
	t.Helper()
	s := &server{svc: svc, sseInterval: 5 * time.Millisecond}
	mux := http.NewServeMux()
	s.mount(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// TestStartRunReturnsAcceptedWithTheRunID covers "POST /api/v1/runs … returns
// 202 and the run id once the run is claimed and persisted".
func TestStartRunReturnsAcceptedWithTheRunID(t *testing.T) {
	svc := runService()
	srv := newServer(t, svc)

	res, body := post(t, srv, "/api/v1/runs", `{
		"topic": "Miami Dolphins rookie",
		"profile": "mundodolphins/javi",
		"format": "thread",
		"source_mode": "explicit",
		"urls": ["https://example.com/a"],
		"follow_up": true,
		"recipe": "week-recap",
		"recipe_inputs": {"week": "7"}
	}`)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (body %s)", res.StatusCode, body)
	}
	got := decode[RunAccepted](t, body)
	if got.ID != svc.startID {
		t.Errorf("id = %q, want %q", got.ID, svc.startID)
	}
	if got.Action != actionStart {
		t.Errorf("action = %q, want %q", got.Action, actionStart)
	}
	if got.DetailURL != "/api/v1/runs/"+svc.startID || got.EventsURL != "/api/v1/runs/"+svc.startID+"/events" {
		t.Errorf("urls = %+v", got)
	}

	// The intent is passed through untouched: the transport adds no defaults.
	in := svc.startIntent
	if in.Topic != "Miami Dolphins rookie" || in.Profile != "mundodolphins/javi" || in.Format != "thread" {
		t.Errorf("intent = %+v", in)
	}
	if in.SourceMode != "explicit" || len(in.URLs) != 1 || !in.FollowUp {
		t.Errorf("intent = %+v", in)
	}
	if in.Recipe != "week-recap" || in.RecipeInputs["week"] != "7" {
		t.Errorf("intent recipe = %+v", in)
	}
}

// TestStartRunRejectsAMalformedBody keeps a broken request out of the service.
func TestStartRunRejectsAMalformedBody(t *testing.T) {
	svc := runService()
	srv := newServer(t, svc)

	res, body := post(t, srv, "/api/v1/runs", `{"topic":`)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", res.StatusCode, body)
	}
	if svc.startIntent.Topic != "" || svc.startID != "" && svc.startIntent.Recipe != "" {
		t.Errorf("the service must not be called for a malformed body: %+v", svc.startIntent)
	}
	err := decode[ErrorResponse](t, body)
	if err.Error.Code != codeBadRequest {
		t.Errorf("code = %q, want %q", err.Error.Code, codeBadRequest)
	}
}

// TestStartRunConflictsWithTheRunInFlight covers "one run executing at a time;
// a second start returns 409 with the id of the run in flight".
func TestStartRunConflictsWithTheRunInFlight(t *testing.T) {
	svc := runService()
	svc.inFlight = "run-20250615T110000Z-112233445566"
	svc.startErr = &app.InFlightError{RunID: svc.inFlight}
	svc.startID = ""
	srv := newServer(t, svc)

	res, body := post(t, srv, "/api/v1/runs", `{"topic": "another"}`)
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (body %s)", res.StatusCode, body)
	}
	got := decode[ConflictResponse](t, body)
	if got.InFlight != svc.inFlight {
		t.Errorf("in_flight = %q, want %q", got.InFlight, svc.inFlight)
	}
	if got.Error.Code != codeConflict {
		t.Errorf("code = %q, want %q", got.Error.Code, codeConflict)
	}
	if !strings.Contains(got.Error.Message, svc.inFlight) {
		t.Errorf("message must name the run in flight: %q", got.Error.Message)
	}
}

// TestListRunsServesTheRunsAndTheInFlightID covers GET /api/v1/runs.
func TestListRunsServesTheRunsAndTheInFlightID(t *testing.T) {
	svc := runService()
	svc.inFlight = "run-20250615T120000Z-aabbccddeeff"
	svc.runs = []app.RunInfo{{
		ID: "run-20250615T120000Z-aabbccddeeff", Topic: "Dolphins", Status: "running",
		Recipe: "week-recap", Warnings: 2, Artifacts: 3,
		StartedAt: time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC),
	}}
	srv := newServer(t, svc)

	res, body := get(t, srv, "/api/v1/runs")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	got := decode[RunListResponse](t, body)
	if got.InFlight != svc.inFlight || len(got.Runs) != 1 {
		t.Fatalf("response = %+v", got)
	}
	run := got.Runs[0]
	if run.ID != svc.runDetail.ID || run.Status != "running" || run.Recipe != "week-recap" {
		t.Errorf("run = %+v", run)
	}
	if run.Warnings != 2 || run.Artifacts != 3 || run.StartedAt.IsZero() {
		t.Errorf("run counters = %+v", run)
	}
}

// TestRunDetailServesTheFullState covers "GET /api/v1/runs/{id} (stages,
// warnings, errors, artifacts, resumable flag)".
func TestRunDetailServesTheFullState(t *testing.T) {
	svc := runService()
	score := 0.87
	svc.runDetail.Resumable = true
	svc.runDetail.Errors = []string{"verify found an unsupported claim"}
	svc.runDetail.QualityScore = &score
	svc.runDetail.FailedStage = "verify"
	srv := newServer(t, svc)

	res, body := get(t, srv, "/api/v1/runs/"+svc.startID)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	if svc.runID != svc.startID {
		t.Errorf("RunDetail was called with %q", svc.runID)
	}
	got := decode[RunDetailResponse](t, body)
	if got.Status != "running" || !got.Resumable || got.FailedStage != "verify" {
		t.Errorf("detail = %+v", got)
	}
	if len(got.Stages) != 2 || got.Stages[1].Name != "research" || got.Stages[1].Status != "running" {
		t.Errorf("stages = %+v", got.Stages)
	}
	if len(got.Errors) != 1 || len(got.Warnings) != 1 || len(got.Artifacts) != 1 {
		t.Errorf("entries = %+v", got)
	}
	if got.QualityScore == nil || *got.QualityScore != 0.87 {
		t.Errorf("quality score = %v", got.QualityScore)
	}
	if got.Artifacts[0].Kind != "sources" || got.Artifacts[0].Size != 12 {
		t.Errorf("artifact = %+v", got.Artifacts[0])
	}
}

// TestRunDetailRejectsAnUnknownRunID keeps the workspace's own run-ID rule as
// the transport's gate, so a malformed ID never reaches the store.
func TestRunDetailRejectsAnUnknownRunID(t *testing.T) {
	svc := runService()
	srv := newServer(t, svc)

	for _, id := range []string{"nope", "run-", "run-20250615T120000Z-aabbccddeeff%00"} {
		res, body := get(t, srv, "/api/v1/runs/"+id)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("GET /api/v1/runs/%s: status = %d, want 400 (body %s)", id, res.StatusCode, body)
		}
	}
	// A traversal attempt is cleaned by the mux and never routed.
	res, _ := get(t, srv, "/api/v1/runs/run-20250615T120000Z-aabbccddeeff/../../etc/passwd")
	if res.StatusCode != http.StatusNotFound && res.StatusCode != http.StatusBadRequest {
		t.Errorf("traversal: status = %d, want a refusal", res.StatusCode)
	}
	// The last case is redirected/cleaned by the mux before it reaches us,
	// which is also a refusal; the two shape violations must be 400.
	if svc.runID != "" {
		t.Errorf("the service must not be called with an invalid id, got %q", svc.runID)
	}
}

// TestRunDetailReportsAMissingRunAsNotFound covers the 404 of an ID that is
// well formed but unknown.
func TestRunDetailReportsAMissingRunAsNotFound(t *testing.T) {
	svc := runService()
	svc.runErr = notFoundErr("run-20250615T120000Z-aabbccddeeff")
	srv := newServer(t, svc)

	res, body := get(t, srv, "/api/v1/runs/"+svc.startID)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body %s)", res.StatusCode, body)
	}
	got := decode[ErrorResponse](t, body)
	if got.Error.Code != codeNotFound || !strings.Contains(got.Error.Message, "not found") {
		t.Errorf("body = %+v", got)
	}
}

// TestResumeAndRetryAreAccepted covers the two continuing actions.
func TestResumeAndRetryAreAccepted(t *testing.T) {
	svc := runService()
	srv := newServer(t, svc)
	id := svc.startID

	res, body := post(t, srv, "/api/v1/runs/"+id+"/resume", ``)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("resume: status = %d, want 202 (body %s)", res.StatusCode, body)
	}
	if svc.resumed != id {
		t.Errorf("ResumeRun was called with %q", svc.resumed)
	}
	if got := decode[RunAccepted](t, body); got.Action != actionResume || got.ID != id {
		t.Errorf("body = %+v", got)
	}

	res, body = post(t, srv, "/api/v1/runs/"+id+"/stages/verify/retry", ``)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("retry: status = %d, want 202 (body %s)", res.StatusCode, body)
	}
	if svc.retried != id || svc.retriedStg != "verify" {
		t.Errorf("RetryStage was called with %q/%q", svc.retried, svc.retriedStg)
	}
	if got := decode[RunAccepted](t, body); got.Action != actionRetry || got.Stage != "verify" {
		t.Errorf("body = %+v", got)
	}
}

// TestRetryRejectsAnUnknownStage keeps the stage vocabulary at the edge.
func TestRetryRejectsAnUnknownStage(t *testing.T) {
	svc := runService()
	srv := newServer(t, svc)

	res, body := post(t, srv, "/api/v1/runs/"+svc.startID+"/stages/not-a-stage/retry", ``)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", res.StatusCode, body)
	}
	if svc.retried != "" {
		t.Errorf("the service must not be called, got %q", svc.retried)
	}
	if got := decode[ErrorResponse](t, body); got.Error.Code != codeBadRequest {
		t.Errorf("code = %q", got.Error.Code)
	}
}

// TestCancelSignalsTheRunInFlightAndConflictsOtherwise covers the cancel rule:
// the run must be the one in flight, or nothing was cancelled.
func TestCancelSignalsTheRunInFlightAndConflictsOtherwise(t *testing.T) {
	svc := runService()
	id := svc.startID
	srv := newServer(t, svc)

	// Nothing in flight.
	res, body := post(t, srv, "/api/v1/runs/"+id+"/cancel", ``)
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (body %s)", res.StatusCode, body)
	}
	if svc.cancelCalls != 0 {
		t.Error("Cancel must not be called when no run is in flight")
	}
	if got := decode[ConflictResponse](t, body); got.InFlight != "" {
		t.Errorf("in_flight = %q, want empty", got.InFlight)
	}

	// A different run is in flight.
	svc.inFlight = "run-20250615T110000Z-112233445566"
	res, _ = post(t, srv, "/api/v1/runs/"+id+"/cancel", ``)
	if res.StatusCode != http.StatusConflict || svc.cancelCalls != 0 {
		t.Fatalf("status = %d, cancelCalls = %d, want 409/0", res.StatusCode, svc.cancelCalls)
	}

	// This run is the one in flight.
	svc.inFlight = id
	res, body = post(t, srv, "/api/v1/runs/"+id+"/cancel", ``)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (body %s)", res.StatusCode, body)
	}
	if svc.cancelCalls != 1 {
		t.Errorf("Cancel was called %d times, want 1", svc.cancelCalls)
	}
	if got := decode[RunAccepted](t, body); got.Action != actionCancel || got.ID != id {
		t.Errorf("body = %+v", got)
	}
}

// TestCancelReportsAMissingRunAsNotFound keeps a cancel of an unknown run from
// silently succeeding.
func TestCancelReportsAMissingRunAsNotFound(t *testing.T) {
	svc := runService()
	svc.runErr = notFoundErr(svc.startID)
	svc.inFlight = svc.startID
	srv := newServer(t, svc)

	res, _ := post(t, srv, "/api/v1/runs/"+svc.startID+"/cancel", ``)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", res.StatusCode)
	}
	if svc.cancelCalls != 0 {
		t.Error("Cancel must not be called for a run that does not exist")
	}
}

// TestRunsRejectUnsupportedMethods keeps the surface honest.
func TestRunsRejectUnsupportedMethods(t *testing.T) {
	svc := runService()
	srv := newServer(t, svc)

	req, err := http.NewRequest(http.MethodDelete, srv.URL+"/api/v1/runs", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", res.StatusCode)
	}
}

// ---------------------------------------------------------------------------
// The event stream
// ---------------------------------------------------------------------------

// notFoundErr is the error the workspace returns for an unknown run.
func notFoundErr(id string) error {
	return fmt.Errorf("%w: %s", workspace.ErrRunNotFound, id)
}

// readSSE reads the whole SSE stream and returns its events.
func readSSE(t *testing.T, srv *httptest.Server, path string) []sseEvent {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	if cc := res.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}

	done := make(chan []sseEvent, 1)
	go func() { done <- parseSSE(res.Body) }()
	select {
	case events := <-done:
		return events
	case <-time.After(10 * time.Second):
		t.Fatal("the event stream never ended")
		return nil
	}
}

// sseEvent is one framed event.
type sseEvent struct {
	Name string
	Data string
}

func parseSSE(body io.Reader) []sseEvent {
	var (
		out     []sseEvent
		sc      = bufio.NewReader(body)
		name    string
		data    []string
		flushed = func() {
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
				flushed()
			}
		}
		if err != nil {
			flushed()
			return out
		}
	}
}

// eventNames lists the event names, for a readable assertion message.
func eventNames(events []sseEvent) []string {
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, e.Name)
	}
	return out
}

// TestEventStreamReportsProgressThenTheTerminalState covers the SSE contract:
// a snapshot, one event per stage transition, and the terminal event.
func TestEventStreamReportsProgressThenTheTerminalState(t *testing.T) {
	svc := runService()
	id := svc.startID
	// The stream reads this fake in order; the first read is the snapshot
	// event, so snapshots[0] is the state the client connects to.
	svc.snapshots = []app.RunDetail{
		// Baseline: fetch done, research in flight, verify not started.
		{
			RunInfo: app.RunInfo{ID: id, Topic: "Dolphins", Status: "running"},
			Stages: []app.StageInfo{
				{Name: "fetch", Status: "succeeded", Attempts: 1},
				{Name: "research", Status: "running", Attempts: 1},
				{Name: "verify", Status: "pending"},
			},
			Warnings:  []string{"source alpha was thin"},
			Artifacts: []app.ArtifactInfo{{Kind: "sources", Path: "/tmp/runs/sources/index.json"}},
		},
		// Research finished and started verify; a dossier and a warning landed.
		{
			RunInfo: app.RunInfo{ID: id, Topic: "Dolphins", Status: "running"},
			Stages: []app.StageInfo{
				{Name: "fetch", Status: "succeeded", Attempts: 1},
				{Name: "research", Status: "succeeded", Attempts: 1},
				{Name: "verify", Status: "running", Attempts: 1},
			},
			Warnings:  []string{"source alpha was thin", "one claim is unresolved"},
			Artifacts: []app.ArtifactInfo{{Kind: "sources", Path: "/a"}, {Kind: "dossier", Path: "/b"}},
		},
		// Verify failed.
		{
			RunInfo: app.RunInfo{ID: id, Topic: "Dolphins", Status: "running"},
			Stages: []app.StageInfo{
				{Name: "fetch", Status: "succeeded", Attempts: 1},
				{Name: "research", Status: "succeeded", Attempts: 1},
				{Name: "verify", Status: "failed", Attempts: 1, Error: "the model timed out"},
			},
			Errors: []string{"verify failed"},
		},
		// And the run ended.
		{
			RunInfo: app.RunInfo{ID: id, Topic: "Dolphins", Status: "failed"},
			Stages: []app.StageInfo{
				{Name: "fetch", Status: "succeeded"},
				{Name: "research", Status: "succeeded"},
				{Name: "verify", Status: "failed", Error: "the model timed out"},
			},
			Errors:      []string{"verify failed"},
			Reason:      "stage verify failed",
			FailedStage: "verify",
			Resumable:   true,
		},
	}
	srv := fastServer(t, svc)

	events := readSSE(t, srv, "/api/v1/runs/"+id+"/events")
	want := []string{
		eventSnapshot, eventStageFinished, eventStageStarted, eventWarning,
		eventArtifact, eventStageFailed, eventError, eventRun,
	}
	got := eventNames(events)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("events = %v, want %v", got, want)
	}

	// The snapshot carries the state the client would otherwise have to poll.
	snap := decode[RunDetailResponse](t, []byte(events[0].Data))
	if snap.Status != "running" || len(snap.Stages) != 3 {
		t.Errorf("snapshot = %+v", snap)
	}
	// The stage events name the stage and keep the failure reason.
	if fin := decode[StageEvent](t, []byte(events[1].Data)); fin.Stage != "research" || fin.Status != "succeeded" {
		t.Errorf("stage_finished = %+v", fin)
	}
	if start := decode[StageEvent](t, []byte(events[2].Data)); start.Stage != "verify" || start.Status != "" {
		t.Errorf("stage_started = %+v", start)
	}
	if fail := decode[StageEvent](t, []byte(events[5].Data)); fail.Stage != "verify" || fail.Error != "the model timed out" {
		t.Errorf("stage_failed = %+v", fail)
	}
	if w := decode[MessageEvent](t, []byte(events[3].Data)); w.Message != "one claim is unresolved" {
		t.Errorf("warning = %+v", w)
	}
	if art := decode[ArtifactEvent](t, []byte(events[4].Data)); art.Kind != "dossier" || art.Path != "/b" {
		t.Errorf("artifact = %+v", art)
	}
	// The terminal event is the one the UI acts on.
	term := decode[RunEvent](t, []byte(events[7].Data))
	if term.Status != "failed" || term.Reason != "stage verify failed" || term.FailedStage != "verify" || !term.Resumable {
		t.Errorf("terminal = %+v", term)
	}
}

// TestEventStreamOfATerminalRunEndsImmediately means a client that connects
// after the fact is not left hanging.
func TestEventStreamOfATerminalRunEndsImmediately(t *testing.T) {
	svc := runService()
	svc.runDetail.Status = "succeeded"
	svc.runDetail.Resumable = false
	srv := fastServer(t, svc)

	events := readSSE(t, srv, "/api/v1/runs/"+svc.startID+"/events")
	if got := eventNames(events); strings.Join(got, ",") != eventSnapshot+","+eventRun {
		t.Fatalf("events = %v", got)
	}
	if term := decode[RunEvent](t, []byte(events[1].Data)); term.Status != "succeeded" {
		t.Errorf("terminal = %+v", term)
	}
}

// TestEventStreamReportsAMissingRunAsNotFound keeps the stream from opening on
// a run that does not exist.
func TestEventStreamReportsAMissingRunAsNotFound(t *testing.T) {
	svc := runService()
	svc.runErr = notFoundErr(svc.startID)
	srv := fastServer(t, svc)

	res, body := get(t, srv, "/api/v1/runs/"+svc.startID+"/events")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body %s)", res.StatusCode, body)
	}
	if ct := res.Header.Get("Content-Type"); strings.HasPrefix(ct, "text/event-stream") {
		t.Error("a failed lookup must not open an event stream")
	}
}

// TestEventStreamDoesNotCancelTheRun pins the "closing the browser does not
// cancel a run" requirement at the transport: dropping the connection must not
// touch the application service.
func TestEventStreamDoesNotCancelTheRun(t *testing.T) {
	svc := runService()
	svc.inFlight = svc.startID
	srv := fastServer(t, svc)

	res, err := srv.Client().Get(srv.URL + "/api/v1/runs/" + svc.startID + "/events")
	if err != nil {
		t.Fatal(err)
	}
	// Abandon the stream the way a closed tab does.
	_ = res.Body.Close()

	if svc.cancelCalls != 0 {
		t.Errorf("Cancel was called %d times; dropping a stream must never cancel a run", svc.cancelCalls)
	}
	if svc.inFlight != svc.startID {
		t.Error("the run in flight changed")
	}
}

// TestRunDetailNeverServesANilSlice keeps the JSON predictable: a client can
// iterate stages, warnings, errors and artifacts without a nil check.
func TestRunDetailNeverServesANilSlice(t *testing.T) {
	svc := runService()
	svc.runDetail.Stages, svc.runDetail.Warnings = nil, nil
	svc.runDetail.Errors, svc.runDetail.Artifacts = nil, nil
	srv := newServer(t, svc)

	_, body := get(t, srv, "/api/v1/runs/"+svc.startID)
	for _, field := range []string{`"stages": []`, `"warnings": []`, `"errors": []`, `"artifacts": []`} {
		if !strings.Contains(string(body), field) {
			t.Errorf("body lacks %s:\n%s", field, body)
		}
	}
}

// TestRunDetailServesSearchProvenance keeps the run detail's search
// provenance in the payload: a client can show who served a run's discovery
// without opening the artifact.
func TestRunDetailServesSearchProvenance(t *testing.T) {
	svc := runService()
	svc.runDetail.Search = &discovery.SearchProvenance{
		Providers:       []string{"searxng"},
		Attempted:       []string{"scrapping-service", "searxng"},
		Queries:         3,
		FallbackQueries: 1,
		StaleQueries:    1,
		CachedQueries:   1,
		ElapsedMS:       1200,
	}
	srv := newServer(t, svc)

	_, body := get(t, srv, "/api/v1/runs/"+svc.startID)

	// Decode rather than match text: the payload is indented for humans, and
	// the contract is the field, not the whitespace around it.
	var payload struct {
		Search *discovery.SearchProvenance `json:"search_provenance"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decoding the payload: %v", err)
	}
	if payload.Search == nil {
		t.Fatalf("search_provenance is missing:\n%s", body)
	}
	if len(payload.Search.Providers) != 1 || payload.Search.Providers[0] != "searxng" {
		t.Errorf("providers = %v", payload.Search.Providers)
	}
	if payload.Search.FallbackQueries != 1 || payload.Search.StaleQueries != 1 {
		t.Errorf("summary = %+v, want the fallback and the stale query counted", payload.Search)
	}
	if payload.Search.ElapsedMS != 1200 {
		t.Errorf("elapsed_ms = %d", payload.Search.ElapsedMS)
	}
}

// A run that did not search omits the field entirely rather than serving an
// empty object that reads as "search reported nothing".
func TestRunDetailOmitsSearchProvenanceWhenTheRunDidNotSearch(t *testing.T) {
	srv := newServer(t, runService())

	_, body := get(t, srv, "/api/v1/runs/"+runService().startID)
	if strings.Contains(string(body), "search_provenance") {
		t.Errorf("body carries search_provenance for a run that did not search:\n%s", body)
	}
}

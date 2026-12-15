// The Server-Sent Events progress stream of the run lifecycle API
// (issue #175).
//
// The application service exposes no event channel on purpose: it is shared by
// the TUI and the CLI, and a push channel would be a front-end concern. The
// stream here is therefore a *diff of RunDetail snapshots* — the durable
// manifest, re-read on an interval and compared with the previous snapshot —
// which keeps the transport a pure projection and means a client that misses
// the stream loses nothing: GET /api/v1/runs/{id} carries the same state.
package webapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
)

// Event stream tuning.
const (
	// sseInterval is how often the stream re-reads the run's manifest and
	// diffs it against the previous snapshot.
	sseInterval = 500 * time.Millisecond
	// sseHeartbeat is how long an idle stream waits before writing a comment
	// line, so a proxy does not drop a connection that is merely quiet.
	sseHeartbeat = 15 * time.Second
	// sseMaxIdle bounds how long a stream stays open without the run reaching
	// a terminal state: a browser tab left open must not pin a connection
	// forever. The client reconnects and keeps polling.
	sseMaxIdle = 2 * time.Hour
)

// Event names emitted by GET /api/v1/runs/{id}/events.
const (
	eventSnapshot      = "snapshot"
	eventStageStarted  = "stage_started"
	eventStageFinished = "stage_finished"
	eventStageFailed   = "stage_failed"
	eventWarning       = "warning"
	eventError         = "error"
	eventArtifact      = "artifact"
	eventRun           = "run"
)

// ---------------------------------------------------------------------------
// Wire types
// ---------------------------------------------------------------------------

// StageEvent is the data of a stage_started / stage_finished / stage_failed
// event.
type StageEvent struct {
	// Stage is the stage name.
	Stage string `json:"stage"`
	// Status is the stage status the event reports ("", for stage_started).
	Status string `json:"status,omitempty"`
	// Error summarizes the failure (stage_failed only).
	Error string `json:"error,omitempty"`
	// Attempts is the number of recorded attempts.
	Attempts int `json:"attempts"`
}

// MessageEvent is the data of a warning / error event.
type MessageEvent struct {
	// Message is the run-level entry, display-safe by construction.
	Message string `json:"message"`
}

// ArtifactEvent is the data of an artifact event.
type ArtifactEvent struct {
	// Kind classifies the artifact (rendered, sources, dossier, ...).
	Kind string `json:"kind"`
	// Path is the absolute path of the artifact file.
	Path string `json:"path"`
}

// RunEvent is the data of the terminal run event.
type RunEvent struct {
	// Status is the terminal run status (succeeded, failed, cancelled).
	Status string `json:"status"`
	// Reason is the run-level failure or cancellation reason ("" when none).
	Reason string `json:"reason,omitempty"`
	// FailedStage names the stage that stopped a failed run ("" when none).
	FailedStage string `json:"failed_stage,omitempty"`
	// Resumable reports whether a resume would be accepted.
	Resumable bool `json:"resumable"`
}

// ---------------------------------------------------------------------------
// Handler
// ---------------------------------------------------------------------------

// handleRunEvents serves GET /api/v1/runs/{id}/events as Server-Sent Events.
//
// The stream never cancels the run: it ends when the run reaches a terminal
// state, when the client disconnects, or after sseMaxIdle. Disconnecting a
// client is therefore harmless — the run keeps going, which is exactly the
// "closing the browser does not cancel a run" requirement.
func (s *server) handleRunEvents(w http.ResponseWriter, r *http.Request) {
	id, err := runIDParam(r)
	if err != nil {
		writeError(w, err)
		return
	}
	current, err := s.svc.RunDetail(r.Context(), id)
	if err != nil {
		writeError(w, err)
		return
	}
	// The stream bound (issue #180): a server holds a bounded number of
	// streams at once, so a client that opens connections and never reads
	// exhausts nothing. The refusal says when to come back.
	release, ok := s.acquireStream()
	if !ok {
		w.Header().Set("Retry-After", "5")
		writeError(w, &apiError{
			status: http.StatusTooManyRequests,
			code:   codeTooManyRequests,
			err:    fmt.Errorf("this server is already serving %d event streams; reconnect in a few seconds", s.maxStreams()),
		})
		return
	}
	defer release()

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, &apiError{
			status: http.StatusInternalServerError,
			code:   codeInternal,
			err:    fmt.Errorf("this server cannot stream events; poll %s instead", runDetailURL(id)),
		})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
	// Tell intermediate proxies not to buffer the stream.
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// The first event is the state right now, so a client that connects late
	// (or whose previous connection dropped) does not have to poll first.
	d := runDiff{}
	if !emit(w, flusher, eventSnapshot, runDetailResponse(current)) {
		return
	}
	if terminal(current.Status) {
		emitRunTerminal(w, flusher, current)
		return
	}
	// Prime the baseline with the snapshot the client just received, so the
	// first diff reports what happened *after* it.
	d.diff(current)

	watch(s, w, r, flusher, id, &d)
}

// watch polls the run's detail until it reaches a terminal state, the client
// disconnects, or the idle bound is reached, emitting the diff of each
// snapshot.
func watch(s *server, w http.ResponseWriter, r *http.Request, flusher http.Flusher, id string, d *runDiff) {
	interval := s.sseInterval
	if interval <= 0 {
		interval = sseInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	heartbeat := time.NewTicker(sseHeartbeat)
	defer heartbeat.Stop()
	deadline := time.NewTimer(sseMaxIdle)
	defer deadline.Stop()

	for {
		select {
		case <-r.Context().Done():
			// The client went away. The run is unaffected: it belongs to the
			// application service, not to this request.
			return
		case <-deadline.C:
			_, _ = fmt.Fprint(w, ": idle limit reached\n\n")
			flusher.Flush()
			return
		case <-heartbeat.C:
			_, _ = fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
			continue
		case <-ticker.C:
		}

		next, err := s.svc.RunDetail(r.Context(), id)
		if err != nil {
			// A manifest that cannot be read is reported once and ends the
			// stream: the client falls back to polling.
			_ = emit(w, flusher, "stream_error", MessageEvent{Message: err.Error()})
			return
		}
		for _, ev := range d.diff(next) {
			if !emit(w, flusher, ev.name, ev.data) {
				return
			}
		}
		if terminal(next.Status) {
			emitRunTerminal(w, flusher, next)
			return
		}
	}
}

// emitRunTerminal writes the terminal event and closes the stream.
func emitRunTerminal(w http.ResponseWriter, flusher http.Flusher, d app.RunDetail) {
	_ = emit(w, flusher, eventRun, RunEvent{
		Status:      d.Status,
		Reason:      d.Reason,
		FailedStage: d.FailedStage,
		Resumable:   d.Resumable,
	})
}

// ---------------------------------------------------------------------------
// Snapshot diffing
// ---------------------------------------------------------------------------

// streamEvent is one event to write: a name and its JSON data.
type streamEvent struct {
	name string
	data any
}

// runDiff turns two consecutive RunDetail snapshots into the events between
// them. It keeps only the previous snapshot, so a client that reconnects gets
// a fresh snapshot event instead of a replay it cannot reconcile.
type runDiff struct {
	prev      app.RunDetail
	warnings  int
	errs      int
	artifacts int
}

// diff returns the events between the previous snapshot and next. The first
// call establishes the baseline and reports nothing, because the caller has
// already sent a snapshot event carrying the same state.
func (d *runDiff) diff(next app.RunDetail) []streamEvent {
	if d.prev.ID == "" {
		*d = runDiff{
			prev:      next,
			warnings:  len(next.Warnings),
			errs:      len(next.Errors),
			artifacts: len(next.Artifacts),
		}
		return nil
	}

	var out []streamEvent
	out = append(out, stageEvents(d.prev, next)...)
	if len(next.Warnings) > d.warnings {
		for _, msg := range next.Warnings[d.warnings:] {
			out = append(out, streamEvent{name: eventWarning, data: MessageEvent{Message: msg}})
		}
	}
	if len(next.Errors) > d.errs {
		for _, msg := range next.Errors[d.errs:] {
			out = append(out, streamEvent{name: eventError, data: MessageEvent{Message: msg}})
		}
	}
	if len(next.Artifacts) > d.artifacts {
		for _, a := range next.Artifacts[d.artifacts:] {
			out = append(out, streamEvent{name: eventArtifact, data: ArtifactEvent{Kind: a.Kind, Path: a.Path}})
		}
	}
	d.prev, d.warnings, d.errs, d.artifacts = next, len(next.Warnings), len(next.Errors), len(next.Artifacts)
	return out
}

// stageEvents reports one event per stage whose status changed. A stage that
// went straight past a status between two snapshots (a fast stage) is reported
// by its final status, never lost.
func stageEvents(prev, next app.RunDetail) []streamEvent {
	var out []streamEvent
	for i, st := range next.Stages {
		if i >= len(prev.Stages) {
			break
		}
		from, to := prev.Stages[i].Status, st.Status
		if from == to {
			continue
		}
		switch to {
		case string(run.StageStatusRunning):
			out = append(out, streamEvent{name: eventStageStarted, data: StageEvent{
				Stage: st.Name, Attempts: st.Attempts,
			}})
		case string(run.StageStatusFailed):
			out = append(out, streamEvent{name: eventStageFailed, data: StageEvent{
				Stage: st.Name, Status: st.Status, Error: st.Error, Attempts: st.Attempts,
			}})
		default:
			// succeeded, skipped, cancelled: the stage is done.
			out = append(out, streamEvent{name: eventStageFinished, data: StageEvent{
				Stage: st.Name, Status: st.Status, Error: st.Error, Attempts: st.Attempts,
			}})
		}
	}
	return out
}

// terminal reports whether a run status ends the lifecycle.
func terminal(status string) bool {
	switch run.RunStatus(status) {
	case run.RunStatusSucceeded, run.RunStatusFailed, run.RunStatusCancelled:
		return true
	default:
		return false
	}
}

// ---------------------------------------------------------------------------
// SSE framing
// ---------------------------------------------------------------------------

// emit writes one SSE event and flushes it. It reports false when the write
// failed, which means the client is gone.
func emit(w http.ResponseWriter, flusher http.Flusher, name string, data any) bool {
	buf, err := json.Marshal(data)
	if err != nil {
		return false
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, buf); err != nil {
		return false
	}
	flusher.Flush()
	return true
}

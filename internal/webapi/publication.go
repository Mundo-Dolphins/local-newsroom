// The review and publication transport of the web API (issue #179).
//
// Two things a person decides in front of this surface: whether a run's
// output is usable (the review), and whether it may leave the machine
// (publication). Neither decision is made here. This layer only:
//
//   - projects the verdicts the application service and the publication
//     stack already compute (review.Readiness is the same rule the rendered
//     bundle states and the publication gate enforces),
//   - turns an explicit confirmation into the service call that records the
//     approval and starts the cycle.
//
// The rule this file exists to keep: **nothing writes to the network
// without a request that says so explicitly.** GET is a rehearsal — it
// re-runs the dry-run and returns what would be written or posted. Only
// POST …/publication/approve, with `confirm: true` in its body, records an
// approval and starts a cycle. A client that got the two confused publishes
// nothing.
//
// Credentials never appear: the DTOs carry the destination's display facts
// (branch, path, handle, post count) and the receipts it produced, and the
// approval records who said yes and under which method — never a token.
package webapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
)

// MaxApprovalNoteLen bounds the operator's own note. The engine stores it on
// every approval, so an unbounded field would be a way to bloat the run's
// records.
const MaxApprovalNoteLen = 512

// Publication actions reported by PublicationAccepted. They are distinct from
// the run lifecycle actions (actionResume, actionCancel) because they are
// different acts: one authorizes a publication, the other stops a run.
const (
	// actionPubApprove is an accepted approval: a cycle was authorized.
	actionPubApprove = "publication-approve"
	// actionPubResume is an accepted resume of a failed or interrupted cycle.
	actionPubResume = "publication-resume"
	// actionPubCancel is an accepted cancel signal to the in-flight cycle.
	actionPubCancel = "publication-cancel"
	// actionPubReject is a rejected review: the operator withdrew the
	// approval, so nothing is published from it.
	actionPubReject = "publication-reject"
)

// ---------------------------------------------------------------------------
// Service
// ---------------------------------------------------------------------------

// PublicationService is the publication surface the web API needs.
//
// *tuiApp (cmd/newsroom) satisfies it by projecting the same publication
// stack the terminal UI drives: the readiness gate, the editorial preset,
// the digest-bound approvals and the receipts all come from
// internal/publish, internal/publish/presets and the destination packages
// behind them (internal/hugo, internal/gitpub, internal/bluesky). This
// transport adds no publication logic of its own.
type PublicationService interface {
	// PublicationState projects one run's publication picture. With
	// preview, every actionable plan is re-rehearsed first — the dry-run,
	// which has no side effects and is what the confirmation screen shows.
	PublicationState(ctx context.Context, runID string, preview bool) (*PublicationState, error)

	// ApprovePublication records the operator's approval for the run's
	// actionable plans and starts the publication cycle. The note is the
	// operator's own words, recorded on the approval.
	ApprovePublication(ctx context.Context, runID, note string) error

	// RejectPublication records the operator's rejection: every approval
	// the run holds is withdrawn, with the note as the recorded reason, so
	// nothing can be published from it. It never publishes anything.
	RejectPublication(ctx context.Context, runID, note string) error

	// ResumePublication re-runs the failed or interrupted plans under the
	// approvals they already hold.
	ResumePublication(ctx context.Context, runID string) error

	// CancelPublication stops the in-flight cycle; the state stays resumable.
	CancelPublication()

	// PublicationDone is closed when the in-flight cycle ends; nil when no
	// cycle is running.
	PublicationDone() <-chan struct{}

	// PublicationInFlight reports the run whose publication cycle is
	// executing ("" when none).
	PublicationInFlight() string
}

// PublicationState is the read-only projection of one run's publication
// picture: readiness, preset, and one entry per destination plan.
type PublicationState struct {
	// RunID, Topic and RunStatus identify the run under review.
	RunID     string `json:"run_id"`
	Topic     string `json:"topic"`
	RunStatus string `json:"run_status"`

	// Ready is the pre-publication gate verdict and ReadyReason explains a
	// refusal. It is the review's own readiness rule: the gate a publisher
	// must pass and the verdict a reviewer sees cannot diverge.
	Ready       bool   `json:"ready"`
	ReadyReason string `json:"ready_reason,omitempty"`

	// FinalCheck is the run's final factual check verdict and Findings its
	// actionable finding count.
	FinalCheck string `json:"final_check,omitempty"`
	Findings   int    `json:"findings"`

	// PresetName and PresetHash identify the resolved publication preset;
	// NoPresetReason says why there is none.
	PresetName     string `json:"preset_name,omitempty"`
	PresetHash     string `json:"preset_hash,omitempty"`
	NoPresetReason string `json:"no_preset_reason,omitempty"`

	// Approvable drives the approve action and ApproveBlocker explains why
	// it is unavailable.
	Approvable     bool   `json:"approvable"`
	ApproveBlocker string `json:"approve_blocker,omitempty"`

	// Resumable drives the resume action and ResumeBlocker explains why it
	// is unavailable.
	Resumable     bool   `json:"resumable"`
	ResumeBlocker string `json:"resume_blocker,omitempty"`

	// Interrupted reports that the latest cycle ended in an interruption;
	// the state is persisted and resumable.
	Interrupted bool `json:"interrupted"`

	// InFlight is the run whose publication cycle is executing ("" when
	// none): a client shows the cancel action only for it.
	InFlight string `json:"in_flight,omitempty"`

	// Plans is the per-destination plan set, in the preset's canonical
	// order (site before thread).
	Plans []PublicationPlan `json:"plans"`
}

// PublicationPlan is one destination's plan: its persisted state, its latest
// rehearsal, and the cycle's receipts and remediation.
type PublicationPlan struct {
	// PlanID and Status describe the persisted plan ("none" when the run
	// has no plan for the destination yet).
	PlanID string `json:"plan_id"`
	Status string `json:"status"`

	// Kind is the plan's provenance ("new plan", "reused from a previous
	// preview", "already published (idempotent no-op)").
	Kind string `json:"kind,omitempty"`
	// Key is the preset's destination key ("hugo", "bluesky", …).
	Key string `json:"key,omitempty"`
	// Destination is the target's display destination (site URL, handle).
	Destination string `json:"destination,omitempty"`

	// ArtifactPath, ArtifactDigest and ArtifactSize describe the content the
	// plan is bound to. ContentStale means the bytes on disk no longer match
	// that binding, so approving and publishing are both refused until the
	// plan is re-baselined; ContentUnavailable means the file is gone.
	ArtifactPath       string `json:"artifact_path,omitempty"`
	ArtifactDigest     string `json:"artifact_digest,omitempty"`
	ArtifactSize       int64  `json:"artifact_size"`
	ContentStale       bool   `json:"content_stale,omitempty"`
	ContentUnavailable bool   `json:"content_unavailable,omitempty"`

	// Facts are the destination's display-only, non-secret facts (branch,
	// path, post count, site URL, handle, …). Never a credential.
	Facts map[string]string `json:"facts"`

	// Approval is the plan's latest approval and ApprovalEffective the
	// engine's fail-closed verdict that it covers the current content.
	ApprovalBy        string `json:"approval_by,omitempty"`
	ApprovalMethod    string `json:"approval_method,omitempty"`
	ApprovalStatus    string `json:"approval_status,omitempty"`
	ApprovalNote      string `json:"approval_note,omitempty"`
	ApprovalEffective bool   `json:"approval_effective"`

	// Interrupted reports that this plan's last cycle was interrupted;
	// Reason is its terminal reason.
	Interrupted bool   `json:"interrupted,omitempty"`
	Reason      string `json:"reason,omitempty"`

	// Targets are the plan's destinations with their rehearsal, receipt and
	// failure.
	Targets []PublicationTarget `json:"targets"`

	// Warnings and Errors are the engine's redacted diagnostics.
	Warnings []string `json:"warnings"`
	Errors   []string `json:"errors"`

	// Remediation are the manual follow-up steps after a failed cycle.
	Remediation []PublicationRemediation `json:"remediation"`
}

// PublicationTarget is one target of a plan with its latest rehearsal and
// receipt.
type PublicationTarget struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Type        string   `json:"type,omitempty"`
	Provider    string   `json:"provider,omitempty"`
	Destination string   `json:"destination,omitempty"`
	DependsOn   []string `json:"depends_on,omitempty"`

	// Status is the target's persisted state; SkipReason explains a skipped
	// target and Attempts counts its cycles.
	Status     string `json:"status"`
	SkipReason string `json:"skip_reason,omitempty"`
	Attempts   int    `json:"attempts"`

	// PreviewOK is the dry-run outcome: true when the rehearsal passed,
	// false when it was refused, and absent (null) when no rehearsal was
	// possible. PreviewDetails is the rehearsal's own report — the exact
	// files, branch or post texts that would be written — and PreviewIssues
	// are its refusals.
	PreviewOK       *bool             `json:"preview_ok"`
	PreviewDetails  string            `json:"preview_details,omitempty"`
	PreviewMetadata map[string]string `json:"preview_metadata"`
	PreviewIssues   []string          `json:"preview_issues,omitempty"`

	// ReceiptURI and ReceiptRecordID are the publisher's receipt: the commit
	// SHA of the site commit, the AT URI of a posted message. Empty until
	// the target succeeds.
	ReceiptURI      string `json:"receipt_uri,omitempty"`
	ReceiptRecordID string `json:"receipt_record_id,omitempty"`

	// Error is the target's latest failure.
	Error string `json:"error,omitempty"`
}

// PublicationRemediation is one manual step the operator should take after a
// failed or interrupted cycle.
type PublicationRemediation struct {
	Kind     string `json:"kind"`
	TargetID string `json:"target_id,omitempty"`
	Action   string `json:"action"`
	Detail   string `json:"detail,omitempty"`
	URI      string `json:"uri,omitempty"`
	RecordID string `json:"record_id,omitempty"`
}

// PublicationApproveRequest is the body of POST …/publication/approve.
//
// Confirm must be true. It is the explicit, deliberate act that turns a
// rehearsal into an approval and a cycle, and it is a *different* request
// from the dry-run: a client cannot publish by reading.
type PublicationApproveRequest struct {
	// Confirm must be true; anything else is refused.
	Confirm bool `json:"confirm"`
	// Note is the operator's own words, recorded on every approval.
	Note string `json:"note,omitempty"`
}

// PublicationAccepted is the body of an accepted publication action: the run
// it applies to and the URLs a client follows next.
type PublicationAccepted struct {
	ID           string `json:"id"`
	Action       string `json:"action"`
	StateURL     string `json:"state_url"`
	RunDetailURL string `json:"run_detail_url"`
	// InFlight reports whether a cycle is now executing.
	InFlight bool `json:"in_flight"`
}

// ---------------------------------------------------------------------------
// Wire projection: review
// ---------------------------------------------------------------------------

// ReviewResponse is GET /api/v1/runs/{id}/review: the verdict a reviewer
// reads, and the route that serves the bundle behind it.
type ReviewResponse struct {
	ID    string `json:"id"`
	Topic string `json:"topic"`
	// Status is the run's own status.
	Status string `json:"status"`

	// Ready is the readiness verdict and Reason explains it — the exact rule
	// the rendered review bundle states.
	Ready  bool   `json:"ready"`
	Reason string `json:"reason"`

	// FinalCheck is the final factual check verdict, Findings its actionable
	// count and Quality the verification quality score (absent when the
	// stage was not reached).
	FinalCheck string   `json:"final_check,omitempty"`
	Findings   int      `json:"findings"`
	Quality    *float64 `json:"quality,omitempty"`

	// OutputMissing lists rendered outputs that are not on disk; BuildNotes
	// are the bundle's own non-fatal complaints.
	OutputMissing []string `json:"output_missing"`
	BuildNotes    []string `json:"build_notes"`
	Warnings      []string `json:"warnings"`
	Errors        []string `json:"errors"`

	// BundleURL serves review.md through the artifact route (the document
	// itself is never inlined here: one route owns the bundle's bytes);
	// BundleKind is the artifact kind of that route, so a client can build
	// its own links and the SPA's artifact view without parsing a URL;
	// ReviewFile is its run-relative path, empty when the run has no bundle
	// on disk yet.
	BundleURL  string `json:"bundle_url"`
	BundleKind string `json:"bundle_kind,omitempty"`
	ReviewFile string `json:"review_file,omitempty"`
}

// handleRunReview serves GET /api/v1/runs/{id}/review.
func (s *server) handleRunReview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, APIVersion+"/runs/{id}/review")
		return
	}
	id, err := runIDParam(r)
	if err != nil {
		writeError(w, err)
		return
	}
	v, err := s.svc.Review(id)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, reviewResponse(id, v))
}

// reviewResponse projects an app.ReviewVerdict onto the wire type.
func reviewResponse(id string, v app.ReviewVerdict) ReviewResponse {
	return ReviewResponse{
		ID:            v.RunID,
		Topic:         v.Topic,
		Status:        v.Status,
		Ready:         v.Ready,
		Reason:        v.Reason,
		FinalCheck:    v.FinalCheck,
		Findings:      v.Findings,
		Quality:       v.Quality,
		OutputMissing: orEmpty(v.OutputMissing),
		BuildNotes:    orEmpty(v.BuildNotes),
		Warnings:      orEmpty(v.Warnings),
		Errors:        orEmpty(v.Errors),
		BundleURL:     APIVersion + "/runs/" + id + "/artifacts/" + v.BundleKind,
		BundleKind:    v.BundleKind,
		ReviewFile:    v.ReviewFile,
	}
}

// ---------------------------------------------------------------------------
// Handlers: publication
// ---------------------------------------------------------------------------

// handlePublicationState serves GET /api/v1/runs/{id}/publication.
//
// `?preview=1` re-runs the per-target dry-run rehearsal, so the confirmation
// screen shows the exact bytes that would be sent. The rehearsal has no side
// effects: it is the read the confirmation is built from, never the write
// itself.
func (s *server) handlePublicationState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, APIVersion+"/runs/{id}/publication")
		return
	}
	if !s.withPublication(w) {
		return
	}
	id, err := runIDParam(r)
	if err != nil {
		writeError(w, err)
		return
	}
	preview := r.URL.Query().Get("preview") != "" && r.URL.Query().Get("preview") != "0"
	state, err := s.pub.PublicationState(r.Context(), id, preview)
	if err != nil {
		writeError(w, err)
		return
	}
	// Which cycle is running is a session fact the projection cannot know.
	state.InFlight = s.pub.PublicationInFlight()
	normalizePublicationState(state)
	writeJSON(w, http.StatusOK, state)
}

// handlePublicationApprove serves POST /api/v1/runs/{id}/publication/approve.
//
// This is the only route in the API that authorizes an external write, and it
// refuses to act unless the request says so explicitly: no body, an empty
// body, `{"confirm":false}` and a cross-origin form post all stop here.
func (s *server) handlePublicationApprove(w http.ResponseWriter, r *http.Request) {
	id, err := runIDParam(r)
	if err != nil {
		writeError(w, err)
		return
	}
	if !s.withPublication(w) {
		return
	}
	var body PublicationApproveRequest
	if err := decodeJSONBody(r, &body); err != nil {
		writeError(w, asBadRequest(err))
		return
	}
	if !body.Confirm {
		writeError(w, &apiError{
			status: http.StatusBadRequest,
			code:   codeBadRequest,
			err: errors.New(`publishing requires an explicit confirmation: send {"confirm":true} (read the rehearsal at ` +
				APIVersion + "/runs/" + id + `/publication?preview=1 first)`),
		})
		return
	}
	note := strings.TrimSpace(body.Note)
	if len(note) > MaxApprovalNoteLen {
		writeError(w, &apiError{
			status: http.StatusBadRequest,
			code:   codeBadRequest,
			err:    fmt.Errorf("the approval note must be at most %d characters", MaxApprovalNoteLen),
		})
		return
	}
	if err := s.pub.ApprovePublication(runContext(r), id, note); err != nil {
		writeError(w, err)
		return
	}
	s.writePublicationAccepted(w, r, id, actionPubApprove)
}

// handlePublicationResume serves POST /api/v1/runs/{id}/publication/resume.
//
// A resume re-runs the plans that failed or were interrupted *under the
// approvals they already hold*: already-published targets keep their receipts
// and are not published again. It is still an explicit request, and it is
// refused the same way an approval is.
// handlePublicationReject records the operator's rejection: the approvals the
// run holds are withdrawn and nothing is published.
//
// A rejection is not a publish action, but it is still an explicit one — it
// changes the record — so it asks for the same confirmation and the same
// bounded note as an approval.
func (s *server) handlePublicationReject(w http.ResponseWriter, r *http.Request) {
	id, err := runIDParam(r)
	if err != nil {
		writeError(w, err)
		return
	}
	if !s.withPublication(w) {
		return
	}
	var body PublicationApproveRequest
	if err := decodeJSONBody(r, &body); err != nil {
		writeError(w, asBadRequest(err))
		return
	}
	if !body.Confirm {
		writeError(w, &apiError{
			status: http.StatusBadRequest,
			code:   codeBadRequest,
			err:    errors.New(`rejecting a review is an explicit act: send {"confirm":true} with the reason in "note"`),
		})
		return
	}
	note := strings.TrimSpace(body.Note)
	if len(note) > MaxApprovalNoteLen {
		writeError(w, &apiError{
			status: http.StatusBadRequest,
			code:   codeBadRequest,
			err:    fmt.Errorf("the rejection note must be at most %d characters", MaxApprovalNoteLen),
		})
		return
	}
	if err := s.pub.RejectPublication(runContext(r), id, note); err != nil {
		writeError(w, err)
		return
	}
	s.writePublicationAccepted(w, r, id, actionPubReject)
}

func (s *server) handlePublicationResume(w http.ResponseWriter, r *http.Request) {
	id, err := runIDParam(r)
	if err != nil {
		writeError(w, err)
		return
	}
	if !s.withPublication(w) {
		return
	}
	var body PublicationApproveRequest
	if err := decodeJSONBody(r, &body); err != nil {
		writeError(w, asBadRequest(err))
		return
	}
	if !body.Confirm {
		writeError(w, &apiError{
			status: http.StatusBadRequest,
			code:   codeBadRequest,
			err:    errors.New(`resuming a publication is an explicit act: send {"confirm":true}`),
		})
		return
	}
	if err := s.pub.ResumePublication(runContext(r), id); err != nil {
		writeError(w, err)
		return
	}
	s.writePublicationAccepted(w, r, id, actionPubResume)
}

// handlePublicationCancel serves POST /api/v1/runs/{id}/publication/cancel.
//
// Cancelling *signals* the in-flight cycle: the engine records the
// interruption and the state stays resumable. Cancelling a run that is not in
// flight is a conflict, so a client is never told a cancellation happened when
// nothing was stopped.
func (s *server) handlePublicationCancel(w http.ResponseWriter, r *http.Request) {
	id, err := runIDParam(r)
	if err != nil {
		writeError(w, err)
		return
	}
	if !s.withPublication(w) {
		return
	}
	if _, err := s.svc.RunDetail(r.Context(), id); err != nil {
		writeError(w, err)
		return
	}
	inFlight := s.pub.PublicationInFlight()
	if inFlight != id {
		msg := "no publication is in flight"
		if inFlight != "" {
			msg = fmt.Sprintf("run %s is publishing, not %s", inFlight, id)
		}
		writeConflict(w, inFlight, errors.New(msg))
		return
	}
	s.pub.CancelPublication()
	s.writePublicationAccepted(w, r, id, actionPubCancel)
}

// writePublicationAccepted answers an accepted publication action.
func (s *server) writePublicationAccepted(w http.ResponseWriter, _ *http.Request, id, action string) {
	// Whether a cycle is running is read back from the session, not assumed
	// from the request: an approval whose cycle already finished, or an
	// approval refused a moment later, must not be answered with a claim that
	// something is in flight.
	writeJSON(w, http.StatusAccepted, PublicationAccepted{
		ID:           id,
		Action:       action,
		StateURL:     publicationStateURL(id),
		RunDetailURL: runDetailURL(id),
		InFlight:     s.pub.PublicationInFlight() != "",
	})
}

// withPublication reports whether this server has a publication service, and
// answers 501 when it does not.
//
// A server built without one can still show a run and its review; it simply
// cannot publish. Saying so is better than a nil pointer, and better than a
// route that silently does nothing.
func (s *server) withPublication(w http.ResponseWriter) bool {
	if s.pub != nil {
		return true
	}
	writeError(w, &apiError{
		status: http.StatusNotImplemented,
		code:   codeNotAvailable,
		err:    errors.New("this server has no publication service configured"),
	})
	return false
}

// publicationStateURL is the route a client re-reads to see the outcome.
func publicationStateURL(id string) string { return APIVersion + "/runs/" + id + "/publication" }

// ---------------------------------------------------------------------------
// Wire projection: publication
// ---------------------------------------------------------------------------

// normalizePublicationState guarantees the client can iterate every list
// without a nil check, so a view never has to tell "no plans" from "no
// plans yet".
func normalizePublicationState(state *PublicationState) {
	plans := state.Plans
	state.Plans = make([]PublicationPlan, 0, len(plans))
	for _, plan := range plans {
		out := PublicationPlan{
			PlanID:             plan.PlanID,
			Status:             plan.Status,
			Kind:               plan.Kind,
			Key:                plan.Key,
			Destination:        plan.Destination,
			ArtifactPath:       plan.ArtifactPath,
			ArtifactDigest:     plan.ArtifactDigest,
			ArtifactSize:       plan.ArtifactSize,
			ContentStale:       plan.ContentStale,
			ContentUnavailable: plan.ContentUnavailable,
			Facts:              redactedFacts(plan.Facts),
			ApprovalBy:         plan.ApprovalBy,
			ApprovalMethod:     plan.ApprovalMethod,
			ApprovalStatus:     plan.ApprovalStatus,
			ApprovalNote:       plan.ApprovalNote,
			ApprovalEffective:  plan.ApprovalEffective,
			Interrupted:        plan.Interrupted,
			Reason:             plan.Reason,
			Warnings:           orEmpty(plan.Warnings),
			Errors:             orEmpty(plan.Errors),
		}
		out.Facts = factsOrEmpty(plan.Facts)
		out.Targets = make([]PublicationTarget, 0, len(plan.Targets))
		for _, target := range plan.Targets {
			out.Targets = append(out.Targets, PublicationTarget{
				ID:              target.ID,
				Name:            target.Name,
				Type:            target.Type,
				Provider:        target.Provider,
				Destination:     target.Destination,
				DependsOn:       orEmpty(target.DependsOn),
				Status:          target.Status,
				SkipReason:      target.SkipReason,
				Attempts:        target.Attempts,
				PreviewOK:       target.PreviewOK,
				PreviewDetails:  target.PreviewDetails,
				PreviewMetadata: redactedFacts(target.PreviewMetadata),
				PreviewIssues:   orEmpty(target.PreviewIssues),
				ReceiptURI:      target.ReceiptURI,
				ReceiptRecordID: target.ReceiptRecordID,
				Error:           target.Error,
			})
		}
		if plan.Remediation == nil {
			out.Remediation = []PublicationRemediation{}
		} else {
			out.Remediation = plan.Remediation
		}
		state.Plans = append(state.Plans, out)
	}
}

// factsOrEmpty never returns a nil map, so a client can read a fact without a
// presence check.
func factsOrEmpty(in map[string]string) map[string]string {
	if in == nil {
		return map[string]string{}
	}
	return in
}

// redactedFacts copies a display-fact map through the redaction boundary.
//
// The engine redacts what it records, and these facts are display-only by
// construction — but a fact is a *string from configuration* (a site URL, a
// handle, a branch), and a URL can carry credentials. Passing them here costs
// nothing, is idempotent on already-redacted text, and makes the guarantee of
// the transport local instead of inherited.
func redactedFacts(in map[string]string) map[string]string {
	if in == nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = run.RedactSecrets(v)
	}
	return out
}

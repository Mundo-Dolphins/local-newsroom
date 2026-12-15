// The review and publication transport (issue #179).
//
// Two things these tests insist on:
//
//  1. the review verdict is *projected*, not recomputed here — the transport
//     must answer exactly what the application service said, including the
//     route to the bundle;
//  2. **nothing publishes without an explicit confirmation request**. Every
//     route that can authorize an external write refuses an empty body, a
//     `confirm:false` body, and a request whose confirmation field is missing
//     entirely — and a server with no publication service answers 501 rather
//     than quietly doing nothing.
package webapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/publication"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
)

// ---------------------------------------------------------------------------
// Fakes
// ---------------------------------------------------------------------------

// fakePublication records the actions the handlers asked for, so a test can
// assert that a refusal really did nothing.
type fakePublication struct {
	state      *PublicationState
	stateErr   error
	approvals  []string
	rejects    []string
	resumes    []string
	cancels    int
	preview    bool
	lastNote   string
	rejectNote string
	inFlight   string
	approveErr error
	rejectErr  error
	resumeErr  error

	// svc is the run service the cancel route checks first.
	svc Service
}

func (f *fakePublication) PublicationState(_ context.Context, runID string, preview bool) (*PublicationState, error) {
	f.preview = preview
	if f.stateErr != nil {
		return nil, f.stateErr
	}
	if f.state != nil {
		f.state.RunID = runID
	}
	return f.state, nil
}

func (f *fakePublication) ApprovePublication(_ context.Context, runID, note string) error {
	f.approvals = append(f.approvals, runID)
	f.lastNote = note
	return f.approveErr
}

func (f *fakePublication) RejectPublication(_ context.Context, runID, note string) error {
	f.rejects = append(f.rejects, runID)
	f.rejectNote = note
	return f.rejectErr
}

func (f *fakePublication) ResumePublication(_ context.Context, runID string) error {
	f.resumes = append(f.resumes, runID)
	return f.resumeErr
}

func (f *fakePublication) CancelPublication()               { f.cancels++ }
func (f *fakePublication) PublicationDone() <-chan struct{} { return nil }
func (f *fakePublication) PublicationInFlight() string      { return f.inFlight }

// newPubServer builds a server with a publication service.
func newPubServer(t *testing.T, svc Service, pub PublicationService) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(HandlerWith(svc, pub))
	t.Cleanup(srv.Close)
	return srv
}

// pubFixture is a run service and publication service with one ready run.
func pubFixture(t *testing.T) (*fakeService, *fakePublication) {
	t.Helper()
	svc := baseService()
	svc.runDetail = app.RunDetail{ID: "run-1", Status: string(run.RunStatusSucceeded), Topic: "Dolphins"}
	pub := &fakePublication{svc: svc, inFlight: ""}
	pub.state = &PublicationState{
		RunID:      "run-1",
		Topic:      "Dolphins",
		RunStatus:  string(run.RunStatusSucceeded),
		Ready:      true,
		Approvable: true,
		Plans: []PublicationPlan{{
			PlanID:      "p1",
			Status:      string(publication.StatusPlanned),
			Key:         "hugo",
			Destination: "https://example.test",
			Facts:       map[string]string{"branch": "pages"},
		}},
	}
	return svc, pub
}

// ---------------------------------------------------------------------------
// Review
// ---------------------------------------------------------------------------

// TestReviewVerdictProjectsTheServiceVerdict: the transport answers what the
// application service said, and points at the artifact route for the bundle
// instead of inlining the document.
func TestReviewVerdictProjectsTheServiceVerdict(t *testing.T) {
	svc := baseService()
	quality := 0.82
	svc.review = app.ReviewVerdict{
		RunID: "run-1", Topic: "Dolphins", Status: string(run.RunStatusSucceeded),
		Ready: true, Reason: "ready for publication",
		BundleKind: "review",
		FinalCheck: "pass", Findings: 2, Quality: &quality,
		OutputMissing: []string{"output/article.md"},
		BuildNotes:    []string{"sources index absent"},
		Warnings:      []string{"w: low quality"},
		Errors:        []string{"e: boom"},
		ReviewFile:    "review.md",
	}
	srv := newServer(t, svc)

	res, body := get(t, srv, "/api/v1/runs/run-1/review")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", res.StatusCode, body)
	}
	got := decode[ReviewResponse](t, body)
	if svc.reviewID != "run-1" || svc.reviewCall != 1 {
		t.Errorf("service asked for %q (%d calls), want r1 (1)", svc.reviewID, svc.reviewCall)
	}
	if !got.Ready || got.Reason != "ready for publication" || got.Status != string(run.RunStatusSucceeded) {
		t.Errorf("verdict not projected: %+v", got)
	}
	if got.Quality == nil || *got.Quality != 0.82 {
		t.Errorf("quality = %v, want 0.82", got.Quality)
	}
	// The bundle is served by the artifact route: one route owns its bytes.
	if got.BundleURL != "/api/v1/runs/run-1/artifacts/review" {
		t.Errorf("bundle_url = %q", got.BundleURL)
	}
	if len(got.OutputMissing) != 1 || len(got.BuildNotes) != 1 || len(got.Warnings) != 1 || len(got.Errors) != 1 {
		t.Errorf("verdict details not projected: %+v", got)
	}
}

// TestReviewVerdictNotFound surfaces the service's refusal as a 404 and never
// invents a verdict for a run that does not exist.
func TestReviewVerdictNotFound(t *testing.T) {
	svc := baseService()
	svc.reviewErr = notFoundErr("run-nope")
	srv := newServer(t, svc)

	res, body := get(t, srv, "/api/v1/runs/run-nope/review")
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (%s)", res.StatusCode, body)
	}
	if got := decode[ErrorResponse](t, body).Error.Code; got != codeNotFound {
		t.Errorf("error code = %q, want %q", got, codeNotFound)
	}
}

// TestReviewRejectsAWrongMethodAndABadID keeps the route read-only and its id
// validated before anything reaches the service.
func TestReviewRejectsAWrongMethodAndABadID(t *testing.T) {
	svc := baseService()
	srv := newServer(t, svc)

	res, _ := post(t, srv, "/api/v1/runs/run-1/review", "{}")
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST status = %d, want 405", res.StatusCode)
	}
	res, _ = get(t, srv, "/api/v1/runs/run-has%20spaces/review")
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("bad id status = %d, want 400", res.StatusCode)
	}
	if svc.reviewCall != 0 {
		t.Errorf("service called %d times, want 0", svc.reviewCall)
	}
}

// ---------------------------------------------------------------------------
// Publication: the dry-run is a read
// ---------------------------------------------------------------------------

// TestPublicationStateIsAReadOnlyRehearsal: `?preview=1` is the dry-run, and
// it asks the service for a rehearsal without touching the network.
func TestPublicationStateIsAReadOnlyRehearsal(t *testing.T) {
	svc, pub := pubFixture(t)
	srv := newPubServer(t, svc, pub)

	res, body := get(t, srv, "/api/v1/runs/run-1/publication?preview=1")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", res.StatusCode, body)
	}
	if !pub.preview {
		t.Error("the rehearsal did not ask for a preview")
	}
	if len(pub.approvals) != 0 || pub.cancels != 0 || len(pub.resumes) != 0 {
		t.Error("reading the state must not authorize anything")
	}
	got := decode[PublicationState](t, body)
	if !got.Ready || !got.Approvable {
		t.Errorf("state not projected: %+v", got)
	}
	if len(got.Plans) != 1 || got.Plans[0].Facts["branch"] != "pages" {
		t.Errorf("plans not projected: %+v", got.Plans)
	}
	if got.InFlight != "" {
		t.Errorf("in_flight = %q, want empty", got.InFlight)
	}
}

// TestPublicationStateWithoutPreviewIsAPureRead keeps the default GET free of
// side effects: no rehearsal, no plan creation.
func TestPublicationStateWithoutPreviewIsAPureRead(t *testing.T) {
	svc, pub := pubFixture(t)
	srv := newPubServer(t, svc, pub)

	if _, body := get(t, srv, "/api/v1/runs/run-1/publication"); body == nil {
		t.Fatal("no body")
	}
	if pub.preview {
		t.Error("a plain GET must not rehearse")
	}
}

// TestPublicationStateCarriesTheInFlightSessionFact reports the cycle the
// session is running, which the projection cannot know.
func TestPublicationStateCarriesTheInFlightSessionFact(t *testing.T) {
	svc, pub := pubFixture(t)
	pub.inFlight = "run-1"
	srv := newPubServer(t, svc, pub)

	_, body := get(t, srv, "/api/v1/runs/run-1/publication")
	if got := decode[PublicationState](t, body); got.InFlight != "run-1" {
		t.Errorf("in_flight = %q, want r1", got.InFlight)
	}
}

// TestPublicationStateNilListsAreEmpty guarantees a client can iterate every
// list without a nil check.
func TestPublicationStateNilListsAreEmpty(t *testing.T) {
	svc, pub := pubFixture(t)
	pub.state = &PublicationState{RunID: "run-1", Plans: []PublicationPlan{{PlanID: "p1", Status: "new"}}}
	srv := newPubServer(t, svc, pub)

	_, body := get(t, srv, "/api/v1/runs/run-1/publication")
	got := decode[PublicationState](t, body)
	if got.Plans[0].Warnings == nil || got.Plans[0].Errors == nil || got.Plans[0].Targets == nil || got.Plans[0].Remediation == nil {
		t.Fatalf("nil lists were served: %+v", got.Plans[0])
	}
	if got.Plans[0].Facts == nil {
		t.Error("facts should be an empty object, not null")
	}
}

// ---------------------------------------------------------------------------
// Publication: nothing writes without an explicit confirmation
// ---------------------------------------------------------------------------

// TestApprovalRequiresAnExplicitConfirmation is the safety property of this
// ticket: the routes that authorize an external write refuse every request
// that is not a deliberate confirmation.
func TestApprovalRequiresAnExplicitConfirmation(t *testing.T) {
	for _, body := range []string{"", "{}", `{"confirm":false}`, `{"confirm":false,"note":"yes"}`, `{"note":"just a note"}`} {
		svc, pub := pubFixture(t)
		srv := newPubServer(t, svc, pub)

		res, resp := post(t, srv, "/api/v1/runs/run-1/publication/approve", body)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("body %q: status = %d, want 400 (%s)", body, res.StatusCode, resp)
			continue
		}
		if len(pub.approvals) != 0 {
			t.Errorf("body %q: the approval went through without a confirmation", body)
		}
		if got := decode[ErrorResponse](t, resp).Error.Code; got != codeBadRequest {
			t.Errorf("body %q: code = %q, want %q", body, got, codeBadRequest)
		}
	}
}

// TestResumeRequiresAnExplicitConfirmation applies the same rule to the resume
// route, which also triggers an external write.
func TestResumeRequiresAnExplicitConfirmation(t *testing.T) {
	svc, pub := pubFixture(t)
	srv := newPubServer(t, svc, pub)

	res, _ := post(t, srv, "/api/v1/runs/run-1/publication/resume", `{"confirm":false}`)
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", res.StatusCode)
	}
	if len(pub.resumes) != 0 {
		t.Error("the resume went through without a confirmation")
	}
}

// TestApprovalRecordsTheConfirmationAndTheNote: an explicit confirmation with
// the operator's own words reaches the service intact.
func TestApprovalRecordsTheConfirmationAndTheNote(t *testing.T) {
	svc, pub := pubFixture(t)
	srv := newPubServer(t, svc, pub)

	res, body := post(t, srv, "/api/v1/runs/run-1/publication/approve", `{"confirm":true,"note":"ship it"}`)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (%s)", res.StatusCode, body)
	}
	if len(pub.approvals) != 1 || pub.approvals[0] != "run-1" {
		t.Fatalf("approvals = %v, want [r1]", pub.approvals)
	}
	if pub.lastNote != "ship it" {
		t.Errorf("note = %q, want %q", pub.lastNote, "ship it")
	}
	got := decode[PublicationAccepted](t, body)
	if got.Action != actionPubApprove || got.StateURL != "/api/v1/runs/run-1/publication" {
		t.Errorf("accepted payload = %+v", got)
	}
}

// TestApprovalRefusesAnOverlongNote bounds the field the engine stores on
// every approval.
func TestApprovalRefusesAnOverlongNote(t *testing.T) {
	svc, pub := pubFixture(t)
	srv := newPubServer(t, svc, pub)

	body := `{"confirm":true,"note":"` + strings.Repeat("x", MaxApprovalNoteLen+1) + `"}`
	res, _ := post(t, srv, "/api/v1/runs/run-1/publication/approve", body)
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", res.StatusCode)
	}
	if len(pub.approvals) != 0 {
		t.Error("the approval went through with an overlong note")
	}
}

// TestApprovalSurfacesTheServicesRefusal reports a blocked publication as the
// service's own error, and never claims a cycle started.
func TestApprovalSurfacesTheServicesRefusal(t *testing.T) {
	svc, pub := pubFixture(t)
	pub.approveErr = errors.New("run run-1 is not ready for publication: final check missing")
	srv := newPubServer(t, svc, pub)

	res, body := post(t, srv, "/api/v1/runs/run-1/publication/approve", `{"confirm":true}`)
	if res.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (%s)", res.StatusCode, body)
	}
	if !strings.Contains(string(body), "not ready for publication") {
		t.Errorf("body = %s, want the service's reason", body)
	}
}

// TestApprovalWithNoPublicationServiceIsNotAvailable: a server that cannot
// publish says so; it does not silently accept an approval.
func TestApprovalWithNoPublicationServiceIsNotAvailable(t *testing.T) {
	svc := baseService()
	srv := newServer(t, svc)

	for _, path := range []string{
		"/api/v1/runs/run-1/publication",
		"/api/v1/runs/run-1/publication/approve",
		"/api/v1/runs/run-1/publication/resume",
	} {
		var res *http.Response
		if strings.HasSuffix(path, "approve") || strings.HasSuffix(path, "resume") {
			res, _ = post(t, srv, path, `{"confirm":true}`)
		} else {
			res, _ = get(t, srv, path)
		}
		if res.StatusCode != http.StatusNotImplemented {
			t.Errorf("%s: status = %d, want 501", path, res.StatusCode)
		}
	}
}

// TestCancelSignalsOnlyTheInFlightCycle: cancelling stops the cycle that is
// actually running and conflicts for every other run.
func TestCancelSignalsOnlyTheInFlightCycle(t *testing.T) {
	svc, pub := pubFixture(t)
	srv := newPubServer(t, svc, pub)

	// Nothing in flight: a conflict, not a silent success.
	res, _ := post(t, srv, "/api/v1/runs/run-1/publication/cancel", `{}`)
	if res.StatusCode != http.StatusConflict {
		t.Errorf("status with no cycle = %d, want 409", res.StatusCode)
	}
	if pub.cancels != 0 {
		t.Error("a cancel went through with nothing in flight")
	}

	// Another run publishing: still a conflict.
	pub.inFlight = "run-2"
	res, _ = post(t, srv, "/api/v1/runs/run-1/publication/cancel", `{}`)
	if res.StatusCode != http.StatusConflict {
		t.Errorf("status with another run in flight = %d, want 409", res.StatusCode)
	}

	// The run that is publishing: cancelled.
	pub.inFlight = "run-1"
	res, body := post(t, srv, "/api/v1/runs/run-1/publication/cancel", `{}`)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (%s)", res.StatusCode, body)
	}
	if pub.cancels != 1 {
		t.Errorf("cancels = %d, want 1", pub.cancels)
	}
}

// TestResumeAndCancelValidateTheRunID keeps malformed ids out of the service.
func TestResumeAndCancelValidateTheRunID(t *testing.T) {
	svc, pub := pubFixture(t)
	srv := newPubServer(t, svc, pub)

	res, _ := post(t, srv, "/api/v1/runs/not%20a%20run/publication/resume", `{"confirm":true}`)
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("resume status = %d, want 400", res.StatusCode)
	}
	// A traversal id never reaches the service: the router cleans it away,
	// or the id validator refuses it. Either is the property we want.
	res, _ = post(t, srv, "/api/v1/runs/run-has%20spaces/publication/cancel", `{}`)
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("cancel status = %d, want 400", res.StatusCode)
	}
	if len(pub.resumes) != 0 || pub.cancels != 0 {
		t.Error("the service was called with a malformed id")
	}
}

// TestPublicationRoutesRejectGetOnWrites and friends: the shape of every
// publication route is enforced.
func TestPublicationRoutesRejectWrongMethods(t *testing.T) {
	svc, pub := pubFixture(t)
	srv := newPubServer(t, svc, pub)

	res, _ := get(t, srv, "/api/v1/runs/run-1/publication/approve")
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET approve status = %d, want 405", res.StatusCode)
	}
	if res, _ = post(t, srv, "/api/v1/runs/run-1/publication", `{"confirm":true}`); res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST state status = %d, want 405", res.StatusCode)
	}
	if len(pub.approvals) != 0 {
		t.Error("a GET on the approve route authorized a publication")
	}
}

// TestPublicationAnswersAreVersionedEnvelopeOnly keeps the error contract: the
// failure body is the same envelope as every other route.
func TestPublicationAnswersAreVersionedEnvelopeOnly(t *testing.T) {
	svc, pub := pubFixture(t)
	pub.stateErr = notFoundErr("run-nope")
	srv := newPubServer(t, svc, pub)

	_, body := get(t, srv, "/api/v1/runs/run-1/publication")
	got := decode[ErrorResponse](t, body)
	if got.Error.Code != codeNotFound || !strings.HasPrefix(string(body), "{") {
		t.Fatalf("error envelope = %s", body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decoding %s: %v", body, err)
	}
	if len(raw) != 1 {
		t.Errorf("error body has %d keys, want only \"error\": %s", len(raw), body)
	}
}

// ---------------------------------------------------------------------------
// Rejection
// ---------------------------------------------------------------------------

// TestRejectionIsAnExplicitAct: rejecting withdraws an approval, so it is
// confirmed like every other act that changes the record — and it never
// approves anything.
func TestRejectionIsAnExplicitAct(t *testing.T) {
	for _, body := range []string{"", "{}", `{"confirm":false}`, `{"note":"no"}`} {
		svc, pub := pubFixture(t)
		srv := newPubServer(t, svc, pub)

		res, resp := post(t, srv, "/api/v1/runs/run-1/publication/reject", body)
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("body %q: status = %d, want 400 (%s)", body, res.StatusCode, resp)
			continue
		}
		if len(pub.rejects) != 0 {
			t.Errorf("body %q: the rejection went through without a confirmation", body)
		}
		if got := decode[ErrorResponse](t, resp).Error.Code; got != codeBadRequest {
			t.Errorf("body %q: code = %q, want %q", body, got, codeBadRequest)
		}
	}
}

// TestRejectionRecordsTheNote: the operator's words are what the approval
// record ends up saying, bounded like an approval note.
func TestRejectionRecordsTheNote(t *testing.T) {
	svc, pub := pubFixture(t)
	srv := newPubServer(t, svc, pub)

	res, resp := post(t, srv, "/api/v1/runs/run-1/publication/reject",
		`{"confirm":true,"note":"the second paragraph is unsourced"}`)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (%s)", res.StatusCode, resp)
	}
	if len(pub.rejects) != 1 || pub.rejects[0] != "run-1" {
		t.Errorf("rejections = %v, want run-1", pub.rejects)
	}
	if pub.rejectNote != "the second paragraph is unsourced" {
		t.Errorf("note = %q", pub.rejectNote)
	}
	if len(pub.approvals) != 0 {
		t.Error("rejecting also approved something")
	}
	got := decode[PublicationAccepted](t, resp)
	if got.Action != actionPubReject {
		t.Errorf("action = %q, want %q", got.Action, actionPubReject)
	}
	if got.InFlight {
		t.Error("a rejection started a publication cycle")
	}

	// An overlong note is refused before it reaches the record.
	svc2, pub2 := pubFixture(t)
	srv2 := newPubServer(t, svc2, pub2)
	long := `{"confirm":true,"note":"` + strings.Repeat("x", MaxApprovalNoteLen+1) + `"}`
	res, _ = post(t, srv2, "/api/v1/runs/run-1/publication/reject", long)
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("overlong note: status = %d, want 400", res.StatusCode)
	}
	if len(pub2.rejects) != 0 {
		t.Error("an overlong note was recorded")
	}
}

// TestRejectionSurfacesTheServicesRefusal: a run with nothing to withdraw is
// the service's answer, not a 200.
func TestRejectionSurfacesTheServicesRefusal(t *testing.T) {
	svc, pub := pubFixture(t)
	pub.rejectErr = errors.New(`run "run-1" has no approval to withdraw`)
	srv := newPubServer(t, svc, pub)

	res, resp := post(t, srv, "/api/v1/runs/run-1/publication/reject", `{"confirm":true}`)
	if res.StatusCode != http.StatusInternalServerError {
		t.Errorf("status = %d, want the service's error", res.StatusCode)
	}
	if !strings.Contains(string(resp), "no approval to withdraw") {
		t.Errorf("body = %s", resp)
	}
}

// TestRejectionWithoutPublicationServiceIsNotAvailable: a server built without
// a publication surface answers 501 instead of pretending.
func TestRejectionWithoutPublicationServiceIsNotAvailable(t *testing.T) {
	srv := newServer(t, baseService())

	res, resp := post(t, srv, "/api/v1/runs/run-1/publication/reject", `{"confirm":true}`)
	if res.StatusCode != http.StatusNotImplemented {
		t.Errorf("status = %d, want 501 (%s)", res.StatusCode, resp)
	}
	if got := decode[ErrorResponse](t, resp).Error.Code; got != codeNotAvailable {
		t.Errorf("code = %q, want %q", got, codeNotAvailable)
	}
}

// TestRejectionRouteRejectsWrongMethods keeps the route honest about its
// verb.
func TestRejectionRouteRejectsWrongMethods(t *testing.T) {
	svc, pub := pubFixture(t)
	srv := newPubServer(t, svc, pub)

	res, _ := get(t, srv, "/api/v1/runs/run-1/publication/reject")
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET status = %d, want 405", res.StatusCode)
	}
	if len(pub.rejects) != 0 {
		t.Error("a GET rejected a review")
	}
}

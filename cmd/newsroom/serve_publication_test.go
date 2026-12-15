// The review and publication flow over HTTP (issue #179), end to end: the
// real serve handler, the real readiness gate, the real editorial preset, the
// real Hugo/Bluesky publish stack — with the existing fake publishers at the
// last hop, so nothing here ever touches the network.
//
// What these tests defend:
//
//   - the reviewer sees the same verdict the gate computes, and the bundle
//     behind it through the artifact route;
//   - **reading rehearses, only an explicit confirmation writes**: a dry-run
//     and a `confirm:false` approval publish nothing;
//   - the confirmation is recorded as a *web* approval, bound to the exact
//     digest, and persisted exactly as the CLI and TUI persist theirs;
//   - receipts (the site commit, the post's AT URI) come back from the API and
//     survive a resume without publishing anything twice;
//   - no response carries a credential.
package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/publication"
	"github.com/Mundo-Dolphins/local-newsroom/internal/publish"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/webapi"
)

// servePubFixture is the publication test environment behind the HTTP surface:
// a ready run with fake publishers, served by the real handler.
func servePubFixture(t *testing.T, kind string) (base, runID string, a *tuiApp, env *publishEnv) {
	t.Helper()
	a, env = newTuiPublishEnv(t, kind, false)
	// The handler and the test share one session: the publication cycle is
	// session state, and a test that waits for it must be waiting on the same
	// object the HTTP surface started it on.
	srv := httptest.NewServer(mustServeSessionHandler(t, a, ""))
	t.Cleanup(srv.Close)
	return srv.URL, env.runID, a, env
}

// pubState reads the run's publication state.
func pubState(t *testing.T, base, id string, preview bool) webapi.PublicationState {
	t.Helper()
	path := "/api/v1/runs/" + id + "/publication"
	if preview {
		path += "?preview=1"
	}
	var st webapi.PublicationState
	res := apiGet(t, base, path, &st)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status = %d", path, res.StatusCode)
	}
	return st
}

// approve posts an approval and fails the test when it is not accepted.
func approve(t *testing.T, base, id, body string) (int, string) {
	t.Helper()
	res, text := apiPost(t, base, "/api/v1/runs/"+id+"/publication/approve", body, nil)
	return res.StatusCode, text
}

// TestServeReviewEndpointServesTheVerdictAndTheBundle covers "the review page
// shows the review bundle, the warnings and the quality score".
func TestServeReviewEndpointServesTheVerdictAndTheBundle(t *testing.T) {
	base, id, _, _ := servePubFixture(t, "article")

	var rev webapi.ReviewResponse
	res := apiGet(t, base, "/api/v1/runs/"+id+"/review", &rev)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET review: status = %d", res.StatusCode)
	}
	if !rev.Ready {
		t.Errorf("the fixture run should be ready: %s", rev.Reason)
	}
	if rev.Status != string(run.RunStatusSucceeded) || rev.Topic == "" {
		t.Errorf("verdict identity = %+v", rev)
	}
	if rev.FinalCheck != "pass" {
		t.Errorf("final check = %q, want pass", rev.FinalCheck)
	}
	if rev.Quality == nil {
		t.Error("the quality score is missing")
	}
	// The bundle document itself comes from the artifact route: the verdict
	// points at it and never carries its bytes.
	if !strings.HasSuffix(rev.BundleURL, "/artifacts/review") {
		t.Errorf("bundle route = %q", rev.BundleURL)
	}
	var art webapi.ArtifactContentResponse
	res = apiGet(t, base, rev.BundleURL, &art)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status = %d", rev.BundleURL, res.StatusCode)
	}
	if !strings.Contains(art.Content, "# Review") && !strings.Contains(art.Content, "review") {
		t.Errorf("the bundle is not a review document: %.120s", art.Content)
	}
}

// TestServePublicationDryRunPublishesNothing is the core acceptance criterion
// of the ticket: the rehearsal says exactly what would be written or posted,
// and nothing is written or posted.
func TestServePublicationDryRunPublishesNothing(t *testing.T) {
	base, id, _, env := servePubFixture(t, "article")

	st := pubState(t, base, id, true)
	if !st.Ready || !st.Approvable {
		t.Fatalf("the ready run must be approvable (ready=%v blocker=%q preset=%q)", st.Ready, st.ApproveBlocker, st.NoPresetReason)
	}
	if len(st.Plans) != 2 {
		t.Fatalf("plans = %+v, want hugo and bluesky", st.Plans)
	}
	for _, p := range st.Plans {
		if len(p.Targets) == 0 {
			t.Fatalf("plan %s has no targets", p.Key)
		}
		for _, target := range p.Targets {
			// The rehearsal is per destination: this is the confirmation
			// screen's content — what would be written or posted.
			if target.PreviewOK == nil || !*target.PreviewOK {
				t.Errorf("plan %s target %s: the dry-run did not pass (%v)", p.Key, target.Name, target.PreviewOK)
				continue
			}
			if target.PreviewDetails == "" {
				t.Errorf("plan %s target %s: the rehearsal must say what it would do", p.Key, target.Name)
			}
			if target.ReceiptURI != "" {
				t.Errorf("plan %s: a rehearsal produced a receipt", p.Key)
			}
		}
		if p.Status == string(publication.StatusSucceeded) {
			t.Errorf("plan %s: a rehearsal must not publish", p.Key)
		}
	}
	if env.fakes["hugo"].Calls() != 0 || env.fakes["bluesky"].Calls() != 0 {
		t.Errorf("a dry-run published: hugo:%d bluesky:%d", env.fakes["hugo"].Calls(), env.fakes["bluesky"].Calls())
	}

	// Every answer of this flow is credential-free: the destination's
	// display facts and receipts only.
	for _, path := range []string{
		"/api/v1/runs/" + id + "/publication?preview=1",
		"/api/v1/runs/" + id + "/review",
	} {
		var raw strings.Builder
		apiGet(t, base, path, &raw)
		assertNoCredentials(t, path, raw.String())
	}
}

// TestServePublicationRequiresAnExplicitConfirmation is the safety property:
// the rehearsal is not the write, and a request without an explicit
// confirmation publishes nothing.
func TestServePublicationRequiresAnExplicitConfirmation(t *testing.T) {
	base, id, _, env := servePubFixture(t, "article")

	// A dry-run first, exactly as an operator would.
	pubState(t, base, id, true)

	for _, body := range []string{"", "{}", `{"confirm":false}`, `{"note":"approved"}`} {
		status, text := approve(t, base, id, body)
		if status != http.StatusBadRequest {
			t.Errorf("body %q: status = %d, want 400 (%s)", body, status, text)
		}
		if got := errorCode(t, text); got != "bad_request" {
			t.Errorf("body %q: code = %q, want bad_request", body, got)
		}
	}
	if env.fakes["hugo"].Calls() != 0 || env.fakes["bluesky"].Calls() != 0 {
		t.Error("an unconfirmed approval published something")
	}

	// A resume is an explicit act too.
	res, text := apiPost(t, base, "/api/v1/runs/"+id+"/publication/resume", `{"confirm":false}`, nil)
	if res.StatusCode != http.StatusBadRequest {
		t.Errorf("resume status = %d, want 400 (%s)", res.StatusCode, text)
	}
	if env.fakes["hugo"].Calls() != 0 || env.fakes["bluesky"].Calls() != 0 {
		t.Error("an unconfirmed resume published something")
	}

	// Cancelling with nothing in flight is a conflict, not a quiet success.
	res, _ = apiPost(t, base, "/api/v1/runs/"+id+"/publication/cancel", `{}`, nil)
	if res.StatusCode != http.StatusConflict {
		t.Errorf("cancel status = %d, want 409", res.StatusCode)
	}
}

// TestServePublicationApprovePublishesAndRecordsTheWebApproval walks the whole
// flow: dry-run, explicit confirmation, cycle, receipts, persisted approval.
func TestServePublicationApprovePublishesAndRecordsTheWebApproval(t *testing.T) {
	base, id, a, env := servePubFixture(t, "article")

	pubState(t, base, id, true)

	status, text := approve(t, base, id, `{"confirm":true,"note":"ship it from the browser"}`)
	if status != http.StatusAccepted {
		t.Fatalf("approve status = %d, want 202 (%s)", status, text)
	}
	waitPub(t, a)

	if env.fakes["hugo"].Calls() != 1 || env.fakes["bluesky"].Calls() != 1 {
		t.Fatalf("publisher calls = hugo:%d bluesky:%d, want 1 each", env.fakes["hugo"].Calls(), env.fakes["bluesky"].Calls())
	}

	st := pubState(t, base, id, false)
	if st.Approvable {
		t.Error("fully published content must not be approvable again")
	}
	for _, p := range st.Plans {
		if p.Status != string(publication.StatusSucceeded) {
			t.Errorf("plan %s (%s) status = %q, want succeeded", p.PlanID, p.Key, p.Status)
		}
		if p.ApprovalMethod != string(publication.ApprovalMethodWeb) {
			t.Errorf("plan %s: approval method = %q, want web", p.PlanID, p.ApprovalMethod)
		}
		if p.ApprovalNote != "ship it from the browser" {
			t.Errorf("plan %s: approval note = %q", p.PlanID, p.ApprovalNote)
		}
		if p.ApprovalBy == "" {
			t.Errorf("plan %s: the approval names no approver", p.PlanID)
		}
		if !p.ApprovalEffective {
			t.Errorf("plan %s: the approval must cover the published bytes", p.PlanID)
		}
		// The receipt is the publisher's own: a site URL for Hugo, an AT URI
		// for the post.
		if p.Targets[0].ReceiptURI == "" {
			t.Errorf("plan %s: no receipt", p.PlanID)
		}
		if p.Targets[0].ReceiptRecordID == "" {
			t.Errorf("plan %s: no receipt record id", p.PlanID)
		}
		assertNoCredentials(t, "publication state "+p.Key, mustJSON(t, p))
	}

	// The approval is persisted exactly as the CLI and TUI persist theirs:
	// one record, bound to the plan's artifact digest, method "web".
	eng := publish.New(a.Store())
	for _, pid := range mustListPlanIDs(t, eng, run.RunID(id)) {
		plan, err := eng.Plan(run.RunID(id), pid)
		if err != nil {
			t.Fatalf("plan %s: %v", pid, err)
		}
		if len(plan.Approvals) != 1 {
			t.Fatalf("plan %s: approvals = %d, want 1", pid, len(plan.Approvals))
		}
		rec := plan.Approvals[0]
		if rec.Method != publication.ApprovalMethodWeb {
			t.Errorf("plan %s: persisted method = %q, want web", pid, rec.Method)
		}
		if rec.Note != "ship it from the browser" {
			t.Errorf("plan %s: persisted note = %q", pid, rec.Note)
		}
		if !rec.ArtifactDigest.Matches(string(plan.Artifact.Digest)) {
			t.Errorf("plan %s: the approval is not bound to the artifact digest", pid)
		}
	}

	// A second approval of already published content is refused, and does not
	// publish again.
	if status, text := approve(t, base, id, `{"confirm":true}`); status == http.StatusAccepted {
		t.Errorf("a second approval of published content was accepted: %s", text)
	}
	if env.fakes["hugo"].Calls() != 1 || env.fakes["bluesky"].Calls() != 1 {
		t.Error("the refused approval published again")
	}
}

// TestServePublicationResumeKeepsReceipts proves a resume is not a new
// publication: the site that already shipped is not rebuilt, the failed post
// is retried under the approval it already holds, and the receipts stand.
func TestServePublicationResumeKeepsReceipts(t *testing.T) {
	base, id, a, env := servePubFixture(t, "article")

	// The thread's publisher refuses exactly the first attempt.
	env.fakes["bluesky"].failOnce = true

	if status, text := approve(t, base, id, `{"confirm":true}`); status != http.StatusAccepted {
		t.Fatalf("approve status = %d, want 202 (%s)", status, text)
	}
	waitPub(t, a)

	st := pubState(t, base, id, false)
	if !st.Resumable {
		t.Fatalf("a failed plan must be resumable (blocker %q)", st.ResumeBlocker)
	}
	var bsky *webapi.PublicationPlan
	for i := range st.Plans {
		if st.Plans[i].Key == "bluesky" {
			bsky = &st.Plans[i]
		}
	}
	if bsky == nil || bsky.Status != string(publication.StatusFailed) {
		t.Fatalf("the thread plan should have failed: %+v", st.Plans)
	}
	if len(bsky.Remediation) == 0 {
		t.Error("a failed cycle must carry remediation steps")
	}

	// The transient failure clears; the operator confirms a resume.
	env.fakes["bluesky"].failOnce = false
	res, text := apiPost(t, base, "/api/v1/runs/"+id+"/publication/resume", `{"confirm":true}`, nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("resume status = %d, want 202 (%s)", res.StatusCode, text)
	}
	waitPub(t, a)

	if env.fakes["hugo"].Calls() != 1 {
		t.Errorf("hugo calls = %d, want 1 (a published site is never re-published)", env.fakes["hugo"].Calls())
	}
	if env.fakes["bluesky"].Calls() != 2 {
		t.Errorf("bluesky calls = %d, want 2 (the failed attempt plus the resume)", env.fakes["bluesky"].Calls())
	}
	st = pubState(t, base, id, false)
	for _, p := range st.Plans {
		if p.Status != string(publication.StatusSucceeded) {
			t.Errorf("plan %s (%s) status = %q, want succeeded after the resume", p.PlanID, p.Key, p.Status)
		}
		if p.Targets[0].ReceiptURI == "" {
			t.Errorf("plan %s: the receipt must survive the resume", p.PlanID)
		}
	}
}

// TestServePublicationNotReadyRunIsRefused: the gate decides, and the API
// reports its refusal instead of publishing a run the review calls unusable.
func TestServePublicationNotReadyRunIsRefused(t *testing.T) {
	a, env := newTuiPublishEnv(t, "article", true)
	srv := httptest.NewServer(mustServeSessionHandler(t, a, ""))
	t.Cleanup(srv.Close)
	base := srv.URL

	var rev webapi.ReviewResponse
	apiGet(t, base, "/api/v1/runs/"+env.runID+"/review", &rev)
	if rev.Ready {
		t.Fatal("the failing run must not be ready")
	}

	st := pubState(t, base, env.runID, true)
	if st.Ready || st.Approvable {
		t.Errorf("a not-ready run must not be approvable: %+v", st)
	}
	if st.ReadyReason == "" {
		t.Error("the refusal must say why")
	}
	status, text := approve(t, base, env.runID, `{"confirm":true}`)
	if status == http.StatusAccepted {
		t.Errorf("a not-ready run was published: %s", text)
	}
	if env.fakes["hugo"].Calls() != 0 || env.fakes["bluesky"].Calls() != 0 {
		t.Error("a not-ready run published something")
	}
}

// TestServePublicationWithoutPresetSaysSo covers "nothing to publish" as a
// fact the operator can read, not a crash.
func TestServePublicationWithoutPresetSaysSo(t *testing.T) {
	a, env := newTuiPublishEnvNoPreset(t, "article")
	srv := httptest.NewServer(mustServeSessionHandler(t, a, ""))
	t.Cleanup(srv.Close)
	base := srv.URL

	st := pubState(t, base, env.runID, false)
	if st.Approvable {
		t.Error("with no preset there is nothing to approve")
	}
	if st.NoPresetReason == "" {
		t.Error("the response must say why there is no preset")
	}
	status, text := approve(t, base, env.runID, `{"confirm":true}`)
	if status == http.StatusAccepted {
		t.Errorf("an approval without a preset was accepted: %s", text)
	}
}

// assertNoCredentials fails when a response carries anything that looks like a
// credential. The DTOs describe destinations by their display facts and their
// receipts; an environment *reference* is fine, a key or a token is not.
func assertNoCredentials(t *testing.T, what, body string) {
	t.Helper()
	for _, needle := range []string{"api_key", "apiKey", "app_password", "\"password\"", "\"token\"", "\"secret\"", "Bearer "} {
		if strings.Contains(body, needle) {
			t.Errorf("%s: the response carries %q: %.200s", what, needle, body)
		}
	}
}

// mustJSON renders a value for the credential assertion.
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshalling %T: %v", v, err)
	}
	return string(b)
}

// errorCode reads the error code out of an envelope body.
func errorCode(t *testing.T, body string) string {
	t.Helper()
	var env webapi.ErrorResponse
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatalf("decoding %s: %v", body, err)
	}
	return env.Error.Code
}

// TestServePublicationRefusesACrossOriginApproval is the end-to-end half of the
// ticket's "publishing endpoints require the same-origin protection": the real
// serve handler refuses a state-changing request a browser says came from
// another site, and nothing is published.
func TestServePublicationRefusesACrossOriginApproval(t *testing.T) {
	base, id, a, env := servePubFixture(t, "article")

	// The dry-run is a read: the guard never blocks it.
	pubState(t, base, id, true)

	for _, headers := range []map[string]string{
		{"Origin": "https://evil.example"},
		{"Origin": "null"},
		{"Sec-Fetch-Site": "cross-site"},
		{"Sec-Fetch-Site": "same-site"},
	} {
		req, err := http.NewRequest(http.MethodPost, base+"/api/v1/runs/"+id+"/publication/approve",
			strings.NewReader(`{"confirm":true}`))
		if err != nil {
			t.Fatalf("building the request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		res, err := http.DefaultClient.Do(req) //nolint:noctx // test client
		if err != nil {
			t.Fatalf("POST approve: %v", err)
		}
		body := readBody(t, res)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Errorf("%v: status = %d, want 403 (%s)", headers, res.StatusCode, body)
		}
	}
	if env.fakes["hugo"].Calls() != 0 || env.fakes["bluesky"].Calls() != 0 {
		t.Error("a cross-origin request published something")
	}

	// The app's own origin is unaffected.
	res, text := apiPost(t, base, "/api/v1/runs/"+id+"/publication/approve", `{"confirm":true}`, nil)
	if res.StatusCode != http.StatusAccepted {
		t.Errorf("same-origin approval status = %d, want 202 (%s)", res.StatusCode, text)
	}
	// Let the cycle finish before the workspace is torn down.
	waitPub(t, a)
}

// readBody drains a response for an assertion.
func readBody(t *testing.T, res *http.Response) string {
	t.Helper()
	buf := new(strings.Builder)
	if _, err := io.Copy(buf, res.Body); err != nil {
		t.Fatalf("reading the response: %v", err)
	}
	return buf.String()
}

// TestServePublicationRejectWithdrawsTheApproval is the review page's "no":
// the approval the browser recorded is withdrawn, its reason is the operator's
// note, and nothing is published.
func TestServePublicationRejectWithdrawsTheApproval(t *testing.T) {
	base, id, a, env := servePubFixture(t, "article")

	pubState(t, base, id, true)
	status, text := approve(t, base, id, `{"confirm":true,"note":"approved, then reconsidered"}`)
	if status != http.StatusAccepted {
		t.Fatalf("approve status = %d, want 202 (%s)", status, text)
	}
	// Stop the cycle before it publishes so there is something to withdraw.
	if res, text := apiPost(t, base, "/api/v1/runs/"+id+"/publication/cancel", `{"confirm":true}`, nil); res.StatusCode != http.StatusAccepted {
		t.Fatalf("cancel status = %d, want 202 (%s)", res.StatusCode, text)
	}
	waitPub(t, a)

	// Rejecting without a confirmation changes nothing.
	if res, text := apiPost(t, base, "/api/v1/runs/"+id+"/publication/reject", `{"confirm":false}`, nil); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("unconfirmed reject status = %d, want 400 (%s)", res.StatusCode, text)
	}

	st := pubState(t, base, id, false)
	if len(st.Plans) == 0 {
		t.Fatal("the fixture produced no plans")
	}

	res, text := apiPost(t, base, "/api/v1/runs/"+id+"/publication/reject",
		`{"confirm":true,"note":"the second paragraph is unsourced"}`, nil)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("reject status = %d, want 202 (%s)", res.StatusCode, text)
	}

	st = pubState(t, base, id, false)
	for _, p := range st.Plans {
		if p.ApprovalStatus != string(publication.ApprovalStatusRevoked) {
			t.Errorf("plan %s: approval status = %q, want revoked", p.PlanID, p.ApprovalStatus)
		}
		if p.ApprovalEffective {
			t.Errorf("plan %s: a revoked approval must not authorize anything", p.PlanID)
		}
	}
	if env.fakes["hugo"].Calls() != 0 {
		t.Errorf("hugo published %d time(s) after a rejection", env.fakes["hugo"].Calls())
	}

	// The recorded reason is the operator's own words: read them back out of
	// the persisted plan, which is the record an audit would consult.
	assertRejectReasonPersisted(t, a, id, "the second paragraph is unsourced")

	// With nothing left to withdraw, rejecting again is refused — and still
	// publishes nothing.
	if res, text := apiPost(t, base, "/api/v1/runs/"+id+"/publication/reject", `{"confirm":true}`, nil); res.StatusCode == http.StatusAccepted {
		t.Errorf("a second rejection was accepted (%s)", text)
	}
	if env.fakes["bluesky"].Calls() != 0 {
		t.Errorf("bluesky posted %d time(s)", env.fakes["bluesky"].Calls())
	}
}

// assertRejectReasonPersisted reads the run's plans straight from the store and
// checks the recorded withdrawal reason.
func assertRejectReasonPersisted(t *testing.T, session *tuiApp, id string, want string) {
	t.Helper()
	eng := publish.New(session.Store())
	planIDs, err := eng.ListPlanIDs(run.RunID(id))
	if err != nil {
		t.Fatalf("ListPlanIDs: %v", err)
	}
	found := false
	for _, planID := range planIDs {
		plan, err := eng.Plan(run.RunID(id), planID)
		if err != nil {
			t.Fatalf("Plan(%s): %v", planID, err)
		}
		for _, approval := range plan.Approvals {
			if approval.Status != publication.ApprovalStatusRevoked {
				continue
			}
			found = true
			if approval.InvalidationReason != want {
				t.Errorf("plan %s: revocation reason = %q, want %q", planID, approval.InvalidationReason, want)
			}
		}
	}
	if !found {
		t.Error("no revoked approval was persisted")
	}
}

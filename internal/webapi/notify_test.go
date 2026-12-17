package webapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/notify"
)

// ---------------------------------------------------------------------------
// A recording surface
// ---------------------------------------------------------------------------

// fakeCallback is a CallbackResponder stub. It refuses whatever the test told
// it to refuse and reports what it was asked about.
type fakeCallback struct {
	cb      notify.Callback
	err     error
	answers []string
	calls   int
}

func (f *fakeCallback) VerifyCallback(string) (notify.Callback, error) {
	f.calls++
	return f.cb, f.err
}

func (f *fakeCallback) Answer(cb notify.Callback, err error) string {
	out := "answered " + string(cb.Action)
	if err != nil {
		out += " after " + err.Error()
	}
	f.answers = append(f.answers, out)
	return out
}

// callbackSurface returns a responder that accepts the valid token and refuses
// the others the way the notifier does.
func callbackSurface(cb notify.Callback, err error) *fakeCallback {
	return &fakeCallback{cb: cb, err: err}
}

// errFakeNotFound is the error a service returns for a run that is not there.
var errFakeNotFound = fmt.Errorf("run not found")

// mountCallback serves the callback route over a fake service.
func mountCallback(t *testing.T, svc Service, cb CallbackResponder) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	MountCallback(mux, svc, cb)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func pressCallback(t *testing.T, srv *httptest.Server, body string) (*http.Response, []byte) {
	t.Helper()
	res, err := srv.Client().Post(srv.URL+APIVersion+"/notify/callback", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST callback: %v", err)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(res.Body); err != nil {
		t.Fatalf("reading body: %v", err)
	}
	return res, buf.Bytes()
}

// ---------------------------------------------------------------------------
// The route
// ---------------------------------------------------------------------------

func TestNotifyCallback_RefusesWhenThereIsNoSurface(t *testing.T) {
	// A newsroom that never configured one must not have a route that refuses
	// every callback; but the mount still exists here, so it must say plainly
	// what is missing rather than 404 into a guess.
	srv := mountCallback(t, baseService(), nil)
	res, body := pressCallback(t, srv, `{"token":"anything"}`)
	if res.StatusCode != http.StatusNotImplemented {
		t.Fatalf("status = %d, want 501", res.StatusCode)
	}
	got := decode[ErrorResponse](t, body)
	if got.Error.Code != codeNotAvailable {
		t.Errorf("code = %q", got.Error.Code)
	}
}

func TestNotifyCallback_RequiresAToken(t *testing.T) {
	cb := &fakeCallback{}
	srv := mountCallback(t, baseService(), cb)

	for _, body := range []string{`{}`, `{"token":""}`, `{"token":"   "}`, `not json`} {
		t.Run(body, func(t *testing.T) {
			res, out := pressCallback(t, srv, body)
			if res.StatusCode != http.StatusBadRequest {
				t.Fatalf("status = %d for %s, want 400", res.StatusCode, body)
			}
			// A request with no token must not reach the surface at all.
			if cb.calls != 0 {
				t.Error("the surface was asked about a request with no token")
			}
			_ = out
		})
	}
}

func TestNotifyCallback_ReportsAStaleButton(t *testing.T) {
	cb := &fakeCallback{err: &notify.CallbackError{Reason: "stale", Message: "expired"}}
	svc := baseService()
	srv := mountCallback(t, svc, cb)

	res, body := pressCallback(t, srv, `{"token":"token-stale"}`)
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", res.StatusCode)
	}
	got := decode[ErrorResponse](t, body)
	if got.Error.Code != "callback_stale" {
		t.Errorf("code = %q, want callback_stale", got.Error.Code)
	}
	if svc.cancelCalls != 0 {
		t.Error("a stale button still reached the pipeline")
	}
}

func TestNotifyCallback_ReportsAReplayedButton(t *testing.T) {
	cb := &fakeCallback{err: &notify.CallbackError{Reason: "replayed", Message: "already pressed"}}
	srv := mountCallback(t, baseService(), cb)

	res, body := pressCallback(t, srv, `{"token":"token-replay"}`)
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", res.StatusCode)
	}
	if got := decode[ErrorResponse](t, body); got.Error.Code != "callback_replayed" {
		t.Errorf("code = %q", got.Error.Code)
	}
}

func TestNotifyCallback_ReportsAForgedButton(t *testing.T) {
	cb := &fakeCallback{err: &notify.CallbackError{Reason: "malformed", Message: "not signed by this newsroom"}}
	srv := mountCallback(t, baseService(), cb)

	res, body := pressCallback(t, srv, `{"token":"token-broken"}`)
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", res.StatusCode)
	}
	if got := decode[ErrorResponse](t, body); got.Error.Code != "callback_malformed" {
		t.Errorf("code = %q", got.Error.Code)
	}
}

func TestNotifyCallback_ReportsASurfaceFailureAsAServerError(t *testing.T) {
	// A surface that cannot answer is a newsroom problem, not a client one.
	cb := &fakeCallback{err: http.ErrServerClosed}
	srv := mountCallback(t, baseService(), cb)

	res, _ := pressCallback(t, srv, `{"token":"anything"}`)
	if res.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", res.StatusCode)
	}
}

func TestNotifyCallback_PerformsEveryActionTheButtonsName(t *testing.T) {
	cases := []struct {
		name     string
		cb       notify.Callback
		endpoint string
		check    func(t *testing.T, svc *fakeService, out NotifyCallbackResponse)
	}{
		{
			name:     "open the run",
			cb:       notify.Callback{RunID: "run-1", Action: notify.ActionOpenRun},
			endpoint: "GET /api/v1/runs/run-1",
			check: func(t *testing.T, svc *fakeService, out NotifyCallbackResponse) {
				if svc.runID != "run-1" {
					t.Errorf("the service was asked about %q", svc.runID)
				}
				if out.Run == nil {
					t.Error("the run's state is missing")
				}
			},
		},
		{
			name:     "read the review",
			cb:       notify.Callback{RunID: "run-1", Action: notify.ActionReview},
			endpoint: "GET /api/v1/runs/run-1/review",
			check: func(t *testing.T, svc *fakeService, out NotifyCallbackResponse) {
				if svc.reviewID != "run-1" {
					t.Errorf("the service was asked about %q", svc.reviewID)
				}
				if out.Review == nil {
					t.Error("the verdict is missing")
					return
				}
				// The bundle URL is built from the run the button named, not from
				// the verdict: a verdict that forgot to carry its own id must not
				// produce a link to a run that does not exist.
				if want := APIVersion + "/runs/run-1/artifacts/"; out.Review.BundleURL != want {
					t.Errorf("bundle URL = %q, want it prefixed with %q", out.Review.BundleURL, want)
				}
			},
		},
		{
			name:     "confirm the article",
			cb:       notify.Callback{RunID: "run-1", Action: notify.ActionArtifact},
			endpoint: "GET /api/v1/runs/run-1/artifacts/article",
			check: func(t *testing.T, svc *fakeService, out NotifyCallbackResponse) {
				if svc.artifactKind != "article" {
					t.Errorf("the service was asked for %q", svc.artifactKind)
				}
				if out.ArtifactBytes == 0 {
					t.Error("the artifact's size is missing")
				}
				if got, _ := json.Marshal(out); strings.Contains(string(got), "the article body") {
					t.Error("the callback response repeated the article")
				}
			},
		},
		{
			name:     "cancel",
			cb:       notify.Callback{RunID: "run-1", Action: notify.ActionCancel},
			endpoint: "POST /api/v1/runs/run-1/cancel",
			check: func(t *testing.T, svc *fakeService, out NotifyCallbackResponse) {
				if svc.cancelCalls != 1 {
					t.Errorf("cancel was called %d times", svc.cancelCalls)
				}
			},
		},
		{
			name:     "retry a stage",
			cb:       notify.Callback{RunID: "run-1", Action: notify.ActionRetry, Stage: "write"},
			endpoint: "POST /api/v1/runs/run-1/stages/write/retry",
			check: func(t *testing.T, svc *fakeService, out NotifyCallbackResponse) {
				if svc.retried != "run-1" || svc.retriedStg != "write" {
					t.Errorf("retry was (%q, %q)", svc.retried, svc.retriedStg)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := baseService()
			svc.artifact = app.RunArtifact{Kind: "article", Size: 128}
			svc.review = app.ReviewVerdict{RunID: "run-1", Ready: true}
			cb := callbackSurface(tc.cb, nil)
			srv := mountCallback(t, svc, cb)

			res, body := pressCallback(t, srv, `{"token":"token-valid"}`)
			if res.StatusCode != http.StatusOK {
				t.Fatalf("status = %d: %s", res.StatusCode, body)
			}
			out := decode[NotifyCallbackResponse](t, body)
			if out.Endpoint != tc.endpoint {
				t.Errorf("endpoint = %q, want %q", out.Endpoint, tc.endpoint)
			}
			if out.Action != string(tc.cb.Action) || out.RunID != tc.cb.RunID {
				t.Errorf("got %+v", out)
			}
			if !out.Performed {
				t.Error("the action was not performed")
			}
			if len(cb.answers) != 1 {
				t.Errorf("the operator was not told what happened: %v", cb.answers)
			}
			tc.check(t, svc, out)
		})
	}
}

func TestNotifyCallback_ReportsARunTheApplicationRefuses(t *testing.T) {
	// The button was genuine; the run is not there. That is a conflict about
	// the run, not a refusal of the callback, and the operator is told anyway.
	svc := baseService()
	svc.runErr = errFakeNotFound
	cb := callbackSurface(notify.Callback{RunID: "run-gone", Action: notify.ActionOpenRun}, nil)
	srv := mountCallback(t, svc, cb)

	res, body := pressCallback(t, srv, `{"token":"token-valid"}`)
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("status = %d, want 409: %s", res.StatusCode, body)
	}
	if got := decode[ErrorResponse](t, body); got.Error.Code != codeConflict {
		t.Errorf("code = %q", got.Error.Code)
	}
	if len(cb.answers) != 1 {
		t.Errorf("a refused action still gets an answer: %v", cb.answers)
	}
}

func TestNotifyCallback_ReportsAnActionWithNoEndpoint(t *testing.T) {
	// A surface that verifies a token for an action the routing table does not
	// know must not answer as though it did something.
	cb := callbackSurface(notify.Callback{RunID: "run-1", Action: notify.Action("publish")}, nil)
	svc := baseService()
	srv := mountCallback(t, svc, cb)

	res, _ := pressCallback(t, srv, `{"token":"token-valid"}`)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", res.StatusCode)
	}
	if svc.cancelCalls != 0 || svc.retried != "" {
		t.Error("an unroutable action still reached the pipeline")
	}
}

func TestPerformCallback_RefusesAnActionWithNoCase(t *testing.T) {
	// The route refuses an unroutable action before it gets here, so this guard
	// is only reached when the endpoint table and the switch below it disagree.
	// That disagreement is exactly the mistake worth guarding: an action added
	// to the table and forgotten in the switch would otherwise be reported as
	// performed having done nothing.
	srv := &server{svc: baseService(), notify: &fakeCallback{}}
	req := httptest.NewRequest(http.MethodPost, APIVersion+"/notify/callback", nil)

	out, err := srv.performCallback(req, notify.Callback{RunID: "run-1", Action: notify.Action("publish")}, NotifyCallbackResponse{})
	if err == nil {
		t.Fatal("an action with no case must not be reported as performed")
	}
	if out.Performed {
		t.Error("the response claims the action was performed")
	}
	svc := srv.svc.(*fakeService)
	if svc.cancelCalls != 0 || svc.retried != "" {
		t.Error("an action with no case still reached the pipeline")
	}
}

func TestNotifyCallback_IsPOSTOnly(t *testing.T) {
	// A button press changes the state of a run. A GET that reached this handler
	// would be pressable by a link preview, a crawler or a browser prefetch, and
	// the newsroom would have acted on something nobody pressed.
	mux := http.NewServeMux()
	MountCallback(mux, baseService(), &fakeCallback{})

	req := httptest.NewRequest(http.MethodGet, APIVersion+"/notify/callback", nil)
	h, _ := mux.Handler(req)
	if h == nil {
		return
	}
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code == http.StatusOK || res.Code == http.StatusBadRequest {
		t.Errorf("a GET reached the callback handler and answered %d", res.Code)
	}
}

func TestNotifyCallback_CannotReachPublication(t *testing.T) {
	// The route's own table has no publication action. Even a surface that
	// invented one must not find a way through.
	cb := callbackSurface(notify.Callback{RunID: "run-1", Action: notify.Action("approve")}, nil)
	srv := mountCallback(t, baseService(), cb)

	res, _ := pressCallback(t, srv, `{"token":"token-valid"}`)
	if res.StatusCode == http.StatusOK {
		t.Error("a publication action was performed")
	}
}

func TestNotifyCallback_IsTheOnlyRouteTheMountRegisters(t *testing.T) {
	mux := http.NewServeMux()
	MountCallback(mux, baseService(), &fakeCallback{})
	// The mount must not have shadowed or claimed the pipeline's own routes.
	for _, probe := range []struct{ method, path string }{
		{http.MethodGet, APIVersion + "/runs/run-1"},
		{http.MethodPost, APIVersion + "/runs/run-1/cancel"},
		{http.MethodGet, APIVersion + "/runs/run-1/publication"},
	} {
		req := httptest.NewRequest(probe.method, probe.path, nil)
		if h, _ := mux.Handler(req); h != nil {
			res := httptest.NewRecorder()
			h.ServeHTTP(res, req)
			if res.Code == http.StatusOK {
				t.Errorf("%s %s was claimed by the callback mount", probe.method, probe.path)
			}
		}
	}
}

func TestNotifyCallback_SaysWhatItDidInTheAnswer(t *testing.T) {
	cb := callbackSurface(notify.Callback{RunID: "run-1", Action: notify.ActionCancel}, nil)
	srv := mountCallback(t, baseService(), cb)

	pressCallback(t, srv, `{"token":"token-valid"}`)
	if len(cb.answers) != 1 || !strings.Contains(cb.answers[0], "cancel") {
		t.Errorf("answers = %v", cb.answers)
	}
}

// The real notifier refuses a token it did not sign, which is the property the
// route above assumes. This checks the two agree on the shape.
func TestNotifyCallback_AcceptsATokenTheRealNotifierSigned(t *testing.T) {
	at := time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	n, err := notify.New(notify.Config{BotToken: "1234:x", ChatID: "-100123", Clock: func() time.Time { return at }})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	token := n.Buttons(notify.RunFacts{RunID: "run-1", Status: "succeeded"})[0]

	cb, err := n.VerifyCallback(token.Token)
	if err != nil {
		t.Fatalf("the real notifier refused its own button: %v", err)
	}
	if cb.RunID != "run-1" || cb.Action != notify.ActionOpenRun {
		t.Errorf("got %+v", cb)
	}
}

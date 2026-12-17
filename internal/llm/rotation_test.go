package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeProvider is one endpoint in a rotation under test. It counts calls so a
// test can prove an endpoint was or was not contacted, and it can be told to
// fail in exactly the way the rotation is supposed to react to.
type fakeProvider struct {
	name   string
	server *httptest.Server

	mu    sync.Mutex
	calls int
}

// newFakeProvider starts an endpoint that answers with status and, when the
// status is 200, with content.
func newFakeProvider(t *testing.T, name string, status int) *fakeProvider {
	t.Helper()

	f := &fakeProvider{name: name}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls++
		f.mu.Unlock()

		if status != http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			// A provider-shaped error body, so the client exercises the same
			// path it exercises against a real endpoint.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]string{"message": name + " said no", "type": "test"},
			})
			return
		}

		resp := chatCompletionResponse{
			Choices: []choice{{Message: message{Role: "assistant", Content: "answer from " + name}}},
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(f.server.Close)
	return f
}

// deadProvider starts an endpoint that refuses every connection, standing in
// for a machine that is down.
func deadProvider(t *testing.T, name string) *fakeProvider {
	t.Helper()

	f := &fakeProvider{name: name}
	// Reserve a port, then release it without serving, so connections are
	// refused rather than answered. That is what a stopped endpoint looks like
	// from the client, and it is the failure the rotation must recover from.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserving a port: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("releasing the port: %v", err)
	}

	f.server = &httptest.Server{URL: "http://" + addr}
	return f
}

func (f *fakeProvider) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// provider builds the rotation input for a fake endpoint.
func (f *fakeProvider) provider() Provider {
	return Provider{
		Name:    f.name,
		BaseURL: f.server.URL,
		Model:   "model-" + f.name,
		Timeout: 5 * time.Second,
	}
}

// fixedClock is a clock a test moves by hand, so a park can be shown to expire
// without the test waiting half an hour.
type fixedClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fixedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fixedClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newFixedClock() *fixedClock {
	return &fixedClock{t: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)}
}

// --- acceptance: first provider answers ---

func TestRotation_FirstProviderAnswers(t *testing.T) {
	first := newFakeProvider(t, "omlx", http.StatusOK)
	second := newFakeProvider(t, "cloud", http.StatusOK)

	clock := newFixedClock()
	rotation, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{first.provider(), second.provider()},
		Clock:     clock.Now,
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}

	resp, err := rotation.Complete(context.Background(), Request{UserPrompt: "hi"})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}

	if !strings.Contains(resp.Content, "omlx") {
		t.Errorf("expected the first provider to answer, got %q", resp.Content)
	}
	if first.callCount() != 1 {
		t.Errorf("first provider was called %d times, want 1", first.callCount())
	}
	// The second endpoint must not be touched when the first answers: every
	// call to a cloud endpoint is a cost the operator did not agree to.
	if second.callCount() != 0 {
		t.Errorf("fallback provider was called %d times, want 0", second.callCount())
	}

	answer, ok := rotation.Answer()
	if !ok {
		t.Fatal("rotation recorded no answer")
	}
	if answer.Provider != "omlx" || answer.Model != "model-omlx" {
		t.Errorf("recorded answer is %+v, want omlx/model-omlx", answer)
	}
	if len(answer.Attempts) != 1 || answer.Attempts[0].Provider != "omlx" {
		t.Errorf("recorded attempts are %+v, want one omlx attempt", answer.Attempts)
	}
}

// --- acceptance: first down -> second used ---

func TestRotation_FirstProviderDownFallsBackToSecond(t *testing.T) {
	first := deadProvider(t, "omlx")
	second := newFakeProvider(t, "cloud", http.StatusOK)

	rotation, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{first.provider(), second.provider()},
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}

	resp, err := rotation.Complete(context.Background(), Request{UserPrompt: "hi"})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if !strings.Contains(resp.Content, "cloud") {
		t.Errorf("expected the fallback to answer, got %q", resp.Content)
	}

	answer, ok := rotation.Answer()
	if !ok {
		t.Fatal("rotation recorded no answer")
	}
	if answer.Provider != "cloud" {
		t.Errorf("recorded provider is %q, want cloud", answer.Provider)
	}
	// The order attempted is the point of recording it: an operator reading
	// the run needs to see that the preferred endpoint was tried first.
	if len(answer.Attempts) != 2 {
		t.Fatalf("recorded %d attempts, want 2", len(answer.Attempts))
	}
	if answer.Attempts[0].Provider != "omlx" || answer.Attempts[0].Err == nil {
		t.Errorf("first attempt is %+v, want omlx with a failure", answer.Attempts[0])
	}
	if answer.Attempts[1].Provider != "cloud" || answer.Attempts[1].Err != nil {
		t.Errorf("second attempt is %+v, want cloud without a failure", answer.Attempts[1])
	}
}

// --- acceptance: 429 parks the provider and the next one is used ---

func TestRotation_RateLimitedParksTheProviderAndFallsBack(t *testing.T) {
	limited := newFakeProvider(t, "cloud", http.StatusTooManyRequests)
	backup := newFakeProvider(t, "backup", http.StatusOK)

	clock := newFixedClock()
	rotation, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{limited.provider(), backup.provider()},
		ParkAfter: 1,
		Clock:     clock.Now,
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}

	resp, err := rotation.Complete(context.Background(), Request{UserPrompt: "hi"})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if !strings.Contains(resp.Content, "backup") {
		t.Errorf("expected the backup to answer, got %q", resp.Content)
	}

	parked := rotation.Parked()
	if len(parked) != 1 || parked[0].Provider != "cloud" {
		t.Fatalf("parked list is %+v, want exactly the rate limited provider", parked)
	}
	if !parked[0].Until.After(clock.Now()) {
		t.Errorf("park expires at %s, want after now", parked[0].Until)
	}

	// The second completion must not retry the parked endpoint.
	callsBefore := limited.callCount()
	if _, err := rotation.Complete(context.Background(), Request{UserPrompt: "again"}); err != nil {
		t.Fatalf("second Complete: %v", err)
	}
	if limited.callCount() != callsBefore {
		t.Errorf("parked provider was called again (%d -> %d)", callsBefore, limited.callCount())
	}

	// And the park expires, so a provider that recovers is used again.
	clock.Advance(DefaultPark + time.Minute)
	if parked := rotation.Parked(); len(parked) != 0 {
		t.Fatalf("park did not expire: %+v", parked)
	}
	if _, err := rotation.Complete(context.Background(), Request{UserPrompt: "third"}); err != nil {
		t.Fatalf("third Complete: %v", err)
	}
	if limited.callCount() != callsBefore+1 {
		t.Errorf("recovered provider was called %d times, want %d", limited.callCount(), callsBefore+1)
	}
}

// A single failure must not remove an endpoint: one dropped connection is
// ordinary, and the rotation should not become the least reliable part of a
// run because of it.
func TestRotation_OneFailureDoesNotPark(t *testing.T) {
	flapping := deadProvider(t, "flaky")
	backup := newFakeProvider(t, "backup", http.StatusOK)

	rotation, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{flapping.provider(), backup.provider()},
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}

	if _, err := rotation.Complete(context.Background(), Request{UserPrompt: "hi"}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if parked := rotation.Parked(); len(parked) != 0 {
		t.Errorf("one failure parked the provider: %+v", parked)
	}
}

// A daily quota does not come back in half an hour, so a provider that
// declares it parks until the quota resets.
func TestRotation_Quota429ParksUntilTheNextDay(t *testing.T) {
	quota := newFakeProvider(t, "openrouter", http.StatusTooManyRequests)
	backup := newFakeProvider(t, "backup", http.StatusOK)

	clock := newFixedClock()
	rotation, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{
			{Name: "openrouter", BaseURL: quota.server.URL, Model: "m", Timeout: 5 * time.Second, Quota429MeansExhausted: true},
			backup.provider(),
		},
		ParkAfter: 1,
		Clock:     clock.Now,
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}

	if _, err := rotation.Complete(context.Background(), Request{UserPrompt: "hi"}); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	parked := rotation.Parked()
	if len(parked) != 1 {
		t.Fatalf("parked list is %+v, want one entry", parked)
	}
	want := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	if !parked[0].Until.Equal(want) {
		t.Errorf("park expires at %s, want %s", parked[0].Until, want)
	}

	// Half an hour is not enough for a daily quota.
	clock.Advance(time.Hour)
	if parked := rotation.Parked(); len(parked) != 1 {
		t.Errorf("quota park expired early: %+v", parked)
	}
}

// The same 429 from a provider that did not declare a daily quota is a burst
// limit, and a burst limit recovers quickly.
func TestRotation_Burst429ParksBriefly(t *testing.T) {
	limited := newFakeProvider(t, "cloud", http.StatusTooManyRequests)
	backup := newFakeProvider(t, "backup", http.StatusOK)

	clock := newFixedClock()
	rotation, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{limited.provider(), backup.provider()},
		ParkAfter: 1,
		Clock:     clock.Now,
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}

	if _, err := rotation.Complete(context.Background(), Request{UserPrompt: "hi"}); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	parked := rotation.Parked()
	if len(parked) != 1 {
		t.Fatalf("parked list is %+v, want one entry", parked)
	}
	if want := clock.Now().Add(DefaultPark); !parked[0].Until.Equal(want) {
		t.Errorf("park expires at %s, want %s", parked[0].Until, want)
	}
}

// --- acceptance: every provider parked -> one aggregated error ---

func TestRotation_EveryProviderParkedReturnsOneAggregateError(t *testing.T) {
	limited := newFakeProvider(t, "cloud", http.StatusTooManyRequests)
	alsoLimited := newFakeProvider(t, "backup", http.StatusTooManyRequests)

	rotation, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{limited.provider(), alsoLimited.provider()},
		ParkAfter: 1,
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}

	// Both endpoints are rate limited, so the first completion reports the
	// failures and parks both of them on the way out.
	if _, err := rotation.Complete(context.Background(), Request{UserPrompt: "hi"}); err == nil {
		t.Fatal("expected the first completion to fail")
	}
	if parked := rotation.Parked(); len(parked) != 2 {
		t.Fatalf("parked list is %+v, want both providers", parked)
	}

	// The second completion finds nothing to call, and says so once.
	_, err = rotation.Complete(context.Background(), Request{UserPrompt: "again"})
	if err == nil {
		t.Fatal("expected an error when every provider is parked, got nil")
	}
	if !errors.Is(err, ErrAllProvidersFailed) {
		t.Errorf("error %v does not wrap ErrAllProvidersFailed", err)
	}
	if !strings.Contains(err.Error(), "parked") {
		t.Errorf("error %v does not say the providers are parked", err)
	}

	// One error, not two: the run had one failure.
	if strings.Count(err.Error(), "all LLM providers failed") > 1 {
		t.Errorf("error aggregates more than one message: %v", err)
	}
	for _, name := range []string{"cloud", "backup"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %v does not name %s", err, name)
		}
	}
	// Neither endpoint was called a second time: the park is what stopped it.
	if limited.callCount() != 1 || alsoLimited.callCount() != 1 {
		t.Errorf("parked providers were called %d and %d times, want 1 each", limited.callCount(), alsoLimited.callCount())
	}
}

// Every endpoint unreachable produces the same single aggregate.
func TestRotation_NoProviderAvailableReturnsAggregate(t *testing.T) {
	first := deadProvider(t, "omlx")
	second := deadProvider(t, "cloud")

	rotation, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{first.provider(), second.provider()},
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}

	_, err = rotation.Complete(context.Background(), Request{UserPrompt: "hi"})
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	if !errors.Is(err, ErrAllProvidersFailed) {
		t.Errorf("error %v does not wrap ErrAllProvidersFailed", err)
	}
	// Both failures are described, so the operator can see which endpoints
	// were tried and what each said.
	for _, name := range []string{"omlx", "cloud"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %v does not name %s", err, name)
		}
	}
}

// --- acceptance: context cancellation propagates ---

func TestRotation_ContextCancellationPropagates(t *testing.T) {
	first := newFakeProvider(t, "omlx", http.StatusOK)
	second := newFakeProvider(t, "backup", http.StatusOK)

	rotation, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{first.provider(), second.provider()},
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err = rotation.Complete(ctx, Request{UserPrompt: "hi"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	// Cancellation is the caller leaving. Starting another completion would
	// only burn the deadline that is already gone.
	if first.callCount() != 0 || second.callCount() != 0 {
		t.Errorf("cancelled rotation called providers %d and %d times, want 0", first.callCount(), second.callCount())
	}
}

// A cancelled context is not a provider failure, so it must not park anything.
func TestRotation_CancellationDoesNotPark(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer slow.Close()

	rotation, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{{Name: "omlx", BaseURL: slow.URL, Model: "m", Timeout: 5 * time.Second}},
		ParkAfter: 1,
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go cancel()

	if _, err := rotation.Complete(ctx, Request{UserPrompt: "hi"}); err == nil {
		t.Fatal("expected an error from a cancelled context")
	}
	if parked := rotation.Parked(); len(parked) != 0 {
		t.Errorf("cancellation parked the provider: %+v", parked)
	}
}

// --- acceptance: a 4xx validation error does not fall back ---

func TestRotation_ClientErrorDoesNotFallBack(t *testing.T) {
	rejecting := newFakeProvider(t, "omlx", http.StatusBadRequest)
	backup := newFakeProvider(t, "backup", http.StatusOK)

	rotation, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{rejecting.provider(), backup.provider()},
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}

	_, err = rotation.Complete(context.Background(), Request{UserPrompt: "hi"})
	if err == nil {
		t.Fatal("expected an error for a 400, got nil")
	}
	if errors.Is(err, ErrAllProvidersFailed) {
		t.Errorf("a rejected request should be reported as itself, not as an outage: %v", err)
	}
	if !strings.Contains(err.Error(), "omlx") {
		t.Errorf("error %v does not name the provider that rejected it", err)
	}
	if !strings.Contains(err.Error(), "rejected the request") {
		t.Errorf("error %v does not say the request was rejected", err)
	}

	// The whole point: a wrong request is wrong everywhere, and quietly
	// answering with a different model would hide the mistake.
	if backup.callCount() != 0 {
		t.Errorf("backup was called %d times, want 0", backup.callCount())
	}
	if parked := rotation.Parked(); len(parked) != 0 {
		t.Errorf("a rejected request parked the provider: %+v", parked)
	}
}

// An unusable answer is reported rather than papered over by trying the next
// endpoint, which would answer with a different model's voice.
func TestRotation_UnusableAnswerDoesNotFallBack(t *testing.T) {
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(chatCompletionResponse{Choices: []choice{}})
	}))
	defer empty.Close()

	backup := newFakeProvider(t, "backup", http.StatusOK)

	rotation, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{{Name: "omlx", BaseURL: empty.URL, Model: "m", Timeout: 5 * time.Second}, backup.provider()},
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}

	_, err = rotation.Complete(context.Background(), Request{UserPrompt: "hi"})
	if err == nil {
		t.Fatal("expected an error for an empty completion, got nil")
	}
	if backup.callCount() != 0 {
		t.Errorf("backup was called %d times, want 0", backup.callCount())
	}
}

// --- acceptance: the wrapper is invisible to the stages ---

func TestRotation_IsInvisibleToTheStages(t *testing.T) {
	// The stages hold an llm.Client and know nothing else. Whatever the
	// rotation does internally, it has to satisfy that same interface with no
	// extra method calls and no extra types.
	first := deadProvider(t, "omlx")
	second := newFakeProvider(t, "cloud", http.StatusOK)

	rotation, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{first.provider(), second.provider()},
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}

	var client Client = rotation
	resp, err := client.Complete(context.Background(), Request{
		SystemPrompt: "write",
		UserPrompt:   "an article",
		Model:        "whatever-the-stage-asked-for",
		Temperature:  0.2,
	})
	if err != nil {
		t.Fatalf("Complete through the Client interface: %v", err)
	}
	if resp.Content == "" {
		t.Error("expected content through the Client interface")
	}
}

// The rotation overrides the model with the one the endpoint serves, because a
// caller that asks an endpoint for a model it does not serve is answered with
// a 404 from every endpoint in the list.
func TestRotation_ProviderModelWinsOverTheRequest(t *testing.T) {
	var gotModel string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatCompletionRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		gotModel = req.Model
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(chatCompletionResponse{
			Choices: []choice{{Message: message{Role: "assistant", Content: "ok"}}},
		})
	}))
	defer server.Close()

	rotation, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{{Name: "omlx", BaseURL: server.URL, Model: "the-model-this-box-serves", Timeout: 5 * time.Second}},
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}

	if _, err := rotation.Complete(context.Background(), Request{
		UserPrompt: "hi",
		Model:      "some-other-model",
	}); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotModel != "the-model-this-box-serves" {
		t.Errorf("endpoint was asked for %q, want the model it serves", gotModel)
	}
}

// The credential reaches the endpoint and never reaches a log line.
func TestRotation_NeverLogsTheCredential(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(chatCompletionResponse{
			Choices: []choice{{Message: message{Role: "assistant", Content: "ok"}}},
		})
	}))
	defer server.Close()

	var logged []string
	rotation, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{{Name: "cloud", BaseURL: server.URL, Model: "m", APIKey: "sk-supersecret-value", Timeout: 5 * time.Second}},
		Logf: func(format string, args ...any) {
			logged = append(logged, strings.TrimRight(fmt.Sprintf(format, args...), "\n"))
		},
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}

	if _, err := rotation.Complete(context.Background(), Request{UserPrompt: "hi"}); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	if len(logged) == 0 {
		t.Fatal("expected the accepted answer to be logged")
	}
	for _, line := range logged {
		if strings.Contains(line, "sk-supersecret-value") {
			t.Errorf("log line leaks the credential: %q", line)
		}
	}
	// The accepted answer must be recorded, with the provider and the model.
	joined := strings.Join(logged, "\n")
	for _, want := range []string{"cloud", "m", "answered"} {
		if !strings.Contains(joined, want) {
			t.Errorf("log does not mention %q: %q", want, joined)
		}
	}
}

// A 5xx falls back, because the endpoint is broken rather than the request.
func TestRotation_ServerErrorFallsBack(t *testing.T) {
	broken := newFakeProvider(t, "omlx", http.StatusInternalServerError)
	backup := newFakeProvider(t, "cloud", http.StatusOK)

	rotation, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{broken.provider(), backup.provider()},
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}

	resp, err := rotation.Complete(context.Background(), Request{UserPrompt: "hi"})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if !strings.Contains(resp.Content, "cloud") {
		t.Errorf("expected the fallback to answer, got %q", resp.Content)
	}
}

// --- construction validation ---

func TestRotation_RejectsAnEmptyList(t *testing.T) {
	if _, err := NewRotatingClient(RotationConfig{}); !errors.Is(err, ErrNoProviders) {
		t.Errorf("expected ErrNoProviders, got %v", err)
	}
}

func TestRotation_RejectsDuplicateNames(t *testing.T) {
	_, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{
			{Name: "cloud", BaseURL: "http://a/v1", Model: "m"},
			{Name: "cloud", BaseURL: "http://b/v1", Model: "m"},
		},
	})
	if err == nil {
		t.Fatal("expected an error for duplicate names")
	}
	if !strings.Contains(err.Error(), "duplicate") {
		t.Errorf("error %v does not say the names are duplicated", err)
	}
}

func TestRotation_RejectsAMissingNameOrBaseURL(t *testing.T) {
	if _, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{{BaseURL: "http://a/v1", Model: "m"}},
	}); err == nil {
		t.Error("expected an error for a provider with no name")
	}
	if _, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{{Name: "a", Model: "m"}},
	}); err == nil {
		t.Error("expected an error for a provider with no base URL")
	}
}

// A successful completion clears the failure count, so an endpoint that flaps
// is not parked by failures from an hour ago.
func TestRotation_SuccessClearsTheFailureCount(t *testing.T) {
	flapping := newFakeProvider(t, "flaky", http.StatusInternalServerError)
	backup := newFakeProvider(t, "backup", http.StatusOK)

	clock := newFixedClock()
	rotation, err := NewRotatingClient(RotationConfig{
		// Park after two, so one failure then a success must not park.
		Providers: []Provider{flapping.provider(), backup.provider()},
		ParkAfter: 2,
		Clock:     clock.Now,
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}

	// Force a failure, then a success, then another failure.
	rotation.failures["flaky"] = 1
	rotation.succeeded("flaky")
	if n := rotation.failures["flaky"]; n != 0 {
		t.Errorf("failure count after a success is %d, want 0", n)
	}
}

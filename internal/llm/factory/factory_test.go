package factory_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/llm"
	"github.com/Mundo-Dolphins/local-newsroom/internal/llm/factory"
)

// completionServer answers every chat completion with content, and records
// the bearer token of each request so a test can prove which credential an
// endpoint was called with.
func completionServer(t *testing.T, content string) (*httptest.Server, *[]string) {
	t.Helper()
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": content}}},
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

// TestBuild_RequiresAnEndpoint pins the failure mode that matters most: a
// caller with nothing configured is told what to configure, rather than
// getting a client that fails on the first request with an opaque error.
func TestBuild_RequiresAnEndpoint(t *testing.T) {
	client, err := factory.Build(factory.Settings{})
	if err == nil {
		t.Fatal("building with no endpoint succeeded; want the hint error")
	}
	if client != nil {
		t.Fatalf("a failed build returned a client: %v", client)
	}

	hint := factory.Settings{}.Hint()
	for _, want := range []string{"--llm-base-url", "OMLX_BASE_URL", "llm.base_url"} {
		if !strings.Contains(hint, want) {
			t.Errorf("hint %q does not mention %s", hint, want)
		}
	}
	if !strings.Contains(err.Error(), "no LLM endpoint configured") {
		t.Errorf("build error %q does not carry the hint", err)
	}
}

// TestBuild_ConfiguredIsAboutEndpointsNotCredentials records the deliberate
// rule that a keyless local endpoint is a working configuration. Requiring a
// credential would break the common local oMLX setup.
func TestBuild_ConfiguredIsAboutEndpointsNotCredentials(t *testing.T) {
	if (factory.Settings{}).Configured() {
		t.Error("empty settings report configured")
	}
	if !(factory.Settings{Providers: []llm.Provider{{Name: "local", BaseURL: "http://x/v1"}}}).Configured() {
		t.Error("a keyless endpoint reports unconfigured; want configured")
	}
}

// TestBuild_AnswersFromTheConfiguredEndpoint proves the built client actually
// talks to the endpoint, and with the rotation's model rather than the
// request's.
func TestBuild_AnswersFromTheConfiguredEndpoint(t *testing.T) {
	srv, got := completionServer(t, "the article")

	client, err := factory.Build(factory.Settings{
		Providers: []llm.Provider{{
			Name:    "local",
			BaseURL: srv.URL,
			Model:   "configured-model",
		}},
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	resp, err := client.Complete(context.Background(), llm.Request{
		SystemPrompt: "you are a writer",
		UserPrompt:   "write it",
		Model:        "whatever-the-stage-asked-for",
	})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if resp.Content != "the article" {
		t.Errorf("content = %q", resp.Content)
	}
	if len(*got) != 1 {
		t.Fatalf("the endpoint saw %d requests, want 1", len(*got))
	}
	if (*got)[0] != "" {
		t.Errorf("a keyless endpoint was called with %q", (*got)[0])
	}

	// The client is the rotation, so the run manifest can ask it what answered.
	recorder, ok := client.(llm.AnswerRecorder)
	if !ok {
		t.Fatal("the built client does not record its answers")
	}
	answer, ok := recorder.Answer()
	if !ok {
		t.Fatal("no answer recorded after a successful completion")
	}
	if answer.Provider != "local" {
		t.Errorf("provider = %q, want local", answer.Provider)
	}
	if answer.Model != "configured-model" {
		t.Errorf("model = %q, want configured-model", answer.Model)
	}
}

// TestBuild_OneEndpointIsStillThePlainClientBehaviour is the compatibility
// guarantee: the overwhelmingly common single-endpoint configuration must not
// change behaviour just because it is now expressed as a rotation.
func TestBuild_OneEndpointIsStillThePlainClientBehaviour(t *testing.T) {
	srv, _ := completionServer(t, "hello")

	settings := factory.Single(srv.URL, "m", "", 0)
	if !settings.Configured() {
		t.Fatal("Single produced unconfigured settings")
	}
	if len(settings.Providers) != 1 {
		t.Fatalf("Single produced %d providers, want 1", len(settings.Providers))
	}

	client, err := factory.Build(settings)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if _, err := client.Complete(context.Background(), llm.Request{UserPrompt: "hi"}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
}

// TestSingle_NoEndpointIsUnconfigured pins the empty case: a caller that has
// not set a base URL must get unconfigured settings, not a provider with an
// empty URL that would fail at request time.
func TestSingle_NoEndpointIsUnconfigured(t *testing.T) {
	if (factory.Single("", "m", "", 0)).Configured() {
		t.Error("Single with an empty base URL reports configured")
	}
}

// TestProviderNameFor covers the naming of endpoints that were never named.
// The name lands in logs and in the run manifest, so it has to be stable and
// credential-free.
func TestProviderNameFor(t *testing.T) {
	tests := []struct {
		baseURL string
		want    string
	}{
		{"http://localhost:8000/v1", "localhost:8000"},
		{"https://api.example.com/v1/chat", "api.example.com"},
		{"example.com", "example.com"},
		{"http://127.0.0.1:1234/", "127.0.0.1:1234"},
		{"https://user:secret@host/v1", "host"},
		{"", "llm"},
	}
	for _, tc := range tests {
		if got := factory.ProviderNameFor(tc.baseURL); got != tc.want {
			t.Errorf("ProviderNameFor(%q) = %q, want %q", tc.baseURL, got, tc.want)
		}
	}

	// A derived name must never carry the credential, because it is logged and
	// recorded for every completion.
	if name := factory.ProviderNameFor("https://user:secret@host/v1"); strings.Contains(name, "secret") {
		t.Errorf("derived name %q leaks the credential", name)
	}
}

// TestBuild_RejectsAnUnusableEndpoint pushes the rotation's construction
// validation through the factory, so every call site reports the same thing.
func TestBuild_RejectsAnUnusableEndpoint(t *testing.T) {
	_, err := factory.Build(factory.Settings{
		Providers: []llm.Provider{{Name: "only", BaseURL: ""}},
	})
	if err == nil {
		t.Fatal("a provider with no base URL built successfully")
	}
}

// TestSettings_ParkIsForwarded proves the resolved park settings actually
// reach the client: a rotation that ignored them would park on the wrong
// schedule and the operator's configuration would be a lie.
func TestSettings_ParkIsForwarded(t *testing.T) {
	dead := deadEndpoint(t)

	var lines []string
	client, err := factory.Build(factory.Settings{
		Providers: []llm.Provider{
			{Name: "down", BaseURL: dead, Model: "m"},
			{Name: "up", BaseURL: liveEndpoint(t, "ok"), Model: "m"},
		},
		Park:      45 * time.Minute,
		ParkAfter: 1,
		Logf:      func(format string, args ...any) { lines = append(lines, format) },
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if _, err := client.Complete(context.Background(), llm.Request{UserPrompt: "hi"}); err != nil {
		t.Fatalf("Complete: %v", err)
	}

	recorder := client.(llm.AnswerRecorder)
	answer, ok := recorder.Answer()
	if !ok || answer.Provider != "up" {
		t.Fatalf("answer = %+v, %v", answer, ok)
	}

	// ParkAfter 1 means the dead endpoint is parked after one failure, so a
	// second call must not try it again. Asserting on the park list rather than
	// on the log is what makes this non-vacuous: a client that kept retrying the
	// dead endpoint would still log, and still succeed via the backup.
	rotating, ok := client.(*llm.RotatingClient)
	if !ok {
		t.Fatalf("the built client is %T, want *llm.RotatingClient", client)
	}
	parked := rotating.Parked()
	if len(parked) != 1 || parked[0].Provider != "down" {
		t.Fatalf("parked = %+v, want exactly the dead endpoint", parked)
	}
	if !parked[0].Until.After(time.Now()) {
		t.Errorf("park expires in the past: %s", parked[0].Until)
	}

	// And the second call must reach only the live endpoint.
	before := len(lines)
	if _, err := client.Complete(context.Background(), llm.Request{UserPrompt: "hi"}); err != nil {
		t.Fatalf("second Complete: %v", err)
	}
	if len(lines) == before {
		t.Error("the second completion logged nothing")
	}
	second, _ := rotating.Answer()
	if len(second.Attempts) != 2 {
		t.Fatalf("attempts = %+v, want the skipped endpoint and the live one", second.Attempts)
	}
	// The parked endpoint is listed as skipped, with no error: it was never
	// called. A rotation that retried it would record a failure instead.
	if second.Attempts[0].Provider != "down" || second.Attempts[0].Err != nil || second.Attempts[0].Skipped == "" {
		t.Errorf("the parked endpoint was called again: %+v", second.Attempts[0])
	}
	if second.Provider != "up" {
		t.Errorf("answered by %q, want up", second.Provider)
	}
}

// deadEndpoint returns a URL nothing is listening on.
func deadEndpoint(t *testing.T) string {
	t.Helper()
	listener, err := netListen()
	if err != nil {
		t.Fatalf("reserving a port: %v", err)
	}
	return "http://" + listener
}

func liveEndpoint(t *testing.T, content string) string {
	t.Helper()
	srv, _ := completionServer(t, content)
	return srv.URL
}

// netListen reserves a loopback port and releases it, so the caller gets an
// address nothing is serving: a connection refused is an availability failure
// with no HTTP response, which is exactly the case the rotation exists for.
func netListen() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr, nil
}

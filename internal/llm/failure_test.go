package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The classification the rotation depends on is a closed allowlist, so the
// cases that must NOT fall back are as important as the ones that must.
func TestClassify(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want Failure
	}{
		{
			name: "no HTTP response at all",
			err:  Internal("connection failed: dial tcp: connection refused"),
			want: FailureUnavailable,
		},
		{
			name: "a client timeout looks like a connection failure",
			err:  Internal("connection failed: context deadline exceeded"),
			want: FailureUnavailable,
		},
		{
			name: "500",
			err:  withStatus(Internal("provider error"), http.StatusInternalServerError),
			want: FailureUnavailable,
		},
		{
			name: "503",
			err:  withStatus(Internal("service unavailable"), http.StatusServiceUnavailable),
			want: FailureUnavailable,
		},
		{
			name: "504",
			err:  withStatus(Internal("gateway timeout"), http.StatusGatewayTimeout),
			want: FailureUnavailable,
		},
		{
			name: "429 is a rate limit, whatever the body says",
			err:  withStatus(RateLimited("slow down"), http.StatusTooManyRequests),
			want: FailureUnavailable,
		},
		{
			name: "400 is the caller's mistake",
			err:  withStatus(Internal("bad request"), http.StatusBadRequest),
			want: FailureRequest,
		},
		{
			name: "401 is a credential problem, not an outage",
			err:  withStatus(Internal("unauthorized"), http.StatusUnauthorized),
			want: FailureRequest,
		},
		{
			name: "404 means the endpoint does not serve that model",
			err:  withStatus(Internal("endpoint not found"), http.StatusNotFound),
			want: FailureRequest,
		},
		{
			name: "a 200 whose body is not the shape we asked for",
			err:  withStatus(Internal("failed to parse response"), http.StatusOK),
			want: FailureRequest,
		},
		{
			name: "an empty completion",
			err:  errors.New("empty model response: no choices in response"),
			want: FailureRequest,
		},
		{
			name: "the caller leaving",
			err:  ContextCanceled("request canceled: context canceled"),
			want: FailureAbandoned,
		},
		{
			name: "a bare context cancellation",
			err:  context.Canceled,
			want: FailureAbandoned,
		},
		{
			name: "a bare deadline",
			err:  context.DeadlineExceeded,
			want: FailureAbandoned,
		},
		{
			name: "a cancellation wrapped by a caller",
			err:  fmt.Errorf("stage: %w", context.Canceled),
			want: FailureAbandoned,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Classify(tc.err); got != tc.want {
				t.Errorf("Classify(%v) = %s, want %s", tc.err, got, tc.want)
			}
		})
	}
}

// A cancellation wrapped inside a provider error is still a cancellation: the
// caller is gone and no other endpoint can change that.
func TestClassify_CancellationWinsOverTheProviderError(t *testing.T) {
	err := fmt.Errorf("stage: %w", ContextCanceled("request canceled: context canceled"))
	if got := Classify(err); got != FailureAbandoned {
		t.Errorf("Classify = %s, want %s", got, FailureAbandoned)
	}
}

// An error from somewhere else entirely describes the answer, not the endpoint,
// so it does not fall back.
func TestClassify_ForeignErrorDoesNotFallBack(t *testing.T) {
	if got := Classify(errors.New("something went wrong in the caller")); got != FailureRequest {
		t.Errorf("Classify = %s, want %s", got, FailureRequest)
	}
}

func TestIsAvailabilityFailure(t *testing.T) {
	if !IsAvailabilityFailure(Internal("connection failed")) {
		t.Error("a connection failure should be an availability failure")
	}
	if IsAvailabilityFailure(withStatus(Internal("unauthorized"), http.StatusUnauthorized)) {
		t.Error("a rejected credential should not be an availability failure")
	}
}

// The status has to survive the trip out of the client, not just the
// constructor, or the rotation is classifying on a field that is always zero.
func TestClient_PopulatesTheStatus(t *testing.T) {
	tests := []struct {
		name string
		code int
		want int
	}{
		{"bad request", http.StatusBadRequest, http.StatusBadRequest},
		{"unauthorized", http.StatusUnauthorized, http.StatusUnauthorized},
		{"not found", http.StatusNotFound, http.StatusNotFound},
		{"too many requests", http.StatusTooManyRequests, http.StatusTooManyRequests},
		{"internal", http.StatusInternalServerError, http.StatusInternalServerError},
		{"bad gateway", http.StatusBadGateway, http.StatusBadGateway},
		{"gateway timeout", http.StatusGatewayTimeout, http.StatusGatewayTimeout},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.code)
				_, _ = w.Write([]byte(`{"error":{"message":"nope","type":"test"}}`))
			}))
			defer server.Close()

			client := NewClient(Config{BaseURL: server.URL, Model: "m", Timeout: 5 * time.Second})
			_, err := client.Complete(context.Background(), Request{UserPrompt: "hi"})
			if err == nil {
				t.Fatal("expected an error")
			}

			var e Error
			if !errors.As(err, &e) {
				t.Fatalf("error %v is not an llm.Error", err)
			}
			if e.Status != tc.want {
				t.Errorf("status = %d, want %d", e.Status, tc.want)
			}
		})
	}
}

// A provider that never answers produces a zero status, which is what tells
// the rotation "there was no response to classify".
func TestClient_NoResponseLeavesTheStatusAtZero(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	addr := server.URL
	server.Close()

	client := NewClient(Config{BaseURL: addr, Model: "m", Timeout: 2 * time.Second})
	_, err := client.Complete(context.Background(), Request{UserPrompt: "hi"})
	if err == nil {
		t.Fatal("expected an error")
	}

	var e Error
	if !errors.As(err, &e) {
		t.Fatalf("error %v is not an llm.Error", err)
	}
	if e.Status != 0 {
		t.Errorf("status = %d, want 0 for a request that never got a response", e.Status)
	}
	if !IsAvailabilityFailure(err) {
		t.Errorf("an unreachable endpoint should be an availability failure, got %s", Classify(err))
	}
}

// A caller that leaves must not be confused with a slow provider.
func TestClient_CancellationIsNotAnAvailabilityFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, Model: "m", Timeout: 5 * time.Second})

	ctx, cancel := context.WithCancel(context.Background())
	go cancel()

	_, err := client.Complete(ctx, Request{UserPrompt: "hi"})
	if err == nil {
		t.Fatal("expected an error")
	}
	if got := Classify(err); got != FailureAbandoned {
		t.Errorf("Classify = %s, want %s", got, FailureAbandoned)
	}
}

// The default park length is part of the documented behaviour, so it has to be
// the value the rotation actually uses.
func TestRotation_DefaultsToTheDocumentedPark(t *testing.T) {
	rotation, err := NewRotatingClient(RotationConfig{
		Providers: []Provider{{Name: "a", BaseURL: "http://a/v1", Model: "m"}},
	})
	if err != nil {
		t.Fatalf("NewRotatingClient: %v", err)
	}
	if rotation.park != DefaultPark {
		t.Errorf("park = %s, want %s", rotation.park, DefaultPark)
	}
	if rotation.parkAfter != DefaultParkAfter {
		t.Errorf("parkAfter = %d, want %d", rotation.parkAfter, DefaultParkAfter)
	}
}

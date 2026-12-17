package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Config holds the configuration for the OpenAI-compatible client.
type Config struct {
	// BaseURL is the base URL of the API, e.g., "http://mac-studio:8000/v1"
	BaseURL string
	// Model is the model name to use for completions
	Model string
	// Timeout is the maximum duration for a single request
	Timeout time.Duration
	// APIKey is an optional API key for authentication
	APIKey string
}

// OpenAICompatClient is an OpenAI-compatible LLM client.
// It implements the Client interface by communicating with
// an OpenAI-compatible API endpoint (e.g., oMLX).
type OpenAICompatClient struct {
	config Config
	client *http.Client
}

// NewClient creates a new OpenAI-compatible client with the given configuration.
// The client uses a default HTTP timeout if config.Timeout is zero.
func NewClient(config Config) *OpenAICompatClient {
	timeout := config.Timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}

	return &OpenAICompatClient{
		config: config,
		client: &http.Client{
			Timeout: timeout,
		},
	}
}

// Complete performs a chat completion request to the OpenAI-compatible API.
//
// It sends a request with the given prompt and returns the generated content.
// The context can be used to cancel the request asynchronously.
//
// Errors are returned as typed llm.Error values:
//   - ContextCanceled: if the context is canceled or times out
//   - RateLimited: if the provider returns a 429 status
//   - Internal: for other HTTP errors or JSON parsing failures
//   - EmptyResponse: if the model returns no content (returned as a standard error)
func (c *OpenAICompatClient) Complete(ctx context.Context, req Request) (Response, error) {
	// Prepare the request body
	body := chatCompletionRequest{
		Model:       req.Model,
		Messages:    buildMessages(req),
		Temperature: c.buildTemperature(req.Temperature),
		MaxTokens:   c.buildMaxTokens(req.MaxOutputTokens),
	}

	jsonBody, err := json.Marshal(body)
	if err != nil {
		return Response{}, Internal("failed to marshal request: " + err.Error())
	}

	// Create the HTTP request
	url := c.config.BaseURL + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(jsonBody))
	if err != nil {
		return Response{}, Internal("failed to create request: " + err.Error())
	}

	// Set headers
	httpReq.Header.Set("Content-Type", "application/json")
	if c.config.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.config.APIKey)
	}

	// Execute the request
	resp, err := c.client.Do(httpReq)
	if err != nil {
		// Check for context cancellation
		if ctx.Err() != nil {
			return Response{}, ContextCanceled("request canceled: " + ctx.Err().Error())
		}
		// No response arrived at all. The status stays 0 so the rotation can
		// tell "the endpoint never answered" from "the endpoint answered and
		// said no".
		return Response{}, Internal("connection failed: " + err.Error())
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	// Handle non-2xx responses
	if resp.StatusCode != http.StatusOK {
		return Response{}, c.handleHTTPError(resp)
	}

	// Read response body
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return Response{}, Internal("failed to read response: " + err.Error())
	}

	// Parse response
	var chatResp chatCompletionResponse
	if err := json.Unmarshal(respBody, &chatResp); err != nil {
		return Response{}, Internal("failed to parse response: " + err.Error())
	}

	// Validate response content
	if len(chatResp.Choices) == 0 {
		return Response{}, errors.New("empty model response: no choices in response")
	}

	content := chatResp.Choices[0].Message.Content
	if content == "" {
		return Response{}, errors.New("empty model response: message content is empty")
	}

	return Response{Content: content}, nil
}

// buildMessages constructs the messages array from the request.
// System prompt becomes a system message, user prompt becomes a user message.
func buildMessages(req Request) []message {
	msgs := make([]message, 0, 2)

	if req.SystemPrompt != "" {
		msgs = append(msgs, message{
			Role:    "system",
			Content: req.SystemPrompt,
		})
	}

	if req.UserPrompt != "" {
		msgs = append(msgs, message{
			Role:    "user",
			Content: req.UserPrompt,
		})
	}

	// If both are empty, still send at least a user message to satisfy API requirements
	if len(msgs) == 0 {
		msgs = append(msgs, message{
			Role:    "user",
			Content: " ",
		})
	}

	return msgs
}

// buildTemperature returns the temperature value, clamped to [0, 2] range.
func (c *OpenAICompatClient) buildTemperature(temp float64) float64 {
	// OpenAI-compatible APIs typically expect temperature in [0, 2]
	// Default to 0.7 if zero or negative
	if temp <= 0 {
		return 0.7
	}
	// Clamp to reasonable range
	if temp > 2.0 {
		return 2.0
	}
	return temp
}

// buildMaxTokens returns the max_tokens value or nil if not specified.
func (c *OpenAICompatClient) buildMaxTokens(maxTokens int) *int {
	if maxTokens <= 0 {
		return nil
	}
	return &maxTokens
}

// handleHTTPError parses the HTTP error response and returns an appropriate error.
//
// Every error it builds carries the response status. That is the whole reason
// this function exists separately from the caller: the status is the only
// reliable signal for whether trying another provider could help, and it is
// about to be thrown away with the response.
func (c *OpenAICompatClient) handleHTTPError(resp *http.Response) error {
	// The body is capped, and the copy that reaches the error message is
	// capped again. A rotation logs every availability failure, so an
	// endpoint that answers with a megabyte of HTML would otherwise put a
	// megabyte of HTML into a log line per call.
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))

	// Try to parse provider-specific error
	var apiErr struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &apiErr) == nil && apiErr.Error.Message != "" {
		msg := apiErr.Error.Message
		switch resp.StatusCode {
		case http.StatusTooManyRequests:
			return withStatus(RateLimited(msg), resp.StatusCode)
		case http.StatusInternalServerError:
			return withStatus(Internal("provider error: "+msg), resp.StatusCode)
		case http.StatusUnauthorized:
			return withStatus(Internal("unauthorized: "+msg), resp.StatusCode)
		case http.StatusNotFound:
			return withStatus(Internal("endpoint not found: "+msg), resp.StatusCode)
		default:
			return withStatus(Internal(fmt.Sprintf("provider error (%d): %s", resp.StatusCode, msg)), resp.StatusCode)
		}
	}

	// Fallback to generic errors based on status code
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		return withStatus(RateLimited("rate limit exceeded"), resp.StatusCode)
	case http.StatusInternalServerError:
		return withStatus(Internal("internal server error"), resp.StatusCode)
	case http.StatusUnauthorized:
		return withStatus(Internal("unauthorized"), resp.StatusCode)
	case http.StatusNotFound:
		return withStatus(Internal("endpoint not found"), resp.StatusCode)
	default:
		errMsg := fmt.Sprintf("HTTP %d", resp.StatusCode)
		if snippet := errorBodySnippet(body); snippet != "" {
			errMsg += ": " + snippet
		}
		return withStatus(Internal(errMsg), resp.StatusCode)
	}
}

// withStatus stamps the HTTP status onto an error built by one of the code
// constructors, which know the message but not the response.
func withStatus(e Error, status int) Error {
	e.Status = status
	return e
}

// chatCompletionRequest represents the request body for /chat/completions.
type chatCompletionRequest struct {
	Model       string    `json:"model"`
	Messages    []message `json:"messages"`
	Temperature float64   `json:"temperature,omitempty"`
	MaxTokens   *int      `json:"max_tokens,omitempty"`
}

// message represents a chat message.
type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// chatCompletionResponse represents the response body from /chat/completions.
type chatCompletionResponse struct {
	Choices []choice `json:"choices"`
}

// choice represents a single choice in the response.
type choice struct {
	Message message `json:"message"`
}

// maxErrorBodyBytes caps how much of an error response is read.
const maxErrorBodyBytes = 8 << 10

// maxErrorMessageLen caps how much of that body reaches the error message.
const maxErrorMessageLen = 512

// errorBodySnippet returns the leading slice of an error response body, with
// the read cap marked when there was more.
//
// Providers answer failures with whatever they had to hand: a JSON envelope
// most of the time, an HTML error page from a proxy otherwise. Only the
// beginning is diagnostic, and the rest is noise that an operator has to
// scroll past.
func errorBodySnippet(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	if len(body) <= maxErrorMessageLen {
		return string(body)
	}
	return string(body[:maxErrorMessageLen]) + "... (truncated)"
}

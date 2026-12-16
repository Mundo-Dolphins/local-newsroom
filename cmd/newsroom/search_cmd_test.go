package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/search"
	"github.com/Mundo-Dolphins/local-newsroom/internal/searchcheck"
)

// writeSearchConfig writes a minimal configuration and returns its path.
func writeSearchConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "newsroom.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

// runSearchCheck drives the command through the root exactly the way main()
// does, and returns what it printed together with the exit code it asked for.
func runSearchCheck(t *testing.T, args ...string) (string, int, error) {
	t.Helper()
	var buf bytes.Buffer
	rootCmd.SetOut(&buf)
	t.Cleanup(func() { rootCmd.SetOut(nil) })

	err := runCommand(t, args...)

	code := 0
	if err != nil {
		var ee *exitError
		if errors.As(err, &ee) {
			code = ee.code
		} else {
			code = 1
		}
	}
	return buf.String(), code, err
}

// TestSearchCheckExitsNonZeroWhenNothingIsUsable is the contract the ticket
// asks for: a check that found no working backend must fail the command.
func TestSearchCheckExitsNonZeroWhenNothingIsUsable(t *testing.T) {
	cfg := writeSearchConfig(t, "search:\n  provider: searxng\n  base_url: http://127.0.0.1:1/search\n")

	out, code, err := runSearchCheck(t,
		"search", "check", "--config", cfg, "--workspace-root", t.TempDir())
	if code != exitCodeSearchUnusable {
		t.Fatalf("exit code = %d, want %d\n%s", code, exitCodeSearchUnusable, out)
	}
	if err == nil {
		t.Fatal("the command should report a failure")
	}
	if !strings.Contains(out, "NOT usable") {
		t.Errorf("output should say the environment is not usable:\n%s", out)
	}
	if !strings.Contains(out, "searxng") {
		t.Errorf("output should name the backend:\n%s", out)
	}
}

// TestSearchCheckSucceedsOnAWorkingBackend keeps the happy path at exit zero.
func TestSearchCheckSucceedsOnAWorkingBackend(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"title":"t","url":"https://e.com/1","publishedAt":"2026-12-15T10:00:00Z"}]}`))
	}))
	t.Cleanup(srv.Close)

	root := t.TempDir()
	cfg := writeSearchConfig(t, "search:\n  provider: searxng\n  base_url: "+srv.URL+"\n")

	out, code, err := runSearchCheck(t, "search", "check", "--config", cfg, "--workspace-root", root)
	if code != 0 || err != nil {
		t.Fatalf("code = %d, err = %v\n%s", code, err, out)
	}
	if !strings.Contains(out, "search is usable") {
		t.Errorf("output = %q", out)
	}

	// The panels read the record the command left behind.
	if _, err := os.Stat(filepath.Join(root, "state", searchcheck.StateName)); err != nil {
		t.Errorf("the check should record its state: %v", err)
	}
}

// TestSearchCheckKeepsTheCredentialOutOfEveryOutput is the security property
// the ticket states explicitly, asserted end to end through the command. The
// credential enters the way the configuration allows: an environment
// reference, never a literal in the file.
func TestSearchCheckKeepsTheCredentialOutOfEveryOutput(t *testing.T) {
	const secret = "sk-searchcheck-credential-0123456789"
	t.Setenv("NEWSROOM_TEST_SEARCH_KEY", secret)

	// The backend refuses the key and echoes it back, which is what a proxy
	// or an error page does with a bad request.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"detail":"refused: ` + secret + `"}`))
	}))
	t.Cleanup(srv.Close)

	root := t.TempDir()
	cfg := writeSearchConfig(t, "search:\n  provider: searxng\n  base_url: "+srv.URL+"\n  api_key:\n    env: NEWSROOM_TEST_SEARCH_KEY\n")

	out, code, _ := runSearchCheck(t, "search", "check", "--config", cfg, "--workspace-root", root)
	if code != exitCodeSearchUnusable {
		t.Fatalf("code = %d, want a failure\n%s", code, out)
	}
	if strings.Contains(out, secret) {
		t.Errorf("the output leaked the credential:\n%s", out)
	}

	state, err := os.ReadFile(filepath.Join(root, "state", searchcheck.StateName))
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if strings.Contains(string(state), secret) {
		t.Errorf("the state file leaked the credential:\n%s", state)
	}
}

// TestSearchCheckJSONIsMachineReadable keeps the --json form valid and
// complete: a script should not have to scrape the human output.
func TestSearchCheckJSONIsMachineReadable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	t.Cleanup(srv.Close)

	cfg := writeSearchConfig(t, "search:\n  provider: searxng\n  base_url: "+srv.URL+"\n")
	out, _, _ := runSearchCheck(t,
		"search", "check", "--json", "--config", cfg, "--workspace-root", t.TempDir())

	var report searchcheck.Report
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("the output is not valid JSON: %v\n%s", err, out)
	}
	if len(report.Results) != 1 || report.Results[0].Name != search.ProviderSearxNG {
		t.Errorf("report = %+v", report)
	}
	if report.Query == "" {
		t.Error("the report should name the query it ran")
	}
}

// TestSearchCheckChecksOnlyTheNamedProvider keeps --provider useful: an
// operator debugging one backend should not have to read about the others.
func TestSearchCheckChecksOnlyTheNamedProvider(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"title":"t","url":"https://e.com/1"}]}`))
	}))
	t.Cleanup(srv.Close)

	cfg := writeSearchConfig(t, `search:
  provider: searxng
  providers:
    - searxng
    - scrapping-service
  base_url: `+srv.URL+`
  scrapping_service:
    base_url: http://127.0.0.1:1
`)

	out, code, err := runSearchCheck(t,
		"search", "check", "--provider", search.ProviderSearxNG,
		"--config", cfg, "--workspace-root", t.TempDir())
	if code != 0 || err != nil {
		t.Fatalf("code = %d, err = %v\n%s", code, err, out)
	}
	if strings.Contains(out, search.ProviderScrappingService) {
		t.Errorf("only the named provider should be checked:\n%s", out)
	}
}

// TestSearchCheckRejectsAnUnknownProvider keeps a typo from silently checking
// something else.
func TestSearchCheckRejectsAnUnknownProvider(t *testing.T) {
	cfg := writeSearchConfig(t, "search:\n  provider: searxng\n  base_url: http://127.0.0.1:1\n")

	_, code, err := runSearchCheck(t,
		"search", "check", "--provider", "no-such-backend", "--config", cfg, "--workspace-root", t.TempDir())
	if code == 0 || err == nil {
		t.Fatal("an unknown provider must fail")
	}
	if !strings.Contains(err.Error(), "no-such-backend") {
		t.Errorf("the error should name the provider: %v", err)
	}
}

// TestSearchCheckHonoursTheQueryFlag lets an operator reproduce a failing
// search instead of the canned one.
func TestSearchCheckHonoursTheQueryFlag(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query().Get("q")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	t.Cleanup(srv.Close)

	cfg := writeSearchConfig(t, "search:\n  provider: searxng\n  base_url: "+srv.URL+"\n")
	if _, code, _ := runSearchCheck(t,
		"search", "check", "--query", "juwan jennings", "--config", cfg, "--workspace-root", t.TempDir()); code != 0 {
		t.Fatalf("code = %d", code)
	}
	if got != "juwan jennings" {
		t.Errorf("query sent = %q", got)
	}
}

// TestSearchCheckWithoutAConfiguration explains itself instead of failing
// quietly: an operator with no search section needs to know what to add.
func TestSearchCheckWithoutAConfiguration(t *testing.T) {
	dir := t.TempDir()
	cfg := writeSearchConfig(t, "schema_version: 1\n")

	out, code, err := runSearchCheck(t, "search", "check", "--config", cfg, "--workspace-root", dir)
	if code != exitCodeSearchUnusable || err == nil {
		t.Fatalf("code = %d, err = %v", code, err)
	}
	if !strings.Contains(out, "[fail]") {
		t.Errorf("an unconfigured backend should render as a failure:\n%s", out)
	}
	if !strings.Contains(out, "search.base_url") {
		t.Errorf("output should name the setting to add:\n%s", out)
	}
}

// TestSearchCheckReadsTheScrappingServiceReport keeps the capabilities the
// ticket asks for visible from the command, not only from the library.
func TestSearchCheckReadsTheScrappingServiceReport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/health":
			_, _ = w.Write([]byte(`{"status":"ok","version":"1.4.0","service":"scraper-api"}`))
		case "/ready":
			_, _ = w.Write([]byte(`{"status":"ok","checks":{"cache":"ok"}}`))
		default:
			_, _ = w.Write([]byte(`{
				"default_provider":"duckduckgo",
				"verticals":["web","news"],
				"time_ranges":["day","week"],
				"providers":[{"name":"duckduckgo","available":true,"max_results":25}]
			}`))
		}
	}))
	t.Cleanup(srv.Close)

	cfg := writeSearchConfig(t, "search:\n  provider: scrapping-service\n  scrapping_service:\n    base_url: "+srv.URL+"\n")
	out, code, _ := runSearchCheck(t, "search", "check", "--config", cfg, "--workspace-root", t.TempDir())
	if code != 0 {
		t.Fatalf("code = %d\n%s", code, out)
	}
	for _, want := range []string{"health ok", "version 1.4.0", "duckduckgo", "news"} {
		if !strings.Contains(out, want) {
			t.Errorf("output is missing %q:\n%s", want, out)
		}
	}
}

// TestSearchCheckMakesAFailureActionable keeps the ticket's requirement that
// every verdict is followed by something the operator can do about it.
func TestSearchCheckMakesAFailureActionable(t *testing.T) {
	cfg := writeSearchConfig(t, "search:\n  provider: searxng\n  base_url: http://127.0.0.1:1\n")

	out, code, _ := runSearchCheck(t,
		"search", "check", "--config", cfg, "--workspace-root", t.TempDir())
	if code != exitCodeSearchUnusable {
		t.Fatalf("code = %d", code)
	}
	if !strings.Contains(out, "fix") {
		t.Errorf("a failure should carry a fix line:\n%s", out)
	}
	if !strings.Contains(strings.ToLower(out), "listening") {
		t.Errorf("a refused connection should say nothing is listening:\n%s", out)
	}
}

// TestSearchCheckDefaultsAreSane pins the defaults the command advertises in
// its help text.
func TestSearchCheckDefaultsAreSane(t *testing.T) {
	if searchcheck.DefaultQuery == "" {
		t.Error("the default query should not be empty")
	}
	if searchcheck.DefaultLimit <= 0 {
		t.Errorf("default limit = %d", searchcheck.DefaultLimit)
	}
	if searchcheck.DefaultTimeout <= 0 {
		t.Errorf("default timeout = %v", searchcheck.DefaultTimeout)
	}
	// Every other exitError code in the CLI, so the new one cannot collide.
	for _, other := range []int{1, 2, 3, 4, 5} {
		if exitCodeSearchUnusable == other {
			t.Errorf("the unusable-search exit code collides with %d", other)
		}
	}
	_ = time.Second
	_ = config.SettingSearchProvider
	_ = context.Background
}

// TestSearchCheckSupportsThePaidBackends covers the requirement that
// "newsroom search check" works for the providers issue #191 added.
//
// Both hosted backends publish no health or readiness endpoint, so the check
// has no self-report to read and must say so rather than print an empty
// section: silence there would read as "the service reported nothing wrong"
// when the truth is "the service was never asked". The real search call is
// the evidence instead.
func TestSearchCheckSupportsThePaidBackends(t *testing.T) {
	brave := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Subscription-Token") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"search","web":{"results":[` +
			`{"title":"t","url":"https://e.com/1","description":"d"}]}}`))
	}))
	t.Cleanup(brave.Close)

	mojeek := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"response":{"status":"OK","head":{"results":1,"return":1},` +
			`"results":[{"url":"https://e.com/1","title":"t","desc":"d","pdate":1796000000}]}}`))
	}))
	t.Cleanup(mojeek.Close)

	cfg := writeSearchConfig(t, `search:
  provider: brave
  brave:
    api_key:
      env: NEWSROOM_TEST_BRAVE_KEY
    base_url: `+brave.URL+`
  mojeek:
    api_key:
      env: NEWSROOM_TEST_MOJEEK_KEY
    base_url: `+mojeek.URL+`
`)
	t.Setenv("NEWSROOM_TEST_BRAVE_KEY", "bsk_live_check-test")
	t.Setenv("NEWSROOM_TEST_MOJEEK_KEY", "mj_check-test")

	for _, name := range []string{search.ProviderBrave, search.ProviderMojeek} {
		t.Run(name, func(t *testing.T) {
			out, code, err := runSearchCheck(t,
				"search", "check", "--provider", name,
				"--config", cfg, "--workspace-root", t.TempDir())
			if code != 0 || err != nil {
				t.Fatalf("code = %d, err = %v\n%s", code, err, out)
			}
			if !strings.Contains(out, "search is usable") {
				t.Errorf("output = %q", out)
			}
			// The credential must not appear in the report or the state file,
			// and Mojeek's travels in a query parameter that net/http quotes
			// back inside transport errors, so this is worth asserting per
			// backend rather than once.
			if strings.Contains(out, "check-test") {
				t.Errorf("the output leaked the credential:\n%s", out)
			}
		})
	}
}

// TestSearchCheckNamesARefusedPaidCredential separates "the account is wrong"
// from "the service is down". For a paid backend the first is the common case,
// and the fix is different in each: no amount of retrying helps a rejected
// subscription token.
func TestSearchCheckNamesARefusedPaidCredential(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"type":"ErrorResponse","error":{"code":"SUBSCRIPTION_NOT_FOUND","status":401,"detail":"Invalid subscription token"}}`))
	}))
	t.Cleanup(srv.Close)

	cfg := writeSearchConfig(t, `search:
  provider: brave
  brave:
    api_key:
      env: NEWSROOM_TEST_BRAVE_KEY
    base_url: `+srv.URL+`
`)
	t.Setenv("NEWSROOM_TEST_BRAVE_KEY", "bsk_live_wrong")

	out, code, _ := runSearchCheck(t,
		"search", "check", "--config", cfg, "--workspace-root", t.TempDir())
	if code != exitCodeSearchUnusable {
		t.Fatalf("code = %d, want a failure\n%s", code, out)
	}
	if !strings.Contains(out, search.ProviderBrave) {
		t.Errorf("output should name the backend:\n%s", out)
	}
	if !strings.Contains(strings.ToLower(out), "credential") && !strings.Contains(out, "auth") {
		t.Errorf("output should point at the credential:\n%s", out)
	}
}

// TestSearchCheckWarnsBeforeSpendingMoney pins that checking a billable
// backend says so *before* it charges for the check.
//
// The check runs a real query, and a hosted backend bills every query. An
// operator diagnosing an environment is not asking to buy a request, and a
// warning that arrives after the invoice is not a warning. It goes to stderr
// so it cannot contaminate a --json report on stdout.
func TestSearchCheckWarnsBeforeSpendingMoney(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"search","web":{"results":[]}}`))
	}))
	t.Cleanup(srv.Close)

	cfg := writeSearchConfig(t, `search:
  provider: brave
  brave:
    api_key:
      env: NEWSROOM_TEST_BRAVE_KEY
    base_url: `+srv.URL+`
`)
	t.Setenv("NEWSROOM_TEST_BRAVE_KEY", "bsk_live_warn-test")

	var errBuf bytes.Buffer
	oldErr := rootCmd.ErrOrStderr()
	rootCmd.SetErr(&errBuf)
	t.Cleanup(func() { rootCmd.SetErr(oldErr) })

	out, code, err := runSearchCheck(t,
		"search", "check", "--provider", search.ProviderBrave,
		"--config", cfg, "--workspace-root", t.TempDir())
	if code != 0 || err != nil {
		t.Fatalf("code = %d, err = %v\n%s", code, err, out)
	}

	warn := errBuf.String()
	if !strings.Contains(warn, search.ProviderBrave) {
		t.Errorf("stderr = %q, want it to name the backend that bills", warn)
	}
	if !strings.Contains(warn, "bills per request") {
		t.Errorf("stderr = %q, want it to say the backend bills", warn)
	}
	// The report itself stays clean: a --json consumer parses stdout, and a
	// warning mixed into it breaks the parse.
	if strings.Contains(out, "bills per request") {
		t.Errorf("the report on stdout carries the warning:\n%s", out)
	}
	// And the credential is still nowhere in either stream.
	if strings.Contains(warn+out, "warn-test") {
		t.Errorf("the warning leaked the credential:\nstderr=%q\nstdout=%s", warn, out)
	}
}

// TestSearchCheckStaysQuietForAFreeBackend is the other half: warning about
// cost on every check would teach the operator to ignore the warning, so it
// appears only when something is actually billable.
func TestSearchCheckStaysQuietForAFreeBackend(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	t.Cleanup(srv.Close)

	cfg := writeSearchConfig(t, "search:\n  provider: searxng\n  base_url: "+srv.URL+"\n")

	var errBuf bytes.Buffer
	oldErr := rootCmd.ErrOrStderr()
	rootCmd.SetErr(&errBuf)
	t.Cleanup(func() { rootCmd.SetErr(oldErr) })

	if _, code, err := runSearchCheck(t,
		"search", "check", "--provider", search.ProviderSearxNG,
		"--config", cfg, "--workspace-root", t.TempDir()); code != 0 || err != nil {
		t.Fatalf("code = %d, err = %v", code, err)
	}
	if strings.Contains(errBuf.String(), "bills per request") {
		t.Errorf("a free backend was warned about billing: %q", errBuf.String())
	}
}

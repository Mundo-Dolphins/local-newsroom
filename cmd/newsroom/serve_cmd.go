package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/Mundo-Dolphins/local-newsroom/internal/app"
	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/Mundo-Dolphins/local-newsroom/internal/sourceimport"
	"github.com/Mundo-Dolphins/local-newsroom/internal/webapi"
	"github.com/Mundo-Dolphins/local-newsroom/internal/webui"
)

// serveCmd is the "newsroom serve" subcommand (issue #173): the
// long-running local HTTP host for the web UI. It runs the shared,
// UI-agnostic application service (internal/app) behind an HTTP surface —
// the same service the TUI drives — and adds no pipeline logic of its own.
var serveCmd = &cobra.Command{
	Use:   "serve",
	Short: "Start the local HTTP server (host for the web UI)",
	Long: `Start the newsroom HTTP server: the long-running local host for the web UI.

The server binds to the loopback interface by default (127.0.0.1:8787).
A non-loopback address requires --allow-remote and a token configured as an
environment reference (server.token: {env: NEWSROOM_WEB_TOKEN}); a literal
secret in the config file is rejected at load time, and the token never
appears in logs.

On SIGINT/SIGTERM the server shuts down gracefully and stops any in-flight
run, recording it as cancelled (resumable) — the same semantics the TUI
applies when it quits.`,
	Example: `  newsroom serve
  newsroom serve --addr 127.0.0.1:9000 --workspace main`,
	RunE: doServe,
}

// serveFlags holds the flags for the serve command.
type serveFlags struct {
	addr         string
	workspace    string
	root         string
	allowRemote  bool
	allowedHosts []string
}

// sf are the serve command flags.
var sf serveFlags

const (
	// serveShutdownGrace bounds the HTTP shutdown (and the in-flight run
	// drain) after a shutdown signal.
	serveShutdownGrace = 10 * time.Second
	// serveReadHeaderTimeout bounds how long a client may take to send its
	// request headers, so slowloris-style connections cannot pile up.
	serveReadHeaderTimeout = 10 * time.Second
	// serveReadTimeout bounds how long a client may take to send its request
	// body. Every body the API accepts is small (issue #180), so a client that
	// dribbles bytes is refused rather than held.
	serveReadTimeout = 30 * time.Second
	// serveIdleTimeout bounds how long an idle keep-alive connection stays
	// open, so a leaked connection does not pin a goroutine forever.
	serveIdleTimeout = 2 * time.Minute
)

func init() {
	f := serveCmd.Flags()
	f.StringVar(&sf.addr, "addr", "", "listen address (default: server.addr, then 127.0.0.1:8787)")
	f.StringVar(&sf.workspace, "workspace", "default", "workspace name the served runs belong to")
	f.StringVar(&sf.root, "workspace-root", ".newsroom", "workspace root directory")
	f.BoolVar(&sf.allowRemote, "allow-remote", false, "allow binding a non-loopback address (also requires server.token)")
	f.StringArrayVar(&sf.allowedHosts, "allowed-host", nil, "extra Host header the server answers (repeatable; needed when binding a wildcard address and reaching it by name)")
	rootCmd.AddCommand(serveCmd)
}

// doServe starts the server and blocks until a shutdown signal.
func doServe(cmd *cobra.Command, _ []string) error {
	addr, token, a, err := serveSetup(cmd)
	if err != nil {
		return err
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listening on %s: %s", addr, run.RedactSecrets(err.Error()))
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// One session drives both halves: the HTTP surface starts publication
	// cycles through it, and shutdown waits for the cycles it owns.
	session := &tuiApp{App: a}
	handler, err := serveHandler(session, token, serveHostPolicy(ln.Addr().String(), addr, sf.allowedHosts))
	if err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(out, "newsroom serve: listening on http://%s (workspace %q)\n", ln.Addr(), sf.workspace)
	if err := serveUntilSignal(ctx, ln, handler, session, cmd.ErrOrStderr()); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(out, "newsroom serve: stopped")
	return nil
}

// serveSetup resolves the listen address and the bearer token through the
// same configuration chain as every other command, enforces the bind policy,
// and builds the shared application service. It returns the resolved address
// and token plus the service the HTTP surface drives.
func serveSetup(cmd *cobra.Command) (addr, token string, a *app.App, err error) {
	addr, _, err = appConfig.Resolve(config.SettingServerAddr, flagOverride(cmd, "addr"))
	if err != nil {
		return "", "", nil, fmt.Errorf("resolving server.addr: %w", err)
	}
	token, _, err = appConfig.Resolve(config.SettingServerToken, config.Override{})
	if err != nil {
		return "", "", nil, fmt.Errorf("resolving server.token: %w", err)
	}
	if err := validateServePolicy(addr, sf.allowRemote, token != ""); err != nil {
		return "", "", nil, err
	}
	a, err = app.New(app.Options{
		Config:        appConfig,
		WorkspaceRoot: sf.root,
		WorkspaceName: sf.workspace,
	})
	if err != nil {
		return "", "", nil, err
	}
	return addr, token, a, nil
}

// validateServePolicy enforces the bind policy: loopback binds always; a
// non-loopback address requires --allow-remote and a configured token.
func validateServePolicy(addr string, allowRemote, hasToken bool) error {
	if isLoopbackAddr(addr) {
		return nil
	}
	if !allowRemote {
		return fmt.Errorf("%s is not a loopback address: pass --allow-remote (and configure server.token) to bind it", addr)
	}
	if !hasToken {
		return fmt.Errorf("%s is a non-loopback address: binding it requires a token (server.token: {env: NEWSROOM_WEB_TOKEN})", addr)
	}
	return nil
}

// isLoopbackAddr reports whether the listen address binds only the loopback
// interface. An empty host binds every interface, so it is NOT loopback.
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "" {
		return false // all interfaces
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// serveHostPolicy builds the Host allowlist of the served surface (issue
// #180): the loopback names, the host the server bound and the host it was
// configured to bind, plus whatever --allowed-host named.
//
// A wildcard bind (0.0.0.0, ::) contributes no host, so reaching such a
// server by its LAN address or name needs --allowed-host: the alternative —
// answering any Host — is exactly the DNS-rebinding hole the allowlist closes.
func serveHostPolicy(listenAddr, configured string, extra []string) webapi.HostPolicy {
	hosts := []string{"127.0.0.1", "::1", "localhost"}
	if h, _, err := net.SplitHostPort(listenAddr); err == nil {
		hosts = append(hosts, h)
	}
	if host, _, err := net.SplitHostPort(configured); err == nil {
		hosts = append(hosts, host)
	}
	return webapi.NewHostPolicy(append(hosts, extra...)...)
}

// serveHandler builds the HTTP surface: /healthz, the /api/v1 read API
// (issue #174), the review and publication routes (issue #179) and the
// embedded single-page application (issue #176), which is registered on "/" so
// it answers every path the API does not own. When a token is configured every
// path except /healthz requires the bearer token.
//
// The whole surface is behind the security policy of issue #180 — response
// headers, the Host allowlist and the request-body bound — and the policy is
// the outermost layer, so even a 401 carries the headers.
func serveHandler(session *tuiApp, token string, hosts webapi.HostPolicy) (http.Handler, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})
	// The publication surface is the same one the terminal UI drives: which
	// cycle is in flight, and whose approval is pending, is session state —
	// the browser gets no second copy of it.
	//
	// Every state-changing route — approving a publication above all — is
	// behind the API's own same-origin guard (issue #179).
	// The import surface is offered only when an archive is configured: a
	// newsroom with no archive answers 501 rather than accepting a batch and
	// refusing every record in it.
	var sources webapi.SourceImporter
	if session.ArchiveConfigured() {
		sources = &appSourceImporter{app: session.App}
	}
	webapi.MountSources(mux, session.App, newWebPublication(session), sources)
	// The review surface's callback route answers a button press from a run
	// message (issue #250). It is mounted only when a surface is configured:
	// a newsroom with no Telegram answers 501 rather than offering a route
	// that refuses every callback.
	if n := session.Notifier(); n != nil {
		webapi.MountCallback(mux, session.App, n)
	}
	// The SPA is the fallback: deep links, refreshes and unknown client-side
	// routes all render the app. "/" is the least specific pattern Go's mux
	// knows, so every API route keeps precedence over it.
	spa, err := webui.Handler()
	if err != nil {
		return nil, fmt.Errorf("loading the web UI: %w", err)
	}
	mux.Handle("/", spa)
	if token == "" {
		return webapi.Security(webapi.SecurityPolicy{Hosts: hosts}, mux), nil
	}
	guarded := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			mux.ServeHTTP(w, r)
			return
		}
		if !serveAuthorized(r, token) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="newsroom"`)
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
	return webapi.Security(webapi.SecurityPolicy{Hosts: hosts}, guarded), nil
}

// serveAuthorized reports whether the request carries the configured bearer
// token (issue #180).
//
// Both sides are hashed before the constant-time comparison, so neither the
// outcome nor the *length* of the token can be recovered by measuring the
// response: a direct comparison of the raw strings returns early when the
// lengths differ.
func serveAuthorized(r *http.Request, token string) bool {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return false
	}
	gotSum := sha256.Sum256([]byte(got))
	wantSum := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(gotSum[:], wantSum[:]) == 1
}

// The application service satisfies the read API's narrow interface.
var _ webapi.Service = (*app.App)(nil)

// serveUntilSignal serves handler on ln until ctx is cancelled, then drains
// HTTP connections and stops any in-flight run — recording it as cancelled
// and resumable, exactly like the TUI does on quit. Serve errors that are
// not shutdowns are reported to errW (redacted, never with the request body
// or credentials).
func serveUntilSignal(ctx context.Context, ln net.Listener, handler http.Handler, session *tuiApp, errW io.Writer) error {
	// WriteTimeout is deliberately absent: the event stream of issue #175 is
	// long-lived by design, and a server-wide write deadline would cut it.
	// What bounds a stream instead is sseMaxIdle, the stream bound of issue
	// #180 and the shutdown grace below.
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: serveReadHeaderTimeout,
		ReadTimeout:       serveReadTimeout,
		IdleTimeout:       serveIdleTimeout,
	}
	served := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			served <- fmt.Errorf("http server: %s", run.RedactSecrets(err.Error()))
			return
		}
		served <- nil
	}()

	<-ctx.Done()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), serveShutdownGrace)
	defer cancel()
	shutdownErr := srv.Shutdown(shutdownCtx)

	// Stop any in-flight run and give it the same bounded grace period the
	// TUI applies on quit: the run is recorded as cancelled and stays
	// resumable. A publication cycle that is mid-flight is stopped the same
	// way — its state is persisted, so nothing it had not finished is lost
	// and nothing half-written is left behind.
	session.WaitInFlight()
	session.waitInFlightPublication()

	// Report whichever came first: a serve failure, or the shutdown error.
	if err := <-served; err != nil {
		_, _ = fmt.Fprintln(errW, "warning:", err)
	}
	if shutdownErr != nil {
		_, _ = fmt.Fprintf(errW, "warning: HTTP shutdown: %s\n", run.RedactSecrets(shutdownErr.Error()))
		return shutdownErr
	}
	return nil
}

// appSourceImporter bridges the web API's import route onto the application.
//
// The API layer describes the request in wire terms — a payload, an origin, a
// dry run — and the application owns the pipeline that reads it, so an import
// over HTTP chunks and embeds exactly as `newsroom archive import` does.
type appSourceImporter struct {
	app *app.App
}

// ImportSources imports a batch a collector sent.
func (i *appSourceImporter) ImportSources(ctx context.Context, req webapi.SourceImportRequest) (webapi.SourceImportResponse, error) {
	res, err := i.app.ImportSources(ctx, app.SourceImportRequest{
		Payload: []byte(req.Records),
		Format:  req.Format,
		Origin:  req.Origin,
		DryRun:  req.DryRun,
		Embed:   true,
	})
	if err != nil {
		return webapi.SourceImportResponse{}, err
	}
	return webapi.SourceImportResponse{
		Origin:            res.Origin,
		DryRun:            res.DryRun,
		Accepted:          res.Accepted,
		Imported:          res.Imported,
		Updated:           res.Updated,
		Unchanged:         res.Unchanged,
		Skipped:           res.Skipped,
		NotEmbedded:       res.NotEmbedded,
		Rejected:          len(res.Rejections),
		Rejections:        sourceRejections(res.Rejections),
		EmbeddingFailures: sourceRejections(res.EmbeddingFailures),
	}, nil
}

// sourceRejections projects import rejections onto the wire type.
func sourceRejections(in []sourceimport.Rejection) []webapi.RejectionResponse {
	out := make([]webapi.RejectionResponse, 0, len(in))
	for _, rej := range in {
		out = append(out, webapi.RejectionResponse{
			Position: rej.Position,
			URL:      rej.URL,
			Code:     rej.Code,
			Reason:   rej.Reason,
		})
	}
	return out
}

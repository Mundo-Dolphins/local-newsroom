package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/run"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestValidateAddr covers the listen-address validator behind
// `server.addr` (issue #173): only the host:port form and a usable port are
// enforced here, because the loopback/remote policy belongs to the serve
// command. Bracketed IPv6 hosts must parse, not look like a missing port.
func TestValidateAddr(t *testing.T) {
	valid := []string{
		"",                   // unset: fall back to the built-in default
		"127.0.0.1:8787",     // default loopback bind
		"localhost:9000",     // loopback name
		"[::1]:8787",         // IPv6 loopback
		"[2001:db8::1]:8080", // bracketed IPv6 literal
		"0.0.0.0:8787",       // all interfaces (policy-checked later)
		":8787",              // empty host (policy-checked later)
		"192.168.1.10:8787",  // LAN address (policy-checked later)
		"web.local:65535",    // highest valid port
	}
	for _, raw := range valid {
		t.Run("valid/"+raw, func(t *testing.T) {
			assert.NoError(t, validateAddr(raw))
		})
	}

	invalid := map[string]string{
		"127.0.0.1":       "missing port",
		"8787":            "missing port",
		"127.0.0.1:abc":   "non-numeric port",
		"127.0.0.1:0":     "port zero",
		"127.0.0.1:-1":    "negative port",
		"127.0.0.1:65536": "port out of range",
		"::1:8787":        "unbracketed IPv6 host",
		"[::1]8787":       "bracketed host without port",
		"127.0.0.1::8787": "empty port",
	}
	for raw, want := range invalid {
		t.Run("invalid/"+raw, func(t *testing.T) {
			err := validateAddr(raw)
			require.Error(t, err, want)
			assert.Contains(t, err.Error(), raw)
		})
	}
}

// TestServerSettingsDefaults pins the server defaults and the env references
// `newsroom serve` relies on.
func TestServerSettingsDefaults(t *testing.T) {
	cfg := New(nil, "")

	addr, src, err := cfg.Resolve(SettingServerAddr, Override{})
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:8787", addr)
	assert.Equal(t, "default", src)

	token, src, err := cfg.Resolve(SettingServerToken, Override{})
	require.NoError(t, err)
	assert.Empty(t, token)
	assert.Equal(t, "unset", src)

	// The token comes from the referenced environment variable, and the
	// source names that variable.
	t.Setenv("NEWSROOM_WEB_TOKEN", "t")
	token, src, err = cfg.Resolve(SettingServerToken, Override{})
	require.NoError(t, err)
	assert.Equal(t, "t", token)
	assert.Contains(t, src, "NEWSROOM_WEB_TOKEN")
}

// TestServerAddrPrecedence proves the same configuration chain as
// `newsroom tui`: flag > environment > config file > default.
func TestServerAddrPrecedence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "newsroom.yaml")
	content := "server:\n  addr: 127.0.0.1:9100\n  token:\n    env: TEST_SERVE_TOKEN\n"
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	f, err := Load(path)
	require.NoError(t, err)
	cfg := New(f, path)

	// Config file.
	addr, src, err := cfg.Resolve(SettingServerAddr, Override{})
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:9100", addr)
	assert.Equal(t, "config", src)

	// Environment beats the file.
	t.Setenv("NEWSROOM_SERVER_ADDR", "127.0.0.1:9200")
	addr, src, err = cfg.Resolve(SettingServerAddr, Override{})
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:9200", addr)
	assert.Equal(t, "env:NEWSROOM_SERVER_ADDR", src)

	// A CLI flag beats both.
	addr, src, err = cfg.Resolve(SettingServerAddr, Override{Value: "127.0.0.1:9300", Changed: true})
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:9300", addr)
	assert.Equal(t, "cli", src)
}

// TestServerTokenIsEnvReferenceOnly proves a literal secret in
// `server.token` is rejected at load time, like every other credential.
func TestServerTokenIsEnvReferenceOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "newsroom.yaml")
	content := "server:\n  token: literal-web-token\n"
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	_, err := Load(path)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrSecretInConfig)
}

// TestServerSettingsInEffective proves `config show` (Effective) lists the
// new settings and never prints the token value.
func TestServerSettingsInEffective(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "newsroom.yaml")
	content := "server:\n  addr: 127.0.0.1:9100\n  token:\n    env: TEST_SERVE_TOKEN\n"
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	f, err := Load(path)
	require.NoError(t, err)
	cfg := New(f, path)
	t.Setenv("TEST_SERVE_TOKEN", "super-secret-value")

	byKey := map[string]EffectiveEntry{}
	for _, e := range cfg.Effective(nil) {
		byKey[e.Key] = e
	}

	addr, ok := byKey[SettingServerAddr]
	require.True(t, ok, "config show must list server.addr")
	assert.Equal(t, "127.0.0.1:9100", addr.Value)

	token, ok := byKey[SettingServerToken]
	require.True(t, ok, "config show must list server.token")
	assert.NotContains(t, token.Value, "super-secret-value")
	// A resolved secret renders as the redaction placeholder, never as a value.
	assert.Equal(t, run.RedactedPlaceholder, token.Value)

	// The token must also stay out of the run-manifest config snapshot.
	snap, err := cfg.Snapshot(nil)
	require.NoError(t, err)
	val, exists := snap.Get(SettingServerToken)
	if exists {
		assert.Equal(t, run.RedactedPlaceholder, val)
	}
	assert.NotContains(t, string(mustJSON(t, snap)), "super-secret-value")
}

// mustJSON marshals v for assertion messages.
func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

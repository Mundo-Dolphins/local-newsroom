package factory

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
)

// resolver builds a resolver over a map, the way the config chain does.
func resolver(values map[string]string) func(string) (string, error) {
	return func(name string) (string, error) {
		v, ok := values[name]
		if !ok {
			return "", errors.New("not set: " + name)
		}
		return v, nil
	}
}

func TestBuild_RefusesANotifierThatWasNeverTurnedOn(t *testing.T) {
	n, err := Build(Settings{})
	if n != nil {
		t.Error("a disabled surface must not build a notifier")
	}
	if !errors.Is(err, ErrDisabled) {
		t.Fatalf("err = %v, want %v", err, ErrDisabled)
	}
}

func TestBuild_RefusesASurfaceTurnedOnWithoutItsCredential(t *testing.T) {
	cases := []struct {
		name string
		s    Settings
		want string
	}{
		{"no token", Settings{Enabled: true, ChatID: "1"}, "notify.bot_token"},
		{"no chat", Settings{Enabled: true, BotToken: "1234:x"}, "notify.chat_id"},
		{"neither", Settings{Enabled: true}, "notify.bot_token"},
		{"blank token", Settings{Enabled: true, BotToken: "   ", ChatID: "1"}, "notify.bot_token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n, err := Build(tc.s)
			if n != nil {
				t.Error("an incomplete surface must not build a notifier")
			}
			if !errors.Is(err, ErrIncomplete) {
				t.Fatalf("err = %v, want %v", err, ErrIncomplete)
			}
			// The operator has to be told which of the two they forgot.
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to name %q", err, tc.want)
			}
		})
	}
}

func TestBuild_NeverQuotesTheCredential(t *testing.T) {
	// A refused build is logged. The refusal names the setting, never the
	// secret that was in it.
	_, err := Build(Settings{Enabled: true, BotToken: "1234:secret", ChatID: " "})
	if err == nil {
		t.Fatal("a chatless surface must be refused")
	}
	if strings.Contains(err.Error(), "1234:secret") {
		t.Errorf("the token is in the error: %v", err)
	}
}

func TestBuild_SaysNothingAboutBeingOffWhenItIsOn(t *testing.T) {
	off := Settings{}.Hint()
	on := Settings{Enabled: true}.Hint()
	if off == on {
		t.Error("the hint must differ between an off surface and an on one")
	}
	if !strings.Contains(off, "notify.enabled") {
		t.Errorf("the off hint must name the key that turns it on: %q", off)
	}
	if !strings.Contains(on, "NEWSROOM_TELEGRAM_BOT_TOKEN") {
		t.Errorf("the on hint must name the environment variable: %q", on)
	}
}

func TestBuild_CarriesTheSettingsIntoTheNotifier(t *testing.T) {
	n, err := Build(Settings{
		Enabled:     true,
		BotToken:    "1234:x",
		ChatID:      "-100123",
		BaseURL:     "https://example.test",
		Timeout:     5 * time.Second,
		CallbackTTL: 2 * time.Hour,
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if n.ChatID() != "-100123" {
		t.Errorf("chat = %q", n.ChatID())
	}
	if n.TTL() != 2*time.Hour {
		t.Errorf("TTL = %v", n.TTL())
	}
}

func TestConfigured_IsWhatTheRunPathAsks(t *testing.T) {
	cases := []struct {
		s    Settings
		want bool
	}{
		{Settings{}, false},
		{Settings{Enabled: true}, false},
		{Settings{Enabled: true, BotToken: "1234:x"}, false},
		{Settings{Enabled: true, BotToken: "1234:x", ChatID: "1"}, true},
	}
	for _, tc := range cases {
		if got := tc.s.Configured(); got != tc.want {
			t.Errorf("Configured(%+v) = %v, want %v", tc.s, got, tc.want)
		}
	}
}

func TestFromConfig_IsOffWhenNothingIsConfigured(t *testing.T) {
	if _, err := FromConfig(nil, nil); !errors.Is(err, ErrDisabled) {
		t.Fatalf("err = %v, want %v", err, ErrDisabled)
	}
	empty, err := config.LoadBytes([]byte(""), "<bytes>")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	if _, err := FromConfig(config.New(empty, ""), nil); !errors.Is(err, ErrDisabled) {
		t.Fatalf("err = %v, want %v", err, ErrDisabled)
	}
}

func TestFromConfig_IsOffWithAnEmptyConfigFile(t *testing.T) {
	empty, err := config.LoadBytes([]byte(""), "<bytes>")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	if _, err := FromConfig(config.New(empty, ""), nil); !errors.Is(err, ErrDisabled) {
		t.Fatalf("err = %v, want %v", err, ErrDisabled)
	}
}

func TestFromConfig_ReadsTheConfigurationChain(t *testing.T) {
	file := []byte(`
notify:
  enabled: true
  bot_token: {env: NEWSROOM_TELEGRAM_BOT_TOKEN}
  chat_id: {env: NEWSROOM_TELEGRAM_CHAT_ID}
  timeout: 12
  callback_ttl_days: 3
`)
	t.Setenv("NEWSROOM_TELEGRAM_BOT_TOKEN", "1234:file-token")
	t.Setenv("NEWSROOM_TELEGRAM_CHAT_ID", "-100123")

	cfg, err := config.LoadBytes(file, "<bytes>")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	n, err := FromConfig(config.New(cfg, ""), nil)
	if err != nil {
		t.Fatalf("FromConfig: %v", err)
	}
	if n.ChatID() != "-100123" {
		t.Errorf("chat = %q", n.ChatID())
	}
	if n.TTL() != 72*time.Hour {
		t.Errorf("TTL = %v, want 3 days", n.TTL())
	}
}

func TestFromConfig_HonoursAFlagOverride(t *testing.T) {
	file := []byte(`
notify:
  enabled: true
  bot_token: {env: NEWSROOM_TELEGRAM_BOT_TOKEN}
  chat_id: {env: NEWSROOM_TELEGRAM_CHAT_ID}
  callback_ttl_days: 1
`)
	t.Setenv("NEWSROOM_TELEGRAM_BOT_TOKEN", "1234:file-token")
	t.Setenv("NEWSROOM_TELEGRAM_CHAT_ID", "-100123")

	cfg, err := config.LoadBytes(file, "<bytes>")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	overrides := map[string]config.Override{
		config.SettingNotifyCallbackTTL: {Value: "7", Changed: true},
	}
	n, err := FromConfig(config.New(cfg, ""), overrides)
	if err != nil {
		t.Fatalf("FromConfig: %v", err)
	}
	if n.TTL() != 168*time.Hour {
		t.Errorf("TTL = %v, want the override (7 days)", n.TTL())
	}
}

func TestFromConfig_IgnoresAnUnchangedOverride(t *testing.T) {
	file := []byte(`
notify:
  enabled: true
  bot_token: {env: NEWSROOM_TELEGRAM_BOT_TOKEN}
  chat_id: {env: NEWSROOM_TELEGRAM_CHAT_ID}
  callback_ttl_days: 1
`)
	t.Setenv("NEWSROOM_TELEGRAM_BOT_TOKEN", "1234:file-token")
	t.Setenv("NEWSROOM_TELEGRAM_CHAT_ID", "-100123")

	cfg, err := config.LoadBytes(file, "<bytes>")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	overrides := map[string]config.Override{
		config.SettingNotifyCallbackTTL: {Value: "7"}, // Changed is false
	}
	n, err := FromConfig(config.New(cfg, ""), overrides)
	if err != nil {
		t.Fatalf("FromConfig: %v", err)
	}
	if n.TTL() != 24*time.Hour {
		t.Errorf("TTL = %v, want the file's value", n.TTL())
	}
}

func TestResolve_KeepsTheUnitTheOperatorConfigured(t *testing.T) {
	s, err := Resolve(resolver(map[string]string{
		config.SettingNotifyEnabled:     "true",
		config.SettingNotifyBotToken:    "1234:x",
		config.SettingNotifyChatID:      "-100123",
		config.SettingNotifyBaseURL:     "https://example.test",
		config.SettingNotifyTimeout:     "45",
		config.SettingNotifyCallbackTTL: "0.5",
	}))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !s.Enabled {
		t.Error("the surface is off")
	}
	if s.Timeout != 45*time.Second {
		t.Errorf("Timeout = %v, want 45s", s.Timeout)
	}
	if s.CallbackTTL != 12*time.Hour {
		t.Errorf("CallbackTTL = %v, want half a day", s.CallbackTTL)
	}
	if s.BaseURL != "https://example.test" {
		t.Errorf("BaseURL = %q", s.BaseURL)
	}
}

func TestResolve_RejectsValuesThatAreNotNumbers(t *testing.T) {
	cases := []struct {
		name  string
		key   string
		value string
	}{
		{"timeout", config.SettingNotifyTimeout, "soon"},
		{"ttl", config.SettingNotifyCallbackTTL, "three"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]string{
				config.SettingNotifyEnabled:  "true",
				config.SettingNotifyBotToken: "1234:x",
				config.SettingNotifyChatID:   "-100123",
				tc.key:                       tc.value,
			}
			if _, err := Resolve(resolver(values)); err == nil {
				t.Fatal("a value that is not a number must be refused")
			}
		})
	}
}

func TestResolve_TreatsAMissingValueAsUnset(t *testing.T) {
	s, err := Resolve(resolver(map[string]string{
		config.SettingNotifyEnabled:  "true",
		config.SettingNotifyBotToken: "1234:x",
		config.SettingNotifyChatID:   "-100123",
	}))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if s.Timeout != 0 || s.CallbackTTL != 0 || s.BaseURL != "" {
		t.Errorf("unset settings were given values: %+v", s)
	}
}

func TestFrom_BuildsTheSameNotifierFromTheSameChain(t *testing.T) {
	values := map[string]string{
		config.SettingNotifyEnabled:  "1",
		config.SettingNotifyBotToken: "1234:x",
		config.SettingNotifyChatID:   "-100123",
	}
	n, err := From(resolver(values))
	if err != nil {
		t.Fatalf("From: %v", err)
	}
	if n.ChatID() != "-100123" {
		t.Errorf("chat = %q", n.ChatID())
	}
}

func TestFrom_RefusesWhenTheChainIsOff(t *testing.T) {
	if _, err := From(resolver(map[string]string{})); !errors.Is(err, ErrDisabled) {
		t.Fatalf("err = %v", err)
	}
}

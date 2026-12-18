package config

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/flow"
)

// ---------------------------------------------------------------------------
// The keyboard-driven run's patience (issue #254)
// ---------------------------------------------------------------------------

func TestTelegramFlow_LoadsThePatienceAnOperatorConfigured(t *testing.T) {
	f := loadTelegram(t, `
notify:
  enabled: true
  bot_token:
    env: NEWSROOM_TELEGRAM_BOT_TOKEN
telegram:
  flow_timeout_minutes: 40
  bindings:
    - chat_id: "191239431"
      profile: mundodolphins
`)
	if f.Telegram.FlowTimeoutMinutes == nil {
		t.Fatal("flow_timeout_minutes did not load")
	}
	if *f.Telegram.FlowTimeoutMinutes != 40 {
		t.Errorf("flow_timeout_minutes = %d, want 40", *f.Telegram.FlowTimeoutMinutes)
	}
}

func TestTelegramFlow_LeavesThePatienceUnsetWhenNothingWasSet(t *testing.T) {
	// Unset means "the surface's own default". A nil pointer is what tells that
	// apart from an operator who asked for no timeout at all.
	f := loadTelegram(t, `
notify:
  enabled: true
  bot_token:
    env: NEWSROOM_TELEGRAM_BOT_TOKEN
telegram:
  bindings:
    - chat_id: "191239431"
      profile: mundodolphins
`)
	if f.Telegram.FlowTimeoutMinutes != nil {
		t.Errorf("flow_timeout_minutes = %v, want it unset", *f.Telegram.FlowTimeoutMinutes)
	}
}

func TestTelegramFlow_RefusesAKeyNobodyCanRead(t *testing.T) {
	// Zero is refused rather than read as "never": an unanswered question holds a
	// pending state and a keyboard on somebody's screen, and the newsroom has no
	// way to learn when it stopped mattering.
	err := loadTelegramRefused(t, `
notify:
  enabled: true
  bot_token:
    env: NEWSROOM_TELEGRAM_BOT_TOKEN
telegram:
  flow_timeout_minutes: 0
  bindings:
    - chat_id: "191239431"
      profile: mundodolphins
`)
	if err == nil {
		t.Fatal("a zero patience was accepted")
	}
	if !strings.Contains(err.Error(), "flow_timeout_minutes") {
		t.Errorf("the refusal is %q and does not name the setting", err)
	}
}

func TestTelegramFlow_ResolvesThePatienceFromEverySource(t *testing.T) {
	cfg := New(loadTelegram(t, `
notify:
  enabled: true
  bot_token:
    env: NEWSROOM_TELEGRAM_BOT_TOKEN
telegram:
  flow_timeout_minutes: 40
  bindings:
    - chat_id: "191239431"
      profile: mundodolphins
`), "test")
	cfg.Env = func(key string) (string, bool) {
		if key == "NEWSROOM_TELEGRAM_FLOW_TIMEOUT_MINUTES" {
			return "5", true
		}
		return "", false
	}

	got, from, err := cfg.Resolve(SettingTelegramFlowTimeoutMinutes, Override{})
	if err != nil || got != "5" || !strings.HasPrefix(from, "env:") {
		t.Errorf("the patience resolved to %q from %q (%v), want 5 from the environment", got, from, err)
	}
	got, from, err = cfg.Resolve(SettingTelegramFlowTimeoutMinutes, Override{Changed: true, Value: "60"})
	if err != nil || got != "60" || from != "cli" {
		t.Errorf("an overridden patience resolved to %q from %q (%v), want 60 from the cli", got, from, err)
	}

	// An unset setting resolves to the default rather than to nothing.
	empty := New(&File{}, "test")
	d, _, err := empty.Resolve(SettingTelegramFlowTimeoutMinutes, Override{})
	if err != nil || d != DefaultTelegramFlowTimeoutMinutes {
		t.Errorf("an unset patience resolved to %q (%v), want the default %q", d, err, DefaultTelegramFlowTimeoutMinutes)
	}
}

func TestTelegramFlow_RefusesAPatienceTheChainWouldHaveToReject(t *testing.T) {
	// The ceiling is enforced on every source, not only on the file.
	cfg := New(&File{}, "test")
	cfg.Env = func(key string) (string, bool) {
		if key == "NEWSROOM_TELEGRAM_FLOW_TIMEOUT_MINUTES" {
			return "100000", true
		}
		return "", false
	}
	if _, _, err := cfg.Resolve(SettingTelegramFlowTimeoutMinutes, Override{}); err == nil {
		t.Fatal("a patience past the ceiling was accepted from the environment")
	}
}

func TestTelegramFlow_TheDefaultIsTheRegistrysOwn(t *testing.T) {
	// The patience is declared twice: here, so the setting chain and `config show`
	// report a value rather than "(unset)", and in the flow package, so a registry
	// built by anything else keeps a conversation open for the same length of
	// time. Drifting apart would make the documented default a lie.
	setting, err := strconv.Atoi(DefaultTelegramFlowTimeoutMinutes)
	if err != nil {
		t.Fatalf("the default is not a number: %v", err)
	}
	if time.Duration(setting)*time.Minute != flow.DefaultTTL {
		t.Errorf("the setting default is %d minutes and the registry keeps %v",
			setting, flow.DefaultTTL)
	}
	if MaxTelegramFlowTimeoutMinutes < setting {
		t.Error("the ceiling is below the default, so the default cannot be resolved")
	}
}

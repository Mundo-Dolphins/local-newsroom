// Package factory builds the review surface's notifier from the configuration.
//
// # Why a factory
//
// The notifier is built in three places — the run pipeline when a run finishes,
// `newsroom serve` when it wires the callback route, and `newsroom notify test`
// when the operator checks the wiring. Each of them used to have to remember
// that the bot token and the chat id are environment references, that the TTL
// is configured in days, and that "off" means "no notifier at all". They now
// agree, because there is one place that builds one.
//
// It mirrors internal/llm/factory and internal/search/factory: the factory
// translates already-resolved values into a client, and never reads the config
// file itself. Deciding where a value came from stays with the caller, so a
// flag override and a config file entry cannot be resolved two different ways
// by two different layers.
package factory

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/notify"
)

// Errors reported when the surface cannot be built.
var (
	// ErrDisabled is a request for a notifier on a newsroom that never turned
	// the surface on. It is not a failure: the caller reports "not configured"
	// and moves on.
	ErrDisabled = errors.New("notify: the review surface is not enabled")

	// ErrIncomplete is a surface that was turned on without the credential or
	// the chat it needs.
	ErrIncomplete = errors.New("notify: the review surface is enabled but incomplete")
)

// Settings is the resolved review-surface configuration.
type Settings struct {
	// Enabled turns the surface on.
	Enabled bool

	// BotToken is the resolved Telegram bot token. It is a secret: it must
	// never be written to a log, a config file or a run record, and the
	// factory never reports it in an error message.
	BotToken string

	// ChatID is the resolved chat the messages go to.
	ChatID string

	// BaseURL is the Bot API root.
	BaseURL string

	// Timeout bounds one Bot API call. Zero means the notifier's default.
	Timeout time.Duration

	// CallbackTTL is how long a button stays pressable. Zero means the
	// notifier's default.
	CallbackTTL time.Duration
}

// Configured reports whether there is a notifier to build.
func (s Settings) Configured() bool {
	return s.Enabled &&
		strings.TrimSpace(s.BotToken) != "" &&
		strings.TrimSpace(s.ChatID) != ""
}

// Hint is the actionable message shown when the surface is on but unusable.
//
// It names the config keys and the environment variables, because an operator
// who has been told "the review surface is incomplete" needs to know which of
// the two they forgot. It never quotes a value: the message is written to a
// log, and the values are secrets.
func (s Settings) Hint() string {
	if !s.Enabled {
		return "the review surface is off: set notify.enabled to true " +
			"(or NEWSROOM_NOTIFY_ENABLED=1) to send a message per finished run"
	}
	var missing []string
	if strings.TrimSpace(s.BotToken) == "" {
		missing = append(missing, "notify.bot_token: {env: NEWSROOM_TELEGRAM_BOT_TOKEN}")
	}
	if strings.TrimSpace(s.ChatID) == "" {
		missing = append(missing, "notify.chat_id: {env: NEWSROOM_TELEGRAM_CHAT_ID}")
	}
	return "the review surface is enabled but missing " + strings.Join(missing, " and ") +
		"; the value is an environment variable name, never the secret itself"
}

// Build returns the notifier, or an error explaining why there is none.
//
// A disabled surface returns ErrDisabled rather than a nil notifier with no
// error: the caller's question is "should I notify?", and the honest answer is
// a refusal the caller can check with errors.Is rather than a nil it must
// remember to test.
func Build(s Settings) (*notify.Notifier, error) {
	if !s.Enabled {
		return nil, ErrDisabled
	}
	if strings.TrimSpace(s.BotToken) == "" || strings.TrimSpace(s.ChatID) == "" {
		return nil, fmt.Errorf("%w: %s", ErrIncomplete, s.Hint())
	}
	n, err := notify.New(notify.Config{
		BaseURL:     s.BaseURL,
		BotToken:    s.BotToken,
		ChatID:      s.ChatID,
		Timeout:     s.Timeout,
		CallbackTTL: s.CallbackTTL,
	})
	if err != nil {
		return nil, err
	}
	return n, nil
}

// From resolves a notifier out of the configuration chain.
//
// resolve is the config's own resolver, so a flag override, an environment
// variable and a config file entry resolve exactly as they do everywhere else
// in the newsroom. The resolved secrets are read here and nowhere else: this
// function is the only place the bot token leaves the configuration layer.
func From(resolve func(name string) (string, error)) (*notify.Notifier, error) {
	s, err := Resolve(resolve)
	if err != nil {
		return nil, err
	}
	return Build(s)
}

// FromConfig resolves a notifier out of a loaded configuration chain.
//
// It is the one-call form the application uses: a newsroom that never turned
// the surface on gets ErrDisabled and no notifier, and nothing in the run
// pipeline has to know that a Telegram configuration exists.
func FromConfig(cfg *config.Config, overrides map[string]config.Override) (*notify.Notifier, error) {
	if cfg == nil {
		return nil, ErrDisabled
	}
	return From(func(name string) (string, error) {
		// The caller's flag overrides win exactly as they do for every other
		// setting: a newsroom that passes --notify-base-url means it.
		ov, ok := overrides[name]
		if !ok || !ov.Changed {
			ov = config.Override{}
		}
		v, _, err := cfg.Resolve(name, ov)
		if err != nil {
			return "", err
		}
		return v, nil
	})
}

// Resolve reads the configuration chain into a Settings value.
func Resolve(resolve func(name string) (string, error)) (Settings, error) {
	var s Settings
	get := func(name string) string {
		v, err := resolve(name)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(v)
	}

	s.Enabled = strings.EqualFold(get(config.SettingNotifyEnabled), "true") ||
		get(config.SettingNotifyEnabled) == "1"
	s.BotToken = get(config.SettingNotifyBotToken)
	s.ChatID = get(config.SettingNotifyChatID)
	s.BaseURL = get(config.SettingNotifyBaseURL)

	if raw := get(config.SettingNotifyTimeout); raw != "" {
		secs, err := time.ParseDuration(raw + "s")
		if err != nil {
			return Settings{}, fmt.Errorf("notify.timeout: %q is not a number of seconds", raw)
		}
		s.Timeout = secs
	}
	if raw := get(config.SettingNotifyCallbackTTL); raw != "" {
		days, err := time.ParseDuration(raw + "h")
		if err != nil {
			return Settings{}, fmt.Errorf("notify.callback_ttl_days: %q is not a number of days", raw)
		}
		// ParseDuration takes hours, so a day is 24 of them. Writing the
		// conversion here keeps the configured unit ("days") the unit the
		// operator read in the config file.
		s.CallbackTTL = days * 24
	}
	return s, nil
}

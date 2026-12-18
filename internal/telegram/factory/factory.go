// Package factory builds the chat surface from the configuration.
//
// # Why a factory, and why it reads the file
//
// The chat surface needs two things from the configuration and they arrive by
// two different routes. The bot credential, the Bot API root and the poll wait
// are settings, so they come out of the resolver chain exactly as every other
// setting does — a flag override, an environment variable or a config file
// entry, resolved one way in one place.
//
// The binding table is a list, and a list is not a setting: it has no name to
// resolve, no environment variable and no default, and flattening it into the
// chain would mean inventing a numbering scheme (telegram.bindings.0.chat_id)
// that no operator would ever type. So the table is read off the loaded file
// and everything else through the resolver, and this package is the one place
// the two meet.
//
// # Why the credential is notify's and not telegram's
//
// One bot, one token. A second copy of the bot token under telegram.* would be
// a second thing to leak and would let the two surfaces drift onto two
// different bots, so that the buttons the review surface sent would be pressed
// on a bot the chat surface was not listening to. A newsroom that genuinely
// wants two bots configures two newsrooms.
package factory

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/notify"
	"github.com/Mundo-Dolphins/local-newsroom/internal/telegram"
)

// ErrNoToken is a request for the chat surface on a newsroom with no bot
// credential. It is not a failure to report as "broken": the newsroom simply
// has not been given a bot.
var ErrNoToken = errors.New("telegram: no bot credential is configured")

// ErrDisabled is a chat surface requested from a newsroom that never turned
// Telegram on. It mirrors the review surface's own refusal, because the two
// share a credential: a newsroom that said "do not talk to Telegram" means both
// halves of it.
var ErrDisabled = errors.New("telegram: the chat surface is off because notify.enabled is not true")

// Settings is the resolved chat-surface configuration.
type Settings struct {
	// Enabled is notify.enabled. One switch covers both surfaces that talk to
	// Telegram, because they share one credential and one bot.
	Enabled bool

	// BotToken is the resolved Telegram bot token, read from notify.bot_token.
	// It is a secret: never written to a log, a config file or a run record,
	// and never quoted in an error message.
	BotToken string

	// ChatID is the notification chat, which the chat surface also answers when
	// the bindings name a different one. It may be empty: a newsroom can run
	// the chat without ever pushing a message of its own.
	ChatID string

	// BaseURL is the Bot API root.
	BaseURL string

	// Timeout bounds one Bot API call.
	Timeout time.Duration

	// PollTimeout is how long a long poll is held open. It is separate from
	// Timeout on purpose: a send is over in a second and a poll is *meant* to
	// stay open, so one bound would time out exactly the requests that work.
	PollTimeout time.Duration

	// CallbackTTL is how long a button stays pressable.
	CallbackTTL time.Duration

	// Bindings is the chat → profile table, read off the config file.
	Bindings []telegram.Binding

	// AuditRetainDays is how many days of the conversation record are kept
	// (issue #253). Zero means the default.
	AuditRetainDays int

	// AuditMaxRecords bounds how many conversation records are kept. Zero means
	// the default.
	AuditMaxRecords int

	// FlowTimeout is how long a keyboard-driven run waits for its next answer
	// (issue #254). Zero takes the chat surface's own default.
	FlowTimeout time.Duration
}

// Configured reports whether there is a bot to listen on.
//
// It does not require a binding: a newsroom with a token and no rows is a
// newsroom that has not been told who may talk to it, and the answer to that
// is a refusal per chat rather than a newsroom that will not start.
func (s Settings) Configured() bool {
	return s.Enabled && strings.TrimSpace(s.BotToken) != ""
}

// Hint is the actionable message shown when the surface cannot be built.
//
// It names the keys and the environment variables and never quotes a value:
// the message goes to a log, and the values are secrets.
func (s Settings) Hint() string {
	if !s.Enabled {
		return "the chat surface follows the review surface's switch: set notify.enabled " +
			"to true (or NEWSROOM_NOTIFY_ENABLED=1) to let this newsroom talk to Telegram"
	}
	if !s.Configured() {
		return "the chat surface needs the bot credential the review surface already uses: " +
			"notify.bot_token: {env: NEWSROOM_TELEGRAM_BOT_TOKEN}"
	}
	if len(s.Bindings) == 0 {
		return "no chat is bound. Add a telegram.bindings entry with chat_id, user_id (optional), " +
			"profile and the defaults this chat should use"
	}
	return ""
}

// Build returns the notifier and the binding table.
func Build(s Settings) (*notify.Notifier, *telegram.Table, error) {
	if !s.Enabled {
		return nil, nil, ErrDisabled
	}
	if !s.Configured() {
		return nil, nil, fmt.Errorf("%w: %s", ErrNoToken, s.Hint())
	}
	rows := make([]telegram.Binding, 0, len(s.Bindings))
	for _, b := range s.Bindings {
		rows = append(rows, telegram.Binding{
			ChatID:        b.ChatID,
			UserID:        b.UserID,
			Profile:       b.Profile,
			DefaultRecipe: b.DefaultRecipe,
			DefaultFormat: b.DefaultFormat,
			Language:      b.Language,
		})
	}
	table, err := telegram.NewTable(rows)
	if err != nil {
		return nil, nil, err
	}
	n, err := notify.New(notify.Config{
		BaseURL:     s.BaseURL,
		BotToken:    s.BotToken,
		ChatID:      s.ChatID,
		Timeout:     s.Timeout,
		PollTimeout: s.PollTimeout,
		CallbackTTL: s.CallbackTTL,
	})
	if err != nil {
		return nil, nil, err
	}
	return n, table, nil
}

// FromConfig resolves the chat surface out of a loaded configuration chain.
func FromConfig(cfg *config.Config, overrides map[string]config.Override) (Settings, error) {
	if cfg == nil {
		return Settings{}, ErrNoToken
	}
	return Resolve(
		func(name string) (string, error) {
			ov, ok := overrides[name]
			if !ok || !ov.Changed {
				ov = config.Override{}
			}
			v, _, err := cfg.Resolve(name, ov)
			if err != nil {
				return "", err
			}
			return v, nil
		},
		&cfg.File,
	)
}

// Resolve reads the configuration chain and the loaded file into a Settings.
func Resolve(resolve func(name string) (string, error), f *config.File) (Settings, error) {
	if f == nil {
		return Settings{}, nil
	}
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
		d, err := seconds(raw, "notify.timeout")
		if err != nil {
			return Settings{}, err
		}
		s.Timeout = d
	}
	if raw := get(config.SettingTelegramPollTimeout); raw != "" {
		d, err := seconds(raw, "telegram.poll_timeout")
		if err != nil {
			return Settings{}, err
		}
		s.PollTimeout = d
	}
	if raw := get(config.SettingNotifyCallbackTTL); raw != "" {
		days, err := time.ParseDuration(raw + "h")
		if err != nil {
			return Settings{}, fmt.Errorf("notify.callback_ttl_days: %q is not a number of hours", raw)
		}
		s.CallbackTTL = days * 24
	}

	if raw := get(config.SettingTelegramAuditRetainDays); raw != "" {
		days, err := strconv.Atoi(raw)
		if err != nil {
			return Settings{}, fmt.Errorf("telegram.audit_retain_days: %q is not a number of days", raw)
		}
		s.AuditRetainDays = days
	}
	if raw := get(config.SettingTelegramFlowTimeoutMinutes); raw != "" {
		minutes, err := strconv.Atoi(raw)
		if err != nil {
			return Settings{}, fmt.Errorf("telegram.flow_timeout_minutes: %q is not a number of minutes", raw)
		}
		s.FlowTimeout = time.Duration(minutes) * time.Minute
	}
	if raw := get(config.SettingTelegramAuditMaxRecords); raw != "" {
		max, err := strconv.Atoi(raw)
		if err != nil {
			return Settings{}, fmt.Errorf("telegram.audit_max_records: %q is not a count of records", raw)
		}
		s.AuditMaxRecords = max
	}

	for _, b := range f.Telegram.Bindings {
		s.Bindings = append(s.Bindings, telegram.Binding{
			ChatID:        b.ChatID,
			UserID:        b.UserID,
			Profile:       b.Profile,
			DefaultRecipe: b.DefaultRecipe,
			DefaultFormat: b.DefaultFormat,
			Language:      b.Language,
		})
	}
	return s, nil
}

// seconds parses a value the configuration states in seconds.
func seconds(raw, name string) (time.Duration, error) {
	d, err := time.ParseDuration(raw + "s")
	if err != nil {
		return 0, fmt.Errorf("%s: %q is not a number of seconds", name, raw)
	}
	return d, nil
}

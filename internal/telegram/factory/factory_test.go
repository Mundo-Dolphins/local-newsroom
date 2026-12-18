package factory

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Mundo-Dolphins/local-newsroom/internal/config"
	"github.com/Mundo-Dolphins/local-newsroom/internal/telegram"
)

// resolveFrom builds a resolver over a set of file values and no overrides, the
// way a newsroom that configured everything in the file does.
func resolveFrom(file map[string]string) func(string) (string, error) {
	return func(name string) (string, error) { return file[name], nil }
}

// loadConfig parses a document and wraps it the way the CLI does, so the tests
// go through the same load path an operator's file does.
func loadConfig(t *testing.T, doc string) *config.Config {
	t.Helper()
	f, err := config.LoadBytes([]byte(doc), "<test>")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	return config.New(f, "")
}

func TestSettings_TheChatFollowsTheReviewSurfaceSwitch(t *testing.T) {
	// Both halves share one credential and one bot, so a newsroom that turned
	// Telegram off has turned both off. Listening anyway would answer an operator
	// who had asked the newsroom to stop talking to Telegram.
	if (Settings{BotToken: "token"}).Configured() {
		t.Error("a newsroom with notify.enabled unset reported the chat as configured")
	}
	_, _, err := Build(Settings{BotToken: "token", Bindings: []telegram.Binding{{ChatID: "1", Profile: "p"}}})
	if !errors.Is(err, ErrDisabled) {
		t.Fatalf("err = %v, want the disabled refusal", err)
	}
	hint := (Settings{BotToken: "token"}).Hint()
	if !strings.Contains(hint, "notify.enabled") {
		t.Errorf("hint = %q, want it to name the switch", hint)
	}
}

func TestSettings_ConfiguredMeansThereIsABotToListenOn(t *testing.T) {
	// A newsroom with a token and no rows has not been told who may talk to it.
	// That is a per-chat refusal, not a newsroom that will not start.
	if !(Settings{Enabled: true, BotToken: "token"}).Configured() {
		t.Error("a newsroom with a bot credential reported itself unconfigured")
	}
	if (Settings{}).Configured() {
		t.Error("a newsroom with no bot credential reported itself configured")
	}
	if (Settings{Enabled: true, BotToken: "   "}).Configured() {
		t.Error("a whitespace token reported itself configured")
	}
}

func TestHint_NamesWhatIsMissingWithoutQuotingAnything(t *testing.T) {
	hint := (Settings{Enabled: true}).Hint()
	if !strings.Contains(hint, "notify.bot_token") {
		t.Errorf("hint = %q, want it to name the key", hint)
	}
	if !strings.Contains(hint, "NEWSROOM_TELEGRAM_BOT_TOKEN") {
		t.Errorf("hint = %q, want it to name the environment variable", hint)
	}
	// The hint goes to a log, so it must never carry the value of a secret.
	if got := (Settings{Enabled: true, BotToken: "a-secret-token"}).Hint(); strings.Contains(got, "a-secret-token") {
		t.Errorf("hint = %q, want no value", got)
	}

	hint = (Settings{Enabled: true, BotToken: "token"}).Hint()
	if !strings.Contains(hint, "telegram.bindings") {
		t.Errorf("hint = %q, want it to name what a bound chat needs", hint)
	}

	// A newsroom that is configured and bound has nothing to say.
	if got := (Settings{Enabled: true, BotToken: "token", Bindings: []telegram.Binding{{ChatID: "1", Profile: "p"}}}).Hint(); got != "" {
		t.Errorf("hint = %q, want empty", got)
	}
}

func TestBuild_RefusesANewsroomWithNoBot(t *testing.T) {
	_, _, err := Build(Settings{Enabled: true})
	if !errors.Is(err, ErrNoToken) {
		t.Fatalf("err = %v, want the package's no-token error", err)
	}
	// The error carries the fix, because the operator reading it has not been
	// told where a bot credential lives.
	if !strings.Contains(err.Error(), "notify.bot_token") {
		t.Errorf("err = %v, want the key named", err)
	}
}

func TestBuild_BindsTheChatsInTheTable(t *testing.T) {
	_, table, err := Build(Settings{Enabled: true, BotToken: "token", Bindings: []telegram.Binding{
		{ChatID: "100", UserID: "42", Profile: "javi", DefaultRecipe: "week-review", DefaultFormat: "thread", Language: "es"},
	}})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	got, ok := table.Resolve("100", "42")
	if !ok {
		t.Fatal("the bound chat did not resolve")
	}
	if got.Profile != "javi" || got.DefaultRecipe != "week-review" || got.DefaultFormat != "thread" || got.Language != "es" {
		t.Errorf("row = %+v, want it carried over whole", got)
	}
}

func TestBuild_RefusesAnAmbiguousTable(t *testing.T) {
	// A table the newsroom could not start from is refused here rather than at
	// the first message, because by then the operator is on their phone.
	_, _, err := Build(Settings{Enabled: true, BotToken: "token", Bindings: []telegram.Binding{
		{ChatID: "100", Profile: "a"},
		{ChatID: "100", Profile: "b"},
	}})
	if !errors.Is(err, telegram.ErrAmbiguousChat) {
		t.Fatalf("err = %v, want the ambiguity", err)
	}
}

func TestBuild_LeavesANewsroomWithNoNotificationChatAlone(t *testing.T) {
	// A newsroom can run the chat without ever pushing a message of its own, so
	// an empty notification chat is not a refusal.
	if _, _, err := Build(Settings{Enabled: true, BotToken: "token", Bindings: []telegram.Binding{{ChatID: "100", Profile: "p"}}}); err != nil {
		t.Fatalf("Build: %v", err)
	}
}

func TestResolve_ReadsTheBotSettingsAndTheTable(t *testing.T) {
	f := &config.File{
		Telegram: config.TelegramSection{Bindings: []config.TelegramBinding{
			{ChatID: "100", UserID: "42", Profile: "javi"},
		}},
	}
	s, err := Resolve(resolveFrom(map[string]string{
		config.SettingNotifyEnabled:       "true",
		config.SettingNotifyBotToken:      "token",
		config.SettingNotifyChatID:        "555",
		config.SettingNotifyBaseURL:       "https://example.test",
		config.SettingNotifyTimeout:       "10",
		config.SettingTelegramPollTimeout: "25",
		config.SettingNotifyCallbackTTL:   "12",
	}), f)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if s.BotToken != "token" || s.ChatID != "555" || s.BaseURL != "https://example.test" {
		t.Errorf("settings = %+v, want them read", s)
	}
	if s.Timeout != 10*time.Second {
		t.Errorf("timeout = %v, want seconds", s.Timeout)
	}
	// The poll wait is its own setting: a send is over in a second and a poll is
	// meant to stay open, so one bound would time out exactly the requests that
	// work.
	if s.PollTimeout != 25*time.Second {
		t.Errorf("poll timeout = %v, want 25s", s.PollTimeout)
	}
	if s.CallbackTTL != 12*24*time.Hour {
		t.Errorf("callback ttl = %v, want hours", s.CallbackTTL)
	}
	if len(s.Bindings) != 1 || s.Bindings[0].ChatID != "100" || s.Bindings[0].Profile != "javi" {
		t.Errorf("bindings = %+v, want the table", s.Bindings)
	}
}

func TestResolve_LeavesTheWaitsAtTheirDefaultsWhenNothingIsSet(t *testing.T) {
	// An unset wait is left at zero so the notifier's own default applies, rather
	// than the factory inventing a second default that could drift.
	s, err := Resolve(resolveFrom(map[string]string{}), &config.File{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if s.Timeout != 0 || s.PollTimeout != 0 || s.CallbackTTL != 0 {
		t.Errorf("settings = %+v, want the waits untouched", s)
	}
}

func TestResolve_RefusesAWaitThatIsNotANumber(t *testing.T) {
	cases := map[string]string{
		config.SettingNotifyTimeout:       "soon",
		config.SettingTelegramPollTimeout: "half a minute",
	}
	for key, value := range cases {
		t.Run(key, func(t *testing.T) {
			_, err := Resolve(resolveFrom(map[string]string{key: value}), &config.File{})
			if err == nil {
				t.Fatalf("%s = %q was accepted", key, value)
			}
			// The refusal names the key, because an operator has to know which
			// of several waits is wrong.
			if !strings.Contains(err.Error(), key) {
				t.Errorf("err = %v, want the key named", err)
			}
		})
	}
}

func TestResolve_RefusesACallbackWindowThatIsNotANumber(t *testing.T) {
	_, err := Resolve(resolveFrom(map[string]string{config.SettingNotifyCallbackTTL: "a day"}), &config.File{})
	if err == nil {
		t.Fatal("expected a non-numeric window to be refused")
	}
	if !strings.Contains(err.Error(), config.SettingNotifyCallbackTTL) {
		t.Errorf("err = %v, want the key named", err)
	}
}

func TestResolve_AnAbsentFileIsNotAFailure(t *testing.T) {
	// A newsroom with no config file at all has no table, and "not configured" is
	// answered by Hint and by a refusal per chat, not by a crash on load.
	s, err := Resolve(resolveFrom(map[string]string{}), nil)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if s.Configured() || len(s.Bindings) != 0 {
		t.Errorf("settings = %+v, want them empty", s)
	}
}

func TestResolve_TrimsWhatTheChainHandedOver(t *testing.T) {
	s, err := Resolve(resolveFrom(map[string]string{
		config.SettingNotifyEnabled:  "true",
		config.SettingNotifyBotToken: "  token  ",
	}), &config.File{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if s.BotToken != "token" {
		t.Errorf("token = %q, want it trimmed", s.BotToken)
	}
}

func TestFromConfig_RefusesANilConfiguration(t *testing.T) {
	if _, err := FromConfig(nil, nil); !errors.Is(err, ErrNoToken) {
		t.Fatalf("err = %v, want the no-token error", err)
	}
}

func TestResolve_ReadsTheSwitchTheSameWayTheReviewSurfaceDoes(t *testing.T) {
	// "1" and "true" both mean on, exactly as they do for the notifier: an
	// operator who set NEWSROOM_NOTIFY_ENABLED=1 has turned Telegram on.
	for _, value := range []string{"true", "TRUE", "1"} {
		s, err := Resolve(resolveFrom(map[string]string{config.SettingNotifyEnabled: value}), &config.File{})
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if !s.Enabled {
			t.Errorf("enabled = false for %q, want it read as on", value)
		}
	}
	for _, value := range []string{"", "false", "yes"} {
		s, err := Resolve(resolveFrom(map[string]string{config.SettingNotifyEnabled: value}), &config.File{})
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if s.Enabled {
			t.Errorf("enabled = true for %q, want it read as off", value)
		}
	}
}

func TestFromConfig_UsesTheFlagOverrideWhenOneWasGiven(t *testing.T) {
	// A flag override is the operator saying "not what the file says", and the
	// chat surface has to honour it or the flag would be a lie.
	t.Setenv("NEWSROOM_TELEGRAM_BOT_TOKEN", "from-env")
	t.Setenv("NEWSROOM_NOTIFY_ENABLED", "1")
	cfg := loadConfig(t, "notify:\n  bot_token: {env: NEWSROOM_TELEGRAM_BOT_TOKEN}\n")
	overrides := map[string]config.Override{
		config.SettingNotifyBotToken: {Value: "from-flag", Changed: true},
	}
	s, err := FromConfig(cfg, overrides)
	if err != nil {
		t.Fatalf("FromConfig: %v", err)
	}
	if s.BotToken != "from-flag" {
		t.Errorf("token = %q, want the override", s.BotToken)
	}
}

func TestFromConfig_ReadsTheTableOffTheFile(t *testing.T) {
	// The table is a list, and a list has no name to resolve, no environment
	// variable and no default. It is read off the loaded file.
	cfg := loadConfig(t, `
notify:
  enabled: true
  bot_token: {env: NEWSROOM_TELEGRAM_BOT_TOKEN}
telegram:
  bindings:
    - chat_id: "100"
      user_id: "42"
      profile: javi
      default_recipe: week-review
`)
	s, err := FromConfig(cfg, nil)
	if err != nil {
		t.Fatalf("FromConfig: %v", err)
	}
	if len(s.Bindings) != 1 {
		t.Fatalf("bindings = %+v, want one row", s.Bindings)
	}
	if s.Bindings[0].ChatID != "100" || s.Bindings[0].UserID != "42" || s.Bindings[0].Profile != "javi" {
		t.Errorf("row = %+v", s.Bindings[0])
	}
	if s.Bindings[0].DefaultRecipe != "week-review" {
		t.Errorf("default recipe = %q", s.Bindings[0].DefaultRecipe)
	}
}

func TestFromConfig_RefusesAnInvalidTable(t *testing.T) {
	// The file rules run at load, so a table the newsroom cannot use never reaches
	// a caller — and a newsroom that starts with an unusable table would answer
	// nothing at all.
	_, err := config.LoadBytes([]byte(`
notify:
  bot_token: {env: NEWSROOM_TELEGRAM_BOT_TOKEN}
telegram:
  bindings:
    - profile: javi
`), "<test>")
	if err == nil {
		t.Fatal("expected a row with no chat to be refused at load")
	}
}

func TestSeconds_NamesTheSettingItCouldNotRead(t *testing.T) {
	d, err := seconds("30", "telegram.poll_timeout")
	if err != nil || d != 30*time.Second {
		t.Fatalf("seconds = %v, %v", d, err)
	}
	_, err = seconds("abc", "telegram.poll_timeout")
	if err == nil || !strings.Contains(err.Error(), "telegram.poll_timeout") {
		t.Fatalf("err = %v, want the setting named", err)
	}
}

// ---------------------------------------------------------------------------
// The retention of the conversation record (issue #253)
// ---------------------------------------------------------------------------

func TestResolve_ReadsTheRetentionOfTheRecord(t *testing.T) {
	s, err := Resolve(resolveFrom(map[string]string{
		config.SettingNotifyEnabled:           "true",
		config.SettingNotifyBotToken:          "token",
		config.SettingNotifyChatID:            "555",
		config.SettingTelegramAuditRetainDays: "14",
		config.SettingTelegramAuditMaxRecords: "250",
	}), &config.File{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	// The settings hand over numbers, not strings: the recorder's policy takes
	// ints, and a surface that had to parse them again would parse them twice.
	if s.AuditRetainDays != 14 {
		t.Errorf("audit retain days = %d, want 14", s.AuditRetainDays)
	}
	if s.AuditMaxRecords != 250 {
		t.Errorf("audit max records = %d, want 250", s.AuditMaxRecords)
	}
}

func TestResolve_LeavesTheRetentionAtZeroWhenNothingIsSet(t *testing.T) {
	// Zero is left at zero rather than filled in here, because the recorder owns
	// the default: two defaults for one setting is one too many, and the one in
	// this package could drift from the one the record is actually kept under.
	s, err := Resolve(resolveFrom(map[string]string{}), &config.File{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if s.AuditRetainDays != 0 || s.AuditMaxRecords != 0 {
		t.Errorf("settings = %+v, want the retention untouched", s)
	}
}

func TestResolve_RefusesARetentionThatIsNotANumber(t *testing.T) {
	cases := map[string]string{
		config.SettingTelegramAuditRetainDays: "a fortnight",
		config.SettingTelegramAuditMaxRecords: "lots",
	}
	for key, value := range cases {
		t.Run(key, func(t *testing.T) {
			_, err := Resolve(resolveFrom(map[string]string{key: value}), &config.File{})
			if err == nil {
				t.Fatalf("%s = %q was accepted", key, value)
			}
			// The refusal names the setting, because an operator with both set
			// has to know which one is wrong.
			if !strings.Contains(err.Error(), key) {
				t.Errorf("err = %v, want the setting named", err)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// The patience of a keyboard-driven run (issue #254)
// ---------------------------------------------------------------------------

func TestResolve_ReadsHowLongAQuestionWaits(t *testing.T) {
	s, err := Resolve(resolveFrom(map[string]string{
		config.SettingNotifyEnabled:              "true",
		config.SettingNotifyBotToken:             "token",
		config.SettingTelegramFlowTimeoutMinutes: "40",
	}), &config.File{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	// The setting is a number of minutes and the registry takes a duration: the
	// conversion belongs here, so the surface never has to guess the unit.
	if s.FlowTimeout != 40*time.Minute {
		t.Errorf("flow timeout = %v, want 40 minutes", s.FlowTimeout)
	}
}

func TestResolve_LeavesThePatienceAtZeroWhenNothingIsSet(t *testing.T) {
	// Zero is left at zero rather than filled in here, because the surface owns
	// the default: two defaults for one setting is one too many.
	s, err := Resolve(resolveFrom(map[string]string{}), &config.File{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if s.FlowTimeout != 0 {
		t.Errorf("flow timeout = %v, want the patience untouched", s.FlowTimeout)
	}
}

func TestResolve_RefusesAPatienceThatIsNotANumber(t *testing.T) {
	_, err := Resolve(resolveFrom(map[string]string{
		config.SettingTelegramFlowTimeoutMinutes: "half an hour",
	}), &config.File{})
	if err == nil {
		t.Fatal("a patience that is not a number was accepted")
	}
	// The refusal names the setting, because an operator with several timeouts
	// configured has to know which one is wrong.
	if !strings.Contains(err.Error(), config.SettingTelegramFlowTimeoutMinutes) {
		t.Errorf("err = %v, want the setting named", err)
	}
}

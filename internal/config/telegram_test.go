package config

import (
	"strings"
	"testing"
)

// telegramConfig is a chat surface configured the way an operator configures
// one: a bot credential in the notify section, and a table of who may ask.
const telegramConfig = `
notify:
  enabled: true
  bot_token:
    env: NEWSROOM_TELEGRAM_BOT_TOKEN
  chat_id:
    env: NEWSROOM_TELEGRAM_CHAT_ID
telegram:
  poll_timeout: 20
  bindings:
    - chat_id: "191239431"
      profile: mundodolphins
      default_recipe: daily-brief
      default_format: thread
      language: es
    - chat_id: "-100999"
      user_id: "42"
      profile: phins
`

func loadTelegram(t *testing.T, src string) *File {
	t.Helper()
	f, err := LoadBytes([]byte(src), "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	return f
}

// loadTelegramRefused reports the error LoadBytes gives for a table it refuses.
//
// The loader runs the structural rules itself, so an ambiguous table never
// reaches a caller: the refusal has to be observable at the boundary an
// operator actually hits, which is loading the file.
func loadTelegramRefused(t *testing.T, src string) error {
	t.Helper()
	_, err := LoadBytes([]byte(src), "test")
	if err == nil {
		t.Fatal("LoadBytes: expected the table to be refused")
	}
	return err
}

// ---------------------------------------------------------------------------
// The table loads
// ---------------------------------------------------------------------------

func TestTelegram_LoadsTheBindingTable(t *testing.T) {
	f := loadTelegram(t, telegramConfig)

	got := f.Telegram.Bindings
	if len(got) != 2 {
		t.Fatalf("len(bindings) = %d, want 2: %+v", len(got), got)
	}
	first := got[0]
	if first.ChatID != "191239431" || first.Profile != "mundodolphins" {
		t.Errorf("bindings[0] = %+v, want chat 191239431 profile mundodolphins", first)
	}
	if first.DefaultRecipe != "daily-brief" || first.DefaultFormat != "thread" || first.Language != "es" {
		t.Errorf("bindings[0] defaults = %+v, want recipe/format/language set", first)
	}
	if first.UserID != "" {
		t.Errorf("bindings[0].UserID = %q, want \"\": an unqualified row matches the whole chat", first.UserID)
	}
	second := got[1]
	if second.UserID != "42" || second.Profile != "phins" {
		t.Errorf("bindings[1] = %+v, want user 42 profile phins", second)
	}
	if f.Telegram.PollTimeout == nil || *f.Telegram.PollTimeout != 20 {
		t.Errorf("poll_timeout = %v, want 20", f.Telegram.PollTimeout)
	}
}

func TestTelegram_IsOffWhenUnset(t *testing.T) {
	// No telegram section at all is the normal state, and it must be off
	// rather than an error: most newsrooms have no chat surface.
	f := loadTelegram(t, "")
	if len(f.Telegram.Bindings) != 0 {
		t.Errorf("bindings = %+v, want none", f.Telegram.Bindings)
	}
	if err := f.Validate(); err != nil {
		t.Errorf("Validate: %v", err)
	}
}

func TestTelegram_LoadsAnEmptyBindingList(t *testing.T) {
	// An explicitly empty list is off too, and must not be reported as a
	// missing table: the operator wrote it down on purpose.
	f := loadTelegram(t, "telegram:\n  bindings: []\n")
	if len(f.Telegram.Bindings) != 0 {
		t.Errorf("bindings = %+v, want none", f.Telegram.Bindings)
	}
}

func TestTelegram_ChatIDsAreRoutingKeysNotSecrets(t *testing.T) {
	// The binding table is written by hand and read by the newsroom to route a
	// reply. Requiring an environment reference per row would make a table of
	// four chats four variables, so a chat id is a literal — and the loader
	// must not refuse one.
	f := loadTelegram(t, "telegram:\n  bindings:\n    - chat_id: \"191239431\"\n      profile: p\n")
	if f.Telegram.Bindings[0].ChatID != "191239431" {
		t.Errorf("chat_id = %q, want the literal", f.Telegram.Bindings[0].ChatID)
	}
}

func TestTelegram_RejectsAnUnknownKey(t *testing.T) {
	// A typo in a binding would otherwise be a row that looks configured and
	// is not.
	_, err := LoadBytes([]byte("telegram:\n  bindings:\n    - chat_id: \"1\"\n      profile: p\n      profiles: p\n"), "test")
	if err == nil {
		t.Fatal("expected an unknown key to be refused")
	}
	if !strings.Contains(err.Error(), "profiles") {
		t.Errorf("error = %v, want it to name the unknown key", err)
	}
}

// ---------------------------------------------------------------------------
// The table must not be ambiguous
// ---------------------------------------------------------------------------

func TestTelegram_RefusesAChatBoundToNoProfile(t *testing.T) {
	// A row without a profile would run under the newsroom default, which is
	// the one thing the binding exists to prevent.
	err := loadTelegramRefused(t, "telegram:\n  bindings:\n    - chat_id: \"1\"\n")
	if !strings.Contains(err.Error(), "telegram.bindings[0]") || !strings.Contains(err.Error(), "profile") {
		t.Errorf("error = %v, want it to name the row and the key", err)
	}
}

func TestTelegram_RefusesABindingWithNoChat(t *testing.T) {
	err := loadTelegramRefused(t, "telegram:\n  bindings:\n    - profile: p\n")
	if !strings.Contains(err.Error(), "chat_id") {
		t.Errorf("error = %v, want it to name chat_id", err)
	}
}

func TestTelegram_RefusesAChatWithTwoProfiles(t *testing.T) {
	// Two rows for one chat resolve to two profiles, and which one wins would
	// depend on the order of a list the operator edits.
	err := loadTelegramRefused(t, `
telegram:
  bindings:
    - chat_id: "1"
      profile: a
    - chat_id: "1"
      profile: b
`)
	if !strings.Contains(err.Error(), "user_id") {
		t.Errorf("error = %v, want it to say how to fix it", err)
	}
}

func TestTelegram_AllowsTheSameChatNarrowedByUser(t *testing.T) {
	// A group where two people each drive their own profile is the reason
	// user_id exists. The rows are distinct, so the chat is not ambiguous.
	f := loadTelegram(t, `
telegram:
  bindings:
    - chat_id: "-100999"
      user_id: "42"
      profile: a
    - chat_id: "-100999"
      user_id: "7"
      profile: b
`)
	if err := f.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestTelegram_RefusesTheSameChatAndUserTwice(t *testing.T) {
	err := loadTelegramRefused(t, `
telegram:
  bindings:
    - chat_id: "-100999"
      user_id: "42"
      profile: a
    - chat_id: "-100999"
      user_id: "42"
      profile: b
`)
	if !strings.Contains(err.Error(), "repeats") {
		t.Errorf("error = %v, want it to say the binding repeats", err)
	}
}

func TestTelegram_RefusesAnUnknownOutputFormat(t *testing.T) {
	err := loadTelegramRefused(t, "telegram:\n  bindings:\n    - chat_id: \"1\"\n      profile: p\n      default_format: newsletter\n")
	if !strings.Contains(err.Error(), "newsletter") {
		t.Errorf("error = %v, want it to quote the value it refused", err)
	}
}

func TestTelegram_ReportsEveryProblemAtOnce(t *testing.T) {
	// An operator fixing one row at a time across three mistakes is three
	// reloads; the loader reports all of them.
	err := loadTelegramRefused(t, `
telegram:
  bindings:
    - profile: a
    - chat_id: "1"
    - chat_id: "1"
      profile: x
    - chat_id: "1"
      profile: b
    - chat_id: "2"
      profile: c
      default_format: newsletter
`)
	// Row 2 is the valid one the two rows around it collide with, so it is the
	// row the refusal names rather than the row it refuses.
	for _, want := range []string{"[0]", "[1]", "[3]", "[4]", "newsletter"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to mention %s", err, want)
		}
	}
}

func TestTelegram_TreatsABlankChatIDAsMissing(t *testing.T) {
	// A chat id of a space is not a chat. Trimming is what the resolver does,
	// so the validator must agree with it or a blank row would load and then
	// match nothing.
	if err := loadTelegramRefused(t, "telegram:\n  bindings:\n    - chat_id: \"   \"\n      profile: p\n"); err == nil {
		t.Fatal("expected a blank chat_id to be refused")
	}
}

// ---------------------------------------------------------------------------
// The poll timeout resolves
// ---------------------------------------------------------------------------

func TestTelegramPollTimeout_ResolvesThroughTheChain(t *testing.T) {
	f := loadTelegram(t, telegramConfig)
	cfg := New(f, "test")

	got, source, err := cfg.Resolve(SettingTelegramPollTimeout, Override{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got != "20" || source != "config" {
		t.Errorf("= %q from %s, want 20 from config", got, source)
	}

	t.Setenv("NEWSROOM_TELEGRAM_POLL_TIMEOUT", "5")
	got, source, err = cfg.Resolve(SettingTelegramPollTimeout, Override{})
	if err != nil {
		t.Fatalf("Resolve with env: %v", err)
	}
	if got != "5" || source != "env:NEWSROOM_TELEGRAM_POLL_TIMEOUT" {
		t.Errorf("= %q from %s, want 5 from the environment", got, source)
	}

	got, source, err = cfg.Resolve(SettingTelegramPollTimeout, FromFlag("1", true))
	if err != nil {
		t.Fatalf("Resolve with flag: %v", err)
	}
	if got != "1" || source != "cli" {
		t.Errorf("= %q from %s, want 1 from the flag", got, source)
	}
}

func TestTelegramPollTimeout_DefaultsToTwentyFive(t *testing.T) {
	cfg := New(nil, "")
	got, source, err := cfg.Resolve(SettingTelegramPollTimeout, Override{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got != DefaultTelegramPollTimeout || source != "default" {
		t.Errorf("= %q from %s, want %q from the default", got, source, DefaultTelegramPollTimeout)
	}
}

func TestTelegramPollTimeout_RefusesAValueThatIsNotASecondsCount(t *testing.T) {
	_, _, err := New(nil, "").Resolve(SettingTelegramPollTimeout, FromFlag("soon", true))
	if err == nil {
		t.Fatal("expected a non-numeric timeout to be refused")
	}
	if !strings.Contains(err.Error(), SettingTelegramPollTimeout) {
		t.Errorf("error = %v, want it to name the setting", err)
	}
}

func TestTelegramPollTimeout_IsShownAndRedactedAsNothing(t *testing.T) {
	// The poll timeout is not a secret, so config show prints it. A newsroom
	// with a chat surface configured must be able to see the value it tuned.
	cfg := New(loadTelegram(t, telegramConfig), "test")
	found := false
	for _, e := range cfg.Effective(nil) {
		if e.Key == SettingTelegramPollTimeout {
			found = true
			if e.Value != "20" {
				t.Errorf("value = %q, want 20", e.Value)
			}
			if strings.Contains(e.Value, "[REDACTED]") {
				t.Errorf("value = %q, want it printed: it is not a credential", e.Value)
			}
		}
	}
	if !found {
		t.Error("telegram.poll_timeout is missing from the effective configuration")
	}
}

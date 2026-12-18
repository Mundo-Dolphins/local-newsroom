package config

import (
	"strconv"
	"strings"
	"testing"

	"github.com/Mundo-Dolphins/local-newsroom/internal/audit"
)

// ---------------------------------------------------------------------------
// The retention of the conversation record (issue #253)
// ---------------------------------------------------------------------------

// auditConfig is a chat surface that configures how long its record is kept.
func auditConfig(telegramBody string) string {
	return `
notify:
  enabled: true
  bot_token:
    env: NEWSROOM_TELEGRAM_BOT_TOKEN
  chat_id:
    env: NEWSROOM_TELEGRAM_CHAT_ID
telegram:
` + telegramBody
}

func TestTelegramAudit_LoadsTheRetentionAnOperatorConfigured(t *testing.T) {
	f := loadTelegram(t, auditConfig(`
  audit_retain_days: 14
  audit_max_records: 250
  bindings:
    - chat_id: "191239431"
      profile: mundodolphins
`))
	if f.Telegram.AuditRetainDays == nil {
		t.Fatal("audit_retain_days did not load")
	}
	if *f.Telegram.AuditRetainDays != 14 {
		t.Errorf("audit_retain_days = %d, want 14", *f.Telegram.AuditRetainDays)
	}
	if f.Telegram.AuditMaxRecords == nil {
		t.Fatal("audit_max_records did not load")
	}
	if *f.Telegram.AuditMaxRecords != 250 {
		t.Errorf("audit_max_records = %d, want 250", *f.Telegram.AuditMaxRecords)
	}
}

func TestTelegramAudit_LeavesTheRetentionUnsetWhenNothingWasSet(t *testing.T) {
	// Unset means "the recorder's default", not "forever": a nil pointer is what
	// tells the two apart, and the factory turns nil into the default.
	f := loadTelegram(t, auditConfig(`
  bindings:
    - chat_id: "191239431"
      profile: mundodolphins
`))
	if f.Telegram.AuditRetainDays != nil {
		t.Errorf("audit_retain_days = %v, want it unset", *f.Telegram.AuditRetainDays)
	}
	if f.Telegram.AuditMaxRecords != nil {
		t.Errorf("audit_max_records = %v, want it unset", *f.Telegram.AuditMaxRecords)
	}
}

func TestTelegramAudit_RefusesARetentionNobodyWouldMean(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"a negative window", "  audit_retain_days: -1\n", "audit_retain_days"},
		{"a window of ten thousand years", "  audit_retain_days: 999999\n", "audit_retain_days"},
		{"a negative bound", "  audit_max_records: -5\n", "audit_max_records"},
		{"a bound of a million", "  audit_max_records: 9999999\n", "audit_max_records"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := loadTelegramRefused(t, auditConfig(tc.body))
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to name %q", err, tc.want)
			}
		})
	}
}

func TestTelegramAudit_TheCeilingsAreTheOnesTheConstantsName(t *testing.T) {
	// The ceilings are what makes "bounded retention" mean something: an operator
	// cannot configure a record that grows without limit.
	f := loadTelegram(t, auditConfig("  audit_retain_days: 3650\n  audit_max_records: 100000\n"))
	if *f.Telegram.AuditRetainDays != MaxTelegramAuditRetainDays {
		t.Errorf("the top of the window was refused; want %d to load", MaxTelegramAuditRetainDays)
	}
	if *f.Telegram.AuditMaxRecords != MaxTelegramAuditMaxRecords {
		t.Errorf("the top of the bound was refused; want %d to load", MaxTelegramAuditMaxRecords)
	}
}

func TestTelegramAudit_ResolvesThroughTheChain(t *testing.T) {
	// The two settings resolve like every other: a command line flag, then the
	// environment, then the file, then the default the recorder applies anyway.
	// Reading the default out of the chain is what stops an operator from seeing
	// "(unset)" for a record that is in fact being kept for a quarter.
	f := loadTelegram(t, auditConfig("  audit_retain_days: 14\n"))
	cfg := New(f, "test")
	cfg.Env = func(key string) (string, bool) {
		if key == "NEWSROOM_TELEGRAM_AUDIT_MAX_RECORDS" {
			return "77", true
		}
		return "", false
	}
	days, from, err := cfg.Resolve(SettingTelegramAuditRetainDays, Override{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if days != "14" || from != "config" {
		t.Errorf("audit_retain_days resolved to %q from %q, want 14 from the file", days, from)
	}
	max, from, err := cfg.Resolve(SettingTelegramAuditMaxRecords, Override{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if max != "77" || !strings.HasPrefix(from, "env:") {
		t.Errorf("audit_max_records resolved to %q from %q, want the environment's 77", max, from)
	}

	// An unset setting resolves to the default rather than to nothing, so a
	// recorder built from the chain keeps the record for a declared length.
	empty := New(&File{}, "test")
	d, _, err := empty.Resolve(SettingTelegramAuditRetainDays, Override{})
	if err != nil || d != DefaultTelegramAuditRetainDays {
		t.Errorf("an unset window resolved to %q (%v), want the default %q", d, err, DefaultTelegramAuditRetainDays)
	}
	m, _, err := empty.Resolve(SettingTelegramAuditMaxRecords, Override{})
	if err != nil || m != DefaultTelegramAuditMaxRecords {
		t.Errorf("an unset bound resolved to %q (%v), want the default %q", m, err, DefaultTelegramAuditMaxRecords)
	}

	// A flag beats the environment, which beats the file: an operator overriding
	// the window for one run has to be able to.
	d, from, err = cfg.Resolve(SettingTelegramAuditRetainDays, Override{Changed: true, Value: "3"})
	if err != nil || d != "3" || from != "cli" {
		t.Errorf("an overridden window resolved to %q from %q (%v), want 3 from the cli", d, from, err)
	}
}

func TestTelegramAudit_RefusesAWindowTheChainWouldHaveToReject(t *testing.T) {
	// The ceiling is enforced on every source, not only on the file: an operator
	// exporting a huge window into the environment gets the same refusal.
	cfg := New(&File{}, "test")
	cfg.Env = func(key string) (string, bool) {
		if key == "NEWSROOM_TELEGRAM_AUDIT_RETAIN_DAYS" {
			return "999999", true
		}
		return "", false
	}
	if _, _, err := cfg.Resolve(SettingTelegramAuditRetainDays, Override{}); err == nil {
		t.Fatal("a window past the ceiling was accepted from the environment")
	}
}

func TestTelegramAudit_TheDefaultsAreTheRecordersOwn(t *testing.T) {
	// The window and the bound are declared twice: here, so the setting chain and
	// `config show` report a value rather than "(unset)", and in the audit
	// package, so a recorder built by anything else keeps the record for the same
	// length of time. Drifting apart would make the documented default a lie.
	if DefaultTelegramAuditRetainDays != strconv.Itoa(audit.DefaultRetainDays) {
		t.Errorf("the setting default is %q and the recorder keeps %d",
			DefaultTelegramAuditRetainDays, audit.DefaultRetainDays)
	}
	if DefaultTelegramAuditMaxRecords != strconv.Itoa(audit.DefaultMaxRecords) {
		t.Errorf("the setting default is %q and the recorder keeps %d",
			DefaultTelegramAuditMaxRecords, audit.DefaultMaxRecords)
	}
	ceiling, err := strconv.Atoi(DefaultTelegramAuditRetainDays)
	if err != nil || MaxTelegramAuditRetainDays <= ceiling {
		t.Errorf("the ceiling of the window (%d) is not above its default (%q)",
			MaxTelegramAuditRetainDays, DefaultTelegramAuditRetainDays)
	}
	ceiling, err = strconv.Atoi(DefaultTelegramAuditMaxRecords)
	if err != nil || MaxTelegramAuditMaxRecords <= ceiling {
		t.Errorf("the ceiling of the bound (%d) is not above its default (%q)",
			MaxTelegramAuditMaxRecords, DefaultTelegramAuditMaxRecords)
	}
}

func TestTelegramAudit_ShowsAsSettingsAndNotAsSecrets(t *testing.T) {
	f := loadTelegram(t, auditConfig("  audit_retain_days: 14\n  audit_max_records: 250\n"))
	shown := New(f, "test").TextReport(nil)
	for _, want := range []string{SettingTelegramAuditRetainDays, SettingTelegramAuditMaxRecords} {
		if !strings.Contains(shown, want) {
			t.Errorf("config show does not list %s:\n%s", want, shown)
		}
	}
	// The record counts how long the conversation is kept and how much of it,
	// which is not a credential; the bot token still never appears.
	if strings.Contains(shown, "NEWSROOM_TELEGRAM_BOT_TOKEN") {
		t.Error("config show leaked the bot credential")
	}
}

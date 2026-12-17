package config

import (
	"errors"
	"gopkg.in/yaml.v3"
	"strings"
	"testing"
)

// notifyConfig is a review surface configured the way an operator configures
// one: environment references, never values.
const notifyConfig = `
notify:
  enabled: true
  bot_token:
    env: NEWSROOM_TELEGRAM_BOT_TOKEN
  chat_id:
    env: NEWSROOM_TELEGRAM_CHAT_ID
  timeout: 12
  callback_ttl_days: 2
`

// ---------------------------------------------------------------------------
// The settings resolve
// ---------------------------------------------------------------------------

func TestNotify_ResolvesTheEnvironmentReferences(t *testing.T) {
	f, err := LoadBytes([]byte(notifyConfig), "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	cfg := New(f, "test")

	for name, want := range map[string]string{
		SettingNotifyEnabled:     "true",
		SettingNotifyChatID:      "-100123",
		SettingNotifyBaseURL:     "https://api.telegram.org",
		SettingNotifyTimeout:     "12",
		SettingNotifyCallbackTTL: "2",
		SettingNotifyBotToken:    "1234:from-the-environment",
	} {
		t.Setenv("NEWSROOM_TELEGRAM_BOT_TOKEN", "1234:from-the-environment")
		t.Setenv("NEWSROOM_TELEGRAM_CHAT_ID", "-100123")
		got, _, err := cfg.Resolve(name, Override{})
		if err != nil {
			t.Fatalf("Resolve(%s): %v", name, err)
		}
		if got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestNotify_IsOffByDefault(t *testing.T) {
	// Off is the normal state. A newsroom that never heard of Telegram must
	// not start sending messages because an unrelated variable is set.
	f, err := LoadBytes([]byte(""), "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	cfg := New(f, "test")
	got, source, err := cfg.Resolve(SettingNotifyEnabled, Override{})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got != "false" {
		t.Errorf("enabled = %q, want false", got)
	}
	if source != "default" {
		t.Errorf("source = %q, want default", source)
	}
}

func TestNotify_TakesItsValuesFromTheEnvironment(t *testing.T) {
	f, err := LoadBytes([]byte("notify:\n  enabled: true\n"), "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	t.Setenv("NEWSROOM_NOTIFY_ENABLED", "1")
	t.Setenv("NEWSROOM_NOTIFY_CALLBACK_TTL_DAYS", "5")

	cfg := New(f, "test")
	if got, _, _ := cfg.Resolve(SettingNotifyEnabled, Override{}); got != "1" {
		t.Errorf("enabled = %q", got)
	}
	if got, _, _ := cfg.Resolve(SettingNotifyCallbackTTL, Override{}); got != "5" {
		t.Errorf("ttl = %q", got)
	}
}

func TestNotify_AFlagOverrideWins(t *testing.T) {
	f, err := LoadBytes([]byte(notifyConfig), "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	t.Setenv("NEWSROOM_TELEGRAM_BOT_TOKEN", "1234:env")
	t.Setenv("NEWSROOM_TELEGRAM_CHAT_ID", "-1")

	cfg := New(f, "test")
	got, source, err := cfg.Resolve(SettingNotifyTimeout, Override{Value: "90", Changed: true})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got != "90" || source != "cli" {
		t.Errorf("got (%q, %q)", got, source)
	}
}

// ---------------------------------------------------------------------------
// The credential is a reference, never a value
// ---------------------------------------------------------------------------

func TestNotify_RefusesALiteralBotToken(t *testing.T) {
	// The token is the one credential the surface holds. A literal in the file
	// would be a credential in a file that gets copied, backed up and pasted.
	body := "notify:\n  bot_token: \"123456789:AAExampleLiteralTokenHere\"\n"
	_, err := LoadBytes([]byte(body), "test")
	if !errors.Is(err, ErrSecretInConfig) {
		t.Fatalf("err = %v, want %v", err, ErrSecretInConfig)
	}
	if strings.Contains(err.Error(), "AAExampleLiteralTokenHere") {
		t.Errorf("the refusal quotes the secret: %v", err)
	}
}

func TestNotify_RefusesALiteralChatID(t *testing.T) {
	body := "notify:\n  chat_id: \"-1001234567890\"\n"
	if _, err := LoadBytes([]byte(body), "test"); !errors.Is(err, ErrSecretInConfig) {
		t.Fatalf("err = %v, want %v", err, ErrSecretInConfig)
	}
}

func TestSecretRefusal_NamesTheSettingItRefused(t *testing.T) {
	// "a secret setting must be {env: NAME}" is true and useless: the newsroom
	// has a dozen settings of that type, and an operator who wrote
	// notify.bot_token has no way to know which one the message is about. The
	// refusal therefore carries the path, and the path is only available from
	// the raw-document walk — the decoder tells a custom unmarshaler nothing
	// about where it was called. So the walk has to run before the decode, and
	// this is the test that notices if someone reorders them.
	cases := []struct {
		name string
		body string
		want string
	}{
		{"bot token", "notify:\n  bot_token: \"1234:SENTINEL-TOKEN-VALUE\"\n", "notify.bot_token"},
		{"llm key", "llm:\n  api_key: \"SENTINEL-KEY-VALUE\"\n", "llm.api_key"},
		{"server token", "server:\n  token: \"SENTINEL-TOKEN-VALUE\"\n", "server.token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadBytes([]byte(tc.body), "test")
			if !errors.Is(err, ErrSecretInConfig) {
				t.Fatalf("err = %v, want %v", err, ErrSecretInConfig)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the refusal does not name %q: %v", tc.want, err)
			}
			if strings.Contains(err.Error(), "SENTINEL") {
				t.Errorf("the refusal quotes the secret: %v", err)
			}
		})
	}
}

func TestSecretRefusal_DoesNotGuessASettingItCannotName(t *testing.T) {
	// chat_id is an APIKey field but its name is not one the heuristic covers,
	// and the heuristic must not be widened to cover it: matching "id" would
	// refuse profile_id and run_id, which are not secrets. The type-level
	// refusal is the backstop, and it says "a secret setting" rather than
	// inventing a name.
	body := "notify:\n  chat_id: \"-1001234567890\"\n"
	_, err := LoadBytes([]byte(body), "test")
	if !errors.Is(err, ErrSecretInConfig) {
		t.Fatalf("err = %v, want %v", err, ErrSecretInConfig)
	}
	if strings.Contains(err.Error(), "notify.chat_id") {
		t.Errorf("the refusal claims a path the walk could not have found: %v", err)
	}
	if !strings.Contains(err.Error(), "a secret setting") {
		t.Errorf("the refusal does not say what it refused: %v", err)
	}
}

func TestNotify_RefusesATokenWithAnExtraKey(t *testing.T) {
	// `{env: X, value: Y}` looks like a reference and carries the secret.
	body := "notify:\n  bot_token:\n    env: NEWSROOM_TELEGRAM_BOT_TOKEN\n    value: leaked\n"
	if _, err := LoadBytes([]byte(body), "test"); !errors.Is(err, ErrSecretInConfig) {
		t.Fatalf("err = %v, want %v", err, ErrSecretInConfig)
	}
}

func TestNotify_RefusesAnEnvironmentNameThatIsNotAName(t *testing.T) {
	body := "notify:\n  bot_token:\n    env: \"not a name\"\n"
	if _, err := LoadBytes([]byte(body), "test"); !errors.Is(err, ErrSecretInConfig) {
		t.Fatalf("err = %v, want %v", err, ErrSecretInConfig)
	}
}

func TestNotify_RefusesAPublicationCredential(t *testing.T) {
	// The newsroom does not publish. A field that could hold a publication
	// credential would be one the newsroom has no use for and cannot guard.
	for _, key := range []string{"publish_token", "publish_api_key", "channel_credentials"} {
		t.Run(key, func(t *testing.T) {
			body := "notify:\n  " + key + ": {env: SOMETHING}\n"
			if _, err := LoadBytes([]byte(body), "test"); err == nil {
				t.Errorf("notify accepted %q", key)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// The bounds
// ---------------------------------------------------------------------------

func TestNotify_BoundsTheTimeout(t *testing.T) {
	cases := []struct {
		value string
		ok    bool
	}{
		{"0", true},
		{"30", true},
		{"86400", true},
		{"-1", false},
		{"86401", false},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			_, err := LoadBytes([]byte("notify:\n  enabled: true\n  timeout: "+tc.value+"\n"), "test")
			if err != nil {
				if tc.ok {
					t.Fatalf("LoadBytes: %v", err)
				}
				return
			}
			if !tc.ok {
				t.Errorf("timeout %s was accepted", tc.value)
			}
		})
	}
}

func TestNotify_BoundsTheCallbackTTL(t *testing.T) {
	cases := []struct {
		value string
		ok    bool
	}{
		{"0", true},
		{"1", true},
		{"30", true},
		{"31", false},
		{"-1", false},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			_, err := LoadBytes([]byte("notify:\n  enabled: true\n  callback_ttl_days: "+tc.value+"\n"), "test")
			if err != nil {
				if tc.ok {
					t.Fatalf("LoadBytes: %v", err)
				}
				return
			}
			if !tc.ok {
				t.Errorf("callback_ttl_days %s was accepted", tc.value)
			}
		})
	}
}

func TestNotify_RefusesABaseURLThatIsNotAURL(t *testing.T) {
	for _, value := range []string{"not a url", "/relative", "ftp://api.telegram.org"} {
		t.Run(value, func(t *testing.T) {
			body := "notify:\n  enabled: true\n  base_url: " + value + "\n"
			if _, err := LoadBytes([]byte(body), "test"); err == nil {
				t.Errorf("base_url %q was accepted", value)
			}
		})
	}
}

func TestNotify_RefusesAnUnknownKey(t *testing.T) {
	// A typo must fail loudly rather than leave the operator with a surface
	// that silently never turns on.
	body := "notify:\n  enabled: true\n  bot_tokesn: {env: X}\n"
	if _, err := LoadBytes([]byte(body), "test"); err == nil {
		t.Fatal("a misspelled key was accepted")
	}
}

// ---------------------------------------------------------------------------
// Nothing about the surface may reach a record
// ---------------------------------------------------------------------------

func TestNotify_HidesTheSecretFromResolveProvenance(t *testing.T) {
	f, err := LoadBytes([]byte(notifyConfig), "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	t.Setenv("NEWSROOM_TELEGRAM_BOT_TOKEN", "1234:the-real-token")
	t.Setenv("NEWSROOM_TELEGRAM_CHAT_ID", "-100123")

	cfg := New(f, "test")
	for _, name := range []string{SettingNotifyBotToken, SettingNotifyChatID} {
		value, source, err := cfg.Resolve(name, Override{})
		if err != nil {
			t.Fatalf("Resolve(%s): %v", name, err)
		}
		// The resolved value is the secret; the *source* the operator reads in
		// `config show` must be the reference, never the value.
		if strings.Contains(source, "1234:the-real-token") {
			t.Errorf("%s leaked into its source: %q", name, source)
		}
		if source != "env:NEWSROOM_TELEGRAM_BOT_TOKEN" && source != "env:NEWSROOM_TELEGRAM_CHAT_ID" {
			t.Errorf("%s source = %q", name, source)
		}
		if value == "" {
			t.Errorf("%s resolved to nothing", name)
		}
	}
}

func TestNotify_SecretValuesAreRedacted(t *testing.T) {
	f, err := LoadBytes([]byte(notifyConfig), "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	t.Setenv("NEWSROOM_TELEGRAM_BOT_TOKEN", "1234:the-real-token")
	t.Setenv("NEWSROOM_TELEGRAM_CHAT_ID", "-100123")

	cfg := New(f, "test")
	// SecretValues feeds the workspace sanitizer: anything it returns is a
	// string that must be scrubbed from every artifact a run writes.
	secrets := cfg.SecretValues(nil)
	for _, want := range []string{"1234:the-real-token", "-100123"} {
		found := false
		for _, s := range secrets {
			if s == want {
				found = true
			}
		}
		if !found {
			t.Errorf("%q is not in SecretValues; a run artifact could carry it unsanitized", want)
		}
	}
}

func TestNotify_RefusesAFlagThatIsNotAFlag(t *testing.T) {
	// The enabled flag is a boolean, at every layer. A config file saying
	// "enabled: maybe" must fail rather than be read as a truthy string, because
	// the difference between "off" and "on" here is whether the newsroom starts
	// talking to an outside service. The environment is checked too: an
	// operator who exports ENABLED=ture has made a typo, and silently treating
	// it as "off" hides it until the surface never sends anything.
	for _, value := range []string{"maybe", "ture", "enabled", "2"} {
		t.Run("file/"+value, func(t *testing.T) {
			body := "notify:\n  enabled: " + value + "\n"
			if _, err := LoadBytes([]byte(body), "test"); err == nil {
				t.Errorf("notify.enabled: %q was accepted", value)
			}
		})
	}
	f, err := LoadBytes([]byte("notify:\n  enabled: true\n"), "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	cfg := New(f, "test")
	for _, value := range []string{"maybe", "ture", "yes please"} {
		t.Run("env/"+value, func(t *testing.T) {
			t.Setenv("NEWSROOM_NOTIFY_ENABLED", value)
			if got, _, err := cfg.Resolve(SettingNotifyEnabled, Override{}); err == nil {
				t.Errorf("NEWSROOM_NOTIFY_ENABLED=%q resolved to %q", value, got)
			}
		})
	}
	for _, value := range []string{"true", "false", "1", "0"} {
		t.Run("env/"+value, func(t *testing.T) {
			t.Setenv("NEWSROOM_NOTIFY_ENABLED", value)
			if _, _, err := cfg.Resolve(SettingNotifyEnabled, Override{}); err != nil {
				t.Errorf("NEWSROOM_NOTIFY_ENABLED=%q was refused: %v", value, err)
			}
		})
	}
}

func TestNotifySection_HasNoPublicationField(t *testing.T) {
	// The section is checked through the parser rather than through reflection:
	// a field added later has to survive the same "no credential here"
	// requirement as the ones that exist today, and the parser is the only
	// thing that decides what a config file may contain.
	body := []byte(`
notify:
  enabled: true
  bot_token: {env: NEWSROOM_TELEGRAM_BOT_TOKEN}
  chat_id: {env: NEWSROOM_TELEGRAM_CHAT_ID}
`)
	f, err := LoadBytes(body, "test")
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	if f.Notify.Enabled == nil || !*f.Notify.Enabled {
		t.Error("the enabled flag did not resolve")
	}
	if f.Notify.BotToken == nil || f.Notify.BotToken.Env != "NEWSROOM_TELEGRAM_BOT_TOKEN" {
		t.Errorf("bot_token = %+v", f.Notify.BotToken)
	}
	if f.Notify.ChatID == nil || f.Notify.ChatID.Env != "NEWSROOM_TELEGRAM_CHAT_ID" {
		t.Errorf("chat_id = %+v", f.Notify.ChatID)
	}
	// No field anywhere in the section can hold a publication credential.
	for _, key := range []string{"publish_token", "publish_chat", "publish_api_key", "bluesky", "mastodon"} {
		if _, err := LoadBytes([]byte("notify:\n  "+key+": {env: X}\n"), "test"); err == nil {
			t.Errorf("notify accepted %q", key)
		}
	}
}

func TestValidateSecretKeys_DescendsToAnyDepth(t *testing.T) {
	// The walk is exported because other local YAML sources enforce the same
	// rule — an editorial bundle file, for instance — and those nest deeper
	// than the config file does. A walk that stopped one level down would
	// accept a literal credential in anything it did not know the shape of,
	// which is the only kind of file it exists for.
	cases := []struct {
		name string
		body string
	}{
		{"two levels", "notify:\n  bot_token: \"1234:SENTINEL\"\n"},
		{"three levels", "publications:\n  mundodolphins:\n    api_key: \"SENTINEL\"\n"},
		{"four levels", "a:\n  b:\n    c:\n      token: \"SENTINEL\"\n"},
		{"inside a sequence", "targets:\n  - name: one\n    private_key: \"SENTINEL\"\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var doc yaml.Node
			if err := yaml.Unmarshal([]byte(tc.body), &doc); err != nil {
				t.Fatalf("yaml.Unmarshal: %v", err)
			}
			err := ValidateSecretKeys(&doc)
			if !errors.Is(err, ErrSecretInConfig) {
				t.Fatalf("err = %v, want %v", err, ErrSecretInConfig)
			}
			if strings.Contains(err.Error(), "SENTINEL") {
				t.Errorf("the refusal quotes the secret: %v", err)
			}
		})
	}
}

func TestValidateSecretKeys_AcceptsAReferenceAtAnyDepth(t *testing.T) {
	// The other half: the walk must not reject a well-formed reference just
	// because it is nested, or a correct config would be refused.
	body := "publications:\n  mundodolphins:\n    api_key:\n      env: PUBLICATION_API_KEY\n"
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	if err := ValidateSecretKeys(&doc); err != nil {
		t.Errorf("a nested env reference was refused: %v", err)
	}
}

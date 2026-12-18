package notify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// Button → endpoint mapping
// ---------------------------------------------------------------------------

func TestButtonEndpoint_MapsEveryActionToTheRouteThatExists(t *testing.T) {
	cases := []struct {
		button Button
		want   string
	}{
		{Button{Action: ActionOpenRun, RunID: "r1"}, "GET /api/v1/runs/r1"},
		{Button{Action: ActionReview, RunID: "r1"}, "GET /api/v1/runs/r1/review"},
		{Button{Action: ActionArtifact, RunID: "r1"}, "GET /api/v1/runs/r1/artifacts/article"},
		{Button{Action: ActionCancel, RunID: "r1"}, "POST /api/v1/runs/r1/cancel"},
		{Button{Action: ActionRetry, RunID: "r1", Stage: "write"}, "POST /api/v1/runs/r1/stages/write/retry"},
	}
	for _, tc := range cases {
		t.Run(string(tc.button.Action), func(t *testing.T) {
			ep, ok := tc.button.Endpoint()
			if !ok {
				t.Fatalf("%s has no endpoint", tc.button.Action)
			}
			if got := ep.String(); got != tc.want {
				t.Errorf("Endpoint() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestButtonEndpoint_RefusesWhatItCannotRoute(t *testing.T) {
	cases := []struct {
		name   string
		button Button
	}{
		{"no run", Button{Action: ActionCancel}},
		{"blank run", Button{Action: ActionCancel, RunID: "  "}},
		{"retry with no stage", Button{Action: ActionRetry, RunID: "r1"}},
		{"unknown action", Button{Action: Action("publish"), RunID: "r1"}},
		{"empty action", Button{RunID: "r1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if ep, ok := tc.button.Endpoint(); ok {
				t.Fatalf("%s mapped to %q; it must be refused", tc.name, ep)
			}
		})
	}
}

func TestButtonEndpoint_NeverRoutesToPublication(t *testing.T) {
	// The whole point of the surface is that it cannot publish. Every action
	// it knows must map somewhere outside the publication routes.
	for _, a := range []Action{ActionOpenRun, ActionReview, ActionArtifact, ActionCancel, ActionRetry} {
		ep, ok := Button{Action: a, RunID: "r1", Stage: "write"}.Endpoint()
		if !ok {
			continue
		}
		if strings.Contains(ep.Path, "publication") || strings.Contains(ep.Path, "approve") {
			t.Errorf("%s maps to %q; the review surface must not reach publication", a, ep)
		}
	}
	// The set is closed. Every plausible name someone might reach for — and
	// especially the publication verbs the ticket keeps out of the newsroom —
	// has to be refused, because a name that verifies is a name that acts.
	for _, name := range []string{
		"", "approve", "approve_publication", "publish", "post", "delete",
		"anything", "open_run ", "OPEN_RUN", "Cancel", "retry ",
	} {
		if KnownAction(Action(name)) {
			t.Errorf("%q is not an action this surface implements", name)
		}
	}
	for _, a := range []Action{ActionOpenRun, ActionReview, ActionArtifact, ActionCancel, ActionRetry} {
		if !KnownAction(a) {
			t.Errorf("%s is an action this surface implements", a)
		}
	}
}

func TestParseToken_RefusesAGenuineTokenWithTheWrongShape(t *testing.T) {
	// The signature is checked first, so a hand-built payload with too few
	// fields only reaches the shape check if it was signed by someone holding
	// the bot token. That someone is the newsroom itself, and a payload it
	// wrote with the wrong number of fields must be refused rather than read
	// out of bounds.
	sign := func(payload string) string {
		mac := hmac.New(sha256.New, []byte("1234:secret"))
		mac.Write([]byte(payload))
		return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + hex.EncodeToString(mac.Sum(nil))
	}
	for _, payload := range []string{"r1", "r1|cancel", "r1|cancel|", "|cancel||"} {
		if _, _, _, _, ok := ParseToken("1234:secret", sign(payload)); ok {
			t.Errorf("a signed payload with the wrong shape parsed: %q", payload)
		}
	}
	// The shape the package writes does parse, so the check above is not simply
	// refusing everything.
	if _, _, _, _, ok := ParseToken("1234:secret", sign("r1|cancel||"+fmt.Sprintf("%d", testNow.Unix()))); !ok {
		t.Error("the shape this package writes must parse")
	}
}

func TestButtonsFor_DependsOnHowTheRunEnded(t *testing.T) {
	cases := []struct {
		status string
		want   []Action
	}{
		{StatusSucceeded, []Action{ActionOpenRun, ActionReview, ActionArtifact}},
		{StatusFailed, []Action{ActionOpenRun, ActionReview, ActionRetry, ActionRetry, ActionRetry, ActionRetry}},
		{StatusCancelled, []Action{ActionOpenRun, ActionReview}},
		{"running", []Action{ActionOpenRun, ActionReview, ActionCancel}},
	}
	for _, tc := range cases {
		t.Run(tc.status, func(t *testing.T) {
			got := ButtonsFor(RunFacts{RunID: "r1", Status: tc.status})
			if len(got) != len(tc.want) {
				t.Fatalf("got %d buttons (%v), want %d (%v)", len(got), actionsOf(got), len(tc.want), tc.want)
			}
			for i, want := range tc.want {
				if got[i].Action != want {
					t.Errorf("button %d is %q, want %q", i, got[i].Action, want)
				}
			}
		})
	}
}

func TestButtonsFor_OffersTheStagesAFailedRunIsRetriedFrom(t *testing.T) {
	got := ButtonsFor(RunFacts{RunID: "r1", Status: StatusFailed})
	var stages []string
	for _, b := range got {
		if b.Action == ActionRetry {
			stages = append(stages, b.Stage)
		}
	}
	want := strings.Join(RetryableStages, ",")
	if got := strings.Join(stages, ","); got != want {
		t.Errorf("retry stages = %q, want %q", got, want)
	}
}

func actionsOf(buttons []Button) []Action {
	out := make([]Action, 0, len(buttons))
	for _, b := range buttons {
		out = append(out, b.Action)
	}
	return out
}

// ---------------------------------------------------------------------------
// Callback tokens
// ---------------------------------------------------------------------------

func TestSignToken_RoundTrips(t *testing.T) {
	at := testNow
	token := SignToken("1234:secret", "r1", ActionRetry, "write", at)
	runID, action, stage, issued, ok := ParseToken("1234:secret", token)
	if !ok {
		t.Fatalf("a token this package wrote did not parse")
	}
	if runID != "r1" || action != ActionRetry || stage != "write" || !issued.Equal(at) {
		t.Errorf("parsed (%q, %q, %q, %v)", runID, action, stage, issued)
	}
}

func TestParseToken_RefusesAnythingItDidNotWrite(t *testing.T) {
	valid := SignToken("1234:secret", "r1", ActionCancel, "", testNow)
	cases := []struct {
		name  string
		token string
	}{
		{"empty", ""},
		{"no signature", "abc"},
		{"garbage signature", valid + "zz"},
		{"tampered payload", tamper(valid)},
		{"signed with another key", SignToken("other-key", "r1", ActionCancel, "", testNow)},
		{"not base64", "!!!.aaa"},
		{"payload with too few parts", SignToken("k", "r1", ActionCancel, "", testNow)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, _, _, ok := ParseToken("1234:secret", tc.token); ok {
				t.Error("a token this package did not write must not parse")
			}
		})
	}
}

// tamper flips the last character of the payload half of a token.
func tamper(token string) string {
	body, sig, _ := strings.Cut(token, ".")
	if body == "" {
		return token
	}
	b := []byte(body)
	if b[len(b)-1] == 'A' {
		b[len(b)-1] = 'B'
	} else {
		b[len(b)-1] = 'A'
	}
	return string(b) + "." + sig
}

// ---------------------------------------------------------------------------
// Callback verification
// ---------------------------------------------------------------------------

func notifierAt(t *testing.T, now time.Time, ttl time.Duration) *Notifier {
	t.Helper()
	n, err := New(Config{
		BaseURL:     "https://api.telegram.org",
		BotToken:    "1234:secret",
		ChatID:      "-100123",
		CallbackTTL: ttl,
		Clock:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return n
}

func TestVerifyCallback_AcceptsAButtonThisNotifierIssued(t *testing.T) {
	n := notifierAt(t, testNow, DefaultCallbackTTL)
	token := SignToken(n.cfg.BotToken, "r1", ActionReview, "", testNow)

	cb, err := n.VerifyCallback(token)
	if err != nil {
		t.Fatalf("VerifyCallback: %v", err)
	}
	if cb.RunID != "r1" || cb.Action != ActionReview {
		t.Errorf("got %+v", cb)
	}
}

func TestVerifyCallback_RefusesAnActionTheSurfaceDoesNotHave(t *testing.T) {
	n := notifierAt(t, testNow, DefaultCallbackTTL)
	// A signature this newsroom could only have written for an action it does
	// not implement: the token is genuine, the action is not.
	token := SignToken(n.cfg.BotToken, "r1", Action("publish_run"), "", testNow)

	_, err := n.VerifyCallback(token)
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if reason, _ := Refused(err); reason != "unknown" {
		t.Errorf("reason = %q, want unknown", reason)
	}
}

func TestVerifyCallback_RefusesACallbackNamingNoRun(t *testing.T) {
	n := notifierAt(t, testNow, DefaultCallbackTTL)
	token := SignToken(n.cfg.BotToken, "", ActionReview, "", testNow)
	if _, err := n.VerifyCallback(token); err == nil {
		t.Fatal("a callback with no run must be refused")
	}
}

func TestVerifyCallback_RefusesAForgedToken(t *testing.T) {
	n := notifierAt(t, testNow, DefaultCallbackTTL)
	_, err := n.VerifyCallback(SignToken("not-the-key", "r1", ActionCancel, "", testNow))
	if reason, _ := Refused(err); reason != "malformed" {
		t.Errorf("reason = %q, want malformed", reason)
	}
}

func TestVerifyCallback_RefusesAStaleButton(t *testing.T) {
	n := notifierAt(t, testNow.Add(48*time.Hour), 24*time.Hour)
	token := SignToken(n.cfg.BotToken, "r1", ActionRetry, "write", testNow)
	n.used.record(token, testNow)

	_, err := n.VerifyCallback(token)
	if reason, _ := Refused(err); reason != "stale" {
		t.Errorf("reason = %q, want stale", reason)
	}
}

func TestVerifyCallback_AcceptsAButtonInsideItsTTL(t *testing.T) {
	n := notifierAt(t, testNow.Add(23*time.Hour), 24*time.Hour)
	token := SignToken(n.cfg.BotToken, "r1", ActionReview, "", testNow)

	if _, err := n.VerifyCallback(token); err != nil {
		t.Fatalf("a button inside its TTL was refused: %v", err)
	}
}

func TestVerifyCallback_RefusesAReplayedButton(t *testing.T) {
	n := notifierAt(t, testNow, DefaultCallbackTTL)
	token := SignToken(n.cfg.BotToken, "r1", ActionRetry, "write", testNow)

	if _, err := n.VerifyCallback(token); err != nil {
		t.Fatalf("first press: %v", err)
	}
	_, err := n.VerifyCallback(token)
	if reason, _ := Refused(err); reason != "replayed" {
		t.Errorf("reason = %q, want replayed", reason)
	}
}

func TestVerifyCallback_RefusesABlindActionAndAStagelessRetry(t *testing.T) {
	n := notifierAt(t, testNow, DefaultCallbackTTL)

	cases := []struct {
		name   string
		action Action
		stage  string
		want   string
	}{
		{"unknown action", Action("publish_run"), "", "unknown"},
		{"retry with no stage", ActionRetry, "", "malformed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			token := SignToken(n.cfg.BotToken, "r1", tc.action, tc.stage, testNow)
			n.used.record(token, testNow)
			_, err := n.VerifyCallback(token)
			if reason, _ := Refused(err); reason != tc.want {
				t.Errorf("reason = %q, want %q", reason, tc.want)
			}
		})
	}
}

func TestCallbackError_NamesAReplayDistinctly(t *testing.T) {
	// A replay is a refusal, and a caller that only asks "may I act on this"
	// should not have to know that. A caller that wants to tell the operator
	// "you already pressed this" from "this is not your button" asks for
	// ErrAlreadySent and gets an answer.
	replay := &CallbackError{Reason: ReasonReplayed}
	if !errors.Is(replay, ErrRejected) {
		t.Error("a replay must be a refusal")
	}
	if !errors.Is(replay, ErrAlreadySent) {
		t.Error("a replay must be distinguishable as a replay")
	}
	stale := &CallbackError{Reason: ReasonStale}
	if !errors.Is(stale, ErrRejected) {
		t.Error("a stale button must be a refusal")
	}
	if errors.Is(stale, ErrAlreadySent) {
		t.Error("a stale button is not a replay")
	}
	if errors.Is(stale, errors.New("something else")) {
		t.Error("an unrelated error must not match")
	}
}

func TestRefused_ReportsTheReasonAndWhetherItIsARefusal(t *testing.T) {
	reason, ok := Refused(&CallbackError{Reason: ReasonUnknown})
	if !ok || reason != ReasonUnknown {
		t.Errorf("got (%q, %v)", reason, ok)
	}
	reason, ok = Refused(errors.New("plain"))
	if ok || reason != "" {
		t.Errorf("an ordinary error is not a refusal: (%q, %v)", reason, ok)
	}
	if _, ok := Refused(nil); ok {
		t.Error("nil is not a refusal")
	}
}

func TestVerifyCallback_RefusesAButtonIssuedInTheFuture(t *testing.T) {
	n := notifierAt(t, testNow, DefaultCallbackTTL)
	token := SignToken(n.cfg.BotToken, "r1", ActionReview, "", testNow.Add(2*time.Hour))

	if _, err := n.VerifyCallback(token); err == nil {
		t.Fatal("a button that has not been issued yet must be refused")
	}
}

func TestIssueButtons_SignsEveryButtonItMints(t *testing.T) {
	n := notifierAt(t, testNow, DefaultCallbackTTL)
	buttons := n.Buttons(RunFacts{RunID: "r1", Status: StatusSucceeded})
	if len(buttons) == 0 {
		t.Fatal("no buttons")
	}
	for _, b := range buttons {
		if b.Token == "" {
			t.Fatalf("%s was minted without a token", b.Action)
		}
		if !b.IssuedAt.Equal(testNow) {
			t.Errorf("%s was minted at %v, want %v", b.Action, b.IssuedAt, testNow)
		}
		// Every issued button must verify, or the operator presses a button
		// and the newsroom refuses its own message.
		runID, action, stage, issued, ok := ParseToken(n.cfg.BotToken, b.Token)
		if !ok {
			t.Fatalf("%s carries a token that does not parse", b.Action)
		}
		if runID != "r1" || action != b.Action || stage != b.Stage || !issued.Equal(testNow) {
			t.Errorf("%s verified as (%q, %q, %q, %v)", b.Action, runID, action, stage, issued)
		}
	}
}

func TestIssueButtons_GivesEveryButtonItsOwnToken(t *testing.T) {
	n := notifierAt(t, testNow, DefaultCallbackTTL)
	buttons := n.Buttons(RunFacts{RunID: "r1", Status: StatusFailed})
	seen := map[string]bool{}
	for _, b := range buttons {
		if seen[b.Token] {
			t.Fatalf("two buttons share a token: %s and %s", b.Action, b.Stage)
		}
		seen[b.Token] = true
	}
}

// ---------------------------------------------------------------------------
// The answer the operator reads
// ---------------------------------------------------------------------------

func TestAnswer_SaysWhatHappened(t *testing.T) {
	n := notifierAt(t, testNow, DefaultCallbackTTL)
	cases := []struct {
		name string
		cb   Callback
		err  error
		want string
	}{
		{"cancel", Callback{Action: ActionCancel, RunID: "r1"}, nil, "Cancelling run r1"},
		{"retry", Callback{Action: ActionRetry, Stage: "write", RunID: "r1"}, nil, "Retrying write"},
		{"replayed", Callback{Action: ActionCancel, RunID: "r1"},
			&CallbackError{Reason: "replayed"}, "already pressed"},
		{"stale", Callback{Action: ActionCancel, RunID: "r1"},
			&CallbackError{Reason: "stale"}, "expired"},
		{"application error", Callback{Action: ActionCancel, RunID: "r1"},
			errors.New("run not found"), "run not found"},
		// A press the newsroom could not read has no action to name, so the
		// reason is the only thing that can be said. "refused:" on its own reads
		// as a bug in the newsroom rather than as a refusal.
		{"unreadable press", Callback{},
			&CallbackError{Reason: ReasonMalformed, Message: "not a button this newsroom issued"},
			"not a button this newsroom issued"},
		{"unlabelled action", Callback{}, &CallbackError{Reason: ReasonUnknown},
			"refused"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := n.Answer(tc.cb, tc.err)
			if !strings.Contains(got, tc.want) {
				t.Errorf("Answer() = %q, want it to contain %q", got, tc.want)
			}
		})
	}
}

func TestCallbackLog_BoundsHowManyTokensItRemembers(t *testing.T) {
	l := newCallbackLog()
	l.bound = 3
	for i := 0; i < 5; i++ {
		l.record(string(rune('a'+i)), testNow)
	}
	if l.Len() != 3 {
		t.Fatalf("Len = %d, want the bound %d", l.Len(), l.bound)
	}
	// The oldest is forgotten; the newest is still remembered. markUsed reports
	// whether the token was *already* used, so a remembered token answers true
	// and a dropped one answers false.
	if !l.markUsed("e") {
		t.Error("the newest token should still be remembered")
	}
	if l.markUsed("a") {
		t.Error("the oldest token should have been dropped")
	}
}

func TestConstantTimeEqual(t *testing.T) {
	if !constantTimeEqual("abc", "abc") {
		t.Error("equal strings must compare equal")
	}
	if constantTimeEqual("abc", "abd") {
		t.Error("different strings must not")
	}
	if constantTimeEqual("abc", "ab") {
		t.Error("a prefix is not equal")
	}
}

func TestRandomToken_IsDistinctAndGuessableNowhere(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 20; i++ {
		tok := randomToken()
		if tok == "" {
			t.Fatal("randomToken returned nothing")
		}
		if seen[tok] {
			t.Fatal("randomToken repeated")
		}
		seen[tok] = true
	}
}

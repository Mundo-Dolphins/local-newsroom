# Remote review over Telegram

Issue #250. How an operator away from home reviews and steers a run, and why
this newsroom never publishes anything.

The web UI works on the LAN. The newsroom runs on a Raspberry Pi at home, and
the operator is often not on that LAN. This is the surface that closes that
gap: one message per finished run, with buttons that drive the API endpoints
that already existed.

The other half is the chat surface, which asks the newsroom for a run instead of
reviewing one: [`docs/telegram-chat.md`](telegram-chat.md). It shares this
surface's bot credential, its `notify.enabled` switch and the rule that the
newsroom never publishes.

> **The newsroom does not publish.**
>
> The review surface approves nothing and posts nothing. Approval marks a run
> approved; another service — `phins-news-bot` — reads the approved artifact
> from this newsroom's API and publishes it with its own checks. The newsroom
> has no publication credential and cannot be configured with one: the config
> parser refuses `notify.publish_token`, `notify.publish_api_key`,
> `notify.channel_credentials` and `notify.bluesky`. See §8.

---

## 1. The shape of it

```
a run reaches a terminal status
      │  app.ReportFinishedRun — never fails the run
      ▼
app.NotifyFacts             manifest + review verdict + fact-check report + article
      │  read from what the run already recorded, never recomputed
      ▼
notify.Render               one message: outcome, verdict, findings, article
      │  notify.ButtonsFor    the buttons for *that* outcome
      │  notify.SignToken     an HMAC per button, keyed with the bot token
      ▼
notify.Client.SendRun       POST /bot<token>/sendMessage, one button per row
      ▼
the operator presses one
      ▼
POST /api/v1/notify/callback   authenticated like the rest of the API
      │  notify.VerifyCallback  refuses forged, stale and replayed presses
      ▼
the same app.Service the REST routes use
```

Every arrow is a decision that is recorded somewhere you can read afterwards.

---

## 2. Turning it on

```yaml
# .newsroom.yaml
notify:
  enabled: true
  bot_token:
    env: NEWSROOM_TELEGRAM_BOT_TOKEN
  chat_id:
    env: NEWSROOM_TELEGRAM_CHAT_ID
  timeout: 15               # seconds, 0..86400
  callback_ttl_days: 3      # days, 0..30
```

Both credentials are **environment references and nothing else**. A literal is
refused by `config validate`, and the refusal names the setting it refused —
which is why the raw-document secret walk runs *before* the decode: the decoder
tells a custom unmarshaler nothing about where it was called, so a refusal from
the type could only say "a secret setting", and an operator with a dozen of
those would have to go and find out which one:

```
$ /tmp/newsroom250 config validate --config /tmp/cfg.yaml
Error: config: invalid config /tmp/cfg.yaml: secrets must not be stored in the config file:
"notify.bot_token" must be {env: NAME}, where NAME is the environment variable holding the
value; a literal secret is not allowed
```

The chat id is the one exception: `chat_id` is not a name the heuristic covers,
and widening it to match `id` would refuse `profile_id` and `run_id`, which are
not secrets. That refusal comes from the type instead and says "a secret
setting" rather than inventing a path it cannot know.

```
$ NEWSROOM_TELEGRAM_BOT_TOKEN=1234:secret /tmp/newsroom250 config show --config /tmp/cfg.yaml
  notify
    notify.enabled                       true                                         (config)
    notify.bot_token                     [REDACTED]                                   (env:NEWSROOM_TELEGRAM_BOT_TOKEN)
    notify.chat_id                       [REDACTED]                                   (env:NEWSROOM_TELEGRAM_CHAT_ID)
    notify.base_url                      https://api.telegram.org                     (default)
    notify.timeout                       15                                           (config)
    notify.callback_ttl_days             3                                            (config)
```

The chat id is marked a secret for the same reason the token is: it is an
operator-private conversation, and a config file is copied, committed and
screenshared. It is not a credential, and treating it as one costs nothing.

The surface is **off by default**. A newsroom that never heard of Telegram must
not start messaging an operator because an unrelated variable is set.

Every key resolves through the usual chain — environment, file, default — so
the same config file works against a staging Bot API by pointing
`NEWSROOM_NOTIFY_BASE_URL` somewhere else.

There is deliberately **no flag** for any of these settings. A flag value is
visible in the process list, and the first thing an operator reaches for with a
new surface is `--notify-bot-token`.

---

## 3. Checking the wiring

```
newsroom notify test
```

It sends **exactly one message and runs no pipeline**. The point is to find out
whether the bot token resolves, the chat exists and the Bot API is reachable
before a run finishes and the message matters. The message says plainly that it
is a test, because an operator who cannot tell a test from a run will act on
it:

```
Newsroom notify test

This message checks the wiring: the bot token resolves, the chat exists and the Bot API is reachable. No run produced it.

The newsroom does not publish. Approving a run here marks it approved; another service publishes it.
```

Exit status is 0 when the message was accepted and non-zero otherwise. A
configuration that is off, or on but incomplete, is a non-zero exit that names
the keys to set:

```
$ /tmp/newsroom250 notify test
notify: the review surface is not enabled
$ echo $?
1
```

The test message carries **no buttons**: a button that could be pressed on a
message that describes no run would be a button with nothing behind it.

---

## 4. What a finished run looks like

Produced by the code, not drawn by hand — a succeeded run:

```html
<b>Run finished</b>
Dolphins strengthen coastal monitoring
<i>news-daily</i>
<code>2026-12-17T09:30:00Z</code>

✅ ready: 3 claims checked, 0 findings

<b>Fact check</b>
• post 2: the quote "sea levels rose" is not in any source

<b>Article</b>
Post 1
Dolphins are strengthening coastal monitoring.

Post 2
Sea levels rose 4mm last year.
```

and the same run failed:

```html
<b>Run failed</b>
Dolphins strengthen coastal monitoring
<i>news-daily</i>
<code>2026-12-17T09:30:00Z</code>

⚠️ Not ready

<b>Run messages</b>
• discovery: no sources found
• llm: parked local after 2 failures
```

The order is the order a reader acts in: **what happened, whether it is usable,
what was flagged, what it says**. A reader who stops after the first line has
the verdict.

The verdict line is built by `review.Readiness` — the same call the review page
makes — so the message and the page cannot disagree about whether the run is
usable.

The findings come from the deterministic fact-check report the run already
wrote (§5 of `factcheck.md`). No model, no network, no new judgement: the
message reports what the pipeline already concluded.

### Bounds

A message is read on a phone, so it is bounded rather than complete:

| Bound | Value | Why |
|---|---|---|
| `maxArtifactBytes` | 1800 | the message budget less the parts that must fit |
| `maxListItems` | 5 | findings and run messages beyond that are counted, not lost |

A cut article ends with *…cut for length; the full text is behind the button*,
and a list over the cap ends with *…and 7 more*. **The cut lands on a character
boundary**: a message ending in half a character looks corrupted rather than
cut, and the two are not the same complaint.

Everything is sent with `parse_mode=HTML`, and every piece of run text is
escaped. HTML rather than Markdown v2 because HTML is the subset that cannot be
broken by an article containing an underscore — and an escaped article cannot
introduce markup, so a `<b>` in an article cannot bold half the message.

---

## 5. The buttons

The buttons **depend on the outcome**. A cancel button on a run that already
finished would be a button that does nothing, which is worse than no button.

| Outcome | Buttons |
|---|---|
| succeeded | Open run · Review · Read article |
| failed | Open run · Review · Retry discovery · Retry research · Retry write · Retry verify |
| cancelled | Open run · Review |
| anything else | Open run · Review · Cancel run |

Each button maps to an endpoint **that already exists**:

| Button | Endpoint |
|---|---|
| Open run | `GET /api/v1/runs/{id}` |
| Review | `GET /api/v1/runs/{id}/review` |
| Read article | `GET /api/v1/runs/{id}/artifacts/article` |
| Cancel run | `POST /api/v1/runs/{id}/cancel` |
| Retry {stage} | `POST /api/v1/runs/{id}/stages/{stage}/retry` |

The mapping is a table in `internal/notify` and nothing else. A callback
supplies an action *name* and a run ID; it never supplies a path, and a path
built from callback text is how a button becomes a request the operator did not
press. `APIPrefix` is the same prefix the REST routes are mounted under, so an
endpoint named there is a route that exists rather than a path this package
invented.

`RetryableStages` is a fixed list — discovery, research, write, verify — rather
than "whatever stages the run has", because a button pressed six hours ago has
to mean the same thing then as when it was minted, and a run's stage list
changes under it.

**Publication is not in the table.** There is no action for it, so there is no
endpoint for it, so there is nothing to press.

---

## 6. Callback tokens

Every button carries a token, and the token — not the action name — is what
proves the press.

```
base64url(runID | action | stage | unix) . hex(HMAC-SHA256(payload, botToken))
```

```
MjAyNjEyMTdUMDkzMDAwWi1hYmMxMjN8b3Blbl9ydW58fDE3OTc0OTk4MDA.0599d6a7…
```

The signature is keyed with the **bot token**, because it is the only secret
this surface already holds and deriving a second one would be a second thing to
configure, store and leak.

**Signing rather than recording issuance.** A token's proof that this newsroom
wrote it is its signature. An issuance record would be a second thing to forget,
and it would make a restart refuse buttons the newsroom had genuinely issued —
an operator away from home presses a button the next morning and gets an answer
rather than "this has expired". Only *use* is recorded, and that is what stops
a replay.

Three refusals, each with its own reason and its own answer to the operator:

| Reason | What happened | HTTP | The operator is told |
|---|---|---|---|
| `callback_malformed` | the token is not one this newsroom signed, names no run, or mints a retry with no stage | 403 | the button was refused |
| `callback_stale` | the press is older than `callback_ttl_days` | 403 | ⌛ this button has expired |
| `callback_replayed` | the action has already been taken | 403 | ℹ️ this button was already pressed |

A button minted in the future is `callback_malformed`: a clock that has moved,
or a token built by hand. Either way it is not a button.

A refusal is **not** a bad request and **not** a server error. The request was
well formed and the newsroom is declining to act on it, which is what 403 says.

Pressing a button twice does nothing the second time. Signing cannot expire, so
without the recorded use a captured callback would work forever.

---

## 7. The callback endpoint

```
POST /api/v1/notify/callback
Content-Type: application/json

{"token": "MjAyNjEyMTdUMDkzMDAwWi1hYmMxMjN8cmV2aWV3fHwxNzk3NDk5ODAw.350416e3…"}
```

It is authenticated like the rest of the API — the bearer token of issue #180,
checked by the host command before the route sees the request. A valid button
signature alone is not enough to reach the handler.

The route is **mounted only when a surface exists**. Without one it answers 501
rather than pretending.

The action then goes through **the same `app.Service` the REST routes use**, so
a button cannot reach a capability the API does not offer: there is no second
path into the pipeline here.

```json
{
  "action": "retry",
  "run_id": "20261217T093000Z-abc123",
  "stage": "write",
  "endpoint": "POST /api/v1/runs/20261217T093000Z-abc123/stages/write/retry",
  "performed": true,
  "answer": "🔁 Retrying write for run 20261217T093000Z-abc123."
}
```

The answer is the operator's only feedback on a phone: a pressed button that
goes silent reads as a broken button. It never carries a credential and never
claims the newsroom published anything.

The article button **confirms** the artifact rather than quoting it back. The
bytes are already available from the artifact route the button maps to, and
repeating them would put the article on the wire twice.

Every refusal answers in the shape the rest of the API uses, with the
notifier's own reason as the code:

```json
{
  "error": {
    "code": "callback_replayed",
    "message": "notify: this button has already been pressed; the action is not taken twice"
  }
}
```

and a newsroom with no surface configured does not pretend:

```json
{
  "error": {
    "code": "not_available",
    "message": "this newsroom has no review surface configured"
  }
}
```

| Status | Code | When |
|---|---|---|
| 400 | `bad_request` | the body is not JSON, or the token is missing or blank |
| 403 | `callback_malformed` / `callback_stale` / `callback_replayed` | a refusal (§6) |
| 409 | `conflict` | the button was valid but the run would not do it |
| 501 | `not_available` | no surface is configured |
| 500 | `internal` | verification failed for a reason that is not a refusal |

A 409 still carries the answer, because the operator pressed a button that was
fine and the newsroom is the thing that changed.

---

## 8. What the newsroom will not do

- **It has no publication credential.** `NotifySection` has six fields and none
  of them is one. The parser refuses the ones that would be.
- **It never posts.** The only outbound call this package makes is
  `POST /bot<token>/sendMessage` to the Bot API.
- **The handoff to the publisher is a pull.** `phins-news-bot` reads the
  approved artifact from `GET /api/v1/runs/{id}/artifacts/{kind}` and publishes
  it with its own checks. The newsroom pushes a *message*, never a draft.
- **The bot token never appears in an error.** A transport failure arrives
  wrapped in a `*url.Error` that names the URL it failed on, and this package's
  URL is `/bot<token>/sendMessage`. `redactURL` rewrites the message and keeps
  the cause, so `errors.Is(err, context.Canceled)` still works after redaction.
- **The credential never reaches a run record.** The run record and every
  artifact it writes pass through the workspace sanitizer, and `SecretValues`
  puts both the token and the chat id in it.

A notification failure **never fails a run**. A newsroom whose Telegram is
unreachable still finished its run, and losing the result because a notification
could not be delivered would be the wrong trade. `ReportFinishedRun` returns an
error for the caller to log and leaves the run record untouched either way.

---

## 9. Where the code is

| File | What it owns |
|---|---|
| `internal/notify/notify.go` | construction, `SendRun`, the token minting |
| `internal/notify/render.go` | the message: outcome, verdict, findings, article |
| `internal/notify/buttons.go` | the button set, the endpoint table, the tokens |
| `internal/notify/callback.go` | verification, the refusal reasons, the answer |
| `internal/notify/client.go` | the Bot API call, the bounds, the redaction |
| `internal/notify/factory/` | resolving the settings into a notifier |
| `internal/app/notify.go` | reading the run into message facts |
| `internal/webapi/notify.go` | `POST /api/v1/notify/callback` |
| `cmd/newsroom/notify_cmd.go` | `newsroom notify test` |

`internal/notify` imports nothing from `internal/app`, `internal/webapi` or
`internal/orchestrator`. It is the one package that talks to the outside world
for a reason other than research, and keeping it thin is what makes "the
newsroom does not publish" a fact about the code rather than a promise.
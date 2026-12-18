# Asking the newsroom for a run from Telegram

Issue #251, and the record of it in [#253](#10-the-record-of-the-conversation).
How an operator who is not on the LAN asks for an article or a thread, follows
it while it runs, and approves it — from a chat.

[#250](remote-review.md) is the other half: it pushes a message when a run
finishes and answers the buttons on it. This is the half that listens for what
the operator asks. Both halves share one bot credential, one callback
authentication and the same rule.

> **The newsroom does not publish.**
>
> Nothing here posts anything. Approving a run marks it approved; another
> service — `phins-news-bot` — reads the approved artifact from this newsroom's
> API and publishes it with its own checks. This surface holds no publication
> credential and cannot be configured with one.

---

## 1. The shape of it

```
an operator types /new the trade
      │
      ▼
notify.ReceiveUpdates getUpdates, long-polled and held open
      ▼
telegram.Table        chat + user → one row → one profile
      │  an unbound chat is refused and told what it would need
      ▼
command.Parse         /new, /recipe, /runs, … — free text is never a topic
      ▼
app.Service.StartNewRun   the same call the REST route and the TUI make
      ▼
telegram.follow       one message, re-read and edited when the state line moves
      ▼
/approve /reject      the same review endpoints the buttons of #250 use
```

Nothing in this surface invents a pipeline step. It is a transport: it turns a
message into the call the API already answers, and it turns the run's state back
into a message.

---

## 2. Turning it on

The bot credential is the one the review surface already uses, and
`notify.enabled` is the switch that turns Telegram on for both surfaces. One
bot, one token: **a newsroom that genuinely wants two bots configures two
newsrooms.**

```yaml
# .newsroom.yaml
notify:
  enabled: true
  bot_token:
    env: NEWSROOM_TELEGRAM_BOT_TOKEN

telegram:
  poll_timeout: 25            # seconds the poll is held open, 0..86400
  bindings:
    - chat_id: "191239431"
      profile: mundodolphins
      default_format: article

    - chat_id: "-1001234567890"   # a group
      user_id: "191239431"        # narrows the row to one person in it
      profile: javi
      default_recipe: week-review
      language: es
```

The token is an **environment reference and nothing else**; a literal is
refused by `config validate` exactly as it is for the review surface. A
`chat_id` is a routing key and not a secret, so it is written as a literal —
it is the one value in a binding an operator has to be able to read.

`telegram.poll_timeout` is a real setting and resolves through the usual chain;
the binding table is not, because a list has no name to resolve, no environment
variable and no default:

```
$ /tmp/newsroom251 config show --config /tmp/c3.yaml
  telegram
    telegram.poll_timeout                5                                            (config)
```

There is no `telegram.bindings` line in that output, and there never will be.

The surface is **off unless `notify.enabled` is true**. A newsroom that set a
binding table years ago and turned notifications off must not start answering
strangers:

```
$ /tmp/newsroom251 telegram --config /tmp/nolink.yaml
Error: telegram: the chat surface is off because notify.enabled is not true
$ echo $?
1
```

---

## 3. The binding table

A chat resolves to **one** profile. That single fact is the whole isolation
contract: a chat bound to an author layer cannot reach another layer's voice,
curated examples or recipes, because the newsroom never asks for them.

| key | required | meaning |
| --- | --- | --- |
| `chat_id` | yes | the chat the row serves |
| `user_id` | no | narrows the row to one person, for a chat several people share |
| `profile` | yes | the profile a run from this chat uses |
| `default_recipe` | no | the recipe a run uses when the command names none |
| `default_format` | no | `article`, `thread` or `hybrid` |
| `language` | no | the output language, used where nothing else named one |

Resolution is by specificity: a row narrowed to the person who asked wins over
the chat's own row, and the chat's own row wins over nothing at all.

```
$ /tmp/newsroom251 telegram --config /tmp/bad.yaml
Error: config: invalid config bad.yaml: telegram.bindings[1]: repeats the binding of chat 1 #1; one chat and one person must resolve to exactly one profile — give the second row a user_id or remove one of them
```

Two rows that serve the same chat *and* the same person are refused rather than
resolved by list order, because "the last one wins" would make a run depend on
the order of a YAML list. A chat with one row for the group and one row for a
person is **not** a collision and is not refused: the person gets their row and
everybody else gets the chat's own row, and `/profiles` lists both and marks the
one a run would use.

A chat with **no row is refused and told what it would need** — never defaulted
to the newsroom's own profile:

```
This chat is not bound to a profile, so it cannot start a run.

Ask the operator to add a row to telegram.bindings with this chat's id and the
profile it should run under. Nothing here reaches another author layer's voice,
examples or recipes, so a chat with no row is refused rather than defaulted.
```

The refusal is a *reply*, not an error. A chat with no row is a normal thing for
this surface to answer, and returning an error instead would record it in the
newsroom's log as a failure of the newsroom rather than as the answer somebody
got. Handling one message that cannot be served never stops the loop, so one
unreachable chat does not stop the newsroom answering the others.

---

## 4. Checking the wiring

```
newsroom telegram --dry-run
```

It answers **every bound chat once** and prints the row the newsroom read for
it. No workspace is created, no pipeline runs, and the surface does not start
listening — so a newsroom that is already running keeps receiving the bot's
updates.

```
$ NEWSROOM_TELEGRAM_BOT_TOKEN=123456:AAA /tmp/newsroom251 telegram --dry-run --config /tmp/c2.yaml
[newsroom] Config file: /tmp/c2.yaml
sent to chat 191239431 (profile mundodolphins)
newsroom telegram --dry-run: 1 message(s) sent, no run started
```

The message that goes out says what is bound and starts nothing:

```
This chat is bound.

Profile: mundodolphins
Default format: article

What this newsroom answers

/new — start a run on a topic
/recipe — start a run on a recipe
…
A run starts only from /new or /recipe. Free text is not a topic.

No run was started by this message.
```

Printing the row is the point: a row that binds the wrong profile is the
mistake worth catching before a run is ever started from it. A chat the newsroom
could not reach fails the check rather than passing quietly:

```
$ /tmp/newsroom251 telegram --dry-run --config /tmp/cfg.yaml
telegram: chat -100123, user 191239431 could not be reached: notify: the bot api answered 401 Unauthorized to sendMessage: …
Error: telegram: 2 of 2 bound chat(s) could not be reached
```

Every chat is tried even when one fails, so an operator fixing a table learns
about every bad row in one pass.

---

## 5. Listening

```
newsroom telegram [--workspace default] [--workspace-root .newsroom]
```

```
newsroom telegram: 1 bound chat(s), workspace "default"
  profile mundodolphins
```

The banner is a fact about the **configuration**, printed before the delivery
check, because it is true either way. What the surface decided comes after it,
through the log.

Updates are **long-polled**, not pushed to. The newsroom runs at home behind a
router; a webhook would need a public endpoint and a certificate renewal for a
surface that talks to one person. The poll is *held open* — `poll_timeout`
seconds, with the HTTP client allowed a fixed `pollSlack` of ten seconds beyond
it — so an idle newsroom makes one request a minute rather than one a second.

`poll_timeout` needs a bound of its own because `notify.timeout` is sized for a
*send*, which is over in a second: reusing it would make the poll time out on
precisely the requests that are working.

A newsroom that already registered a webhook for the review surface is refused
by name, because Telegram delivers each update to exactly one place and the
symptom of getting this wrong is a surface that sits there answering nothing:

```
$ /tmp/newsroom251 telegram --config /tmp/c3.yaml
newsroom telegram: 1 bound chat(s), workspace "default"
  profile mundodolphins
Error: telegram: the bot delivers to the webhook https://example.ngrok.io/hook, so long polling would receive nothing; remove the webhook to use the chat surface
```

A failed poll does not stop the loop. It waits `DefaultPollBackoff` and tries
again, and the update offset advances **before** the update is handled, so one
message the newsroom cannot answer is not replayed forever.

---

## 6. The commands

| command | what it does |
| --- | --- |
| `/new <topic>` | start a run on a topic |
| `/recipe <id> key=value …` | start a run on a recipe |
| `/suggest <topic>` | show what a topic would need before spending a run |
| `/runs` | the recent runs of this profile |
| `/status [run]` | read one run |
| `/follow [run]` | watch one run and edit one message as it moves |
| `/approve [run]` | mark one run approved for publication |
| `/reject [run]` | withdraw every approval a run holds |
| `/retry <stage> [run]` | re-run one stage of a run |
| `/cancel [run]` | stop the run in flight |
| `/profiles` | the profiles this chat may run under |
| `/recipes` | the recipes of this chat's author layer |
| `/help` | this list |

That list is the one `command.Commands` holds, and `/help`, the free-text
refusal and the unknown-command refusal all render from it, so the three cannot
disagree about what the surface answers.

A run starts **only** from `/new`, `/recipe` or a confirmed button. Free text is
never a topic on its own, because a message typed minutes into a run must not
spend ten minutes of model time by accident:

```
I only act on commands. A run starts from /new <topic> or /recipe <id>; anything else costs nothing.
```

A slash command the surface does not know is refused the same way, with the
list, rather than ignored.

**A recipe input value may contain spaces.** `/recipe week-review title=the trade`
passes `the trade`, not `the`. Anything left over that is not a `key=value` pair
is refused by name rather than dropped, because a value with no key would
disappear without a word.

The command name is lowercased and a trailing `@botname` is stripped, so
`/New@my_newsroom_bot` is `/new`.

---

## 7. Progress: one message, edited

A run on a Raspberry Pi takes minutes, and a message per stage is a
notification storm that buries the run that actually finished. So a followed run
**edits one message in place**, and only when the state line changes — which
happens at a stage boundary, not on every read:

```
run-1 · running
the trade
2/6 stages

✅ discovery
✅ research
⏳ write
⬜ verify
⬜ factcheck
⬜ render
```

An unchanged state produces **no edit at all**. What ends the loop is the
newsroom's own signal that the cycle finished, and not a status this surface
recognises: a run can end in a state none of `succeeded`, `failed` or `cancelled`
names, and a loop that only stopped on a status it knew would re-read the same
manifest forever.

The last message the operator is left with is therefore the *finished* run,
read once more after the signal arrives, and not the last stage seen.

Every answer is threaded **under the message that asked** (`reply_parameters`
on the send), so in a group where three people are asking for three things each
reply lands where the question was.

---

## 8. Approving

`/approve` and `/reject` are the review endpoints the buttons of #250 press,
reached from a command instead of a button. They go through the same code as
`newsroom serve`'s approval path, and the record says where the decision came
from:

```
approved from the Telegram chat
rejected from the Telegram chat
```

An approval that read as though it had happened in the web UI would be a record
pointing at the wrong place when somebody asks who approved the run.

Buttons work too, and a press is **always answered** — including one this
newsroom will not act on, because a button that goes silent reads as a broken
newsroom rather than as a refusal.

---

## 9. What the newsroom will not do

- **It does not publish.** No Bluesky credential exists in this process, and
  the config parser refuses one.
- **It does not start a run from free text.**
- **It does not queue a second run.** One run is in flight at a time, and the
  second ask is refused by naming the run that is already going rather than
  silently replacing it:

  ```
  ⏳ A run is already in flight, so this one was not started: …
  ```
- **It does not let one chat reach another profile.** The profile comes from the
  row, and every read path — `/runs`, `/status`, `/recipes`, a button — is
  filtered to it. A short run id resolves only on an exact single match; one
  that matches several is refused rather than guessed at:

  ```
  no run of javi starts with 2026
  2026 matches 3 runs of this profile; give more of the id
  run 20261217T093 belongs to another author layer
  ```
- **It does not log a credential.** The token is an environment reference, it
  is redacted in `config show`, and a URL in a log line is scrubbed by path
  shape so `/bot<token>/sendMessage` cannot reach a log file.

---

## 10. The record of the conversation

[#253](https://github.com/Mundo-Dolphins/local-newsroom/issues/253). Every update
the surface acts on leaves a record, whether or not the newsroom knew what to do
with it: a command somebody expected to exist should be a trace, not a shrug.

Two sinks, written one after the other. The **log line** goes out first and
unconditionally, so an operator watching the process sees what arrived even when
the durable record cannot be written:

```
audit: at=2026-12-18T12:59:10Z telegram-chat update=1002 chat=191239431 user=191239431 kind=message command="" profile=mundodolphins run="" outcome=refused redacted=1 detail="I only act on commands. A run starts from <code>/new &lt;topic&gt;</code> or <code>/recipe &lt;id&gt;</code>; anything else costs nothing."
```

The **durable record** is a document in the workspace, at
`<workspace-root>/state/telegram-chat.json`. It is the same workspace state every
other artifact uses — atomic, `0600`, and refused rather than written if it
still holds a credential — which is why the record survives log rotation and
needs no database to be configured.

### What a record holds

| field | what it says |
| --- | --- |
| `time` | when the update arrived, in UTC |
| `update_id`, `chat_id`, `user_id` | who asked, from where |
| `kind` | `message` or `callback` |
| `payload` | the command as typed, slash and all, or the callback's data |
| `command` | the command name the router matched |
| `profile` | the author layer the chat is bound to |
| `run` | the run the update maps to, once one was resolved |
| `outcome` | `started`, `answered`, `refused` or `unhandled` |
| `redacted` | how many credentials were replaced |
| `detail` | what the newsroom said, clipped to 200 runes |

The outcome is a closed set, and `unhandled` is one of its members rather than
the absence of a record:

| outcome | when |
| --- | --- |
| `started` | the newsroom began work — a run started, a stage re-run |
| `answered` | the newsroom answered the ask |
| `refused` | the newsroom declined: an unbound chat, a forged press, an approval with no publisher |
| `unhandled` | no route matched, and the chat was told so |

### What is redacted, and what is not

Message text is recorded because it *is* the question, so it is recorded whole —
up to 500 runes, clipped with an ellipsis. Anything credential-shaped inside it
is replaced before the record is written, and so is any configured secret value
appearing verbatim: a bot token typed into a chat as a bare string has no
assignment and no header for a pattern to recognise, and the newsroom knows the
operator's values by name.

What is **not** redacted is the chat and the user id. They are routing keys, not
credentials, and a record that redacted the person asking would answer nobody's
question but its own. The same policy is applied again where the record is
printed, because a file on disk is also a file an operator can edit.

### Reading it

```
newsroom telegram history                 the last 7 days
newsroom telegram history --days 30       the last 30 days
newsroom telegram history --chat 191239431
newsroom telegram history --outcome unhandled
```

```
2026-12-18T12:59:10Z  chat 191239431  user 191239431  hola, como estas token=[REDACTED]  refused — I only act on commands. A run starts from <code>/new &lt;topic&gt;</code> or <code>/recipe &lt;id&gt;</code>; anything else costs nothing.
2026-12-18T12:59:10Z  chat 191239431  user 191239431  /nonsense  unhandled — I do not know <code>/nonsense</code>.
newsroom telegram history: 3 record(s) in the last 7 day(s)
```

`--chat`, `--user`, `--outcome` and `--limit` narrow the read, and the summary
says how many records the window dropped — so a gap in the list is a record that
was pruned, not one that was never written.

### How much is kept

`telegram.audit_retain_days` (default 90, ceiling 3650) and
`telegram.audit_max_records` (default 5000, ceiling 100000) bound the document.
The bound keeps the **newest** records, and the count of what it removed is part
of the document rather than of the log line, so it outlives the process that
first reported it.

---

## 11. Where the code is

| file | what it owns |
| --- | --- |
| `internal/config/config.go` | the `telegram:` section, its rules and its refusals |
| `internal/notify/updates.go` | `getUpdates`, `editMessageText`, `answerCallbackQuery` |
| `internal/telegram/binding.go` | the table: chat + user → one row |
| `internal/telegram/command.go` | the command grammar |
| `internal/telegram/commands.go` | the handlers |
| `internal/telegram/press.go` | button presses |
| `internal/telegram/render.go` | the messages, and the length ceiling |
| `internal/telegram/wire_test.go` | the real notifier against a fake Bot API |
| `internal/audit/audit.go` | the record's shape, its closed set of outcomes |
| `internal/audit/recorder.go` | the two sinks, the redaction and the bound |
| `cmd/newsroom/telegram_cmd.go` | `newsroom telegram` |
| `cmd/newsroom/telegram_history_cmd.go` | `newsroom telegram history` |

---

## 12. The other half

[#250](remote-review.md) is the review surface: one message when a run finishes,
buttons that press the API, signed callback tokens, and the endpoint the buttons
press. It shares this surface's bot credential, its `notify.enabled` switch and
its rule that the newsroom never publishes.

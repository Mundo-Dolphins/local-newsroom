# Web UI Operator Guide

Version: v0.9 (the web UI epic)
Status: Operator guide
Related: [`web-ui-v0.9.md`](web-ui-v0.9.md) (design record) ·
[`web-api-v0.9.md`](web-api-v0.9.md) (API reference) ·
[`first-usable-workflow.md`](first-usable-workflow.md) ·
[`recipes-v0.6.md`](recipes-v0.6.md) ·
[`examples/newsroom.example.yaml`](../examples/newsroom.example.yaml)

This is the operator's path from a **configuration file to a finished, reviewed
article using nothing but a browser**. Everything the CLI and the TUI do, the
web UI does too — it is the same application service behind an HTTP surface,
so a run started here produces the same manifest, the same review bundle and
the same publication record as `newsroom run`.

The whole thing is one binary:

```bash
make serve        # build dist/newsroom and start it
```

then open <http://127.0.0.1:8787/>. There is no second process, no web server
to install and nothing to `npm install` — the interface is embedded in the
binary. Hostnames, ports, model names and paths below are **placeholders**;
replace them with your own.

---

## 1. What you need

| Piece | What it is | Required |
| --- | --- | --- |
| `newsroom` | the CLI; `newsroom serve` is the web UI's host | yes |
| a config file | one YAML file every command shares (section 2) | yes |
| an LLM endpoint | any OpenAI-compatible `/chat/completions` server — oMLX, Ollama, LM Studio, vLLM | yes |
| a SearXNG instance | web discovery for a topic that has no URLs yet | optional |
| a profile tree | writing profiles and recipes under `profiles.root` | optional, but a recipe is how you get the good form (section 5) |
| a browser | anything current: Chrome, Safari, Firefox | yes |

Check the configuration before starting anything:

```bash
newsroom config validate    # the file parses and every reference resolves
newsroom config show        # the effective configuration, credentials redacted
```

## 2. Configure

Copy the example and edit it. The lookup order is the one every command uses —
`--config`, then `$NEWSROOM_CONFIG`, then `./.newsroom.yaml`, then
`$XDG_CONFIG_HOME/newsroom/config.yaml`, then `~/.newsroom.yaml`:

```bash
cp examples/newsroom.example.yaml ~/.newsroom.yaml
$EDITOR ~/.newsroom.yaml
```

The four sections the web UI cares about:

```yaml
llm:
  base_url: http://mac-studio:11434/v1     # your model server
  model: llama3.1:70b
  api_key:
    env: OMLX_API_KEY                      # a reference, never the key

search:
  base_url: http://raspi-search:8080       # your SearXNG
  language: en
  max_sources: 20

profiles:
  root: /data/newsroom/profiles
  name: javi

server:
  addr: 127.0.0.1:8787                     # what `newsroom serve` binds
  # token:                                 # only for non-loopback binds
  #   env: NEWSROOM_WEB_TOKEN
```

Credentials live **only in the environment the server is started from**. A key
field holds a reference (`{env: OMLX_API_KEY}`); a literal secret in the config
file is rejected at load time, and no credential is ever written to a run, a
response or a log:

```bash
export OMLX_API_KEY=...
export SEARXNG_API_KEY=...       # if your SearXNG needs one
```

The shell's status bar reads `GET /api/v1/info` and shows the workspace, the
configured model (or **LLM not configured**), and whether search is available —
so you can see *before* starting a run what the run will hit. When the selected
chain includes a backend that bills per request, the search label adds
**bills per request**, because that is the one fact about a run an operator
wants before pressing start rather than afterwards. The endpoint URLs themselves
are in `newsroom config show`, and never carry a credential.

## 3. Start the server

From a checkout:

```bash
make serve                                   # build, then serve
make serve ARGS="--workspace main"           # extra flags through ARGS
make serve ARGS="--addr 127.0.0.1:9000 --workspace-root /data/newsroom"
```

From an installed binary:

```bash
newsroom serve
```

| Flag | Setting | Default | Meaning |
| --- | --- | --- | --- |
| `--addr` | `server.addr` | `127.0.0.1:8787` | listen address |
| `--workspace` | — | `default` | workspace the served runs belong to |
| `--workspace-root` | — | `.newsroom` | where runs are stored |
| `--allow-remote` | — | off | required to bind a non-loopback address (and it also requires a token) |
| `--allowed-host` | — | — | extra `Host` the server answers; repeatable |

Every setting resolves as **CLI flag > environment variable > config file >
built-in default**, exactly like the rest of the CLI.

Startup is one line:

```
newsroom serve: listening on http://127.0.0.1:8787 (workspace "default")
```

`Ctrl+C` (or `SIGTERM`) shuts the server down gracefully: HTTP connections
drain, and an in-flight run is **stopped and recorded as `cancelled` and
resumable** — the same semantics the TUI applies on quit. Nothing is lost; the
run picks up from the interrupted stage (section 6).

## 4. Reach it from another machine

The server binds loopback by default, which is the right default and also means
"only this machine". To use it from a laptop, forward the port instead of
exposing the server:

```bash
# on the laptop
ssh -L 8787:127.0.0.1:8787 operator@newsroom-host
# then open http://127.0.0.1:8787/ in the laptop's browser
```

The tunnel keeps the bind loopback, so the server needs no token and the
`Host` the browser sends (`127.0.0.1`) is one the server already serves.

**Known limitation:** a non-loopback bind requires `--allow-remote` *and* a
configured `server.token`, and a configured token makes **every** path except
`/healthz` answer `401` — including the app itself, because there is no login
form: the token is a bearer credential for API clients (`curl`, scripts), not
something a browser can present. So today the web UI is a loopback (or
loopback-through-a-tunnel) tool. Reaching it by a LAN address with a token is
possible for API clients, not for the interface.

If you do bind a wildcard address (`0.0.0.0`, `::`) and reach it by name, the
`Host` allowlist holds only the loopback names — a wildcard contributes no
host — so list the name you actually use:

```bash
newsroom serve --addr 0.0.0.0:8787 --allow-remote --allowed-host newsroom.local
```

## 5. Use it: from a recipe to a finished run

### 5.1 The recipe-driven new-run form

Open <http://127.0.0.1:8787/> — it redirects to `/runs/new`. The form has
**no list of inputs in the JavaScript**: every control is built from the
recipe the server lists (`GET /api/v1/recipes/{id}`), so a recipe that adds an
input renders a control for it with no change to the app.

Pick a **Recipe** and the page fills in:

| The form asks for | What it is |
| --- | --- |
| **Topic** | what the run should produce. With a recipe you can leave it **empty**: the recipe derives the topic from its own title plus the resolved inputs, the recipe's help text says exactly how, and once the inputs validate the page shows the topic the run will use |
| **Profile** | the editorial profile the run writes for |
| **Format** | `article`, `thread` or `hybrid`; a recipe with a locked format disables the picker and says so |
| **Sources** | `auto` (discover with SearXNG), `explicit` (only the URLs below) or `supplement` (both) |
| **Explicit URLs** | one per line; a recipe whose source policy forbids them disables this field and explains why |
| **Follow-up research** | bounded follow-up on the sources found; disabled when the server has no search backend |
| *the recipe's own inputs* | one control per declared input |

What a declared input becomes:

| The recipe's schema says | The form renders |
| --- | --- |
| `choices` | a `<select>` with exactly those choices |
| `type: week` | a bounded week-number field (1–17 unless the recipe says otherwise) |
| `type: int` | a number field bounded by `min`/`max` |
| `type: date` | a date field |
| `type: url` | a URL field |
| `multiline: true` on a string | a textarea (multi-line value) |
| a string over 256 chars, or a name ending in `_urls` | a textarea (`*_urls` takes one URL per line) |
| anything else | a text field |

`description` becomes the field's help text. Five further fields are **optional
UI hints** a recipe may declare to make the form friendlier
([`recipes-v0.6.md` §3](recipes-v0.6.md) is the authoritative reference):

| Hint | The form does with it |
| --- | --- |
| `label` | shows it as the field's name; absent, the input's own name is split into words (`game_date` → "Game Date") |
| `placeholder` | shows it inside the empty control; absent, the shape the type implies (`1` for a week, `0` for a number) |
| `example` | appends "Example: …" to the help text |
| `group` | puts the field under a heading with the recipe's name for that section; consecutive inputs of one group share a heading, and inputs without a group are never moved under one |
| `multiline` | picks the textarea control |

A hint is decoration: it changes nothing about what the run resolves, and it
never reaches a prompt. A recipe that declares no hints at all renders exactly
the form above. The recipe is **data, never
code**: the engine parses and constrains it, never executes it — see
[`recipes-v0.6.md`](recipes-v0.6.md). Recipes live in the profile tree:

```
<profiles.root>/
  common/recipes/<id>.yaml        # the base document
  authors/<author>/recipes/<id>.yaml   # optional override, merged over common
```

### 5.2 Start, watch, read

1. **`Start run`** — the form first asks the server to validate the inputs
   (`POST /api/v1/recipes/{id}/validate`); a rejected field turns red with the
   server's own message, so the browser never guesses what the recipe means.
   Only values that **differ from the recipe's default** are sent, so the run
   records what the recipe says rather than a frozen snapshot of the form.
2. **`/runs/<id>`** — the stage timeline (discovery, fetch, extract, research,
   verify, follow-up, write, final check, render), each stage's attempts, error
   and timings, the run's warnings, errors and failure reason, and its metrics.
   Progress arrives over a server-sent event stream and every event is a *hint
   to refetch* — the API stays the source of truth, so a stream that drops can
   never leave a stale stage on screen looking current. The connection state is
   visible in the shell (`Live · connecting · reconnecting · disconnected`).
3. **`/runs`** — the workspace at a glance, with the status filter in the URL
   (`/runs?status=failed`) so a filtered list is shareable. It refreshes
   itself while a run is in flight.
4. **`/runs/<id>/artifacts/all`** — everything the run wrote, with bytes and
   run-relative paths. `article` and `review` render as Markdown, a `thread`
   shows each post with its grapheme count against the 300-character limit,
   JSON is pretty-printed, and every viewer offers **Download raw** — the file
   on disk is the artefact of record.

### 5.3 Review and publish

`/runs/<id>/review` is the one screen where a decision is taken:

1. read the **verdict** — the run's status, readiness and its reason, the
   final check, findings, quality score and the bundle's warnings. It is the
   *same* verdict the CLI's `newsroom review` computes; the page projects it,
   it does not reimplement it. A run that is not ready shows *why*.
2. **Dry run** — the page rehearses every publication target and reports what
   *would* be written and posted. Nothing is sent.
3. **`Approve & publish`** — this does not publish either: it re-rehearses and
   opens a confirmation panel listing, per destination, the exact file, site,
   digest, branch or handle and the text of every post. Only the confirmation
   panel posts, and only with an explicit confirm — a stray Enter or a replayed
   request cannot publish anything.
4. **Receipts** — the commit SHA or the post URIs of the cycle that ran, read
   from the engine's records, so they survive a reload.

A run that is not ready has **no publish button at all**: an action the server
did not offer is absent rather than disabled, because a disabled button would
still be a promise.

## 6. If a run fails or you stop the server

The run's whole record is on disk, so recovery is a command:

```bash
newsroom run --resume <run-id> --workspace-root /data/newsroom
```

Completed stages are reused, everything after the failure runs again, and the
resumed run keeps the **output format the original run recorded**. The same
run is resumable from the run detail page when the service says it is — the
page offers **Resume** only with the reason it gives, **Retry <stage>** only
when it names a failed stage, and **Cancel** only while it runs.

## 7. Security model

The web UI is a local tool with a hard boundary, and the boundary is enforced
in code rather than promised in a comment. The full policy is in
[`web-api-v0.9.md` §7](web-api-v0.9.md#7-security); what an operator needs:

| Control | What it means for you |
| --- | --- |
| **Loopback by default** | a server nobody started for remote use is not reachable from the network |
| **`Host` allowlist** | a page whose domain resolves to loopback can open the connection but can never read the answer — this is what closes DNS rebinding |
| **No inline anything** | the CSP allows no inline script and no inline style, so a run's output cannot smuggle markup into the page |
| **No external origin** | no CDN, no font, no analytics: the app works on a LAN with no internet, and the policy makes that a property of the response |
| **Bearer token** (when configured) | every path except `/healthz` needs it; both sides are hashed before the comparison, so neither the token nor its length leaks through timing |
| **Same-origin guard** | a state-changing request (approving a publication above all) must come from this server's own origin |
| **Bounded requests** | a body over 64 KiB is a `413`, and the event streams are capped (`429` when all slots are open) |
| **Redaction** | a configured credential never appears in a response, a log or a persisted file |

## 8. Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| `address already in use` | something else holds the port (a previous server, another app) | `newsroom serve --addr 127.0.0.1:9000`, or stop the other process |
| `… is not a loopback address: pass --allow-remote` | the bind policy | bind loopback, or pass `--allow-remote` **and** configure `server.token` (section 4) |
| `403` with `forbidden` | the `Host` the browser sent is not in the allowlist | reach the server at the address it bound, or add `--allowed-host <name>` (section 4) |
| `401` on every request, including the app | `server.token` is configured and the browser cannot present a bearer token | use a loopback bind or an SSH tunnel (section 4) |
| `409` `conflict` starting a run | another run or publication cycle is already in flight | wait for it, or cancel it from the run detail page |
| the page loads but is blank, or the assets 404 | a build older than the shell, or a proxy rewriting paths | rebuild (`make build`), hard-reload, and drop any proxy in front of it |
| `Live · disconnected` | the event stream cannot be held open (a buffering proxy) | the runs list keeps polling every five seconds; the run detail waits for the stream, and a reload always recovers. Remove the proxy if you want live updates |
| the **Follow-up research** box is disabled | no search backend configured | set `search.base_url` (section 2) |
| the format picker is disabled | the recipe locks its output format | that is the recipe's decision; start a run without the recipe to choose the format |
| a run stalls at discovery or research | the LLM or SearXNG endpoint is unreachable, or the keys are missing in the server's environment | `newsroom config show`, then check the endpoints **from the machine running the server**; see the Local Network note below |
| a run fails and the page offers no Resume | the run is not resumable, and the page says why | read the reason; `newsroom review <run-id>` prints the same verdict as a file |
| publish buttons are missing | the run is not ready for publication | read the review verdict's reason; fixing the underlying facts and resuming is the way back |

### Connections to LAN hosts time out silently (macOS Local Network)

macOS 15 and later put local network access behind a privacy control: the first
time a program reaches a device on the local network, the system asks the user
to approve it and records the decision
([TN3179](https://developer.apple.com/documentation/technotes/tn3179-understanding-local-network-privacy)).
Outgoing TCP and UDP to a local address is a *local network operation*;
listening for incoming connections is not. The operator's switch is
**System Settings → Privacy & Security → Local Network** ([Apple's guide](https://support.apple.com/guide/mac-help/control-access-to-your-local-network-on-mac-mchla4f49138/mac)).

What that means in practice for `newsroom serve`:

- **Running it from Terminal, iTerm or over SSH is already covered.** macOS
  grants local network access to command-line tools run from a terminal,
  including the children they spawn — the terminal is the *responsible code*,
  so it is the terminal that appears in that list, not `newsroom`. If you see a
  prompt, it is asking about your terminal app.
- **Launching the binary from anything else is not.** A GUI launcher, an
  automation, another app's bundle — a program in that position is blocked
  until the user grants it the privilege. `newsroom` is a plain command-line
  binary with no app bundle, so it cannot carry its own
  `NSLocalNetworkUsageDescription` purpose string; the responsible application
  supplies it. Start it from a terminal, or allow the responsible app in that
  settings pane and restart the server.
- **Loopback endpoints are never affected.** If oMLX and SearXNG are on the
  same machine as the server (`127.0.0.1`), this cannot be the cause.
- **The symptom is a timeout, not an error.** A blocked connection looks like a
  slow LLM or a slow SearXNG: the run sits in discovery or research until the
  stage's own timeout fires. Check the endpoints with `curl` from the same
  shell that starts the server before blaming the pipeline.
- **Resetting the decision** needs macOS 27.2 or newer, where the Local Network
  list has `+`/`−` buttons: select the entry and remove it. On earlier versions
  there is no reset — use a different user account, or a VM restored from a
  snapshot, because macOS keeps this state per account.

## 9. The end-to-end test

The whole flow above is proven offline in CI by one Go test that starts the
**real** `serve` command over real HTTP against the fake LLM and search:

```bash
go test ./cmd/newsroom/ -run TestE2E_v09 -count=1 -v
```

`TestE2E_v09_WebUIFromRecipeFormToRenderedArticle`
(`cmd/newsroom/serve_e2e_v09_test.go`) walks a new operator's path with no
network and no LLM:

| Step | What it proves |
| --- | --- |
| the shell and every asset it references load | the embedded UI is served complete |
| the recipe is listed and its detail describes the form | the form can be built from the API alone |
| an incomplete form is refused **per field** | the server, not the browser, is the verdict |
| the complete form validates and derives the topic | a recipe can name the run the operator never types |
| `POST /api/v1/runs` accepts exactly the body the app builds | the contract the UI depends on is the contract the API serves |
| the run reaches `succeeded` | the pipeline runs end to end against the fakes |
| the article artifact is present and readable | there is something for the viewers to render |
| the review verdict reports the run ready | the decision screen has a verdict to project |
| the run appears in the runs list | the workspace view sees what the run wrote |

It is deterministic by construction — the fakes are in-process, the config
points at them, and the server binds a free port — so it runs in CI with no
credentials and no network. `make check` runs it like every other test.

## 10. Quick reference

| Task | Command / URL |
| --- | --- |
| Build and start | `make serve` |
| Start with flags | `make serve ARGS="--workspace main --addr 127.0.0.1:9000"` |
| Start an installed binary | `newsroom serve` |
| Check the configuration | `newsroom config validate` / `newsroom config show` |
| The interface | <http://127.0.0.1:8787/> |
| A shared new-run link | `/runs/new?recipe=<id>&profile=<spec>` |
| Health | `curl http://127.0.0.1:8787/healthz` |
| Reach it from a laptop | `ssh -L 8787:127.0.0.1:8787 user@host` |
| Stop it | `Ctrl+C` (the in-flight run is cancelled and stays resumable) |
| Resume a run | `newsroom run --resume <run-id>` |
| The offline end-to-end test | `go test ./cmd/newsroom/ -run TestE2E_v09` |
| All quality gates | `make check` |

The design record — the stack decision, the embed-and-hash asset pipeline, the
route table and the view contracts — is
[`web-ui-v0.9.md`](web-ui-v0.9.md); every endpoint the app calls is in
[`web-api-v0.9.md`](web-api-v0.9.md).
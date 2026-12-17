# Local Newsroom Web API — v0.9

Version: v0.9 (the web UI epic)
Status: Implemented in `internal/webapi` + `cmd/newsroom`
Updated: 2026-12-15

`newsroom serve` exposes the newsroom over HTTP so a browser can drive it.
This document is the **read API** (issue #174): the data the web UI needs to
build its screens, including the form schema of every editorial recipe — plus
the **run lifecycle** (issue #175): starting runs, reading their state and
following their progress over SSE — plus the **run artifacts** (issue #178) the
viewers read — plus **review and publication** (issue #179): the verdict a
human approves, and the act of publishing through the same services the CLI
and the TUI use — all behind the **security policy** of issue #180.

The run endpoints are documented in [section 4](#4-run-lifecycle), the artifact
endpoints in [section 5](#5-run-artifacts), the review/publication endpoints in
[section 6](#6-review-and-publication) and what protects all of it in
[section 7](#7-security).

The API is a **thin transport layer** over the same application service the
CLI and the TUI use (`internal/app`). It contains no pipeline logic and
performs no validation of its own: recipe input values are validated by the
recipe resolver (`recipes.Recipe.ValidateInputs`), so a value the API accepts
is exactly a value `newsroom run --input name=value` would accept.

Related documents:

- [`web-ui-v0.9.md`](web-ui-v0.9.md) — the SPA served by `newsroom serve`, which is this API's main client
- [`recipes-v0.6.md`](recipes-v0.6.md) — the recipe document and its `inputs` schema
- [`tui-v0.6.md`](tui-v0.6.md) — the terminal surface over the same service
- [`remote-review.md`](remote-review.md) — the Telegram review surface, whose buttons drive the endpoints in section 10

```
browser (SPA, embedded in the binary, issue #176)
   │  GET/POST /api/v1/...
   ▼
webapi.Security  ── Host allowlist · response headers · body bound (issue #180)
   ▼
internal/webapi  ── serialises app DTOs, maps errors to status codes
   │
   ▼
internal/app.Service  ── Info · Profiles · Recipes · Recipe · ValidateRecipeInputs
   │                     ListRuns · RunDetail · StartNewRun · ResumeRun
   │                     RetryStage · Cancel · Done · InFlight
   │                     RunArtifacts · RunArtifact · Review
   │
   │  publication (cmd/newsroom, over the session the TUI shares)
   │  PublicationState · ApprovePublication · RejectPublication
   │  ResumePublication · CancelPublication
   │        └─ internal/publish · internal/hugo · internal/gitpub · internal/bluesky
   ▼
internal/recipes.Loader · config chain · profiles walk · run workspace
```

## 1. Starting the server

```bash
newsroom serve --addr 127.0.0.1:8787
```

| Flag | Setting | Default | Meaning |
| --- | --- | --- | --- |
| `--addr` | `server.addr` | `127.0.0.1:8787` | listen address |
| `--workspace` | — | `default` | workspace name |
| `--workspace-root` | — | `.newsroom` | where runs are stored |
| `--allow-remote` | — | off | required to bind a non-loopback address |
| `--allowed-host` | — | — | extra `Host` the server answers; repeatable |

The bearer token is `server.token`, an **environment reference**
(`NEWSROOM_WEB_TOKEN`), never a literal in the config file. When a token is
configured, every path except `/healthz` requires
`Authorization: Bearer <token>`; both sides are hashed before a
constant-time comparison, so neither the token nor its length can be
recovered by timing the response.

`/healthz` is the only unauthenticated route and answers
`{"status":"ok"}`.

Every API response carries `Content-Type: application/json`,
`Cache-Control: no-store` and `X-Content-Type-Options: nosniff`. Every
response — including the refusals — carries the security headers of
[section 7](#7-security).

`--allowed-host` matters when the server binds an address that is not a name
(`0.0.0.0`, `::`): the `Host` allowlist then holds only the loopback names, so
reaching the server by its LAN address or name needs that name listed
explicitly. See [section 7](#7-security).

## 2. Conventions

- **Versioned**: every route lives under `/api/v1`. Unversioned paths do not
  exist, so the response shape can evolve without breaking clients.
- **Errors** always use one envelope:

  ```json
  { "error": { "code": "not_found", "message": "recipe \"nope\" not found" } }
  ```

  | Status | `code` | When |
  | --- | --- | --- |
  | 400 | `bad_request` | malformed request: bad recipe or run id, malformed JSON body, a publication action without `{"confirm":true}` |
  | 403 | `forbidden` | a request whose `Host` the server does not serve, or a state-changing request that did not come from this server's own origin (§6, §7) |
  | 404 | `not_found` | the recipe or the run does not exist |
  | 405 | — | wrong method (Go's router answers this itself) |
  | 409 | `conflict` | another run or publication cycle is in flight (see below) |
  | 413 | `too_large` | the request body is larger than the bound (see Request bounds in §7) |
  | 429 | `too_many_requests` | the event streams are all open (see §7) |
  | 500 | `internal` | the request was fine, the server could not satisfy it |
  | 501 | `not_available` | the server was started without a publication surface, or with no archive configured (`POST /api/v1/sources`) |

- **No secrets.** The API serves configuration *flags* and endpoint URLs, never
  credentials. `GET /api/v1/info` has a fixed key set; adding a
  credential-bearing field breaks its test.
- **Deterministic.** Lists are sorted; recipe inputs keep declaration order.
  A client can cache or diff a response safely.
- **One run at a time.** The engine executes a single cycle per process. A
  `POST` that would start a second run is a **409** carrying the run that is
  in flight, so the UI can show it instead of silently dropping the intent:

  ```json
  { "error": { "code": "conflict",
               "message": "a run is already in flight: run-20261215T120000Z-aabbccddeeff" },
    "in_flight": "run-20261215T120000Z-aabbccddeeff" }
  ```

## 3. Endpoints

### `GET /api/v1/info`

The environment the app shell shows: whether the LLM and search backends are
usable (which gates the follow-up toggle), whether the search chain **bills per
request**, the configured defaults, and the preselection a form should use.

```json
{
  "workspace": "/home/op/.newsroom/runs",
  "llm_configured": true,
  "llm_base_url": "http://127.0.0.1:11434/v1",
  "llm_model": "llama3.1:8b",
  "search_configured": true,
  "search_base_url": "http://127.0.0.1:8081",
  "default_format": "article",
  "default_profile": "javi",
  "profile_preset": "mundodolphins/javi",
  "profiles": [ { "spec": "ana" }, { "spec": "javi" } ],
  "recipes": [ { "id": "week-recap", "title": "Week Recap", "inputs": [] } ]
}
```

`search_paid` is **omitted when false**, which is the common case: it appears
only when the selected chain includes a backend that bills per request, so a
client can put "this run costs money" next to the start button without knowing
which providers those are. It is derived from the provider names, never from a
credential, so an unselected paid backend does not set it.

`profile_preset` is the publication preset's own profile reference: when a
publication is selected, preselect it and nothing else.

### `GET /api/v1/profiles`

The selectable profiles — the deduplicated, sorted union of `profiles.root`
and the editorial bundle (`editorial.bundle_root`). A spec is `<author>` or
`<publication>/<author>`; pass it back as `?profile=`.

```json
{ "profiles": [ { "spec": "ana", "detail": "authors/ana" },
                { "spec": "mundodolphins/javi", "detail": "authors/javi" } ] }
```

### `GET /api/v1/recipes?profile=<spec>`

Recipe summaries for one author layer. Without `profile`, the configured
`profiles.name` layer is used.

```json
{
  "recipes": [
    {
      "id": "week-recap",
      "title": "Week Recap",
      "description": "Weekly roundup.",
      "version": "1.0.0",
      "output_format": "thread",
      "layer": "thread · author:ana",
      "inputs": [ { "name": "week", "type": "week", "required": true } ]
    }
  ]
}
```

### `GET /api/v1/recipes/{id}?profile=<spec>`

The **form schema** of one recipe: the output format it presets, how the topic
is derived, the provenance hash the run will record, and the ordered inputs
with every constraint.

```json
{
  "id": "week-recap",
  "title": "Week Recap",
  "version": "1.0.0",
  "description": "Weekly roundup.",
  "output_format": "thread",
  "format_locked": true,
  "explicit_urls": "optional",
  "default_format": "article",
  "author": "ana",
  "layers": ["common/recipes/week-recap.yaml", "authors/ana/recipes/week-recap.yaml"],
  "hash": "9f2a…",
  "topic_template": "Week Recap",
  "topic_derivation": "The topic is the recipe title plus every resolved input as name=value, sorted by input name.",
  "inputs": [
    {
      "name": "week",
      "type": "week",
      "required": true,
      "description": "NFL week number.",
      "label": "Week number",
      "placeholder": "1-17",
      "group": "Edition"
    },
    { "name": "beat", "type": "string", "default": "dolphins", "choices": ["dolphins", "jets"] },
    { "name": "slug", "type": "string", "pattern": "^[a-z0-9-]+$" },
    { "name": "limit", "type": "int", "min": 1, "max": 10 },
    { "name": "when", "type": "date" },
    { "name": "feed", "type": "url" },
    { "name": "notes", "type": "string", "label": "Editor's note", "example": "Two games decided it.", "multiline": true }
  ]
}
```

Input fields:

| Field | Meaning |
| --- | --- |
| `name` | the `--input name=value` key |
| `type` | `string`, `int`, `date`, `week` or `url` |
| `required` | mandatory: no default, resolution fails without a value |
| `default` | the value used when the operator types nothing |
| `description` | help text for the control |
| `choices` | the enum for a `string` input |
| `pattern` | the regular expression a `string` must match |
| `min` / `max` | numeric bounds (`week` defaults to 1..17; `string` bounds are lengths) |
| `label` | **optional UI hint** (≤ 80 chars): the field's display name; a form falls back to the input name |
| `placeholder` | **optional UI hint** (≤ 256): the shape of the value, never its answer |
| `example` | **optional UI hint** (≤ 256): a sample value, shown as help text |
| `group` | **optional UI hint** (≤ 40): the section the field belongs to |
| `multiline` | **optional UI hint**: asks for a multi-line control (`string` inputs without `choices` only) |

The five hint fields are **omitted when the recipe declares no hint**, so an
unhinted input answers with exactly the JSON it always did
([`recipes-v0.6.md` §3](recipes-v0.6.md) documents the bounds, the load-time
checks and why they are part of the recipe hash). They are presentation only:
they never reach a prompt, and they change no resolved value.

`format_locked` tells the form whether the recipe fixes the output format
(`output_format` set) or the run falls back to `default_format`.

`explicit_urls` carries the recipe's source-policy stance — `required`,
`optional` or `forbidden` — and is **omitted** when the recipe declares no
source policy. A form reads it to disable the explicit-URL field (and say why)
before a run starts, instead of letting the run fail with it.

Recipe identifiers must match `^[a-z0-9][a-z0-9._-]{0,63}$`; anything else is
a 400 and never reaches the recipes tree.

### `POST /api/v1/recipes/{id}/validate`

Validates values with the recipe's own resolver **before** a run is launched.
The body is optional; an empty body means "no inputs".

```json
{ "profile": "ana", "inputs": { "week": "99", "beat": "patriots", "typo": "x" } }
```

```json
{
  "valid": false,
  "format": "thread",
  "inputs": [],
  "errors": [
    { "name": "week", "code": "invalid", "message": "input \"week\": must be between 1 and 17" },
    { "name": "beat", "code": "invalid", "message": "input \"beat\": must be one of dolphins, jets" },
    { "name": "date", "code": "missing", "message": "missing required input \"date\" (type date (required))" },
    { "name": "typo", "code": "unknown", "message": "unknown input \"typo\" (recipe \"week-recap\" declares: week, beat, date)" }
  ]
}
```

- A **failed validation is still a 200**: the form renders `errors` on the
  matching controls. Only a malformed request is a 4xx.
- Every error is keyed by `name`, so a failure always lands on the right
  field. `code` is `missing`, `invalid` or `unknown`.
- **Every** failure is reported, in declaration order, then unknown names
  sorted alphabetically.
- Messages are display-safe: they describe the rule and never echo the value
  the operator typed.
- When `valid` is true, `topic` is the topic the run would derive from the
  recipe title plus every resolved input.

The profile may travel in the body or in `?profile=`; the query parameter wins.
The body is bounded to 64 KiB.

### `POST /api/v1/sources`

Imports material another service already collected — an RSS collector, a wire
service, a scraping bot — into the archive, instead of the newsroom
re-fetching those articles from the web. This is the HTTP half of
`newsroom archive import`; both drive the same `app.ImportSources` pipeline, so
a batch arrives chunked and embedded identically either way.

```json
{
  "origin": "phins-news-bot",
  "format": "auto",
  "dry_run": false,
  "records": [
    { "url": "https://example.com/a", "title": "A",
      "published_at": "2026-12-15T08:30:00Z",
      "body": "The body of the article.", "tags": ["nfl"] }
  ]
}
```

`records` holds the batch: a JSON array, a bare object, or an envelope
(`{"version":1,"origin":"…","records":[…]}`). `format` is `auto`, `json` or
`ndjson` and defaults to `auto`, which reads the shape from the payload rather
than from any file name. `origin` may be omitted when the envelope declares it.

The route answers **200, not 202**. The import is synchronous, and a batch
whose records were all refused still answers 200 with the per-record reasons:
the request was well formed, the records were not. A collector cannot repair its
corpus without those reasons, so they are the response rather than a footnote.

```json
{
  "origin": "phins-news-bot", "dry_run": false,
  "accepted": 3, "imported": 2, "updated": 1, "unchanged": 0, "rejected": 1,
  "rejections": [
    { "position": 4, "url": "https://example.com/x", "code": "body_empty",
      "reason": "record 4: body is empty" }
  ]
}
```

`skipped`, `not_embedded`, `rejections` and `embedding_failures` are omitted
when empty. An **embedding failure is not a rejection**: the document is
archived and text-searchable either way, and is reported under
`not_embedded` / `embedding_failures`.

The body is bounded to **16 MiB**, deliberately far above the 64 KiB ordinary
bound — that bound is sized for recipe input and would refuse the first
article — but it is still a bound, because an unbounded body is a memory
problem the server cannot refuse politely. One byte past the limit is read so
the excess is *seen*: **413** `too_large` rather than a truncated
import that reports success.

A server with no archive configured answers **501** `not_available` rather than
leaving the route unmounted. A collector pointed at a newsroom that cannot
accept material should be told so, not left retrying a route that does not
exist.

The record format, the rejection codes and the idempotence rules are
documented in [Importing external sources](imported-sources.md).

## 4. Run lifecycle

The run endpoints are the write side: they drive the same engine the CLI
drives, through the same `app.Service`. Nothing about the pipeline is
reimplemented here — a run started over HTTP is byte-identical to
`newsroom run`.

### `POST /api/v1/runs`

Starts a new run and answers **202 Accepted** with its ID. The manifest is
claimed and persisted before the response is sent, so a client can read the
run (or open its event stream) the instant it holds the ID.

```json
{
  "topic": "Dolphins week 9 recap",
  "profile": "mundodolphins/javi",
  "format": "thread",
  "source_mode": "url",
  "urls": ["https://www.espn.com/nfl/team/roster/_/name/mia/miami-dolphins"],
  "recipe": "week-recap",
  "recipe_inputs": { "week": "9", "beat": "dolphins" },
  "follow_up": false
}
```

```json
{
  "id": "run-20261215T120000Z-aabbccddeeff",
  "action": "start",
  "detail_url": "/api/v1/runs/run-20261215T120000Z-aabbccddeeff",
  "events_url": "/api/v1/runs/run-20261215T120000Z-aabbccddeeff/events"
}
```

Every lifecycle action answers the same envelope: `id`, `action` (`start`,
`resume`, `retry` or `cancel`), `detail_url` — the polling fallback — and
`events_url`, the stream to follow. `stage` is added to a retry.

The run intent travels **in the body**, never in a flag: `serve` is a long
lived process with no terminal arguments. The LLM backend is the one the
server process was configured with (`OMLX_BASE_URL`, `OMLX_MODEL`,
`OMLX_API_KEY`).

- `topic` is required unless `recipe` is given (a recipe derives its topic).
- `format` falls back to `defaults.output_format`.
- A second `POST /api/v1/runs` while one is in flight is a **409**.

### `GET /api/v1/runs`

The run list, most recently updated first — the same order the TUI shows.

```json
{
  "in_flight": "run-20261215T120000Z-aabbccddeeff",
  "runs": [ { "id": "run-…", "topic": "…", "status": "succeeded", "updated_at": "…" } ]
}
```

`in_flight` is `""` when nothing is executing.

### `GET /api/v1/runs/{id}`

The full state of one run: every stage with its status, attempts and error,
the warning and error logs, the artifacts, and the resume affordances the UI
renders as buttons.

```json
{
  "id": "run-…",
  "topic": "Dolphins week 9 recap",
  "status": "succeeded",
  "source_mode": "url",
  "profile": "javi",
  "recipe": "week-recap",
  "model": "llama3.1:8b",
  "started_at": "2026-12-15T12:00:00Z",
  "updated_at": "2026-12-15T12:04:11Z",
  "stages": [
    { "name": "discovery", "status": "succeeded", "skip_reason": "", "error": "",
      "attempts": 1, "started_at": "…", "finished_at": "…" }
  ],
  "warnings": [],
  "errors": [],
  "artifacts": [ { "kind": "dossier", "path": "research/dossier.json", "size": 4096 } ],
  "resumable": true,
  "resume_reason": "",
  "failed_stage": "",
  "sources_attempted": 3,
  "sources_fetched": 3,
  "documents": 2,
  "claims_total": 14,
  "claims_supported": 13,
  "claims_unresolved": 1,
  "quality_score": 0.92,
  "final_check": "pass",
  "findings": 0,
  "publication_status": "",
  "publication_targets": 0,
  "publication_succeeded": 0,
  "publication_failed": 0
}
```

`stages`, `warnings`, `errors` and `artifacts` are always arrays (never
`null`), so a client can iterate them without a nil check. `failed_stage` is
the stage whose failure stops a `failed` run — the one `POST …/retry` takes.
An artifact `path` is **relative to the run's directory** and `size` is `-1`
when the file is not on disk; the workspace's own absolute location is never
part of the response.

### `POST /api/v1/runs/{id}/resume`

Reopens an interrupted or failed run and continues it. **202** while the run
is resumable, **409** when another cycle owns the session, **404** when the run
does not exist.

### `POST /api/v1/runs/{id}/stages/{stage}/retry`

Re-runs one stage and invalidates the stale stages downstream of it. The stage
names the run to retry is the one `failed_stage` reports.

The stage vocabulary is validated at the edge: an unknown stage is a **400**
and never reaches the manifest.

### `POST /api/v1/runs/{id}/cancel`

Signals cancellation and answers **202** immediately. The terminal state is
persisted asynchronously — like the CLI, the API does not block the request on
the pipeline unwinding — so the UI observes the `cancelled` run through the
event stream or by polling the detail. Cancelling a run that is **not** the
one in flight is a **409**, never a silent success.

### `GET /api/v1/runs/{id}/events`

The live progress stream: `text/event-stream`, one SSE comment heartbeat every
15 seconds, idle streams close after two hours.

The first event is always a **`snapshot`**: the run exactly as
`GET /api/v1/runs/{id}` would return it. Every event after it is a *change*
against the previous one, so a client that reconnects loses nothing — it just
takes a new snapshot.

| Event | Payload | When |
| --- | --- | --- |
| `snapshot` | the full run state | once, on connect |
| `stage_started` | `{stage, attempts}` | a stage began |
| `stage_finished` | `{stage, status, attempts}` | a stage succeeded or was skipped |
| `stage_failed` | `{stage, status, attempts, error}` | a stage failed |
| `warning` | `{message}` | a new warning appeared |
| `error` | `{message}` | a new error appeared |
| `artifact` | `{kind, path}` | a new artifact was produced |
| `run` | `{status, reason, failed_stage, resumable, …}` | the run reached a terminal state |
| `stream_error` | `{message}` | the state could not be read; the stream ends |

```
event: snapshot
data: {"id":"run-…","status":"running","stages":[…]}

event: stage_finished
data: {"stage":"research","status":"succeeded","attempts":1}

event: run
data: {"status":"succeeded","resumable":false}

```

The stream is **read-only**: closing the browser tab never cancels the run.
Cancellation is only ever an explicit `POST …/cancel`.

## 5. Run artifacts

A run leaves files in its own directory; these two endpoints are how a client
reads them. The run's directory is the only thing either endpoint can reach.

### `GET /api/v1/runs/{id}/artifacts`

What the run produced, in a fixed order, each entry saying whether the file is
there:

```json
{
  "id": "run-…",
  "files": [
    { "kind": "article", "name": "Article", "path": "output/article.md",
      "media_type": "text/markdown", "size": 4821, "present": true },
    { "kind": "thread", "name": "Thread", "path": "output/thread.txt",
      "media_type": "text/plain", "size": -1, "present": false }
  ]
}
```

`present` files come first, in the allowlist's order. `size` is `-1` for an
artifact that is not on disk, and `path` is always run-relative. An unknown run
is **404**.

### `GET /api/v1/runs/{id}/artifacts/{kind}`

One artifact, addressed by **kind** — never by path. The client cannot ask the
server for a file; `kind` selects a location the server itself chose.

| Response | When |
| --- | --- |
| **200** `{"kind","path","media_type","size","content"}` | inline; `content` is the file as text |
| **200** with the file's own bytes and `Content-Disposition: attachment` | with `?download=1` |
| **404** `not_found` | the kind is not viewable, the file is absent, or the resolved path is not inside the run |
| **413** `too_large` | the file is larger than 4 MiB (use `?download=1`) |

The kind allowlist is: `article`, `thread`, `review`, `sources`, `fetch`,
`documents`, `research`, `dossier`, `verification`, `editorial`,
`content_plan`, `final_check`.

Two rules make the confinement explicit:

- **One kind, one location.** The request names a kind; the server maps it to
  the run-relative path (`output/article.md`, `review.md`, …). A traversal
  string is not a kind: it is not on the list, so it is a 404.
- **One run, one directory.** The kind's path is resolved against the run's
  directory *before* anything is read, and the resolved path — symlinks
  included — must still be inside it. A symlink planted inside a run that
  points outside is a 404, not a read.

`content` is capped at 4 MiB because it is read into memory to be served
inline; a larger artifact is still downloadable.

## 6. Review and publication

The write side of the epic: what a human reads before anything leaves the
machine, and the two requests that decide it.

### `GET /api/v1/runs/{id}/review`

The verdict a human is shown — built by the *same* `review.Build` and
`review.Readiness` the gate, the review bundle and `newsroom review` use, so
what the page says and what the gate decides cannot drift apart.

```json
{
  "id": "run-…", "topic": "Dolphins", "status": "succeeded",
  "ready": true, "reason": "ready for publication",
  "final_check": "pass", "findings": 0, "quality": 92,
  "output_missing": [], "build_notes": [],
  "warnings": ["one unsourced claim"], "errors": [],
  "bundle_url": "/api/v1/runs/run-…/artifacts/review",
  "bundle_kind": "review", "review_file": "review.md"
}
```

The bundle itself is **not** inlined: `bundle_url` is the artifact route, and
`bundle_kind` lets a client build its own link without parsing a URL. A run
that has not written `review.md` yet reports `ready: false` with the reason.

### `GET /api/v1/runs/{id}/publication`

The run's publication picture: the readiness gate, the resolved preset, and
one entry per destination plan with its digest, its display-only facts
(file, site, branch, account, post count), its approval record, the rehearsal
of each target and the receipts of the cycle that ran.

`?preview=1` re-runs the per-target **dry-run rehearsal** first. That is the
default behaviour of the review page and it has no side effect beyond the
run's own plan documents: nothing is written to a site, a git remote or a
social network.

### `POST /api/v1/runs/{id}/publication/approve`

```json
{ "confirm": true, "note": "ship it" }
```

Records the approval — bound to the exact artifact digest, with the surface
that recorded it (`web`) — and starts the publication cycle. The note is
bounded at 512 characters because the engine stores it on every approval.

**There is no way to publish without this request.** An empty body, `{}`,
`{"confirm":false}` or a note-only body is a **400**; the rehearsal is a
`GET`. The response is **202**:

```json
{ "id": "run-…", "action": "publication-approve",
  "state_url": "/api/v1/runs/run-…/publication",
  "run_detail_url": "/api/v1/runs/run-…", "in_flight": true }
```

### `POST /api/v1/runs/{id}/publication/reject`

The same shape, and the opposite act: every approval the run holds is
**withdrawn**, with the note as the recorded reason, so nothing can be
published from it. A run with no approval to withdraw is refused. It never
publishes anything.

### `POST /api/v1/runs/{id}/publication/resume` and `…/cancel`

Resume re-runs the failed or interrupted destinations under the approvals
they already hold; it also requires `{"confirm":true}`. Cancel signals the
in-flight cycle to stop — the state stays resumable — and is a **409** when
no cycle (or another run's cycle) is in flight.

### Same-origin protection

Every state-changing route is refused when the request says it came from
elsewhere:

| Request | Result |
| --- | --- |
| `Origin: https://evil.example` | **403** `forbidden` |
| `Origin: null` (sandboxed iframe, `file://`) | **403** `forbidden` |
| `Sec-Fetch-Site: cross-site` or `same-site` | **403** `forbidden` |
| `Origin` equal to the server's own host, or `Sec-Fetch-Site: same-origin`/`none` | handled normally |
| neither header (curl, the CLI) | handled normally — the bearer token is their gate |

`same-site` matters: a different **port** on the same host is a different
origin, and a browser sends that request with the page's context attached.
Reads are not origin-checked; they are protected by the token.

### Credentials

The publication surface never accepts or returns a secret. A target's facts
are display-only (file, site, branch, account, post count); the credentials
stay wherever they were configured — an environment variable named by the
preset — and the API sends their *names*, never their values. Free text that
the engine stores (approval notes, diagnostics, receipts) passes through the
same redaction as the CLI and the TUI.

## 7. Security

The server is exposed to the browser's *other tabs*, even on loopback: any
page can open a connection to `127.0.0.1`, and a page whose domain resolves to
loopback can try to read this API as if it were same-origin. Three things
follow from that, and all three are enforced by one middleware
(`webapi.Security`, `internal/webapi/security.go`) that wraps the whole
surface — the SPA, the API and `/healthz` — as the outermost layer, so even a
**401** carries the headers.

### Host allowlist (DNS rebinding)

The `Host` header must name the server. The allowlist holds the loopback
names (`127.0.0.1`, `::1`, `localhost`), the host the server bound, and
anything `--allowed-host` named. A `Host` outside it — including an **empty**
one, which cannot be told apart from a rebind — is refused with **403**
`forbidden` before anything else runs:

| `Host` | Result |
| --- | --- |
| `127.0.0.1:8787`, `localhost:8787`, `[::1]:8787` | handled normally |
| the bound address, or a name in `--allowed-host` | handled normally |
| `evil.example`, `127.0.0.1.evil.example`, `newsroom.lan` | **403** `forbidden` |
| *(empty)* | **403** `forbidden` |

This is what makes a rebinding attack useless: the attacker's page can open
the connection, but the `Host` it is forced to send names a domain the server
does not serve, and it can never read the answer.

### Response headers

Every response carries:

| Header | Value | Why |
| --- | --- | --- |
| `Content-Security-Policy` | `default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; object-src 'none'; base-uri 'none'; form-action 'none'` | no inline script, no inline style, no off-origin request of any kind |
| `Referrer-Policy` | `no-referrer` | a run topic is not a referrer |
| `X-Content-Type-Options` | `nosniff` | an artifact is never sniffed into a document |
| `X-Frame-Options` | `DENY` | the UI is never embedded (belt to the CSP's `frame-ancestors`) |

The CSP asks for nothing off-origin, and the shell it protects has nothing
inline in it — a test asserts both, because a policy that has to be loosened
to work is not a policy. Assets are content-hashed and cached immutably; the
API and the shell are `no-store`.

### Request bounds

| Bound | Value | Answer when exceeded |
| --- | --- | --- |
| Request body (middleware) | 16 MiB (`webapi.DefaultMaxBodyBytes`) | **413** `too_large`, refused before the handler runs — but only when `Content-Length` is declared |
| Request body (per route) | 64 KiB (`webapi.MaxBodyBytes`) | **413** `too_large` — read one byte past the bound, so the excess is seen rather than truncated |
| Source import body | 16 MiB (`webapi.MaxSourceBodyBytes`) | **413** `too_large`; a chunked upload declares no length, so for it the handler is the only bound |

The middleware bound is the **largest** bound any route accepts, not the
smallest: sized at the ordinary 64 KiB it would refuse `POST /api/v1/sources`
before the handler ran, and a route that refuses the first article is not an
import route. Each handler still reads at most its own bound plus one byte, so
raising the coarse bound cannot make any handler read more than it documents.
A body with no declared length reaches the handler, which enforces the bound
its own route states.
| Concurrent event streams | 16 (`webapi.DefaultMaxStreams`) | **429** `too_many_requests` with `Retry-After: 5` |
| Request headers | 10 s | connection closed |
| Request body read | 30 s | connection closed |
| Idle keep-alive | 2 min | connection closed |

There is deliberately **no server-wide write timeout**: the event stream of
issue #175 is long-lived by design. What bounds a stream is the idle limit,
the stream bound and the shutdown grace.

### Secrets

No endpoint returns a resolved credential, and none names the environment
variable that holds one. Everything a user can type — a run topic, an input
value, an approval note — is stored and returned through the redaction
boundary of `internal/run`, and configuration-derived strings that reach a
response (a base URL, a target's display facts, preview metadata) pass through
it again at the transport boundary, so a credential hidden in a URL
(`https://user:password@host`) cannot reach a browser.

## 8. CLI parity

`newsroom recipes show <id> --json` prints **exactly** the object
`GET /api/v1/recipes/{id}` returns, built by the same
`app.RecipeDetailOf`. A test asserts the two are byte-identical, so the CLI
and the API cannot drift apart.

```bash
newsroom recipes show week-recap --profile-root ./profiles --author ana --json
```


## 9. What closed the epic

Nothing is outstanding for the v0.9 epic. Issue #181 closed it with the
operator guide ([`web-ui.md`](web-ui.md)), the `make serve` target and the
offline end-to-end suite (`TestE2E_v09_WebUIFromRecipeFormToRenderedArticle`),
which drives the real `serve` command from the recipe form to a rendered
article with no network and no LLM.

---
---

## 10. The review surface callback

Issue #250 added one route beyond the read API:

### `POST /api/v1/notify/callback`

A button press from the Telegram review surface. It is authenticated exactly
like the rest of the API — the bearer token of issue #180, checked before the
route sees the request — and it carries a signed token rather than an action
name:

```json
{"token": "MjAyNjEyMTdUMDkzMDAwWi1hYmMxMjN8cmV2aWV3fHwxNzk3NDk5ODAw.350416e3…"}
```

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

The action goes through the same service the routes above use, so a button
cannot reach a capability the API does not offer. Publication is not among the
actions: the surface reads and decides, and another service publishes.

| Status | Code | When |
| --- | --- | --- |
| 400 | `bad_request` | the body is not JSON, or the token is missing or blank |
| 403 | `callback_malformed` | the token is not one this newsroom signed |
| 403 | `callback_stale` | the press is older than `notify.callback_ttl_days` |
| 403 | `callback_replayed` | the action has already been taken |
| 409 | `conflict` | the button was valid but the run would not do it |
| 501 | `not_available` | no review surface is configured |

The route is mounted **only when a surface exists**; otherwise it answers
`not_available` rather than pretending. Full detail — the button table, the
token format, the refusal reasons — is in
[`remote-review.md`](remote-review.md).

# Local Newsroom Web UI — v0.9

Version: v0.9 (the web UI epic)
Status: Implemented in `internal/webui` + `cmd/newsroom`
Updated: 2026-12-15

`newsroom serve` ships the operator interface **inside the binary**. Opening
`http://127.0.0.1:8787/` renders the app; there is no separate web server, no
Node process and nothing to install.

This document records the two decisions the ticket asked to be written down —
the **stack** and the **build process** — plus the route table, the caching
contract, the views and the review/publish flow.

Related documents:

- [`web-ui.md`](web-ui.md) — the **operator guide**: setup, flags, the
  recipe-driven form, the security model and troubleshooting
- [`web-api-v0.9.md`](web-api-v0.9.md) — the API the app talks to
- [`operator-guide-v0.6.md`](operator-guide-v0.6.md) — the CLI surface

## 1. Stack decision: plain ES modules, no framework, no bundler

The app is a handful of ES modules served as they are written. No React, no
Vite, no npm, no `node_modules` in the repository.

Why:

| Constraint from the issue | Consequence |
| --- | --- |
| `go install` must keep working | the assets are embedded with `go:embed`; nothing is fetched at build time |
| the operator runs this on a LAN, often with no internet | no CDN, no external origin, no font or script from anywhere else |
| the binary is a single artifact | a bundler would add a build step whose output must be committed or generated — both worse than not having one |
| the surface is six views over a typed API | the state is server state; there is no client-side model worth a framework |

What that costs, and what was done instead:

- **No JSX / no component library.** Views are small functions that build DOM
  with `core/dom.js` (`el`, `table`, `fields`, `panel`). Reading a view top to
  bottom is the whole abstraction.
- **No bundler-based asset versioning.** The problem a bundler solves here is
  caching (section 4), and it is solved in Go at startup instead — see
  section 3. This is the only non-obvious part of the design.

Rejected alternatives:

| Alternative | Why not |
| --- | --- |
| React + Vite, output committed | a real build step: every change needs `npm ci && npm run build`, and the committed output can drift from the sources |
| HTMX / server-rendered templates | the run views need a persistent SSE connection and client-side navigation; that is the SPA |
| Wasm or a bundled framework runtime | hundreds of kilobytes to avoid writing six views |
| Node at runtime (`npm start`) | breaks `go install`, adds a second process to supervise |

## 2. Build process: there isn't one

```bash
make serve            # from a checkout: build dist/newsroom, then serve
go install github.com/Mundo-Dolphins/local-newsroom/cmd/newsroom@latest
newsroom serve
```

That is the whole build. `internal/webui/web/**` is embedded by

```go
//go:embed web
var embedded embed.FS
```

so the sources in the repository are the bytes the binary serves. There is no
`package.json`, no lockfile, no `dist/` for the web UI, and `make build` does
not invoke Node.

The only Node involvement is **testing** (`make webtest`), because the client
modules are plain JavaScript and Node's built-in test runner needs nothing
installed. `internal/webui/webtest/hooks.mjs` maps the app's `/assets/…`
specifiers onto the files on disk, so the browser code is imported by Node
unmodified. The tests live *outside* the embedded tree on purpose: they are
development files and must not be shipped inside the binary.

## 3. Asset hashing without a build step

An asset URL carries a content hash, so a browser can cache it forever:

```
/assets/app.3f9c1a2b….js
/assets/styles.5bd4cb5e….css
```

The hash is computed when the binary starts, not at build time. The tricky
part is that an asset's served bytes contain **its own imports' URLs**, so an
asset's URL depends on the URLs of the assets it imports. `webui.Load()`
therefore:

1. walks the embedded tree (`fs.WalkDir`),
2. collects each file's `/assets/…` references (`refsOf`),
3. **topologically sorts** the graph so dependencies are hashed first
   (`topoSort`),
4. rewrites every reference to the hashed URL (`rewriteRefs`),
5. rejects import cycles — with a cycle the hashes would be mutually
   dependent, which is a programming error, not a runtime condition.

All references are absolute (`/assets/core/live.js`) for exactly this reason:
an absolute specifier keeps a module's URL independent of who imports it, which
makes the rewrite a single map lookup instead of a relative-path calculation.

## 4. Serving contract

| Path | Answer | Cache |
| --- | --- | --- |
| `/` and every non-`/api` path | the app shell (`index.html`) | `no-store` |
| `/assets/<name>.<hash>.<ext>` | the asset | `public, max-age=31536000, immutable` |
| `/assets/…` that does not exist | **404** in the API error envelope | `no-store` |
| `/api/…` | the API, or **404** in the API envelope — never the shell | API's own |
| `GET`/`HEAD` only on static paths | anything else: **405** with `Allow: GET, HEAD` | — |

Two rules worth stating explicitly:

- **The shell is a document, not an asset.** It is never served under
  `/assets/` and never cached: a deploy must reach the reader on the next
  reload, while the immutable assets it points at stay cached for a year.
- **A missing static file is a real 404.** Serving the shell for `/assets/app.js`
  would answer a broken deployment with a page that renders a broken page.

The SPA fallback is mounted on `"/"`, the least specific pattern, so every
`/api/v1/...` route keeps precedence (Go's `ServeMux` picks the most specific
pattern).

### What protects it (issue #180)

The whole surface — the shell, the assets, the API and `/healthz` — sits behind
`webapi.Security`, which answers with a `Host` allowlist and a fixed set of
response headers (`Content-Security-Policy`, `Referrer-Policy: no-referrer`,
`X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`). Two consequences
for this document's stack:

- **Nothing may be inline.** The CSP allows no inline script and no inline
  style, so the shell stays markup and references only `/assets/…`; a test
  asserts the shell carries no `<script>` or `<style>` without a `src`.
- **Nothing may leave the origin.** No CDN, no font, no analytics. The app has
  to work on a LAN with no internet access, and the CSP makes that a
  property of the response rather than a promise in a comment.

The `Host` allowlist is why the UI is reachable only at the address the server
was started for (plus `--allowed-host`): a page whose domain resolves to
loopback can open the connection but can never read the answer. The full
policy is documented in [`web-api-v0.9.md` §7](web-api-v0.9.md#7-security).

## 5. Routing

History API routing, no hash routes: `/runs/run-1/review` is the URL, and
refreshing it, sharing it or opening it in a new tab all work.

| Route | View | Notes |
| --- | --- | --- |
| `/` | redirect → `/runs/new` | `replaceState`: the back button skips it |
| `/runs/new` | new run | accepts `?recipe=<id>&profile=<spec>`; the form is built from the recipe's input schema (§6) |
| `/runs` | runs list | the status filter is in the URL; follows the in-flight run over SSE (§8) |
| `/runs/:id` | run detail | stage timeline, logs, metrics, and the controls the run authorises (§8) |
| `/runs/:id/review` | review | the verdict, the bundle, the publication picture and the approve/reject decision (§9) |
| `/runs/:id/artifacts/:kind` | artifact viewer | `all` lists every artifact of the run (§8) |
| anything else | not found | rendered **inside the shell**, never a blank page |

Behaviour the ticket asked for and the router owns:

- **Back and forward** re-render without a request (`popstate`), and the scroll
  position is restored **per URL** — going back to a long run lands where the
  reader was, not at the top.
- **In-app links** are `<a href="…" data-link>`; `linkInterceptor` turns the
  click into a navigation and calls `preventDefault`. Modified clicks
  (cmd/ctrl/shift, middle button), a `target`, a `download`, or a
  protocol-relative URL are left to the browser, so "open in a new tab" still
  works.
- **Views are torn down before the next one renders** (`destroy()`): the
  previous view releases its SSE subscription and its abort controllers. That
  is what makes navigation a view change instead of a page load.

Adding a view is one line in `internal/webui/web/routes.js`: the server
already serves the shell for any non-API path, so a new route is a deep link
the moment it is declared.

## 6. The recipe-driven new-run form

The new-run page has **no list of inputs in the JavaScript**. Every control is
derived from `GET /api/v1/recipes/{id}`, so a recipe that adds an input renders
a control for it with no change to the app, and a recipe added by an author
layer appears in the picker the moment the server lists it.

`internal/webui/web/core/form.js` is the whole mapping, and it is deliberately
**DOM-free** so it can be tested in Node:

| The schema says | The form renders |
| --- | --- |
| `choices` present | a `<select>` with exactly those choices (an enum wins over the type) |
| `type: date` | `<input type="date">` |
| `type: week` | `<input type="number" step="1">` bounded by `min`/`max` (1–17 when unset) |
| `type: int` | `<input type="number" step="1">` bounded by `min`/`max` |
| `type: url` | `<input type="url">` |
| `type: string`, `max > 256`, or a name ending in `_urls` | a `<textarea>` (`*_urls` takes one URL per line, and also accepts the space- and comma-separated forms the recipes document) |
| `multiline: true` on a `string` input | a `<textarea>` (an optional UI hint — see below) |
| anything else | `<input type="text">` |

`description` becomes the field's help text, `required` is announced with
`aria-required` (never with the native `required` attribute: the browser's own
opinion about dates and URLs would block the submit before the server got a
word), and the declared bounds are written as content attributes so what the
browser enforces and what a test can assert are the same thing.

Five **optional UI hints** a recipe may declare decorate the same descriptor
without touching it (issue #182): `label` (the display name; the input name
split on `_` is the fallback), `placeholder` (the empty control's text; the
shape the type implies is the fallback), `example` (appended to the help text),
`group` (a heading, shared by *consecutive* inputs of one group so the field
order the recipe declares survives) and `multiline`. `multiline()` is a
trust-and-render check, not a second rule: the loader already rejects the
combination that has no meaning, so anything unexpected falls back to the
control the type asks for rather than contradicting the server.

**The server is the verdict.** The client re-implements no rule:

- While the operator types, `localHint()` shows an *early hint* built from the
  schema (a number out of range, a non-URL, a date that is not `YYYY-MM-DD`, a
  length over the bound, a pattern that does not match, a malformed URL list).
  It never blocks a submit.
- On submit the form calls `POST /api/v1/recipes/{id}/validate` and renders the
  errors it gets back, per field, mapping them by `name`. Only fields the
  operator has touched turn red, so a fresh form is not covered in errors.
- Only values that **differ from the recipe's default** are sent as
  `recipe_inputs`, so a run records what the recipe says rather than a frozen
  snapshot of the form.

Two facts about the recipe change the form before a run starts, both read from
the schema rather than hard-coded:

- `format_locked` disables the format picker and says the recipe fixes it.
- `explicit_urls: "forbidden"` disables the explicit-URL field and explains the
  source policy, instead of failing when the run starts.

The recipe picker is grouped by the output format each recipe presets, and a
`?recipe=` in the address bar wins over a stale draft — a shared link means
what the sharer meant. Changing the recipe rewrites the query with
`router.setQuery()` (`replaceState`), so the URL stays shareable without a
re-render or an entry per keystroke. An unlisted preselection stays visible as
`<id> (not listed)` rather than being silently dropped.

## 7. Live progress

One `EventSource` per run, shared by every view that wants it
(`core/live.js` + a refcounted registry). The connection opens on the first
subscriber and closes with the last.

- Reconnects with **exponential backoff and jitter** (500ms → 15s), resuming
  with `last_event_id` so the gap is not lost.
- The connection state is **visible** in the shell: `Live · connecting ·
  reconnecting · disconnected`. An offline browser reports `disconnected`
  instead of pretending.
- Every event is a **hint to refetch**, never the state itself: the views
  re-read the API, which stays the single source of truth. A dropped stream
  degrades to a poll, not to a stale screen.

## 8. Runs, run detail and artifacts

Three views, one rule: **every document of a run is a URL**. A list, a run and
an artifact are all openable, shareable and bookmarkable, and none of them
needs a reload to get there (§5).

### The runs list

`/runs` is the workspace at a glance. Each row shows the topic (linking to the
run) over its id, the status, the recipe, the profile, the model, when it
started and last changed, how long it took, and its warning and error counts —
the columns an operator scans to decide what to open.

- The **status filter lives in the URL** (`/runs?status=failed`), so a filtered
  list is shareable and the back button still behaves.
- The list **refreshes itself** while a run is in flight: it subscribes to that
  run's event stream (§7) and, as a fallback, polls `/api/v1/runs` every five
  seconds. Both stop when the view is torn down, and the poll pauses while the
  tab is hidden.
- The row of the in-flight run is marked, so a long list still says where the
  action is.

### The run detail

`/runs/:id` renders the run's state and keeps it current over the same event
stream: every event is a hint to refetch, and the API stays the source of
truth (§7).

- **A stage timeline** — one row per stage, in pipeline order, with a state
  marker, the status, the attempt count when a stage took more than one go, the
  error when it had one, and its start and finish.
- **The run's own verdicts**: warnings, errors, and the failure reason ("Run
  stopped: …") rendered next to each other, because they are the same story.
- **Controls the service authorises** — `Resume` only when the run reports
  itself resumable (with the reason it gives), `Retry <stage>` only when it
  names a failed stage, `Cancel` only while it runs. A disabled action would be
  a lie; an absent one is honest.
- Metrics (claims supported, quality, findings, publication counters) and the
  events this view has seen, so a live view can be *seen* to be live.

### The artifact viewers

`/runs/:id/artifacts/:kind`, with `all` as the index. The index lists what the
run wrote — bytes, run-relative path, and a view link per artifact — and says
plainly which kinds were never written.

| Kind | Viewer |
| --- | --- |
| `article`, `review` | Markdown |
| `thread` | numbered posts, each with its **grapheme count against the 300 limit** |
| `dossier`, `verification`, … (JSON) | pretty-printed JSON |
| anything else | text |

Every viewer offers **Download raw**, because the file on disk is the artefact
of record and the rendering is a courtesy; the article and the thread also have
copy buttons (the clipboard API where it is available, a fallback where it is
not — a newsroom server on a LAN address is plain HTTP).

The **thread viewer counts what the network counts**. A post that reads fine on
screen can still be rejected, and the adapter never truncates to fit: it fails
closed so the digest stays bound to what was reviewed. Showing the number the
network will count is how an operator sees that coming, and a post over the
limit is outlined and summed in the header (`2 of the 3 posts exceed the
300-grapheme limit.`).

**Markdown is a subset, and it never becomes HTML.** `core/markdown.js` parses
headings, paragraphs, lists (one level), quotes, fenced code, rules, `**bold**`,
`_italic_`, `` `code` `` and links into *descriptors* — plain data — and the
view is the only thing that turns a descriptor into an element. Unknown syntax
degrades to text. Only `http(s):` and `mailto:` links are openable; anything
else renders as text with its target shown, so a run's output cannot smuggle
markup or a script into the page.

## 9. Review and publish

`/runs/:id/review` is the one screen where a decision is taken, so it shows the
whole picture before anything is asked for, and it asks **twice**.

### What the page shows

| Panel | What is in it |
| --- | --- |
| **Review verdict** | the run's status, the readiness verdict and its reason, the final check, findings, the quality score, and the warnings and errors of the bundle |
| **review.md** | the bundle itself, rendered inline by the same Markdown viewer, through the artifact route |
| **Publication** | the preset and its hash, whether the run is ready, the approval record, and one block per destination: the file it will write, the site, the digest, the rehearsal result and the receipts of the cycle that ran |
| **Decision** | the actions the server says are available, and the note that goes on record with them |

The verdict is the **same verdict** `review.Build` and `review.Readiness`
compute for the gate and the CLI: the page projects it, it does not
reimplement it. A run that is not ready shows *why* — what is missing, what
failed — and the buttons for publishing are **absent**, not disabled.

### Dry run first, then confirm

Publishing happens in three deliberate steps, and only the last one touches
anything outside the machine:

1. **Dry run** — `GET …/publication?preview=1`. The engine rehearses every
   target: build, digest, plan, and each adapter's own dry-run check. The page
   reports what *would* be written and whether each target passed. Nothing is
   sent.
2. **Choose** — `Approve & publish`, `Reject`, `Resume`, or `Cancel`. Choosing
   approve does not publish: the page **re-rehearses** and opens a confirmation
   panel that lists, per destination, the exact file, site, digest, branch or
   handle and the text of every post — what the operator is about to sign.
3. **Publish** — `POST …/publication/approve` with `{"confirm":true}` and the
   note. This records the approval (bound to the digest that was rehearsed,
   attributed to the `web` surface) and starts the cycle.

The confirmation panel is the *only* thing that posts. A note-only body, an
empty body or `{"confirm":false}` is refused by the API, so a stray Enter or a
replayed request cannot publish anything.

**Reject is an act, not the absence of one.** It withdraws every approval the
run holds and records the note as the reason, so the run cannot be published
later from a stale approval. It never publishes anything.

### Receipts

Once a cycle has run, its receipts are on the page: the commit SHA for a git
destination, the post AT URIs for Bluesky, and per-target status. They come
from the engine's own records — the same ones `newsroom publish --status` and
the TUI show — and survive a page reload, because they are read from the API
and never kept in the browser.

### Credentials never enter the page

There is no field anywhere in the review screen that accepts a token, a
password or a URL with credentials. The preset's targets are shown by their
*display* facts (file, site, branch, account, post count); the secrets stay in
the environment the server was started from. A credential-bearing value is
filtered by the engine before it reaches the page, exactly as it is for the CLI
and the TUI.

### Rules worth testing

`core/publication.js` holds the page's rules without touching the DOM — which
actions exist, what the confirmation must list, how a note is bounded, which
artifact kind a plan points at — so they are tested directly. The two that
matter most:

- an action the server did not offer is **absent**; the page never invents a
  button and then disables it;
- the confirmation lists **what will be written and posted**, never a guess.

## 10. Storage

Three lifetimes, and the workspace is never one of them:

| Where | What | Lifetime |
| --- | --- | --- |
| memory | API payloads for the current screen | the session |
| `sessionStorage` (`newsroom.draft.*`) | the in-progress run form | the tab |
| `localStorage` (`newsroom.prefs.*`) | theme, last profile, last recipe | forever |

`localStorage` holds **conveniences only**. No run state, no decisions and no
secrets live in the browser: a stale or cleared storage must not be able to
mislead an operator, and a blocked storage (Safari private mode) must not break
the app — every read and write is guarded.

## 11. Accessibility and appearance

- Skip link, one `<h1>`, focus moved to the view on navigation, `<main>`
  focusable so the move is announced.
- The current nav item is marked with `aria-current="page"`; the theme button
  is a real `<button>` with an accessible name; the live status is a live
  region.
- Light and dark themes from custom properties on `<html data-theme>`,
  `prefers-color-scheme` by default, `prefers-reduced-motion` honoured.
- The layout collapses to one column below 40rem.

## 12. Tests

| Layer | Where | What |
| --- | --- | --- |
| Go, embedding and serving | `internal/webui/webui_test.go` | hashing, reference rewriting, the shell for every route, immutable assets, real 404s, method handling, no external origin |
| Go, end to end | `cmd/newsroom/serve_webui_test.go`, `cmd/newsroom/serve_e2e_v09_test.go` | the real `serve` command over HTTP: deep links, refresh, asset caching, the token gate — and the whole operator path, from the recipe form to a rendered article, offline (§9 of [`web-ui.md`](web-ui.md)) |
| Go, the form schema | `internal/app/readapi_test.go` | the recipe detail the form is built from, including the source policy stance |
| Go, review and publication | `internal/webapi/publication_test.go`, `cmd/newsroom/serve_publication_test.go`, `internal/app/review_verdict_test.go` | the verdict the page is built from, the dry-run rehearsal, the explicit confirmation, rejection, the receipts, and a cross-origin approval refused end to end |
| Go, security | `internal/webapi/security_test.go`, `cmd/newsroom/serve_security_test.go` | the `Host` allowlist and the empty `Host`, the response headers, the body bound (413), the event-stream bound (429), and a walk of the API asserting no response carries a configured credential |
| JavaScript | `internal/webui/webtest/*.test.js` (`make webtest`) | router matching and history, SSE backoff and refcounting, storage guards, the API error envelope, the route table, one component test per input type (`form.test.js`), the Markdown subset (`markdown.test.js`), the artifact and thread view models (`artifacts.test.js`), the run duration helpers (`dom.test.js`) and the publication rules (`publication.test.js`) |

## 13. What is still ahead

The shell, the router, the live layer, the new-run form, the runs list, the run
detail, the artifact viewers, the review/publish flow and the security policy
are done. Issue #181 closed the epic with the operator guide
([`web-ui.md`](web-ui.md)), the `make serve` target and the offline end-to-end
suite:

| Issue | Adds |
| --- | --- |
| #181 | [`web-ui.md`](web-ui.md), `make serve`, and `TestE2E_v09_WebUIFromRecipeFormToRenderedArticle` — the real `serve` command driven from the recipe form to a rendered article, with no network and no LLM |
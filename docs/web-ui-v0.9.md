# Local Newsroom Web UI — v0.9

Version: v0.9 (the web UI epic)
Status: Implemented in `internal/webui` + `cmd/newsroom`
Updated: 2026-12-15

`newsroom serve` ships the operator interface **inside the binary**. Opening
`http://127.0.0.1:8787/` renders the app; there is no separate web server, no
Node process and nothing to install.

This document records the two decisions the ticket asked to be written down —
the **stack** and the **build process** — plus the route table and the caching
contract.

Related documents:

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

## 5. Routing

History API routing, no hash routes: `/runs/run-1/review` is the URL, and
refreshing it, sharing it or opening it in a new tab all work.

| Route | View | Notes |
| --- | --- | --- |
| `/` | redirect → `/runs/new` | `replaceState`: the back button skips it |
| `/runs/new` | new run | accepts `?recipe=<id>&profile=<spec>`; the form is built from the recipe's input schema (§6) |
| `/runs` | runs list | polls `/api/v1/runs` and follows the in-flight run over SSE |
| `/runs/:id` | run detail | stages, logs, metrics, resume/retry/cancel |
| `/runs/:id/review` | review | the review and publish flow lands in #179 |
| `/runs/:id/artifacts/:kind` | artifact viewer | `all` lists every artifact of the run |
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
| anything else | `<input type="text">` |

`description` becomes the field's help text, `required` is announced with
`aria-required` (never with the native `required` attribute: the browser's own
opinion about dates and URLs would block the submit before the server got a
word), and the declared bounds are written as content attributes so what the
browser enforces and what a test can assert are the same thing.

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

## 8. Storage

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

## 9. Accessibility and appearance

- Skip link, one `<h1>`, focus moved to the view on navigation, `<main>`
  focusable so the move is announced.
- The current nav item is marked with `aria-current="page"`; the theme button
  is a real `<button>` with an accessible name; the live status is a live
  region.
- Light and dark themes from custom properties on `<html data-theme>`,
  `prefers-color-scheme` by default, `prefers-reduced-motion` honoured.
- The layout collapses to one column below 40rem.

## 10. Tests

| Layer | Where | What |
| --- | --- | --- |
| Go, embedding and serving | `internal/webui/webui_test.go` | hashing, reference rewriting, the shell for every route, immutable assets, real 404s, method handling, no external origin |
| Go, end to end | `cmd/newsroom/serve_webui_test.go` | the real `serve` command over HTTP: deep links, refresh, asset caching, the token gate |
| Go, the form schema | `internal/app/readapi_test.go` | the recipe detail the form is built from, including the source policy stance |
| JavaScript | `internal/webui/webtest/*.test.js` (`make webtest`) | router matching and history, SSE backoff and refcounting, storage guards, the API error envelope, the route table, and one component test per input type (`form.test.js`) |

## 11. What is still ahead

The shell, the router, the live layer, the read views and the new-run form are
done. The rest of the write side lands in the remaining epic issues:

| Issue | Adds |
| --- | --- |
| #178 | the runs list and detail views fully wired to artifacts |
| #179 | review and publish (Hugo, Git, Bluesky) |
| #180 | security hardening (origin checks, rate limits, CSP) |
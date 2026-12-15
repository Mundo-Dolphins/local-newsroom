# Local Newsroom Web API — v0.9

Version: v0.9 (the web UI epic, read layer)
Status: Implemented in `internal/webapi` + `cmd/newsroom`
Updated: 2026-07-24

`newsroom serve` exposes the newsroom over HTTP so a browser can drive it.
This document is the **read API** (issue #174): the data the web UI needs to
build its screens, including the form schema of every editorial recipe.

The API is a **thin transport layer** over the same application service the
CLI and the TUI use (`internal/app`). It contains no pipeline logic and
performs no validation of its own: recipe input values are validated by the
recipe resolver (`recipes.Recipe.ValidateInputs`), so a value the API accepts
is exactly a value `newsroom run --input name=value` would accept.

Related documents:

- [`recipes-v0.6.md`](recipes-v0.6.md) — the recipe document and its `inputs` schema
- [`tui-v0.6.md`](tui-v0.6.md) — the terminal surface over the same service

```
browser (SPA, issue #176)
   │  GET/POST /api/v1/...
   ▼
internal/webapi  ── serialises app DTOs, maps errors to status codes
   │
   ▼
internal/app.Service  ── Info · Profiles · Recipes · Recipe · ValidateRecipeInputs
   │
   ▼
internal/recipes.Loader · config chain · profiles walk
```

## 1. Starting the server

```bash
newsroom serve --addr 127.0.0.1:8787
```

| Flag | Setting | Default | Meaning |
| --- | --- | --- | --- |
| `--addr` | `server.addr` | `127.0.0.1:8787` | listen address |
| `--workspace` | — | `default` | workspace name |
| `--workspace-root` | — | `~/.newsroom` | where runs are stored |
| `--allow-remote` | — | off | required to bind a non-loopback address |

The bearer token is `server.token`, an **environment reference**
(`NEWSROOM_WEB_TOKEN`), never a literal in the config file. When a token is
configured, every path except `/healthz` requires
`Authorization: Bearer <token>`; the comparison is constant time.

`/healthz` is the only unauthenticated route and answers
`{"status":"ok"}`.

Every API response carries `Content-Type: application/json`,
`Cache-Control: no-store` and `X-Content-Type-Options: nosniff`.

## 2. Conventions

- **Versioned**: every route lives under `/api/v1`. Unversioned paths do not
  exist, so the response shape can evolve without breaking clients.
- **Errors** always use one envelope:

  ```json
  { "error": { "code": "not_found", "message": "recipe \"nope\" not found" } }
  ```

  | Status | `code` | When |
  | --- | --- | --- |
  | 400 | `bad_request` | malformed request: bad recipe id, malformed JSON body |
  | 404 | `not_found` | the recipe does not exist |
  | 405 | — | wrong method (Go's router answers this itself) |
  | 500 | `internal` | the request was fine, the server could not satisfy it |

- **No secrets.** The API serves configuration *flags* and endpoint URLs, never
  credentials. `GET /api/v1/info` has a fixed key set; adding a
  credential-bearing field breaks its test.
- **Deterministic.** Lists are sorted; recipe inputs keep declaration order.
  A client can cache or diff a response safely.

## 3. Endpoints

### `GET /api/v1/info`

The environment the app shell shows: whether the LLM and search backends are
usable (which gates the follow-up toggle), the configured defaults, and the
preselection a form should use.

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
  "default_format": "article",
  "author": "ana",
  "layers": ["common/recipes/week-recap.yaml", "authors/ana/recipes/week-recap.yaml"],
  "hash": "9f2a…",
  "topic_template": "Week Recap",
  "topic_derivation": "The topic is the recipe title plus every resolved input as name=value, sorted by input name.",
  "inputs": [
    { "name": "week", "type": "week", "required": true, "description": "NFL week number." },
    { "name": "beat", "type": "string", "default": "dolphins", "choices": ["dolphins", "jets"] },
    { "name": "slug", "type": "string", "pattern": "^[a-z0-9-]+$" },
    { "name": "limit", "type": "int", "min": 1, "max": 10 },
    { "name": "when", "type": "date" },
    { "name": "feed", "type": "url" }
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

`format_locked` tells the form whether the recipe fixes the output format
(`output_format` set) or the run falls back to `default_format`.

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

## 4. CLI parity

`newsroom recipes show <id> --json` prints **exactly** the object
`GET /api/v1/recipes/{id}` returns, built by the same
`app.RecipeDetailOf`. A test asserts the two are byte-identical, so the CLI
and the API cannot drift apart.

```bash
newsroom recipes show week-recap --profile-root ./profiles --author ana --json
```

## 5. Not yet implemented

The write side of the epic lands in the following issues and is deliberately
absent here:

| Issue | Adds |
| --- | --- |
| #175 | `POST /api/v1/runs`, run lifecycle, `GET /api/v1/runs`, SSE progress |
| #176 | the embedded SPA and client-side routing |
| #177 | the recipe-driven run form |
| #178 | runs list, run detail and artifact viewers |
| #179 | review and publish (Hugo, Git, Bluesky) |
| #180 | security hardening (origin checks, rate limits, CSP) |
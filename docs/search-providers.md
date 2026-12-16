# Search providers — v0.10

Status: Implemented (`internal/search`, `internal/searchtest`)
Updated: 2026-12-16

Search is a **pluggable layer**: a backend is chosen in configuration, an
ordered chain of backends can serve as fallback, and every run records which
backend produced its sources. This document is the operator's guide to that
layer — how to select a backend, how to authenticate it, what a run records
about it, and what to do when it is unavailable.

The contract each backend must honour is in
[`contracts-v0.8.md`](contracts-v0.8.md); the offline proof of it is
`internal/searchtest` and the end-to-end suite in
[`tests/e2e_v010_search_test.go`](../tests/e2e_v010_search_test.go).

```
search.provider  ──▶  factory.Build ──▶  ┌ searxng      (default, v0.1)
search.providers ──▶  (ordered chain)    └ scrapping-service (v0.10, issue #185)
                                            │
                                            ├─ unavailable? ─▶ next in chain (#186)
                                            └ answered      ─▶ provenance recorded (#187)
```

## 1. Selecting a backend

`search.provider` names the backend. Two exist today:

| `search.provider` | Backend | Endpoint key |
| --- | --- | --- |
| `searxng` (default) | a SearXNG instance | `search.base_url` |
| `scrapping-service` | the scrapping-service HTTP API | `search.scrapping_service.base_url` |

```yaml
search:
  provider: scrapping-service
  base_url: "http://raspberrypi:8080"      # SearXNG, used by the chain below
  scrapping_service:
    base_url: "http://mac-studio:8000"
```

An unknown name is rejected when the config file is loaded, not when the run
starts:

```console
$ newsroom config validate --config ~/.newsroom.yaml
"searx" is not a search provider; must be one of searxng, scrapping-service
```

The same selection is available from the environment and the CLI, for a shell
or a one-off run that should not edit a config file:

| Config key | Environment | CLI |
| --- | --- | --- |
| `search.provider` | `SEARCH_PROVIDER` | `--search-provider` |
| `search.providers` | `SEARCH_PROVIDERS` | `--search-providers` |
| `search.base_url` | `SEARXNG_BASE_URL` | `--search-base-url` |
| `search.scrapping_service.base_url` | `SCRAPPING_SERVICE_BASE_URL` | `--search-base-url` |

`--search-base-url` always points at **the selected backend**. It is one flag
because the operator's question is "where is the search service I just chose",
not "which of two variables applies".

## 2. Falling back

`search.providers` is an **ordered chain**: the backends are tried in order
until one answers. It replaces `search.provider` when present, so a workspace
can run scrapping-service first and SearXNG underneath it.

```yaml
search:
  providers: ["scrapping-service", "searxng"]
  base_url: "http://raspberrypi:8080"
  scrapping_service:
    base_url: "http://mac-studio:8000"
    timeout: 30
```

The chain is per **query**, not per run: a backend that fails one query is
tried in order again on the next. Two rules govern what counts as a failure:

- **A refusal is not an outage.** An HTTP 400 (`validation_error`), a 401,
  a 403 or a 422 describes the *request*. Every backend would refuse it, so
  the chain stops and reports the real cause instead of hiding it behind a
  second failure.
- **An outage is.** A connection failure, a timeout, a 429 and a 5xx describe
  the *service*, so the next backend is tried.

Each backend also has a **circuit breaker**: `fallback_threshold` consecutive
availability failures open it, and it stays open for `fallback_cool_down`
seconds. An open circuit is bypassed without a call — a backend that is down
does not get to make every query slow.

```yaml
search:
  providers: ["scrapping-service", "searxng"]
  fallback_threshold: 3      # open the breaker after 3 in a row
  fallback_cool_down: 60     # and leave it open for a minute
```

A chain that **cannot be built** is a config error, not a runtime surprise:
an empty chain, a duplicate name, or a link with no endpoint fails
`newsroom config validate`.

## 3. Authentication

A credential is always an **environment reference**, never a literal:

```yaml
search:
  scrapping_service:
    api_key: {env: SCRAPPING_SERVICE_API_KEY}
    api_header: Authorization       # default
    timeout: 30                     # seconds
```

Writing a literal in the file is refused at load time, so a config file can be
committed and the key can be rotated without editing it. `api_header` is the
header the adapter sends: `Authorization` carries a `Bearer` token, and any
other header receives the key **verbatim**, because a scheme prefixed to an
arbitrary header is rarely what that deployment expects.

The **public endpoints are never credentialed**. `newsroom search check`
fetches `GET /health` without the key, so a service that answers health but
refuses search is reported as such rather than as "unreachable".

## 4. What a run records

Every query records provenance, whether it succeeded or failed: which backend
answered, which ones were tried in order, which were skipped by an open
circuit, whether the chain fell back, whether the results came from a cache,
and whether they were **stale** (cached results served although fresher ones
were requested — a run warns about this, because the sources may be older
than the window asked for).

A failed query keeps the attempted trail too: the order the chain walked is
exactly what an operator wants to read after a run that found nothing.

The front ends render this record; they never re-derive it. `newsroom run`
prints the providers used, the review bundle carries them, and the web UI
shows them per query.

## 5. Checking the environment

`newsroom search check` probes each configured backend on its own and reports
what it found, without running a workflow:

```bash
newsroom search check                       # every configured backend
newsroom search check --provider searxng    # one backend only
newsroom search check --query "d transferts"  # a real query, not the default
newsroom search check --workspace-root .    # where the state file is written
newsroom search check --json                # machine-readable
```

A backend that is down is a **warning**, not a failure, when the chain has
another backend that can serve. The exit code is non-zero only when no
configured backend can serve a search at all. The last check is written to
`<workspace root>/state/search-check.json` beside the run artifacts, so a
dashboard can show the environment's state without probing it.

## 6. Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| `no search base URL configured` | a backend was selected but has no endpoint | set `search.base_url` or `search.scrapping_service.base_url`; the error names which |
| `"x" is not a search provider` | a typo in `search.provider` | use `searxng` or `scrapping-service` |
| `search: refused (401)` | the credential is wrong or missing | check the `{env: ...}` reference names a variable that is actually set |
| `validation_error` from the service | the newsroom asked for something the service cannot honour | `newsroom search check` prints the capabilities it reported |
| every query falls back | the primary's circuit is open | `newsroom search check --provider <name>` for its self-report |
| `no provider available` | the whole chain is down | `newsroom search check` shows which backends answered |

## 7. Testing it offline

The backend contract is proven **offline**, in three layers, so a change to
one cannot silently break the others:

| Layer | Location | Proves |
| --- | --- | --- |
| Backend contract | `internal/searchtest/contract_test.go` | the real adapter reads a service that speaks the documented wire format |
| Fake fidelity | `internal/searchtest/searchtest_test.go` | the fake itself has not drifted from the contract |
| End to end | `tests/e2e_v010_search_test.go` | configuration selects the backend, and a run survives its loss |

`internal/searchtest` is an HTTP fake of the scrapping-service search API.
It speaks the **wire contract** rather than implementing the `search.Provider`
interface, on purpose: a fake that implements the interface would prove
nothing about the adapter, which is the part that drifts. Pointing the real
adapter at the fake exercises JSON decoding, error classification, capability
reduction and provenance exactly as production does.

The fake models the scenarios a newsroom must survive — success, cache hit,
stale cache, request refusal, rate limiting and outage — and records every
request it served, including whether the caller presented the credential.
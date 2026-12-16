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
search.provider  ──▶  factory.Build ──▶  search.Provider
search.providers ──▶  (ordered chain)

            ┌────────────────────────────┬────────────────────────────┐
            │ free, self-hosted          │ paid, bills per request    │
            │                            │                            │
            │ searxng                    │ brave        (#191)        │
            │   (default, v0.1)          │                            │
            │ scrapping-service (#185)   │ mojeek       (#191)        │
            └────────────────────────────┴────────────────────────────┘
                                        │
                    unavailable? ──▶ next in the chain (#186)
                    answered     ──▶ provenance recorded (#187)
```

The grouping is not decoration: the two paid backends can only enter a chain
because an operator named them, and every front end that lists or validates a
chain reads `search.PaidProviders()` so the split cannot drift.

## 1. Selecting a backend

`search.provider` names the backend. Four exist today:

| `search.provider` | Backend | What makes it usable | Cost |
| --- | --- | --- | --- |
| `searxng` (default) | a SearXNG instance | `search.base_url` | none |
| `scrapping-service` | the scrapping-service HTTP API | `search.scrapping_service.base_url` | none |
| `brave` | the Brave Search API | `search.brave.api_key` | **bills per request** |
| `mojeek` | the Mojeek Search API | `search.mojeek.api_key` | **bills per request** |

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
"searx" is not a search provider; must be one of searxng, scrapping-service, brave, mojeek
```

The same selection is available from the environment and the CLI, for a shell
or a one-off run that should not edit a config file:

| Config key | Environment | CLI |
| --- | --- | --- |
| `search.provider` | `SEARCH_PROVIDER` | `--search-provider` |
| `search.providers` | `SEARCH_PROVIDERS` | `--search-providers` |
| `search.base_url` | `SEARXNG_BASE_URL` | `--search-base-url` |
| `search.scrapping_service.base_url` | `SCRAPPING_SERVICE_BASE_URL` | `--search-base-url` |
| `search.brave.api_key` | `BRAVE_SEARCH_API_KEY` | — |
| `search.brave.base_url` | `BRAVE_SEARCH_BASE_URL` | `--search-base-url` |
| `search.brave.timeout` | `BRAVE_SEARCH_TIMEOUT` | — |
| `search.brave.country` | `BRAVE_SEARCH_COUNTRY` | — |
| `search.brave.safe_search` | `BRAVE_SEARCH_SAFE_SEARCH` | — |
| `search.brave.results_per_page` | `BRAVE_SEARCH_RESULTS_PER_PAGE` | — |
| `search.brave.max_pages` | `BRAVE_SEARCH_MAX_PAGES` | — |
| `search.mojeek.api_key` | `MOJEEK_API_KEY` | — |
| `search.mojeek.base_url` | `MOJEEK_BASE_URL` | `--search-base-url` |
| `search.mojeek.timeout` | `MOJEEK_TIMEOUT` | — |
| `search.mojeek.language` | `MOJEEK_SEARCH_LANGUAGE` | — |
| `search.mojeek.restrict_language` | `MOJEEK_RESTRICT_LANGUAGE` | — |
| `search.mojeek.safe_search` | `MOJEEK_SAFE_SEARCH` | — |
| `search.mojeek.results_per_page` | `MOJEEK_RESULTS_PER_PAGE` | — |
| `search.mojeek.max_pages` | `MOJEEK_MAX_PAGES` | — |

A credential has no CLI flag anywhere in this table, by design: a flag value is
visible in `ps` and lands in shell history, so the only way to supply a key is a
config file that references an environment variable.

`--search-base-url` always points at **the selected backend**. It is one flag
because the operator's question is "where is the search service I just chose",
not "which of two variables applies". The hosted backends publish a host of
their own, so it is an override rather than a requirement — routing them
through a proxy you control is the reason to set it.

The distinction between the two groups is not cosmetic: `search.PaidProviders()`
in the contract is what every front end reads, so nothing that bills can be
added to a default configuration by accident.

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

A hosted backend joins a chain only because someone put it there. Both
publish a default host, so the credential is what makes them usable, and a
chain containing one is marked **bills per request** in the TUI and in the web
status bar — the question "will this run cost anything?" belongs where an
operator looks before starting a run, not on an invoice.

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

The hosted backends authenticate the way their vendor publishes, not the way
the self-hosted ones do:

| Backend | How the key travels | Why |
| --- | --- | --- |
| `brave` | `X-Subscription-Token` header | Brave's documented scheme; a header keeps the key out of the URL |
| `scrapping-service` | header (default `Authorization`) | its own contract |
| `mojeek` | `api_key` query parameter | Mojeek publishes no header alternative |

Mojeek's key therefore ends up in a URL that `net/http` quotes back into error
text, so the adapter **redacts it from every message it can produce** —
transport errors, error bodies and the service's own in-body failures. There is
no configuration for that: a credential should not be able to reach a log file,
an operator's terminal, or the run's warning list.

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

**Checking a hosted backend costs money.** The check runs a real query, so
`brave` and `mojeek` each bill one request per backend they check. The command
says so on stderr before it spends anything:

```console
$ newsroom search check --provider brave
newsroom search check: brave bills per request; this check spends one request per backend
...
```

It goes to stderr so a `--json` report on stdout stays parseable, and a free
backend is never warned about — a warning that appears on every run is a
warning people learn to skip.

Neither `brave` nor `mojeek` produces a self-report section: the text report
prints no `health`/`ready` lines, and the JSON result omits `diagnostics`
altogether. That is deliberate. Neither service publishes a health or
readiness endpoint, and Brave's Admin API — the only place that reports usage —
needs a separate admin key that cannot run searches. Inventing a probe would
either spend the operator's money to learn what the search call was about to
tell them anyway, or report something that is not a live fact. What the check
can do, and does, is run the test query and report the real answer.

An absent section is not the same as a clean one, so read it as "this backend
was never asked what it thinks" rather than "nothing is wrong". A backend that
can self-report (`scrapping-service`) shows the difference: its lines appear
here, and a degraded service is reported as a warning instead of a pass.

## 6. The hosted backends

`brave` and `mojeek` are the two backends that **bill per request**. Everything
about their configuration follows from that one fact.

### Cost is the reason the limits look the way they do

| Setting | Default | Bound | Why |
| --- | --- | --- | --- |
| `search.brave.results_per_page` | `20` | 1–20 | Brave's per-request maximum. A large `Limit` costs the fewest billable requests at the maximum page size. |
| `search.brave.max_pages` | `5` | 1–10 | Brave serves page indices 0–9 and no further, so an 11th page would be refused rather than served. |
| `search.mojeek.results_per_page` | `10` | 1–100 | The *lowest* plan cap. Mojeek rejects a `t` above the plan's cap instead of truncating it, so the only default that works everywhere is the lowest. |
| `search.mojeek.max_pages` | `5` | 1–20 | Pure cost bound: Mojeek documents no ceiling on `s`. |

Paging stops early whenever the backend says the result set is exhausted
(Brave's `more_results_available`, Mojeek's `head.return` against
`head.results`), so `max_pages` is a ceiling on what one search *can* cost,
not a target.

### Brave

```yaml
search:
  provider: brave
  brave:
    api_key: {env: BRAVE_SEARCH_API_KEY}
    country: US            # or ALL for worldwide
    safe_search: moderate  # off | moderate | strict
```

Only Brave's `web` vertical is consumed. The others (`news`, `discussions`,
`images`, `videos`) exist and could be requested, but each is a separate
billable call, and the contract's single ranked result list has no vertical to
put them in. `extra_snippets` is off by default: it is a second payload for a
snippet length the pipeline truncates anyway.

Text decorations are off unless asked for. Brave wraps query matches in
`<strong>` tags; a snippet is plain text in the dossier and a prompt in the
model, and markup inside it is noise at best and an injection surface at worst.

### Mojeek

```yaml
search:
  provider: mojeek
  mojeek:
    api_key: {env: MOJEEK_API_KEY}
    language: en           # restricts results to that language
    safe_search: false
```

Mojeek's own quickstart recommends *boosting* the language (`lb`/`lbb`) rather
than restricting it. The newsroom restricts (`lr`) instead: a boost still
returns other languages whenever the restricted set is thin, and a source list
that quietly contains pages the operator cannot read is worse than a shorter
one. `search.mojeek.restrict_language: false` restores the boost.

Mojeek reports failures **inside the response body** (`status:
"ERROR: Daily Limit Reached"`) rather than through HTTP status codes, so the
adapter reads `status` on every response. An in-body failure it cannot
recognise is treated as an *availability* failure and the chain moves on:
free text cannot be classified reliably, and the contract says an
unanticipated shape must not disable the fallback. The one exception is a
message that names a credential problem, which stops the chain — falling back
would hide a misconfiguration behind results that look fine.

### Time ranges

Both translate the contract's vocabulary into their own and **refuse** a
range they cannot express rather than dropping it:

| Contract | Brave `freshness` | Mojeek `since`/`before` |
| --- | --- | --- |
| `last_day` … `last_year` | `pd` `pw` `pm` `py` | computed absolute dates |
| `from:<date>` … `to:<date>` | `YYYY-MM-DDtoYYYY-MM-DD` | `since` / `before` |
| `2024` | `2024-01-01to2024-12-31` | `20240101` / `20250101` |

Silently widening a recency filter would return stale sources as current, which
is the one failure a newsroom cannot see in its own output.

The two are not interchangeable at the edges. `to:<date>` names an upper bound
with no lower one: Mojeek takes it (`before` alone is legal), while Brave needs
both ends of its range and **refuses** it. A run configured that way therefore
succeeds on one backend and fails on the other, which is the honest outcome —
the alternative is quietly searching from the beginning of time.

## 7. Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| `no search base URL configured` | a backend was selected but has no endpoint | set `search.base_url` or `search.scrapping_service.base_url`; the error names which |
| `"x" is not a search provider` | a typo in `search.provider` | use one of the four names; the error lists them and says which are paid |
| `search: refused (401)` | the credential is wrong or missing | check the `{env: ...}` reference names a variable that is actually set |
| Brave says the quota is exhausted | the account's monthly request budget is spent | the run warns with the used and total counts; further searches are refused until it resets |
| Mojeek says `Daily Limit Reached` | the account's daily budget is spent | the run falls back to the next backend in the chain |
| `validation_error` from the service | the newsroom asked for something the service cannot honour | `newsroom search check` prints the capabilities it reported |
| every query falls back | the primary's circuit is open | `newsroom search check --provider <name>`; a self-hosted backend also reports what it thinks is wrong |
| `no provider available` | the whole chain is down | `newsroom search check` shows which backends answered |

## 8. Testing it offline

The backend contract is proven **offline**, in three layers, so a change to
one cannot silently break the others:

| Layer | Location | Proves |
| --- | --- | --- |
| Backend contract | `internal/searchtest/contract_test.go` | the real adapter reads a service that speaks the documented wire format |
| Fake fidelity | `internal/searchtest/searchtest_test.go` | the fake itself has not drifted from the contract |
| End to end | `tests/e2e_v010_search_test.go` | configuration selects the backend, a run survives its loss, and a billable backend is selected, falls back on an exhausted quota, and stops on a refused credential |

`internal/searchtest` is an HTTP fake of the scrapping-service search API.
It speaks the **wire contract** rather than implementing the `search.Provider`
interface, on purpose: a fake that implements the interface would prove
nothing about the adapter, which is the part that drifts. Pointing the real
adapter at the fake exercises JSON decoding, error classification, capability
reduction and provenance exactly as production does.

The fake models the scenarios a newsroom must survive — success, cache hit,
stale cache, request refusal, rate limiting and outage — and records every
request it served, including whether the caller presented the credential.

The paid backends are faked the same way, at the same boundary: the E2E suite
serves Brave's documented wire shape from a test server and records both the
queries and the `X-Subscription-Token` values it received. That is what lets
the two cost-critical claims be tested without an account — that a configured
paid backend is the one a run actually calls, and that an exhausted quota is
read as an availability failure so the chain moves to a free backend instead of
failing the run. A rejected credential is deliberately *not* treated that way,
and the same fake proves it: falling back would hide a misconfiguration behind
results that look fine.

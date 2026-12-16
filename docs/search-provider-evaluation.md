# Search provider evaluation — v0.10

Status: Evaluation (issue #190)
Updated: 2026-12-16
Decision: implement **Brave Search API** and **Mojeek** as direct providers;
reject Google Programmable Search, DuckDuckGo-direct, Marginalia and YaCy;
defer Tavily, Serper and Kagi.

Issue #190 asks which search services are worth supporting *directly* behind
`search.Provider`, given that scrapping-service already wraps several
backends. This document is the answer: the bar a candidate has to clear, what
the scrapping-service already covers, an evaluation of every named candidate,
and a ranked recommendation with effort and open questions.

The operator-facing guide to the providers that exist today is
[`search-providers.md`](search-providers.md). The contract itself is
[`contracts-v0.8.md`](contracts-v0.8.md) and `internal/search/search.go`.

> Every factual claim about a vendor below was checked against that vendor's
> own documentation on 2026-12-16. Where a vendor does not publish something,
> the document says so rather than guessing — see
> [Open questions](#8-open-questions).

## 1. The bar a candidate has to clear

A new provider is not "an HTTP client with an API key". It has to satisfy
contracts the newsroom already relies on, and a candidate that cannot meet one
of them is more expensive than it looks.

### 1.1 The request contract

`search.Request` carries exactly four fields:

| Field | Type | Notes |
| --- | --- | --- |
| `Query` | `string` | required; empty query is a `*search.ValidationError` |
| `Language` | `string` | RFC 5646 tag (`en`, `es`, `pt-BR`) |
| `TimeRange` | `string` | provider-neutral: `last_day`, `2024-01-01..2024-12-31`, `2024` |
| `Limit` | `int` | default `search.DefaultLimit` (10) |

**There is no vertical and no page number.** Anything that can only search
*news* rather than *web* cannot express that through the current contract;
it would need a contract change, which is a much larger conversation than
adding one adapter.

### 1.2 The result contract

`search.SearchResult` is what downstream stages actually consume:

| Field | Required | How a vendor must supply it |
| --- | --- | --- |
| `ID` | yes | any stable identifier; the existing adapters use the URL |
| `URL` | yes | the discovered URL |
| `Title` | optional (`*string`) | headline |
| `Snippet` | optional (`*string`) | excerpt |
| `ProviderName` | yes | written by the adapter, never taken from the wire |
| `Rank` | yes | 1-indexed position |
| `PublishedAt` | optional (`*time.Time`) | only when the vendor states a publication date |
| `SourceDomain` | yes | derived from `URL` by the adapter |

A vendor that cannot supply a publication date is not disqualified — the
newsroom re-derives dates during extraction — but a vendor that *can* is
strictly better, because it gives the research stage a freshness signal before
it spends a fetch on a page.

### 1.3 The failure contract

`internal/search/failure.go` classifies every error into a
`search.Failure`:

- `FailureRequest` — the query was wrong; retrying will not help.
- `FailureUnavailable` — the backend is down, rate-limited or out of credit;
  the fallback chain (#186) may move to the next backend.
- `FailureAbandoned` — the caller went away.

Only errors implementing the opt-in `search.Unavailable` interface let the
chain advance. **A provider that reports outages as HTTP 200 with an error
string in the body will silently trap the chain**: the newsroom will treat a
dead backend as a backend that found nothing. This is a real, disqualifying
property, and it is the single most common way a "simple" adapter turns out
not to be simple.

### 1.4 The rest

- **Capability negotiation.** `search.Diagnostician` backs
  `newsroom search check` (#188). A provider should be able to answer "what
  can you do, and are you reachable" without burning a query.
- **Provenance.** Whatever the backend reports must be translated into the
  contract keys in `internal/search/provenance.go` at the adapter boundary
  (#189 caught an adapter that leaked wire names instead).
- **Offline testability.** Every provider is tested against a fake at the HTTP
  boundary (`internal/searchtest`), never against a mock `search.Provider`. A
  candidate with no stable, documented wire format cannot be tested this way.

## 2. What the scrapping-service already covers

Direct support is only worth it where it adds something. The scrapping-service
registers four search providers (`app/search/providers/__init__.py`):

| Provider | What it reaches | Cost | Status |
| --- | --- | --- | --- |
| `searxng` | a self-hosted SearXNG instance | free (self-hosted) | enabled |
| `camofox` | real Google through the Camofox browser | free (self-hosted browser) | enabled when the `camofox` section is on |
| `4get` | a self-hosted 4get instance | free (self-hosted) | **disabled by default** — its terms forbid non-human automated traffic, so public instances must not receive production traffic |
| `ddgs` | DuckDuckGo through the `ddgs` library | free | registered; reports `available=false` if the optional dependency is missing |

Their request contract is *richer* than the newsroom's: verticals
(`web`, `news`, `images`, `videos`, `social`, `it`, `science`, `maps`,
`music`, `files`), `time_range` (`day`/`week`/`month`/`year`), `safe_search`,
`page` (1–100), `limit`, and results carrying `published_at` and `score`.

So: **the newsroom does not need a Go adapter for anything the scrapping
service can already reach.** What it does not have is a backend with an SLA —
every provider above is something the operator runs, and when the operator's
SearXNG or Camofox instance is down, the fallback chain has nowhere to go.
That gap is what a paid, first-party API fills.

## 3. Brave Search API

Independent index, commercial API, the only candidate with a standing free
allowance.

| Property | Value |
| --- | --- |
| API shape | commercial REST API; Web search returns URLs, snippets, text, news, images and LLM context |
| Authentication | API key |
| Free tier | **$5 credit per month, prepaid balance** |
| Cost | **$5.00 per 1,000 requests** for Web search |
| Rate limit | **50 requests/second** capacity for Web search |
| Other endpoints | Answers ($4.00/1k queries + $5.00/1M tokens, 2 req/s); Autosuggest and Spellcheck ($5.00/10k requests, 100 req/s) |
| Enterprise | bespoke plans with zero-data-retention, NDAs and invoicing |
| Self-hostable | no |
| Terms constraints | commercial self-index; no reseller grey area |
| Privacy | commercial operator; ZDR only on an enterprise plan |

### Mapping

| `search.Request` | Brave |
| --- | --- |
| `Query` | the search query parameter |
| `Language` | market/language region parameter |
| `TimeRange` | freshness parameter on the web endpoint |
| `Limit` | results-per-page parameter |

| `search.SearchResult` | Brave |
| --- | --- |
| `ID`, `URL` | result URL |
| `Title`, `Snippet` | title and snippet/description; Brave also returns page text |
| `PublishedAt` | present on news results |
| `Rank` | result position |

### Verdict

**Accept — implement first.** It is the only candidate that combines a free
allowance, a published rate limit, an independent index and a news vertical.
The free $5/month is $5,000 of web search at the published rate; a newsroom
run of a few dozen queries a day never leaves the free tier.

## 4. Mojeek

Independent UK index sold as a compliance-first API.

| Property | Value |
| --- | --- |
| API shape | `GET https://api.mojeek.com/search`, `fmt=json` (XML is the default) |
| Authentication | `api_key` **query parameter** — not a header |
| Free tier | none published |
| Cost | Startup **£2 / 1,000 requests** (5 QPS, 100,000/day, ≤10 results per request); Business **£3 / 1,000** (10 QPS, 400,000/day, ≤40); Enterprise custom (≤100) |
| Rate limit | 5 or 10 requests/second by plan, plus a daily cap |
| Verticals | Web, Images, News, Substack |
| Self-hostable | no |
| Privacy | 90-day retention, ZDR on request, **zero sub-processors**, EU data-sovereignty, DPA guaranteed |
| Terms constraints | PAYG, no minimum commitment, no automatic payments |

### Request parameters that matter here

| Parameter | Meaning |
| --- | --- |
| `q`, `qm` | query, and words to exclude |
| `s`, `t` | start position, results per page (`t` capped by plan) |
| `since`, `before` | `day`, `month`, `year` or `YYYYMMDD` |
| `datewr` | `100` ranks by date |
| `lb`/`lbb`, `rb`/`rbb` | language and region **boost** with a strength |
| `lr`, `reg` | hard language restriction; region restriction (UK/DE/FR/EU only) |
| `site`, `fi`, `fe` | domain restriction and include/exclude lists |
| `safe` | safe search on/off |
| `tlen`, `dlen` | title and snippet length |

### Result object

`url`, `title`, `desc`, `size`, `timestamp`/`date`, **`pdate`** (published
date, Unix), `cdatetimestamp`/`cdate`, `mres`, `score`, `cfs` (experimental
relevance confidence 0–5), `image`. The `head` block carries `timer`,
`return`, `exact` and `results` (total count).

### Mapping

| `search.Request` | Mojeek |
| --- | --- |
| `Query` | `q` |
| `Language` | `lb`+`lbb` boost, or `lr` for a hard restriction |
| `TimeRange` | `since`/`before`; `last_day`→`since=day`, `last_week` has no direct equivalent (see open questions) |
| `Limit` | `t`, capped by plan |

| `search.SearchResult` | Mojeek |
| --- | --- |
| `ID`, `URL` | `url` |
| `Title`, `Snippet` | `title`, `desc` |
| `PublishedAt` | `pdate` (Unix) |
| `Rank` | array position |

### Verdict

**Accept — implement second.** It is the cheapest paid candidate, the only
one with European data sovereignty and zero sub-processors, and it is a
*genuinely different index*, which is exactly what a fallback chain wants:
when SearXNG's aggregate is empty or down, Mojeek can still answer.

Two costs to accept: the credential travels in a **query string** (so it must
never be logged, and the existing `search check` health probe, which fetches
`/health` without the credential, has no Mojeek equivalent), and **errors are
reported in the response body** — `status` is `OK` or `ERROR: <message>`,
with no documented HTTP status codes. An adapter that only looks at the HTTP
status would classify `ERROR: Daily Limit Reached` as success-with-zero-
results and freeze the fallback chain. That mapping is the core of the
adapter and must be tested.

## 5. Tavily

A retrieval API built for LLM applications.

| Property | Value |
| --- | --- |
| API shape | `POST /search`; response `{query, answer, images, results[], response_time, auto_parameters}` |
| Authentication | API key |
| Free tier | **Researcher: 1,000 API credits/month, no card required**; 100k free credits for startups; free for students |
| Cost | Pay As You Go **$0.008/credit**; Project **$30/month → 4,000 credits**; Enterprise custom |
| Rate limit | requests/minute by plan: Researcher **100**, PAYGO-enabled 1,000, Project/Bootstrap/Startup 1,000, Growth 1,500, Scale 1,500. Endpoint caps: `/crawl` 100, `/map` 100, `/research` 20. Usage endpoint 10 requests/10 minutes. **429 honours `Retry-After`** |
| Errors | 200/400/401/422/429/432/433/434/500 |
| Self-hostable | no |

### Result object

`results[]` carries `title`, `url`, `content`, `score`, `raw_content`,
`published_date`, `favicon`, `images`, `id`. There is also a top-level
`answer`.

### Mapping

| `search.Request` | Tavily |
| --- | --- |
| `Query` | `query` |
| `Language` | not a first-class parameter |
| `TimeRange` | not a first-class parameter (`auto_parameters` reflects what the service inferred) |
| `Limit` | results-per-call parameter |

| `search.SearchResult` | Tavily |
| --- | --- |
| `ID` | `id` (a real identifier, better than the URL) |
| `URL`, `Title`, `Snippet` | `url`, `title`, `content` |
| `PublishedAt` | `published_date` |
| `Rank` | array position |

### Verdict

**Defer.** Two problems. First, `Language` and `TimeRange` are not
first-class, so the adapter would have to refuse requests the contract allows
— the same "refusal is not an outage" path the scrapping-service adapter
already implements, but permanently exercised. Second, `raw_content` and
`answer` duplicate the fetch/extract stage the newsroom already owns, so the
newsroom would pay twice for work it does itself.

Revisit if the newsroom wants an LLM-ranked source and accepts that a
time-filtered query is not expressible.

## 6. Serper

Google results as a JSON API.

| Property | Value |
| --- | --- |
| API shape | commercial SERP API; endpoints for Search, Images, News, Maps, Places, Videos, Shopping, Scholar, Patents, Autocomplete |
| Authentication | API key |
| Free tier | **2,500 free queries, no credit card** |
| Cost | $50 → 50k credits (**$1.00/1k**); $375 → 500k ($0.75/1k); $1,250 → 2.5M ($0.50/1k); $3,750 → 12.5M ($0.30/1k) |
| Rate limit | not published |
| Self-hostable | no |

The public site's playground shows the response shape: a `knowledgeGraph`
block and an `organic[]` array whose entries carry `title`, `link`, `snippet`,
`position`, `sitelinks[]` and `attributes`. A separate News endpoint exists.

### Verdict

**Defer.** Google is already reachable through the scrapping-service's
`camofox` provider at no marginal cost, so Serper would be a paid duplicate
of a backend the newsroom already has. It is also the only candidate with
**no public API reference**: `serper.dev/api-docs` returns 404, there is no
sitemap, and the parameter reference lives behind an account. An adapter that
cannot be written against published documentation cannot be tested offline
against `internal/searchtest` either, because the fake would be a guess.

If the newsroom ever wants Google results with a hard SLA, this is the shape
to buy — but not before the reference is public.

## 7. Kagi API

Premium search with an unusually good API.

| Property | Value |
| --- | --- |
| API shape | `POST https://kagi.com/api/v1/search`; OpenAPI spec published under Apache-2.0; official Go, Python, TypeScript and Rust clients; hosted MCP server |
| Authentication | `Authorization: Bearer <key>` |
| Free tier | none published |
| Cost | Search **$12 / 1,000 requests**; Extract $4 / 1,000 pages; invoiced every 30 days or at $100 of usage; Enterprise for volume discounts, custom rate limits and SLAs |
| Rate limit | custom on Enterprise only |
| Self-hostable | no |
| Terms constraints | governed by the Kagi API Terms of Service |
| Traceability | request trace IDs in `meta.trace` and the `X-Kagi-Trace` response header |

### Request body

`query`, `workflow` (`search`, `images`, `videos`, `news`, `podcasts`),
`format` (`json`, or experimental `markdown`), `lens_id`, `lens` (inline),
`timeout`, `page` (1–10), `limit` (1–1024), `filters`, `extract`,
`personalizations`.

### Result object

`searchResult`: `url`, `title`, `snippet`, **`time`**, `image`, `props`.

### Verdict

**Defer.** The best-mapped candidate of the whole list — `time` is a
publication date, `limit` reaches 1024, and there is a published OpenAPI spec
with an official Go client. It is also the most expensive by an order of
magnitude ($12/1k against Brave's $5/1k with a free allowance and Mojeek's
£2/1k) and has no free tier, so it cannot be evaluated without paying.

Revisit if the newsroom already subscribes to Kagi, or if Brave and Mojeek
both prove too thin for a topic.

## 8. Google Programmable Search (Custom Search JSON API)

| Property | Value |
| --- | --- |
| Status | **Closed to new customers.** Existing customers have until **1 January 2027** to transition |
| Recommended replacements | Vertex AI Search (up to 50 domains), or a full-web-search solution Google asks interested parties to contact it about |
| Pricing (existing customers only) | 100 queries/day free, then $5 per 1,000 up to 10,000/day |
| Prerequisites | a configured Programmable Search Engine (search engine ID) plus an API key |
| Data format | JSON, following the OpenSearch 1.1 specification |

### Verdict

**Reject.** The newsroom cannot become a customer, and anything built on it
stops working on 1 January 2027. Building an adapter against a documented
sunset date would be actively harmful.

## 9. DuckDuckGo

| Property | Value |
| --- | --- |
| Official API | **none.** `duckduckgo.com/api` is not a product page — it redirects into an ordinary search |
| What exists | `html.duckduckgo.com/html/?q=…`, which serves an HTML results page |
| Contract | none. No documented request parameters, no documented response, no status codes, no rate limit, no SLA |
| Self-hostable | no |

### Why scraping it is fragile

An adapter would have to parse an HTML page that DuckDuckGo does not promise
to keep stable, with no auth, no versioning and no notice channel. The failure
modes are the worst kind:

- **Silent breakage.** A markup change produces zero results, not an error.
  The newsroom would report "nothing found about this topic" while the real
  cause is a `<div>` rename. That is indistinguishable from a genuine
  negative result, and the research stage would publish a dossier built on
  the absence.
- **Blocking.** Unauthenticated HTML scraping at any volume invites a CAPTCHA
  or an IP block, which presents as a transport failure and trips the circuit
  breaker for no reason the operator can see.
- **No offline test.** `internal/searchtest` fakes a *contract*. There is no
  contract to fake here; the fake would encode one developer's reading of one
  day's markup, and every test built on it would be a lie.

And it is already covered: the scrapping-service's `ddgs` provider reaches
DuckDuckGo through a maintained library, behind the service's own contract,
with capabilities reported explicitly.

### Verdict

**Reject.** No API, fragile to scrape, already available contractually.

## 10. Marginalia

| Property | Value |
| --- | --- |
| Software | open source (AGPL), self-hostable internet search engine with an integrated crawler |
| Public documentation | covers hardware, installation, configuration, crawling, data layout and operations |
| Published API | **none.** The documentation tree has no API section |
| Cost | free software; the operator pays for the crawl and the hardware |

### Verdict

**Reject.** There is no published search API to implement against. Running
Marginalia means operating an AGPL crawler and index and then reverse-
engineering its internal endpoint — a project in its own right, with no
guarantee the endpoint stays put between releases.

The interesting idea (an index that is not anybody's ad business) is already
available to the newsroom through a self-hosted SearXNG, which the newsroom
supports natively.

## 11. YaCy

| Property | Value |
| --- | --- |
| Software | free software search server: local, organisation portal, or decentralised peer-to-peer index |
| Privacy | no personalised data, no phoning home, GDPR-oriented |
| Cost | free software; consulting available from the brand owner |
| Self-hostable | yes — it *is* self-hosting |

### Verdict

**Reject as a provider.** YaCy is a search *platform*, not a data source.
Coverage and freshness come from the operator's own crawl, so a YaCy-backed
provider would answer well for whatever it has crawled and return nothing for
an article published this morning. For a newsroom whose whole job is finding
what was published recently, that is the wrong trade.

The newsroom already supports the self-hosted pattern through SearXNG, which
aggregates live upstream engines instead of requiring a crawl of its own.

## 12. Ranked recommendation

| # | Candidate | Decision | Why |
| --- | --- | --- | --- |
| 1 | **Brave Search API** | **Implement** | free monthly allowance, published 50 req/s, independent index, news vertical, no reseller grey area |
| 2 | **Mojeek** | **Implement** | cheapest paid candidate, `pdate` publication dates, EU sovereignty and zero sub-processors, a genuinely different index for the fallback chain |
| 3 | Tavily | Defer | no first-class language or time-range filter; `raw_content` duplicates the fetch stage |
| 4 | Kagi API | Defer | best contract mapping, but $12/1k and no free tier to evaluate it with |
| 5 | Serper | Defer | paid duplicate of the Camofox/Google path; no public API reference to implement or test against |
| 6 | Google Programmable Search | **Reject** | closed to new customers, sunsets 1 January 2027 |
| 7 | DuckDuckGo direct | **Reject** | no API; HTML scraping fails silently; already covered by scrapping-service `ddgs` |
| 8 | Marginalia | **Reject** | no published API contract |
| 9 | YaCy | **Reject** | a platform, not a source; freshness depends on the operator's crawl |

The two accepted candidates are complementary rather than redundant: Brave is
the broad, fast, free-at-our-volume default; Mojeek is the small independent
index that can still answer when an aggregate is empty. Neither duplicates
anything the scrapping-service reaches, because everything it reaches is
something the operator hosts.

### What a provider addition costs

Both accepted candidates follow the `scrappingservice` adapter template, so
the work per provider is:

1. `internal/search/<name>/config.go` — base URL, credential, timeout, with
   defaults and validation matching the existing adapters.
2. `internal/search/<name>/client.go` — request building, response decoding,
   and the translation of wire vocabulary into `search.Provenance*` keys.
3. `internal/search/<name>/errors.go` — mapping the vendor's error vocabulary
   onto `search.Classify`/`search.Unavailable`. For Mojeek this is the
   interesting part, because outages arrive as `status: ERROR: …` in a 200.
4. `internal/search/<name>/timerange.go` — `last_day`/`last_week`/… → the
   vendor's filter, refusing anything untranslatable rather than guessing.
5. `internal/search/<name>/diagnostics.go` — a `search.Diagnostician` so
   `newsroom search check` can report it.
6. Registration in `internal/search/factory` and `search.ProviderNames()`.
7. Fake scenarios in `internal/searchtest` and an E2E scenario in
   `tests/e2e_v010_search_test.go`.

Roughly 400 lines of adapter plus tests each. Neither change touches the
contract, the fallback chain or the provenance vocabulary.

## 13. Open questions

1. **Mojeek has no `last_week`.** Its `since` accepts `day`, `month`, `year`
   or an explicit `YYYYMMDD`. Either the adapter refuses `last_week` (the
   scrapping-service's rule: refusal is not an outage) or it derives a date
   from today and sends `since=YYYYMMDD`. The second is more useful and
   slightly less honest; decide before implementing.
2. **Mojeek's credential is a query parameter.** Confirm the newsroom's log
   scrubbing removes query strings from recorded URLs, or the API key ends up
   in `state/` and in run artifacts.
3. **Brave's free allowance is a prepaid balance, not a quota.** If a run
   exhausts it mid-chain, does the newsroom want the chain to advance (treat
   it as unavailable) or the run to fail loudly? The first hides a billing
   problem; the second stops research over $5.
4. **Nobody publishes a newsroom-shaped rate limit.** Brave gives 50 req/s,
   Mojeek 5–10 req/s with a daily cap. The newsroom's chain issues queries
   sequentially, so this is unlikely to bind — but the daily cap means a
   long-running batch job can exhaust a day of Mojeek and leave the chain
   dead until midnight.
5. **Should a paid provider be in the default chain?** Adding Brave to
   `search.providers` by default would spend the operator's money without
   them asking. The safe default is opt-in.
6. **Kagi's `time` field and Tavily's `published_date` are unverified as
   *publication* dates** — both vendors document them as result metadata
   without stating the semantics. If either is ever implemented, confirm
   before mapping it to `PublishedAt`.

## 14. Follow-up issues

- Brave Search API provider — the accepted first implementation.
- Mojeek provider — the accepted second implementation.

Both are tracked as separate issues so neither blocks the other, and both
carry the open questions above that must be answered before merge.

## 15. Sources

All consulted 2026-12-16 through the project's research browser.

- Brave Search API — <https://brave.com/search/api/>
- Tavily — <https://docs.tavily.com/> and <https://www.tavily.com/pricing>
- Serper — <https://serper.dev/>
- Kagi — <https://help.kagi.com/kagi/api/search.html>,
  <https://kagi.com/api/docs>, <https://kagi.com/api/pricing>
- Mojeek — <https://www.mojeek.com/services/search/web-search-api/>,
  <https://docs.mojeek.com/>
- Marginalia — <https://docs.marginalia.nu/>
- Google Custom Search JSON API — <https://developers.google.com/custom-search/v1/overview>
- DuckDuckGo — <https://duckduckgo.com/> and <https://html.duckduckgo.com/>
- YaCy — <https://www.yacy.net/>
- scrapping-service search providers — `app/search/providers/` in the
  scrapping-service repository
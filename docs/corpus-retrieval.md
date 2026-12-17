# Retrieval over the imported corpus

Issue #249. How a run reads material the newsroom already imported, cites it,
and is stopped when it cites something it never had.

`imported-sources.md` (#248) covers getting a corpus *in*. This document covers
getting it back out: the recipe switch that turns retrieval on, the bounds it
can be given, what a retrieved passage looks like once it reaches the writer,
and the citation check that runs over the result.

---

## 1. The shape of it

```
recipe.retrieval            what to read, and how much
      │  resolved once, at plan time
      ▼
corpus.Query                origin + publication window + top_k + relevance floor
      │  archived in the manifest as run.retrieval
      ▼
archive.Store.ListImported  the documents that match the bounds (a store query)
      │  their stable IDs become RetrievalQuery.DocumentIDs
      ▼
retrieval.Retriever         embeds the topic, ranks only those documents
      │  optional reranker
      ▼
archiverev.Client           one types.Document per retrieved passage
      ▼
researcher dossier          the passage is a citable source
      ▼
factcheck.CheckCitations    every cited source must be one the run was given
```

Every arrow is a decision that is recorded somewhere you can read afterwards.

---

## 2. Turning it on

Retrieval is **off by default**, and it is a *recipe* decision rather than a
configuration one — because it changes what the writer is shown, and a run that
was not written as a recipe should not start reading the corpus on its own. A
standard `newsroom run` never retrieves.

```yaml
# recipes/daily-dolphins.yaml
id: daily-dolphins
title: Daily dolphins
schema: 0.6.0

retrieval:
  mode: corpus              # off | corpus  (default: off)
  origin: phins-news-bot    # which collection to read
  from: "{day}"             # a template over the recipe's inputs
  to: "{day}"
  top_k: 6                  # passages, not articles
  min_score: 0.35           # cosine floor; omit for "no floor"
```

The mode is an allowlist: `off`, `corpus`, or absent. Anything else — `web`,
`hybrid`, a typo — is **refused at load**, not downgraded. A recipe that asks
for a mode the engine does not implement and then reads nothing produces an
article that looks corpus-backed and is not.

A `mode: off` spec that also carries `origin`, `from`, `to`, `top_k` or
`min_score` is refused too. Those bounds would be silently ignored, and a
newsroom reading the YAML would believe its corpus was being scoped.

### What each field means

| Field | Meaning |
| --- | --- |
| `mode` | `off` (default) or `corpus`. Anything else is an error. |
| `origin` | The collection name an import was filed under. Empty means every origin in the archive. |
| `from` / `to` | Publication window, rendered from the recipe's inputs. |
| `top_k` | How many **passages** to retrieve. `0` means the default. |
| `min_score` | Cosine similarity floor. Omitting it means "no floor", which is *not* the same as `0`. |

`from` and `to` are templates over the recipe's resolved inputs — `{day}`,
`{team}`, anything the recipe declares. They are rendered **once, at plan
time**, and the rendered result is what is archived. A placeholder that survives
rendering (`{season}` when the recipe has no `season` input) is an error rather
than a query against the literal string `"{season}"`.

A bare date on the upper bound means **the whole day**, exactly as it does in a
`--material-ref`: `to: "2026-12-15"` becomes `2026-12-15T23:59:59.999999999Z`.
Reading it as midnight would drop every article published after 00:00 — which
is nearly all of them. That rule has one implementation
(`sourceimport.MaterialSelection.EffectiveTo`) and both paths go through it.

---

## 3. What the archive actually does

The narrowing happens **before** the ranking, and it happens as a store query:

```go
docs, err := r.store.ListImported(ctx, q.Filter())   // origin + window, no LIMIT
ids   := documentIDs(docs)                          // their stable IDs
res   := r.retriever.Retrieve(ctx, archive.RetrievalQuery{DocumentIDs: ids, ...})
```

Filtering *after* the ranking would be a different and much worse thing. Ask
for eight passages from a day that has thirty articles and a keyword-ish
similarity, and post-filtering turns "eight passages from that day" into
"whatever three of the thirty happened to survive" — or into nothing at all.
The narrowing is handed to the retriever as a set of document IDs, so the top-k
is taken from the candidate set the bounds produced.

`Filter()` passes `Limit: 0`. Capping *documents* at `top_k` would mean a query
for eight passages from a day with thirty articles could only ever see eight
articles, and might see none that mention the topic at all. The bound belongs to
the passages.

### The relevance floor belongs to the query

`retrieval.Config.MinRelevanceScore` is the retriever's own default (`-1.0`,
i.e. no floor). A recipe's `min_score` overrides it **per query**, which is why
the flag is `MinScoreSet bool` alongside `MinScore float64`: "no floor" and "a
floor of zero" are different instructions and the zero value cannot tell them
apart.

---

## 4. What a retrieved passage becomes

One retrieved passage becomes **one `types.Document`**. Not one per article:
the unit the writer quotes and the unit a citation names is the passage.

Real marshalled output, produced by running the code rather than written from
memory:

```json
{
  "source_id": "arch:a1b2c3d4e5f60708:chunk:3:820",
  "document_type": "archive",
  "canonical_url": "https://phins.example/dolphins-2026-12-15",
  "title": "Dolphins 26-9 Raiders",
  "plain_text": "Denver closed the season 26-9 over Las Vegas.",
  "published_at": "2026-12-15T21:04:00Z",
  "retrieved_at": "2026-12-17T10:00:00Z",
  "extraction_metadata": {
    "chunk_stable_id": "arch:a1b2c3d4e5f60708:chunk:3:820",
    "corpus_origin": "phins-news-bot",
    "corpus_relevance": "0.8123",
    "document_stable_id": "arch:a1b2c3d4e5f60708",
    "source": "corpus"
  }
}
```

The `source_id` **is the chunk ID**. That is the smallest thing a review can
still check: given a chunk ID you can open the archive and read the exact
passage the writer was shown. An article-level ID would make the citation
unfalsifiable — "yes, that article exists" is not the same claim as "that
sentence is in it".

The corpus path **replaces** the keyword archive search rather than supplementing
it. A run that reads a corpus is not also running a keyword scan over the same
store; two retrievals over one archive would disagree about what the run saw.

A passage with no text is dropped, twice — once when the hit is built and once
when the document is. A passage the writer reads with leading whitespace still
has it in the artifact, and a passage with none is an empty citation.

Passages are ordered best-score-first, ties broken by chunk ID ascending. The
tie-break is not decoration: a corpus with identical embeddings produces
identical scores, and without a tie-break the same query would return the same
passages in a different order on every run.

---

## 5. The manifest record

The resolved query is recorded once, at plan time, as `run.retrieval`:

```
mode=corpus,origin=phins-news-bot,from=2026-12-15T00:00:00Z,to=2026-12-15T23:59:59Z,top_k=6,min_score=0.35
```

With no bounds and no floor:

```
mode=corpus,top_k=8
```

With retrieval off, the setting is not recorded at all — a run that did not read
the corpus does not carry an empty section that looks like one that did.

It carries **no credential**: an origin is a service name, a date is a date, a
top-k is a number. There is nothing in it to leak.

The research index records which chunks came from the archive, separately from
the sources the researcher was allowed to cite:

```json
{
  "documents": 1,
  "from_archive": 1,
  "claim_ids": ["claim-1"],
  "source_ids": ["arch:a1b2c3d4e5f60708:chunk:3:820"],
  "retrieved_chunks": ["arch:a1b2c3d4e5f60708:chunk:3:820"]
}
```

Two lists, because they answer two questions. `source_ids` is everything the
researcher could cite; `retrieved_chunks` is which of those came out of the
archive. A run that retrieved nothing says so, rather than looking like a run
whose record was truncated.

---

## 6. The citation check

`factcheck.CheckCitations` asks one question: **is every source a claim cites
one the run was given?**

It matters most here. A retrieved passage carries a chunk identifier, and a
model that invents one produces a citation that looks exactly like a real one —
same shape, same `arch:` prefix, same `:chunk:` shape, different passage. No
amount of prose matching catches that, because the prose can be perfectly
consistent with a source nobody ever read.

Real output from the fact-check artifact, with `claim-1` citing a chunk the run
never retrieved:

```json
{
  "checked_at": "2026-12-17T14:48:55.389379Z",
  "total_units": 2,
  "findings": [
    {
      "check": "names",
      "field": "body",
      "post": -1,
      "span": "Las Vegas",
      "message": "Las Vegas does not appear in any source"
    }
  ],
  "citations": [
    {
      "claim_id": "claim-1",
      "source_id": "arch:a1b2c3d4e5f60708:chunk:9:999",
      "statement": "Denver closed the season 26-9 over Las Vegas.",
      "message": "claim \"claim-1\" cites source \"arch:a1b2c3d4e5f60708:chunk:9:999\", which the run was not given; a claim cannot cite a passage the writer never saw"
    }
  ],
  "citations_checked": true,
  "clean": false
}
```

`citations` is its own array, not a `Finding`. A `Finding` is about a part of
the article — a field, a post, a span of text — and a citation is about a
claim. Forcing one into the other would put a claim ID in a post index and lose
the only thing a reviewer needs.

### Degraded, not vacuous

When the run has no source record at all, the check does not run, and
`citations_checked` is `false`. Reporting every claim as uncited in that case
would be noise, and a green check that checked nothing is worse than a visible
absence. The gate degrades and says so.

A citation is **not** allowed to be a source the model decided to name. A
dossier that declares a source the run never had is a dossier that has been
edited by the thing being audited.

### The gate

A bad citation fails the run under the same policy a bad number does: the
recipe's blueprint missing-policy (`warn` or `fail`). The failure condition is
`findings and citations are both empty`, OR the policy is not `fail` — so a
clean prose check with a fabricated citation still fails. The report is already
on disk when the run fails, so the failure is inspectable.

---

## 7. Tuning a recurring recipe

For a nightly recipe the useful knobs are, in order of how much they change the
result:

1. **`origin`** — the collection. This is the one that decides what *could* be
   read. Two collections merged into one origin cannot be told apart by
   retrieval, so file them separately at import time.
2. **`from`/`to`** — the window. A daily recipe wants `from: "{day}"` and
   `to: "{day}"`. A weekly roundup wants a seven-day window; remember the upper
   bound is inclusive to the end of the day, so `to: "{week_end}"` covers that
   day.
3. **`top_k`** — how much of the prompt the corpus gets. Start at the default
   and raise it only when the writer is demonstrably missing material it had.
4. **`min_score`** — how much junk is allowed in. Raise it when the article is
   drifting off-topic; lower it when the writer says it had nothing to work
   with. This is the knob to touch when the corpus is large and heterogeneous.

`embedding` and `rerank` in the operator config are shared by retrieval:

```yaml
embedding:
  base_url: http://localhost:8000/v1
  model: nomic-embed-text
  api_key:
    env: EMBEDDING_API_KEY

rerank:
  enabled: false
```

**A reranker is a second network call.** It is only installed when the operator
enabled `rerank.enabled`, and a reranker that cannot be built is dropped rather
than failing the run — a run that still has a first-stage ranking is better than
a run that has none. `Result.Reranked` records which actually happened, so a
review can tell a reranked result from an unreranked one that looks the same.

An endpoint with no embedding configuration means **no embedder**, and
retrieval over a corpus with no embedder is a refusal, not a keyword search.

---

## 8. The ceilings

Every number below is a bound the code enforces, and each is refused with an
error naming the field.

| Ceiling | Value | Enforced by |
| --- | --- | --- |
| Default top-k | `8` | `corpus.DefaultTopK` |
| Maximum top-k | `50` | `corpus.MaxTopK`, `recipes.RetrievalMaxTopK` |
| Maximum query length | `4096` bytes | `corpus.MaxQueryBytes` |
| Maximum origin length | `128` bytes | `corpus.MaxOriginLen` |
| Relevance floor range | `[-1, 1]` | `corpus.MinMinScore` / `MaxMinScore` |
| Maximum recipe bound template | `64` characters | `recipes.MaxRetrievalTemplate` |
| Maximum passages per run | `archive.top_k` (default `5`) | `archiverev.Config.MaxArchivedSources` |
| Maximum chunks per run | `20` | `archiverev.Config.MaxArchivedChunks` |
| Maximum passage size in a run | `2000` bytes | `archiverev.Config.MaxChunkSize` |

Why each one exists:

- **Top-k is a prompt-budget bound, not a quality knob.** Over the ceiling the
  retrieved text crowds out the topic, the recipe and the live sources, and the
  writer quietly stops writing about anything. `50` is generous enough that no
  real recipe needs more and small enough that the ceiling means something.
- **The query length** bounds what gets embedded. An unbounded topic would let a
  recipe make the embedding call arbitrarily expensive.
- **The origin length** bounds a column the store compares as text.
- **The floor range** is cosine similarity. Outside `[-1, 1]` nothing can ever
  pass it, or everything passes it, and neither is a decision anyone made.
- **The template length** is a reference-length bound: the bounds are rendered
  into a material reference and read back by splitting on commas, so an
  unbounded template could write something the parser cannot read back.
- **The run budgets** are the same ones the keyword path honours, and they are
  ceilings on top of `top_k`, not a replacement for it: `top_k` is what the
  recipe asks for, `max_archived_chunks` is what a run is allowed to be handed.
  A corpus retrieval is not a way to smuggle an unbounded amount of text into a
  prompt. Only the first is configurable today (`archive.top_k`); the other two
  are the reader's own defaults.

The recipe's own bounds are checked at load, before a run exists:

Real messages, produced by running the validator:

```
invalid recipe: retrieval.top_k: must be 0..50 (0 = engine default), got 51
invalid recipe: retrieval.min_score: must be in [-1, 1], got 1.5
invalid recipe: retrieval.origin: exceeds 64 characters
invalid recipe: retrieval.mode: must be one of off|corpus, got "web-search"
invalid recipe: retrieval: mode "off" ignores origin/from/to/top_k/min_score; set mode to "corpus" to use them
```

The scope (bounds, window, origin) is validated at **plan time**, separately
from the query text — because the scope is known before there is a run to ask a
question of, and a bound the engine cannot honour must be refused then rather
than after the snapshot has been written. The topic arrives later, from the run.

---

## 9. Requirements the retrieval imposes

A recipe with `mode: corpus` needs an archive. If `archive.db_path` is not
configured, the run is refused at the top of service construction, before any
optional service is built:

```
retrieval mode "corpus" was requested but no archive is configured (archive.db_path)
```

This is checked first on purpose. Otherwise the error would depend on which
optional service happened to be constructed before it, and a newsroom would get
an LLM error for a configuration problem.

The corpus reader owns its own archive handle, so it does **not** need a second
`ArchiveStore` configured. Requiring both would be a second way to get it wrong.

An archive that is configured but empty is an empty result, not an error. A
corpus retrieval that fails *is* an error, and it fails the retrieval rather
than returning an empty archive — a run that silently read nothing is worse than
a run that was told.

---

## 10. Where to look when it does not work

| Symptom | Where |
| --- | --- |
| The recipe was refused at load | `newsroom recipes test <id>` — the error names the field. |
| The run was refused for no archive | `archive.db_path` in the config. |
| Nothing was retrieved | `run.retrieval` in the manifest: the origin, window and top-k the run actually used. |
| Retrieved the wrong day | The `to` bound. A bare date means the whole day; a timestamped one does not. |
| Retrieved nothing from a day that has articles | `newsroom archive import --dry-run` over the same dump, or `newsroom archive stats`, to see what origins and dates are actually in the store. |
| A citation failed | `final_check/factcheck.json` in the run directory: `citations` names the claim and the source it cited. |
| The check says `citations_checked: false` | The run had no source record. Look at `documents/index.json` in the run directory. |
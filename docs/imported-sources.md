# Importing material collected elsewhere

Another service may already have gathered the material you want to write about.
`Mundo-Dolphins/phins-news-bot` keeps a corpus of some 26k dated articles —
RSS items, wire copy, YouTube metadata and scraped bodies — in its own SQLite
database. Rather than have the newsroom re-fetch the same articles over the
web, the bot hands its records over and the newsroom archives them.

```
phins-news-bot  --(record format)-->  newsroom archive  -->  archive.db
   collector                                writer
```

## Why a record format and not a shared database file

The bot's corpus is a SQLite database. The obvious shortcut is to point both
programs at that one file. It is the wrong shortcut, and the reasons are not
subtle:

- **SQLite is one writer at a time.** The bot writes continuously as it
  collects. The newsroom writes as it archives and chunks. Two writers on one
  file is how both end up corrupted, and corruption in a collector is
  unrecoverable — the collector is the only copy of its crawl decisions.
- **The schemas have no reason to agree.** The bot's schema is its own; the
  newsroom's adds chunks, embeddings and document hashes. Coupling them means
  neither can evolve alone.
- **The newsroom needs a lifecycle the bot does not want.** Re-importing must
  be idempotent, an unchanged article must not be re-embedded, and a run must
  be able to say which material it used. None of that belongs in a collector.

So the boundary is a **record format**. The bot stays the collector and keeps
writing its own database; the newsroom stays the only writer of `archive.db`.
A batch is a file, a stream or an HTTP body — something that can be produced,
inspected, replayed and diffed.

## The record format

One record is one article:

```json
{
  "url": "https://example.com/dolphins-roster-move",
  "title": "Dolphins make a roster move ahead of Sunday",
  "published_at": "2026-12-15T08:30:00Z",
  "body": "The Miami Dolphins announced a roster move on Tuesday, ...",
  "source_type": "rss",
  "tags": ["nfl", "dolphins", "roster"],
  "origin": "phins-news-bot"
}
```

| Field | Required | Notes |
|---|---|---|
| `url` | yes | The article's identity. Must be `http` or `https`. |
| `title` | no | Capped at 1 KiB. |
| `published_at` | no | `2006-01-02`, RFC 3339, or `2006-01-02 15:04:05`. Undated material is archived but is never returned by a date-bounded selection. |
| `body` | yes | The article text. Capped at 2 MiB. |
| `source_type` | no | Free text: `rss`, `wire`, `youtube`, `scraped`, ... |
| `tags` | no | At most 32 tags of at most 128 bytes. |
| `origin` | no | Overrides the batch origin for this record only. |

`examples/sources.json.example` and `examples/sources.ndjson.example` hold a
complete, importable batch in each shape.

### Batch shapes

The shape is read from the payload, not from the file extension:

| Shape | Detection |
|---|---|
| `{"version":1,"origin":"…","records":[…]}` | a JSON object with a `records` key |
| `[ {…}, {…} ]` | a JSON array |
| `{ "url": … }` | a single JSON record |
| one record per line | NDJSON, used as the fallback |

The `version` is **one contract for the whole batch**, declared once in the
envelope rather than repeated per record. A batch declaring a version this
newsroom does not implement is refused outright rather than partially read —
guessing at a future schema is how a corpus ends up half-imported.

NDJSON is only tried when the payload is *not* JSON. A JSON payload that fails
to parse is an error, not something to silently re-read as line-delimited
records.

### Origin

The origin names the service that collected the material. It is a property of
the **import**, not of the corpus: the same records imported tonight and next
week come from the same service, and a sender should not have to repeat its
name twenty thousand times.

Give it with `--origin`, or once in the envelope. A batch with no origin at
all is refused before anything is written — a document with a blank
provenance field cannot be traced back to the service that produced it, which
is the only reason to import it rather than fetch it.

## Importing

```bash
# A JSON envelope or an NDJSON stream, auto-detected from the payload
newsroom archive import --file corpus.ndjson --origin phins-news-bot

# From stdin
cat corpus.json | newsroom archive import --origin phins-news-bot

# Count what would be imported, without creating the database
newsroom archive import --file corpus.ndjson --origin phins-news-bot --dry-run

# Archive without calling the embedding service (fast, text-searchable only)
newsroom archive import --file corpus.ndjson --origin phins-news-bot --no-embed
```

A `--dry-run` **does not create the database file**. Opening the store is what
creates it, so a dry run parses and counts only.

The same path is available over HTTP:

```bash
curl -X POST http://127.0.0.1:8080/api/v1/sources \
  -H "Authorization: Bearer $NEWSROOM_TOKEN" \
  -H 'Content-Type: application/json' \
  --data-binary @corpus.json
```

The route sits behind the same token and host policy as the rest of the API.
Its body limit is 16 MiB — deliberately far above the 64 KiB ordinary bound,
which is sized for recipe input and would refuse the first article — but it is
still a bound, because an unbounded body is a memory problem the server cannot
refuse politely.

That bound has to be the one the security middleware applies, not just the one
this route reads: the middleware runs first and refuses any request whose
`Content-Length` exceeds its own bound. Sized at the ordinary 64 KiB it would
answer 413 for every corpus and this route's own bound would be unreachable. A
chunked upload declares no length, so the middleware cannot see it and the
handler's bound is the only one — which is why the handler reads one byte past
its limit rather than trusting the declared length.

The route answers **200, not 202**. The import is synchronous, and a batch
whose records were all refused still answers 200 with the per-record reasons:
the request was well formed, the records were not. A collector cannot repair
its corpus without those reasons, so they are the response, not a footnote.

The response counts what happened:

```json
{
  "origin": "phins-news-bot",
  "dry_run": false,
  "accepted": 3, "imported": 2, "updated": 1, "unchanged": 0,
  "rejected": 1,
  "rejections": [
    {"position": 4, "url": "https://example.com/x", "code": "body_empty",
     "reason": "record 4: body is empty"}
  ]
}
```

If the server has no archive configured, the route answers **501** rather than
disappearing. A collector pointed at a newsroom that cannot accept material
should be told so, not left retrying a route that does not exist.

## Idempotence

An imported document's identity is its **URL**, not its content:

- The document ID is `arch:` plus the first 8 bytes of `sha256("import:"+url)`.
  Hashing the URL rather than embedding it raw keeps credentials that a URL
  happens to carry out of the ID, which lands in chunk IDs and log lines.
- Re-importing a URL that has not changed writes **nothing**: the plain-text
  hash is compared first, and the document is reported as `unchanged`.
- Re-importing a URL whose text changed **updates** it in place, and
  re-chunks and re-embeds it.

So a collector may replay a whole corpus as often as it likes. The counts
(`imported`, `updated`, `unchanged`) tell you which of the three happened.

## Rejections

A malformed record **does not fail the import**. With 26k records in flight,
one malformed one must not block the next good run. Every problem is reported
per record, with its position in the batch and a reason that never contains
the body:

| Code | Meaning |
|---|---|
| `record_unparsable` | the record is not valid JSON or not an object |
| `url_missing`, `url_invalid`, `url_scheme` | the URL is absent, unusable, or not http(s) |
| `body_empty`, `body_too_long` | the article text is missing or past the bound |
| `title_too_long`, `tags_too_many` | a size bound was exceeded |
| `published_at_invalid` | the date is not in one of the accepted shapes |
| `origin_missing` | no origin was given and the record does not carry one |
| `duplicate_url` | the URL appears twice in the same batch |
| `batch_too_large` | the batch exceeded the record bound |
| `version_unsupported` | the envelope declares a version this newsroom lacks |
| `store_failed` | the archive refused to write the record |

An **embedding failure is not a rejection**. The document is archived and text
-searchable either way; it is reported under `not_embedded` /
`embedding_failures` with code `embedding_failed`. Losing an article because
the embedding service was down would be a worse outcome than a search hit
later.

## Selecting imported material in a run

A run can start from the archive instead of from discovery:

```bash
newsroom run --topic "Dolphins week 15" \
  --material-ref 'origin=phins-news-bot,from=2026-12-15,to=2026-12-15,limit=25'
```

Or from a recipe, which is the more specific declaration of what the run is
for and therefore wins over `--material-ref`:

```yaml
inputs:
  - name: material
    type: material
    required: true
    default: "origin=phins-news-bot,from=2026-12-15,limit=25"
```

The reference is a comma-separated list of `key=value` pairs:

| Key | Default | Meaning |
|---|---|---|
| `origin` | (all origins) | Only material this service collected. |
| `from` | (unbounded) | Inclusive lower publication bound. |
| `to` | (unbounded) | Inclusive upper publication bound. A bare date means **the whole day**, not its first second. |
| `limit` | `200` | Most recent N documents. |

A bare-date `to` is widened to the end of that day. Reading `to=2026-12-15` as
midnight would drop the entire selection a daily digest exists to read —
silently, because a search that returns nothing looks like a quiet day.

Selection is deterministic: `published_at DESC, source_url ASC`. A bounded
date selection **never returns undated material** — an unbounded lower bound
would silently include the whole of the collector's history.

### What the material becomes

The selected documents become ordinary explicit URLs for the run. There is
one fetch path, not a second one reading the archive behind the researcher's
back; what the archive adds is **provenance**. The run manifest records the
material section:

```json
{"ref": "origin=phins-news-bot,from=2026-12-15,to=2026-12-15",
 "origin": "phins-news-bot", "count": 25,
 "from": "2026-12-15", "to": "2026-12-15"}
```

A run **fails** rather than falling back to discovery when a material reference
matches nothing. An operator who asks for the imported material of a day and
silently gets a web search has been given a different article, with nothing in
the record to say so.

URLs carrying credentials are dropped from a selection: a URL is copied into
queries, log lines and the manifest.

## Timestamps

All archive timestamps use one stored text shape
(`2006-01-02 15:04:05.999999999` UTC), and `archive.FormatStoredTime` /
`archive.ParseStoredTime` are the only way to produce or read one.

This is not a style rule. RFC 3339 writes `2026-12-15T08:30:00Z` and the
archive writes `2026-12-15 08:30:00`. At the separator, `'T'` sorts greater
than `' '`, so every RFC 3339 value compares greater than every archive value
and **every day-bounded selection silently returns nothing**. A writer outside
the package must not introduce a second format.

## Configuring the archive

Importing needs `archive.db_path` to be set explicitly:

```yaml
archive:
  db_path: ~/newsroom/archive.db
  top_k: 5
```

The built-in default is **not** treated as a configuration. Honouring it would
mean a newsroom that never set `archive.db_path` starts writing an archive file
the operator has never heard of — the first import would create `./archive.db`
in whatever directory the process happened to be running in. Until a path is
configured, `App.ArchiveConfigured()` is false and the HTTP import route
answers 501.
## Reading it back

Importing is only half of it. A recipe turns the corpus into material a run
reads, with citations that survive to the artifact:

```yaml
retrieval:
  mode: corpus
  origin: phins-news-bot
  from: "{day}"
  to: "{day}"
  top_k: 6
```

Retrieval is off by default, the corpus is narrowed by `origin` and publication
date before it is ranked, and a claim citing a chunk the run never retrieved
fails the fact check. See
[Retrieval over the imported corpus](corpus-retrieval.md).

### From the Telegram keyboard

A keyboard-driven run asks for the corpus by pressing **Imported corpus** at the
source question and then a day
([#254](telegram-chat.md#9-driving-it-with-buttons-alone)). The day list comes
from `App.ImportedDays`, which groups the archive in SQL rather than reading a
page of records:

```sql
SELECT substr(published_at, 1, 10) AS day, COUNT(*) AS n
FROM documents
WHERE origin <> '' AND published_at <> ''
GROUP BY day
ORDER BY day DESC
```

Only days that hold dated, attributed material are offered, newest first, and
**Today** is named rather than dated so a menu read at midnight does not offer
yesterday twice. The chat opens the archive **only when the configured file
already exists** — opening an archive creates it — so a newsroom that has not run
`newsroom import` yet is offered live search alone and told why:

```
This newsroom has no imported archive (archive.db_path), so the run searches live.
```

The chosen day becomes the run's material reference, which is the same contract
a recipe's `material` input uses (#248): a recipe that declares one still wins,
because the recipe is the more specific statement of what the run is for.

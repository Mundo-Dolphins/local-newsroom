# Deterministic fact checking

**Ticket**: [#247](https://github.com/Mundo-Dolphins/local-newsroom/issues/247) ·
**Package**: `internal/factcheck` · **Gate**: `internal/orchestrator` ·
**Claim-level rule**: `internal/verifier`

The pipeline has one net for a fabricated article: a language model asked
whether the artifact follows from the sources. This document describes the
second, cheaper net that runs underneath it — and, more importantly, what that
net deliberately does **not** try to catch.

---

## 1. The bug that started it

A run produced an article saying **Miami trailed by 14 points**. The source it
was writing from said:

> Final 26-9, 2 of 14 on third downs, 53 tackles.

The final check passed. 14 *is* in the source, and a model asked whether the
two agree is easily persuaded that they do. The number was right; the quantity
was invented.

That failure has a shape: the token is present, the claim is not. A model is
the wrong instrument for that question. A number is either in the sources it
was written from or it is not, and that question is string matching — no
network, no model, no token spend.

So the cheap question is asked **first**, and its answer is on disk before the
expensive one is even requested.

---

## 2. What is checked

Five checks, each of which answers one question. All five are pure string work
over the artifact and the text the run actually read.

| Check | Question | Reported as |
|---|---|---|
| `numbers` | Is this number in the sources at all? | `factcheck.numbers` |
| `units` | Is this number stated **as this quantity**? | `factcheck.units` |
| `names` | Does the run know this person? | `factcheck.names` |
| `quotes` | Did anyone actually say this? | `factcheck.quotes` |
| `length` | Is this post within the configured ceiling? | `factcheck.length` |

### 2.1 `numbers`

Every number of the artifact is compared against every number of the sources.

- **A substring does not back a number.** A source saying «He ran for 126
  yards» does not back an article saying «He ran for 26 yards». Numbers are
  compared as numbers.
- **Decimals in either convention are the same claim.** «3,5 sacks» and «3.5
  sacks» both normalise to `3.5`.
- **Thousands separators are not decimals.** «4,038 snaps» and «4.038 snaps»
  both normalise to `4038`, which is what lets a Spanish article be checked
  against an English source.
- **A score is one claim.** «26-9» is matched as a whole, and each side counts
  as known on its own, so an article may write «They scored 9 points» or
  «Miami were level at 0-3» for a source that wrote «DEN 3 - MIA 0».
- **Both languages are read.** Scores written with the team between the
  numbers («Denver Broncos 41 - Miami Dolphins 10») are recognised in
  addition to the bare form.

### 2.2 `units`

This is the check the ticket exists for. A quantity is only as good as the
source stating it *as that quantity*:

| Artifact | Source | Result |
|---|---|---|
| «Miami trailed by 14 points» | «2 of 14 on third downs» | **finding** |
| «Sumó 53 placajes» | «53 tackles» | silent |
| «A 15-yard pass» | «a 12-yard pass» | **finding** (`15 yard`) |
| «They scored 10 points» | «Denver Broncos 41 - Miami Dolphins 10» | silent — a score side backs any unit |

The window for a source's own quantity is **the sentence, not a byte window**.
A source lists its figures in one sentence:

> The rookies played 4,038 snaps: Taaffe 580, Rodriguez 594, Johnson 576.

A byte window around `576` holds neither the word «snaps» nor enough of the
sentence to find it, and would flag a figure the source states plainly. A comma
does not end a sentence either, for the same reason: these figures are
comma-separated inside a single sentence.

### 2.3 `names`

A run of two or more capitalised words is a candidate person. It is known when
it appears in the sources as a name, as a whole phrase, or as the initial-plus-
surname form wire copy uses («J.Waddle» backs «Jaylen Waddle», «K.McCord»
backs «Kyle McCord» and reports «Tua McCord»).

The authors of the run's own sources are known names, so an article naming the
person who wrote the source is not inventing anyone.

### 2.4 `quotes`

A quoted passage of more than three words must appear literally in the
sources, ignoring case, spacing and quote style (`"…"`, `“…”`, `«…»`).

### 2.5 `length`

The ceiling is a property of the **destination**, not a claim about the world,
which is why it is a separate check with a separate entry point
(`CheckLengthOver`). It is the only check that does not need sources, and it
counts **graphemes**, not bytes and not runes: an emoji is one grapheme and one
or more runes, and Bluesky counts graphemes.

---

## 3. What is deliberately *not* checked, and why

Every one of these was a case that made a test fail before it was excluded.

### 3.1 Dates, times, period labels and identifiers

`2024-01-10`, `19:00`, `20 November 2031`, `by Q2`, `in H1`, `claim-001`,
`v0.4` are not facts about the world. They are labels. Flagging them is noise,
and noise is what gets a check switched off.

### 3.2 Units whose word does not carry the quantity

The unit check only considers quantities whose unit is in a known group
(`points`, `yards`, `minutes`, `tackles`, `interceptions`, `sacks`, `drops`,
`snaps`, `goals`, in Spanish and English).

«2 conversions on 14 third downs» over a source reading «2 of 14 on third
downs» is **correct**, and no word of that source says *conversion*. Conversions
are deliberately absent from the groups. A check that cries wolf about a
correct sentence gets ignored — and then the real findings are ignored too.

### 3.3 A single capitalised word is never a person

Miami, Monday, NFL, Denver are all single capitalised words. A name check that
reported them would be disabled by the second run.

Capitalised phrases that are not people — teams, stadiums, divisions,
broadcasts, weekdays — are a built-in exception list, extended by configuration
(`factcheck.name_exceptions`). A run holding an all-capitals word is a league
or a code, not a person: «AFC East» is not a name, «Jaylen Waddle» is.

### 3.4 A short quoted phrase

«night school» in quotation marks is a term of art, not something anyone said.
Three words is the floor.

### 3.5 The researcher's own paraphrase

`ClaimContext` — the researcher's summary of what an excerpt means — is
**excluded** from the source material. A number backed by the researcher's own
paraphrase is backed by nothing; checking against it would let the pipeline
grade its own homework.

### 3.6 Grammar, tone, fairness, accuracy of interpretation

These are the model's job, and they are the final check's job. This gate does
string matching and says so.

---

## 4. What a finding does

**Nothing to the text.** The checker never edits the artifact:

```go
// It never modifies the artifact. The result is a report.
func (c *Checker) Check(a *contracts.EditorialArtifact) Findings
```

A checker that rewrites the text it audits has stopped being evidence and
become another author. The findings are recorded and surfaced; what happens next
is the newsroom's decision.

### 4.1 The record

The gate persists `final_check/factcheck.json` as an artifact of the run:

```json
{
  "checked_at": "2026-12-16T16:12:11Z",
  "total_units": 3,
  "findings": [
    {
      "check": "units",
      "field": "body",
      "post": -1,
      "span": "14 points",
      "unit": "points",
      "message": "14 points is not stated as that quantity in any source"
    }
  ],
  "clean": false
}
```

`total_units` is how many parts were checked (title, body, each section, each
post), so a reader can tell «nothing was found» from «nothing was looked at».
Every finding carries the part it was found in, so a review surface can show
them per post.

The report is written **directly**, not as a stage output, because the runner
does not persist the output of a stage that failed — and this report is exactly
the evidence a failed run needs.

### 4.2 The alert

Findings are also recorded on the run's manifest as warnings, bounded at 12 per
run plus a `factcheck.truncated` warning that says how many are in the file. A
fabricated article can trip every check at once, and a manifest with three
hundred warnings is unreadable: the operator stops reading warnings, which is
worse than having fewer.

A finding that fails the run prints where the record is:

```
deterministic fact check found 3 statement(s) the sources do not back and the
recipe's blueprint policy is "fail"; the run fails and nothing is rendered —
the findings are in final_check/factcheck.json, fix the text and resume with
`newsroom run --resume <run-id>`
```

### 4.3 Failing the run

The gate fails a run **only** through the recipe's existing policy:

```yaml
blueprint:
  missing_policy: fail   # warn (default) | fail
```

The policy is the content plan's, because it already answers the same question
for the plan: what should the engine do when the artifact does not match what
the recipe demanded? A newsroom that chose `fail` for its blueprint means it
for its facts too, and making it say the same thing twice would only give the
two policies a chance to disagree.

Everything else reports. These checks are string matching over prose, so a name
a source spelled differently is a false positive. A gate that failed every run
on a heuristic would be switched off by the second week, and a switched-off gate
catches nothing.

### 4.4 A gate that could not run says so

If the run produced no source text at all — an unreadable dossier, a document
with no extracted body — the gate records `degraded` with a reason and emits a
single `factcheck.degraded` warning instead of flagging every number in the
article:

```json
{
  "checked_at": "2026-12-16T16:12:11Z",
  "total_units": 3,
  "clean": true,
  "degraded": true,
  "degraded_reason": "the run produced no source text; nothing was checked"
}
```

A data problem is not a factual one. Staying silent would let a run with no
sources at all look exactly like a run that passed.

---

## 5. Where it runs

### 5.1 The artifact gate

`internal/orchestrator` runs the gate inside the final-check stage, **before**
`Check.Check()` — so the deterministic answer exists whatever the model decides,
and a run that fails the model check still leaves its fact-check record on
disk. It is disabled by leaving `Config.FactCheck` nil.

### 5.2 The claim-level rule

`internal/verifier` runs `FactCheckRule` over the **claim statements** the
verifier preserved, and attaches the findings to the verification result as
warning notes.

It reports; it does not fail the stage. A stage that fails on a string
heuristic denies the run the chance to publish an honest «unconfirmed» instead
of nothing — a claim the sources do not back is normally one the verifier is
about to mark unsupported and the writer is required to qualify. The notes
reach the writer through the verification result, so the prose is written with
the doubt already in it.

Quotes are not checked at the claim level (a claim statement is a paraphrase,
not a quotation) and neither is length (a ceiling belongs to a destination).
Per-claim notes are capped at 25 with a note saying how many were omitted.

---

## 6. Configuration

| Setting | File | Environment | Default |
|---|---|---|---|
| `factcheck.enabled` | `enabled` | `NEWSROOM_FACTCHECK_ENABLED` | `true` |
| `factcheck.max_post_graphemes` | `max_post_graphemes` | `NEWSROOM_FACTCHECK_MAX_POST_GRAPHEMES` | *(unset)* |
| `factcheck.name_exceptions` | `name_exceptions` | — | *(built-in list)* |

```yaml
factcheck:
  enabled: true
  # max_post_graphemes: 300
  # name_exceptions:
  #   - "Miami Dolphins"
```

On by default because the gate is free: no model call, no network, and its
findings are warnings rather than failures. The length ceiling is unset by
default because a limit is a decision about the destination, and the package
must not invent one — a configured `0` or less means *not configured*, not
*every post must be empty*.

`name_exceptions` is **added** to the built-in list, never a replacement:
listing one team must not un-list the other thirty.

---

## 7. Verifying a change to this package

The checks are the kind of code that passes its own tests while being wrong,
so the package is mutation-tested: each check has a mutation that a careless
edit would introduce (a decimal normalisation removed, a comma treated as a
sentence end, an exception list replaced instead of extended, the gate moved
after the model call). **31/31 mutations are caught.**

When adding a case, ask what happens if the line it exercises is deleted. If
the tests still pass, the test is vacuous — and the fixture is the usual
culprit: a source that happens to contain the phrase the case is meant to be
absent from.
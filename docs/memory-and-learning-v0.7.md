# Editorial memory and the learning loop (v0.7)

This guide covers the editorial memory subsystem introduced in v0.7: what it
stores, how runs consume it, how human feedback turns into suggestions, and
how operators inspect, invalidate and forget memory. It is written for
newsroom operators; the contract details live in
[`contracts-v0.7.md`](contracts-v0.7.md).

## Memory vs. archive

The workspace archive (`<workspace>/runs/…`) and editorial memory are two
different kinds of durability:

- **The archive is evidence.** Every run keeps its manifest, sources,
  dossier, verification, artifact, review bundle and final pair. The archive
  answers "what did this run produce, and why?" It is append-oriented,
  content-hashed and never edited in place.
- **Memory is context.** The memory store (`memory.db`, a SQLite database)
  keeps durable, cross-run knowledge: entities, corrections, feedback
  patterns, recipe executions and suggestions. It shapes *future* runs
  through advisory hints. It never replaces a source and never appears in a
  run's evidence chain.

A run only ever **reads** memory. Writes to memory happen through explicit
operator actions: importing a human-edited final artifact
(`newsroom final`), analyzing it (`newsroom feedback [--classify]`),
recording corrections, and reviewing suggestions.

## Memory categories

Every memory record has a kind (category), a scope and a subject:

| Kind                    | What it stores                                                                |
| ----------------------- | ----------------------------------------------------------------------------- |
| `entity`                | Known entities (people, teams, clubs, reporters): canonical name, aliases, attribute key/value pairs. |
| `factual`               | Standalone verified facts with source provenance.                              |
| `correction`            | A human factual correction that supersedes a claim; raises re-verification priority. |
| `editorial_feedback`    | Feedback on a generated document (diff hunks, editor notes, classification).  |
| `editorial_pattern`     | Repeated feedback patterns detected across records (`newsroom patterns detect`). |
| `recipe_execution`      | How a recipe performed on past runs (source usefulness, outcomes).             |
| `suggestion`            | A proposed improvement to a profile or recipe, derived from patterns.          |

Scopes narrow a record to a run, source, entity, profile, recipe,
publication or the whole newsroom.

## Freshness and volatility

Each record carries a freshness window and a volatility rating:

- **Freshness** — `last_verified_at` plus an optional `stale_after` window.
  A record past its window is *stale* and surfaces in `newsroom memory
  stale` as re-verification work; stale values render in planner/researcher
  hints as "last known" context that must be re-checked.
- **Volatility** — `static`, `low`, `medium`, `high` or `ephemeral`.
  Volatile facts (rosters, standings, prices) are the ones that go stale
  fastest; the hint renderer forces a live re-verification for them instead
  of letting a run copy them forward.

## Provenance

Every record keeps provenance: the sources it was derived from
(`type:id`), any derivation chain (`derived_from`), and whether a human
corrected it (`user_corrected`, `corrected_by`, `corrected_at`). The
provenance is preserved through invalidation — invalidating a record is
auditable, forgetting is the only destructive operation.

## The feedback loop

The loop that turns human editing into learning:

1. A run finishes. An editor edits the output and imports it:
   `newsroom final <run-id> --final <file> --editor <who>`. The run's
   manifest records the generated/final pair and the editor identity.
2. `newsroom feedback <run-id>` diffs the pair, stores an
   `editorial_feedback` record (with the editor in its provenance) and a
   summary. With `--classify`, an LLM labels each hunk
   (`factual_correction`, `tone_style`, `structure_order`, …).
3. A high-confidence, factual classification stores a `correction` record
   (kind `correction`) so the next run raises verification priority for the
   corrected entity — framed as "RE-CHECK, NEVER COPY", never as a value to
   copy.
4. `newsroom patterns detect` aggregates repeated feedback into
   `editorial_pattern` records.
5. `newsroom memory suggestions` / the suggestions service turn patterns
   into `suggestion` records (status `proposed`). Suggestions never edit
   profiles or recipes by themselves.
6. `newsroom memory review <id> --decision accept|reject|defer --by <who>`
   records a human decision. A decision is final: re-reviewing fails.

## Forgetting and invalidation

- **Invalidate** (`newsroom memory invalidate <id> --reason "…"`) is soft
  and auditable: the record stays, marked `invalidated`, with the reason.
  Invalidated records stop producing hints immediately (stale corrections
  stop raising verification priority) but remain reviewable.
- **Forget** (`newsroom memory forget <id>`) is destructive: the record is
  deleted. Because it cannot be undone, forget demands an explicit
  confirmation (`--yes`).

## Safety model

Memory is **context, never evidence**. The invariants enforced by the
pipeline and covered by the v0.7 E2E suite (`tests/e2e_v07_test.go`):

1. **Hints are advisory.** Memory hints are injected into planner and
   researcher prompts under a fixed framing block ("HINTS FROM EDITORIAL
   MEMORY — CONTEXT, NEVER EVIDENCE"). They are never sources, never
   evidence, and never rank a source out of consideration permanently.
2. **Stale values are re-verification work.** Stale or volatile memory
   values render as "last known" context with an explicit re-check
   instruction; they are never copied into output.
3. **A memory-only fact cannot become a verified claim.** The deterministic
   no-bypass check fails the run when a claim matches a memory entity's
   value/background but carries no live-source evidence
   (`memory-bypass-<claim-id>`, severity critical). Memory never bypasses
   sourcing or verification.
4. **Corrections never leak values.** Correction hints name the entity and
   the field to re-check; the corrected value itself is never rendered into
   a prompt, and superseding or invalidating a correction removes its hint.
5. **Degrade gracefully.** A failing memory query never fails a run or a
   stage: the pipeline logs a `memory.unavailable` warning and continues
   without hints. Disabling memory entirely (`NEWSROOM_MEMORY_ENABLED=false`)
   is a no-op, not an error.
6. **Secrets never enter memory.** Every record crosses the same
   sanitization boundary as the workspace: high-entropy/known secrets in
   free-form values are redacted in place; a secret in a gate region
   (field, provenance, invalidation reason) refuses the whole record
   fail-closed with a `SecretDetectedError` that never echoes the secret.
7. **TUI is presentation-only.** The TUI memory screens display records and
   decisions but expose no one-key destructive action.

## CLI usage

All memory commands take `--db-path` (or honor `memory.db_path` in the
config / `NEWSROOM_MEMORY_DB`). Exit codes: `2` usage/confirmation,
`4` not-found, `5` store errors.

```sh
newsroom memory stats [--format text|json]        # record counts by kind/status
newsroom memory entity <name>                     # every record about one entity
newsroom memory search <text>                     # free-text search across records
newsroom memory stale                             # records due for re-verification
newsroom memory feedback [--author <who>]         # recorded editorial feedback
newsroom memory suggestions [--status <s>]        # proposed/accepted/rejected suggestions
newsroom memory review <id> --decision accept|reject|defer --by <who>
newsroom memory invalidate <id> --reason "why"    # soft, auditable removal
newsroom memory forget <id> [--yes]               # destructive removal, confirmed

newsroom patterns detect [--min-occurrences 2] [--time-window 72h] \
    [--group-by author|profile|recipe|category] [--category factual_correction]

newsroom final <run-id> --final <file> --editor <who>   # import a human-edited final
newsroom feedback <run-id> [--classify] [--format text|json]
```

Configuration: `NEWSROOM_MEMORY_ENABLED` (bool), `NEWSROOM_MEMORY_DB`
(path; empty falls back to `./.newsroom/memory`),
`NEWSROOM_MEMORY_MAX_ENTITIES` (1–10, default 10) bounds the entity
projections a run consults.

## TUI usage

The v0.7 TUI adds read-only memory and feedback views:

- The memory section lists recent records (entities, corrections, feedback,
  suggestions) with their status, freshness and provenance.
- The feedback section shows the latest analyzed runs and their hunks.
- Suggestion decisions are surfaced with their recorded reviewer; the TUI
  never mutates memory. To accept, reject, invalidate or forget, use the
  CLI commands above.

See [`tui-v0.6.md`](tui-v0.6.md) for navigation keys shared with v0.6.
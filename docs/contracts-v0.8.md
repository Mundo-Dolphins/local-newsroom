# Local Newsroom Structured Research Dataset Contracts (v0.8)

Version: v0.8 (Structured research dataset domain contract, issue #155)
Status: Implemented in `internal/contracts` (`dataset.go`); extraction in `internal/datasetextract` (issue #157); validation engine in `internal/datasetvalidate` (issue #158); gap-driven follow-up in `internal/datasetfollowup` (issue #159); pre-Writer gate in `internal/datasetgate` (issue #160); deterministic unit mapping in `internal/datasetunits` (issue #161); recipe evaluation framework in `internal/recipeeval` (issue #162) its CLI in `newsroom recipes test` (issue #163); recipe recommendation in `internal/reciperec` (issue #164); composable workflow contracts in `internal/workflows` (issue #165) and their orchestration in `internal/workflowrun` (issue #166); provenance-aware dataset comparison in `internal/datasetdiff` (issue #167); local editorial analytics in `internal/analytics` (issue #168); TUI views for the whole v0.8 surface in `internal/tui/structured.go` (issue #169)
Updated: 2026-12-10

This document defines the v0.8 structured research dataset contracts: a generic, versioned, provenance-aware representation for **collections that research produces before writing** — rosters, schedules, transaction lists, precedent collections, and any other completeness-sensitive dataset. A prose dossier alone is not sufficient for those workflows; the dataset is the artifact that sits between research and writing.

The contract is implemented in [`internal/contracts/dataset.go`](../internal/contracts/dataset.go). Nothing here performs extraction or validation — `DatasetValidationResult` fixes the SHAPE of a future validation report, not the validation itself.

Two invariants run through every structure:

- **Traceability** — every row keeps its source/claim references, and every field value may carry its own source/claim references. A dataset is as auditable as the dossier it grew from.
- **Explicitness** — a value's state is `unknown`, `empty` or `present`. The contract never conflates "we do not know", "the value is empty" and "the value is false/zero".

---

## Structures

### `FieldType`

Seven domain-agnostic value types:

| Type | Meaning |
|---|---|
| `string` | text value |
| `number` | numeric value (integers and floats alike) |
| `bool` | boolean value — a present `false` is distinct from empty and unknown |
| `date` | calendar date/timestamp value |
| `list` | ordered list of scalar or reference values (declares `item_type`; no nested lists) |
| `entity` | domain-agnostic entity reference (kind/name pair, optional resolved stable ID) |
| `ref` | reference into the run's evidence graph: `source`, `claim` or `document` |

### `FieldDefinition`

One declared field: `key` (machine name, unique within the schema), optional `label`/`description`, `type`, `item_type` (list fields only), `required` (must be present in every row — declaration only; the completeness check is engine work) and `unique` (shorthand for a single-field uniqueness key).

### `UniquenessKey`, `Cardinality`, `SchemaOwner`

- `UniquenessKey` — no two rows may share the same combination of values across `field_keys`.
- `Cardinality` — row-count expectation: mode `minimum` or `exact` with a non-negative count and an optional `rationale`.
- `SchemaOwner` — optional recipe attribution (`recipe_id`, `recipe_author`, `recipe_version`). Metadata only: the contract never executes or loads recipes.

### `DatasetSchema`

The versioned declaration of a dataset's shape: `stable_id`, `schema_version` (currently `"1"`), `id`, optional title/description, optional owner, 1..n `fields`, `unique_keys`, optional `row_cardinality`, and `created_at`/`updated_at`. `Validate()` enforces the full structural contract (unique field keys, valid types, list item types, keys referencing declared fields, cardinality sanity, owner recipe, timestamps).

### `FieldValue`

One typed value with an explicit `state`:

- `unknown` — research could not determine the value (a gap in knowledge); carries no payload, may carry a `note` explaining why.
- `empty` — the research established there is none; carries no payload.
- `present` — a value was established; exactly one payload member is set for the field's type (`text`, `number`, `boolean`, `date`, `items`, `entity`, `ref`). A present `false`, `0` or `""` is a present value, never an unknown one.

Every value may also carry field-level provenance: `source_ids`, `claim_ids` (canonical `claim-\d+` shape) and an optional `note`.

### `DatasetRow` and `Dataset`

- `DatasetRow` — `row_id`, `values` (field key → `FieldValue`), row-level `source_ids`/`claim_ids` and an optional note.
- `Dataset` — `stable_id`, `schema_id`, `schema_version`, optional title/topic, `input_research_id` (provenance back into the run's dossier), `rows` (may be empty — the row-count expectation lives in the schema and is checked by the future engine) and `generated_at`.

### `DatasetValidationResult`

The shape of a completeness report: `stable_id`, `dataset_id`, `schema_id`, `validated_at`, `overall_status` (`pass`/`fail`), `expected_rows` (echoed cardinality), `actual_count` and `findings`. Each `DatasetValidationFinding` has a `finding_id`, a machine-readable `code` (e.g. `missing_required`, `duplicate_key`, `unknown_field`, `cardinality_mismatch`), a `severity` (`error`/`warning`/`info`), optional `row_id`/`field_key` narrowing and a human `message`. `Validate()` enforces status/severity consistency: fail iff an error-severity finding exists.

## Stable IDs

`DeriveDatasetID` and `DeriveSchemaID` derive deterministic, content-addressed identifiers (`dataset-<16 hex>`, `schema-<16 hex>`) by hashing the canonical JSON form of the object — map ordering cannot perturb them, identical content always yields the same ID, and the derived ID field itself is excluded from the hash so re-derivation is stable.

## Research-to-dataset extraction (issue #157)

[`internal/datasetextract`](../internal/datasetextract/) turns researched evidence (claims with source IDs) plus a declared `DatasetSchema` into a validated `Dataset`:

- schema-constrained LLM call whose output shape is exactly the contract's value states and typed payloads;
- **fail-safe parsing**: unknown states, type mismatches, empty present values, undeclared field keys and dangling provenance references are refusals, never coerctions;
- **explicit gaps**: fields the model omitted are materialized as `unknown`, so the completeness engine sees an explicit gap;
- **provenance floor**: every populated value must cite evidence that exists in the input, and row-level source/claim IDs are the union of the field-level ones;
- **audit**: the raw model response is preserved on success (`Result.RawResponse`) and on refusal (`ExtractError.Raw`).

## Completeness and integrity validation (issue #158)

[`internal/datasetvalidate`](../internal/datasetvalidate/) is a deterministic, LLM-free rule engine that validates a `Dataset` against its `DatasetSchema` and produces the contract's `DatasetValidationResult` with machine-readable findings (rule code + severity + row + field):

- **Integrity rules** (error by default): required fields, row cardinality, unique keys, duplicate rows, missing citations, dangling citations (against a provided evidence allow-list), type/payload consistency, row-level evidence presence.
- **Advisory rules** (warning by default): declared ordering, expected group membership, cross-field dependency (dependent field unknown while its prerequisite is populated).
- **Recipe-configurable severity**: every rule code can be overridden to `error` or `warning`.
- **PASS / WARN / FAIL**: `OutcomeOf` derives the verdict — FAIL on any error finding, WARN on warnings only, PASS otherwise. The contract result keeps pass/fail with the finding list as detail.
- **Deterministic**: stable finding order and content-addressed finding/result IDs; `Persist` writes the validation artifact as deterministic JSON.

## Gap-driven follow-up research (issue #159)

[`internal/datasetfollowup`](../internal/datasetfollowup/) closes the loop between validation and research:

```
dataset -> validate -> derive actionable gaps -> targeted follow-up queries
        -> new evidence -> dataset update -> revalidate
```

- **Bounded**: at most `DefaultMaxAttempts` rounds, each with at most `MaxQueriesPerAttempt` queries; the loop stops on PASS, on a WARN-only result (warnings never trigger research), on the attempt budget, or when every gap has already been pursued — never an endless retry.
- **Only unresolved gaps**: gaps are derived from the current dataset + schema (unknown required fields, row-count shortfalls, declared group shortfalls) and query fingerprints are remembered across attempts, so the same question is never asked twice.
- **Provenance preserved, nothing invented**: follow-up evidence joins the original evidence base and the dataset is re-extracted through the strict extraction engine (#157), so every value still cites real evidence.
- **Graceful degradation**: a failed gathering or extraction round keeps the best dataset so far and records why the loop stopped (`StopGatherFailed` / `StopExtractFailed`).
- **Audit**: `PersistDataset` writes the initial and final dataset artifacts as deterministic JSON; validation artifacts use `datasetvalidate.Persist`.

## Dataset completeness gate before the Writer (issue #160)

[`internal/datasetgate`](../internal/datasetgate/) is the pre-Writer checkpoint: for every `datasets:` declaration of the recipe in force it loads the run's latest dataset artifact, validates it with the engine (#158) and records a decision — PASS / WARN / FAIL.

- **Missing dataset is FAIL**: a recipe that declares a dataset and has no artifact for it never reaches the Writer silently.
- **Recipe-declared severity**: `validation.severity: warning` degrades the completeness rules (required fields, cardinality, source minimums, ordering, groups, cross-field) to warnings — optional gaps WARN, never block. Integrity rules (citations, types, duplicates) always stay errors.
- **Recipe declarations map directly**: `order_by` → ordering rule, `completeness.min_sources_per_row` → the engine's new `row-source-minimum` rule, field `required` flags → required-field findings.
- **Review surfacing**: `RenderReport` prints the verdict with missing rows (`missing rows: N`), missing fields (`row/field`) and every finding; `PersistGate` writes the gate status as a deterministic JSON artifact for the run's durable record.
- **Backward compatible**: recipes without `datasets:` pass the gate untouched (no decisions, PASS).

## Mapping validated datasets into output units (issue #161)

[`internal/datasetunits`](../internal/datasetunits/) is the deterministic bridge between validated dataset rows/groups and semantic content-plan units — repeated formats no longer rely on the Writer remembering cardinality from prose.

- **One unit per row**: every dataset row produces exactly one row unit (declared role, entity name from a declared field, deterministic rendered field values, row provenance carried into `ClaimIDs`/`SourceIDs`).
- **Grouped units**: grouping by a field produces one unit per group (e.g. a standings unit with `members` and `rows` counts), ordered by key or a declared order.
- **Ordered units**: rows sort by a declared field (stable; rows without a comparable value always sort last — ordering never hides data).
- **Optional summary unit**: one summary unit with row/group counts.
- **No hidden row loss**: the mapping refuses if the row/unit counts ever diverge (including when the unit count would exceed the content-plan bound); rows with unknown name fields still produce units (entity name falls back to the row ID).
- **Deterministic plans**: `BuildPlan` produces a validated `contracts.ContentPlan` whose `StableID` is content-addressed — identical inputs produce identical plans. The Writer still writes prose; the required semantic units are precomputed.

## Recipe golden-case evaluation (issue #162)

[`internal/recipeeval`](../internal/recipeeval/) is the reusable, offline evaluation framework for editorial recipes:

- **Test assets**: a case YAML declares fixture inputs, fixture sources, fixture evidence claims (canonical `claim-N` ids), expected dataset invariants (min/max rows, required fields), expected content-unit roles (min/max counts), prohibited behaviors (`uncited-unit`, `fabricated-entity`, `dangling-citation`, `speculation`), prohibited substrings and optional golden output characteristics (unit/text-length bounds).
- **Evaluate**: the `Evaluator` runs cases through an `Executor` (any offline realization — a fake-LLM orchestrator, a recorded replay, or the built-in deterministic `StaticExecutor`) and asserts structural/semantic properties: completeness, factual traceability, structure, dataset provenance and output invariants. **No exact prose matching** — only absence checks and structural assertions.
- **Results**: a machine-readable `Report` (per-case pass/fail, finding codes localized to dataset/row/field/unit/role, duration, pass rate) with a content-addressed `StableID` — identical outcomes produce identical report IDs — persisted via `PersistReport` as `recipe-eval-<id>.json`.
- An executor failure fails only its own case; the evaluation never aborts.

## Recipe evaluation CLI (issue #163)

`newsroom recipes test [recipe-id]` exposes the evaluation framework (#162) on the CLI:

- **Discovery**: cases are YAML documents under `<root>/common/evals/` and `<root>/authors/<author>/evals/` (same layering as recipes); a positional argument filters by recipe id.
- **Two evaluation passes, both offline**:
  1. structural consistency of every case against the resolved recipe (unknown inputs, missing required inputs, unknown datasets/fields, unknown blueprint roles) — always runs;
  2. behavior assertions against recorded results (`--replay <dir>`, one JSON per case id) using the framework's `CheckResult` — a case without a recording fails.
- **Output**: text summary (per-case outcome, failure categories — completeness / provenance / output units / recipe constraints — durations, totals) or `--format json` (the machine-readable report). Both modes exit non-zero when any case fails; `--output-dir` persists the report artifact; `--baseline <report.json>` reports regressions (pass→fail) and newly passing cases vs a previous run.

## Recipe recommendation (issue #164)

`internal/reciperec` ranks the recipes available to a run against:

- **topic text** (token overlap with the recipe's id/title/description/research text),
- **source URLs** (suffix match against the recipe's preferred/required source-policy domains; a required-domain miss is penalized),
- **detected entity patterns** (entity names appearing in the recipe text),
- **input shape** (coverage of declared inputs; missing required inputs penalized), and
- **prior execution memory** (v0.7 `recipe_execution` records nudge confidence: successes up, failures/partial down, bounded).

The service exposes `Recommend(ctx, Input) ([]Candidate, error)`; each
`Candidate` carries a `RecipeID`, `Title`, `Confidence` clamped to [0,1]
and the weighted `Signals` that produced it (`Reasons()` renders them).
Ordering is deterministic (confidence desc, then recipe id).

**Recommendation is advisory**: the service never selects or runs a
recipe. The CLI (`newsroom recipes recommend --topic ... [--url ...]
[--input name=value] [--format text|json]`) prints the ranked candidates
and reminds the operator to accept one explicitly. If the memory store is
unavailable, the execution-memory signal is skipped — the ranking
degrades gracefully and never fails.

## Composable editorial workflows (issue #165)

`internal/workflows` defines the workflow **contract** (contract only —
orchestration is issue #166). A workflow composes multiple independent
recipes around one event/topic (e.g. a postgame workflow producing game
analysis, a snap-count thread, a press-conference summary and an injury
follow-up).

Document shape (schema `"1"`):

- `id`, `title`, `version` — the workflow's own identity; version is a
  bounded, required identifier.
- `inputs` — declared workflow inputs (unique kebab-case names, types
  string/int/number/bool/date, `required`, `default`).
- `steps` — child recipe invocations as a DAG: each step pins its child
  (`recipe_id` + **required** `recipe_version`), maps child inputs via
  `from` (workflow input) or `from_step` (a named output of a declared
  dependency — cross-step consumption must appear in `depends_on`), and
  marks the run `required` or optional.
- `shared_research.mode` — `isolated` (default: every step researches on
  its own) or `shared` (research context may be reused by dependents;
  advisory context, never evidence).
- `outputs` — named artifacts referencing producing steps.
- `combine` — absent means outputs stay **separate**; combining into one
  artifact is only ever explicit.
- `failure_policy` — `on_required_failure` (default `halt`) and
  `on_optional_failure` (default `continue`).

Validation (`Workflow.Validate`): structural checks, bounds
(1..16 steps, 16 inputs/outputs, 16 mappings per step), input-mapping
reference checks, and DAG validation via Kahn's algorithm — unknown
dependencies and **cycles are rejected** (self-dependency included).
`DeriveWorkflowID` content-addresses the document (`workflow-<16 hex>`,
excluding the derived field itself).

**Child recipes keep their own completeness/factual rules** — a step can
neither relax nor strengthen what its pinned recipe enforces.

## Workflow orchestration (issue #166)

`internal/workflowrun` executes validated workflow contracts
(issue #165):

- **DAG execution**: steps run in deterministic topological order; a step
  runs only when every dependency passed, otherwise it is `skipped` with
  the blocking dependency recorded.
- **Runner interface**: the engine owns control flow only — `Runner.Run`
  executes one child recipe invocation (the real engine wires it to the
  recipe pipeline; offline tests wire a fake).
- **Shared research shares raw sources only**: with
  `shared_research.mode: shared`, dependent steps receive the raw source
  documents their dependencies fetched (deduplicated by URL, dependency
  order). Extracted facts are NEVER shared — every child still extracts,
  validates and verifies on its own, so recipe-specific facts cannot
  contaminate each other.
- **Isolation**: each step's child result (datasets, verification,
  outputs) is persisted to its own artifact directory
  (`<dir>/steps/<step-id>/result.json`).
- **Failure policy**: required-step failure halts the workflow
  (`failed`) unless `on_required_failure: continue`; optional-step
  failures record and continue (`partial`). Overall states:
  `completed` / `partial` / `failed`.
- **Retry + resume**: bounded per-step retries within a pass
  (default 1 retry); state is persisted after every transition
  (`workflow-state-<workflow-id>.json`), and re-running the same workflow
  in the same directory resumes — passed steps are kept, only the rest
  run again. Resuming a different workflow in the same directory is
  rejected (content-addressed StableID mismatch).
- **Input mapping**: `from` passes workflow input values; `from_step`
  passes the referenced step's declared output.

## Provenance-aware dataset comparison (issue #167)

`internal/datasetdiff` compares two datasets that declare the **same
schema ID** (anything else is an explicit refusal — no silent coercion):

- **Alignment**: rows are keyed by rendered values of 1..8 key fields
  (the schema's uniqueness key is the natural pick). A row missing a key
  field is keyed under a `(missing-key:<row-id>)` sentinel so **no row is
  ever silently dropped** — key-less rows compare as added/removed, which
  is explicit rather than coerced.
- **Outcomes** per key: `added`, `removed`, `changed`, `unchanged`, with
  sorted deterministic row lists and counts.
- **Numeric deltas**: when both sides carry present numbers, the field
  change carries `delta = current - previous`. Deltas are descriptive:
  the package **never infers causality** ("X went up" is a fact; "Y
  caused it" is not).
- **Two-sided provenance**: every field change carries each side's
  field-level `source_ids`/`claim_ids` — the comparison never drops
  evidence.
- **Persistence**: the content-addressed artifact
  (`dataset-diff-<16 hex>`) persists as
  `dataset-diff-<stable-id>.json`.

Supports current-vs-previous event, week-over-week, year-over-year,
before/after and historical-trend comparisons — all strictly
descriptive.

## Editorial analytics (issue #168)

`internal/analytics` derives **local** operational/editorial metrics from
persisted data only. Hard rule: **no external telemetry** — analytics
reads the local memory store and persisted evaluation reports and never
uploads anything.

### Metric definitions

Derived from `recipe_execution` memory records (v0.7), filtered by the
window on `ExecutedAt`:

| Metric | Definition |
| --- | --- |
| `runs_total` / `runs_by_recipe` | execution records in the window, by recipe |
| `success_rate` / `failure_rate` / `partial_rate` | outcome shares of runs |
| `final_check_failure_rate` | share of runs with an **unrecovered** `final_check` stage failure |
| `completeness_failure_rate` | share of runs that ended with missing recipe fields |
| `avg_sources_per_run` | mean number of sources consulted per run |
| `avg_followup_attempts` | mean follow-up rounds per run |
| `source_usefulness` | share of consulted sources marked useful |
| `source_parse_rate` | share of consulted sources that parsed |
| `most_corrected` | top-5 recipes by `editorial_feedback` records targeting them (recipe kind, in-window `GivenAt`) |

Derived from persisted evaluation reports (`recipe-eval-*.json`, issue
#162), summed over the given directories:

| Metric | Definition |
| --- | --- |
| `eval_reports_total` | report files found |
| `eval_cases_total` / `eval_cases_passed` | summed case outcomes |
| `eval_pass_rate` | passed / total cases |

Rates are rounded to 6 decimal places, so the same persisted data always
yields byte-identical JSON output (reproducible metrics).

### CLI

`newsroom analytics [--from YYYY-MM-DD] [--to YYYY-MM-DD] [--eval-dir DIR]... [--format text|json] [--db-path PATH]`
— the end date is inclusive. Output states the no-telemetry guarantee.

## TUI views for datasets, evaluations and workflows (issue #169)

`internal/tui/structured.go` adds a presentation-only v0.8 screen
(`newsroom tui --data-root <dir>`, opened with `d` from the run list).
The screen holds the `StructuredService` interface, display DTOs and the
Model/rendering state machine — **no business logic**: the application
layer (`cmd/newsroom/tui_structured.go`) assembles the DTOs from the
persisted artifacts (`*-dataset-*.json`, `dataset-validation-*.json`,
`recipe-eval-*.json`, `dataset-diff-*.json`, `workflow-state-*.json`)
and the local services (recommendation, analytics).

Sections: **datasets** (paginated rows, 12 per page, filter with `/`,
provenance rendered only on demand with `p`), **findings** (completeness
findings for the selected dataset), **evaluations**, **recommend**
(advisory ranking for a typed topic), **workflows** (child-run progress
per step), **trends** (newest dataset comparison, counts and row
outcomes, "descriptive only"), **analytics** (local metrics summary,
"no telemetry").

Safety rules honoured:

- **Recommendations require confirmation**: `enter` arms an explicit
  yes/no modal; only a confirmed run starts a background run. Declining
  runs nothing. Recommendations never auto-execute.
- Large datasets are **paginated and filtered**, never rendered in full.
- Provenance is shown **on demand** (the `p` toggle).
- Unreadable artifacts are skipped, never fatal; a missing `--data-root`
  simply removes the `d` entry point (graceful degradation, like the
  memory screen).

## Release gate: offline E2E suite (issue #170)

`tests/e2e_v08_test.go` is the v0.8 release gate: a deterministic, fully
offline suite (scripted LLM responses, fixture evidence, isolated SQLite
stores, the real binary for the compatibility scenarios). Scenario map:

| # | Scenario | Test |
|---|----------|------|
| 1 | recipe declares dataset | `TestE2E_v08_RecipeDeclaresDataset` |
| 2 | research extracts rows | `TestE2E_v08_ResearchExtractsRows` |
| 3 | validation catches missing required row | `TestE2E_v08_ValidationCatchesMissingRequired` |
| 4 | follow-up fills gap | `TestE2E_v08_FollowUpFillsGap` |
| 5 | completeness gate passes (missing artifact = FAIL) | `TestE2E_v08_CompletenessGate` |
| 6 | one output unit per row | `TestE2E_v08_OneOutputUnitPerRow` |
| 7 | recipe golden-case evaluation | `TestE2E_v08_GoldenCaseEvaluation` |
| 8 | recommendation suggests correct recipe | `TestE2E_v08_RecommendationSuggestsCorrectRecipe` |
| 9 | user chooses alternative recipe (explicit) | `TestE2E_v08_UserChoosesAlternativeRecipe` |
| 10 | multi-recipe workflow shares sources | `TestE2E_v08_WorkflowSharesSources` |
| 11 | child recipe partial failure/resume | `TestE2E_v08_WorkflowPartialFailureResume` |
| 12 | dataset comparison | `TestE2E_v08_DatasetComparison` |
| 13 | analytics metrics | `TestE2E_v08_AnalyticsMetrics` |
| 14 | v0.7 memory compatibility | `TestE2E_v08_V07MemoryCompatible` |
| 15 | v0.6 publishing compatibility | `TestE2E_v08_V06PublishingCompatible` |

Operator documentation for the eight v0.8 surfaces lives in the sections
above: datasets and the recipe schema extension (Structures), extraction
(#157), validation/completeness (#158, #160), the evaluation framework
(#162, #163), recommendations (#164), workflows (#165, #166), comparisons
(#167) and analytics (#168).

## What is deliberately NOT here

- **No domain concepts.** No league, position, roster or sport vocabulary; fields are named keys, entities are kind/name pairs.
- **No expressions or executable logic in configuration.** Rules are declared as plain data (fields, keys, counts, order, groups, dependencies) and interpreted by the generic engine.

Related documents:

- [`contracts-v0.7.md`](contracts-v0.7.md) — the editorial memory contracts datasets may cite for entity stable IDs
- [`contracts-v0.4.md`](contracts-v0.4.md) — the verification pipeline the dataset provenance references (sources, claims)
- [`memory-and-learning-v0.7.md`](memory-and-learning-v0.7.md) — the memory learning loop the dataset artifact will feed
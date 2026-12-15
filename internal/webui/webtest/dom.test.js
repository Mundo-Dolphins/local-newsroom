/**
 * The DOM-free helpers of `core/dom.js` (issue #178).
 *
 * `core/dom.js` builds elements, which needs a browser — but a few of its
 * helpers are pure, and one of them carries a contract that is easy to break:
 * the API sends timestamps as strings, so a duration computed from them has to
 * parse before it subtracts.
 */

import assert from "node:assert/strict";
import test from "node:test";

import { runDuration } from "/assets/core/dom.js";

const START = "2026-12-15T12:00:00Z";

test("a finished run is measured from its finish", () => {
  assert.equal(runDuration({ started_at: START, finished_at: "2026-12-15T12:04:00Z" }), "4m 00s");
});

test("a run still going is measured until now", () => {
  const running = runDuration({ started_at: new Date(Date.now() - 65_000).toISOString(), status: "running" });
  assert.match(running, /^1m 0[0-9]s$/);
});

test("a run that stopped without a finish falls back to its last update", () => {
  assert.equal(
    runDuration({ started_at: START, status: "failed", updated_at: "2026-12-15T12:02:30Z" }),
    "2m 30s",
  );
});

test("no start, or no parseable one, is no duration", () => {
  assert.equal(runDuration({}), "");
  assert.equal(runDuration(null), "");
  assert.equal(runDuration({ started_at: "" }), "");
  assert.equal(runDuration({ started_at: "not a date" }), "");
  assert.equal(runDuration({ started_at: START, updated_at: "not a date" }), "");
});

test("a second is a second, not a minute", () => {
  assert.equal(runDuration({ started_at: START, finished_at: "2026-12-15T12:00:09Z" }), "9s");
});
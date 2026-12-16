/**
 * The status bar's model of the environment (issue #191).
 *
 * The claims the label makes are the ones worth testing: it must not call a
 * configured backend working, must not omit that a backend bills per request,
 * and must put a failed check ahead of the billing note.
 */

import test from "node:test";
import assert from "node:assert/strict";

import { INFO_UNAVAILABLE, NOT_CONFIGURED, searchStatusLabel } from "/assets/core/status.js";

test("an unconfigured environment says so rather than naming a backend", () => {
  assert.equal(searchStatusLabel({ search_configured: false }), NOT_CONFIGURED);
  // A payload with no search facts at all is the same case, not a crash.
  assert.equal(searchStatusLabel({}), NOT_CONFIGURED);
  assert.equal(searchStatusLabel(undefined), NOT_CONFIGURED);
});

test("a configured backend is described as configured, not as working", () => {
  // No check has been recorded: the label must not imply the backend was
  // reached, because "configured" and "working" are different claims.
  assert.equal(
    searchStatusLabel({ search_configured: true, search_provider: "searxng" }),
    "Search searxng configured",
  );
  // An older server that reports no provider name still gets a readable label.
  assert.equal(
    searchStatusLabel({ search_configured: true }),
    "Search search configured",
  );
});

test("a recorded check changes the claim", () => {
  assert.equal(
    searchStatusLabel({ search_configured: true, search_provider: "searxng", search_check: { ok: true } }),
    "Search searxng checked ok",
  );
  // A pass that is not clean keeps its qualifier.
  assert.equal(
    searchStatusLabel({
      search_configured: true,
      search_provider: "searxng",
      search_check: { ok: true, status: "degraded" },
    }),
    "Search searxng checked ok, degraded",
  );
  // A bare "ok" status is not a qualifier worth repeating.
  assert.equal(
    searchStatusLabel({
      search_configured: true,
      search_provider: "searxng",
      search_check: { ok: true, status: "ok" },
    }),
    "Search searxng checked ok",
  );
  assert.equal(
    searchStatusLabel({
      search_configured: true,
      search_provider: "scrapping-service",
      search_check: { ok: false, status: "unreachable" },
    }),
    "Search scrapping-service check failed (unreachable)",
  );
});

test("a chain that bills per request says so", () => {
  assert.equal(
    searchStatusLabel({ search_configured: true, search_provider: "brave", search_paid: true }),
    "Search brave configured — bills per request",
  );
  assert.equal(
    searchStatusLabel({
      search_configured: true,
      search_provider: "mojeek",
      search_paid: true,
      search_check: { ok: true },
    }),
    "Search mojeek checked ok — bills per request",
  );
  // The field is omitted when false, and an absent field is not a bill.
  assert.equal(
    searchStatusLabel({ search_configured: true, search_provider: "searxng" }),
    "Search searxng configured",
  );
});

test("a failed check outranks the billing note", () => {
  // The run will not spend money if it cannot search, and the operator's
  // problem here is the failure.
  const label = searchStatusLabel({
    search_configured: true,
    search_provider: "brave",
    search_paid: true,
    search_check: { ok: false, status: "unauthenticated" },
  });
  assert.equal(label, "Search brave check failed (unauthenticated)");
  assert.ok(!label.includes("bills"), "a failing check should not be softened by the cost note");
});

test("the unreachable-server label is the shell's, not the search model's", () => {
  // Distinct strings: "search is not configured" and "we could not ask" are
  // different facts, and collapsing them would send an operator to the wrong
  // settings page.
  assert.equal(INFO_UNAVAILABLE, "Info unavailable");
  assert.notEqual(INFO_UNAVAILABLE, NOT_CONFIGURED);
});
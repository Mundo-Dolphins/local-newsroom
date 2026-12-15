/**
 * The publication model of the review page (issue #179).
 *
 * These are the rules the ticket states, tested without a browser: the dry
 * run is always available, publishing needs a confirmation the dry run is not,
 * an action the server refuses is absent rather than disabled, a rejection
 * only exists while an approval is in force, and credentials never appear.
 */

import test from "node:test";
import assert from "node:assert/strict";

import {
  ACTIONS,
  MAX_NOTE,
  approvalInForce,
  approvalLines,
  artifactKindForPath,
  availableActions,
  boundedNote,
  confirmationModel,
  planFactRows,
  receiptRows,
} from "/assets/core/publication.js";

/** A ready run with two rehearsed destinations. */
function readyState(extra) {
  return {
    run_id: "run-1",
    ready: true,
    approvable: true,
    resumable: false,
    plans: [
      {
        plan_id: "p1",
        key: "hugo",
        destination: "https://example.test",
        status: "planned",
        artifact_path: "output/article.md",
        artifact_digest: "sha256:abc",
        artifact_size: 1200,
        facts: { path: "content/news/dolphins.md", site: "https://example.test", draft: "false" },
        targets: [{ id: "site", name: "Hugo site", status: "planned", preview_ok: true }],
      },
      {
        plan_id: "p2",
        key: "bluesky",
        destination: "@dolphins.example",
        status: "planned",
        artifact_path: "output/thread.md",
        artifact_digest: "sha256:def",
        artifact_size: 400,
        facts: { posts: "3", handle: "@dolphins.example" },
        targets: [{ id: "thread", name: "Bluesky thread", status: "planned", preview_ok: true }],
      },
    ],
    ...extra,
  };
}

test("the dry run is always offered, and nothing else without a reason", () => {
  const actions = availableActions(readyState());
  assert.deepEqual(actions, [ACTIONS.rehearse, ACTIONS.approve]);
});

test("an action the server refuses is absent, not disabled", () => {
  const actions = availableActions(readyState({ approvable: false, approve_blocker: "content is stale" }));
  assert.deepEqual(actions, [ACTIONS.rehearse]);
  // The blocker is the server's own words; the page shows them where it says
  // the action is unavailable, and never renders a dead button.
  assert.equal(readyState({ approvable: false }).approve_blocker, undefined);
});

test("cancel appears only while a cycle is in flight", () => {
  assert.ok(availableActions(readyState({ in_flight: "run-1" })).includes(ACTIONS.cancel));
  assert.ok(!availableActions(readyState()).includes(ACTIONS.cancel));
});

test("resume appears only when the run is resumable", () => {
  assert.ok(availableActions(readyState({ resumable: true })).includes(ACTIONS.resume));
  assert.ok(!availableActions(readyState()).includes(ACTIONS.resume));
});

test("reject appears only while an approval is in force", () => {
  assert.ok(!availableActions(readyState()).includes(ACTIONS.reject));

  const granted = readyState();
  granted.plans[0].approval_status = "granted";
  granted.plans[0].approval_by = "operator";
  assert.ok(availableActions(granted).includes(ACTIONS.reject));

  // A revoked or stale approval authorizes nothing, so there is nothing to
  // withdraw: offering the control would be a lie.
  for (const status of ["revoked", "stale"]) {
    const closed = readyState();
    closed.plans[0].approval_status = status;
    assert.equal(approvalInForce(closed.plans[0]), false);
    assert.ok(!availableActions(closed).includes(ACTIONS.reject));
  }
});

test("a plan with no approval is not in force", () => {
  assert.equal(approvalInForce({}), false);
  assert.equal(approvalInForce({ approval_status: "" }), false);
  assert.equal(approvalInForce(null), false);
  assert.equal(approvalInForce({ approval_status: "granted" }), true);
});

test("the approval record is shown as lines", () => {
  const lines = approvalLines({
    approval_by: "operator",
    approval_method: "web",
    approval_status: "granted",
    approval_note: "ship it",
    approval_effective: true,
  });
  assert.deepEqual(lines, [
    ["Approved by", "operator"],
    ["Method", "web"],
    ["Status", "granted"],
    ["Note", "ship it"],
    ["Binds", "the current content"],
  ]);
  assert.deepEqual(approvalLines({}), []);
  assert.deepEqual(approvalLines(null), []);
});

test("the confirmation shows exactly what will be written or posted", () => {
  const model = confirmationModel(readyState(), "ship it");
  assert.deepEqual(model.blockers, []);
  assert.equal(model.groups.length, 2);

  const site = model.groups[0];
  assert.equal(site.label, "hugo");
  assert.equal(site.destination, "https://example.test");
  const rows = new Map(site.rows);
  assert.equal(rows.get("File in the project"), "content/news/dolphins.md");
  assert.equal(rows.get("Site"), "https://example.test");
  assert.equal(rows.get("Content"), "output/article.md");
  assert.equal(rows.get("Digest"), "sha256:abc");
  assert.equal(rows.get("Size"), "1200 bytes");

  const thread = model.groups[1];
  const threadRows = new Map(thread.rows);
  assert.equal(threadRows.get("Posts"), "3");
  assert.equal(threadRows.get("Account"), "@dolphins.example");
});

test("the confirmation names what blocks it", () => {
  const notReady = confirmationModel(readyState({ ready: false, ready_reason: "final check failed" }));
  assert.ok(notReady.blockers.includes("final check failed"));

  const inFlight = confirmationModel(readyState({ in_flight: "run-1" }));
  assert.ok(inFlight.blockers.some((b) => b.includes("already running")));

  const stale = readyState();
  stale.plans[0].content_stale = true;
  assert.ok(confirmationModel(stale).blockers.some((b) => b.includes("changed after the plan was baselined")));

  const gone = readyState();
  gone.plans[0].content_unavailable = true;
  const model = confirmationModel(gone);
  assert.ok(model.blockers.some((b) => b.includes("content file is gone")));
  // A destination whose content is gone is not offered for confirmation.
  assert.equal(model.groups.length, 1);

  assert.ok(confirmationModel(null).blockers.length > 0);
  assert.ok(confirmationModel({ ready: true, plans: [] }).blockers.length > 0);
});

test("a failed rehearsal is shown as an issue, not hidden", () => {
  const state = readyState();
  state.plans[1].targets[0].preview_ok = false;
  state.plans[1].targets[0].preview_details = "the thread has an empty post";
  state.plans[1].targets[0].preview_issues = ["post 3 exceeds the limit"];
  const model = confirmationModel(state);
  assert.deepEqual(model.groups[1].issues, ["the thread has an empty post", "post 3 exceeds the limit"]);
});

test("receipts are the publisher's own", () => {
  const state = readyState();
  state.plans[0].targets[0].receipt_uri = "https://example.test/news/dolphins";
  state.plans[0].targets[0].receipt_record_id = "a1b2c3";
  state.plans[1].targets[0].receipt_uri = "at://did:plc:x/app.bsky.feed.post/3y";
  const rows = receiptRows(state);
  assert.equal(rows.length, 2);
  assert.deepEqual(rows[0], ["Hugo site", "https://example.test/news/dolphins", "a1b2c3"]);
  assert.deepEqual(rows[1], ["Bluesky thread", "at://did:plc:x/app.bsky.feed.post/3y", ""]);
  assert.deepEqual(receiptRows(readyState()), []);
  assert.deepEqual(receiptRows(null), []);
});

test("unknown facts are shown under their own name, never dropped", () => {
  const rows = planFactRows({ facts: { branch: "pages", zzz_custom: "value", empty: "" } });
  const map = new Map(rows);
  assert.equal(map.get("Branch"), "pages");
  assert.equal(map.get("Zzz custom"), "value");
  assert.equal(map.has("empty"), false);
  assert.deepEqual(planFactRows(null), []);
  assert.deepEqual(planFactRows({}), []);
});

test("the artifact kind comes from the content path, and nothing else", () => {
  assert.equal(artifactKindForPath("output/article.md"), "article");
  assert.equal(artifactKindForPath("output/thread.md"), "thread");
  assert.equal(artifactKindForPath("review.md"), "review");
  assert.equal(artifactKindForPath("output/../secret.txt"), null);
  assert.equal(artifactKindForPath(""), null);
  assert.equal(artifactKindForPath(undefined), null);
});

test("the note is bounded to what the server stores", () => {
  assert.equal(boundedNote("  ship it  "), "ship it");
  assert.equal(boundedNote("x".repeat(MAX_NOTE + 100)).length, MAX_NOTE);
  assert.equal(MAX_NOTE, 512);
});
/**
 * The store's three buckets (issue #176): in-memory state, session drafts and
 * persisted preferences. A blocked or missing storage must never break the app.
 */

import assert from "node:assert/strict";
import test from "node:test";

import { Prefs, bucket, createStore, createState, draftKey } from "/assets/core/store.js";

/** A Web Storage implementation with a Map underneath. */
function fakeStorage() {
  const map = new Map();
  return {
    map,
    getItem: (key) => (map.has(key) ? map.get(key) : null),
    setItem: (key, value) => map.set(key, String(value)),
    removeItem: (key) => map.delete(key),
  };
}

test("state caches a payload until it is invalidated", async () => {
  const state = createState();
  let calls = 0;
  const load = async () => {
    calls += 1;
    return { workspace: "/tmp/runs" };
  };
  assert.deepEqual(await state.once("info", load), { workspace: "/tmp/runs" });
  assert.deepEqual(await state.once("info", load), { workspace: "/tmp/runs" });
  assert.equal(calls, 1, "the second read is served from memory");

  state.invalidate("info");
  await state.once("info", load);
  assert.equal(calls, 2);

  state.set("runs", { runs: [] });
  assert.deepEqual(state.get("runs"), { runs: [] });
  state.invalidate();
  assert.equal(state.get("runs"), undefined);
});

test("a bucket round-trips values and keeps its keys apart", () => {
  const storage = fakeStorage();
  const prefs = bucket(storage, "newsroom.prefs.");
  const drafts = bucket(storage, "newsroom.draft.");

  assert.equal(prefs.get(Prefs.theme, "light"), "light", "a missing key falls back");
  prefs.set(Prefs.theme, "dark");
  prefs.set(Prefs.profile, "ana");
  drafts.set(draftKey("new-run"), { topic: "Dolphins" });

  assert.equal(prefs.get(Prefs.theme), "dark");
  assert.deepEqual(drafts.get(draftKey("new-run")), { topic: "Dolphins" });
  assert.equal(drafts.get(draftKey("other"), null), null);
  assert.equal(prefs.get(draftKey("new-run"), null), null, "the prefixes keep the buckets apart");

  prefs.remove(Prefs.theme);
  assert.equal(prefs.get(Prefs.theme, "light"), "light");
});

test("a bucket survives a corrupt or unparseable value", () => {
  const storage = fakeStorage();
  storage.setItem("newsroom.prefs.theme", "{not json");
  const prefs = bucket(storage, "newsroom.prefs.");
  assert.equal(prefs.get(Prefs.theme, "light"), "light", "corruption is not fatal");
});

test("a missing or blocked storage degrades to no persistence", () => {
  const blocked = {
    getItem() {
      throw new Error("blocked");
    },
    setItem() {
      throw new Error("blocked");
    },
    removeItem() {
      throw new Error("blocked");
    },
  };
  const prefs = bucket(blocked, "newsroom.prefs.");
  assert.equal(prefs.get(Prefs.theme, "light"), "light");
  assert.equal(prefs.set(Prefs.theme, "dark"), false, "a failed write is reported, not thrown");
  prefs.remove(Prefs.theme);

  const none = bucket(null, "newsroom.prefs.");
  assert.equal(none.get(Prefs.theme, "light"), "light");

  const store = createStore({ storage: null, session: undefined });
  store.prefs.set(Prefs.theme, "dark");
  assert.equal(store.prefs.get(Prefs.theme, "light"), "light");
  store.drafts.set(draftKey("new-run"), { topic: "x" });
  assert.deepEqual(store.drafts.get(draftKey("new-run"), {}), {});
  store.state.set("info", { workspace: "/w" });
  assert.deepEqual(store.state.get("info"), { workspace: "/w" });
});

test("the store keeps drafts per form and preferences across sessions", () => {
  const storage = fakeStorage();
  const session = fakeStorage();
  const store = createStore({ storage, session });

  store.drafts.set(draftKey("new-run"), { topic: "Week 9" });
  store.prefs.set(Prefs.recipe, "week-recap");

  // A navigation keeps the draft; a new tab (fresh session) keeps the prefs.
  const nextTab = createStore({ storage, session: fakeStorage() });
  assert.deepEqual(nextTab.drafts.get(draftKey("new-run"), {}), {});
  assert.equal(nextTab.prefs.get(Prefs.recipe), "week-recap");

  // And the draft survives a reload of the same tab.
  const sameTab = createStore({ storage, session });
  assert.deepEqual(sameTab.drafts.get(draftKey("new-run")), { topic: "Week 9" });
});
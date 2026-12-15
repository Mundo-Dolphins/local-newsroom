/**
 * The API client and the route table (issue #176): how a failure is reported
 * to the user, and which route answers which URL.
 */

import assert from "node:assert/strict";
import test from "node:test";

import { ApiError, createApi, eventsURL } from "/assets/core/api.js";
import { NOT_FOUND } from "/assets/core/router.js";
import { routes } from "/assets/routes.js";

/** A fetch stand-in that answers from a table of paths. */
function fakeFetch(responses) {
  const calls = [];
  const fn = async (url, options = {}) => {
    calls.push({ url, options });
    const entry = responses[url.split("?")[0]];
    if (!entry) {
      const body = { error: { code: "not_found", message: "no such endpoint" } };
      return { ok: false, status: 404, text: async () => JSON.stringify(body) };
    }
    return {
      ok: entry.status >= 200 && entry.status < 300,
      status: entry.status,
      text: async () => JSON.stringify(entry.body),
    };
  };
  return { fn, calls };
}

test("a successful response is returned as its body", async () => {
  const { fn, calls } = fakeFetch({
    "/api/v1/info": { status: 200, body: { workspace: "/tmp/runs" } },
  });
  const api = createApi({ fetchImpl: fn });
  const info = await api.get("/info");
  assert.deepEqual(info, { workspace: "/tmp/runs" });
  assert.equal(calls[0].url, "/api/v1/info");
});

test("query values are encoded and empties dropped", async () => {
  const { fn, calls } = fakeFetch({ "/api/v1/runs": { status: 200, body: { runs: [] } } });
  const api = createApi({ fetchImpl: fn });
  await api.get("/runs", { state: "running", profile: "", q: "a b" });
  assert.equal(calls[0].url, "/api/v1/runs?state=running&q=a%20b");
});

test("an error response becomes an ApiError the views can show", async () => {
  const { fn } = fakeFetch({
    "/api/v1/runs/run-1": { status: 404, body: { error: { code: "not_found", message: "no such run" } } },
    "/api/v1/runs": { status: 409, body: { error: { code: "in_flight", message: "busy" }, in_flight: { run_id: "run-0" } } },
  });
  const api = createApi({ fetchImpl: fn });

  const missing = await api.get("/runs/run-1").then(
    () => null,
    (err) => err,
  );
  assert.ok(missing instanceof ApiError);
  assert.equal(missing.status, 404);
  assert.equal(missing.code, "not_found");
  assert.equal(missing.message, "no such run");

  const busy = await api.post("/runs", { recipe: "week-recap" }).then(
    () => null,
    (err) => err,
  );
  assert.equal(busy.status, 409);
  assert.equal(busy.code, "in_flight");
  assert.deepEqual(busy.extra.in_flight, { run_id: "run-0" }, "the conflict carries the run in flight");
});

test("a body that is not the documented envelope is still reported", async () => {
  const fn = async () => ({ ok: false, status: 502, text: async () => "<html>gateway</html>" });
  const api = createApi({ fetchImpl: fn });
  const err = await api.get("/info").then(
    () => null,
    (e) => e,
  );
  assert.equal(err.status, 502);
  assert.ok(err.message.length > 0);
});

test("a POST sends JSON and the caller's query", async () => {
  const { fn, calls } = fakeFetch({ "/api/v1/recipes/week-recap/validate": { status: 200, body: { ok: true } } });
  const api = createApi({ fetchImpl: fn });
  await api.post("/recipes/week-recap/validate", { inputs: { week: 9 } }, { profile: "ana" });
  assert.equal(calls[0].options.method, "POST");
  assert.equal(calls[0].options.headers["Content-Type"], "application/json");
  assert.equal(calls[0].options.body, JSON.stringify({ inputs: { week: 9 } }));
  assert.equal(calls[0].url, "/api/v1/recipes/week-recap/validate?profile=ana");
});

test("the events URL is the run's stream", () => {
  assert.equal(eventsURL({ id: "run-1" }), "/api/v1/runs/run-1/events");
  assert.equal(
    eventsURL({ id: "run-1", events_url: "/api/v1/runs/run-1/events?from=3" }),
    "/api/v1/runs/run-1/events?from=3",
    "the server's own URL wins when it offers one",
  );
  assert.equal(eventsURL({ id: "run 1/2" }), "/api/v1/runs/run%201%2F2/events");
});

test("the route table answers every URL the app links to", () => {
  const paths = routes.map((route) => route.path);
  assert.equal(paths.at(-1), NOT_FOUND, "the catch-all is last, or nothing else is reached");
  assert.deepEqual(paths, [
    "/",
    "/runs/new",
    "/runs",
    "/runs/:id",
    "/runs/:id/review",
    "/runs/:id/artifacts/:kind",
    NOT_FOUND,
  ]);
  for (const route of routes) {
    if (route.redirect) {
      assert.equal(route.view, undefined, "a redirect has no view");
      assert.ok(route.redirect.startsWith("/"), "a redirect stays inside the app");
      continue;
    }
    assert.equal(typeof route.view, "function", `${route.path} must have a view`);
  }
});

test("the root route points at the new-run form", () => {
  assert.equal(routes[0].redirect, "/runs/new");
});
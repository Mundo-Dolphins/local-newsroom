/**
 * The router's rules (issue #176), tested without a browser: a fake location,
 * history and scroll position drive the same code the app runs.
 */

import assert from "node:assert/strict";
import test from "node:test";

import {
  NOT_FOUND,
  buildQuery,
  buildURL,
  createRouter,
  linkInterceptor,
  match,
  matchPath,
  normalizePath,
  parseQuery,
  splitURL,
} from "/assets/core/router.js";

/** A route table mirroring the app's, with views that record their name. */
function table() {
  return [
    { path: "/", redirect: "/runs/new" },
    { path: "/runs/new", view: () => "new" },
    { path: "/runs", view: () => "runs" },
    { path: "/runs/:id", view: () => "detail" },
    { path: "/runs/:id/review", view: () => "review" },
    { path: "/runs/:id/artifacts/:kind", view: () => "artifacts" },
    { path: NOT_FOUND, view: () => "not-found" },
  ];
}

/** A browser-shaped env the tests drive by hand. */
function fakeEnv(initial = "/") {
  const { pathname, search } = splitURL(initial);
  const state = {
    pathname,
    search,
    scrollY: 0,
    entries: [],
    listeners: new Map(),
  };
  const env = {
    location: {
      get pathname() {
        return state.pathname;
      },
      get search() {
        return state.search;
      },
    },
    history: {
      pushState(_s, _t, url) {
        const next = splitURL(url);
        state.pathname = next.pathname;
        state.search = next.search;
        state.entries.push({ type: "push", url });
      },
      replaceState(_s, _t, url) {
        const next = splitURL(url);
        state.pathname = next.pathname;
        state.search = next.search;
        state.entries.push({ type: "replace", url });
      },
    },
    scroll: {
      get y() {
        return state.scrollY;
      },
      set y(value) {
        state.scrollY = value;
      },
    },
    addListener(type, fn) {
      const list = state.listeners.get(type) || [];
      list.push(fn);
      state.listeners.set(type, list);
    },
  };
  return {
    env,
    state,
    /** Simulate the back/forward buttons. */
    popTo(url) {
      const next = splitURL(url);
      state.pathname = next.pathname;
      state.search = next.search;
      for (const fn of state.listeners.get("popstate") || []) fn();
    },
  };
}

test("normalizePath collapses trailing slashes and adds the root", () => {
  assert.equal(normalizePath(""), "/");
  assert.equal(normalizePath("/"), "/");
  assert.equal(normalizePath("/runs/"), "/runs");
  assert.equal(normalizePath("runs"), "/runs");
  assert.equal(normalizePath("/runs//"), "/runs");
});

test("parseQuery decodes values and keeps repeats", () => {
  assert.deepEqual(parseQuery(""), {});
  assert.deepEqual(parseQuery("?recipe=week-recap&profile=ana"), {
    recipe: "week-recap",
    profile: "ana",
  });
  assert.deepEqual(parseQuery("?q=a%20b+c"), { q: "a b c" });
  assert.deepEqual(parseQuery("?tag=a&tag=b"), { tag: ["a", "b"] });
  assert.deepEqual(parseQuery("?flag"), { flag: "" });
});

test("buildQuery drops empty values and round-trips", () => {
  assert.equal(buildQuery({}), "");
  assert.equal(buildQuery({ recipe: "week-recap", profile: "" }), "?recipe=week-recap");
  assert.equal(buildQuery({ q: "a b" }), "?q=a%20b");
  assert.equal(buildURL("/runs/new", { recipe: "week-recap" }), "/runs/new?recipe=week-recap");
});

test("splitURL separates the path from the query and drops the fragment", () => {
  assert.deepEqual(splitURL("/runs/new?recipe=x#top"), { pathname: "/runs/new", search: "?recipe=x" });
  assert.deepEqual(splitURL("/runs"), { pathname: "/runs", search: "" });
});

test("matchPath extracts parameters and refuses a different shape", () => {
  assert.deepEqual(matchPath("/runs/:id", "/runs/run-1"), { id: "run-1" });
  assert.deepEqual(matchPath("/runs/:id/artifacts/:kind", "/runs/run-1/artifacts/dossier"), {
    id: "run-1",
    kind: "dossier",
  });
  assert.equal(matchPath("/runs/:id", "/runs"), null);
  assert.equal(matchPath("/runs/:id", "/runs/a/b"), null, "a parameter never spans a segment");
  assert.equal(matchPath("/runs", "/RUNS"), null, "matching is case sensitive");
  assert.deepEqual(matchPath("/runs/:id", "/runs/run%201"), { id: "run 1" });
});

test("match resolves the first match and falls through to the catch-all", () => {
  const routes = table();
  assert.equal(match("/runs/new", routes).route.view(), "new");
  assert.equal(match("/runs/run-1", routes).route.view(), "detail");
  assert.equal(match("/runs/run-1/review", routes).route.view(), "review");
  assert.equal(match("/runs/run-1/artifacts/dossier", routes).route.view(), "artifacts");
  assert.equal(match("/nope", routes), null, "match() itself does not resolve the fallback");
  assert.equal(routes.find((r) => r.path === NOT_FOUND).view(), "not-found");
});

test("the root route redirects to the new-run form without piling up history", () => {
  const fake = fakeEnv("/");
  const rendered = [];
  const router = createRouter({
    routes: table(),
    env: fake.env,
    render: (location) => rendered.push(location.route.view()),
  });
  router.start();
  assert.deepEqual(rendered, ["new"], "the redirect renders the target view");
  assert.equal(fake.state.pathname, "/runs/new");
  assert.ok(
    fake.state.entries.every((e) => e.type === "replace"),
    "the redirect never pushes a history entry: the back button skips it",
  );
});

test("navigating pushes history and renders the matching view", () => {
  const fake = fakeEnv("/runs/new");
  const rendered = [];
  const router = createRouter({
    routes: table(),
    env: fake.env,
    render: (location) => rendered.push({ view: location.route.view(), params: location.params }),
  });
  router.start();
  router.navigate("/runs");
  router.navigate("/runs/run-9");
  router.navigate("/runs/run-9/artifacts/dossier?kind=dossier");
  assert.deepEqual(
    rendered.map((r) => r.view),
    ["new", "runs", "detail", "artifacts"],
  );
  assert.deepEqual(rendered[3].params, { id: "run-9", kind: "dossier" });
  assert.deepEqual(
    fake.state.entries.map((e) => e.type),
    ["replace", "push", "push", "push"],
  );
});

test("an unknown route renders the not-found view inside the shell", () => {
  const fake = fakeEnv("/runs/run-1/whatever");
  const rendered = [];
  const router = createRouter({
    routes: table(),
    env: fake.env,
    render: (location) => rendered.push(location.route.view()),
  });
  router.start();
  assert.deepEqual(rendered, ["not-found"]);
});

test("back and forward restore the scroll position of each URL", () => {
  const fake = fakeEnv("/runs");
  const views = [];
  const router = createRouter({
    routes: table(),
    env: fake.env,
    render: (location) => views.push(location.route.view()),
  });
  router.start();
  fake.state.scrollY = 320;
  router.navigate("/runs/run-4");
  assert.equal(fake.state.scrollY, 0, "a new view starts at the top");
  fake.state.scrollY = 180;
  fake.popTo("/runs");
  assert.equal(views.at(-1), "runs");
  assert.equal(fake.state.scrollY, 320, "going back lands where the reader was");
});

test("the live view keeps its query across a navigation", () => {
  const fake = fakeEnv("/runs/new");
  const locations = [];
  const router = createRouter({
    routes: table(),
    env: fake.env,
    render: (location) => locations.push(location),
  });
  router.start();
  router.navigate("/runs/new?recipe=week-recap&profile=ana");
  const last = locations.at(-1);
  assert.deepEqual(last.query, { recipe: "week-recap", profile: "ana" });
  assert.equal(last.pathname, "/runs/new");
});

test("setQuery refines the address bar without re-rendering the view", () => {
  const fake = fakeEnv("/runs/new");
  const locations = [];
  const router = createRouter({
    routes: table(),
    env: fake.env,
    render: (location) => locations.push(location),
  });
  router.start();
  assert.equal(locations.length, 1, "start renders once");

  const location = router.setQuery(buildURL("/runs/new", { recipe: "week-recap", profile: "ana" }));
  assert.deepEqual(location.query, { recipe: "week-recap", profile: "ana" });
  assert.equal(locations.length, 1, "the view is not rebuilt: the form keeps what the operator typed");
  assert.deepEqual(
    fake.state.entries.at(-1),
    { type: "replace", url: "/runs/new?recipe=week-recap&profile=ana" },
    "the URL is shared without piling up history",
  );
  assert.equal(router.current().query.recipe, "week-recap", "the rendered location follows the address bar");

  router.setQuery("/runs/new");
  assert.deepEqual(router.current().query, {}, "clearing the query is the same call");
});

test("a data-link click navigates in place; a modified click is left alone", () => {
  const fake = fakeEnv("/runs");
  const router = createRouter({ routes: table(), env: fake.env, render: () => {} });
  router.start();

  const visits = [];
  const root = {
    contains: () => true,
    listeners: [],
    addEventListener(type, fn) {
      this.listeners.push({ type, fn });
    },
    removeEventListener(type, fn) {
      this.listeners = this.listeners.filter((l) => !(l.type === type && l.fn === fn));
    },
  };
  const stop = linkInterceptor(root, {
    navigate: (url) => visits.push(url),
  });

  const click = (target, extra = {}) => {
    const event = {
      target,
      button: 0,
      defaultPrevented: false,
      preventDefault() {
        this.defaultPrevented = true;
      },
      ...extra,
    };
    root.listeners[0].fn(event);
    return event;
  };

  const anchor = (href) => {
    const node = {
      getAttribute: (name) => (name === "href" ? href : null),
      hasAttribute: () => false,
      closest: (selector) => (selector === "a[data-link]" ? node : null),
    };
    return node;
  };

  const inApp = click(anchor("/runs/run-1"));
  assert.deepEqual(visits, ["/runs/run-1"]);
  assert.equal(inApp.defaultPrevented, true, "the browser must not reload the document");

  click(anchor("https://example.com/runs"), { metaKey: true });
  assert.equal(visits.length, 1, "a new tab keeps the browser's behaviour");

  click(anchor("//example.com/runs"));
  assert.equal(visits.length, 1, "a protocol-relative URL is not an in-app link");

  click({ closest: () => null });
  assert.equal(visits.length, 1, "a click outside a link is ignored");

  stop();
  assert.deepEqual(root.listeners, [], "the interceptor is removable");
});
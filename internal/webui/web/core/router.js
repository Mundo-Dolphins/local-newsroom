/**
 * A tiny client-side router built on the History API (issue #176).
 *
 * There is no hash routing and no framework: the router matches the current
 * pathname against a route table, hands the match to a render callback, and
 * keeps the browser's own back/forward stack. Everything that touches the DOM
 * or `window` lives behind the `env` argument, so the matching rules can be
 * tested in Node without a browser (web/test/router.test.js).
 *
 * A route is either
 *
 *   { path: "/runs/:id", view }            — renders `view`
 *   { path: "/", redirect: "/runs/new" }   — replaces the history entry
 *
 * A view is a function `view(ctx)` returning `{ el, destroy? }`; the router
 * calls `destroy()` before rendering the next view, which is how a view stops
 * the subscriptions it took (the shared live connection, timers).
 */

/** Parameter segment: ":id", ":kind". */
const PARAM = /^:([A-Za-z_][A-Za-z0-9_]*)$/;

/** The catch-all route: it matches anything the table above did not. */
export const NOT_FOUND = "*";

/** Normalise a path for matching: a single trailing slash, an empty root. */
export function normalizePath(path) {
  const trimmed = String(path || "/").replace(/\/+$/, "");
  if (!trimmed || trimmed === "") return "/";
  return trimmed.startsWith("/") ? trimmed : "/" + trimmed;
}

/** Parse a query string into a plain object. Repeated keys become arrays. */
export function parseQuery(search) {
  const out = {};
  const raw = String(search || "").replace(/^\?/, "");
  if (!raw) return out;
  for (const pair of raw.split("&")) {
    if (!pair) continue;
    const eq = pair.indexOf("=");
    const key = decodeURIComponent(eq < 0 ? pair : pair.slice(0, eq));
    const value = eq < 0 ? "" : decodeURIComponent(pair.slice(eq + 1).replace(/\+/g, " "));
    if (key in out) {
      out[key] = Array.isArray(out[key]) ? [...out[key], value] : [out[key], value];
    } else {
      out[key] = value;
    }
  }
  return out;
}

/** Build a query string from a plain object; empty objects give "". */
export function buildQuery(values) {
  const parts = [];
  for (const [key, value] of Object.entries(values || {})) {
    if (value === undefined || value === null || value === "") continue;
    for (const item of Array.isArray(value) ? value : [value]) {
      parts.push(`${encodeURIComponent(key)}=${encodeURIComponent(item)}`);
    }
  }
  return parts.length ? `?${parts.join("&")}` : "";
}

/** Join a path and a query into one URL. */
export function buildURL(path, query) {
  const q = typeof query === "string" ? query : buildQuery(query);
  return normalizePath(path) + q;
}

/**
 * Match one pathname against a route pattern. Returns the parameters, or null
 * when the shapes differ. Patterns never match across segments, so
 * "/runs/:id" does not match "/runs/a/b".
 */
export function matchPath(pattern, pathname) {
  const want = normalizePath(pattern).split("/").filter(Boolean);
  const got = normalizePath(pathname).split("/").filter(Boolean);
  if (want.length !== got.length) return null;
  const params = {};
  for (let i = 0; i < want.length; i += 1) {
    const piece = PARAM.exec(want[i]);
    if (piece) {
      if (!got[i]) return null;
      params[piece[1]] = decodeURIComponent(got[i]);
      continue;
    }
    if (want[i] !== got[i]) return null;
  }
  return params;
}

/**
 * Resolve a pathname against the route table. The first match wins, so a
 * specific route must come before the catch-all.
 */
export function match(pathname, routes) {
  for (const route of routes) {
    if (route.path === NOT_FOUND) continue;
    const params = matchPath(route.path, pathname);
    if (params) return { route, params };
  }
  return null;
}

/** The browser env the router uses by default. */
export function browserEnv(win = globalThis) {
  return {
    location: {
      get pathname() {
        return win.location.pathname;
      },
      get search() {
        return win.location.search;
      },
    },
    history: {
      pushState: (state, unused, url) => win.history.pushState(state, "", url),
      replaceState: (state, unused, url) => win.history.replaceState(state, "", url),
    },
    scroll: {
      get y() {
        return win.scrollY;
      },
      set y(value) {
        win.scrollTo(0, value);
      },
    },
    addListener: (type, fn) => win.addEventListener(type, fn),
  };
}

/** Split a URL into its normalised pathname and its query string. */
export function splitURL(url) {
  const clean = String(url || "/").split("#")[0];
  const q = clean.indexOf("?");
  if (q < 0) return { pathname: normalizePath(clean), search: "" };
  return { pathname: normalizePath(clean.slice(0, q)), search: clean.slice(q) };
}

/**
 * Create the router. `render(location)` is called for every navigation with
 * `{ path, pathname, query, route, params, replace }` or null when nothing
 * matched and no catch-all route exists.
 *
 * The router owns scroll restoration: the position of every visited URL is
 * remembered for the session, so going back lands where the reader was, and a
 * forward navigation starts at the top.
 */
export function createRouter({ routes, env = browserEnv(), render }) {
  const positions = new Map();
  let current = null;
  let started = false;

  function read() {
    return {
      pathname: normalizePath(env.location.pathname),
      search: env.location.search || "",
    };
  }

  function locate() {
    const { pathname, search } = read();
    const found = match(pathname, routes);
    return {
      pathname,
      search,
      query: parseQuery(search),
      route: found ? found.route : routes.find((r) => r.path === NOT_FOUND) || null,
      params: found ? found.params : {},
      matched: Boolean(found),
    };
  }

  function commit(location, { replace = false } = {}) {
    if (current) positions.set(current.key, env.scroll.y);
    const key = location.pathname + location.search;
    current = { ...location, key };
    if (location.route && location.route.redirect) {
      // A redirect replaces the history entry: "/" must not pile up in the
      // back stack.
      commitAt(location.route.redirect, { replace: true });
      return;
    }
    render(current);
    const saved = positions.get(key);
    if (saved === undefined) {
      env.scroll.y = 0;
    } else {
      env.scroll.y = saved;
    }
  }

  function commitAt(url, options) {
    const { pathname, search } = splitURL(url);
    const found = match(pathname, routes);
    const location = {
      pathname,
      search,
      query: parseQuery(search),
      route: found ? found.route : routes.find((r) => r.path === NOT_FOUND) || null,
      params: found ? found.params : {},
      matched: Boolean(found),
    };
    const state = { newsroom: pathname };
    if (options.replace) env.history.replaceState(state, "", url);
    else env.history.pushState(state, "", url);
    commit(location, options);
  }

  function handlePop() {
    const { pathname, search } = read();
    const found = match(pathname, routes);
    const location = {
      pathname,
      search,
      query: parseQuery(search),
      route: found ? found.route : routes.find((r) => r.path === NOT_FOUND) || null,
      params: found ? found.params : {},
      matched: Boolean(found),
    };
    current = null; // the position was already saved when we navigated away
    commit(location);
  }

  return {
    /** Render whatever the address bar says, without touching the history. */
    start() {
      if (started) return;
      started = true;
      env.addListener("popstate", handlePop);
      const { pathname, search } = read();
      commitAt(pathname + search, { replace: true });
    },
    /** Navigate within the app. `replace` reuses the current history entry. */
    navigate(url, options) {
      commitAt(url, options || {});
    },
    /**
     * Rewrite the address bar without re-rendering: for a view whose query is
     * a refinement of the same page (`?recipe=…`), so the URL stays
     * shareable while the form keeps the values the operator is typing.
     * The view is not torn down, which is the whole point.
     */
    setQuery(url) {
      const { pathname, search } = splitURL(url);
      const found = match(pathname, routes);
      const location = {
        pathname,
        search,
        query: parseQuery(search),
        route: found ? found.route : routes.find((r) => r.path === NOT_FOUND) || null,
        params: found ? found.params : {},
        matched: Boolean(found),
      };
      env.history.replaceState({ newsroom: pathname }, "", url);
      current = { ...location, key: pathname + search };
      return location;
    },
    /** The location currently rendered. */
    current() {
      return current;
    },
    /** Remember where the reader was, for the next back/forward. */
    rememberPosition(key, y) {
      positions.set(key, y);
    },
  };
}

/**
 * Bind in-app links to the router: a click on an `<a data-link>` navigates
 * instead of reloading the document, which is what makes the views change in
 * place. Modified clicks (cmd/ctrl/middle) keep the browser's own behaviour.
 */
export function linkInterceptor(root, router) {
  function onClick(event) {
    if (event.defaultPrevented || event.button !== 0) return;
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    const anchor = event.target.closest?.("a[data-link]");
    if (!anchor || !root.contains(anchor)) return;
    const href = anchor.getAttribute("href") || "";
    if (!href.startsWith("/") || href.startsWith("//")) return;
    if (anchor.target && anchor.target !== "_self") return;
    if (anchor.hasAttribute("download")) return;
    event.preventDefault();
    const url = href + (anchor.getAttribute("data-query") || "");
    router.navigate(url);
  }
  root.addEventListener("click", onClick);
  return () => root.removeEventListener("click", onClick);
}
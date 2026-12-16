/**
 * The application shell (issue #176): navigation, the status bar fed by
 * /api/v1/info, the theme, and the router that renders views in place.
 *
 * The shell is the only part of the app that lives in the document; every view
 * renders into <main id="main"> and is torn down (its subscriptions released)
 * before the next one is built. That is what makes navigation a view change
 * instead of a page load.
 */

import { el, mount } from "/assets/core/dom.js";
import { api, store, reportLiveStatus } from "/assets/core/context.js";
import { createRouter, linkInterceptor, browserEnv } from "/assets/core/router.js";
import { Prefs } from "/assets/core/store.js";
import { routes } from "/assets/routes.js";

const env = browserEnv();
const outlet = document.getElementById("main");
const statusBar = document.getElementById("status");
const liveBar = document.getElementById("live");
const themeButton = document.getElementById("theme");

/** The view currently rendered, and its teardown. */
let currentView = null;

/** The router. Views navigate through the `navigate` they are given. */
export const router = createRouter({
  routes,
  env,
  render(location) {
    renderView(location);
  },
});

linkInterceptor(document.body, router);
applyTheme(store.prefs.get(Prefs.theme, "light"));
themeButton.addEventListener("click", toggleTheme);
router.start();

/** Render one view into the outlet, releasing the previous one first. */
function renderView(location) {
  releaseCurrentView();
  mount(outlet, el("p", { className: "loading", text: "Loading…" }));

  const ctx = {
    api,
    store,
    params: location.params,
    query: location.query,
    pathname: location.pathname,
    navigate: (url, options) => router.navigate(url, options),
    /** Refine the current URL (a form's query) without re-rendering. */
    setQuery: (url) => router.setQuery(url),
    /** Set the document title, so the back button reads like a page. */
    setTitle(title) {
      document.title = title ? `${title} · Local Newsroom` : "Local Newsroom";
    },
    /** Report the live status of the run this view watches. */
    reportStatus: (status) => reportLiveStatus(status, liveBar),
    /** An error node built from an API error or anything else. */
    errorNode,
  };

  let built;
  try {
    built = location.route.view(ctx);
  } catch (error) {
    currentView = { el: el("div", {}, errorNode(error)) };
    mount(outlet, currentView.el);
    return;
  }
  currentView = built instanceof Node ? { el: built } : built || { el: el("div") };
  mount(outlet, currentView.el);
  markCurrentNav(location.pathname);
  // Move the focus with the view: a keyboard user lands on the new content
  // instead of having to tab back into the document.
  outlet.focus({ preventScroll: true });
}

/** Mark the navigation entry of the current route, for screen readers. */
function markCurrentNav(pathname) {
  for (const anchor of document.querySelectorAll(".nav a[data-link]")) {
    const href = anchor.getAttribute("href") || "";
    const active = pathname === href || (href !== "/" && pathname.startsWith(href + "/"));
    if (active) anchor.setAttribute("aria-current", "page");
    else anchor.removeAttribute("aria-current");
  }
}

function releaseCurrentView() {
  if (!currentView || typeof currentView.destroy !== "function") return;
  try {
    currentView.destroy();
  } catch (error) {
    console.error("view teardown failed", error);
  }
  currentView = null;
}

/** Fill the status bar from /api/v1/info; it is the app's environment. */
async function loadStatus() {
  try {
    const info = await api.get("/info");
    store.state.set("info", info);
    mount(
      statusBar,
      el("span", { className: "status-item", text: `Workspace ${info.workspace || ""}`.trim() }),
      el(
        "span",
        { className: `status-item ${info.llm_configured ? "ok" : "warn"}` },
        info.llm_configured ? `LLM ${info.llm_model || "configured"}` : "LLM not configured",
      ),
      el(
        "span",
        { className: `status-item ${info.search_configured ? "ok" : "warn"}` },
        searchStatusLabel(info),
      ),
    );
  } catch (error) {
    mount(statusBar, el("span", { className: "status-item warn", text: "Info unavailable" }));
    console.error("info", error);
  }
}

/**
 * Label the search environment item in the status bar.
 *
 * It names the backend a run would use and, when a check has been recorded,
 * whether that backend passed it. "Configured" and "working" are different
 * claims, and the bar is where an operator looks before starting a run.
 *
 * @param {object} info the /api/v1/info payload
 * @returns {string} the label
 */
function searchStatusLabel(info) {
  if (!info.search_configured) return "Search not configured";
  const provider = info.search_provider || "search";
  const check = info.search_check;
  if (!check) return `Search ${provider} configured`;
  if (check.ok) {
    const note = check.status && check.status !== "ok" ? `, ${check.status}` : "";
    return `Search ${provider} checked ok${note}`;
  }
  const status = check.status ? ` (${check.status})` : "";
  return `Search ${provider} check failed${status}`;
}

loadStatus();

/** Light/dark theme, remembered as a convenience. */
function applyTheme(theme) {
  const next = theme === "dark" ? "dark" : "light";
  document.documentElement.dataset.theme = next;
  themeButton.setAttribute("aria-pressed", String(next === "dark"));
  themeButton.textContent = next === "dark" ? "Light" : "Dark";
}

function toggleTheme() {
  const next = document.documentElement.dataset.theme === "dark" ? "light" : "dark";
  store.prefs.set(Prefs.theme, next);
  applyTheme(next);
}

/** An error node with the API's own message when there is one. */
export function errorNode(error) {
  const detail = error && error.code ? `${error.code}: ${error.message}` : String(error);
  return el("p", { className: "message message-error", role: "alert", text: detail });
}

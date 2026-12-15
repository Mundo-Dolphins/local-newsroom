/**
 * The shared singletons of the app (issue #176): the API client, the store and
 * the live-connection registry.
 *
 * They live in their own module so the shell and the views can both import
 * them without importing each other: a view never needs the router (it gets
 * `navigate` in its context), and the shell never needs a view.
 */

import { createApi } from "/assets/core/api.js";
import { badge } from "/assets/core/dom.js";
import { createLiveRegistry, browserEnv } from "/assets/core/live.js";
import { createStore } from "/assets/core/store.js";

export const env = browserEnv();

export const api = createApi();

export const store = createStore({
  storage: safeStorage(() => globalThis.localStorage),
  session: safeStorage(() => globalThis.sessionStorage),
});

/** One connection per run, shared by every view watching it. */
export const live = createLiveRegistry(env);

const LABELS = {
  idle: "",
  connecting: "Connecting to the run…",
  live: "Live",
  reconnecting: "Reconnecting…",
  disconnected: "Disconnected — the run keeps going; retrying…",
};

/**
 * Render the connection status of a live stream into a node. Views pass this to
 * the registry so a dropped connection is visible wherever the run is watched.
 */
export function reportLiveStatus(status, node) {
  if (!node) return;
  const text = LABELS[status] || "";
  node.replaceChildren();
  if (!text) return;
  node.append(badge(status === "live" ? "ok" : status, text));
}

/** Read a Web Storage implementation, tolerating a blocked one. */
export function safeStorage(get) {
  try {
    return get();
  } catch {
    return null;
  }
}
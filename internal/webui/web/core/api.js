/**
 * The API client (issue #176): one thin wrapper around fetch for /api/v1.
 *
 * It knows the error envelope and nothing else — no pipeline logic, no
 * caching. Every call is a plain request, so a view can be tested against a
 * fake `fetchImpl` without a server.
 */

import { buildQuery } from "/assets/core/router.js";

/** An API failure, carrying the envelope's code so a view can branch on it. */
export class ApiError extends Error {
  constructor(status, code, message, extra) {
    super(message || code || `request failed (${status})`);
    this.name = "ApiError";
    this.status = status;
    this.code = code || "error";
    this.extra = extra || null;
  }
}

/**
 * Create the API client. `base` defaults to the versioned API root the server
 * serves on the same origin.
 */
export function createApi({ fetchImpl, base = "/api/v1" } = {}) {
  const doFetch = fetchImpl || ((...args) => globalThis.fetch(...args));

  async function request(method, path, { query, body, signal } = {}) {
    const url = base + path + buildQuery(query);
    const init = { method, headers: { Accept: "application/json" } };
    if (signal) init.signal = signal;
    if (body !== undefined) {
      init.headers["Content-Type"] = "application/json";
      init.body = JSON.stringify(body);
    }
    const response = await doFetch(url, init);
    const text = await response.text();
    let payload = null;
    if (text) {
      try {
        payload = JSON.parse(text);
      } catch {
        payload = null;
      }
    }
    if (!response.ok) {
      const envelope = payload && payload.error ? payload.error : {};
      throw new ApiError(response.status, envelope.code, envelope.message, payload);
    }
    return payload;
  }

  return {
    get: (path, query, signal) => request("GET", path, { query, signal }),
    post: (path, body, query) => request("POST", path, { body, query }),
    /** The absolute URL of an API path, for links and the event stream. */
    url: (path, query) => base + path + buildQuery(query),
  };
}

/**
 * The URL of a run's event stream, derived the same way the server documents
 * it: the run's own `events_url`, or the well-known path when a fixture does
 * not carry one.
 */
export function eventsURL(run) {
  if (run && run.events_url) return run.events_url;
  return `/api/v1/runs/${encodeURIComponent(run && run.id ? run.id : "")}/events`;
}
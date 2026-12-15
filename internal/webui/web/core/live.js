/**
 * The shared live-connection layer (issue #176).
 *
 * One Server-Sent Events connection per run, shared by every view that is
 * watching it: views subscribe, and the connection is opened when the first
 * subscriber arrives and closed when the last one leaves. That is what keeps a
 * run updating while the operator moves around the app, and what stops the
 * server from being polled by five views at once.
 *
 * Reconnection is explicit rather than left to the browser: the connection
 * backs off exponentially (with jitter) and reports a status the app shell can
 * show, so a dropped connection is visible instead of silently frozen.
 *
 * The DOM-free parts (the backoff schedule, the state machine) take their
 * clock and their EventSource through `env`, so they are tested in Node
 * (web/test/live.test.js).
 */

/** Statuses the app shell renders. */
export const Status = {
  idle: "idle",
  connecting: "connecting",
  live: "live",
  reconnecting: "reconnecting",
  disconnected: "disconnected",
};

export const defaultBackoff = {
  base: 500,
  factor: 2,
  max: 15_000,
  jitter: 0.25,
};

/** The next delay, in milliseconds, for the n-th failed attempt. */
export function backoffDelay(attempt, options = defaultBackoff) {
  const { base, factor, max, jitter } = options;
  const raw = Math.min(base * Math.pow(factor, Math.max(0, attempt)), max);
  const spread = raw * jitter;
  // Deterministic when no random source is injected: tests keep control.
  const noise = options.random ? options.random() * spread - spread / 2 : 0;
  return Math.round(raw + noise);
}

/** The browser env: EventSource, timers and randomness. */
export function browserEnv(win = globalThis) {
  return {
    EventSource: win.EventSource,
    schedule: (fn, ms) => win.setTimeout(fn, ms),
    cancel: (handle) => win.clearTimeout(handle),
    random: () => win.Math.random(),
    online: () => win.navigator.onLine !== false,
  };
}

/**
 * Create a live connection for one URL. Nothing is opened until the first
 * subscriber arrives, and every subscriber receives every event.
 *
 * `onStatus(status)` reports the connection state so the shell can show
 * "disconnected"; it belongs to the connection, not to a subscriber.
 */
export function createLive({ url, env = browserEnv(), onStatus }) {
  const subscribers = new Set();
  let source = null;
  let status = Status.idle;
  let attempt = 0;
  let handle = null;
  let closed = false;
  let lastEventID = "";

  function setStatus(next) {
    if (status === next) return;
    status = next;
    if (onStatus) onStatus(status);
  }

  function open() {
    if (closed || source || subscribers.size === 0) return;
    setStatus(attempt === 0 ? Status.connecting : Status.reconnecting);
    const target = lastEventID ? `${url}&last_event_id=${encodeURIComponent(lastEventID)}` : url;
    source = new env.EventSource(target);
    source.addEventListener("open", () => {
      attempt = 0;
      setStatus(Status.live);
    });
    source.addEventListener("error", () => {
      // EventSource reconnects on its own only while the connection is open;
      // once it fails it stays closed, and this layer owns the retry.
      closeSource();
      scheduleReconnect();
    });
    for (const type of eventTypes()) {
      source.addEventListener(type, (message) => {
        if (message.lastEventId) lastEventId = message.lastEventId;
        for (const fn of [...subscribers]) fn(type, message.data);
      });
    }
  }

  function eventTypes() {
    return [
      "snapshot",
      "stage_started",
      "stage_finished",
      "stage_failed",
      "warning",
      "error",
      "artifact",
      "run",
      "stream_error",
    ];
  }

  function closeSource() {
    if (source) {
      source.close();
      source = null;
    }
  }

  function scheduleReconnect() {
    if (closed || subscribers.size === 0) return;
    const delay = backoffDelay(attempt, { ...defaultBackoff, random: env.random });
    attempt += 1;
    setStatus(Status.reconnecting);
    // A browser that went offline does not gain anything by retrying yet.
    if (env.online && !env.online()) {
      setStatus(Status.disconnected);
      if (env.schedule) {
        handle = env.schedule(() => {
          handle = null;
          open();
        }, delay);
      }
      return;
    }
    handle = env.schedule(() => {
      handle = null;
      open();
    }, delay);
  }

  return {
    /** Subscribe to the stream. The returned function unsubscribes. */
    subscribe(fn) {
      subscribers.add(fn);
      open();
      return () => {
        subscribers.delete(fn);
        if (subscribers.size === 0) {
          closeSource();
          if (handle && env.cancel) env.cancel(handle);
          handle = null;
          attempt = 0;
          setStatus(Status.idle);
        }
      };
    },
    /** How many views are watching this connection. */
    count() {
      return subscribers.size;
    },
    /** Close for good: no subscriber can bring it back. */
    close() {
      closed = true;
      closeSource();
      if (handle && env.cancel) env.cancel(handle);
      handle = null;
      setStatus(Status.idle);
    },
    status() {
      return status;
    },
    /** The attempts made since the last successful connection. */
    attempts() {
      return attempt;
    },
    url() {
      return url;
    },
  };
}

/**
 * The shared registry: one connection per URL, refcounted across views. A view
 * that leaves the page releases its subscription without knowing whether
 * another view is still watching the same run; the connection is dropped when
 * the last one does.
 */
export function createLiveRegistry(env) {
  const pool = new Map();
  return {
    /**
     * Subscribe to the stream of a URL, creating the connection on first use.
     * Returns the unsubscribe function; the connection is dropped with it when
     * nobody is left.
     */
    subscribe(url, { onEvent, onStatus } = {}) {
      let entry = pool.get(url);
      if (!entry) {
        entry = createLive({ url, env, onStatus });
        pool.set(url, entry);
      }
      const unsubscribe = entry.subscribe(onEvent || (() => {}));
      return () => {
        unsubscribe();
        if (entry.count() === 0) {
          entry.close();
          pool.delete(url);
        }
      };
    },
    /** The connection of a URL, for views that only report its status. */
    get(url) {
      return pool.get(url) || null;
    },
    closeAll() {
      for (const entry of pool.values()) entry.close();
      pool.clear();
    },
  };
}
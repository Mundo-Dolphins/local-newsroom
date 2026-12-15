/**
 * The runs list (issue #176).
 *
 * The list is a snapshot plus a subscription: when a run is in flight, the
 * view watches that run's event stream and refreshes the list when it changes,
 * so the operator sees progress without reloading. Polling stays available as
 * the fallback — the same state is one GET away — and the refresh stops when
 * the view is torn down or the tab is hidden.
 */

import { el, link, message, panel, table, when, badge, duration } from "/assets/core/dom.js";
import { eventsURL } from "/assets/core/api.js";

/** How long to wait between refreshes while a run is in flight. */
const POLL_MS = 5000;

export function runs(ctx) {
  ctx.setTitle("Runs");
  const host = el("div", { className: "view view-runs" });
  let controller = new AbortController();
  let unsubscribe = null;
  let timer = null;

  async function load() {
    let payload;
    try {
      payload = await ctx.api.get("/runs", undefined, controller.signal);
    } catch (error) {
      if (controller.signal.aborted) return;
      host.replaceChildren(message("error", error.message));
      return;
    }
    if (controller.signal.aborted) return;
    ctx.store.state.set("runs", payload);
    render(payload);
    watch(payload.in_flight);
  }

  function render(payload) {
    const rows = (payload.runs || []).map((run) => [
      link(`/runs/${encodeURIComponent(run.id)}`, run.topic || run.id),
      badge(run.status),
      when(run.updated_at),
      run.id === payload.in_flight ? badge("running", "in flight") : "",
    ]);
    host.replaceChildren(
      panel(
        "Runs",
        el(
          "div",
          { className: "actions" },
          link("/runs/new", "New run"),
          el("button", { type: "button", onclick: load }, "Refresh"),
        ),
        rows.length
          ? table(["Run", "Status", "Updated", ""], rows)
          : message("info", "No runs yet. Start one to see it here."),
      ),
    );
  }

  /** Keep the list current while a run executes, and only then. */
  function watch(inFlight) {
    if (unsubscribe) {
      unsubscribe();
      unsubscribe = null;
    }
    if (timer) {
      clearInterval(timer);
      timer = null;
    }
    if (!inFlight) return;
    unsubscribe = ctx.live.subscribe(eventsURL({ id: inFlight }), {
      onStatus: ctx.reportStatus,
      onEvent: () => load(),
    });
    timer = setInterval(() => {
      if (!controller.signal.aborted && !document.hidden) load();
    }, POLL_MS);
  }

  load();

  return {
    el: host,
    destroy() {
      controller.abort();
      if (unsubscribe) unsubscribe();
      if (timer) clearInterval(timer);
    },
  };
}

/** The duration of a run, for the list and the detail views. */
export function runDuration(run) {
  if (!run || !run.started_at) return "";
  const end = run.finished_at || (run.status === "running" ? Date.now() : Date.parse(run.updated_at));
  if (!end) return "";
  return duration(end - Date.parse(run.started_at));
}
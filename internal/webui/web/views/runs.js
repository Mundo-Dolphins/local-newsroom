/**
 * The runs list (issue #178).
 *
 * The list is the workspace at a glance: what ran, on what recipe and profile,
 * with which model, when, and whether it produced anything worth looking at.
 * Every row is a link, so a run is shareable and bookmarkable without a reload
 * (issue #176), and the status filter lives in the URL — a filtered list can be
 * shared the same way.
 *
 * The list is a snapshot plus a subscription: while a run is in flight the view
 * watches that run's event stream and refreshes when it changes, so progress is
 * visible without reloading. Polling stays as the fallback — the same state is
 * one GET away — and both stop when the view is torn down or the tab is hidden.
 */

import { el, link, message, panel, table, when, badge, runDuration } from "/assets/core/dom.js";
import { eventsURL } from "/assets/core/api.js";
import { buildQuery } from "/assets/core/router.js";

/** How long to wait between refreshes while a run is in flight. */
const POLL_MS = 5000;

/** The statuses the filter offers, in pipeline order. "" is every status. */
const STATUSES = ["", "running", "succeeded", "failed", "cancelled"];

/** The labels of the filter, so the list reads in the operator's words. */
const STATUS_LABELS = {
  "": "Every status",
  running: "Running",
  succeeded: "Succeeded",
  failed: "Failed",
  cancelled: "Cancelled",
};

export function runs(ctx) {
  ctx.setTitle("Runs");
  const host = el("div", { className: "view view-runs" });
  let controller = new AbortController();
  let unsubscribe = null;
  let timer = null;
  // The filter belongs to the URL: it starts wherever the link took us and
  // every change is written back, so the view is shareable and the back
  // button still works.
  let status = ctx.query.status || "";
  let inFlight = "";
  let last = null;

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
    last = payload;
    // The in-flight run is known before the first render, so its row carries
    // the badge from the start instead of one refresh late.
    inFlight = payload.in_flight || "";
    ctx.store.state.set("runs", payload);
    render();
    watch();
  }

  function render() {
    if (!last) return;
    const all = last.runs || [];
    const shown = status ? all.filter((run) => run.status === status) : all;
    host.replaceChildren(
      panel("Runs", toolbar(all.length, shown.length), shown.length ? table(headers(), shown.map(row)) : empty(all.length)),
    );
  }

  /** The filter, the refresh control and the count. `count` is how many rows show. */
  function toolbar(total, count) {
    const select = el(
      "select",
      {
        "aria-label": "Filter runs by status",
        onchange: (event) => {
          status = event.target.value;
          ctx.setQuery(`/runs${buildQuery({ status })}`);
          render();
        },
      },
      ...STATUSES.map((value) => el("option", { value, selected: value === status ? "" : null, text: STATUS_LABELS[value] })),
    );
    select.value = status;
    return el(
      "div",
      { className: "actions runs-toolbar" },
      link("/runs/new", "New run"),
      select,
      el("button", { type: "button", className: "button", onclick: () => load() }, "Refresh"),
      el("span", {
        className: "hint",
        text: total === count ? `${total} run${total === 1 ? "" : "s"}` : `${count} of ${total} runs`,
      }),
    );
  }

  function headers() {
    return ["Run", "Status", "Recipe", "Profile", "Model", "Started", "Updated", "Issues", ""];
  }

  function row(run) {
    const errors = run.errors || 0;
    const warnings = run.warnings || 0;
    return [
      el(
        "span",
        { className: "run-cell" },
        link(`/runs/${encodeURIComponent(run.id)}`, run.topic || run.id),
        el("span", { className: "run-id", text: run.id }),
      ),
      badge(run.status),
      dash(run.recipe),
      dash(run.profile),
      dash(run.model),
      when(run.started_at),
      el(
        "span",
        { className: "run-ago" },
        when(run.updated_at),
        runDuration(run) ? el("span", { className: "muted", text: ` · ${runDuration(run)}` }) : null,
      ),
      errors || warnings
        ? el(
            "span",
            { className: "issues" },
            errors ? badge("failed", `${errors} error${errors === 1 ? "" : "s"}`) : null,
            warnings ? badge("warning", `${warnings} warning${warnings === 1 ? "" : "s"}`) : null,
          )
        : dash(""),
      run.id === inFlight ? badge("running", "in flight") : "",
    ];
  }

  function empty(total) {
    if (total) return message("info", `No ${STATUS_LABELS[status].toLowerCase()} runs.`);
    return message("info", "No runs yet. Start one to see it here.");
  }

  /** Keep the list current while a run executes, and only then. */
  function watch() {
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

/** An empty cell, so a missing column reads as "none" rather than as blank. */
function dash(value) {
  return value ? value : el("span", { className: "muted", text: "—" });
}

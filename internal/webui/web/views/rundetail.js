/**
 * The run detail view (issue #176): the live view of the app.
 *
 * It renders the run's state from GET /api/v1/runs/{id} and keeps it current
 * through the shared event stream, so the operator watches the stages move
 * while they are here — and the run keeps moving when they leave, because the
 * stream is detached from the page.
 *
 * The API stays the single source of truth: an event is a hint to refetch,
 * never a state of its own. A client that missed events, or that reconnects,
 * converges on the same view.
 */

import {
  el,
  fields,
  link,
  message,
  panel,
  table,
  when,
  badge,
} from "/assets/core/dom.js";
import { eventsURL } from "/assets/core/api.js";

export function runDetail(ctx) {
  ctx.setTitle("Run");
  const id = ctx.params.id;
  const host = el("div", { className: "view view-run-detail" });
  let controller = new AbortController();
  let unsubscribe = null;
  let run = null;
  const log = [];

  async function load() {
    try {
      run = await ctx.api.get(`/runs/${encodeURIComponent(id)}`, undefined, controller.signal);
    } catch (error) {
      if (controller.signal.aborted) return;
      host.replaceChildren(message("error", error.message));
      return;
    }
    if (controller.signal.aborted) return;
    ctx.setTitle(run.topic || id);
    render();
  }

  function render() {
    host.replaceChildren(
      header(),
      panel("Stages", stages()),
      panel("Logs", logs()),
      panel("Artifacts", artifacts()),
      panel("Metrics", metrics()),
    );
  }

  function header() {
    return panel(
      run.topic || run.id,
      fields([
        ["Status", badge(run.status)],
        ["Profile", run.profile || ""],
        ["Recipe", run.recipe || ""],
        ["Format", run.output_format || ""],
        ["Sources", `${run.sources_fetched || 0} of ${run.sources_attempted || 0}`],
        ["Started", when(run.started_at)],
        ["Updated", when(run.updated_at)],
        ["Resumable", run.resumable ? `yes — ${run.resume_reason || "interrupted"}` : "no"],
      ]),
      el(
        "div",
        { className: "actions" },
        link(`/runs/${encodeURIComponent(id)}/review`, "Review"),
        link(`/runs/${encodeURIComponent(id)}/artifacts/all`, "Artifacts"),
        run.resumable ? action("Resume", () => post("/resume")) : null,
        run.failed_stage
          ? action(`Retry ${run.failed_stage}`, () =>
              post(`/stages/${encodeURIComponent(run.failed_stage)}/retry`),
            )
          : null,
        run.status === "running" ? action("Cancel", () => post("/cancel")) : null,
        link("/runs", "All runs"),
      ),
      el("p", { className: "run-id", text: run.id }),
    );
  }

  function action(label, onClick) {
    return el("button", { type: "button", onclick: onClick }, label);
  }

  async function post(path) {
    try {
      await ctx.api.post(`/runs/${encodeURIComponent(id)}${path}`, {});
      await load();
    } catch (error) {
      mount(message("error", error.message), host.querySelector(".actions"));
    }
  }

  function stages() {
    return table(
      ["Stage", "Status", "Attempts", "Started", "Finished", "Error"],
      (run.stages || []).map((stage) => [
        stage.name,
        badge(stage.status, stage.status + (stage.skip_reason ? ` (${stage.skip_reason})` : "")),
        String(stage.attempts || 0),
        when(stage.started_at),
        when(stage.finished_at),
        stage.error || "",
      ]),
    );
  }

  function logs() {
    const warnings = (run.warnings || []).map((text) => el("li", { text }));
    const errors = (run.errors || []).map((text) => el("li", { className: "error", text }));
    if (!warnings.length && !errors.length && !log.length) {
      return message("info", "No warnings or errors.");
    }
    return el(
      "div",
      {},
      warnings.length ? el("ul", { className: "warnings" }, ...warnings) : null,
      errors.length ? el("ul", { className: "errors" }, ...errors) : null,
      log.length ? el("h3", { text: "Events" }) : null,
      eventLog(),
    );
  }

  function artifacts() {
    const rows = (run.artifacts || []).map((artifact) => [
      artifact.kind,
      el("code", { text: artifact.path }),
      String(artifact.size || 0),
      link(`/runs/${encodeURIComponent(id)}/artifacts/${encodeURIComponent(artifact.kind)}`, "View"),
    ]);
    return rows.length
      ? table(["Kind", "Path", "Bytes", ""], rows)
      : message("info", "No artifacts yet.");
  }

  function metrics() {
    return fields([
      ["Documents", String(run.documents || 0)],
      ["Claims", `${run.claims_supported || 0}/${run.claims_total || 0} supported`],
      ["Unresolved", String(run.claims_unresolved || 0)],
      ["Quality", run.quality_score === undefined ? "" : String(run.quality_score)],
      ["Final check", run.final_check || ""],
      ["Findings", String(run.findings || 0)],
      ["Publication", run.publication_status || "not published"],
    ]);
  }

  /** The events this view has seen, newest first: proof the stream is alive. */
  function eventLog() {
    if (!log.length) return "";
    return el(
      "ul",
      { className: "event-log" },
      ...log.slice(0, 12).map((entry) => el("li", { text: entry })),
    );
  }

  load();

  // The shared live connection: one stream for this run, released when the
  // operator leaves the view. The run itself is unaffected. Every event is a
  // hint to refetch — the API stays the single source of truth.
  unsubscribe = ctx.live.subscribe(eventsURL({ id }), {
    onStatus: ctx.reportStatus,
    onEvent: (type) => {
      log.unshift(`${new Date().toLocaleTimeString()} ${type}`);
      load();
    },
  });

  return {
    el: host,
    destroy() {
      controller.abort();
      if (unsubscribe) unsubscribe();
    },
  };
}

/** Mount a message inside a container without losing its other children. */
function mount(node, container) {
  if (!container) return;
  const existing = container.querySelector(".message");
  if (existing) existing.replaceWith(node);
  else container.prepend(node);
}
/**
 * The review view (issue #176): what the operator reads before publishing.
 *
 * The route exists now so a run can be linked, shared and bookmarked at
 * /runs/:id/review; the review bundle itself (claims, findings, the publish
 * action) is issue #179. Until then the view shows what the API already
 * reports, links the run's own review.md, and says plainly what is still
 * missing, instead of pretending.
 */

import { el, fields, link, message, panel, table, badge } from "/assets/core/dom.js";

export function review(ctx) {
  ctx.setTitle("Review");
  const id = ctx.params.id;
  const host = el("div", { className: "view view-review" });
  let controller = new AbortController();

  async function load() {
    let run;
    try {
      run = await ctx.api.get(`/runs/${encodeURIComponent(id)}`, undefined, controller.signal);
    } catch (error) {
      if (controller.signal.aborted) return;
      host.replaceChildren(message("error", error.message));
      return;
    }
    if (controller.signal.aborted) return;
    ctx.setTitle(`Review · ${run.topic || id}`);
    host.replaceChildren(
      panel(
        `Review · ${run.topic || id}`,
        fields([
          ["Status", badge(run.status)],
          ["Final check", run.final_check || "not run"],
          ["Quality", run.quality_score === undefined ? "" : String(run.quality_score)],
          ["Findings", String(run.findings || 0)],
          ["Claims", `${run.claims_supported || 0}/${run.claims_total || 0} supported`],
          ["Unresolved", String(run.claims_unresolved || 0)],
          ["Publication", run.publication_status || "not published"],
        ]),
        el(
          "div",
          { className: "actions" },
          link(`/runs/${encodeURIComponent(id)}`, "Run detail"),
          link(`/runs/${encodeURIComponent(id)}/artifacts/all`, "Artifacts"),
          // The review bundle the run wrote, rendered by the artifact viewer.
          link(`/runs/${encodeURIComponent(id)}/artifacts/review`, "review.md"),
        ),
        run.status === "succeeded"
          ? null
          : message("info", "This run has not succeeded yet; there is nothing to review."),
      ),
      panel("Claims", claims(run)),
      panel(
        "Publishing",
        message(
          "info",
          "The review bundle and the publish action land with the review flow (issue #179).",
        ),
      ),
    );
  }

  load();

  return {
    el: host,
    destroy() {
      controller.abort();
    },
  };
}

/** The claim counters the API reports, as a table when there is more than one. */
function claims(run) {
  const rows = [
    ["Total", run.claims_total || 0],
    ["Supported", run.claims_supported || 0],
    ["Unresolved", run.claims_unresolved || 0],
  ];
  if (!rows.some(([, value]) => value)) return message("info", "No claims recorded.");
  return table(["Claim", "Count"], rows.map(([name, count]) => [name, String(count)]));
}
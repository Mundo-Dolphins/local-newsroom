/**
 * The artifacts view (issue #176): the artifacts of one run, filtered by kind.
 *
 * The route is /runs/:id/artifacts/:kind, with "all" as the unfiltered kind,
 * so a kind is linkable and shareable. The viewers themselves (the article
 * preview, the dossier, the review bundle) are issue #178; this view lists what
 * the run produced and links to each kind.
 */

import { el, link, message, panel, table } from "/assets/core/dom.js";

/** The pseudo-kind that lists every artifact of the run. */
export const ALL = "all";

export function runArtifacts(ctx) {
  ctx.setTitle("Artifacts");
  const id = ctx.params.id;
  const kind = ctx.params.kind || ALL;
  const host = el("div", { className: "view view-artifacts" });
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
    const artifacts = run.artifacts || [];
    const kinds = [...new Set(artifacts.map((artifact) => artifact.kind))].sort();
    const selected = kind === ALL ? artifacts : artifacts.filter((a) => a.kind === kind);
    ctx.setTitle(`Artifacts · ${run.topic || id}`);
    host.replaceChildren(
      panel(
        `Artifacts · ${run.topic || id}`,
        el(
          "nav",
          { className: "kind-nav", "aria-label": "Artifact kinds" },
          link(`/runs/${encodeURIComponent(id)}/artifacts/${ALL}`, "All"),
          ...kinds.map((name) =>
            link(
              `/runs/${encodeURIComponent(id)}/artifacts/${encodeURIComponent(name)}`,
              `${name} (${artifacts.filter((a) => a.kind === name).length})`,
            ),
          ),
        ),
        selected.length
          ? table(
              ["Kind", "Path", "Bytes"],
              selected.map((artifact) => [
                link(
                  `/runs/${encodeURIComponent(id)}/artifacts/${encodeURIComponent(artifact.kind)}`,
                  artifact.kind,
                ),
                el("code", { text: artifact.path }),
                String(artifact.size || 0),
              ]),
            )
          : message("info", kind === ALL ? "This run has no artifacts." : `No ${kind} artifacts.`),
        el(
          "div",
          { className: "actions" },
          link(`/runs/${encodeURIComponent(id)}`, "Run detail"),
          link(`/runs/${encodeURIComponent(id)}/review`, "Review"),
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
/**
 * The review and publication view (issues #176, #179).
 *
 * This is the page where a human decides. It shows the review bundle the run
 * wrote, the warnings and the quality score, and then the publication picture
 * with exactly the controls the server says are allowed:
 *
 *   - the dry run is the default action: it rehearses every destination and
 *     writes nothing;
 *   - approving goes through a *separate* confirmation step listing what will
 *     be written or posted (file, digest, site, branch, account, post count)
 *     and asks for a second, explicit request;
 *   - rejecting withdraws the approval, with the operator's reason recorded on
 *     the approval record itself;
 *   - receipts (commit SHA, post AT URIs) appear once the cycle produced them;
 *   - credentials never appear: the server sends display-only, non-secret
 *     facts, and this page only labels them.
 *
 * The rules live in core/publication.js so they are testable without a browser
 * (webtest/publication.test.js); this file is the DOM around them.
 */

import { badge, el, fields, link, message, mount, panel, table } from "/assets/core/dom.js";
import {
  ACTION_TEXT,
  ACTIONS,
  MAX_NOTE,
  approvalLines,
  artifactKindForPath,
  availableActions,
  confirmationModel,
  planFactRows,
  planLabel,
  receiptRows,
} from "/assets/core/publication.js";
import { markdownView } from "/assets/views/artifacts.js";

/** How long the page keeps refetching while a cycle is running. */
const POLL_MS = 2000;
const POLL_MAX = 60;

/** The API path of each publication action. */
const ACTION_PATH = {
  approve: "approve",
  reject: "reject",
  resume: "resume",
  cancel: "cancel",
};

export function review(ctx) {
  ctx.setTitle("Review");
  const id = ctx.params.id;
  const host = el("div", { className: "view view-review" });
  let controller = new AbortController();

  // The page's own state: what it fetched, and which step of the decision it
  // is on. "confirm" is the step that is distinct from the dry run.
  const state = {
    verdict: null,
    pub: null,
    step: "review",
    action: null,
    busy: null,
    notice: null,
    error: null,
    note: "",
    polls: 0,
    timer: null,
  };

  const runPath = `/runs/${encodeURIComponent(id)}`;

  async function load({ preview = false } = {}) {
    const [verdict, pub] = await Promise.all([
      ctx.api.get(`${runPath}/review`, undefined, controller.signal),
      ctx.api.get(`${runPath}/publication`, preview ? { preview: "1" } : {}, controller.signal),
    ]);
    state.verdict = verdict;
    state.pub = pub;
    if (verdict && verdict.topic) ctx.setTitle(`Review · ${verdict.topic}`);
  }

  async function refresh({ preview = false } = {}) {
    state.error = null;
    try {
      await load({ preview });
    } catch (error) {
      if (controller.signal.aborted) return;
      state.error = error.message;
    }
    render();
  }

  function render() {
    if (controller.signal.aborted) return;
    if (state.step === "confirm") {
      mount(host, confirmationStep());
      return;
    }
    if (state.error) {
      mount(host, message("error", state.error), panel("Review", link(runPath, "Back to the run")));
      return;
    }
    if (!state.verdict || !state.pub) {
      mount(host, message("info", "Loading the review…"));
      return;
    }
    mount(
      host,
      state.notice ? message("info", state.notice) : null,
      verdictPanel(),
      bundlePanel(),
      publicationPanel(),
      decisionPanel(),
    );
  }

  // -------------------------------------------------------------------------
  // The verdict
  // -------------------------------------------------------------------------

  function verdictPanel() {
    const v = state.verdict;
    return panel(
      `Review · ${v.topic || v.id}`,
      fields([
        ["Status", badge(v.status)],
        ["Readiness", v.ready ? badge("ok", "Ready to publish") : badge("warning", "Not ready")],
        ["Why", v.reason || "—"],
        ["Final check", v.final_check || "not run"],
        ["Findings", String(v.findings || 0)],
        ["Quality", v.quality === undefined || v.quality === null ? "—" : String(v.quality)],
      ]),
      v.ready ? null : message("warning", v.reason || "This run is not ready for publication."),
      listPanel("Warnings", v.warnings, "warning"),
      listPanel("Errors", v.errors, "error"),
      listPanel("Missing output", v.output_missing, "error"),
      listPanel("Build notes", v.build_notes, "info"),
      el(
        "div",
        { className: "actions" },
        link(runPath, "Run detail"),
        link(`${runPath}/artifacts/${encodeURIComponent(v.bundle_kind || "review")}`, "Artifacts"),
      ),
    );
  }

  /** The bundle itself, rendered by the artifact viewer's Markdown renderer. */
  function bundlePanel() {
    const v = state.verdict;
    const kind = v.bundle_kind || "review";
    const holder = el("div", { className: "review-bundle" }, message("info", "Loading the review bundle…"));
    const node = panel(
      "review.md",
      holder,
      el(
        "div",
        { className: "actions" },
        link(`${runPath}/artifacts/${encodeURIComponent(kind)}`, "Open it in the artifact viewer"),
      ),
    );
    loadBundle(holder, kind);
    return node;
  }

  async function loadBundle(holder, kind) {
    try {
      const artifact = await ctx.api.get(
        `${runPath}/artifacts/${encodeURIComponent(kind)}`,
        undefined,
        controller.signal,
      );
      if (controller.signal.aborted) return;
      const text = (artifact && (artifact.content || artifact.text)) || "";
      holder.replaceChildren(
        text ? markdownView(text) : message("info", "The run has not written a review bundle yet."),
      );
    } catch {
      if (controller.signal.aborted) return;
      holder.replaceChildren(message("info", "The run has not written a review bundle yet."));
    }
  }

  // -------------------------------------------------------------------------
  // The publication picture
  // -------------------------------------------------------------------------

  function publicationPanel() {
    const pub = state.pub;
    const children = [
      fields([
        ["Preset", pub.preset_name || "none"],
        ["Preset hash", pub.preset_hash || "—"],
        ["Readiness", pub.ready ? badge("ok", "Ready") : badge("warning", pub.ready_reason || "Not ready")],
        ["Approval", pub.approvable ? "available" : pub.approve_blocker || "not available"],
        ["Resume", pub.resumable ? "available" : pub.resume_blocker || "not available"],
        ["In flight", pub.in_flight || "—"],
      ]),
      pub.no_preset_reason ? message("warning", pub.no_preset_reason) : null,
      ...(pub.plans || []).map(planPanel),
      receipts(),
    ];
    return panel("Publication", ...children.filter(Boolean));
  }

  function planPanel(plan) {
    const rows = [...planFactRows(plan), ...approvalLines(plan)];
    const targets = (plan.targets || []).map((target) => [
      target.name || target.id || "target",
      target.status || "—",
      target.preview_ok === undefined || target.preview_ok === null
        ? "—"
        : target.preview_ok
          ? "rehearsed"
          : "rehearsal failed",
      target.receipt_uri || target.receipt_record_id || "—",
      target.error || "—",
    ]);
    return panel(
      plan.destination || planLabel(plan) || plan.plan_id,
      rows.length ? table(["", ""], rows) : null,
      plan.content_stale
        ? message("warning", "The content changed after this plan was baselined: approve again before publishing.")
        : null,
      plan.content_unavailable ? message("error", "The content file is gone.") : null,
      targets.length ? table(["Destination", "Status", "Dry run", "Receipt", "Error"], targets) : null,
      artifactLink(plan),
      listPanel("Warnings", plan.warnings, "warning"),
      listPanel("Remediation", (plan.remediation || []).map(remediationText), "info"),
      listPanel("Errors", plan.errors, "error"),
    );
  }

  function artifactLink(plan) {
    const kind = artifactKindForPath(plan.artifact_path);
    if (!kind) return null;
    return el(
      "div",
      { className: "actions" },
      link(`${runPath}/artifacts/${encodeURIComponent(kind)}`, `Read ${plan.artifact_path}`),
    );
  }

  function receipts() {
    const rows = receiptRows(state.pub);
    if (!rows.length) return null;
    return panel("Receipts", table(["Destination", "Receipt", "Record"], rows));
  }

  // -------------------------------------------------------------------------
  // The decision
  // -------------------------------------------------------------------------

  function decisionPanel() {
    const pub = state.pub;
    const actions = availableActions(pub);
    if (!actions.length) {
      return panel("Decision", message("info", pub.ready_reason || "There is no publication action for this run."));
    }
    const buttons = actions.map((action) =>
      el(
        "button",
        {
          type: "button",
          className: action === ACTIONS.approve ? "primary" : "",
          disabled: state.busy ? "" : undefined,
          onclick: () => choose(action),
        },
        ACTION_TEXT[action].label,
      ),
    );
    return panel(
      "Decision",
      message("info", ACTION_TEXT.rehearse.hint),
      noteField("review"),
      el("div", { className: "actions" }, ...buttons),
      state.busy ? message("info", `${ACTION_TEXT[state.busy].label}…`) : null,
    );
  }

  /** A bounded note field bound to the page state. */
  function noteField(scope, placeholder) {
    const field = el("textarea", {
      id: `note-${scope}`,
      name: "note",
      rows: "3",
      maxlength: String(MAX_NOTE),
      placeholder: placeholder || "A note for the record (optional)",
      oninput: (event) => {
        state.note = event.target.value;
      },
    });
    field.value = state.note || "";
    return field;
  }

  /** Run the chosen action, or open its confirmation step. */
  async function choose(action) {
    state.busy = action;
    state.error = null;
    render();
    try {
      if (action === ACTIONS.rehearse) {
        await refresh({ preview: true });
        state.notice = "Dry run finished: every destination was rehearsed locally and nothing was written.";
        render();
        return;
      }
      if (action === ACTIONS.approve) {
        // The confirmation is always against a rehearsal the operator has just
        // read: approving without one would be confirming an unknown plan.
        await refresh({ preview: true });
      }
      state.step = "confirm";
      state.action = action;
      render();
    } finally {
      state.busy = null;
    }
  }

  function confirmationStep() {
    const action = state.action;
    const text = ACTION_TEXT[action] || ACTION_TEXT.approve;
    const model = confirmationModel(state.pub, state.note);
    const publish = action === ACTIONS.approve;
    const rejecting = action === ACTIONS.reject;
    return panel(
      publish
        ? "Confirm publication"
        : rejecting
          ? "Confirm rejection"
          : `Confirm ${text.label.toLowerCase()}`,
      message(
        publish ? "warning" : "info",
        publish
          ? "This is the only step that writes or posts anything. Check what is listed below before confirming."
          : "This records your decision on the run's publication record. Nothing is published.",
      ),
      ...model.groups.map((group) =>
        panel(
          group.label,
          group.destination ? message("info", `Destination: ${group.destination}`) : null,
          group.rows.length ? table(["", ""], group.rows) : null,
          listPanel("Rehearsal issues", group.issues, "warning"),
        ),
      ),
      ...model.blockers.map((blocker) => message("warning", blocker)),
      panel(
        "Note",
        noteField(
          "confirm",
          rejecting ? "Why are you rejecting this? (recorded on the approval)" : undefined,
        ),
      ),
      el(
        "div",
        { className: "actions" },
        el(
          "button",
          {
            type: "button",
            className: "primary",
            disabled: state.busy ? "" : undefined,
            onclick: () => commit(action),
          },
          publish ? "Publish now" : rejecting ? "Record the rejection" : "Confirm",
        ),
        el(
          "button",
          { type: "button", disabled: state.busy ? "" : undefined, onclick: back },
          "Back",
        ),
      ),
      state.busy ? message("info", "Working…") : null,
      state.error ? message("error", state.error) : null,
    );
  }

  function back() {
    state.step = "review";
    state.action = null;
    state.error = null;
    render();
  }

  /** The explicit, confirmed request — the one distinct from the dry run. */
  async function commit(action) {
    state.busy = action;
    state.error = null;
    render();
    try {
      const accepted = await ctx.api.post(
        `${runPath}/publication/${ACTION_PATH[action] || "approve"}`,
        { confirm: true, note: state.note },
      );
      state.step = "review";
      state.action = null;
      state.notice = noticeFor(accepted, action);
      await refresh({ preview: false });
      watchCycle();
    } catch (error) {
      state.error = error.message;
      render();
    } finally {
      state.busy = null;
    }
  }

  function noticeFor(accepted, action) {
    if (action === ACTIONS.reject) {
      return "Rejection recorded: the approval is withdrawn and nothing was published.";
    }
    if (action === ACTIONS.resume) return "Resumed: the failed destinations are running again.";
    if (action === ACTIONS.cancel) return "Cancel sent: the cycle is stopping and the state stays resumable.";
    const id2 = accepted && accepted.id ? ` (${accepted.id})` : "";
    return `Approval recorded${id2}: the publication cycle is running.`;
  }

  /** Refetch while a cycle runs, so the receipts appear without a reload. */
  function watchCycle() {
    if (state.polls >= POLL_MAX) return;
    if (state.timer) clearTimeout(state.timer);
    state.polls += 1;
    state.timer = setTimeout(async () => {
      if (controller.signal.aborted) return;
      try {
        await load({ preview: false });
      } catch {
        return;
      }
      render();
      if (state.pub && state.pub.in_flight) watchCycle();
    }, POLL_MS);
  }

  load()
    .then(render)
    .catch((error) => {
      if (controller.signal.aborted) return;
      state.error = error.message;
      render();
    });

  return {
    el: host,
    destroy() {
      controller.abort();
      if (state.timer) clearTimeout(state.timer);
    },
  };
}

// ---------------------------------------------------------------------------
// Small display helpers
// ---------------------------------------------------------------------------

/** A list of strings as a message panel, or nothing when there is none. */
function listPanel(title, items, kind) {
  const list = (items || []).filter(Boolean);
  if (!list.length) return null;
  return panel(title, ...list.map((item) => message(kind, item)));
}

function remediationText(item) {
  if (typeof item === "string") return item;
  if (!item) return "";
  const what = item.action || item.kind || "step";
  return item.detail ? `${what}: ${item.detail}` : what;
}
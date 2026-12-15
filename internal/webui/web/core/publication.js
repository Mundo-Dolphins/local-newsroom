/**
 * The publication model of the review page (issue #179).
 *
 * No DOM here: this module turns the API's publication state into the things
 * the page needs — which actions the operator may take, what a confirmation
 * step must show, which receipts exist — so the rules can be tested without a
 * browser (webtest/publication.test.js).
 *
 * The rules it encodes are the ones the ticket states:
 *
 *   - the dry-run is the default and is always available;
 *   - nothing is published without a confirmation the dry-run is not;
 *   - an action the server says is unavailable is *absent*, not disabled —
 *     the same rule the run detail view follows (#178);
 *   - a rejection withdraws an approval, so it only exists while an approval
 *     is actually in force;
 *   - credentials are never part of this: the facts the server sends are
 *     display-only and non-secret, and this module only labels them.
 */

/** The longest note the server stores (webapi.MaxApprovalNoteLen). */
export const MAX_NOTE = 512;

/** The action ids the page can offer. */
export const ACTIONS = {
  rehearse: "rehearse",
  approve: "approve",
  reject: "reject",
  resume: "resume",
  cancel: "cancel",
};

/** What each action says it does, and what it needs before it runs. */
export const ACTION_TEXT = {
  rehearse: {
    label: "Dry run",
    hint: "Rehearse every destination locally. Nothing is written or posted.",
    confirm: false,
  },
  approve: {
    label: "Approve & publish",
    hint: "Record the approval and run the publication cycle.",
    confirm: true,
  },
  reject: {
    label: "Reject",
    hint: "Withdraw the approval so nothing can be published. Publishes nothing.",
    confirm: true,
  },
  resume: {
    label: "Resume",
    hint: "Re-run the failed or interrupted destinations under the approval they hold.",
    confirm: true,
  },
  cancel: {
    label: "Cancel the cycle",
    hint: "Stop the in-flight cycle. The state stays resumable.",
    confirm: true,
  },
};

/**
 * Approval statuses that are closed: a revoked or stale approval authorizes
 * nothing, so there is nothing to withdraw.
 */
const CLOSED_APPROVALS = ["revoked", "stale"];

/** Whether an approval is still in force. */
export function approvalInForce(plan) {
  const status = plan && plan.approval_status ? plan.approval_status : "";
  return Boolean(status) && !CLOSED_APPROVALS.includes(status);
}

/**
 * The actions the run's publication state allows, in display order.
 *
 * An action the server refuses is absent from this list: the page never
 * offers a control it knows will be rejected.
 */
export function availableActions(pub) {
  if (!pub) return [];
  const plans = pub.plans || [];
  const actions = [];
  actions.push(ACTIONS.rehearse);
  if (pub.approvable) actions.push(ACTIONS.approve);
  if (plans.some(approvalInForce)) actions.push(ACTIONS.reject);
  if (pub.resumable) actions.push(ACTIONS.resume);
  if (pub.in_flight) actions.push(ACTIONS.cancel);
  return actions;
}

/** Human labels for the fact keys the server sends, in a stable order. */
const FACT_LABELS = [
  ["path", "File in the project"],
  ["site", "Site"],
  ["branch", "Branch"],
  ["handle", "Account"],
  ["posts", "Posts"],
  ["draft", "Draft"],
];

/**
 * A plan's destination facts as display rows.
 *
 * The values come from the server and are non-secret by construction; unknown
 * keys are shown under their own name rather than dropped, because a fact the
 * operator needs to see must not disappear behind a label table.
 */
export function planFactRows(plan) {
  const facts = (plan && plan.facts) || {};
  const known = new Set(FACT_LABELS.map(([key]) => key));
  const rows = [];
  for (const [key, label] of FACT_LABELS) {
    if (facts[key] !== undefined && facts[key] !== "") rows.push([label, String(facts[key])]);
  }
  for (const key of Object.keys(facts).sort()) {
    if (known.has(key)) continue;
    if (facts[key] === undefined || facts[key] === "") continue;
    rows.push([prettify(key), String(facts[key])]);
  }
  return rows;
}

/**
 * The confirmation model: exactly what will be written or posted, derived from
 * the rehearsal the operator just read.
 *
 * It returns the blockers too — a stale baseline or a failed rehearsal is a
 * reason not to confirm, and the page says so instead of letting the operator
 * discover it afterwards.
 */
export function confirmationModel(pub, note) {
  const groups = [];
  const blockers = [];
  if (!pub) {
    return { groups, blockers: ["there is no publication state to confirm"], note: note || "" };
  }
  if (!pub.ready) {
    blockers.push(pub.ready_reason || "the run is not ready for publication");
  }
  if (pub.in_flight) {
    blockers.push(`a publication cycle is already running for ${pub.in_flight}`);
  }
  for (const plan of pub.plans || []) {
    if (plan.content_stale) blockers.push(`${plan.label || plan.key}: the content changed after the plan was baselined`);
    if (plan.content_unavailable) {
      blockers.push(`${plan.label || plan.key}: the content file is gone`);
      continue;
    }
    const rows = planFactRows(plan);
    if (plan.artifact_path) rows.push(["Content", plan.artifact_path]);
    if (plan.artifact_digest) rows.push(["Digest", plan.artifact_digest]);
    if (plan.artifact_size) rows.push(["Size", `${plan.artifact_size} bytes`]);
    const issues = [];
    for (const target of plan.targets || []) {
      if (target.preview_ok === false) issues.push(target.preview_details || "the rehearsal failed");
      for (const issue of target.preview_issues || []) {
        issues.push(typeof issue === "string" ? issue : issue.message || issue.code || "rehearsal issue");
      }
    }
    groups.push({
      key: plan.key || plan.plan_id || "plan",
      label: plan.label || plan.key || plan.destination || plan.plan_id,
      destination: plan.destination || "",
      status: plan.status || "",
      rows,
      issues,
    });
  }
  if (!groups.length && !blockers.length) blockers.push("there is nothing planned to publish");
  return { groups, blockers, note: note || "" };
}

/** The receipts a cycle produced: target, receipt, record id. */
export function receiptRows(pub) {
  const rows = [];
  for (const plan of pub && pub.plans ? pub.plans : []) {
    for (const target of plan.targets || []) {
      if (!target.receipt_uri && !target.receipt_record_id) continue;
      rows.push([
        target.name || target.id || plan.key || "target",
        target.receipt_uri || "",
        target.receipt_record_id || "",
      ]);
    }
  }
  return rows;
}

/** The approval record of a plan, as display lines. */
export function approvalLines(plan) {
  if (!plan || !plan.approval_status) return [];
  const lines = [];
  if (plan.approval_by) lines.push(["Approved by", plan.approval_by]);
  if (plan.approval_method) lines.push(["Method", plan.approval_method]);
  if (plan.approval_status) lines.push(["Status", plan.approval_status]);
  if (plan.approval_note) lines.push(["Note", plan.approval_note]);
  if (plan.approval_effective) lines.push(["Binds", "the current content"]);
  return lines;
}

/**
 * The artifact kind of a plan's content path, for linking the exact bytes the
 * confirmation is about ("output/thread.md" → "thread").
 *
 * The server owns the allowlist of kinds; this only picks the one the path
 * names, and returns null when it does not recognise it — a link that cannot
 * be built is better than a wrong one.
 */
export function artifactKindForPath(path) {
  const text = String(path || "");
  const name = text.slice(text.lastIndexOf("/") + 1);
  for (const kind of ["article", "thread", "sources", "review"]) {
    if (name === `${kind}.md` || name === `${kind}.txt`) return kind;
  }
  return null;
}

/** A short label for a plan, used in messages. */
export function planLabel(plan) {
  if (!plan) return "";
  return plan.key || plan.destination || plan.plan_id || "plan";
}

/** Trim and bound a note to what the server will store. */
export function boundedNote(text, max) {
  const value = String(text || "").trim();
  const limit = max || MAX_NOTE;
  return value.length > limit ? value.slice(0, limit) : value;
}

/** "artifact_path" → "Artifact path". */
function prettify(key) {
  const spaced = String(key).replace(/[_-]+/g, " ").trim();
  return spaced.charAt(0).toUpperCase() + spaced.slice(1);
}
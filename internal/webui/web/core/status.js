/**
 * The status bar's model of the environment (issue #191).
 *
 * No DOM here: this module turns the /api/v1/info payload into the single
 * label the shell shows for search, so the rules can be tested without a
 * browser (webtest/status.test.js).
 *
 * The rules it encodes:
 *
 *   - "configured" and "working" are different claims, and the label says
 *     which one it is making;
 *   - a backend that bills per request is named as such. The bar is the one
 *     place an operator reads before starting a run, and "this run costs
 *     money" is a fact about the resolved chain rather than a detail of a
 *     settings page;
 *   - a failed check outranks the billing note. An operator whose search is
 *     broken has a different problem than one whose search is expensive, and
 *     the first is the one that stops the run.
 */

/** The label shown when no search backend is usable. */
export const NOT_CONFIGURED = "Search not configured";

/** The label shown when the shell could not reach the server at all. */
export const INFO_UNAVAILABLE = "Info unavailable";

/**
 * Label the search environment item in the status bar.
 *
 * @param {object} info the /api/v1/info payload
 * @returns {string} the label
 */
export function searchStatusLabel(info) {
  if (!info || !info.search_configured) return NOT_CONFIGURED;

  const provider = info.search_provider || "search";
  // The API omits the field when the chain is free, so its absence is the
  // common case and needs no special handling here.
  const paid = info.search_paid ? " — bills per request" : "";

  const check = info.search_check;
  if (!check) return `Search ${provider} configured${paid}`;

  if (check.ok) {
    // A check that passed can still carry a degraded status; naming it keeps
    // "ok" from reading as "nothing to note".
    const note = check.status && check.status !== "ok" ? `, ${check.status}` : "";
    return `Search ${provider} checked ok${note}${paid}`;
  }
  const status = check.status ? ` (${check.status})` : "";
  return `Search ${provider} check failed${status}`;
}
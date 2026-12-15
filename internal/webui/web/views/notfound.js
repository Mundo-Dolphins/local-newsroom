/**
 * The not-found view (issue #176): an unknown route renders inside the app
 * shell, with the links that bring the operator back, instead of a blank page
 * or a browser error.
 */

import { el, link, panel } from "/assets/core/dom.js";

export function notFound(ctx) {
  ctx.setTitle("Not found");
  return {
    el: panel(
      "Page not found",
      el(
        "p",
        { text: `No view is registered for ${ctx.pathname}.` },
      ),
      el(
        "nav",
        { className: "actions", "aria-label": "Back to the app" },
        link("/runs/new", "New run"),
        link("/runs", "Runs"),
      ),
    ),
  };
}
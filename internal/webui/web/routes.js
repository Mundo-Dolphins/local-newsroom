/**
 * The route table (issue #176).
 *
 * Every route of the SPA is declared here, in match order: the first match
 * wins, so specific routes come before the catch-all. Adding a view means
 * adding one line — the router, the shell and the server need no change, and
 * the server already serves the shell for any non-API path, so the new route
 * is a deep link the moment it is declared.
 */

import { NOT_FOUND } from "/assets/core/router.js";
import { newRun } from "/assets/views/newrun.js";
import { notFound } from "/assets/views/notfound.js";
import { review } from "/assets/views/review.js";
import { runArtifacts } from "/assets/views/artifacts.js";
import { runDetail } from "/assets/views/rundetail.js";
import { runs } from "/assets/views/runs.js";

export const routes = [
  // The app opens on the new-run form: that is what an operator came to do.
  { path: "/", redirect: "/runs/new" },
  // A shareable link preselects the recipe and the profile.
  { path: "/runs/new", view: newRun },
  { path: "/runs", view: runs },
  { path: "/runs/:id", view: runDetail },
  { path: "/runs/:id/review", view: review },
  { path: "/runs/:id/artifacts/:kind", view: runArtifacts },
  // Anything else is a not-found view inside the app shell, not a blank page.
  { path: NOT_FOUND, view: notFound },
];
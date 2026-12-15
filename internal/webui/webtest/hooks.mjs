/**
 * Resolve the SPA's absolute "/assets/…" specifiers to files on disk, so the
 * client modules can be imported by Node's test runner (issue #176).
 *
 * The browser resolves "/assets/app.js" against the origin; the SPA is served
 * by the newsroom binary and there is no bundler, so the sources keep those
 * specifiers. This hook maps them onto the embedded tree for the tests only —
 * nothing in the shipped app imports this file.
 *
 * Run the suite with:
 *
 *   make webtest      # node --import ./webtest/hooks.mjs --test webtest/
 */

import { registerHooks } from "node:module";

/** The URL prefix the SPA serves its assets under. */
const PREFIX = "/assets/";

/** The embedded tree this hook maps onto: webtest/… → web/. */
const root = new URL("../web/", import.meta.url);

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier.startsWith(PREFIX)) {
      return nextResolve(new URL(specifier.slice(PREFIX.length), root).href, context);
    }
    return nextResolve(specifier, context);
  },
});
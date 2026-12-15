/**
 * The artifact view models (issue #178) — plain data, no DOM.
 *
 * The artifact endpoint serves a *kind*, never a path: the server decides
 * where a kind lives, and the client only decides how to show it. What is
 * left for the client is presentation logic — how a thread is split into
 * posts, how long each post is against the limit that matters to a reader,
 * which viewer fits which media type — and all of it lives here so it can be
 * tested in Node without a browser.
 *
 * The grapheme count is the one that counts: the network counts graphemes,
 * not bytes or code points, and a post that looks short in an editor can be
 * over the limit. Intl.Segmenter is the counter; a code-point fallback keeps
 * the viewer working where it is missing.
 */

/** The pseudo-kind that lists every artifact of a run. */
export const ALL = "all";

/** The grapheme limit of a single post, as the network enforces it. */
export const MAX_POST_GRAPHEMES = 300;

/** Posts in a rendered thread are separated by a single blank line. */
const POST_BREAK = /\n[ \t]*\n/;

/**
 * Count grapheme clusters — the unit the network counts.
 *
 * `Intl.Segmenter` is what a browser and Node both implement; the fallback
 * counts code points, which over-counts an emoji family and under-counts
 * nothing that matters for a plain-text post.
 */
export function graphemeCount(text) {
  const value = String(text === undefined || text === null ? "" : text);
  if (typeof Intl !== "undefined" && typeof Intl.Segmenter === "function") {
    const segmenter = graphemeCount.segmenter || (graphemeCount.segmenter = new Intl.Segmenter());
    let count = 0;
    for (const _ of segmenter.segment(value)) count += 1;
    return count;
  }
  return Array.from(value).length;
}

/**
 * Split a rendered thread into its posts.
 *
 * The writer joins posts with a single blank line, so the split is exactly
 * that; a document with no blank lines is one post, and empty posts are
 * dropped rather than rendered as an empty numbered slot.
 */
export function threadPosts(text) {
  const value = String(text === undefined || text === null ? "" : text).replace(/\r\n?/g, "\n");
  return value
    .split(POST_BREAK)
    .map((post) => post.replace(/^\n+|\n+$/g, ""))
    .filter((post) => post.trim() !== "")
    .map((post, index) => {
      const graphemes = graphemeCount(post);
      return {
        index: index + 1,
        text: post,
        graphemes,
        limit: MAX_POST_GRAPHEMES,
        over: graphemes > MAX_POST_GRAPHEMES,
      };
    });
}

/** The files of a run that the run actually wrote. */
export function presentFiles(files) {
  return (files || []).filter((file) => file && file.present);
}

/** The files of a run it did not write: offered, greyed, never fetched. */
export function missingFiles(files) {
  return (files || []).filter((file) => file && !file.present);
}

/** The file of one kind, or undefined. */
export function findFile(files, kind) {
  return (files || []).find((file) => file && file.kind === kind);
}

/**
 * Order the files for the viewer: the ones the run wrote first, in the order
 * the API declared them, so the index reads like the pipeline.
 */
export function sortFiles(files) {
  const all = files || [];
  return [...presentFiles(all), ...missingFiles(all)];
}

/** A human byte size; "" for the "-1" the API uses for an absent artifact. */
export function bytesLabel(size) {
  const bytes = Number(size);
  if (!Number.isFinite(bytes) || bytes < 0) return "";
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KiB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MiB`;
}

/** Is this file JSON, by the media type the server reports? */
export function isJSONFile(file) {
  return Boolean(file && /json/i.test(String(file.media_type || "")));
}

/**
 * Which viewer fits a file: the thread viewer, a Markdown renderer, a JSON
 * pretty-printer, or plain text. The kind decides the thread and the article;
 * everything else follows the media type, so a new artifact kind renders
 * without a change here.
 */
export function viewerFor(file) {
  if (!file) return "text";
  if (file.kind === "thread") return "thread";
  if (isJSONFile(file)) return "json";
  if (/markdown/i.test(String(file.media_type || "")) || /\.md$/i.test(String(file.path || ""))) {
    return "markdown";
  }
  return "text";
}

/** Pretty-print a JSON document, keeping the original text when it is broken. */
export function formatJSON(text) {
  const value = String(text === undefined || text === null ? "" : text);
  try {
    return JSON.stringify(JSON.parse(value), null, 2);
  } catch {
    return value;
  }
}
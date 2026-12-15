/**
 * The artifact view models (issue #178), tested without a browser.
 *
 * The thread is the part that matters: a post the network rejects is a run the
 * operator has to redo, so the count the viewer shows has to be the count the
 * network counts — graphemes, not bytes, not code points.
 */

import assert from "node:assert/strict";
import test from "node:test";

import {
  ALL,
  MAX_POST_GRAPHEMES,
  bytesLabel,
  findFile,
  formatJSON,
  graphemeCount,
  isJSONFile,
  missingFiles,
  presentFiles,
  sortFiles,
  threadPosts,
  viewerFor,
} from "/assets/core/artifacts.js";

// ---------------------------------------------------------------------------
// Graphemes
// ---------------------------------------------------------------------------

test("a grapheme count is the count the network counts", () => {
  assert.equal(graphemeCount(""), 0);
  assert.equal(graphemeCount("abc"), 3);
  // A family emoji is one grapheme, eight code points.
  assert.equal(graphemeCount("👨‍👩‍👧‍👦"), 1);
  // A flag is one grapheme too.
  assert.equal(graphemeCount("🇪🇸"), 1);
  // An accent split into a base and a combining mark is one grapheme.
  assert.equal(graphemeCount("á"), 1);
});

// ---------------------------------------------------------------------------
// The thread
// ---------------------------------------------------------------------------

const THREAD = [
  "The Dolphins signed a rookie wide receiver.",
  "He graded out at 78% in coverage and posted a 4.34 forty.",
  "Follow for more.",
].join("\n\n");

test("a rendered thread splits into numbered posts", () => {
  const posts = threadPosts(THREAD);
  assert.equal(posts.length, 3);
  assert.deepEqual(
    posts.map((post) => post.index),
    [1, 2, 3],
  );
  assert.equal(posts[0].text, "The Dolphins signed a rookie wide receiver.");
  assert.equal(posts[2].text, "Follow for more.");
});

test("each post carries its grapheme count against the limit", () => {
  const posts = threadPosts(THREAD);
  for (const post of posts) {
    assert.equal(post.graphemes, graphemeCount(post.text));
    assert.equal(post.limit, MAX_POST_GRAPHEMES);
    assert.equal(post.over, false);
  }
});

test("a post over the limit is flagged, not truncated", () => {
  // The adapter never truncates: it fails closed, so the viewer has to show
  // the number rather than hide the problem.
  const long = "x".repeat(MAX_POST_GRAPHEMES + 1);
  const posts = threadPosts(`Fine.\n\n${long}`);
  assert.equal(posts[0].over, false);
  assert.equal(posts[1].over, true);
  assert.equal(posts[1].graphemes, MAX_POST_GRAPHEMES + 1);
  assert.equal(posts[1].text, long, "the post is shown whole");
});

test("the limit itself is not over the limit", () => {
  const posts = threadPosts("x".repeat(MAX_POST_GRAPHEMES));
  assert.equal(posts[0].over, false);
  assert.equal(posts[0].graphemes, MAX_POST_GRAPHEMES);
});

test("an empty or absent thread has no posts", () => {
  assert.deepEqual(threadPosts(""), []);
  assert.deepEqual(threadPosts("\n\n \n"), []);
  assert.deepEqual(threadPosts(undefined), []);
});

test("a thread of one post is one post", () => {
  const posts = threadPosts("Only one.");
  assert.equal(posts.length, 1);
  assert.equal(posts[0].index, 1);
});

test("windows line endings do not confuse the split", () => {
  const posts = threadPosts("One.\r\n\r\nTwo.\r\n");
  assert.deepEqual(
    posts.map((post) => post.text),
    ["One.", "Two."],
  );
});

// ---------------------------------------------------------------------------
// The run's files
// ---------------------------------------------------------------------------

const FILES = [
  { kind: "article", name: "Article", path: "output/article.md", media_type: "text/markdown", size: 120, present: true },
  { kind: "thread", name: "Thread", path: "output/thread.txt", media_type: "text/plain", size: -1 },
  { kind: "dossier", name: "Dossier", path: "research/dossier.json", media_type: "application/json", size: -1 },
];

test("present files come first, in the API's order", () => {
  assert.deepEqual(
    sortFiles(FILES).map((file) => file.kind),
    ["article", "thread", "dossier"],
  );
  assert.deepEqual(
    presentFiles(FILES).map((file) => file.kind),
    ["article"],
  );
  assert.deepEqual(
    missingFiles(FILES).map((file) => file.kind),
    ["thread", "dossier"],
  );
});

test("a file is found by kind, and an unknown kind is undefined", () => {
  assert.equal(findFile(FILES, "dossier").path, "research/dossier.json");
  assert.equal(findFile(FILES, "nope"), undefined);
  assert.equal(findFile(undefined, "article"), undefined);
});

test("the viewer follows the kind and the media type", () => {
  assert.equal(viewerFor(findFile(FILES, "thread")), "thread");
  assert.equal(viewerFor(findFile(FILES, "article")), "markdown");
  assert.equal(viewerFor(findFile(FILES, "dossier")), "json");
  // A kind the API learns about later still renders, by media type.
  assert.equal(viewerFor({ kind: "something_new", path: "x/notes.md", media_type: "text/markdown" }), "markdown");
  assert.equal(viewerFor({ kind: "something_new", path: "x/data.json", media_type: "application/json" }), "json");
  assert.equal(viewerFor({ kind: "raw", path: "fetch/raw.html", media_type: "text/html" }), "text");
  assert.equal(viewerFor(null), "text");
});

test("a JSON file is recognised by its media type", () => {
  assert.equal(isJSONFile({ media_type: "application/json" }), true);
  assert.equal(isJSONFile({ media_type: "text/plain" }), false);
  assert.equal(isJSONFile(null), false);
});

test("sizes read as sizes, and an absent artifact has none", () => {
  assert.equal(bytesLabel(0), "0 B");
  assert.equal(bytesLabel(999), "999 B");
  assert.equal(bytesLabel(2048), "2.0 KiB");
  assert.equal(bytesLabel(5 * 1024 * 1024), "5.0 MiB");
  assert.equal(bytesLabel(-1), "", "the API marks an absent artifact with -1");
  assert.equal(bytesLabel(undefined), "");
});

test("the index pseudo-kind is the one the route uses", () => {
  assert.equal(ALL, "all");
});

// ---------------------------------------------------------------------------
// JSON documents
// ---------------------------------------------------------------------------

test("a JSON artifact is pretty-printed for reading", () => {
  assert.equal(formatJSON('{"a":1,"b":[2,3]}'), '{\n  "a": 1,\n  "b": [\n    2,\n    3\n  ]\n}');
});

test("a broken JSON document is shown as it was written", () => {
  assert.equal(formatJSON("{not json"), "{not json");
  assert.equal(formatJSON(""), "");
});
/**
 * The Markdown subset (issue #178), tested without a browser.
 *
 * The viewer renders a run's output, so the parser is the one piece of the app
 * that reads untrusted-ish text. These tests pin two things at once: that the
 * subset renders what a newsroom article uses, and that nothing it produces can
 * carry markup — a descriptor is data, and the view is the only thing that
 * turns it into elements.
 */

import assert from "node:assert/strict";
import test from "node:test";

import { inline, parseMarkdown, safeHref } from "/assets/core/markdown.js";

/** The kinds of a block's inline children, for a compact assertion. */
const kinds = (block) => (block.children || []).map((child) => child.kind);

// ---------------------------------------------------------------------------
// Blocks
// ---------------------------------------------------------------------------

test("headings keep their level", () => {
  const blocks = parseMarkdown("# Title\n\n### Subtitle\n");
  assert.equal(blocks[0].kind, "heading");
  assert.equal(blocks[0].level, 1);
  assert.equal(blocks[1].level, 3);
  // A closing run of hashes is decoration, not content.
  assert.deepEqual(blocks[0].children, [{ kind: "text", text: "Title" }]);
});

test("a paragraph joins its soft line breaks", () => {
  const blocks = parseMarkdown("One line\nand another.\n");
  assert.equal(blocks.length, 1);
  assert.equal(blocks[0].kind, "paragraph");
  assert.equal(blocks[0].children[0].text, "One line and another.");
});

test("a blank line ends a paragraph", () => {
  const blocks = parseMarkdown("First.\n\nSecond.\n");
  assert.equal(blocks.length, 2);
  assert.equal(blocks[1].children[0].text, "Second.");
});

test("a bullet list becomes a list of items", () => {
  const blocks = parseMarkdown("- one\n- two\n- three\n");
  assert.equal(blocks.length, 1);
  assert.equal(blocks[0].kind, "list");
  assert.equal(blocks[0].ordered, false);
  assert.equal(blocks[0].items.length, 3);
  assert.equal(blocks[0].items[1][0].text, "two");
});

test("a numbered list is ordered", () => {
  const blocks = parseMarkdown("1. one\n2. two\n");
  assert.equal(blocks[0].kind, "list");
  assert.equal(blocks[0].ordered, true);
  assert.equal(blocks[0].items.length, 2);
});

test("a bullet list does not swallow a numbered list after it", () => {
  const blocks = parseMarkdown("- one\n\n1. two\n");
  const lists = blocks.filter((block) => block.kind === "list");
  assert.equal(lists.length, 2);
  assert.equal(lists[0].ordered, false);
  assert.equal(lists[1].ordered, true);
});

test("an indented item nests under the item above it", () => {
  const blocks = parseMarkdown("- parent\n  - child\n- next\n");
  const list = blocks[0];
  assert.equal(list.items.length, 2);
  const nested = list.items[0][1];
  assert.equal(nested.kind, "list");
  assert.equal(nested.items[0][0].text, "child");
});

test("a list item spans its continuation lines", () => {
  const blocks = parseMarkdown("- the first half\n  of the same item\n- next\n");
  assert.equal(blocks[0].items.length, 2);
  assert.equal(blocks[0].items[0][0].text, "the first half of the same item");
});

test("a quote collects its lines", () => {
  const blocks = parseMarkdown("> said the GM\n> twice\n");
  assert.equal(blocks[0].kind, "quote");
  assert.equal(blocks[0].children[0].text, "said the GM twice");
});

test("a fenced code block keeps its text verbatim", () => {
  const blocks = parseMarkdown("```yaml\nkey: **value**\n```\n");
  assert.equal(blocks[0].kind, "code");
  assert.equal(blocks[0].lang, "yaml");
  assert.equal(blocks[0].text, "key: **value**");
});

test("an unterminated fence still renders as code", () => {
  const blocks = parseMarkdown("```\nleft open\n");
  assert.equal(blocks[0].kind, "code");
  assert.equal(blocks[0].text, "left open");
});

test("a rule is a rule, not a list", () => {
  const blocks = parseMarkdown("---\n");
  assert.equal(blocks[0].kind, "rule");
});

test("an empty document has no blocks", () => {
  assert.deepEqual(parseMarkdown(""), []);
  assert.deepEqual(parseMarkdown("\n\n  \n"), []);
  assert.deepEqual(parseMarkdown(undefined), []);
});

test("unknown syntax degrades to text", () => {
  const blocks = parseMarkdown("| a | b |\n| --- | --- |\n");
  assert.equal(blocks[0].kind, "paragraph");
  assert.match(blocks[0].children[0].text, /\| a \| b \|/);
});

// ---------------------------------------------------------------------------
// Inline
// ---------------------------------------------------------------------------

test("bold, italic and code are recognised", () => {
  const nodes = inline("a **bold** and _italic_ and `code` end");
  assert.deepEqual(
    kinds({ children: nodes }),
    ["text", "strong", "text", "em", "text", "code", "text"],
  );
  assert.equal(nodes[1].children[0].text, "bold");
  assert.equal(nodes[3].children[0].text, "italic");
  assert.equal(nodes[5].text, "code");
});

test("code wins over the markup inside it", () => {
  const nodes = inline("`**not bold**`");
  assert.equal(nodes.length, 1);
  assert.equal(nodes[0].kind, "code");
  assert.equal(nodes[0].text, "**not bold**");
});

test("underscores inside a word are not emphasis", () => {
  const nodes = inline("snake_case_name stays plain");
  assert.equal(nodes.length, 1);
  assert.equal(nodes[0].kind, "text");
});

test("markup nests inside bold", () => {
  const nodes = inline("**bold with `code` inside**");
  const strong = nodes.find((node) => node.kind === "strong");
  assert.ok(strong, "the bold run is found");
  assert.ok(
    strong.children.some((node) => node.kind === "code"),
    "the code inside the bold run is parsed",
  );
});

test("emphasis inside emphasis is not guessed at", () => {
  // The subset does not nest two runs of the same marker; it shows the text
  // rather than inventing a structure the writer did not write.
  const nodes = inline("**both **em** inside**");
  assert.ok(nodes.some((node) => node.kind === "text"));
});

test("a link carries its target and says whether it may be opened", () => {
  const nodes = inline("see [the report](https://example.com/a) for detail");
  const link = nodes.find((node) => node.kind === "link");
  assert.equal(link.text, "the report");
  assert.equal(link.href, "https://example.com/a");
  assert.equal(link.open, "https://example.com/a");
});

test("a link that could execute is never opened", () => {
  for (const href of ["javascript:alert(1)", "data:text/html;base64,xx", "vbscript:msgbox"]) {
    const nodes = inline(`[x](${href})`);
    const link = nodes.find((node) => node.kind === "link");
    assert.equal(link.open, null, `${href} must not be openable`);
  }
});

test("a relative link is left to the app, not opened as a scheme", () => {
  const nodes = inline("[the run](/runs/run-1)");
  const link = nodes.find((node) => node.kind === "link");
  assert.equal(link.href, "/runs/run-1");
  // Relative links are the SPA's own routes; the artifact viewer shows them as
  // text rather than navigating away from the run.
  assert.equal(link.open, null);
});

test("safeHref only accepts the schemes a newsroom link may use", () => {
  assert.equal(safeHref("https://example.com/a"), "https://example.com/a");
  assert.equal(safeHref("http://example.com"), "http://example.com");
  assert.equal(safeHref("mailto:desk@example.com"), "mailto:desk@example.com");
  assert.equal(safeHref("/runs/run-1"), null);
  assert.equal(safeHref("#anchor"), null);
  assert.equal(safeHref("javascript:alert(1)"), null);
  assert.equal(safeHref(""), null);
  assert.equal(safeHref(null), null);
});

test("text with no markup is one node", () => {
  assert.deepEqual(inline("plain prose"), [{ kind: "text", text: "plain prose" }]);
  assert.deepEqual(inline(""), []);
});

test("an empty document parses to nothing", () => {
  assert.deepEqual(parseMarkdown(""), []);
});
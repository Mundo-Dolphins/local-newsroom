/**
 * A Markdown subset for the artifact viewers (issue #178).
 *
 * The app ships no dependencies and no bundler (issue #176), so this is a
 * deliberate subset of Markdown rather than an implementation of it:
 * headings, paragraphs, lists, quotes, fenced code, rules, and inline code,
 * bold, italic and links. It returns *descriptors* — plain data, never HTML
 * and never DOM — and the view maps them to elements. Nothing here can carry
 * markup through, which is the whole point: a run's output is machine-written
 * prose, and rendering it must not be a path into the page.
 *
 * Anything the subset does not know degrades to text. That is the safe
 * direction, and it is also the honest one: the viewer shows what the run
 * wrote, formatted as far as the subset allows.
 */

/** Fenced code: three or more backticks or tildes, with an optional language. */
const FENCE = /^ {0,3}(`{3,}|~{3,})[ \t]*([^\s`]*)[ \t]*$/;

/** ATX heading: one to six hashes, an optional closing run. */
const HEADING = /^ {0,3}(#{1,6})[ \t]+(.*?)[ \t]*#*[ \t]*$/;

/** A thematic break: three or more of -, * or _ on a line of their own. */
const RULE = /^ {0,3}(?:-[ \t]*){3,}$|^ {0,3}(?:\*[ \t]*){3,}$|^ {0,3}(?:_[ \t]*){3,}$/;

/** A list item: a bullet or a number, then the item's text. */
const ITEM = /^([ \t]*)([-*+]|\d{1,9}[.)])[ \t]+(.*)$/;

/** A blockquote line. */
const QUOTE = /^ {0,3}>[ \t]?(.*)$/;

/**
 * Inline syntax, matched at the earliest position. The order is the priority:
 * code first (so `**not bold**` stays code), then strong, then emphasis, then
 * links. The group numbers are the contract the scanner below relies on.
 */
const INLINE_SOURCE = [
  "(`[^`\\n]+`)", //                          1 inline code
  "(\\*\\*[^*\\n]+\\*\\*)", //                2 bold
  "(__[^_\\n]+__)", //                         3 bold
  "(\\*[^*\\n]+\\*)", //                       4 italic
  "(?<![\\w])_([^_\\n]+)_(?![\\w])", //        5 italic (underscores)
  "\\[([^\\]\\n]*)\\]\\([ \\t]*([^)\\s]+)[ \\t]*\\)", // 6 text, 7 href
].join("|");

/** Schemes a rendered link may use; anything else is shown as plain text. */
const SAFE_LINK = /^(?:[a-z][a-z0-9+.-]*:|\/|#)/i;

/** The schemes this viewer is willing to open. */
const OPENABLE = /^(?:https?:|mailto:)/i;

/**
 * Parse Markdown into block descriptors.
 *
 * Each block is one of:
 *   { kind: "heading",   level, children }
 *   { kind: "paragraph", children }
 *   { kind: "list",      ordered, items: [[inline, …], …] }
 *   { kind: "quote",     children }
 *   { kind: "code",      lang, text }
 *   { kind: "rule" }
 */
export function parseMarkdown(text) {
  const lines = String(text === undefined || text === null ? "" : text).replace(/\r\n?/g, "\n").split("\n");
  const blocks = [];
  let i = 0;

  while (i < lines.length) {
    const line = lines[i];

    if (!line.trim()) {
      i += 1;
      continue;
    }

    const fence = FENCE.exec(line);
    if (fence) {
      const closing = fence[1][0];
      const body = [];
      i += 1;
      while (i < lines.length && !new RegExp(`^ {0,3}\\${closing}{3,}[ \\t]*$`).test(lines[i])) {
        body.push(lines[i]);
        i += 1;
      }
      i += 1; // the closing fence, when the document ended without one
      // The document's own trailing newline is not part of the code.
      blocks.push({ kind: "code", lang: fence[2] || "", text: body.join("\n").replace(/\n+$/, "") });
      continue;
    }

    const heading = HEADING.exec(line);
    if (heading) {
      blocks.push({ kind: "heading", level: heading[1].length, children: inline(heading[2]) });
      i += 1;
      continue;
    }

    if (RULE.test(line)) {
      blocks.push({ kind: "rule" });
      i += 1;
      continue;
    }

    if (QUOTE.test(line)) {
      const body = [];
      while (i < lines.length && QUOTE.test(lines[i])) {
        body.push(QUOTE.exec(lines[i])[1]);
        i += 1;
      }
      blocks.push({ kind: "quote", children: inline(body.join(" ").trim()) });
      continue;
    }

    if (ITEM.test(line)) {
      const parsed = list(lines, i);
      i = parsed.next;
      blocks.push(parsed.block);
      continue;
    }

    // A paragraph: every line up to a blank one or a line that starts another
    // block. Soft line breaks inside a paragraph become spaces, as Markdown
    // says, and as prose reads.
    const body = [];
    while (i < lines.length && lines[i].trim() && !breaksParagraph(lines[i])) {
      body.push(lines[i].trim());
      i += 1;
    }
    if (body.length) blocks.push({ kind: "paragraph", children: inline(body.join(" ")) });
  }

  return blocks;
}

/** Does this line start a block, and therefore end the paragraph? */
function breaksParagraph(line) {
  return FENCE.test(line) || HEADING.test(line) || RULE.test(line) || QUOTE.test(line) || ITEM.test(line);
}

/**
 * Read a list starting at `start`, one level of nesting deep.
 *
 * An item's children are inline descriptors, optionally followed by a nested
 * list — which is how a deeper-indented item attaches. One level is enough
 * for a newsroom article, and it keeps the parser readable; anything deeper
 * is rendered at the level it is found at rather than dropped.
 */
function list(lines, start) {
  let i = start;
  const first = ITEM.exec(lines[i]);
  const root = { kind: "list", ordered: /\d/.test(first[2]), items: [] };
  const depth = (line) => ITEM.exec(line)[1].replace(/\t/g, "  ").length;

  while (i < lines.length) {
    const item = ITEM.exec(lines[i]);
    if (!item) break;
    const indent = depth(lines[i]);
    const ordered = /\d/.test(item[2]);

    // A list of the other shape ends this one: a bullet list does not swallow
    // a numbered list that follows it.
    if (indent === 0 && ordered !== root.ordered && root.items.length) break;

    if (indent > 0 && root.items.length) {
      // A nested list: attach it to the previous item, or open it there.
      let host = root.items[root.items.length - 1];
      let nested = Array.isArray(host) && host[host.length - 1] && host[host.length - 1].kind === "list"
        ? host[host.length - 1]
        : null;
      if (!nested) {
        nested = { kind: "list", ordered, items: [] };
        if (Array.isArray(host)) host.push(nested);
        else root.items.push([nested]);
      }
      const target = nested;
      let text = item[3];
      i += 1;
      while (i < lines.length && lines[i].trim() && !ITEM.test(lines[i]) && !breaksParagraph(lines[i])) {
        text += " " + lines[i].trim();
        i += 1;
      }
      target.items.push(inline(text));
      continue;
    }

    let text = item[3];
    i += 1;
    while (i < lines.length && lines[i].trim() && !ITEM.test(lines[i]) && !breaksParagraph(lines[i])) {
      text += " " + lines[i].trim();
      i += 1;
    }
    root.items.push(inline(text));
  }

  return { next: i, block: root };
}

/** Parse inline syntax into descriptors, coalescing plain text runs. */
export function inline(text) {
  const source = String(text === undefined || text === null ? "" : text);
  // A scanner of its own per call: the parser recurses into inline(), and a
  // shared lastIndex would let the inner pass rewind the outer one.
  const scanner = new RegExp(INLINE_SOURCE, "g");
  const out = [];
  let plain = "";
  let last = 0;

  const flush = () => {
    if (plain) out.push({ kind: "text", text: plain });
    plain = "";
  };

  let match;
  while ((match = scanner.exec(source)) !== null) {
    // A zero-length match would loop forever; none of the patterns above can
    // produce one, but the guard costs nothing and keeps the scanner honest.
    if (!match[0]) {
      scanner.lastIndex += 1;
      continue;
    }
    plain += source.slice(last, match.index);
    last = match.index + match[0].length;

    if (match[1] !== undefined) {
      flush();
      out.push({ kind: "code", text: match[1].slice(1, -1) });
    } else if (match[2] !== undefined || match[3] !== undefined) {
      flush();
      const chunk = match[2] !== undefined ? match[2] : match[3];
      out.push({ kind: "strong", children: inline(chunk.slice(2, -2)) });
    } else if (match[4] !== undefined) {
      flush();
      out.push({ kind: "em", children: inline(match[4].slice(1, -1)) });
    } else if (match[5] !== undefined) {
      flush();
      out.push({ kind: "em", children: inline(match[5]) });
    } else {
      flush();
      const href = match[7] === undefined ? "" : match[7];
      out.push({ kind: "link", href, text: match[6] === undefined ? "" : match[6], open: safeHref(href) });
    }
  }
  plain += source.slice(last);
  flush();
  return out;
}

/** A link the viewer may render: relative, fragment, or an openable scheme. */
export function safeHref(href) {
  const value = String(href || "").trim();
  if (!value || !SAFE_LINK.test(value)) return null;
  return OPENABLE.test(value) ? value : null;
}
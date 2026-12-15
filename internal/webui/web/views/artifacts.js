/**
 * The artifact viewers (issue #178): what a run produced, rendered.
 *
 * The route is /runs/:id/artifacts/:kind, with "all" as the index, so every
 * document of a run is a link an operator can open, share and bookmark. The
 * server serves a *kind*, never a path, and only files inside that run's
 * directory — the client asks for what it wants to read and nothing else.
 *
 * Each kind gets the viewer that fits it: the article and the review bundle as
 * Markdown, the Bluesky thread as numbered posts with each post's grapheme
 * count against the limit the network enforces, JSON documents pretty-printed,
 * everything else as text. Every viewer offers the raw download, because the
 * file on disk is the artefact of record and the rendering is a courtesy.
 */

import { el, fields, link, message, panel, table } from "/assets/core/dom.js";
import { parseMarkdown } from "/assets/core/markdown.js";
import {
  ALL,
  MAX_POST_GRAPHEMES,
  bytesLabel,
  findFile,
  formatJSON,
  sortFiles,
  threadPosts,
  viewerFor,
} from "/assets/core/artifacts.js";

export function runArtifacts(ctx) {
  ctx.setTitle("Artifacts");
  const id = ctx.params.id;
  const kind = ctx.params.kind || ALL;
  const host = el("div", { className: "view view-artifacts" });
  let controller = new AbortController();

  const artifactPath = (name) => `/runs/${encodeURIComponent(id)}/artifacts/${encodeURIComponent(name)}`;
  const downloadURL = (name) =>
    ctx.api.url(`/runs/${encodeURIComponent(id)}/artifacts/${encodeURIComponent(name)}`, { download: "1" });

  async function load() {
    let files;
    try {
      const list = await ctx.api.get(`/runs/${encodeURIComponent(id)}/artifacts`, undefined, controller.signal);
      files = list.files || [];
    } catch (error) {
      if (controller.signal.aborted) return;
      host.replaceChildren(message("error", error.message));
      return;
    }
    if (controller.signal.aborted) return;

    const ordered = sortFiles(files);
    const selected = kind === ALL ? null : findFile(ordered, kind);
    const body = kind === ALL ? index(ordered) : await viewer(selected, ordered);
    ctx.setTitle(kind === ALL ? "Artifacts" : `${kind} · Artifacts`);

    host.replaceChildren(
      panel(
        `Artifacts · ${id}`,
        kindNav(ordered),
        el(
          "div",
          { className: "actions" },
          link(`/runs/${encodeURIComponent(id)}`, "Run detail"),
          link(`/runs/${encodeURIComponent(id)}/review`, "Review"),
          link("/runs", "All runs"),
        ),
        body,
      ),
    );
  }

  /** The kind navigation: every kind the run has, present ones first. */
  function kindNav(files) {
    return el(
      "nav",
      { className: "kind-nav", "aria-label": "Artifact kinds" },
      link(artifactPath(ALL), "All"),
      ...files.map((file) =>
        el(
          "span",
          { className: file.present ? "kind present" : "kind missing" },
          link(artifactPath(file.kind), `${file.name || file.kind}${file.present ? "" : " —"}`),
        ),
      ),
    );
  }

  /** The index: what the run wrote, what it did not, and where each lives. */
  function index(files) {
    if (!files.length) return message("info", "This run produced no viewable artifacts.");
    return table(
      ["Artifact", "Bytes", "Where", ""],
      files.map((file) => [
        file.present ? link(artifactPath(file.kind), file.name || file.kind) : el("span", { text: file.name || file.kind }),
        bytesLabel(file.size),
        el("code", { text: file.path }),
        file.present ? link(artifactPath(file.kind), "View") : el("span", { className: "muted", text: "not written" }),
      ]),
    );
  }

  /** One artifact, rendered by the viewer that fits it. */
  async function viewer(file, files) {
    if (!file) {
      return message(
        "info",
        kind === ALL ? "This run produced no viewable artifacts." : `This run has no ${kind} artifact.`,
      );
    }
    if (!file.present) {
      return message("info", `The run never wrote ${file.name || file.kind} (${file.path}).`);
    }

    let artifact;
    try {
      artifact = await ctx.api.get(
        `/runs/${encodeURIComponent(id)}/artifacts/${encodeURIComponent(file.kind)}`,
        undefined,
        controller.signal,
      );
    } catch (error) {
      if (controller.signal.aborted) return;
      if (error.code === "too_large") {
        return el(
          "div",
          {},
          message("info", `${file.name || file.kind} is too large to display here (${bytesLabel(file.size)}).`),
          el("a", { className: "button", href: downloadURL(file.kind), text: "Download it" }),
        );
      }
      return message("error", error.message);
    }
    if (controller.signal.aborted) return;

    return el(
      "div",
      { className: "artifact" },
      fields([
        ["Kind", file.kind],
        ["Path", el("code", { text: artifact.path || file.path })],
        ["Size", bytesLabel(artifact.size ?? file.size) || "—"],
        ["Type", artifact.media_type || file.media_type || ""],
      ]),
      el(
        "div",
        { className: "actions" },
        el("a", { className: "button", href: downloadURL(file.kind), text: "Download raw" }),
        copyButton(artifact.content || "", file),
      ),
      render(artifact, file),
    );
  }

  /** A copy button for the whole document. */
  function copyButton(text, file) {
    if (!text) return null;
    const button = copyControl(text, `Copy the ${file.name || file.kind} as text`);
    button.className = "button";
    return button;
  }

  /** The viewer itself: thread, Markdown, JSON or text. */
  function render(artifact, file) {
    switch (viewerFor(file)) {
      case "thread":
        return threadView(artifact.content || "");
      case "json":
        return el("pre", { className: "artifact-json", text: formatJSON(artifact.content || "") });
      case "markdown":
        return markdownView(artifact.content || "");
      default:
        return el("pre", { className: "artifact-text", text: artifact.content || "" });
    }
  }

  load();

  return {
    el: host,
    destroy() {
      controller.abort();
    },
  };
}

/**
 * The thread viewer: the posts of a Bluesky thread, numbered, each with its
 * grapheme count against the limit.
 *
 * The count is the point. A post that reads fine on screen can still be
 * rejected by the network, and the adapter never truncates to fit — it fails
 * closed so the digest stays bound to what was reviewed. Showing the number
 * the network will count is how an operator sees that coming.
 */
export function threadView(text) {
  const posts = threadPosts(text);
  if (!posts.length) return message("info", "This thread has no posts.");
  const over = posts.filter((post) => post.over).length;
  const plural = posts.length === 1 ? "" : "s";
  // The plural of the sentence follows the subject: "1 of the 3 posts exceeds",
  // "2 of the 3 posts exceed".
  const verb = over === 1 ? "exceeds" : "exceed";
  return el(
    "div",
    { className: "thread-view" },
    over
      ? message(
          "error",
          `${over} of the ${posts.length} post${plural} ${verb} the ${MAX_POST_GRAPHEMES}-grapheme limit.`,
        )
      : message("info", `${posts.length} post${plural}, all within the ${MAX_POST_GRAPHEMES}-grapheme limit.`),
    el(
      "ol",
      { className: "thread" },
      ...posts.map((post) =>
        el(
          "li",
          { className: post.over ? "post over" : "post" },
          el(
            "div",
            { className: "post-head" },
            el("span", { className: "post-index", text: `#${post.index}` }),
            el("span", {
              className: post.over ? "post-count over" : "post-count",
              title: `${post.graphemes} of ${post.limit} graphemes`,
              text: `${post.graphemes}/${post.limit}`,
            }),
            copyPost(post.text),
          ),
          el("p", { className: "post-text", text: post.text }),
        ),
      ),
    ),
  );
}

/** The copy button of one post: small, and labelled for its own text. */
function copyPost(text) {
  const button = copyControl(text, "Copy this post");
  button.className = "button small";
  return button;
}

/**
 * A copy button, and the copy it performs.
 *
 * The async clipboard API needs a secure context, and a newsroom server on a
 * LAN address is plain HTTP — so the button falls back to the legacy path
 * rather than reporting a failure the operator did not cause. The label says
 * what happened, either way: a button that silently did nothing is worse than
 * one that says so.
 */
function copyControl(text, label) {
  const button = el("button", { type: "button", className: "button", text: "Copy" });
  button.setAttribute("aria-label", label);
  button.addEventListener("click", async () => {
    const copied = await copyText(text);
    button.textContent = copied ? "Copied" : "Copy failed";
    setTimeout(() => {
      button.textContent = "Copy";
    }, 2000);
  });
  return button;
}

/** Put text on the clipboard, and report whether it landed. */
async function copyText(text) {
  if (typeof navigator !== "undefined" && navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // Not permitted (an insecure origin, or a denied prompt): try below.
    }
  }
  const area = document.createElement("textarea");
  area.value = text;
  area.setAttribute("readonly", "");
  area.style.position = "fixed";
  area.style.top = "-1000px";
  document.body.append(area);
  area.select();
  let copied = false;
  try {
    copied = document.execCommand("copy");
  } catch {
    copied = false;
  }
  area.remove();
  return copied;
}

/** Render Markdown into elements: descriptors in, nodes out, never HTML. */
export function markdownView(text) {
  const root = el("div", { className: "markdown" });
  for (const block of parseMarkdown(text)) root.append(blockNode(block));
  return root;
}

/** One block descriptor as an element. */
function blockNode(block) {
  switch (block.kind) {
    case "heading": {
      const level = Math.min(6, Math.max(1, block.level || 1));
      return el(`h${level}`, { className: `markdown-h markdown-h${level}` }, ...inlineNodes(block.children));
    }
    case "list":
      return el(
        block.ordered ? "ol" : "ul",
        { className: "markdown-list" },
        ...block.items.map((item) =>
          el("li", {}, ...item.map((part) => (part.kind === "list" ? blockNode(part) : inlineNode(part)))),
        ),
      );
    case "quote":
      return el("blockquote", { className: "markdown-quote" }, ...inlineNodes(block.children));
    case "code":
      return el(
        "pre",
        { className: "markdown-code", "data-lang": block.lang || undefined },
        el("code", { text: block.text }),
      );
    case "rule":
      return el("hr", { className: "markdown-rule" });
    default:
      return el("p", { className: "markdown-paragraph" }, ...inlineNodes(block.children));
  }
}

/** Inline descriptors as elements. */
function inlineNodes(children) {
  return (children || []).map(inlineNode);
}

function inlineNode(node) {
  switch (node.kind) {
    case "code":
      return el("code", { className: "markdown-inline-code", text: node.text });
    case "strong":
      return el("strong", {}, ...inlineNodes(node.children));
    case "em":
      return el("em", {}, ...inlineNodes(node.children));
    case "link":
      // A link the viewer is not willing to open is shown as text, with its
      // target: nothing here executes, and nothing is hidden either.
      if (!node.open) {
        return el(
          "span",
          { className: "markdown-link-disabled" },
          node.text,
          node.href ? el("code", { text: ` ${node.href}` }) : null,
        );
      }
      return el(
        "a",
        { className: "markdown-link", href: node.open, rel: "noopener noreferrer", target: "_blank" },
        node.text,
      );
    default:
      return document.createTextNode(node.text === undefined ? "" : String(node.text));
  }
}

/**
 * Minimal DOM helpers (issue #176).
 *
 * No framework: a view builds its element with `el()` and returns it. The
 * helpers cover what the app shell and the views need — elements, lists, a
 * table, a status line — and nothing else.
 */

/**
 * Build an element. `props` accepts className, text, html-free attributes and
 * an `on*` handler per event ("onclick"); `children` are nodes or strings.
 */
export function el(tag, props, ...children) {
  const node = document.createElement(tag);
  const attrs = props || {};
  for (const [name, value] of Object.entries(attrs)) {
    if (value === undefined || value === null || value === false) continue;
    if (name === "className") {
      node.className = value;
    } else if (name === "text") {
      node.textContent = String(value);
    } else if (name === "dataset") {
      for (const [key, item] of Object.entries(value)) node.dataset[key] = String(item);
    } else if (name.startsWith("on") && typeof value === "function") {
      node.addEventListener(name.slice(2).toLowerCase(), value);
    } else if (value === true) {
      node.setAttribute(name, "");
    } else {
      node.setAttribute(name, String(value));
    }
  }
  append(node, children);
  return node;
}

/** Append children (nodes, strings, nullish values are ignored) to a node. */
export function append(node, children) {
  for (const child of children.flat(Infinity)) {
    if (child === null || child === undefined || child === false) continue;
    node.append(child instanceof Node ? child : document.createTextNode(String(child)));
  }
  return node;
}

/** Replace the content of a node. */
export function mount(node, ...children) {
  node.replaceChildren();
  return append(node, children);
}

/** A table with a header row and rows of strings or nodes. */
export function table(headers, rows, { caption } = {}) {
  const head = el(
    "tr",
    {},
    ...headers.map((title) => el("th", { scope: "col", text: title })),
  );
  const body = rows.map((row) =>
    el("tr", {}, ...row.map((cell) => el("td", {}, cell instanceof Node ? cell : String(cell)))),
  );
  const node = el("table", { className: "table" }, el("thead", {}, head), el("tbody", {}, ...body));
  if (caption) node.prepend(el("caption", { text: caption }));
  return node;
}

/** A definition list, the shape run detail uses for its fields. */
export function fields(pairs) {
  const dl = el("dl", { className: "fields" });
  for (const [name, value] of pairs) {
    dl.append(el("dt", { text: name }));
    dl.append(el("dd", {}, value instanceof Node ? value : document.createTextNode(String(value))));
  }
  return dl;
}

/** A labelled badge, used for run and stage statuses. */
export function badge(status, label) {
  return el("span", { className: `badge badge-${slug(status)}`, text: label || status });
}

/** A CSS-safe token for a status value. */
export function slug(value) {
  return String(value || "unknown").toLowerCase().replace(/[^a-z0-9]+/g, "-");
}

/** An in-page link: the router intercepts it, the browser never reloads. */
export function link(href, label, props) {
  return el("a", Object.assign({ href, "data-link": "" }, props), label);
}

/** A panel with a heading, the shape every view is built from. */
export function panel(title, ...children) {
  return el(
    "section",
    { className: "panel" },
    title ? el("h2", { className: "panel-title", text: title }) : null,
    ...children,
  );
}

/** A message line: info, warning or error. */
export function message(kind, text) {
  return el("p", { className: `message message-${kind}`, role: kind === "error" ? "alert" : "status", text });
}

/** Format a duration in milliseconds as "1m 04s". */
export function duration(ms) {
  if (!Number.isFinite(ms) || ms < 0) return "";
  const total = Math.round(ms / 1000);
  const minutes = Math.floor(total / 60);
  const seconds = total % 60;
  return minutes ? `${minutes}m ${String(seconds).padStart(2, "0")}s` : `${seconds}s`;
}

/** A human timestamp, or "" for a missing one. */
export function when(value) {
  if (!value) return "";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return String(value);
  return date.toLocaleString();
}

/**
 * How long a run has been going: from its start to its finish, or until now
 * while it runs. "" when the run has no start.
 */
export function runDuration(run) {
  if (!run || !run.started_at) return "";
  const start = Date.parse(run.started_at);
  if (Number.isNaN(start)) return "";
  // Timestamps arrive as strings; a run that is still going has no finish, so
  // "how long" means "so far".
  const finished = run.finished_at ? Date.parse(run.finished_at) : NaN;
  const end = Number.isFinite(finished)
    ? finished
    : run.status === "running"
      ? Date.now()
      : Date.parse(run.updated_at);
  if (!Number.isFinite(end)) return "";
  return duration(end - start);
}

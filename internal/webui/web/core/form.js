/**
 * The recipe form schema (issue #177).
 *
 * This module is the *only* place that knows how a recipe input becomes a
 * control, and it knows nothing about the DOM: `describeForm()` turns the
 * recipe's declared inputs into descriptors the view renders. That split is
 * deliberate — the mapping is where the recipe vocabulary lives, so it is
 * testable in Node without a browser (webtest/form.test.js), and every recipe
 * the engine can load renders without a code change here.
 *
 * What this module does NOT do is validate. The server owns validation
 * (`POST /api/v1/recipes/{id}/validate` → `recipes.Recipe.ValidateInputs`);
 * the client only decorates. `localHint()` gives the operator an early nudge
 * from the schema the server already sent, and nothing else. Duplicating the
 * validation rules here would let the form and the engine disagree.
 */

/** Input types the engine accepts (recipes.InputType*); anything else is a
 * server-side error the loader already rejects. */
export const TYPES = ["string", "int", "date", "week", "url"];

/** A string input longer than this is worth a multi-line control. */
export const MULTILINE_MAX = 256;

/** A string input named like this holds URLs, one per line. */
export const URLS_SUFFIX = "_urls";

/** The week range the engine assumes when a week input declares no bounds. */
export const WEEK_DEFAULT_MIN = 1;
export const WEEK_DEFAULT_MAX = 17;

/** The controls the view knows how to render. */
export const CONTROLS = ["select", "date", "number", "url", "textarea", "text"];

/**
 * Describe one recipe input as a control descriptor.
 *
 * Precedence: `choices` wins over the type (an enum is a select whatever the
 * type says), then the type, then the shape of the value (`*_urls` and long
 * strings get a textarea).
 */
export function describeInput(input) {
  const def = input || {};
  const name = String(def.name || "");
  const type = String(def.type || "string");
  const choices = Array.isArray(def.choices) ? def.choices.filter(Boolean).map(String) : [];
  const urls = isURLList(name, type, def);
  const max = numberOrNull(def.max);
  const min = numberOrNull(def.min);

  let control;
  let kind = type;
  if (choices.length > 0) {
    control = "select";
  } else if (type === "date") {
    control = "date";
  } else if (type === "week") {
    control = "number";
    kind = "week";
  } else if (type === "int") {
    control = "number";
  } else if (type === "url") {
    control = "url";
  } else if (urls || multiline(def) || (max !== null && max > MULTILINE_MAX)) {
    control = "textarea";
    if (urls) kind = "urls";
  } else {
    control = "text";
  }

  const bounds =
    kind === "week"
      ? { min: min === null ? WEEK_DEFAULT_MIN : min, max: max === null ? WEEK_DEFAULT_MAX : max }
      : { min, max };

  return {
    name,
    type,
    control,
    kind,
    urls,
    label: labelFor(name, def),
    help: String(def.description || "").trim(),
    // The hints the recipe declares (issue #182). They are decoration: the
    // server owns validation, so nothing here may change what a value means.
    example: String(def.example || "").trim(),
    group: String(def.group || "").trim(),
    multiline: multiline(def) && control === "textarea",
    required: Boolean(def.required),
    // A default seeds the control; the server still applies its own default
    // when the operator clears the field, so nothing is decided here.
    value: String(def.default || ""),
    choices,
    pattern: String(def.pattern || ""),
    min: bounds.min,
    max: bounds.max,
    rows: control === "textarea" ? rowsFor(max, urls) : 0,
    placeholder: placeholderFor(kind, def),
    maxLength: control === "textarea" || control === "text" ? max : null,
  };
}

/**
 * Whether the recipe asked for a multi-line control. The loader only allows
 * it on a string input without choices, so this is a trust-and-render check,
 * not a second rule: anything else falls back to the control the type asks
 * for rather than quietly contradicting the server.
 */
export function multiline(def) {
  return Boolean(def && def.multiline) && String((def && def.type) || "string") === "string";
}

/**
 * Group a form's fields into the sections the recipe declared (issue #182),
 * in declaration order.
 *
 * Only *consecutive* fields of one group form a section: a recipe's input
 * order is part of its contract (required inputs first is a convention the
 * engine relies on), so reordering fields to gather a group would be worse
 * than repeating a heading. Fields with no group land in an untitled section
 * and a form that declares no groups renders exactly as it did before.
 */
export function groupFields(fields) {
  const out = [];
  for (const field of Array.isArray(fields) ? fields : []) {
    const group = String((field && field.group) || "");
    const last = out[out.length - 1];
    if (!last || last.group !== group) out.push({ group, fields: [] });
    out[out.length - 1].fields.push(field);
  }
  return out;
}

/** Describe a recipe's whole input schema, in declaration order. */
export function describeForm(inputs) {
  return (Array.isArray(inputs) ? inputs : []).map(describeInput);
}

/**
 * Whether a string input holds a list of URLs: the engine's recipes name them
 * `*_urls` (stats_urls, transcript_urls, …) and describe them as
 * space- or comma-separated, while the form collects one per line.
 */
export function isURLList(name, type, def) {
  if (String(type || (def && def.type) || "string") !== "string") return false;
  return String(name || "").endsWith(URLS_SUFFIX);
}

/** Split a URL list exactly as the recipes document it: one per line, but a
 * pasted space- or comma-separated list is the same thing. */
export function parseURLList(text) {
  return String(text || "")
    .split(/[\s,]+/)
    .map((item) => item.trim())
    .filter(Boolean);
}

/** The display label of an input: its name, split on underscores. */
export function labelFor(name, def) {
  const declared = String((def && def.label) || "").trim();
  if (declared) return declared;
  return String(name || "")
    .split("_")
    .filter(Boolean)
    .map((word) => word.charAt(0).toUpperCase() + word.slice(1))
    .join(" ");
}

/** How many lines a textarea starts at: the declared length is no guide to
 * how much the operator will type, so it is a fixed, modest box. */
function rowsFor(max, urls) {
  if (urls) return 3;
  return max !== null && max > 1024 ? 5 : 3;
}

/**
 * A placeholder that states the shape, never the answer: the recipe's own hint
 * when it declares one, otherwise the shape this kind of value has.
 */
function placeholderFor(kind, def) {
  const declared = String((def && def.placeholder) || "").trim();
  if (declared) return declared;
  if (kind === "week") return "1";
  // Deliberately scheme-less: TestNoExternalReferences rejects any asset that
  // mentions another origin, and a placeholder is prose, not a reference.
  if (kind === "url") return "Absolute URL";
  if (def && def.type === "int") return "0";
  return "";
}

/** A finite number or null (the schema omits unbounded sides). */
function numberOrNull(value) {
  const n = Number(value);
  return value === undefined || value === null || value === "" || !Number.isFinite(n) ? null : n;
}

/**
 * The early hint a field shows while the operator types: it comes only from
 * the schema the server sent, and it never blocks submit — `validate()` on
 * the server is the verdict.
 */
export function localHint(field, value) {
  const raw = value === undefined || value === null ? "" : String(value);
  if (!raw.trim()) return "";
  if (field.urls) {
    const items = parseURLList(raw);
    const bad = items.filter((item) => !/^https?:\/\//i.test(item));
    if (bad.length) return `${bad.length} ${bad.length === 1 ? "entry is" : "entries are"} not http(s) URLs`;
    return "";
  }
  if (field.control === "number") {
    if (!/^-?\d+$/.test(raw.trim())) return "Must be a whole number";
    const n = Number(raw.trim());
    if (field.min !== null && n < field.min) return `Must be at least ${field.min}`;
    if (field.max !== null && n > field.max) return `Must be at most ${field.max}`;
    return "";
  }
  if (field.type === "url" && !/^https?:\/\//i.test(raw.trim())) return "Must be an absolute http(s) URL";
  if (field.type === "date" && !/^\d{4}-\d{2}-\d{2}/.test(raw.trim())) return "Use YYYY-MM-DD";
  if (field.pattern) {
    // The recipe's pattern is a Go regexp; JS RegExp accepts the common subset
    // the engine's recipes use. An invalid pattern must not break the field.
    try {
      if (!new RegExp(`^(?:${field.pattern})$`).test(raw.trim())) {
        return `Expected to match ${field.pattern}`;
      }
    } catch {
      return "";
    }
  }
  if (field.max !== null && (field.control === "text" || field.control === "textarea")) {
    if (raw.trim().length > field.max) return `Longer than ${field.max} characters`;
  }
  return "";
}

/** Map the server's field errors (`{name, code, message}[]`) onto names. */
export function errorsByName(errors) {
  const out = {};
  for (const item of Array.isArray(errors) ? errors : []) {
    if (!item || !item.name) continue;
    out[item.name] = { code: String(item.code || ""), message: String(item.message || "") };
  }
  return out;
}

/** The names of required inputs with no value — the fields a submit must
 * surface before the server is even asked. */
export function emptyRequired(fields, values) {
  return fields
    .filter((field) => field.required && !String((values || {})[field.name] ?? "").trim())
    .map((field) => field.name);
}

/**
 * Group recipes by output format for the recipe selector, with the formats in
 * the order the engine names them and a recipe without one last.
 */
export function groupRecipes(recipes) {
  const order = [];
  const byFormat = new Map();
  for (const recipe of Array.isArray(recipes) ? recipes : []) {
    const format = String((recipe && recipe.output_format) || "");
    if (!byFormat.has(format)) {
      byFormat.set(format, []);
      order.push(format);
    }
    byFormat.get(format).push(recipe);
  }
  const known = order.filter((format) => format !== "");
  const rest = order.filter((format) => format === "");
  const labels = { article: "Article", thread: "Thread", hybrid: "Hybrid" };
  return [...known, ...rest].map((format) => ({
    format,
    label: format ? labels[format] || format : "Configured default",
    recipes: byFormat.get(format),
  }));
}

/**
 * The `recipe_inputs` map: the values the operator typed that differ from the
 * recipe default. Only those travel — validation and the run both apply the
 * recipe's own defaults server-side, so the form never freezes a default into
 * a run record.
 */
export function providedInputs(fields, values) {
  const out = {};
  for (const field of fields || []) {
    const raw = String((values || {})[field.name] ?? "").trim();
    if (!raw) continue;
    if (raw === String(field.value || "")) continue;
    out[field.name] = raw;
  }
  return out;
}

/**
 * The body of `POST /api/v1/runs` for a filled form. `base` is the static part
 * of the form (topic, profile, format, sources, recipe).
 */
export function runBody({ fields, values, base }) {
  const src = base || {};
  const body = {
    topic: String(src.topic || "").trim(),
    profile: String(src.profile || "").trim(),
    format: String(src.format || "").trim(),
    source_mode: String(src.source_mode || "auto").trim(),
    urls: parseURLList(src.urls || ""),
    follow_up: Boolean(src.follow_up),
  };
  if (src.recipe) body.recipe = String(src.recipe);
  // An empty topic is legal only when the recipe derives one; the server
  // decides, so it is sent as an empty string rather than omitted.
  const inputs = providedInputs(fields, values);
  if (Object.keys(inputs).length > 0) body.recipe_inputs = inputs;
  return body;
}

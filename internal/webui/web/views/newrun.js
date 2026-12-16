/**
 * The new-run view (issues #176, #177).
 *
 * The route owns the *plumbing*: the shareable preselection
 * (`?recipe=<id>&profile=<spec>`), the draft that survives navigation, the
 * submission, and where a 202 or a 409 takes the operator. The *form* is
 * generated from the recipe's schema (`core/form.js`): every control comes
 * from an input the recipe declares, so a recipe added to `newsroom-profiles`
 * renders here with no code change.
 *
 * Validation belongs to the server (`POST /api/v1/recipes/{id}/validate`);
 * the client only shows what it answers, plus the early hints the schema
 * allows. Nothing in this file re-implements a validation rule.
 */

import { el, link, message, mount, panel } from "/assets/core/dom.js";
import { ApiError } from "/assets/core/api.js";
import { buildURL } from "/assets/core/router.js";
import { Prefs, draftKey } from "/assets/core/store.js";
import {
  describeForm,
  emptyRequired,
  errorsByName,
  groupFields,
  groupRecipes,
  localHint,
  providedInputs,
  runBody,
} from "/assets/core/form.js";

/** The output formats the engine accepts. */
const FORMATS = ["article", "thread", "hybrid"];
/** How the operator supplies sources. */
const SOURCE_MODES = ["auto", "explicit", "supplement"];
/** How long after the last keystroke a validation round-trip is sent. */
const VALIDATE_DEBOUNCE_MS = 300;

/** The draft key of this form (one form, one draft). */
const DRAFT = draftKey("new-run");

/** The static controls, in the order the form shows them. */
const STATIC = ["topic", "profile", "format", "source_mode", "urls", "follow_up", "recipe"];

export function newRun(ctx) {
  ctx.setTitle("New run");
  const host = el("div", { className: "view view-new-run" });
  const controller = new AbortController();
  let timer = null;

  const draft = ctx.store.drafts.get(DRAFT, {}) || {};
  // The preselection in the URL wins over the draft and over the remembered
  // preferences: it is the intent the operator shared.
  const preselect = {
    recipe: ctx.query.recipe || ctx.store.prefs.get(Prefs.recipe, "") || draft.recipe || "",
    profile: ctx.query.profile || ctx.store.prefs.get(Prefs.profile, "") || draft.profile || "",
  };

  /** The controls of the rendered form, by name. */
  const refs = {};
  /** The dynamic controls of the selected recipe: {spec, node, local, error}. */
  let dynamic = [];
  /** Fields the operator has interacted with. Errors show only for these, so
   * a fresh form is not covered in red before it has been touched. */
  const touched = new Set();
  /** The last validation answer, so a re-render can restore it. */
  let validation = null;

  async function build() {
    let info;
    try {
      info = await ctx.api.get("/info", undefined, controller.signal);
    } catch (error) {
      mount(host, ctx.errorNode(error));
      return;
    }
    if (controller.signal.aborted) return;
    ctx.store.state.set("info", info);
    mount(host, form(info));
    await applyRecipe(refs.recipe.value);
  }

  // -------------------------------------------------------------------------
  // The form
  // -------------------------------------------------------------------------

  function form(info) {
    // The draft is the base; the preselection (URL, then the remembered
    // convenience) overrides what it names.
    const values = { ...draft, ...preselect };
    refs.topic = text("topic", values.topic || "");
    refs.profile = select("profile", (info.profiles || []).map((p) => p.spec), values.profile || info.default_profile || "");
    refs.format = select("format", FORMATS, values.format || info.default_format || "article");
    refs.source_mode = select("source_mode", SOURCE_MODES, values.source_mode || "auto");
    refs.urls = textarea("source_urls", values.urls || "");
    refs.follow_up = el("input", { type: "checkbox", id: "follow_up" });
    refs.follow_up.checked = Boolean(values.follow_up);
    if (!info.search_configured) refs.follow_up.disabled = true;
    refs.recipe = select("recipe", [], "", "No recipe");
    fillRecipes(refs.recipe, info.recipes || [], values.recipe || "");
    refs.derived = el("p", { className: "form-derived", role: "status" });
    refs.recipeHelp = el("p", { className: "hint recipe-help" });
    refs.fields = el("div", { className: "recipe-fields" });
    refs.status = el("p", { className: "form-status", role: "status" });
    refs.submit = el("button", { type: "submit", className: "primary", disabled: "" }, "Start run");

    refs.recipe.addEventListener("change", () => {
      applyRecipe(refs.recipe.value);
    });
    for (const name of ["topic", "profile", "format", "source_mode", "urls"]) {
      refs[name].addEventListener("input", () => {
        touched.add(name);
        sync();
      });
      refs[name].addEventListener("change", () => {
        touched.add(name);
        sync();
        validate();
      });
    }
    refs.follow_up.addEventListener("change", () => {
      touched.add("follow_up");
      sync();
    });

    const formEl = el(
      "form",
      {
        className: "run-form",
        onsubmit: (event) => {
          event.preventDefault();
          submit();
        },
      },
      row("topic", "Topic", refs.topic, "What the run should produce. Leave it empty and a recipe names the run itself."),
      row("profile", "Profile", refs.profile, "The editorial profile the run writes for."),
      row("format", "Format", refs.format, "The output format of the article."),
      row("source_mode", "Sources", refs.source_mode, "How sources are collected."),
      row("urls", "Explicit URLs", refs.urls, "One URL per line."),
      el(
        "div",
        { className: "field field-checkbox" },
        el("label", { for: "follow_up" }, refs.follow_up, " Follow-up research"),
        info.search_configured
          ? el("p", { className: "hint", text: "Bounded follow-up research on the sources found." })
          : el("p", { className: "hint", text: "Disabled: this server has no search backend configured." }),
      ),
      row("recipe", "Recipe", refs.recipe, "An editorial recipe presets the run: its inputs, its output format and how the topic is derived."),
      refs.recipeHelp,
      refs.fields,
      el("div", { className: "actions" }, refs.submit, refs.derived),
      refs.status,
    );
    return panel("New run", formEl);
  }

  /** Fill the recipe selector, grouped by the output format it presets.
   * `wanted` is the preselection: it is applied here because the options did
   * not exist when the select was created, and a shareable `?recipe=` must
   * survive that. */
  function fillRecipes(node, recipes, wanted) {
    const groups = groupRecipes(recipes);
    for (const group of groups) {
      const optgroup = el("optgroup", { label: group.label });
      for (const recipe of group.recipes) {
        optgroup.append(el("option", { value: recipe.id }, recipe.title || recipe.id));
      }
      node.append(optgroup);
    }
    if (wanted && !node.options.some((option) => option.value === wanted)) {
      // A preselection the server does not offer: keep it visible rather than
      // silently dropping the shared intent.
      node.append(el("option", { value: wanted }, `${wanted} (not listed)`));
    }
    // Exactly one option is selected: the preselection when there is one, the
    // placeholder otherwise.
    for (const option of node.options) option.selected = (option.value || "") === wanted;
  }

  // -------------------------------------------------------------------------
  // The recipe-driven part
  // -------------------------------------------------------------------------

  /** Load the selected recipe's schema and rebuild the dynamic controls. */
  async function applyRecipe(id) {
    resetRecipe();
    if (!id) {
      // No recipe is a valid run: the topic and the sources go through as they
      // are given. Only a recipe that could not be *loaded* blocks the form.
      mount(
        refs.recipeHelp,
        el("span", { text: "Without a recipe the run takes the topic and the sources exactly as they are given." }),
      );
      sync();
      return;
    }
    let detail;
    try {
      detail = await ctx.api.get(`/recipes/${encodeURIComponent(id)}`, undefined, controller.signal);
    } catch (error) {
      refs.submit.disabled = true;
      mount(refs.fields, ctx.errorNode(error));
      return;
    }
    if (controller.signal.aborted) return;

    refs.submit.disabled = false;
    mount(refs.recipeHelp, recipeHelp(detail));
    applyFormatLock(detail);
    applySourcePolicy(detail);

    const remembered = draft.inputs || {};
    // The recipe may group its inputs; the groups render in declaration order
    // (core/form.js owns that rule, the view only paints the headings).
    for (const section of groupFields(describeForm(detail.inputs))) {
      if (section.group) {
        refs.fields.append(el("h3", { className: "field-group", text: section.group }));
      }
      for (const spec of section.fields) {
        const entry = dynamicField(spec);
        entry.node.value = remembered[spec.name] ?? spec.value;
        dynamic.push(entry);
        refs.fields.append(entry.wrapper);
        entry.node.addEventListener("input", () => {
          touched.add(spec.name);
          entry.local.textContent = localHint(spec, entry.node.value);
          sync();
          validate();
        });
        entry.node.addEventListener("change", () => {
          touched.add(spec.name);
          sync();
          validate();
        });
        entry.node.addEventListener("blur", renderErrors);
      }
    }
    sync();
    validate();
  }

  /** Clear the recipe-driven part before rebuilding it. */
  function resetRecipe() {
    dynamic = [];
    mount(refs.fields);
    mount(refs.recipeHelp);
    mount(refs.derived);
    mount(refs.status);
    validation = null;
  }

  /** A recipe that fixes the output format disables and explains the format. */
  function applyFormatLock(detail) {
    const locked = Boolean(detail && detail.format_locked && detail.output_format);
    refs.format.disabled = locked;
    if (locked) refs.format.value = detail.output_format;
    const hint = refs.format.closest(".field")?.querySelector(".hint");
    if (hint) hint.textContent = locked ? `Fixed by the recipe: ${detail.output_format}.` : "The output format of the article.";
  }

  /** A recipe whose source policy forbids explicit URLs disables that field. */
  function applySourcePolicy(detail) {
    const forbidden = Boolean(detail && detail.explicit_urls === "forbidden");
    refs.urls.disabled = forbidden;
    const hint = refs.urls.closest(".field")?.querySelector(".hint");
    if (hint) {
      hint.textContent = forbidden
        ? "This recipe forbids explicit source URLs (source policy)."
        : "One URL per line.";
    }
  }

  /** Build the control one recipe input asks for, from its descriptor. */
  function dynamicField(spec) {
    const id = `input-${spec.name}`;
    const node = buildControl(spec, id);
    // `required` is deliberately not set: the browser's own opinion about
    // dates and URLs would block the submit before the server gets a word.
    // The schema says whether the field is required, and that is what the
    // submit handler checks.
    if (spec.required) node.setAttribute("aria-required", "true");

    const local = el("span", { className: "hint-local" });
    const hint = el(
      "p",
      { className: "hint" },
      spec.help ? el("span", { className: "hint-base", text: spec.help }) : null,
      spec.example ? el("span", { text: ` Example: ${spec.example}.` }) : null,
      spec.kind === "week" ? el("span", { text: ` Week number, ${spec.min}-${spec.max}.` }) : null,
      spec.urls ? el("span", { text: " One URL per line." }) : null,
      spec.pattern ? el("span", { text: ` Pattern: ${spec.pattern}.` }) : null,
      local,
    );
    const error = el("p", { className: "message message-error field-error", hidden: "" });
    const wrapper = el(
      "div",
      { className: `field field-input field-${spec.control}${spec.urls ? " field-urls" : ""}` },
      el(
        "label",
        { for: id },
        spec.label,
        spec.required ? el("span", { className: "required", text: " (required)" }) : null,
      ),
      node,
      hint,
      error,
    );
    return { spec, node, local, error, wrapper };
  }

  /** The element a descriptor asks for. */
  function buildControl(spec, id) {
    // Every bound is written as a content attribute, so what the browser sees
    // and what a test can assert are the same thing.
    if (spec.control === "select") {
      const node = el("select", { id, name: spec.name });
      node.append(el("option", { value: "" }, "—"));
      for (const choice of spec.choices) node.append(el("option", { value: choice }, choice));
      if (spec.required) node.setAttribute("aria-required", "true");
      return node;
    }
    if (spec.control === "textarea") {
      const attributes = { id, name: spec.name, rows: String(spec.rows || 3), spellcheck: "false" };
      if (spec.placeholder) attributes.placeholder = spec.placeholder;
      if (spec.maxLength !== null) attributes.maxlength = String(spec.maxLength);
      return el("textarea", attributes);
    }
    const type = { date: "date", url: "url", number: "number" }[spec.control] || "text";
    const attributes = { id, name: spec.name, type };
    if (spec.required) attributes["aria-required"] = "true";
    if (spec.control === "number") {
      attributes.step = "1";
      attributes.inputmode = "numeric";
      if (spec.min !== null) attributes.min = String(spec.min);
      if (spec.max !== null) attributes.max = String(spec.max);
    }
    if (spec.maxLength !== null) attributes.maxlength = String(spec.maxLength);
    if (spec.placeholder) attributes.placeholder = spec.placeholder;
    return el("input", attributes);
  }

  // -------------------------------------------------------------------------
  // Values, draft and URL
  // -------------------------------------------------------------------------

  /** Every value the form currently holds, keyed by field name. */
  function values() {
    const out = {};
    for (const name of STATIC) {
      const node = refs[name];
      out[name] = node ? (node.type === "checkbox" ? node.checked : node.value) : "";
    }
    for (const entry of dynamic) out[entry.spec.name] = entry.node.value;
    return out;
  }

  /** Remember the form, remember the conveniences, and keep the URL honest. */
  function sync() {
    const current = values();
    const inputs = {};
    for (const entry of dynamic) inputs[entry.spec.name] = entry.node.value;
    ctx.store.drafts.set(DRAFT, { ...current, inputs });
    if (current.profile) ctx.store.prefs.set(Prefs.profile, current.profile);
    if (current.recipe) ctx.store.prefs.set(Prefs.recipe, current.recipe);
    // The URL is the shareable form of the same selection. replaceState keeps
    // the back button on the page instead of walking back through every
    // recipe the operator tried.
    ctx.setQuery(buildURL("/runs/new", { recipe: current.recipe, profile: current.profile }));
    renderErrors();
  }

  // -------------------------------------------------------------------------
  // Live validation
  // -------------------------------------------------------------------------

  /** Ask the server to validate what the operator typed (debounced). */
  function validate() {
    if (timer) clearTimeout(timer);
    const recipe = refs.recipe.value;
    if (!recipe) return;
    timer = setTimeout(() => {
      timer = null;
      runValidate(recipe, false);
    }, VALIDATE_DEBOUNCE_MS);
  }

  /** One validation round-trip. `blocking` reports the failures out loud. */
  async function runValidate(recipe, blocking) {
    const body = { inputs: providedInputs(specs(), values()), profile: refs.profile.value };
    let result;
    try {
      result = await ctx.api.post(`/recipes/${encodeURIComponent(recipe)}/validate`, body);
    } catch (error) {
      // While typing, a failed round-trip is advisory only: it must not block
      // the operator. A submit is different, and says so.
      if (blocking) mount(refs.status, message("error", `Validation failed: ${error.message}`));
      return null;
    }
    if (controller.signal.aborted) return null;
    validation = result;
    renderErrors();
    const derived = result && result.valid && result.topic ? result.topic : "";
    mount(
      refs.derived,
      el(
        "span",
        {
          className: derived ? "derived-topic" : "",
          text: derived ? `Topic the run will use: ${derived}` : "",
        },
      ),
    );
    if (derived && !refs.topic.value.trim()) refs.topic.placeholder = derived;
    return result;
  }

  /** The dynamic descriptors, for the helpers that take them as a list. */
  function specs() {
    return dynamic.map((entry) => entry.spec);
  }

  /** Paint the per-field errors the server answered with. */
  function renderErrors() {
    const map = errorsByName(validation && validation.errors);
    for (const entry of dynamic) {
      const shown = touched.has(entry.spec.name) ? map[entry.spec.name] : undefined;
      if (shown) {
        entry.error.textContent = shown.message;
        entry.error.removeAttribute("hidden");
        entry.node.setAttribute("aria-invalid", "true");
      } else {
        entry.error.textContent = "";
        entry.error.setAttribute("hidden", "");
        entry.node.removeAttribute("aria-invalid");
      }
    }
  }

  // -------------------------------------------------------------------------
  // Submit
  // -------------------------------------------------------------------------

  /** One submit at a time, whatever the outcome: the button is only ever
   * re-enabled here, so an early return cannot leave the form wedged. */
  async function submit() {
    refs.submit.disabled = true;
    try {
      await start();
    } finally {
      refs.submit.disabled = false;
    }
  }

  async function start() {
    const recipe = refs.recipe.value;
    const current = values();
    const base = {
      topic: current.topic,
      profile: current.profile,
      format: current.format,
      source_mode: current.source_mode,
      urls: current.urls,
      follow_up: Boolean(current.follow_up),
      recipe,
    };

    // Everything left empty is shown before anything else: a required field
    // the operator never touched is still a required field.
    const missing = recipe ? emptyRequired(specs(), current) : [];
    for (const name of missing) touched.add(name);
    renderErrors();
    if (missing.length) {
      mount(refs.status, message("error", `Missing: ${missing.join(", ")}.`));
      focus(missing[0]);
      return;
    }
    if (!recipe && !String(current.topic).trim()) {
      touched.add("topic");
      mount(refs.status, message("error", "A topic is required."));
      focus("topic");
      return;
    }

    mount(refs.status, el("span", { text: "Starting…" }));
    if (recipe) {
      // The server is the verdict: ask it before starting, so the operator
      // sees a field error instead of a failed run.
      const result = await runValidate(recipe, true);
      if (!result) return;
      if (!result.valid) {
        const first = (result.errors || []).find((item) => item && item.name);
        mount(refs.status, message("error", summarize(result.errors)));
        if (first) focus(first.name);
        return;
      }
    }

    try {
      const accepted = await ctx.api.post("/runs", runBody({ fields: specs(), values: current, base }));
      ctx.store.drafts.remove(DRAFT);
      ctx.navigate(`/runs/${encodeURIComponent(accepted.id)}`);
      return;
    } catch (error) {
      if (error instanceof ApiError && error.status === 409) {
        // One run at a time: offer the run that is in flight instead of
        // dropping the operator's intent.
        const inFlight = (error.extra && error.extra.in_flight) || "";
        mount(
          refs.status,
          message("error", inFlight ? `A run is already in flight: ${inFlight}.` : error.message),
          inFlight ? link(`/runs/${encodeURIComponent(inFlight)}`, "Open the run in flight") : null,
        );
        return;
      }
      mount(refs.status, message("error", error && error.message ? error.message : String(error)));
    }
  }

  /** Move the keyboard to the offending control. */
  function focus(name) {
    const entry = dynamic.find((item) => item.spec.name === name);
    if (entry) {
      entry.node.focus();
      return;
    }
    const node = refs[name];
    if (node) node.focus();
  }

  build();

  return {
    el: host,
    destroy() {
      if (timer) clearTimeout(timer);
      controller.abort();
    },
  };
}

/** One static field row: label, control, hint. */
function row(name, label, control, hint) {
  return el(
    "div",
    { className: `field field-${name}` },
    el("label", { for: control.id || name }, label),
    control,
    hint ? el("p", { className: "hint", text: hint }) : null,
  );
}

/** A one-line input. */
function text(id, value) {
  const node = el("input", { type: "text", id });
  node.value = value;
  return node;
}

/** A multi-line input. */
function textarea(id, value) {
  // No URL placeholder here: the row's hint says what the field takes, and an
  // asset must never mention another origin (TestNoExternalReferences).
  const node = el("textarea", { id, rows: "3", spellcheck: "false" });
  node.value = value;
  return node;
}

/** A select with an optional empty option. */
function select(name, values_, selected, placeholder) {
  const node = el("select", { id: name, name });
  if (placeholder) {
    const option = el("option", { value: "" }, placeholder);
    option.selected = !selected;
    node.append(option);
  }
  for (const value of values_) {
    const option = el("option", { value }, value);
    option.selected = value === selected;
    node.append(option);
  }
  return node;
}

/** The recipe's own name and description, plus what it locks. */
function recipeHelp(detail) {
  const parts = [el("strong", { text: detail.title || detail.id })];
  if (detail.description) parts.push(el("span", { text: ` — ${detail.description}` }));
  if (detail.topic_derivation) parts.push(el("span", { text: ` ${detail.topic_derivation}` }));
  return parts;
}

/** A short summary of what the server found wrong. */
function summarize(errors) {
  const items = (errors || []).filter(Boolean);
  if (items.length === 0) return "The recipe rejected the inputs.";
  if (items.length === 1) return items[0].message;
  return `${items.length} inputs need attention.`;
}
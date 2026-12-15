/**
 * The new-run view (issue #176).
 *
 * The route owns the form's *plumbing*: the shareable preselection
 * (`?recipe=<id>&profile=<spec>`), the draft that survives navigation, the
 * submission, and where a 202 or a 409 takes the operator. The recipe-driven
 * dynamic inputs are issue #177; this view keeps the recipe as a single
 * select so the preselection has somewhere to land.
 */

import { el, link, message, panel, table } from "/assets/core/dom.js";
import { ApiError } from "/assets/core/api.js";
import { Prefs, draftKey } from "/assets/core/store.js";

/** The output formats the engine accepts. */
const FORMATS = ["article", "thread", "hybrid"];
/** How the operator supplies sources. */
const SOURCE_MODES = ["auto", "explicit", "supplement"];

/** The form's fields, in declaration order. */
const FIELDS = ["topic", "profile", "format", "source_mode", "urls", "follow_up", "recipe"];

export function newRun(ctx) {
  ctx.setTitle("New run");
  const host = el("div", { className: "view view-new-run" });
  let controller = new AbortController();

  // A draft survives navigation and a reload of the tab; the preselection in
  // the URL wins over it, because that is the intent the operator shared.
  const draft = ctx.store.drafts.get(draftKey("new-run"), {}) || {};
  const preselect = {
    recipe: ctx.query.recipe || ctx.store.prefs.get(Prefs.recipe, "") || draft.recipe || "",
    profile: ctx.query.profile || ctx.store.prefs.get(Prefs.profile, "") || draft.profile || "",
  };

  async function build() {
    let info;
    try {
      info = await ctx.api.get("/info", undefined, controller.signal);
    } catch (error) {
      mountError(host, error);
      return;
    }
    if (controller.signal.aborted) return;
    ctx.store.state.set("info", info);
    mount(host, form(info));
  }

  function form(info) {
    const profiles = (info.profiles || []).map((p) => p.spec);
    const recipes = info.recipes || [];
    const values = { ...draft, ...preselect };

    const topic = input("topic", values.topic || "", { required: true, autofocus: true });
    const profile = select("profile", profiles, values.profile || info.default_profile || "");
    const format = select("format", FORMATS, values.format || info.default_format || "article");
    const sourceMode = select("source_mode", SOURCE_MODES, values.source_mode || "auto");
    const urls = input("urls", values.urls || "", { placeholder: "one URL per line" });
    const followUp = el("input", { type: "checkbox", id: "follow_up", disabled: !info.search_configured });
    followUp.checked = Boolean(values.follow_up);
    const recipe = select("recipe", recipes.map((r) => r.id), values.recipe || "", "No recipe");

    const status = el("p", { className: "form-status", role: "status" });
    const form_ = el(
      "form",
      {
        className: "run-form",
        onsubmit: (event) => {
          event.preventDefault();
          submit();
        },
      },
      field("topic", "Topic", topic, "What the run should produce."),
      field("profile", "Profile", profile, "The editorial profile the run writes for."),
      field("format", "Format", format, "The output format of the article."),
      field("source_mode", "Sources", sourceMode, "How sources are collected."),
      field("urls", "URLs", urls, "Explicit sources, one per line."),
      el(
        "div",
        { className: "field field-checkbox" },
        el("label", { for: "follow_up" }, followUp, " Follow-up research"),
        info.search_configured ? null : el("p", { className: "hint", text: "No search backend configured." }),
      ),
      field("recipe", "Recipe", recipe, "An editorial recipe presets the run."),
      el("div", { className: "actions" }, el("button", { type: "submit", className: "primary" }, "Start run")),
      status,
    );

    // Remember every field as it changes: an accidental navigation must not
    // lose what the operator typed.
    for (const node of [topic, profile, format, sourceMode, urls, followUp, recipe]) {
      node.addEventListener("input", () => save({
        topic: topic.value,
        profile: profile.value,
        format: format.value,
        source_mode: sourceMode.value,
        urls: urls.value,
        follow_up: followUp.checked,
        recipe: recipe.value,
      }));
    }

    function save(values) {
      ctx.store.drafts.set(draftKey("new-run"), values);
      if (values.profile) ctx.store.prefs.set(Prefs.profile, values.profile);
      if (values.recipe) ctx.store.prefs.set(Prefs.recipe, values.recipe);
    }

    async function submit() {
      const body = {
        topic: topic.value.trim(),
        profile: profile.value,
        format: format.value,
        source_mode: sourceMode.value,
        urls: urls.value.split("\n").map((line) => line.trim()).filter(Boolean),
        follow_up: followUp.checked,
        recipe: recipe.value,
      };
      if (!body.topic) {
        mount(status, message("error", "A topic is required."));
        return;
      }
      mount(status, el("span", { text: "Starting…" }));
      try {
        const accepted = await ctx.api.post("/runs", body);
        ctx.store.drafts.remove(draftKey("new-run"));
        ctx.navigate(`/runs/${encodeURIComponent(accepted.id)}`);
      } catch (error) {
        if (!(error instanceof ApiError)) throw error;
        if (error.status === 409) {
          // One run at a time: offer the run that is in flight instead of
          // dropping the operator's intent.
          const inFlight = (error.extra && error.extra.in_flight) || "";
          mount(
            status,
            message(
              "error",
              inFlight
                ? `A run is already in flight: ${inFlight}.`
                : error.message,
            ),
            inFlight ? link(`/runs/${encodeURIComponent(inFlight)}`, "Open the run in flight") : null,
          );
          return;
        }
        mount(status, message("error", error.message));
      }
    }

    return panel("New run", form_, recipes.length ? recipeSummary(recipes) : null);
  }

  build();

  return {
    el: host,
    destroy() {
      controller.abort();
    },
  };
}

/** A labelled input. */
function input(name, value, props) {
  return el("input", Object.assign({ type: "text", id: name, name, value }, props));
}

/** A labelled select; `values` are strings or {id, …} records. `placeholder`
 * adds an empty option, used for the optional fields. */
function select(name, values, selected, placeholder) {
  const node = el("select", { id: name, name });
  if (placeholder) {
    const option = el("option", { value: "" }, placeholder);
    option.selected = !selected;
    node.append(option);
  }
  for (const value of values) {
    const spec = typeof value === "string" ? value : value.id || value.spec;
    const option = el("option", { value: spec }, spec);
    option.selected = spec === selected;
    node.append(option);
  }
  if (selected && ![...node.options].some((o) => o.selected)) {
    // A preselection the server does not offer yet: keep it visible rather
    // than silently dropping the shared intent.
    const option = el("option", { value: selected }, `${selected} (not listed)`);
    option.selected = true;
    node.append(option);
  }
  return node;
}

/** A field row: label, control, hint. */
function field(name, label, control, hint) {
  return el(
    "div",
    { className: `field field-${name}` },
    el("label", { for: name }, label),
    control,
    hint ? el("p", { className: "hint", text: hint }) : null,
  );
}

/** The recipes the operator can pick, with their declared inputs. */
function recipeSummary(recipes) {
  return panel(
    "Recipes",
    table(
      ["Recipe", "Format", "Inputs"],
      recipes.map((recipe) => [
        link(`/runs/new?recipe=${encodeURIComponent(recipe.id)}`, recipe.title || recipe.id),
        recipe.output_format || "",
        (recipe.inputs || []).map((input) => input.name).join(", "),
      ]),
    ),
  );
}

function mountError(host, error) {
  host.replaceChildren(message("error", error && error.message ? error.message : String(error)));
}
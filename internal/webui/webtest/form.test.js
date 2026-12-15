/**
 * The recipe form schema (issue #177), tested without a browser.
 *
 * These are the "component tests for each input type" the ticket asks for:
 * every control the engine can express is asserted here, plus the fixtures of
 * the recipes `newsroom-profiles` actually ships (date, int with bounds, week,
 * free text with a length bound, and the `*_urls` inputs).
 */

import assert from "node:assert/strict";
import test from "node:test";

import {
  CONTROLS,
  MULTILINE_MAX,
  WEEK_DEFAULT_MAX,
  WEEK_DEFAULT_MIN,
  describeForm,
  describeInput,
  emptyRequired,
  errorsByName,
  groupRecipes,
  isURLList,
  labelFor,
  localHint,
  parseURLList,
  providedInputs,
  runBody,
} from "/assets/core/form.js";

/**
 * The input shapes the shipped recipes declare, transcribed from
 * newsroom-profiles (authors/javi/recipes/*.yaml). If a recipe adds an input,
 * it must be one of these shapes or a new case here.
 */
const SHIPPED = [
  { name: "date", type: "date", required: true },
  { name: "opponent", type: "string", required: true, max: 128 },
  { name: "baseline", type: "string", required: false, max: 256 },
  { name: "stats_urls", type: "string", required: false, max: 8192 },
  { name: "season", type: "int", required: true, min: 1960, max: 2100 },
  { name: "week", type: "week", required: false, min: 1, max: 18 },
  { name: "source_text", type: "string", required: false, max: 8192 },
  { name: "mode", type: "string", required: false, default: "consolidated" },
  { name: "source", type: "url" },
];

// ---------------------------------------------------------------------------
// One control per input type
// ---------------------------------------------------------------------------

test("a date input becomes a date picker", () => {
  const field = describeInput({ name: "date", type: "date", required: true });
  assert.equal(field.control, "date");
  assert.equal(field.type, "date");
  assert.equal(field.required, true);
  assert.equal(field.maxLength, null, "a date picker is not length-bounded");
});

test("a week input becomes a bounded number control", () => {
  const declared = describeInput({ name: "week", type: "week", min: 1, max: 18 });
  assert.equal(declared.control, "number");
  assert.equal(declared.kind, "week");
  assert.equal(declared.min, 1);
  assert.equal(declared.max, 18, "the recipe's own range wins");

  const bare = describeInput({ name: "week", type: "week" });
  assert.equal(bare.min, WEEK_DEFAULT_MIN);
  assert.equal(bare.max, WEEK_DEFAULT_MAX, "the engine's assumed season range");
});

test("an int input becomes a number control honouring min and max", () => {
  const field = describeInput({ name: "season", type: "int", min: 2000, max: 2100 });
  assert.equal(field.control, "number");
  assert.equal(field.kind, "int");
  assert.equal(field.min, 2000);
  assert.equal(field.max, 2100);

  const open = describeInput({ name: "limit", type: "int" });
  assert.equal(open.min, null, "an unbounded side stays null");
  assert.equal(open.max, null);
});

test("a url input becomes a url control", () => {
  const field = describeInput({ name: "source", type: "url" });
  assert.equal(field.control, "url");
  assert.equal(field.placeholder, "Absolute URL", "a scheme-less hint: no asset names another origin");
});

test("a short string becomes a text input, a long one a textarea", () => {
  assert.equal(describeInput({ name: "opponent", type: "string", max: 128 }).control, "text");
  assert.equal(describeInput({ name: "baseline", type: "string", max: 256 }).control, "text");
  assert.equal(describeInput({ name: "note", type: "string", max: 8192 }).control, "textarea");
  assert.equal(describeInput({ name: "free", type: "string" }).control, "text");
  assert.equal(MULTILINE_MAX, 256, "the threshold is a documented constant");

  const long = describeInput({ name: "note", type: "string", max: 8192 });
  assert.equal(long.maxLength, 8192, "the textarea carries the length bound");
  assert.ok(long.rows >= 3);
});

test("an input with choices becomes a select carrying every choice", () => {
  const field = describeInput({
    name: "beat",
    type: "string",
    default: "dolphins",
    choices: ["dolphins", "jets", "bills"],
  });
  assert.equal(field.control, "select");
  assert.deepEqual(field.choices, ["dolphins", "jets", "bills"]);
  assert.equal(field.value, "dolphins", "the default seeds the select");
});

test("choices win over the declared type", () => {
  const field = describeInput({ name: "tone", type: "int", choices: ["1", "2"] });
  assert.equal(field.control, "select");
});

test("a *_urls string input is a textarea that takes one URL per line", () => {
  const field = describeInput({ name: "stats_urls", type: "string", max: 8192 });
  assert.equal(field.control, "textarea");
  assert.equal(field.urls, true);
  assert.equal(field.kind, "urls");

  const short = describeInput({ name: "film_urls", type: "string", max: 64 });
  assert.equal(short.control, "textarea", "the name decides, not the length");
});

test("isURLList only claims string inputs", () => {
  assert.equal(isURLList("report_urls", "string"), true);
  assert.equal(isURLList("report_urls", "url"), false, "a single URL input is not a list");
  assert.equal(isURLList("report", "string"), false);
  assert.equal(isURLList("my_urls", "string"), true);
});

test("a pattern reaches the descriptor as a hint, never as a gate", () => {
  const field = describeInput({ name: "slug", type: "string", pattern: "^[a-z0-9-]+$" });
  assert.equal(field.pattern, "^[a-z0-9-]+$");
  assert.equal(localHint(field, "week-7"), "");
  assert.match(localHint(field, "Week 7"), /Expected to match/);
});

test("an invalid pattern degrades to no hint instead of throwing", () => {
  // A Go regexp the JS engine cannot compile must not break the field.
  const field = describeInput({ name: "odd", type: "string", pattern: "(?P<x>a" });
  assert.equal(localHint(field, "anything"), "");
});

test("required, default and description carry through to the control", () => {
  const field = describeInput({
    name: "date",
    type: "date",
    required: true,
    description: "  The game date.  ",
  });
  assert.equal(field.required, true);
  assert.equal(field.help, "The game date.", "the help text is the description, trimmed");
  assert.equal(field.value, "");
});

test("an unknown type falls back to a text input", () => {
  // The loader rejects unknown types; the form still renders something.
  const field = describeInput({ name: "x", type: "tensor" });
  assert.equal(field.control, "text");
  assert.ok(CONTROLS.includes(field.control));
});

test("describeForm keeps declaration order and tolerates a missing list", () => {
  const fields = describeForm(SHIPPED);
  assert.deepEqual(
    fields.map((field) => field.name),
    SHIPPED.map((input) => input.name),
  );
  assert.deepEqual(describeForm(undefined), []);
  assert.deepEqual(describeForm([]), []);
});

test("every input shape the shipped recipes declare maps to a known control", () => {
  for (const input of SHIPPED) {
    const field = describeInput(input);
    assert.ok(CONTROLS.includes(field.control), `${input.name}: ${field.control}`);
    assert.ok(field.label.length > 0, `${input.name} has a label`);
  }
});

// ---------------------------------------------------------------------------
// Labels, URL lists and the early hints
// ---------------------------------------------------------------------------

test("a label reads like prose, and a declared label wins", () => {
  assert.equal(labelFor("game_date"), "Game Date");
  assert.equal(labelFor("stats_urls"), "Stats Urls");
  assert.equal(labelFor("anything", { label: "Game date" }), "Game date");
});

test("parseURLList accepts one per line and the pasted forms the recipes document", () => {
  assert.deepEqual(parseURLList("https://a.example\nhttps://b.example"), ["https://a.example", "https://b.example"]);
  assert.deepEqual(parseURLList("https://a.example https://b.example"), ["https://a.example", "https://b.example"]);
  assert.deepEqual(parseURLList("https://a.example, https://b.example"), ["https://a.example", "https://b.example"]);
  assert.deepEqual(parseURLList("\n  \n"), [], "empty input, empty list");
  assert.deepEqual(parseURLList(undefined), []);
});

test("the early hints cover the numeric, url, date and length bounds", () => {
  const int = describeInput({ name: "season", type: "int", min: 1960, max: 2100 });
  assert.equal(localHint(int, "2026"), "");
  assert.match(localHint(int, "2200"), /at most 2100/);
  assert.match(localHint(int, "1900"), /at least 1960/);
  assert.match(localHint(int, "abc"), /whole number/);
  assert.equal(localHint(int, ""), "", "an empty field has nothing to say");

  const url = describeInput({ name: "source", type: "url" });
  assert.equal(localHint(url, "https://a.example"), "");
  assert.match(localHint(url, "a.example"), /absolute http\(s\) URL/);

  const date = describeInput({ name: "date", type: "date" });
  assert.equal(localHint(date, "2026-10-27"), "");
  assert.equal(localHint(date, "2026-10-27T12:00:00Z"), "", "an RFC 3339 timestamp is a date too");
  assert.match(localHint(date, "27/10/2026"), /YYYY-MM-DD/);

  const text = describeInput({ name: "opponent", type: "string", max: 8 });
  assert.equal(localHint(text, "Jets"), "");
  assert.match(localHint(text, "aaaaaaaaaaaaa"), /Longer than 8/);

  const urls = describeInput({ name: "stats_urls", type: "string" });
  assert.equal(localHint(urls, "https://a.example"), "");
  assert.match(localHint(urls, "https://a.example not-a-url"), /1 entry is not http\(s\) URLs/);
});

// ---------------------------------------------------------------------------
// Server errors, required fields and the request body
// ---------------------------------------------------------------------------

test("the server's field errors map onto field names", () => {
  const map = errorsByName([
    { name: "date", code: "missing", message: "missing required input" },
    { name: "", code: "invalid", message: "a problem with no field" },
  ]);
  assert.deepEqual(Object.keys(map), ["date"]);
  assert.equal(map.date.code, "missing");
  assert.deepEqual(errorsByName(undefined), {});
});

test("an empty required input is reported so the form can block the submit", () => {
  const fields = describeForm([
    { name: "date", type: "date", required: true },
    { name: "opponent", type: "string", required: true },
    { name: "baseline", type: "string" },
  ]);
  assert.deepEqual(emptyRequired(fields, { date: "  ", opponent: "Jets" }), ["date"]);
  assert.deepEqual(emptyRequired(fields, {}), ["date", "opponent"]);
  assert.deepEqual(emptyRequired(fields, { date: "2026-10-27", opponent: "Jets" }), []);
});

test("providedInputs sends what the operator typed, never the default back", () => {
  const fields = describeForm([
    { name: "date", type: "date", required: true },
    { name: "beat", type: "string", default: "dolphins" },
    { name: "note", type: "string" },
  ]);
  assert.deepEqual(providedInputs(fields, { date: "2026-10-27", beat: "dolphins", note: "  " }), {
    date: "2026-10-27",
  });
  assert.deepEqual(providedInputs(fields, { beat: "jets" }), { beat: "jets" });
});

test("runBody mirrors the run flags and only carries a recipe when one is chosen", () => {
  const fields = describeForm([
    { name: "date", type: "date", required: true },
    { name: "stats_urls", type: "string" },
  ]);
  const body = runBody({
    fields,
    values: { date: "2026-10-27", stats_urls: "https://a.example https://b.example" },
    base: { topic: "", profile: "javi", format: "article", source_mode: "auto", urls: "https://c.example", follow_up: true, recipe: "postgame-analysis" },
  });
  assert.deepEqual(body, {
    topic: "",
    profile: "javi",
    format: "article",
    source_mode: "auto",
    urls: ["https://c.example"],
    follow_up: true,
    recipe: "postgame-analysis",
    recipe_inputs: { date: "2026-10-27", stats_urls: "https://a.example https://b.example" },
  });

  const plain = runBody({ fields, values: {}, base: { topic: "Anything", source_mode: "auto" } });
  assert.equal(plain.recipe, undefined, "no recipe, no recipe key");
  assert.equal(plain.recipe_inputs, undefined, "no inputs, no inputs key");
  assert.equal(plain.topic, "Anything");
  assert.deepEqual(plain.urls, []);
});

// ---------------------------------------------------------------------------
// The recipe selector
// ---------------------------------------------------------------------------

test("recipes are grouped by the output format they preset", () => {
  const groups = groupRecipes([
    { id: "a", output_format: "article" },
    { id: "b", output_format: "thread" },
    { id: "c" },
    { id: "d", output_format: "article" },
  ]);
  assert.deepEqual(
    groups.map((group) => [group.label, group.recipes.map((r) => r.id)]),
    [
      ["Article", ["a", "d"]],
      ["Thread", ["b"]],
      ["Configured default", ["c"]],
    ],
  );
});

test("an unknown format keeps its own label", () => {
  const groups = groupRecipes([{ id: "a", output_format: "digest" }]);
  assert.equal(groups[0].label, "digest");
  assert.deepEqual(groupRecipes(undefined), []);
});
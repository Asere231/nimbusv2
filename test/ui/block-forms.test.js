// Every kind of thing has a shape and a symbol of its own.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { KINDS } from "../../internal/ui/static/map-kinds.js";
import { FORMS, formOf, highOf, plainWord, lookOf, LOOK, cloudOf, INKS, inkOf } from "../../internal/ui/static/block-forms.js";
import { SHEET, SYMBOLS } from "../../internal/ui/static/block-symbols.js";
import { GROUPS } from "../../internal/ui/static/map-kinds.js";
import { PROVIDERS } from "../../internal/ui/static/block-layout.js";

test("every kind has a shape, and every shape is of some kind", () => {
  const used = new Set(Object.keys(KINDS).map(formOf));
  assert.deepEqual([...used].sort(), Object.keys(FORMS).sort());
  for (const f of Object.values(FORMS)) assert.ok(f.high >= 5 && f.high <= 23);
});

test("every kind has a symbol of its own, and there is none too many", () => {
  assert.deepEqual(Object.keys(SYMBOLS).sort(), Object.keys(KINDS).sort());
  assert.equal(new Set(Object.values(SYMBOLS)).size, Object.keys(SYMBOLS).length, "two kinds have one symbol");
  // Only what a path may have, and beginning where a pen is put down.
  for (const [k, p] of Object.entries(SYMBOLS)) assert.match(p, /^M[-MmLlHhVvCcSsAaZz\d., ]+$/, k);
});

test("a symbol's pen stays in its square", () => {
  // Every absolute place; the relative ones start from there and are short.
  for (const [k, p] of Object.entries(SYMBOLS)) for (const [, x, y] of p.matchAll(/[ML](-?[\d.]+)[ ,]?(-?[\d.]+)/g)) assert.ok(+x >= 1 && +x <= 23 && +y >= 1 && +y <= 23, `${k}: ${x} ${y}`);
});

test("a field may make a machine lower or higher, and nothing else does", () => {
  const vm = (size) => highOf({ kind: "house", building: true, r: { cloud: "azure", type: "Microsoft.Compute/virtualMachines", body: { properties: { hardwareProfile: { vmSize: size } } } } });
  assert.ok(vm("Standard_D16s_v5") > vm("Standard_D2s_v5") && vm("Standard_D2s_v5") > vm("Standard_B1s"));
  assert.equal(highOf({ kind: "house", building: true, r: { cloud: "azure", type: "Microsoft.Compute/virtualMachines", body: {} } }), FORMS.tower.high);
  assert.equal(highOf({ kind: "inn", building: true, r: null }), FORMS.cube.high);
});

test("the words are plain ones", () => {
  assert.equal(plainWord({ kind: "city", cloud: "gcp" }), "project"); assert.equal(plainWord({ kind: "ward", r: {} }), "resource group");
  assert.equal(plainWord({ kind: "steps", building: true }), "queue");
});

test("a state is its own look, and a planned one is never taken for a real one", () => {
  const n = (state, r = { cloud: "azure", type: "x", backing: "real" }) => ({ r, status: { state } });
  assert.equal(lookOf(n("failed")).state, LOOK.failed); assert.equal(lookOf(n("none")).state, 0); assert.equal(lookOf(n("ok")).real, 1);
  assert.deepEqual(lookOf(n("planned", { ghost: true })), { state: LOOK.planned, real: 0 });
  assert.equal(new Set(Object.values(LOOK)).size, Object.keys(LOOK).length);
});

test("the three providers have three colours, and each group of things its ink", () => {
  assert.equal(new Set(["azure", "aws", "gcp"].map((c) => cloudOf(c).color)).size, 3);
  assert.ok(cloudOf("other").tag);
  for (const k of Object.keys(KINDS)) assert.ok(inkOf(k)); for (const g of Object.keys(GROUPS)) assert.ok(INKS[g], g);
});

test("the sheet has a cell for every kind of every provider, so that no symbol is written over another", () => {
  assert.ok(Object.keys(KINDS).length * PROVIDERS.length <= SHEET * SHEET, `${Object.keys(KINDS).length * PROVIDERS.length} do not fit in ${SHEET * SHEET}`);
});

test("the style sheet of the view touches no other view", () => {
  const css = readFileSync(new URL("../../internal/ui/static/block.css", import.meta.url), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
  for (const [, rule] of css.matchAll(/(?:^|\})\s*([^{}]+)\{/g)) for (const s of rule.split(",")) assert.match(s.trim(), /^\[data-look="blocks"\]/, s);
});

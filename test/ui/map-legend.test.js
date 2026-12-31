// The page of the views itself, in a window that is made of nothing: the legend
// is open, and a view is opened whose picture is not there yet.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

// Whatever is asked of it is there, does nothing and keeps what it is given.
function nothing(own = {}) {
  const kept = new Map(Object.entries(own));
  return new Proxy(function () {}, {
    get: (_, k) => { if (k === Symbol.iterator) return function* () {}; if (k === Symbol.toPrimitive) return () => 0; if (k === "then") return undefined; if (!kept.has(k)) kept.set(k, nothing()); return kept.get(k); },
    set: (_, k, v) => { kept.set(k, v); return true; }, apply: () => nothing(), construct: () => nothing(), has: () => true,
  });
}
const elements = new Map(), el = (s) => { if (!elements.has(s)) elements.set(s, nothing({ hidden: false, clientWidth: 1440, clientHeight: 900, innerHTML: "", value: "", contains: () => false, querySelectorAll: () => [] })); return elements.get(s); };
const stored = { "nimbus.panels": JSON.stringify({ legend: true }) };
Object.assign(globalThis, {
  document: nothing({ querySelector: el, querySelectorAll: () => [], getElementById: el, activeElement: { tagName: "BODY" }, createElement: () => nothing({ dataset: {} }), createComment: () => nothing() }),
  localStorage: { getItem: (k) => stored[k] ?? null, setItem: (k, v) => { stored[k] = v; } }, sessionStorage: { getItem: () => "1", setItem() {} },
  location: { search: "", href: "http://localhost:4700/" }, requestAnimationFrame: () => 0, ResizeObserver: class { observe() {} }, Path2D: class {}, matchMedia: () => ({ matches: true, addEventListener() {} }), addEventListener() {}, innerWidth: 1440, innerHeight: 900, devicePixelRatio: 1,
});
globalThis.window = globalThis;

const { VIEWS } = await import("../../internal/ui/static/views.js"), { state } = await import("../../internal/ui/static/state.js"), { initMap, updateMap } = await import("../../internal/ui/static/map-view.js");

test("a view that opens for the first time is drawn though the legend is open", async () => {
  for (const r of JSON.parse(readFileSync(new URL("../../internal/ui/static/fixture.json", import.meta.url))).resources) state.all.set(r.id.toLowerCase(), r);
  state.rev++;
  const drawn = new Set(), ready = new Map();
  const views = VIEWS.map((v) => ({ ...v, picture: { ...v.picture, write: () => nothing(),
    make: () => new Promise((ok) => ready.set(v.id, () => ok(nothing({ setModel: () => { drawn.add(v.id); return { heights: nothing() }; }, portrait: () => nothing() })))) } }));
  initMap({ views, onSelect() {}, onReplayClose() {} });
  for (const v of [...views, ...views]) {
    state.mode = v.id;
    updateMap();
    if (ready.has(v.id)) { updateMap(); ready.get(v.id)(); ready.delete(v.id); await new Promise((r) => setTimeout(r, 20)); }
    assert.ok(drawn.has(v.id), `${v.label} is empty: ${el("#map-failed-why").textContent}`);
    assert.equal(el("#map-failed").hidden, true, `${v.label}: ${el("#map-failed-why").textContent}`);
  }
});

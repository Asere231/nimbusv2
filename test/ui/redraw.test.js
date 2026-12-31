// When Classic draws again. One redraw of a cluster with 480 pods costs about
// 100 ms, and a rolling restart sends a change every few milliseconds: drawn
// each time, the page had 19 frames a second.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { pacer } from "../../internal/ui/static/pace.js";

function clock(cost) {
  let t = 0; const queue = [], drawn = [];
  const at = (when, fn) => { queue.push({ when, fn }); }, frame = (fn) => at(Math.floor(t / 16 + 1) * 16, fn), later = (fn, ms) => at(t + ms, fn);
  const pace = pacer(() => { drawn.push(t); t += cost; }, { now: () => t, frame, later });
  const until = (end, each) => { while (t < end) { queue.sort((a, b) => a.when - b.when); const next = queue[0]; if (next && next.when <= t + 1) { queue.shift(); t = Math.max(t, next.when); next.fn(); } else { t += 1; if (each) each(t); } } };
  return { pace, drawn, until, now: () => t };
}
test("a cheap drawing is redrawn at the next frame, every time", () => {
  const c = clock(2); c.until(1000, () => c.pace.ask()); assert.ok(c.drawn.length > 50, String(c.drawn.length));
});
test("a costly drawing leaves most of the time to the page, and is never more than a second behind", () => {
  const c = clock(100); c.until(10000, () => c.pace.ask());
  assert.ok(c.drawn.length * 100 < 10000 * 0.3, `${c.drawn.length} drawings`);
  for (let i = 1; i < c.drawn.length; i++) assert.ok(c.drawn[i] - c.drawn[i - 1] <= 1100);
});
test("the last change is always drawn", () => {
  const c = clock(100); c.pace.ask(); c.until(120); c.pace.ask(); const asked = c.now(); c.until(3000); assert.ok(c.drawn.at(-1) > asked); assert.equal(c.pace.waiting(), false);
});
test("what a person does is drawn at the next frame, however costly", () => {
  const c = clock(100); c.pace.ask(); c.until(130); c.pace.ask(); const asked = c.now(); c.pace.ask(true); c.until(asked + 40); assert.ok(c.drawn.at(-1) - asked <= 32, `${c.drawn.at(-1) - asked} ms`);
  const n = c.drawn.length; c.until(4000); assert.equal(c.drawn.length, n, "and not once more for the one that waited");
});
test("many asks that cannot wait are one drawing", () => {
  const c = clock(1); for (let i = 0; i < 50; i++) c.pace.ask(true); c.until(100); assert.equal(c.drawn.length, 1);
});
test("the maps keep their own pace: only Classic waits", () => {
  const s = readFileSync(new URL("../../internal/ui/static/render.js", import.meta.url), "utf8"); assert.match(s, /pace\.ask\(Boolean\(soon\) \|\| onMap\(\)\)/);
});

// The sheets that the painters of the 2D map keep their pictures on. A stock
// that is full must lose its OLDEST sheet: it once lost the newest, so that
// every picture made a canvas of 4 MB for itself and the page died at 12 GB.
import { test } from "node:test";
import assert from "node:assert/strict";
import { sheets } from "../../internal/ui/static/flat-paint.js";

globalThis.ImageData = globalThis.ImageData || class { constructor(data, width, height) { Object.assign(this, { data, width, height }); } };
function stock(most) {
  const made = [], surface = (width, height) => { const canvas = { width, height }; made.push(canvas); return { canvas, g: { putImageData() {} } }; };
  return { store: sheets(surface, most), made, held: () => made.filter((c) => c.width > 0).length };
}
const FULL = 1024, put = (s, key, side = FULL) => s.store.put(key, side, side, new Uint8ClampedArray(4)).p;

test("a full stock loses the sheet that was used longest ago, and keeps the new one", () => {
  const s = stock(3), [a, b, c] = ["a", "b", "c"].map((k) => put(s, k));
  s.store.begin(); s.store.touch(a);
  const d = put(s, "d");
  assert.deepEqual([a, b, c, d].map((p) => p.gone), [false, true, false, false]);
});

test("small pictures go on one sheet, also when the stock is full", () => {
  const s = stock(3); for (const k of ["a", "b", "c"]) put(s, k);
  s.store.begin();
  const on = new Set(Array.from({ length: 16 }, () => put(s, "d", 256)));
  assert.equal(on.size, 1); assert.equal(s.made.length, 4);
});

test("what a lost sheet held is given back at once, and not when the browser gets to it", () => {
  const s = stock(3);
  for (let i = 0; i < 200; i++) { s.store.begin(); put(s, "k" + i); assert.ok(s.held() <= 3, `${s.held()} sheets are held after ${i + 1}`); }
});

test("no sheet goes while the square that is being painted still needs it", () => {
  const s = stock(3); s.store.begin();
  const used = Array.from({ length: 6 }, (_, i) => put(s, "k" + i));
  assert.ok(used.every((p) => !p.gone && p.canvas.width > 0));
  s.store.begin(); assert.equal(s.held(), 3, "and the next square starts with no more than the stock");
});

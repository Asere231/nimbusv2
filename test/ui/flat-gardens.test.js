// The gardens and squares of the 2D map: scenery in the place of plain houses.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { buildModel } from "../../internal/ui/static/map-model.js";
import { layoutWorld } from "../../internal/ui/static/map-layout.js";
import { buildTown } from "../../internal/ui/static/map-town.js";
import { gardenAt, withGardens, KINDS } from "../../internal/ui/static/flat-gardens.js";

const all = JSON.parse(readFileSync(new URL("../../internal/ui/static/fixture.json", import.meta.url))).resources;
const townOf = (rs) => buildTown(layoutWorld(buildModel(new Map(rs.map((r) => [r.id.toLowerCase(), r]))))), T = townOf(all), G = withGardens(T);
const plain = (t) => t.items.filter((it) => it.kind === "tenement");

test("some plain houses give way to gardens, and most stay", () => {
  const part = G.gone.length / plain(T).length; assert.ok(part > 0.04 && part < 0.16, `${(part * 100).toFixed(1)} of 100`);
  assert.equal(plain(G).length + G.gone.length, plain(T).length);
  const kinds = new Set(G.gone.map((it) => gardenAt(it.x, it.y).kind)); for (const k of KINDS) assert.ok(kinds.has(k), k);
  assert.ok(G.ground.length > T.ground.length);
});
test("what stands for a resource is never touched, and no garden stands for one", () => {
  const mine = (t) => t.items.filter((it) => it.node); assert.ok(mine(T).length > 50); assert.ok(mine(G).length === mine(T).length && mine(G).every((it, i) => it === mine(T)[i]));
  assert.ok(G.gone.every((it) => !it.node)); assert.equal(G.plots, T.plots); assert.equal(G.boxes, T.boxes);
});
test("the town it is given stays as it is, for 3D is drawn from the same", () => {
  const t = townOf(all), n = t.items.length, m = t.ground.length, k = t.smokes.length; withGardens(t);
  assert.deepEqual([t.items.length, t.ground.length, t.smokes.length], [n, m, k]); assert.equal(plain(t).length, plain(T).length);
});
test("the same ground has the same garden, however often and in whatever order", () => {
  const again = withGardens({ ...T, items: T.items.slice().reverse() }), of = (g) => g.gone.map((it) => `${it.x},${it.y}`).sort().join(); assert.ok(of(again) === of(G));
});
test("a square has one fountain, and no smoke rises where a house has gone", () => {
  const squares = new Set(G.gone.map((it) => gardenAt(it.x, it.y)).filter((g) => g.kind === "square").map((g) => g.key)), more = (t) => t.items.filter((it) => it.kind === "fountain").length;
  assert.ok(squares.size > 3); assert.equal(more(G) - more(T), squares.size);
  assert.ok(G.smokes.length < T.smokes.length); assert.equal(G.smokes.filter((f) => f.node).length, T.smokes.filter((f) => f.node).length);
});

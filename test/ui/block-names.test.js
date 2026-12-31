// The names over the blocks: nothing lies on anything else, nothing is left out
// in silence, and what has failed is always named or counted.

import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { buildModel } from "../../internal/ui/static/map-model.js";
import { layoutBlocks } from "../../internal/ui/static/block-layout.js";
import { blockCamera, fitTo, PLOTS, TOP } from "../../internal/ui/static/block-camera.js";
import { chooseNames, boxOf } from "../../internal/ui/static/block-names.js";
import { project } from "../../internal/ui/static/map-geo.js";
import { PLOT } from "../../internal/ui/static/map-land.js";
import { WIDE, topOf } from "../../internal/ui/static/block-forms.js";

const FIXTURE = JSON.parse(readFileSync(new URL("../../internal/ui/static/fixture.json", import.meta.url))).resources;
const modelOf = (list) => layoutBlocks(buildModel(new Map(list.map((r) => [r.id.toLowerCase(), r]))));
const copies = (n, failed) => Array.from({ length: n }, (_, k) => FIXTURE.map((r) => JSON.parse(JSON.stringify(r).replaceAll("rg-nimbus-app", "rg-" + k).replaceAll(failed ? '"Succeeded"' : "~", failed ? '"Failed"' : "~")))).flat();
const view = { width: 1440, height: 860 };
const look = (m, { v = view, tilt = 0, yaw = 0, zoom = 1 } = {}) => {
  const cam = blockCamera(v, m.world, { ground: () => 0 }), pts = m.providers.flatMap((p) => [[p.x, p.y], [p.x + p.w, p.y], [p.x + p.w, p.y + p.h], [p.x, p.y + p.h]].map(([x, y]) => ({ x: x * PLOT, y: 0, z: y * PLOT })));
  Object.assign(cam, fitTo(pts, v, {}, { yaw, tilt })); cam.scale *= zoom; cam.settle(); return cam;
};
const make = (n, { most = 200, more = 0 } = {}) => ({ node: n, most, h: n.kind === "city" ? 30 : 23, w: Math.min(most, n.name.length * 8) + 70 + (more ? 30 : 0), parts: [] });
const signOf = (many) => ({ text: `${many} failed`, parts: [], w: 80, h: 21, node: null });
const names = (m, cam, more = {}) => chooseNames(m, cam, { make, signOf, last: new Map(), ...more });
const hits = (a, b) => a.x < b.x + b.w - 0.01 && b.x < a.x + a.w - 0.01 && a.y < b.y + b.h - 0.01 && b.y < a.y + a.h - 0.01;
const free = (list, what) => list.forEach((a, i) => list.slice(i + 1).forEach((b) => assert.ok(!hits(a, b), `${what}: ${a.node ? a.node.name : a.text} lies on ${b.node ? b.node.name : b.text}`)));
const nodes = (m) => [...m.nodes.values()].filter((n) => n.at && !n.absent);

const LOOKS = { far: {}, near: { zoom: 3 }, close: { zoom: 7 }, top: { tilt: TOP }, turned: { yaw: 1.6 }, behind: { yaw: 3.1, zoom: 2 }, phone: { v: { width: 390, height: 844 } } };
const small = modelOf(FIXTURE);

for (const [what, l] of Object.entries(LOOKS)) test(`no name lies on another: ${what}`, () => {
  const cam = look(small, l), list = names(small, cam);
  assert.ok(list.length > 2, "hardly any names");
  free(list, what);
  for (const b of list) assert.ok(b.x >= 0 && b.y >= 0 && b.x + b.w <= cam.view.width && b.y + b.h <= cam.view.height, `${b.node && b.node.name} is cut off`);
});

test("every account is named from afar, on a desk and on a phone", () => {
  for (const l of [{}, { v: { width: 390, height: 844 } }]) { const got = names(small, look(small, l)).filter((x) => x.node && x.node.kind === "city").length; assert.equal(got, small.empire.children.length); }
});

test("a chosen block is named, and no name lies on it", () => {
  for (const n of nodes(small)) {
    const cam = look(small, { zoom: 3 }), box = boxOf(n, cam); if (!box) continue;
    const list = names(small, cam, { selected: n.key, blocked: [box] });
    assert.ok(list.some((x) => x.node === n), `${n.name} is chosen and has no name`);
    for (const b of list) assert.ok(!hits(b, box), `${b.node && b.node.name} lies on ${n.name}`);
  }
});

test("a thousand failures in one place are all named or counted", () => {
  const m = modelOf(copies(20, true)), bad = nodes(m).filter((n) => n.status.state === "failed"); assert.ok(bad.length > 100, `only ${bad.length} have failed`);
  for (const l of [{}, { zoom: 2 }, LOOKS.phone]) {
    const cam = look(m, l), list = names(m, cam); free(list, "failed");
    const said = new Set(list.flatMap((x) => [...(x.all || []), ...(x.missed || []), ...(x.node ? [x.node] : [])]));
    const seen = bad.filter((n) => { const p = cam.see(n.at.x * PLOT, 0, n.at.y * PLOT); return p.x > 0 && p.y > 40 && p.x < cam.view.width && p.y < cam.view.height; });
    for (const n of seen) assert.ok(said.has(n), `${n.name} has failed and nothing says so`);
  }
});

test("what has no room is counted on its plate", () => {
  const m = modelOf(copies(12)), list = names(m, look(m)), missed = list.reduce((s, l) => s + (l.missed ? l.missed.length : 0), 0);
  const plates = [...m.nodes.values()].filter((n) => n.poly && !n.at && !n.absent && n.kind !== "city" && n.kind !== "empire").length, named = list.filter((l) => l.node && !l.node.at && l.node.kind !== "city").length;
  assert.equal(named + missed, plates);
});

test("pointing at a plate reads who stands on it, the failed first", () => {
  const cam = look(small), l = names(small, cam).find((x) => x.node && /rg-nimbus/.test(x.node.name)), open = names(small, cam, { opened: l.node.key }).find((x) => x.open).open;
  assert.ok(open.lines.length > 5); assert.equal(open.lines.length + open.rest, l.node.children.filter((c) => !c.absent).length);
  assert.ok(open.lines[0].failed >= open.lines[1].failed);
});

test("a name stays where it was while there is room", () => {
  const last = new Map(), cam = look(small), a = names(small, cam, { last }); cam.x += 3; cam.settle();
  const b = names(small, cam, { last }), at = new Map(b.map((x) => [x.opens || (x.node && x.node.key), x]));
  let moved = 0; for (const x of a) { const y = at.get(x.opens || (x.node && x.node.key)); if (!y || Math.hypot(x.x - y.x, x.y - y.y) > 12) moved++; }
  assert.ok(moved <= 1, `${moved} of ${a.length} jumped`);
});

test("a chosen network, subnet, group or account is named too, from every side", () => {
  for (const n of small.nodes.values()) if (n.poly && !n.at && !n.absent && n.kind !== "empire") for (const l of Object.values(LOOKS)) {
    const cam = look(small, l), [first] = names(small, cam, { selected: n.key, only: true }); assert.equal(first && first.node, n, `${n.name} is chosen and has no name`);
    free(names(small, cam, { selected: n.key, fixed: first }), n.name);
  }
});

test("from straight above no block's name covers its own symbol", () => {
  let seen = 0;
  for (const yaw of [0, 1, 2, -1.2]) for (const n of nodes(small)) {
    const cam = look(small, { tilt: TOP, zoom: 6, yaw }), at = project(n.at.x, n.at.y); cam.x = at.x; cam.y = at.y; cam.settle();
    const l = names(small, cam).find((x) => x.node === n); if (!l || n.status.state === "failed") continue;
    const p = cam.see(n.at.x * PLOT, topOf(n), n.at.y * PLOT), r = (WIDE * 0.22 * cam.scaleAt(p.depth) * PLOTS) / PLOT; seen++;
    assert.ok(!hits(l, { x: p.x - r, y: p.y - r, w: 2 * r, h: 2 * r }), `${n.name} is written over its symbol`);
  }
  assert.ok(seen > 100, "only " + seen);
});

test("an account's name is on its plate or beside it, never at the other end of the picture", () => {
  for (const [what, l] of Object.entries(LOOKS)) {
    const cam = look(small, l);
    for (const b of names(small, cam)) if (b.node && b.node.kind === "city") {
      const n = b.node, c = [[n.x, n.y], [n.x + n.w, n.y], [n.x + n.w, n.y + n.h], [n.x, n.y + n.h]].map(([x, y]) => cam.see(x * PLOT, 0, y * PLOT)); if (c.some((q) => q.behind)) continue;
      const [x, X, y, Y] = [Math.min(...c.map((q) => q.x)), Math.max(...c.map((q) => q.x)), Math.min(...c.map((q) => q.y)), Math.max(...c.map((q) => q.y))];
      assert.ok(b.x < X + 60 && b.x + b.w > x - 60 && b.y < Y + 70 && b.y + b.h > y - 40, `${n.name} is far from its plate, ${what}`);
    }
  }
});

// The names of the 2D map in the window: what is chosen, the edges, a drag.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { buildModel } from "../../internal/ui/static/map-model.js";
import { layoutWorld } from "../../internal/ui/static/map-layout.js";
import { project } from "../../internal/ui/static/map-geo.js";
import { createNames } from "../../internal/ui/static/flat-tags.js";
import { bundled, quarterOf } from "../../internal/ui/static/map-bundles.js";

const all = JSON.parse(readFileSync(new URL("../../internal/ui/static/fixture.json", import.meta.url))).resources, model = layoutWorld(buildModel(new Map(all.map((r) => [r.id.toLowerCase(), r]))));
const measure = (t, role) => String(t).length * (role === "city" || role === "seat" ? 9 : 7);
const say = { measure, badgeOf: (n) => (n.r ? "XX" : ""), stateOf: () => "", markOf: () => "", signs: [], bannerOf: (n) => ({ big: true, lines: [{ text: n.name, role: "city" }], w: 280, h: 58, size: 1 }), chipOf: (n) => ({ lines: [{ text: n.name, role: "city" }], w: 150, h: 26 }) };
const camAt = (x, y, scale) => ({ view: { width: 1400, height: 800 }, nowScale: scale, at: { x, y }, shift: 0, lift: 0, toWorld(sx, sy) { return { x: x + (sx - 700) / scale, y: y + (sy - 400) / scale }; } });
const look = (names, cam, o = {}) => names.choose(cam, model, say, { selected: null, lit: null, bright: null, queues: null, arcs: NONE, opened: null, panels: [{ x: 0, y: 0, w: 1400, h: 44 }], still: true, saidOf: () => "", ...o }), NONE = [];
const nodes = [...model.nodes.values()].filter((n) => !n.absent && n.kind !== "empire" && (n.at || n.mid)), placeOf = (n) => { const m = n.at || n.mid; return project(m.x, m.y); };
const seen = (l) => l.x + l.w > 0 && l.x < 1400 && l.y + l.h > 44 && l.y < 800;

test("what is chosen has its own name in the window, at every scale, whatever it is", () => {
  const names = createNames(); let looked = 0;
  // In the middle of the window, and just under its top edge, where the chips are.
  for (const up of [0, 320]) for (const scale of [0.05, 0.16, 0.42, 1.4]) for (const n of nodes) {
    const p = placeOf(n), { labels } = look(names, camAt(p.x, p.y + up / scale, scale), { selected: n.key, lit: new Set([n.key]) }), own = labels.filter((l) => l.node === n && !l.all); looked++;
    for (const c of labels.filter((l) => l.compact && l.node !== n)) for (const l of own.filter((x) => x.kind === "tag")) assert.ok(l.x >= c.x + c.w || l.x + l.w <= c.x || l.y >= c.y + c.h || l.y + l.h <= c.y, `${n.name} at ${scale} is under a chip`);
    assert.ok(own.some(seen), `${n.name} (${n.kind}) at ${scale}: ${own.length} labels`);
  }
  assert.ok(looked > 200);
});
test("no name lies on the city's chip at the top", () => {
  const names = createNames(); let chips = 0;
  for (const n of nodes.filter((x) => x.at)) { const p = placeOf(n), { labels } = look(names, camAt(p.x, p.y, 0.42)); for (const c of labels.filter((l) => l.compact)) { chips++; for (const l of labels) assert.ok(l === c || l.x >= c.x + c.w || l.x + l.w <= c.x || l.y >= c.y + c.h || l.y + l.h <= c.y, `${l.text} on ${c.lines[0].text}`); } }
  assert.ok(chips > 20);
});
test("in a drag every name moves with the map, and none changes its place", () => {
  const names = createNames(), n = nodes.find((x) => x.at), p = placeOf(n), a = new Map(look(names, camAt(p.x, p.y, 0.42)).labels.filter((l) => l.kind === "tag" && l.id).map((l) => [l.id, l])); let same = 0;
  for (let i = 1; i < 30; i++) for (const l of look(names, camAt(p.x + i * 9, p.y - i * 4, 0.42)).labels) { const was = l.kind === "tag" && l.y > 120 && a.get(l.id); if (!was || was.y < 120) continue; same++; assert.ok(Math.abs(was.x - i * 9 * 0.42 - l.x) < 1e-6 && Math.abs(was.y + i * 4 * 0.42 - l.y) < 1e-6, l.text); }
  assert.ok(same > 100, String(same));
});
test("a plate that stands for many opens a list of who they are", () => {
  const names = createNames(), c = placeOf(model.empire.children.find((x) => !x.absent)), cam = camAt(c.x, c.y, 0.03), many = look(names, cam).labels.find((l) => l.all); assert.ok(many, "there is one");
  const open = look(names, cam, { opened: many.opens }).labels.find((l) => l.open).open; assert.equal(open.rows.length, Math.min(9, many.all.length)); assert.ok(open.x >= 0 && open.x + open.w <= 1400 && open.y >= 44 && open.y + open.h <= 800);
});
test("connections of quarters that are shown as one are one, and none is lost", () => {
  const qs = [...new Set(nodes.filter((n) => n.at).map(quarterOf))], [a, b, c] = qs, in1 = (q) => nodes.find((n) => n.at && quarterOf(n) === q), arc = (x, y, i) => ({ e: { from: in1(x).key, to: in1(y).key }, strength: 0.4, style: { color: "#111" }, pts: [{ x: i, y: 0, z: 0 }, { x: i + 50, y: 9, z: 9 }] });
  const arcs = [arc(a, c, 0), arc(b, c, 1), arc(c, b, 2)], flat = () => 0; assert.equal(bundled(arcs, model, flat).length, 2, "a to c, and b with c");
  const one = bundled(arcs, model, flat, (n) => (quarterOf(n) === b ? a : quarterOf(n))); assert.equal(one.length, 1); assert.equal(one[0].text, "3"); assert.ok(one[0].both);
});
test("two quarters under one plate still have their connections counted between them", () => {
  const qs = [...new Set(nodes.filter((n) => n.at).map(quarterOf))], in1 = (q) => nodes.find((n) => n.at && quarterOf(n) === q), arc = (i) => ({ e: { from: in1(qs[0]).key, to: in1(qs[1]).key }, strength: 0.4, style: { color: "#111" }, pts: [{ x: i, y: 0, z: 0 }, { x: i + 50, y: 9, z: 9 }] });
  const out = bundled([arc(0), arc(1)], model, () => 0, () => qs[0]); assert.equal(out.length, 1); assert.equal(out[0].text, "2");
});

// A city of forty groups, where from far off many are counted together.
const SUB = "/subscriptions/s", rows = [{ id: SUB, type: "Microsoft.Resources/subscriptions", name: "Local", parentId: "", cloud: "azure", body: {} }];
for (let g = 0; g < 40; g++) { const rg = `${SUB}/resourceGroups/rg-${g}`; rows.push({ id: rg, type: "Microsoft.Resources/resourceGroups", name: `rg-${g}`, parentId: SUB, cloud: "azure", body: {} }); for (let i = 0; i < 20; i++) rows.push({ id: `${rg}/providers/Microsoft.KeyVault/vaults/kv-${g}-${i}`, type: "Microsoft.KeyVault/vaults", name: `kv-${g}-${i}`, parentId: rg, cloud: "azure", body: {} }); }
const forty = layoutWorld(buildModel(new Map(rows.map((r) => [r.id.toLowerCase(), r]))));
test("a long list shows nine and says how many more there are", () => {
  const names = createNames(), c = placeOf(forty.empire.children.find((x) => !x.absent)), cam = camAt(c.x, c.y, 0.03), o = { selected: null, lit: null, bright: null, queues: null, arcs: NONE, opened: null, panels: [], still: true, saidOf: () => "" };
  const most = names.choose(cam, forty, say, o).labels.filter((l) => l.all).sort((a, b) => b.all.length - a.all.length)[0]; assert.ok(most.all.length > 9, String(most.all.length));
  const list = names.choose(cam, forty, say, { ...o, opened: most.opens }).labels.find((l) => l.open).open; assert.equal(list.rows.length, 9); assert.ok(list.foot.startsWith(`and ${most.all.length - 9} more`), list.foot);
  // And its connections go to the plate that it is counted in.
  for (const q of most.all) { const b = [...forty.nodes.values()].find((n) => n.building && quarterOf(n) === q); assert.ok(names.whose(b) === most.node, b.name); }
});

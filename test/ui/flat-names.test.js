// The names of the 2D map: which there are at a scale, and where on the map.
import { test } from "node:test";
import assert from "node:assert/strict";
import { buildModel } from "../../internal/ui/static/map-model.js";
import { layoutWorld } from "../../internal/ui/static/map-layout.js";
import { columnOf } from "../../internal/ui/static/map-glow.js";
import { boxAt, namesAt, stepOf, scaleOfStep } from "../../internal/ui/static/flat-names.js";

const SUB = "/subscriptions/s", TYPES = [["Microsoft.Network/networkSecurityGroups", "nsg", 9], ["Microsoft.KeyVault/vaults", "kv", 4], ["Microsoft.ManagedIdentity/userAssignedIdentities", "id", 6], ["Microsoft.Network/routeTables", "rt", 4]];
function world(groups) {
  const all = new Map(), put = (id, type, name, parentId, state = "Succeeded") => all.set(id.toLowerCase(), { id, type, name, parentId, cloud: "azure", status: state, body: { properties: { provisioningState: state } } });
  put(SUB, "Microsoft.Resources/subscriptions", "Local", "");
  for (let g = 0; g < groups; g++) {
    const rg = `${SUB}/resourceGroups/rg-team-${g}`; put(rg, "Microsoft.Resources/resourceGroups", `rg-team-${g}`, SUB);
    for (const [type, short, many] of TYPES) for (let i = 0; i < many; i++) put(`${rg}/providers/${type}/${short}-${g}-${i}`, type, `${short}-${g}-${i}`, rg, (g * 31 + i * 7 + many) % 53 === 0 ? "Failed" : (g * 17 + i) % 71 === 0 ? "Creating" : "Succeeded");
  }
  return layoutWorld(buildModel(all));
}
const measure = (t, role) => String(t).length * (role === "city" || role === "seat" ? 9 : 7);
const say = { measure, badgeOf: (n) => (n.r ? n.name.split("-")[0].toUpperCase() : "") };
const small = world(6), large = world(90), WORLDS = [small, large], STEPS = [-4, -3, -2.34, -1.67, -1, -0.34, 0.34, 1].map((v) => stepOf(2 ** v));
const buildings = (m) => [...m.nodes.values()].filter((n) => n.building && n.at && !n.absent), quarters = (m) => m.empire.children.flatMap((c) => c.children.filter((n) => !n.building && !n.absent));
const hits = (a, b) => a.x < b.x + b.w - 0.01 && b.x < a.x + a.w - 0.01 && a.y < b.y + b.h - 0.01 && b.y < a.y + a.h - 0.01;

test("no name lies on another or on a sign, from the first scale of a step to its last", () => {
  for (const m of WORLDS) for (const step of STEPS) { const p = namesAt(m, step, say), all = [...p.tags, ...p.marks]; for (const s of [scaleOfStep(step), scaleOfStep(step + 1) * 0.999]) {
    const b = all.map((t) => boxAt(t, s)).sort((x, y) => x.x - y.x);
    for (let i = 0; i < b.length; i++) for (let j = i + 1; j < b.length && b[j].x < b[i].x + b[i].w; j++) assert.ok(!hits(b[i], b[j]), `step ${step} at ${s.toFixed(3)}: ${JSON.stringify([b[i], b[j]])}`);
  } }
});
test("whatever has failed or is being built is under exactly one sign, at every scale", () => {
  for (const m of WORLDS) { const bad = buildings(m).filter(columnOf); assert.ok(bad.length > 0); for (const step of STEPS) { const under = namesAt(m, step, say).marks.flatMap((k) => k.of); assert.equal(under.length, bad.length); assert.equal(new Set(under).size, bad.length); } }
});
test("signs that would crowd each other are one, with a number for each state", () => {
  const p = namesAt(large, stepOf(0.05), say), bad = buildings(large).filter(columnOf); assert.ok(p.marks.length < bad.length / 2, `${p.marks.length} signs for ${bad.length}`);
  for (const k of p.marks) assert.equal(k.parts.reduce((a, q) => a + q.count, 0), k.of.length);
  assert.equal(namesAt(large, stepOf(2.4), say).marks.length, bad.length, "close up each has its own");
});
test("every quarter has a name or is counted in the name of another, and their numbers add up", () => {
  for (const m of WORLDS) for (const step of STEPS) {
    const plates = namesAt(m, step, say).tags.filter((t) => t.kind === "quarter"), all = quarters(m), in1 = plates.flatMap((t) => t.of);
    assert.equal(in1.length, all.length); assert.equal(new Set(in1).size, all.length);
    assert.equal(plates.reduce((a, t) => a + t.count, 0), all.reduce((a, n) => a + n.count, 0));
  }
  // A phone has the least room of all: there too the numbers add up.
  for (const w of [large, small]) for (const s of [0.03, 0.05, 0.08, 0.13]) for (const step of [stepOf(s)]) { const t = namesAt(w, step, { ...say, phone: true, wide: 390, high: 780 }).tags.filter((x) => x.kind === "quarter"), of = t.flatMap((x) => x.of); assert.equal(new Set(of).size, t.length ? quarters(w).length : 0); assert.ok(of.every((q) => namesAt(w, step, { ...say, phone: true, wide: 390, high: 780 }).leads.has(q))); if (t.length) assert.equal(t.reduce((a, x) => a + Number(x.said.replace(/\D/g, "")), 0), quarters(w).reduce((a, n) => a + n.count, 0), `phone at ${s}`); }
  const far = namesAt(large, stepOf(0.1), say).tags.filter((t) => t.kind === "quarter"); assert.ok(far.length < 22 && far.length > 6, `${far.length} plates from far off`);
  assert.ok(namesAt(large, stepOf(0.05), say).tags.filter((t) => t.kind === "quarter").length < 45, "from far off there are few");
  const near = namesAt(large, stepOf(0.4), say).tags.filter((t) => t.kind === "quarter"); assert.ok(near.filter((t) => t.of.length === 1).length > quarters(large).length * 0.9, "and with room each has its own");
});
test("close up a building has its whole name, and from farther what has no room is a number of its kind", () => {
  const close = namesAt(small, stepOf(1.6), say), named = close.tags.filter((t) => t.kind === "building" && t.of.length === 1);
  assert.ok(named.length >= buildings(small).length * 0.9, `${named.length} of ${buildings(small).length}`); for (const t of named) assert.equal(t.text, t.node.name);
  const mid = namesAt(small, stepOf(0.42), say).tags.filter((t) => t.kind === "building"), told = mid.flatMap((t) => t.of);
  assert.equal(new Set(told).size, told.length, "nobody is told twice"); assert.ok(mid.some((t) => t.of.length > 1)); assert.ok(told.length > buildings(small).length * 0.8, `${told.length}`);
  for (const t of mid.filter((x) => x.of.length > 1)) { assert.equal(new Set(t.of.map((n) => n.kind)).size, 1); assert.equal(new Set(t.of.map((n) => n.parent)).size, 1); assert.equal(t.count, t.of.length); }
});
test("a name that is there stays when one goes nearer, unless a sign comes down on it", () => {
  for (let step = stepOf(0.3); step < stepOf(2); step++) {
    const a = namesAt(small, step, say), next = namesAt(small, step + 1, say), b = new Map(next.tags.map((t) => [t.id, t])), signs = [1, 2].flatMap((k) => next.marks.map((x) => boxAt(x, scaleOfStep(step + k)))), under = (t) => { const p = boxAt(t, scaleOfStep(step + 1)); return signs.some((x) => hits({ x: p.x - 4, y: p.y - 30, w: p.w + 8, h: p.h + 60 }, x)); };
    const lost = a.tags.filter((t) => t.kind === "building" && t.of.length === 1 && !b.has(t.id) && !under(t)); assert.ok(lost.length === 0, `step ${step}: ${lost.map((t) => t.text)}`);
  }
});
test("the same world has the same names, however its resources arrived", () => {
  const p = namesAt(world(6), stepOf(0.42), say), q = namesAt(small, stepOf(0.42), say); assert.deepEqual(p.tags.map((t) => [t.id, t.dx, t.dy]), q.tags.map((t) => [t.id, t.dx, t.dy]));
});
test("a search names what it finds, from any scale where there is room, and nothing else", () => {
  const one = buildings(large)[200], p = namesAt(large, stepOf(0.08), { ...say, bright: (n) => n === one }), b = p.tags.filter((t) => t.kind === "building");
  assert.deepEqual(b.map((t) => t.node), [one]); assert.equal(b[0].text, one.name);
});
test("where no plate can grow, a quarter is still counted in one", () => {
  // Letters so wide that hardly anything fits, and signs besides.
  const wide = { ...say, measure: (t, role) => measure(t, role) * 2.6 }; let joined = 0;
  for (const m of WORLDS) for (const v of [-5, -4.34, -3.67, -3, -2.67, -2.34, -2]) {
    const p = namesAt(m, stepOf(2 ** v), wide), t = p.tags.filter((x) => x.kind === "quarter"); if (!t.length) continue; joined++;
    const all = quarters(m); assert.equal(new Set(t.flatMap((x) => x.of)).size, all.length); assert.ok(all.every((q) => p.leads.has(q)));
    for (const x of t) assert.equal(Number(x.said.replace(/\D/g, "")), x.of.reduce((a, n) => a + n.count, 0), x.text);
  }
  assert.ok(joined > 5);
});
test("close up hardly a name hangs under its building, where it would seem to be the next one's", () => {
  for (const m of WORLDS) { const t = namesAt(m, stepOf(1.6), say).tags.filter((x) => x.kind === "building" && x.of.length === 1 && !x.hot), low = t.filter((x) => x.place === 4); assert.ok(t.length > 100); assert.ok(low.length < t.length * 0.05, `${low.length} of ${t.length}`); }
});

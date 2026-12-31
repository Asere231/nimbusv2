// Where everything of the Blocks view stands. Pure.
//
// Plates lie on plates: a provider, its account, a resource group, a network,
// a subnet. On the last of them stand the blocks, on a grid. What holds others
// itself, such as a storage account with its containers, has a tray with its own
// block first.
//
// The place of a block comes from its ID and from nothing else. Each asks for
// spots in an order that its ID gives, the same however large the grid is, and
// takes the first that is there and free. So when a grid grows by a row only
// those who wanted a spot in it move, and a newcomer pushes one or two.
//
// One unit is a plot, as in the other views, so that the same page can ask.

import { hash32, drawsOf } from "./map-geo.js";
import { frameAt, boundsOf } from "./map-layout.js";
import { groupType } from "./types.js";
import { FACING } from "./block-camera.js";

const PAD = 0.26, HEAD = 0.5, GAP = 0.3;     // round a plate's contents, before its front, between two
const TRAY = 0.12;                          // round the blocks on a tray
const EDGE = 0.2, FRONT = 0.82;             // round what a provider holds, and its front, where its name is
const BETWEEN = 1.3;                        // between two providers
const LONG = 1.5;                           // how much wider than deep a plate may be
export const PROVIDERS = ["azure", "aws", "gcp"];
const FLAT = frameAt(0, 0, 0);

// ---- the grid --------------------------------------------------------------
// Each grid is the one before it with a row or a column more.
const GRIDS = [[1, 1], [2, 1], [3, 1], [3, 2], [4, 2], [4, 3], [5, 3], [5, 4], [6, 4]];
while (GRIDS.length < 700) { const [c, r] = GRIDS[GRIDS.length - 1]; GRIDS.push(c <= r * 1.25 ? [c + 1, r] : [c, r + 1]); }
// A few spots are left over in a large one, which is what keeps a newcomer from
// having to push.
export function gridFor(n) {
  const want = n < 7 ? n : Math.ceil(n * 1.08), g = GRIDS.find(([c, r]) => c * r >= want);
  return { cols: g[0], rows: g[1] };
}
// spotsFor gives each key its own spot in the grid.
function spotsFor(keys, { cols, rows }, first) {
  const side = 2 ** Math.ceil(Math.log2(Math.max(cols, rows))), taken = new Uint8Array(cols * rows), out = new Map();
  const take = (key, c, r) => { taken[r * cols + c] = 1; out.set(key, { c, r }); };
  if (first) take(first, 0, 0);
  const order = keys.filter((k) => k !== first).map((key) => ({ key, h: hash32(key) })).sort((a, b) => a.h - b.h || (a.key < b.key ? -1 : 1));
  for (const { key } of order) {
    const draw = drawsOf(key); let found = false;
    for (let i = 0; i < 400 && !found; i++) {
      const v = draw(i + 1), c = v % side, r = (v >>> 12) % side;
      if (c < cols && r < rows && !taken[r * cols + c]) { take(key, c, r); found = true; }
    }
    for (let i = 0; i < taken.length && !found; i++) if (!taken[i]) { take(key, i % cols, Math.floor(i / cols)); found = true; }
  }
  return out;
}

// ---- packing plates --------------------------------------------------------
// pack lays boxes in a width, each as far back as it fits. Large ones go first
// and those of about one size by their hash, so that a small change of one is
// not a new order of all. Of a few widths the one that wastes least is taken.
function pack(items) {
  if (items.length === 1) { items[0].x = items[0].y = 0; return { w: items[0].w, h: items[0].h }; }
  const size = (i) => Math.round(Math.log2(i.w * i.h) * 0.8);
  items.sort((a, b) => size(b) - size(a) || a.hash - b.hash || (a.key < b.key ? -1 : 1));
  const area = items.reduce((s, i) => s + (i.w + GAP) * (i.h + GAP), 0), widest = Math.max(...items.map((i) => i.w));
  // The width goes up in steps, for the same reason.
  const usual = 1.16 ** Math.ceil(Math.log(Math.sqrt(area * LONG)) / Math.log(1.16));
  let best = null;
  for (const k of [1, 0.74, 0.86, 1.16, 1.35]) {
    const t = lay(items, Math.max(widest, usual * k)), long = t.w / t.h, cost = t.w * t.h * (1 + 0.5 * Math.max(0, long - 2.2) + 0.9 * Math.max(0, 0.9 - long));
    if (!best || cost < best.cost * 0.97) best = { ...t, cost };
  }
  items.forEach((it, i) => Object.assign(it, best.at[i]));
  return { w: best.w, h: best.h };
}
function lay(items, wide) {
  const at = [];
  let line = [{ x: 0, w: wide + GAP, y: 0 }], w = 0, h = 0;
  for (const it of items) {
    const need = it.w + GAP; let best = null;
    for (let i = 0; i < line.length; i++) {
      if (line[i].x + need > wide + GAP + 1e-6) break;
      let y = 0; for (let j = i, left = need; left > 1e-6 && j < line.length; j++) { y = Math.max(y, line[j].y); left -= line[j].w; }
      if (!best || y < best.y - 1e-6) best = { i, y, x: line[i].x };
    }
    at.push({ x: best.x, y: best.y });
    const next = line.slice(0, best.i); next.push({ x: best.x, w: need, y: best.y + it.h + GAP });
    for (let j = best.i, left = need; j < line.length; j++) { const s = line[j]; if (left >= s.w - 1e-6) { left -= s.w; continue; } next.push({ x: s.x + left, w: s.w - left, y: s.y }); left = 0; }
    line = next.filter((s) => s.w > 1e-6);
    w = Math.max(w, best.x + it.w); h = Math.max(h, best.y + it.h);
  }
  return { w, h, at };
}

// ---- one plate -------------------------------------------------------------
// measure settles the size of a plate and where its contents stand on it.
function measure(n) {
  const alone = n.children.filter((c) => c.building && !c.children.length), plates = n.children.filter((c) => !(c.building && !c.children.length)), own = n.building ? n.key : null;
  for (const c of plates) measure(c);
  const items = plates.map((c) => ({ key: c.key, hash: hash32(c.key), w: c.w, h: c.h, node: c }));
  if (alone.length || own) {
    const keys = [...(own ? [own] : []), ...alone.map((c) => c.key)], grid = gridFor(keys.length);
    items.push({ key: "", hash: 0, w: grid.cols, h: grid.rows, spots: spotsFor(keys, grid, own) });
  }
  const pad = n.building ? TRAY : PAD, head = n.building ? TRAY : HEAD;
  const inner = items.length ? pack(items) : { w: 2.2, h: 0.7 };
  n.w = inner.w + 2 * pad; n.h = inner.h + pad + head;
  n.plan = { items, alone, pad };
}
function place(n, x, y, up) {
  Object.assign(n, { x, y, frame: FLAT, up, mid: { x: x + n.w / 2, y: y + n.h / 2 }, poly: [{ x, y }, { x: x + n.w, y }, { x: x + n.w, y: y + n.h }, { x, y: y + n.h }] });
  const { items, alone, pad } = n.plan; delete n.plan;
  for (const it of items) {
    const X = x + pad + it.x, Y = y + pad + it.y;
    if (it.node) { place(it.node, X, Y, up + 1); continue; }
    const stand = (c) => { const s = it.spots.get(c.key); c.spot = { x: X + s.c, y: Y + s.r }; c.at = { x: c.spot.x + 0.5, y: c.spot.y + 0.5 }; };
    if (n.building) stand(n);
    for (const c of alone) { stand(c); Object.assign(c, { x: c.spot.x, y: c.spot.y, w: 1, h: 1, frame: FLAT, up }); }
  }
}

// ---- the providers ---------------------------------------------------------
// arrange puts the first provider at the left and the others in a column beside
// it, always: which of several ways fits a window best would change as a lab
// grows, and then a whole provider would jump. The columns are set a little
// against each other, so that they are more level from the first side.
function arrange(list) {
  let x = 0;
  for (const col of [list.slice(0, 1), list.slice(1)]) {
    if (!col.length) continue;
    const w = Math.max(...col.map((p) => p.w)); let y = -col.reduce((v, p) => v + p.h + BETWEEN, -BETWEEN) / 2 - (x + w / 2) * Math.tan(FACING) * 0.5;
    for (const p of col) { Object.assign(p, { x, y }); y += p.h + BETWEEN; }
    x += w + BETWEEN;
  }
}

// ---- the whole -------------------------------------------------------------
// Words that only a city has.
const WHY = [[/^on the shore, facing the internet$/, "faces the internet"], [/^beyond the walls$/, "outside the networks"], [/^names no subnet, so it stands in the commons$/, "names no subnet"]];

// regroup puts a network, and what the city has on its shore, in the resource
// group that its own ID says. A city keeps them apart; a group holds them.
function regroup(model) {
  for (const city of model.empire.children) for (const n of [...city.children]) {
    const type = n.r && groupType(n.cloud); if (!type || n.kind === "ward") continue;
    let id = String(n.r.parentId || "").toLowerCase(), group = null;
    for (let i = 0; id && i < 16 && !group; i++) { const p = model.resources.get(id); if (!p) break; if (String(p.type).toLowerCase() === type) group = model.nodes.get(id); id = String(p.parentId || "").toLowerCase(); }
    if (!group || group === n) continue;
    city.children.splice(city.children.indexOf(n), 1); group.children.push(n); n.parent = group;
    for (const k of ["count", "failed", "starting"]) group[k] += n[k];
  }
}

export function layoutBlocks(model) {
  regroup(model);
  for (const n of model.nodes.values()) {
    for (const [was, now] of WHY) if (n.why) n.why = n.why.replace(was, now);
    if (n.kind === "ward" && !n.r) n.name = groupType(n.cloud) ? "No resource group" : "Not in a network";
  }
  const cities = model.empire.children, order = [...PROVIDERS, ...new Set(cities.map((c) => c.cloud).filter((c) => !PROVIDERS.includes(c)))];
  model.providers = [];
  for (const cloud of order) {
    const mine = cities.filter((c) => c.cloud === cloud); if (!mine.length) continue;
    for (const c of mine) measure(c);
    const items = mine.map((c) => ({ key: c.key, hash: hash32(c.key), w: c.w, h: c.h, node: c })), inner = pack(items);
    model.providers.push({ cloud, x: 0, y: 0, w: inner.w + 2 * EDGE, h: inner.h + EDGE + FRONT, cities: mine, items });
  }
  arrange(model.providers);
  for (const p of model.providers) { for (const it of p.items) place(it.node, p.x + EDGE + it.x, p.y + EDGE + it.y, 1); delete p.items; }
  for (const c of cities) { const p = model.providers.find((q) => q.cloud === c.cloud); c.gate = { x: c.mid.x, y: p.y + p.h, dx: 0, dy: 1 }; }

  const e = model.empire, all = model.providers.length ? model.providers : [{ x: 0, y: 0, w: 1, h: 1 }];
  e.x = Math.min(...all.map((p) => p.x)); e.y = Math.min(...all.map((p) => p.y)); e.w = Math.max(...all.map((p) => p.x + p.w)) - e.x; e.h = Math.max(...all.map((p) => p.y + p.h)) - e.y;
  model.roads = [];
  const b = [...model.providers.map((p) => boundsOf({ poly: cornersOf(p) }))], left = Math.min(-300, ...b.map((k) => k.x)), top = Math.min(-200, ...b.map((k) => k.y));
  model.frame = { x: left - 60, y: top - 30, w: Math.max(300, ...b.map((k) => k.x + k.w)) - left + 120, h: Math.max(200, ...b.map((k) => k.y + k.h)) - top + 60 };
  model.world = { x: model.frame.x - 200, y: model.frame.y - 200, w: model.frame.w + 400, h: model.frame.h + 400 };
  return model;
}
export const cornersOf = (p) => [{ x: p.x, y: p.y }, { x: p.x + p.w, y: p.y }, { x: p.x + p.w, y: p.y + p.h }, { x: p.x, y: p.y + p.h }];

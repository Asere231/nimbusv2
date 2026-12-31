// The names on the 2D map: which there are at a scale, and where. Pure.
//
// They are settled for the whole map at once and for a step of the zoom, and
// nobody asks where the window is. So a name keeps its place while the map is
// dragged, and dragging costs nothing: there is nothing to work out again.
//
// Nothing is left out in silence. What has no room for a name of its own is
// counted in the plate of a neighbour: quarters as "+3", buildings as their kind
// with a number. Closer, each has its whole name. What has failed or is being
// built is always under a sign, and signs that would crowd each other are one,
// with their number. Bryan chose this from three ways on 2026-12-26.
//
// A name hangs on a spot of the map (ax, ay) and is that many pixels away from
// it on the screen (dx, dy), at every scale of its step.

import { project } from "./map-geo.js";
import { outOf } from "./map-layout.js";
import { columnOf, COLUMNS } from "./map-glow.js";
import { middle } from "./map-words.js";
import { PLOT } from "./map-land.js";
import { roofOf } from "./art-models.js";
import { SOPHIA_SCALE } from "./art-sophia.js";
import { UP } from "./flat-cast.js";

const EACH = 3;                          // steps for every doubling of the scale
export const stepOf = (scale) => Math.floor(Math.log2(scale) * EACH + 1e-6);
export const scaleOfStep = (step) => 2 ** (step / EACH);
const WIDE = 128, PX = WIDE / (PLOT * Math.SQRT2);
// How wide a plot is on the screen when buildings are counted, when each is
// named, when in full size, and when the parts of a network are named.
export const COUNTED = 40;
const NAMED = 62, LARGE = 100, PARTS = 34;
const SIGN = 22, NEAR = 64;              // a sign, and how near another may be before they are one
const QUARTER = 25, SMALL = 20;          // how high a plate is

// ---- boxes -----------------------------------------------------------------
const riseOf = (t, s) => Math.max(t.lift.px, t.lift.map * s);
export function boxAt(t, s) { return { x: t.ax * s + t.dx, y: t.ay * s + t.dy - (t.lift ? riseOf(t, s) : 0), w: t.w, h: t.h }; }

// ground remembers what is taken at the first scale of a step and at its last.
// What is clear of the rest at both is clear at every scale between them.
export function groundFor(from, to) {
  const cell = 96, sides = [from, to].map((s) => ({ s, grid: new Map() }));
  const cells = (b, pad, fn) => { for (let i = Math.floor((b.x - pad) / cell); i <= Math.floor((b.x + b.w + pad) / cell); i++) for (let j = Math.floor((b.y - pad) / cell); j <= Math.floor((b.y + b.h + pad) / cell); j++) if (fn((i + 32768) * 65536 + j + 32768)) return true; return false; };
  const clear = (t, pad = 3) => sides.every(({ s, grid }) => { const b = boxAt(t, s), l = b.x - pad, r = b.x + b.w + pad, u = b.y - pad, d = b.y + b.h + pad; return !cells(b, pad, (k) => { for (const o of grid.get(k) || []) if (l < o.x + o.w && o.x < r && u < o.y + o.h && o.y < d) return true; return false; }); });
  const put = (g, b) => cells(b, 0, (k) => { if (!g.has(k)) g.set(k, []); g.get(k).push(b); return false; });
  const drop = (g, b) => cells(b, 0, (k) => { const l = g.get(k), i = l ? l.findIndex((o) => o.x === b.x && o.y === b.y && o.w === b.w) : -1; if (i >= 0) l.splice(i, 1); return false; });
  return {
    clear,
    hold(t) { for (const { s, grid } of sides) put(grid, boxAt(t, s)); },
    drop(t) { for (const { s, grid } of sides) drop(grid, boxAt(t, s)); },
    // A thing of the map itself is larger at a larger scale.
    fill(b) { for (const { s, grid } of sides) put(grid, { x: b.x * s, y: b.y * s, w: b.w * s, h: b.h * s }); },
  };
}

const spot = (n) => { const p = project(n.at.x, n.at.y); return { x: p.x, y: p.y, top: p.y - roofOf(n) * UP }; };
function frameOf(poly) {
  let l = Infinity, r = -Infinity, t = Infinity, b = -Infinity;
  for (const q of poly) { const p = project(q.x, q.y); l = Math.min(l, p.x); r = Math.max(r, p.x); t = Math.min(t, p.y); b = Math.max(b, p.y); }
  return { x: l, y: t, w: r - l, h: b - t };
}
// surveyOf is what a model has to name, worked out once for all its scales.
const surveys = new WeakMap();
export function surveyOf(model) {
  if (surveys.has(model)) return surveys.get(model);
  const buildings = [], quarters = [], parts = [], cities = [];
  const visit = (n, top) => {
    if (n.absent) return;
    if (n.building) { if (n.at) buildings.push({ n, ...spot(n), bad: columnOf(n), key: n.parent.key + "|" + n.kind }); }
    else if (n.kind === "city") cities.push({ n, box: frameOf(n.poly) });
    else if (n.kind !== "empire" && n.poly) (top ? quarters : parts).push({ n, box: frameOf(n.poly) });
    for (const c of n.children) visit(c, n.kind === "city");
  };
  visit(model.empire, false);
  const by = (a, b) => (a.n.key < b.n.key ? -1 : 1);
  buildings.sort(by); quarters.sort((a, b) => b.n.count - a.n.count || by(a, b)); parts.sort((a, b) => b.n.count - a.n.count || by(a, b));
  const c = cities.find(({ n }) => n.landmark), m = c && c.n.landmark, church = [];
  if (m) for (const [up, i] of [[0, 0], [26 * SOPHIA_SCALE, 0], [58 * SOPHIA_SCALE, 0.32]]) for (const u of [-1, 1]) for (const v of [-1, 1]) { const p = outOf(m.frame, (u * (m.w / 2 - 1) * (1 - i)), v * (m.h / 2 - 1) * (1 - i)), q = project(p.x, p.y); church.push({ x: q.x, y: q.y - up * UP }); }
  const xs = church.map((p) => p.x), ys = church.map((p) => p.y);
  const out = { buildings, quarters, parts, cities, at: new Map(buildings.map((b) => [b.n, b])), church: m ? { x: Math.min(...xs), y: Math.min(...ys), w: Math.max(...xs) - Math.min(...xs), h: Math.max(...ys) - Math.min(...ys) } : null };
  surveys.set(model, out);
  return out;
}

// ---- the signs of what needs attention -------------------------------------
// They come first, the worst before the others. One that is near another joins
// it, whatever its state: the sign says how many there are of each.
function signsFor(list, s, measure, near) {
  const out = [];
  for (const b of list.filter((x) => x.bad).sort((p, q) => p.bad.rank - q.bad.rank || (p.n.key < q.n.key ? -1 : 1))) {
    const lift = { px: (b.bad.px * UP) / PX, map: ((34 * b.bad.px) / COLUMNS.failed.px) * UP }, x = b.x * s, y = b.top * s - riseOf({ lift }, s);
    const lead = out.find((k) => Math.abs(k.px - x) < near && Math.abs(k.py - y) < near * 0.8);
    if (lead) { lead.of.push(b.n); lead.bads.push(b.bad); } else out.push({ kind: "trouble", node: b.n, of: [b.n], bads: [b.bad], c: b.bad, ax: b.x, ay: b.top, lift, px: x, py: y, dy: -SIGN / 2, h: SIGN });
  }
  for (const k of out) {
    k.parts = Object.values(COLUMNS).map((c) => ({ c, count: k.bads.filter((b) => b === c).length })).filter((q) => q.count);
    let w = 0; for (const q of k.parts) { q.w = k.of.length > 1 ? measure(String(q.count), "tag") + 24 : SIGN; w += q.w; }
    k.w = w + (k.of.length > 1 ? 6 : 0); k.dx = -k.w / 2; delete k.bads; delete k.px; delete k.py;
  }
  return out;
}

// ---- one step --------------------------------------------------------------
// namesAt gives { step, tags, marks, leads }. `before` is the step farther out:
// who has a name there keeps it, in the same place.
export function namesAt(model, step, say, before) {
  if (!say.plates || say.plates.of !== model) { say.plates = new Map(); say.plates.of = model; } // what is written on each, for all steps
  const plates = say.plates;
  const { measure, badgeOf = () => "", stateOf = () => "", markOf = () => "", bannerOf = () => null, bright = null, phone = false, wide = 1440, high = 900, signs = [] } = say;
  const s = scaleOfStep(step), to = scaleOfStep(step + 1), plot = WIDE * s, all = surveyOf(model), tags = [], ground = groundFor(s, to), leads = new Map();
  if (before === undefined) before = plot * 2 ** (-1 / EACH) >= COUNTED ? namesAt(model, step - 1, say) : null;
  const buildings = bright ? all.buildings.filter((b) => bright(b.n)) : all.buildings, quarters = bright ? all.quarters.filter((q) => bright(q.n)) : all.quarters;
  const kept = new Map((before ? before.tags : []).filter((t) => t.kind === "building" && t.of.length === 1).map((t) => [t.node, t])), done = new Set();
  // try1 puts a plate on the first of its places that is free.
  const try1 = (t, places, pad = 3) => { for (const [i, [ax, ay, dx, dy]] of places.entries()) { Object.assign(t, { ax, ay, dx, dy, place: i }); if (ground.clear(t, pad)) return true; } return false; };
  const add = (t) => { ground.hold(t); tags.push(t); return t; };

  const marks = signsFor(buildings, s, measure, phone ? 56 : NEAR); marks.forEach((k) => ground.hold(k));
  if (all.church) ground.fill(all.church);

  // ---- the cities, over their own land and not on it
  for (const { n, box } of all.cities) {
    if (box.w * s > wide * 0.62) continue;           // it fills the window, and has its chip at the edge
    const b = bannerOf(n); if (!b) continue;
    const t = { ...b, id: n.key, kind: "city", node: n, of: [n] }, x = box.x + box.w / 2, low = box.y + box.h;
    if (try1(t, [14, 34, 54, 80, 110].flatMap((up) => [0, -0.3, 0.3].map((k) => [x, box.y, t.w * (k - 0.5), -t.h - up])).concat([12, 40, 70].map((d) => [x, low, -t.w / 2, d])))) add(t);
  }

  // ---- names of buildings
  const size = plot < LARGE ? "tags" : "tag", h = plot < LARGE ? SMALL : QUARTER, longest = phone ? 150 : 220;
  if (!plates.has(size)) plates.set(size, new Map());
  const known = plates.get(size);
  const plate = (b, more) => {
    const n = b.n, had = known.get(n); if (had) return { ...had, ...more };
    const badge = badgeOf(n), state = b.bad ? "" : stateOf(n), text = middle(n.name, longest, (t) => measure(t, size)), bw = badge ? measure(badge, "tagb") + 10 : 0, sw = state ? measure(state, "tagb") + 12 : 0;
    const made = { id: n.key, kind: "building", node: n, of: [n], text, role: size, badge, bw, state, sw, h, w: 16 + (bw ? bw + 6 : 0) + measure(text, size) + (sw ? sw + 5 : 0), ax: 0, ay: 0, dx: 0, dy: 0, place: 0 };
    known.set(n, made); return { ...made, ...more };
  };
  // Over its roof, a little higher, to either side, or before its door.
  const PLACES = 5, put = (t, b, i) => { t.place = i; t.ax = b.x; t.ay = i === 4 ? b.y : b.top; t.dx = -t.w * (i === 2 ? 0.8 : i === 3 ? 0.2 : 0.5); t.dy = i === 4 ? 30 * s + 4 : -t.h - 5 - (i === 1 ? 12 : i > 1 ? 6 : 0); return ground.clear(t); };
  const over = (t, b, first = 0) => { if (put(t, b, first)) return true; for (let i = 0; i < PLACES; i++) if (i !== first && put(t, b, i)) return true; return false; };
  // Whoever hung before a door goes up to the roof as soon as there is room: a
  // name under its building seems to belong to the next one.
  const again = buildings.filter((b) => { const was = kept.get(b.n); return was && !was.hot; }), low = (b) => kept.get(b.n).place === PLACES - 1;
  for (const b of [...again.filter((x) => !low(x)), ...again.filter(low)]) { const t = plate(b); if (over(t, b, low(b) ? 0 : kept.get(b.n).place)) { add(t); done.add(b.n); } }
  // One that has failed and stands alone says who it is, beside its sign.
  for (const k of marks) if (k.of.length === 1 && k.c === COLUMNS.failed && !done.has(k.node)) {
    const b = all.at.get(k.node), t = plate(b, { hot: true, lift: k.lift });
    if (try1(t, [[k.ax, k.ay, SIGN / 2 + 5, -t.h / 2], [k.ax, k.ay, -SIGN / 2 - 5 - t.w, -t.h / 2], [k.ax, k.ay, -t.w / 2, -SIGN / 2 - 5 - t.h]])) { add(t); done.add(b.n); }
  }

  // ---- quarters: each its own plate, or as few as there is room for
  const pillsOf = (list) => [["failed", COLUMNS.failed], ["starting", COLUMNS.creating]].map(([k, c]) => ({ c, count: list.reduce((a, n) => a + (n[k] || 0), 0) })).filter((p) => p.count).map((p) => ({ ...p, w: measure(String(p.count), "tagb") + 22 }));
  const written = (list, room = Infinity, bare = false) => {
    const id = "q" + list[0].key, had = list.length === 1 && room === Infinity && !bare && plates.get(id); if (had) return had;
    const n = list[0], count = list.reduce((a, x) => a + x.count, 0), said = count.toLocaleString("en"), cw = measure(said, "tagb") + 13, more = list.length > 1 ? `+${list.length - 1}` : "", mw = more ? measure(more, "tag") + 8 : 0, mark = markOf(n), kw = mark ? measure(mark, "tagb") + 12 : 0;
    const pills = bare ? [] : pillsOf(list), rest = 16 + mw + 7 + cw + (kw ? kw + 4 : 0) + pills.reduce((a, p) => a + p.w + 3, 0), text = middle(n.name, Math.max(24, Math.min(phone ? 170 : 220, room - rest)), (t) => measure(t, "tag"));
    const made = { text, role: "tag", count, said, cw, more, mw, mark, kw, pills, w: rest + measure(text, "tag"), h: QUARTER };
    if (list.length === 1 && room === Infinity && !bare) plates.set(id, made);
    return made;
  };
  const placesOf = ({ n, box }, t) => { const x = box.x + box.w / 2, lift = n.kind === "network" ? 30 * UP : 0, top = box.y - lift; return [[x, top, -t.w / 2, -t.h - 4], [x, top, -t.w / 2, -t.h - 18], [x - box.w * 0.25, top, -t.w / 2, -t.h - 4], [x + box.w * 0.25, top, -t.w / 2, -t.h - 4], [x, box.y + box.h / 2, -t.w / 2, -t.h / 2],
    ...[[-0.38, 0.12], [0.38, 0.12], [-0.25, 0.3], [0.25, 0.3], [0, 0.25], [0, 0.75], [-0.25, 0.7], [0.25, 0.7], [0, 1]].map(([u, v]) => [x + box.w * u, box.y + box.h * v, -t.w / 2, -t.h / 2])]; };
  for (const { n: city } of all.cities) {
    const mine = quarters.filter((q) => q.n.parent === city), held = []; // { q, t, of }: a plate, and whom it stands for
    // Whose land is as wide as its plate has it over its own land. The others
    // are few enough to have theirs too, or some stand for their neighbours.
    const plateOf = (q) => ({ id: q.n.key, kind: "quarter", node: q.n, of: [q.n], ...written([q.n]) }), rest = [];
    for (const q of mine) { const t = plateOf(q); if (q.box.w * s > t.w * 1.15 && try1(t, placesOf(q, t))) { ground.hold(t); held.push({ q, t, of: [q.n] }); } else rest.push(q); }
    const early = held.length; let without = 0;
    for (const q of rest) { const t = plateOf(q); if (!try1(t, placesOf(q, t))) { without++; continue; } ground.hold(t); held.push({ q, t, of: [q.n] }); }
    if (without) {
      // A few without room join a neighbour. Where many have none, all begin anew.
      const few = without <= mine.length * 0.15;
      if (!few) for (const k of held.splice(early)) ground.drop(k.t);
      // Room is kept for the number of those that join, and some ground between
      // two plates: from far off few of them are read sooner than many.
      const had = new Set((before ? before.tags : []).filter((t) => t.kind === "quarter").map((t) => t.node)), pill = measure("88", "tagb") + 25, spare = measure("+88", "tag") + 8 + measure("8,888", "tagb") - measure("88", "tagb") + (city.failed ? pill : 0) + (city.starting ? pill : 0), room = (phone ? 210 : 270) + spare * 0.4;
      const order = rest.slice().sort((x, y) => Number(had.has(y.n)) - Number(had.has(x.n)));
      for (const pad of few ? [] : [12, 0]) for (const q of order) {
        if (held.length && (!pad || held.some((k) => k.q === q))) continue;
        const t = plateOf(q); t.w = Math.min(room, t.w + spare); if (try1(t, placesOf(q, t), pad)) { ground.hold(t); held.push({ q, t, of: [q.n] }); }
      }
      if (!held.length) continue;
      const at = new Set(held.map((k) => k.q)), midOf = (q) => [q.box.x + q.box.w / 2, q.box.y + q.box.h / 2];
      // A plate grows for whoever joins it, where there is room: the nearest that
      // can. Nobody's name is cut to a letter for the sake of a number.
      const grow = (k, list, bare) => { const t = { ...k.t, ...written(list, Infinity, bare) }, mid = k.t.dx + k.t.w / 2; t.dx = mid - t.w / 2; ground.drop(k.t); const ok = ground.clear(t, 1); if (ok) { t.id = k.q.n.key + "+" + list.length; k.t = t; k.of = t.of = list; } ground.hold(k.t); return ok; };
      // Those that kept room are cut to their own size first.
      for (const k of held) grow(k, k.of);
      for (const q of rest) {
        if (at.has(q)) continue;
        const [x, y] = midOf(q), by = held.map((k) => { const [u, v] = midOf(k.q); return { k, far: Math.hypot(u - x, (v - y) * 1.6) * (k.q.n.kind === q.n.kind ? 1 : 1.5) }; }).sort((m, n) => m.far - n.far);
        if (!by.some(({ k }) => grow(k, [...k.of, q.n])) && !by.some(({ k }) => grow(k, [...k.of, q.n], true))) { const k = by[0].k, list = [...k.of, q.n]; k.of = list; Object.assign(k.t, written(list, k.t.w, true), { id: k.q.n.key + "+" + list.length, of: list }); }
      }
    }
    for (const { q, t, of } of held) { if (of.length === 1) t.id = q.n.key; tags.push(t); for (const n of of) leads.set(n, q.n); }
  }
  if (plot > PARTS) for (const q of all.parts) { if (bright && !bright(q.n)) continue; const t = { id: q.n.key, kind: "part", node: q.n, of: [q.n], ...written([q.n]) }; if (try1(t, placesOf(q, t))) add(t); }

  // ---- the other buildings: named, or a number of their kind
  if (plot >= COUNTED || bright) {
    const sets = new Map(); for (const b of buildings) if (!done.has(b.n)) { if (!sets.has(b.key)) sets.set(b.key, []); sets.get(b.key).push(b); }
    const lots = [...sets.values()].flatMap(neighbours).sort((a, b) => a.length - b.length || (a[0].n.key < b[0].n.key ? -1 : 1)), left = [], groups = new Map();
    const each = (list) => { const put = []; for (const b of list) { const t = plate(b); if (!over(t, b)) { for (const u of put) { ground.drop(u); tags.pop(); } return false; } put.push(add(t)); } return true; };
    const together = (list) => {
      const x = list.reduce((a, b) => a + b.x, 0) / list.length, top = Math.min(...list.map((b) => b.top)), low = Math.max(...list.map((b) => b.y)), text = badgeOf(list[0].n).split(" ").find((w) => w.length > 1) || badgeOf(list[0].n);
      const t = { id: list[0].n.key + "*" + list.length, kind: "building", node: list[0].n, of: list.map((b) => b.n), text, role: size, count: list.length, h, group: true }; t.w = 16 + measure(text, size) + 6 + measure("×88", "tagb") + 12;
      if (!try1(t, [[x, top, -t.w / 2, -h - 4], [x, low, -t.w / 2, plot * 0.24], [x, (top + low) / 2, -t.w / 2, -h / 2], [x, top, -t.w / 2, -h - 20]])) return false;
      add(t); const k = list[0].key; if (!groups.has(k)) groups.set(k, []); groups.get(k).push(t); return true;
    };
    const settle = (list) => {
      if ((list.length === 1 || plot >= NAMED) && each(list)) return;
      if (list.length === 1) { left.push(list[0]); return; }
      if (plot < NAMED && together(list)) return;
      // Half of them may have room where all have not.
      const across = Math.max(...list.map((b) => b.x)) - Math.min(...list.map((b) => b.x)) > (Math.max(...list.map((b) => b.y)) - Math.min(...list.map((b) => b.y))) * 1.4, order = list.slice().sort((a, b) => (across ? a.x - b.x : a.y - b.y) || (a.n.key < b.n.key ? -1 : 1));
      if (list.length > 3) { settle(order.slice(0, list.length >> 1)); settle(order.slice(list.length >> 1)); return; }
      if (!together(list)) for (const b of list) if (!each([b])) left.push(b);
    };
    lots.forEach(settle);
    // Whoever found no room at all is counted with the nearest of its kind.
    for (const b of left) { let best = null, least = Infinity; for (const g of groups.get(b.key) || []) { const far = Math.hypot(g.ax - b.x, g.ay - b.y); if (far < least) { least = far; best = g; } } if (best) { best.of.push(b.n); best.count++; } }
  }

  // ---- and in the room that is left, the scenery
  const dist = high / 2 / Math.tan(Math.PI / 6) / (PX * s);
  if (!bright) for (const g of signs) {
    if (dist > g.to || (g.water && dist < 260)) continue;
    const k = Math.max(0.8, Math.min(1.4, (g.water ? 1900 : 330) / dist)), p = project(g.at.x, g.at.y), t = { id: "~" + g.name, kind: "sign", greek: g.greek, name: g.name, water: g.water, size: k, w: (Math.max(measure(g.greek, "sign"), measure(g.name, "signs")) + 10) * k, h: 38 * k, of: [] };
    if (try1(t, [[p.x, p.y - g.up * UP, -t.w / 2, -t.h]])) add(t);
  }
  return { step, scale: s, tags, marks, leads, ground, plate, quarter: (n) => written([n]) };
}

// columnsAt are the resources whose column of light stands for a sign.
const columns = new WeakMap();
export function columnsAt(model, step, bright = null, phone = false) {
  let had = columns.get(model); if (!had || had.bright !== bright || had.phone !== phone) columns.set(model, (had = { bright, phone, at: new Map() }));
  if (!had.at.has(step)) had.at.set(step, new Set(signsFor(surveyOf(model).buildings.filter((b) => !bright || bright(b.n)), scaleOfStep(step), () => 8, phone ? 56 : NEAR).map((k) => k.node)));
  return had.at.get(step);
}

// neighbours cuts a list of one kind into those that stand side by side.
function neighbours(list) {
  const cells = new Map(), id = (x, y) => Math.floor(x / 2) * 65536 + Math.floor(y / 2), out = [], had = new Set();
  for (const b of list) { const k = id(b.n.at.x, b.n.at.y); if (!cells.has(k)) cells.set(k, []); cells.get(k).push(b); }
  for (const first of list) {
    if (had.has(first)) continue;
    const set = [first], open = [first]; had.add(first);
    while (open.length) { const a = open.pop(); for (let i = -1; i <= 1; i++) for (let j = -1; j <= 1; j++) for (const b of cells.get(id(a.n.at.x + i * 2, a.n.at.y + j * 2)) || []) if (!had.has(b) && set.length < 12 && Math.hypot(a.n.at.x - b.n.at.x, a.n.at.y - b.n.at.y) < 1.75) { had.add(b); set.push(b); open.push(b); } }
    out.push(set);
  }
  return out;
}

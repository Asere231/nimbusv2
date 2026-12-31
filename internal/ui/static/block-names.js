// Which names there are over the blocks, and where. Pure.
//
// Nothing is left out in silence. A plate says how many stand on it. Where a
// name has no room it is counted, as +3, on the plate it belongs to, and
// pointing at that plate reads them all. What has failed is always named, or
// counted under one sign with the others beside it. No name lies on another, on
// a panel, or on the block that is chosen.

import { PLOT } from "./map-land.js";
import { WIDE, cloudOf, liftOf, topOf } from "./block-forms.js";
import { PLOTS } from "./block-camera.js";

export const NAMED = 70;                 // a plot this wide on the screen has its block named
const PLACE = { ward: 80, network: 80, district: 90, building: 110 }; // and a plate this wide its own name
const WORTH = 170;                       // so wide that its name may lie on a block, if there is no other room
const LIST = 14, NEAR = 70;
const hits = (a, b) => a.x < b.x + b.w && b.x < a.x + a.w && a.y < b.y + b.h && b.y < a.y + a.h;

// roomOn remembers what part of the screen is taken.
export function roomOn(view, blocked = []) {
  const grid = new Map(), cell = 72;
  const cells = (b, fn) => { for (let x = Math.floor(b.x / cell); x <= Math.floor((b.x + b.w) / cell); x++) for (let y = Math.floor(b.y / cell); y <= Math.floor((b.y + b.h) / cell); y++) if (fn(x * 4096 + y)) return true; return false; };
  const keep = (b) => { cells(b, (k) => { if (!grid.has(k)) grid.set(k, []); grid.get(k).push(b); return false; }); };
  for (const b of blocked) keep(b);
  return { keep, free: (b) => b.x >= 4 && b.y >= 4 && b.x + b.w <= view.width - 4 && b.y + b.h <= view.height - 4 && !cells(b, (k) => (grid.get(k) || []).some((o) => hits(b, o))) };
}

// boxOf is the part of the screen that a block fills.
export function boxOf(n, cam) {
  const xs = [], ys = [], r = WIDE / 2;
  for (const y of [liftOf(n.up), topOf(n)]) for (const a of [-r, r]) for (const b of [-r, r]) { const p = cam.see(n.at.x * PLOT + a, y, n.at.y * PLOT + b); if (p.behind) return null; xs.push(p.x); ys.push(p.y); }
  const x = Math.min(...xs), y = Math.min(...ys); return { x, y, w: Math.max(...xs) - x, h: Math.max(...ys) - y };
}
// Everything a plate holds that is not on another plate of it, the worst first.
const contents = (n) => n.children.filter((c) => !c.absent).sort((a, b) => b.failed - a.failed || Number(Boolean(a.building)) - Number(Boolean(b.building)) || a.name.localeCompare(b.name, undefined, { numeric: true }));

// chooseNames gives back the labels. `make(n, how)` builds the label of one, with
// its size and its parts and no place; how is { most, more, small }. `fixed` is
// the label of what is chosen, when it has been settled already.
export function chooseNames(model, cam, { make, blocked = [], selected = null, lit = null, bright = null, fixed = null, opened = null, last = new Map(), only = null, signOf = null }) {
  const view = cam.view, phone = view.width < 620, room = roomOn(view, blocked), out = [], per = PLOTS, more = new Map(), sel = model.nodes.get(selected);
  const put = (l, x, y, how) => { const b = { ...l, x, y, how }; room.keep({ x: x - 3, y: y - 2, w: l.w + (l.spare || 0) + 6, h: l.h + 4 }); out.push(b); last.set(l.node ? l.node.key : l.opens, how); return b; };
  // tryAt takes the first spot that is free, and the one it had before is asked first.
  // With `bare` a spot with a block under it is left for the end, or not taken.
  const tryAt = (l, spots, bare = null) => {
    const was = last.get(l.node.key), order = was !== undefined && spots[was] ? [was, ...spots.keys()] : [...spots.keys()];
    for (const on of bare ? [bare, null] : [null]) {
      if (bare && !on && !bare.may) break;
      for (const i of order) { const [x, y] = spots[i], b = { x, y, w: l.w + (l.spare || 0), h: l.h }; if (room.free(b) && !(on && on.under(b))) return put(l, x, y, i); }
    }
    return null;
  };
  const seen = (p) => !p.behind && p.x > -20 && p.x < view.width + 20 && p.y > -20 && p.y < view.height + 40;
  const cities = [], places = [], blocks = [], failed = [];
  (function visit(n) {
    for (const c of n.children) {
      if (c.absent) continue;
      if (c.at && c.failed && c.status.state === "failed") failed.push(c);
      if (c.kind === "city") cities.push(c); else if (c.poly && !c.at) places.push(c);
      if (c.at) blocks.push(c);
      visit(c);
    }
  })(model.empire);
  // What the blocks fill, by cells, so that a plate's name can keep off them.
  let filled = null;
  function fill() {
    filled = roomOn({ width: 1e9, height: 1e9 });
    for (const n of blocks) {
      const p = cam.see(n.at.x * PLOT, topOf(n), n.at.y * PLOT); if (!seen(p)) continue;
      const r = per * cam.scaleAt(p.depth) * 0.4, q = cam.see(n.at.x * PLOT, liftOf(n.up), n.at.y * PLOT); if (r < 5) continue;
      filled.keep({ x: Math.max(4, p.x - r), y: Math.max(4, p.y - r * 0.55), w: 2 * r, h: q.y - p.y + r * 0.9 });
    }
    // And off the provider's name, which lies on the slab.
    for (const p of model.providers || []) {
      const wide = 0.3 + 0.29 * cloudOf(p.cloud).name.length, c = [[0.24, 0.7], [0.24 + wide, 0.7], [0.24 + wide, 0.1], [0.24, 0.1]].map(([x, y]) => cam.see((p.x + x) * PLOT, 0, (p.y + p.h - y) * PLOT));
      if (c.some((q) => q.behind)) continue;
      const x = Math.min(...c.map((q) => q.x)), y = Math.min(...c.map((q) => q.y)); if (x > -500 && y > -500 && x < view.width && y < view.height) filled.keep({ x: Math.max(4, x), y: Math.max(4, y), w: Math.max(...c.map((q) => q.x)) - Math.max(4, x), h: Math.max(...c.map((q) => q.y)) - Math.max(4, y) });
    }
  }
  const under = (b) => { if (!filled) fill(); return !filled.free({ x: Math.max(4, b.x), y: Math.max(4, b.y), w: b.w, h: b.h }); };
  // A block is named at its foot, on the side that is lowest on the screen, and
  // from straight above beyond its edge: its symbol is on top.
  const steep = cam.pitch > 1.25, away = WIDE * (steep ? 0.78 : 0.5), fx = Math.sin(cam.turned) * away, fz = Math.cos(cam.turned) * away;
  const footOf = (n) => cam.see(n.at.x * PLOT + fx, liftOf(n.up), n.at.y * PLOT + fz);

  function chosen(n) {
    if (!n.at) return place(n, true);
    const l = make(n, { most: phone ? 170 : 300, chosen: true }), b = boxOf(n, cam) || { x: view.width / 2, y: view.height / 2, w: 0, h: 0 }, mid = b.x + b.w / 2 - l.w / 2, spots = [[mid, b.y - l.h - 8], [mid, b.y + b.h + 6], [b.x + b.w + 8, b.y + b.h / 2 - l.h / 2], [b.x - l.w - 8, b.y + b.h / 2 - l.h / 2]];
    return tryAt(l, spots) || nearest(l, b.x + b.w / 2, b.y);
  }
  // What is chosen is always named: at worst in the nearest free spot there is.
  function nearest(l, ax, ay) {
    let best = null; const X = Math.max(0, Math.min(view.width, ax)), Y = Math.max(0, Math.min(view.height, ay));
    for (let y = 6; y + l.h < view.height - 6; y += 14) for (let x = 6; x + l.w < view.width - 6; x += 22) { const d = Math.hypot(x + l.w / 2 - X, y + l.h / 2 - Y); if ((!best || d < best.d) && room.free({ x, y, w: l.w, h: l.h })) best = { x, y, d }; }
    return best && put(l, best.x, best.y, 0);
  }

  if (fixed) { room.keep({ x: fixed.x - 3, y: fixed.y - 2, w: fixed.w + (fixed.spare || 0) + 6, h: fixed.h + 4 }); out.push(fixed); }
  else if (sel && !sel.absent) chosen(sel);
  if (only) return out;

  // ---- plates ----
  // No plate's name lies on what the chosen one is connected to.
  if (lit && lit.size < 60) for (const n of blocks) if (lit.has(n.key)) { const b = boxOf(n, cam); if (b) room.keep(b); }
  function place(n, must = false) {
    // At the edge that is nearest to whoever looks. Its own front has a strip
    // that is kept free for it.
    const y = liftOf(n.up), ex = cam.eye.x - cam.look.x, ez = cam.eye.z - cam.look.z, up = Math.hypot(ex, ez) < 1, sx = Math.sin(cam.turned), sz = Math.cos(cam.turned);
    const [dx, dz] = up ? [sx, sz] : [ex, ez], side = Math.abs(dx) > Math.abs(dz), s = side ? (dx > 0 ? 0.14 : n.w - 0.14) : dz > 0 ? 0.22 : n.h - 0.14;
    const pts = (n.kind === "city" ? [0.62, 0.78, 0.5, 0.92] : [0.5, 0.25, 0.75, 0.08, 0.92]).map((a) => (side ? cam.see((n.x + n.w - s) * PLOT, y, (n.y + n.h * a) * PLOT) : cam.see((n.x + n.w * a) * PLOT, y, (n.y + n.h - s) * PLOT)));
    const mid = pts[0], wide = Math.max(n.w, n.h * 0.8) * per * cam.scaleAt(mid.depth);
    const all = [[n.x, n.y], [n.x + n.w, n.y], [n.x + n.w, n.y + n.h], [n.x, n.y + n.h]].map(([a, b]) => cam.see(a * PLOT, y, b * PLOT));
    const box = { x: Math.min(...all.map((p) => p.x)), X: Math.max(...all.map((p) => p.x)), y: Math.min(...all.map((p) => p.y)), Y: Math.max(...all.map((p) => p.y)) };
    if (!must && (all.some((p) => p.behind) || box.X < 8 || box.x > view.width - 8 || box.Y < 8 || box.y > view.height - 8)) return "away";
    if (!must && n.kind !== "city" && wide < (PLACE[n.kind] || 110)) return null;
    const l = make(n, { most: Math.max(n.kind === "city" ? (phone ? 84 : 150) : phone ? 80 : 125, Math.min(phone ? (n.kind === "city" ? 84 : 120) : 280, wide * (n.kind === "city" ? 1.2 : 0.95))), chosen: must }), spots = [];
    l.spare = 32; // for how many more there are, if there are
    const on = (x) => (n.kind === "city" ? Math.max(6, Math.min(view.width - l.w - l.spare - 6, x)) : x);
    for (const d of [0, 7, l.h, l.h * 1.7]) for (const p of pts) spots.push([on(p.x - l.w / 2), p.y - l.h / 2 + d]);
    if (n.kind === "city") {
      for (const p of all) spots.push([p.x - l.w / 2, p.y - l.h - 4]);
      // Anywhere on it, from its front backwards, if something covers its edges.
      const X = Math.max(8, box.x), W = Math.min(view.width - l.w - 8, box.X - l.w * 0.6);
      for (let v = Math.min(view.height, box.Y) - l.h; v > Math.max(50, box.y) && spots.length < 90; v -= 30) for (let u = X; u <= W; u += 70) spots.push([u, v]);
      // Whoever is inside a large plate reads its name at the edge of the view.
      if (box.x < view.width / 2 && box.X > view.width / 2 && box.y < 60) for (let k = 0; k < 14; k++) spots.push([Math.max(8, Math.min(view.width - l.w - 8, (box.x + box.X) / 2 - l.w / 2 + (k % 2 ? 1 : -1) * Math.ceil(k / 2) * 60)), 50 + (k > 6 ? 34 : 0)]);
    } else if (wide > view.width * 0.5) for (const k of [0, -120, 120, -260, 260]) spots.push([Math.max(8, Math.min(view.width - l.w - 8, (Math.max(0, box.x) + Math.min(view.width, box.X)) / 2 - l.w / 2 + k)), Math.max(84, box.y + 6)]);
    const got = tryAt(l, spots, { under, may: must || n.kind === "city" || wide > WORTH }) || (must ? nearest(l, mid.x, mid.y) : null);
    if (got) got.opens = n.key;
    return got;
  }
  const quiet = (n) => bright && !bright(n);
  for (const n of cities) if (n !== sel && !quiet(n)) place(n);

  // ---- what has failed ----
  const signs = [];
  for (const n of failed) {
    if (n === sel || quiet(n)) continue;
    const p = cam.see(n.at.x * PLOT, topOf(n), n.at.y * PLOT); if (!seen(p)) continue;
    const l = signs.length > 60 ? null : make(n, { most: phone ? 90 : 170 }), got = l && tryAt(l, [[p.x - l.w / 2, p.y - l.h - 6], [p.x - l.w / 2, p.y - l.h - 24], [p.x + 10, p.y - l.h / 2], [p.x - l.w - 10, p.y - l.h / 2]]);
    if (got) { got.tip = { x: p.x, y: p.y }; signs.push(got); continue; }
    // No room: one sign for those that are close to each other.
    let near = signs.find((s) => s.all && Math.hypot(s.at.x - p.x, s.at.y - p.y) < NEAR) || null;
    if (!near) { near = { at: p, all: [] }; signs.push(near); }
    near.all.push(n);
  }
  for (const s of signs) if (s.all) {
    const l = signOf(s.all.length), first = s.all[0]; Object.assign(l, { opens: "failed:" + first.key, all: s.all });
    let done = false; for (const [dx, dy] of [[0, -l.h - 4], [0, 6], [40, -l.h], [-40, -l.h], [0, -60], [70, 0], [-70, 0], [0, 50], [110, -40], [-110, -40], [0, -110]]) { const x = s.at.x - l.w / 2 + dx, y = s.at.y + dy; if (room.free({ x, y, w: l.w, h: l.h })) { out.push({ ...l, x, y }); room.keep({ x, y, w: l.w, h: l.h }); done = true; break; } }
    // Not even for that: then its own plate, which says how many have failed.
    if (!done) for (const n of s.all) more.set(n.parent, [...(more.get(n.parent) || []), n]);
  }

  // ---- the rest ----
  if (lit) for (const n of blocks) { if (n === sel || !lit.has(n.key) || out.some((l) => l.node === n)) continue; const b = boxOf(n, cam); if (!b || !seen({ x: b.x + b.w / 2, y: b.y })) continue; const l = make(n, { most: phone ? 110 : 190 }); if (!tryAt(l, [[b.x + b.w / 2 - l.w / 2, b.y - l.h - 4], [b.x + b.w / 2 - l.w / 2, b.y + b.h + 2], [b.x + b.w + 4, b.y], [b.x - l.w - 4, b.y]])) more.set(n.parent, [...(more.get(n.parent) || []), n]); }
  const deep = { ward: 0, network: 1, district: 2 };
  places.sort((a, b) => deep[a.kind] - deep[b.kind] || b.w * b.h - a.w * a.h || (a.key < b.key ? -1 : 1));
  for (const n of places) if (n !== sel && !quiet(n) && !place(n)) { let p = n.parent; while (p.building) p = p.parent; more.set(p, [...(more.get(p) || []), n]); }
  const near = [];
  if (PLOTS * cam.nowScale > NAMED * 0.6) for (const n of blocks) {
    if (n === sel || quiet(n) || (lit && lit.has(n.key)) || n.status.state === "failed") continue;
    const p = footOf(n); if (!seen(p)) continue;
    const pitch = per * cam.scaleAt(p.depth); if (pitch < NAMED) continue;
    near.push({ n, p, pitch });
  }
  near.sort((a, b) => b.pitch - a.pitch || (a.n.key < b.n.key ? -1 : 1));
  for (const { n, p, pitch } of near) {
    let got = null;
    for (const most of [Math.min(210, pitch * 1.35), pitch * 0.8]) { const l = make(n, { most, small: pitch < 105 }); got = tryAt(l, [[p.x - l.w / 2, p.y - l.h * 0.55], [p.x - l.w / 2, p.y - l.h * 0.55 + 12], [p.x - l.w / 2, p.y - l.h * 1.5]]); if (got) break; }
    if (!got && p.x > 0 && p.x < view.width && p.y > 0 && p.y < view.height) { let q = n.parent; while (q.building && q.kind !== "city") q = q.parent; more.set(q, [...(more.get(q) || []), n]); }
  }

  // Those that had no room are counted on the plate of what holds them, or of
  // the nearest that is named at all.
  for (const [n, list] of more) {
    let l = null; for (let p = n; p && !l; p = p.parent) l = out.find((x) => x.node === p && x.opens) || null;
    if (l) l.missed = [...(l.missed || []), ...list];
  }
  for (const l of out) if (l.missed && !l.all) {
    const wide = make(l.node, { most: l.most, more: l.missed.length, chosen: l.node === sel });
    if (l.x + wide.w < view.width - 4) Object.assign(l, { parts: wide.parts, w: wide.w });
  }
  const open = opened && out.find((l) => l.opens === opened);
  if (open) open.open = listOf(open, view, sel && sel.at ? boxOf(sel, cam) : null);
  return out;
}

// listOf is what pointing at a plate reads: who stands on it.
function listOf(l, view, keep) {
  const all = l.all || contents(l.node), lines = all.slice(0, LIST), rest = all.length - lines.length, w = 300 > view.width - 16 ? view.width - 16 : 300, h = 14 + lines.length * 19 + (rest ? 19 : 0) + (lines.length ? 0 : 19);
  const tries = [[l.x, l.y + l.h + 6], [l.x, l.y - h - 6], [l.x + l.w + 6, l.y], [l.x - w - 6, l.y]].map(([x, y]) => ({ x: Math.max(8, Math.min(view.width - w - 8, x)), y: Math.max(8, Math.min(view.height - h - 8, y)), w, h }));
  return { ...(tries.find((b) => !(keep && hits(b, keep)) && !hits(b, l)) || tries[0]), lines, rest };
}

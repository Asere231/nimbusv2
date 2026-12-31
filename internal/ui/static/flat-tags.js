// The names of the 2D map on the screen. Which there are and where on the map
// is settled in flat-names.js, once for a step of the zoom. Here they are kept,
// put before the window that looks at them, and painted.
//
// Over them come two things that belong to the moment: what is chosen, with the
// names of all it is joined to, and at the edge of the window the city and the
// quarter that the viewer is inside of.

import { project } from "./map-geo.js";
import { PLOT } from "./map-land.js";
import { within } from "./map-layout.js";
import { pointAt } from "./map-arcs.js";
import { quarterOf } from "./map-bundles.js";
import { STATE_COLORS } from "./map-kinds.js";
import { UP } from "./flat-cast.js";
import { COUNTED, boxAt, columnsAt, groundFor, namesAt, scaleOfStep, stepOf, surveyOf } from "./flat-names.js";

const SANS = 'ui-sans-serif, -apple-system, "Segoe UI", Roboto, Helvetica, Arial, sans-serif';
export const FONTS = { tag: `600 13.5px ${SANS}`, tags: `600 12px ${SANS}`, tagb: `700 11px ${SANS}` };
const LAND = { network: "#7c2f1d", district: "#24503f", ward: "#5b4a26" }, MANY = "#33203a", FADE_MS = 170, WORDS = 24, JOINED = 24, LISTED = 9;
const css = (n) => "#" + n.toString(16).padStart(6, "0");
const over = (a, b, pad = 0) => a.x - pad < b.x + b.w && b.x < a.x + a.w + pad && a.y - pad < b.y + b.h && b.y < a.y + a.h + pad;

export function createNames() {
  let plans = new Map(), plansFor = [], shown = null, was = null, since = 0, focus = null, focusFor = [], grouping = { id: 0, of: null, leads: null }, idle = 0;
  const same = (a, b) => a.length === b.length && a.every((v, i) => v === b[i]);

  function planAt(model, step, say, key) {
    if (!same(key, plansFor)) { plans = new Map(); plansFor = key; }
    // The steps before it that name buildings are settled first, one by one.
    let from = step; while (!plans.has(from) && scaleOfStep(from) * 128 >= COUNTED && from > step - 40) from--;
    for (let i = Math.min(from, step); i <= step; i++) if (!plans.has(i)) plans.set(i, namesAt(model, i, say, plans.get(i - 1) || null));
    return plans.get(step);
  }
  // soon settles the next steps while nobody waits for anything.
  function soon(model, step, say, key) {
    if (idle || typeof requestIdleCallback === "undefined") return;
    const next = [step + 1, step - 1, step + 2].find((i) => i > -22 && scaleOfStep(i) < 3.3 && !plans.has(i)); if (next === undefined) return;
    idle = requestIdleCallback(() => { idle = 0; if (same(key, plansFor)) planAt(model, next, say, key); }, { timeout: 1500 });
  }

  // ---- what is chosen, and what it is joined to ----
  function focusOn(model, plan, say, sel, near, arcs, saidOf, seals) {
    const s = plan.scale, ground = groundFor(s, scaleOfStep(plan.step + 1)), tags = [], words = [], numbers = [], all = surveyOf(model);
    const hold = (t) => { ground.hold(t); return t; };
    const place = (t, x, y, spots) => { for (const [dx, dy] of spots) { Object.assign(t, { ax: x, ay: y, dx: dx - t.w / 2, dy: dy - t.h, tip: { x, y } }); if (ground.clear(t)) { tags.push(hold(t)); return true; } } return false; };
    const round = (far) => { const out = [[0, -6]]; for (let r = 26; r <= far; r += 26) for (let i = 0; i < 12; i++) { const a = -Math.PI / 2 + (i % 2 ? 1 : -1) * Math.ceil(i / 2) * (Math.PI / 6); out.push([Math.cos(a) * r * 1.7, Math.sin(a) * r - 4]); } return out; };
    if (sel) {
      const b = all.at.get(sel);
      if (b) { ground.fill({ x: b.x - 60, y: b.top, w: 120, h: b.y - b.top + 34 }); const t = { ...plan.plate(b), id: "!" + sel.key, chosen: true }; if (!place(t, b.x, b.top, round(260))) tags.push(hold(t)); }
      else { const own = plan.tags.find((t) => t.node === sel && t.of.length === 1); if (own) tags.push(hold({ ...own, chosen: true }));
        // One that is only counted in the plate of another gets its own for now.
        else if (sel.mid) { const p = project(sel.mid.x, sel.mid.y), t = { ...plan.quarter(sel), id: "!" + sel.key, kind: "quarter", node: sel, of: [sel], chosen: true }; if (!place(t, p.x, p.y, round(200))) tags.push(hold(t)); } }
      // The nearest first: they are what one sees with it.
      const at = b || (sel.mid && project(sel.mid.x, sel.mid.y)) || { x: 0, y: 0 }, joined = near.map((n) => all.at.get(n)).filter(Boolean).sort((p, q) => Math.hypot(p.x - at.x, p.y - at.y) - Math.hypot(q.x - at.x, q.y - at.y) || (p.n.key < q.n.key ? -1 : 1));
      for (const p of joined.slice(0, JOINED)) place({ ...plan.plate(p), id: "!" + p.n.key, joined: true }, p.x, p.top, round(130));
    }
    for (const a of arcs) {
      if (words.length >= WORDS) break;
      if (a.strength < 0.5 || a.bundle) continue;
      const text = saidOf(a), w = say.measure(text, "edge") + 30, h = 24, e = [a.pts[0], a.pts[a.pts.length - 1]].map(flat);
      if (!a.chosen && Math.hypot(e[0].x - e[1].x, e[0].y - e[1].y) * s < w * 1.15) continue;
      for (const k of [0.5, 0.42, 0.58, 0.34, 0.66, 0.26, 0.74, 0.18, 0.82]) { const p = flat(pointAt(a.pts, k)), t = { ax: p.x, ay: p.y, dx: -w / 2, dy: -h - 7, w, h, text, color: a.style.color }; if (!ground.clear(t, 4)) continue; words.push(hold(t)); break; }
    }
    // How many connections a bundle holds. The largest have their number first.
    for (const a of arcs.filter((x) => x.bundle).sort((x, y) => y.bundle.length - x.bundle.length || (x.id < y.id ? -1 : 1))) {
      if (numbers.length >= seals) break;
      const w = Math.max(22, say.measure(a.text, "edge") + 13), h = 22;
      for (const k of [0.5, 0.44, 0.56, 0.38, 0.62, 0.3, 0.7]) { const p = flat(pointAt(a.pts, k)), t = { ax: p.x, ay: p.y, dx: -w / 2, dy: -h / 2, w, h, text: a.text, color: a.style.color, faint: a.strength < 0.2 }; if (!ground.clear(t, 12) || !plan.ground.clear(t, 4)) continue; numbers.push(hold(t)); break; }
    }
    return { tags, words, numbers, base: sel || words.length ? plan.tags.filter((t) => !tags.some((f) => f.node === t.node && t.of.length === 1) && ground.clear(t, 2)) : plan.tags };
  }
  const flat = (p) => ({ x: ((p.x - p.z) * 64) / PLOT, y: ((p.x + p.z) * 32) / PLOT - p.y * UP });

  // choose gives what the overlay paints, in pixels of the window.
  function choose(cam, model, say, o) {
    const view = cam.view, step = stepOf(cam.nowScale), phone = view.width < 620, bright = o.lit ? null : o.bright || null, now = performance.now();
    const key = [model, bright, o.queues, phone, view.width, view.height]; if (!same(key, plansFor)) say.kept = { ...say, bright, phone, wide: view.width, high: view.height };
    const want = say.kept || last, plan = planAt(model, step, want, key); last = want;
    if (grouping.leads !== plan.leads) { const now = [...plan.leads].map(([a, b]) => a.key + ">" + b.key).sort().join("\n"); if (now !== grouping.text) grouping = { id: grouping.id + 1, text: now, leads: plan.leads }; else grouping.leads = plan.leads; }
    const sel = model.nodes.get(o.selected) || null, fkey = [plan, sel, o.arcs, o.lit];
    if (!same(fkey, focusFor)) { focusFor = fkey; focus = focusOn(model, plan, want, sel, sel && o.lit ? [...o.lit].filter((k) => k !== sel.key && !holds(sel, model.nodes.get(k))).map((k) => model.nodes.get(k)) : [], o.arcs, o.saidOf, phone ? 8 : 26); }
    // Between two steps the names that go fade, and those that come appear.
    const tags = [...focus.tags, ...focus.base];
    if (!shown || shown.of !== focus) { was = shown && shown.model === model && !o.still ? shown : null; since = now; shown = { of: focus, model, tags, at: new Map(tags.map((t) => [t.id, t])) }; }
    const k = was ? Math.min(1, (now - since) / FADE_MS) : 1; if (k >= 1) was = null;
    const s = cam.nowScale, X = view.width / 2 + cam.shift - cam.at.x * s, Y = view.height / 2 + cam.lift - cam.at.y * s, put = (t) => { const b = boxAt(t, s); return { x: b.x + X, y: b.y + Y }; };
    const seen = (p, t) => p.x < view.width && p.x + t.w > 0 && p.y < view.height && p.y + t.h > 0, out = [];
    const edge = edgesOf(view, o.panels), fixed = atTheEdge(cam, model, plan, want, o, edge, put);
    const show = (t, fade) => { const p = put(t); if (t.chosen) { p.x = Math.max(edge.l + 4, Math.min(edge.r - t.w - 4, p.x)); p.y = Math.max(edge.t + 4, Math.min(edge.b - t.h - 4, p.y)); for (const f of fixed) if (f.node !== t.node && over({ ...p, w: t.w, h: t.h }, f, 3)) p.y = f.y + f.h + 6; } if (!seen(p, t) || fixed.some((f) => f.node === t.node || over(p.w ? p : { ...p, w: t.w, h: t.h }, f, 3))) return; out.push(labelOf(t, p, fade, o, X, Y, s)); };
    for (const t of tags) { const had = was && was.at.get(t.id); show(t, had && had.dx === t.dx && had.ax === t.ax && had.dy === t.dy ? 1 : k); }
    if (was) for (const t of was.tags) { const has = shown.at.get(t.id); if (!has || has.dx !== t.dx || has.ax !== t.ax || has.dy !== t.dy) show(t, 1 - k); }
    const labels = [...fixed, ...out]; labels.fading = k < 1;
    const marks = plan.marks.map((m) => { const b = boxAt(m, s); return { ...m, x: b.x + X, y: b.y + Y }; }).filter((m) => seen(m, m) && !fixed.some((f) => over(m, f)));
    const hung = (list) => list.map((t) => ({ ...t, ...put(t), tip: { x: t.ax * s + X, y: t.ay * s + Y } })).filter((t) => seen(t, t) && !fixed.some((f) => over(t, f)));
    if (!labels.fading) soon(model, step, want, key);
    for (const l of labels) if (l.opens && o.opened === l.opens && !l.open) l.open = listOf(l, want.measure, edge);
    return { labels, marks, words: hung(focus.words), numbers: hung(focus.numbers) };
  }
  let last = null;
  const holds = (n, x) => { for (let p = x && x.parent; p; p = p.parent) if (p === n) return true; return false; };

  function labelOf(t, p, fade, o, X, Y, s) {
    const l = { ...t, x: p.x, y: p.y, fade, size: t.size && t.kind !== "tag" ? t.size : 1, form: t.kind, kind: t.kind === "sign" ? "sign" : "tag" };
    if (t.kind === "city") { l.kind = "place"; l.big = true; l.tip = { x: t.ax * s + X, y: t.ay * s + Y }; if (l.tip.y < l.y) delete l.tip; }
    if (t.tip) l.tip = { x: t.tip.x * s + X, y: t.tip.y * s + Y };
    if (t.of.length > 1) { l.all = t.of; l.opens = t.id; }
    return l;
  }

  // edgesOf is the part of the window that no panel covers.
  function edgesOf(view, panels = []) {
    const e = { l: 0, r: view.width, t: 0, b: view.height };
    for (const p of panels.slice().sort((a, b) => a.y - b.y)) {
      if (p.y < e.t + 12 && p.h < view.height * 0.3 && p.w > view.width * 0.7) e.t = Math.max(e.t, p.y + p.h);
      else if (p.h > view.height * 0.45 && p.w < view.width * 0.6) { if (p.x > view.width / 2) e.r = Math.min(e.r, p.x); else if (p.x < 20) e.l = Math.max(e.l, p.x + p.w); }
      else if (p.y + p.h > view.height - 60 && p.w > view.width * 0.5) e.b = Math.min(e.b, p.y);
    }
    return e.r - e.l > 160 ? e : { ...e, l: 0, r: view.width };
  }

  // Whoever stands inside a city or a quarter whose own plate is out of sight
  // reads its name at the top of the window. It stays there while the map moves.
  function atTheEdge(cam, model, plan, say, o, edge, put) {
    const out = [], view = cam.view, mid = { x: (edge.l + edge.r) / 2, y: (edge.t + edge.b) / 2 }, s = cam.nowScale; let y = edge.t + 8;
    const inside = (n) => { const w = cam.toWorld(mid.x, mid.y), p = { x: (w.x / 64 + w.y / 32) / 2, y: (w.y / 32 - w.x / 64) / 2 }; return within(n, p.x, p.y); };
    // The one that fills the most of the window is first.
    const l = cam.toWorld(0, 0), fills = ({ box }) => Math.max(0, Math.min(edge.r, (box.x + box.w - l.x) * s) - Math.max(edge.l, (box.x - l.x) * s)) * Math.max(0, Math.min(edge.b, (box.y + box.h - l.y) * s) - Math.max(edge.t, (box.y - l.y) * s));
    for (const { n, box } of surveyOf(model).cities.slice().sort((a, b) => fills(b) - fills(a))) {
      const big = { x: (box.x - l.x) * s, y: (box.y - l.y) * s, w: box.w * s, h: box.h * s }, own = plan.tags.find((t) => t.kind === "city" && t.node === n), p = own && put(own);
      const readable = own && p.x > edge.l && p.x + own.w < edge.r && p.y > edge.t && p.y + own.h < edge.b;
      if (readable || big.x > edge.r - 60 || big.x + big.w < edge.l + 60 || big.y > edge.b - 80 || big.y + big.h < edge.t + 60) continue;
      // A banner that hangs a little over the edge is moved in, and stays whole.
      const slid = own && { x: Math.max(edge.l + 8, Math.min(edge.r - own.w - 8, p.x)), y: Math.max(edge.t + 8, Math.min(edge.b - own.h - 8, p.y)) };
      if (slid && Math.abs(slid.x - p.x) < own.w * 0.75 && Math.abs(slid.y - p.y) < 130 && !out.some((q) => over(q, { ...own, ...slid }, 6))) { out.push({ ...own, ...slid, kind: "place", form: "city", fade: 1 }); continue; }
      const c = say.chipOf(n), x = Math.max(edge.l + 8, Math.min(edge.r - c.w - 8, (Math.max(edge.l, big.x) + Math.min(edge.r, big.x + big.w) - c.w) / 2)), at = { ...c, node: n, kind: "place", big: true, compact: true, form: "city", size: 1, fade: 1, x, y, opens: n.key };
      if (out.some((q) => over(q, at, 6))) at.y += 32;
      if (out.some((q) => over(q, at, 4))) continue;
      if (o.opened === n.key) { const b = say.bannerOf(n); at.open = { ...b, node: n, kind: "place", big: true, form: "city", x: Math.max(edge.l + 8, Math.min(edge.r - b.w - 8, x + (c.w - b.w) / 2)), y }; }
      out.push(at);
    }
    const here = surveyOf(model).quarters.find(({ n, box }) => box.w * s > (edge.r - edge.l) * 0.5 && inside(n)), own = here && plan.tags.find((t) => t.node === here.n && t.of.length === 1);
    if (here && !(own && put(own).y > edge.t + 4 && put(own).x > edge.l && put(own).x + own.w < edge.r)) {
      const t = plan.quarter(here.n), at = { ...t, id: here.n.key, node: here.n, of: [here.n], kind: "tag", form: "quarter", size: 1, fade: 1, x: mid.x - t.w / 2, y };
      while (out.some((q) => over(q, at, 4))) at.y += 32;
      out.push(at);
    }
    return out;
  }

  // listOf opens a plate that stands for many: who they are.
  function listOf(l, measure, edge) {
    const names = l.all.slice().sort((a, b) => Number(b.failed || b.status && b.status.state === "failed" || 0) - Number(a.failed || a.status && a.status.state === "failed" || 0) || a.name.localeCompare(b.name, "en", { numeric: true })), rows = names.slice(0, LISTED).map((n) => ({ text: n.name.length > 34 ? n.name.slice(0, 33) + "…" : n.name, count: n.building ? "" : n.count.toLocaleString("en"), bad: n.failed || (n.status && n.status.state === "failed") }));
    const more = names.length - rows.length, foot = (more ? `and ${more.toLocaleString("en")} more. ` : "") + "Click to go there", w = Math.max(measure(foot, "tags"), ...rows.map((r) => measure(r.text, "tag") + (r.count ? measure(r.count, "tagb") + 26 : 0) + (r.bad ? 18 : 0))) + 24, h = rows.length * 21 + 32;
    const low = l.y + l.h + 4 + h < edge.b;
    return { kind: "list", rows, foot, w, h, size: 1, node: l.node, x: Math.max(edge.l + 6, Math.min(edge.r - w - 6, l.x + l.w / 2 - w / 2)), y: low ? l.y + l.h + 4 : Math.max(edge.t + 6, l.y - h - 4) };
  }

  // ---- paint -----------------------------------------------------------------
  function sign(g, c, x, y, k = 1) {
    g.save(); g.translate(x, y); g.scale(k, k); g.strokeStyle = g.fillStyle = "#fff"; g.lineWidth = 2.6; g.lineCap = "round"; g.beginPath();
    if (c.sign === "cross") { g.moveTo(-3.6, -3.6); g.lineTo(3.6, 3.6); g.moveTo(3.6, -3.6); g.lineTo(-3.6, 3.6); g.stroke(); }
    else if (c.sign === "bars") { g.moveTo(-3, -4); g.lineTo(-3, 4); g.moveTo(3, -4); g.lineTo(3, 4); g.stroke(); }
    else { for (const d of [-4.6, 0, 4.6]) { g.moveTo(d + 1.6, 0); g.arc(d, 0, 1.6, 0, 7); } g.fill(); }
    g.restore();
  }
  function trouble(g, m, { write, PAPER }) {
    if (m.of.length === 1) { const x = m.x + m.w / 2, y = m.y + m.h / 2; g.beginPath(); g.arc(x, y, 10, 0, 7); g.fillStyle = css(m.c.ink); g.fill(); g.strokeStyle = PAPER; g.lineWidth = 2; g.stroke(); sign(g, m.c, x, y); return; }
    // Several in one: a part for each state, with its sign and its number.
    g.save(); g.beginPath(); g.roundRect(m.x, m.y, m.w, m.h, m.h / 2); g.save(); g.clip(); let x = m.x;
    m.parts.forEach((p, i) => { const w = p.w + (i ? 0 : 3) + (i === m.parts.length - 1 ? 3 : 0); g.fillStyle = css(p.c.ink); g.fillRect(x, m.y, w + 0.5, m.h); sign(g, p.c, x + (i ? 10 : 13), m.y + m.h / 2, 0.85); write(String(p.count), x + (i ? 18 : 21), m.y + 15.8, "tag", "#fff"); x += w; });
    g.restore(); g.beginPath(); g.roundRect(m.x, m.y, m.w, m.h, m.h / 2); g.strokeStyle = PAPER; g.lineWidth = 2; g.stroke(); g.restore();
  }
  function paint(g, l, { write, plate, shade, measure, INK, PAPER, GOLD, PALE, RIM }) {
    if (l.kind === "list") {
      shade(0, 0, l.w, l.h, 7); plate(0, 0, l.w, l.h, "#fbf3dc", "#b8871a", 7, 1.6);
      l.rows.forEach((r, i) => { const y = 21 + i * 21; if (r.bad) { g.beginPath(); g.arc(18, y - 4.6, 6.5, 0, 7); g.fillStyle = "#b3261e"; g.fill(); sign(g, { sign: "cross" }, 18, y - 4.6, 0.62); } write(r.text, r.bad ? 30 : 12, y, "tag", "#2a0b2e"); if (r.count) { const w = measure(r.count, "tagb") + 13; plate(l.w - w - 10, y - 13, w, 17, "#2a1230", null, 8.5); write(r.count, l.w - 10 - w / 2, y - 0.8, "tagb", "#f7ecd2", "center"); } });
      write(l.foot, 12, l.h - 9, "tags", "#6b4a1e"); return;
    }
    const land = l.form === "quarter" || l.form === "part", mid = l.h / 2, base = mid + (l.role === "tags" ? 4.2 : 4.8), hot = l.hot && !l.chosen;
    shade(0, 0, l.w, l.h, 5);
    plate(0, 0, l.w, l.h, land ? (l.more ? MANY : LAND[l.node.kind] || MANY) : l.chosen ? PALE : hot ? "#fff0ec" : PAPER, l.chosen ? (land ? "#fff" : "#2a0b2e") : hot ? "#b3261e" : land ? GOLD : RIM, 5, l.chosen ? 2.6 : 1.4);
    let x = 8; const ink = land ? "#fdf4dd" : l.chosen || hot ? "#2a0b2e" : INK;
    if (l.bw) { plate(x, mid - 8, l.bw, 16, "#2a1230", null, 3); write(l.badge, x + l.bw / 2, mid + 3.9, "tagb", "#f7ecd2", "center"); x += l.bw + 6; }
    write(l.text, x, base, l.role, ink); x += measure(l.text, l.role);
    if (l.more) { write(l.more, x + 7, base, "tag", "#f0cf7a"); x += l.mw; }
    if (l.group) { const t = "×" + l.count, w = l.w - x - 14; plate(x + 6, mid - 8, w, 16, "#2a1230", null, 8); write(t, x + 6 + w / 2, mid + 3.9, "tagb", "#f7ecd2", "center"); }
    if (l.sw) { plate(x + 5, mid - 8, l.sw, 16, STATE_COLORS[l.node.status.state] && l.node.status.state !== "ok" ? STATE_COLORS[l.node.status.state] : "#2f6db5", null, 3); write(l.state, x + 5 + l.sw / 2, mid + 3.9, "tagb", "#fff", "center"); }
    if (!land) return;
    x += 7;
    if (l.kw) { plate(x, mid - 9, l.kw, 18, "#2f6db5", "#fff", 3, 1); write(l.mark, x + l.kw / 2, mid + 3.9, "tagb", "#fff", "center"); x += l.kw + 4; }
    plate(x, mid - 9, l.cw, 18, "#fdf4dd", null, 9); write(l.said, x + l.cw / 2, mid + 3.9, "tagb", "#2a0b2e", "center"); x += l.cw + 3;
    for (const p of l.pills) { plate(x, mid - 9, p.w, 18, css(p.c.ink), null, 9); sign(g, p.c, x + 10, mid, 0.62); write(String(p.count), x + 17, mid + 3.9, "tagb", "#fff"); x += p.w + 3; }
  }

  return {
    FONTS, choose, paint, trouble,
    // How the connections are to be put together now: by the plates that stand
    // for their quarters. `id` changes when that does.
    grouped: () => grouping.id,
    whose: (n) => { const q = quarterOf(n); return (grouping.leads && grouping.leads.get(q)) || q; },
    // The columns of light that are to be seen: one for each sign.
    columns: (model, scale, bright, phone) => columnsAt(model, stepOf(scale), bright, phone),
  };
}

// What is written over the blocks: names, connections in words, the numbers on
// bundles and the words of a rider. A plain 2D canvas in screen pixels. Which
// names there are, and where, is block-names.js.

import { pointAt, saidOf } from "./map-arcs.js";
import { sealsOf } from "./map-bundles.js";
import { middle } from "./map-words.js";
import { scaleOf } from "./map-scale.js";
import { waitingWords } from "./map-queue.js";
import { STATE_MARKS, STATE_COLORS } from "./map-kinds.js";
import { tableOf } from "./map-clouds.js";
import { typeStyle, exposure } from "./types.js";
import { MARKS } from "./plan.js";
import { PLOT } from "./map-land.js";
import { cloudOf, css, liftOf, topOf } from "./block-forms.js";
import { chooseNames, boxOf } from "./block-names.js";

const SANS = 'ui-sans-serif, -apple-system, "Segoe UI", Roboto, Helvetica, Arial, sans-serif';
const FONTS = { name: `600 13px ${SANS}`, small: `600 12px ${SANS}`, tag: `800 10.5px ${SANS}`, city: `700 15px ${SANS}`, edge: `600 12.5px ${SANS}`, count: `700 12px ${SANS}` };
const DAY = { paper: "#ffffff", ink: "#111827", rim: "#c3cad6", soft: "#e8ecf3", shade: "rgba(15,23,42,.20)", list: "#ffffff", dim: "#5b6475" };
const NIGHT = { paper: "#182235", ink: "#eef2f9", rim: "#3d4c68", soft: "#2a3752", shade: "rgba(0,0,0,.5)", list: "#141d2e", dim: "#a7b3c9" };
const RED = STATE_COLORS.failed;

export function createBlockOverlay(canvas) {
  const g = canvas.getContext("2d"), widths = new Map(), last = new Map();
  let C = DAY;
  const measure = (text, role) => {
    const k = role + "|" + text; let w = widths.get(k);
    if (w === undefined) { g.font = FONTS[role] || FONTS.name; w = g.measureText(text).width; if (widths.size > 20000) widths.clear(); widths.set(k, w); }
    return w;
  };
  const write = (text, x, y, role, color, align = "left") => { g.font = FONTS[role]; g.fillStyle = color; g.textAlign = align; g.textBaseline = "middle"; g.fillText(text, x, y); };
  const plate = (x, y, w, h, fill, stroke, r = 6, lw = 1) => { g.beginPath(); g.roundRect(x, y, w, h, r); if (fill) { g.fillStyle = fill; g.fill(); } if (stroke) { g.strokeStyle = stroke; g.lineWidth = lw; g.stroke(); } };
  const shade = (x, y, w, h, r = 6) => plate(x + 0.5, y + 2, w, h, C.shade, null, r);

  // maker builds a label out of parts, each with its own width.
  function maker(o) {
    const planOf = (n) => (o.planOf && o.planOf(n) ? MARKS[o.planOf(n)] : "");
    const pill = (text, fill, ink = "#fff") => ({ text, role: "tag", fill, ink, w: measure(text, "tag") + 12 });
    return (n, { most = 200, more = 0, chosen = false, small = false } = {}) => {
      const big = n.kind === "city", c = cloudOf(n.cloud), role = big ? "city" : small ? "small" : "name", parts = [], ghost = n.r && n.r.ghost;
      const open = n.r && exposure(n.r), type = big ? c.name : n.r ? typeStyle(n.r.type, n.r.cloud)[0] : n.kind === "inn" ? "outside" : c.tag;
      // The provider's name is on every label, in its colour, beside the type.
      parts.push({ ...pill(big || type === c.tag || !n.r ? type : `${c.tag} ${type}`, css(c.deep)), first: true });
      if (big) Object.assign(parts[0], { role: "name", w: measure(type, "name") + 16 });
      // While it is small the type alone has to do: the colour is the provider's.
      if (small && n.r) Object.assign(parts[0], pill(type, css(c.deep)));
      const text = middle(n.name, most, (t) => measure(t, role)); parts.push({ text, role, ink: C.ink, w: measure(text, role) + 12 });
      if (n.building) {
        const times = n.r ? scaleOf(n.r) : {}, wait = waitingWords(o.queues && o.queues.get(n.key));
        if (times.count > 1) parts.push(pill(`×${times.count}${times.countWord ? "+" : ""}`, C.soft, C.ink));
        if (wait) parts.push(pill(wait, "#a21caf"));
        if (STATE_MARKS[n.status.state]) parts.push(pill((n.status.state === "failed" ? "✕ " : "") + STATE_MARKS[n.status.state], STATE_COLORS[n.status.state]));
      } else parts.push({ text: String(n.count), role: "count", fill: C.soft, ink: C.ink, w: measure(String(n.count), "count") + 14 });
      if (open && !small) parts.push(pill(open.label, RED));
      if (planOf(n) && !ghost) parts.push(pill("plan " + planOf(n), "#2f6db5"));
      if (n.children.length || !n.building) {
        const own = n.building && n.status.state === "failed" ? 1 : 0;
        if (n.failed > own) parts.push(pill(`✕ ${n.failed - own} failed`, RED));
        if (n.starting && (big || !small)) parts.push(pill(`${n.starting} building`, STATE_COLORS.creating));
      }
      if (more) parts.push(pill(`+${more}`, C.dim));
      return { node: n, kind: "tag", text, parts, most, h: big ? 30 : small ? 20 : 23, w: parts.reduce((s, p) => s + p.w + 3, 5), fade: 1, chosen, color: c.color };
    };
  }
  const signOf = (many) => { const text = `✕ ${many} failed`, w = measure(text, "tag") + 16; return { kind: "tag", text, parts: [{ text, role: "tag", ink: "#fff", w: w - 8 }], h: 21, w, fade: 1, sign: true, node: null }; };

  function label(l, faint) {
    g.globalAlpha = faint ? 0.35 : 1;
    if (l.tip) { g.beginPath(); g.moveTo(Math.max(l.x + 6, Math.min(l.x + l.w - 6, l.tip.x)), l.tip.y > l.y ? l.y + l.h : l.y); g.lineTo(l.tip.x, l.tip.y); g.strokeStyle = RED; g.lineWidth = 2; g.stroke(); }
    shade(l.x, l.y, l.w, l.h);
    const bad = l.sign || (l.node.building && l.node.status.state === "failed");
    plate(l.x, l.y, l.w, l.h, l.sign ? RED : C.paper, l.chosen ? css(l.color) : bad ? RED : C.rim, 6, l.chosen ? 2.6 : bad ? 1.8 : 1);
    let x = l.x + 4; const mid = l.y + l.h / 2 + 0.5;
    for (const p of l.parts) { if (p.fill) plate(x, l.y + 3.5, p.w, l.h - 7, p.fill, null, 4); write(p.text, x + p.w / 2, mid, p.role, p.ink, "center"); x += p.w + 3; }
    g.globalAlpha = 1;
  }
  function list(b) {
    shade(b.x, b.y, b.w, b.h, 8); plate(b.x, b.y, b.w, b.h, C.list, C.rim, 8);
    let y = b.y + 17;
    for (const n of b.lines) {
      const badge = n.r ? typeStyle(n.r.type, n.r.cloud)[0] : "group", w = Math.min(74, measure(badge, "tag") + 10), bad = n.failed > 0;
      plate(b.x + 8, y - 7.5, w, 15, css(cloudOf(n.cloud).deep), null, 4); write(middle(badge, 66, (t) => measure(t, "tag")), b.x + 8 + w / 2, y + 0.5, "tag", "#fff", "center");
      const right = n.children.length ? String(n.count) : STATE_MARKS[n.status && n.status.state] || "", rw = right ? measure(right, "small") + 10 : 0;
      write(middle(n.name, b.w - w - rw - 30, (t) => measure(t, "small")), b.x + 15 + w, y, "small", bad ? (C === DAY ? RED : "#ff9c92") : C.ink);
      if (right) write(right, b.x + b.w - 10, y, "small", C.dim, "right");
      y += 19;
    }
    if (b.rest || !b.lines.length) write(b.lines.length ? `and ${b.rest} more` : "nothing stands here", b.x + 10, y, "small", C.dim);
  }

  // A connection in words: who names whom, as what. It lies on its ribbon.
  const hits = (b, x) => b.x < x.x + x.w && x.x < b.x + b.w && b.y < x.y + x.h && x.y < b.y + b.h;
  function edges(cam, model, arcs, taken) {
    const phone = cam.view.width < 620, short = (t) => middle(t, phone ? 80 : 150, (s) => measure(s, "edge")), out = [], most = Math.max(5, Math.round((cam.view.width * cam.view.height) / 80000));
    let asked = 0;
    for (const a of arcs) {
      if (out.length >= most || asked > 120) break;
      if (a.strength < 0.5 || a.bundle) continue;
      const from = cam.see(a.pts[0].x, a.pts[0].y, a.pts[0].z), end = a.pts[a.pts.length - 1], to = cam.see(end.x, end.y, end.z), text = saidOf(a, model, short), w = measure(text, "edge") + 24, h = 22;
      if (!a.chosen && Math.hypot(from.x - to.x, from.y - to.y) < w * 1.15) continue;
      asked++;
      for (const k of [0.5, 0.42, 0.58, 0.34, 0.66, 0.26, 0.74, 0.18, 0.82]) {
        const p = pointAt(a.pts, k), s = cam.see(p.x, p.y, p.z), b = { x: s.x - w / 2, y: s.y - h / 2, w, h };
        if (s.behind || b.x < 6 || b.y < 6 || b.x + w > cam.view.width - 6 || b.y + h > cam.view.height - 6 || [...taken, ...out].some((x) => hits(b, x))) continue;
        out.push(Object.assign(b, { text, color: a.style.color })); break;
      }
    }
    return out;
  }
  const strip = (b) => { shade(b.x, b.y, b.w, b.h, b.h / 2); plate(b.x, b.y, b.w, b.h, C.paper, b.color, b.h / 2, 2); write(b.text, b.x + b.w / 2, b.y + b.h / 2 + 0.5, "edge", C.ink, "center"); };

  return {
    measure,
    clear() { g.setTransform(1, 0, 0, 1, 0, 0); g.clearRect(0, 0, canvas.width, canvas.height); },
    resize(w, h, dpr) { canvas.width = Math.round(w * dpr); canvas.height = Math.round(h * dpr); canvas.style.width = w + "px"; canvas.style.height = h + "px"; },
    draw(cam, model, o) {
      C = o.night ? NIGHT : DAY;
      const view = cam.view, dpr = canvas.width / view.width, make = maker(o), panels = o.panels || [], sel = model.nodes.get(o.selected), mine = sel && sel.at && !sel.absent ? boxOf(sel, cam) : null, kept = [...panels, mine].filter(Boolean);
      g.setTransform(dpr, 0, 0, dpr, 0, 0); g.clearRect(0, 0, view.width, view.height);
      const how = { make, signOf, selected: o.selected, lit: o.lit, bright: o.bright, last };
      // The name of what is chosen first, then the words on its connections, then
      // everybody else round them.
      const first = sel ? chooseNames(model, cam, { ...how, blocked: kept, only: true }) : [];
      const words = edges(cam, model, o.arcs, [...kept, ...first]);
      const labels = chooseNames(model, cam, { ...how, blocked: [...kept, ...words], fixed: first[0] || null, opened: o.opened });
      const seals = sealsOf(cam, o.arcs, [...kept, ...words, ...labels], (t) => measure(t, "edge"));
      for (const b of words) strip(b);
      for (const s of seals) { g.globalAlpha = s.faint ? 0.4 : 1; strip(s); g.globalAlpha = 1; }
      for (const l of labels.slice().reverse()) label(l, o.bright && l !== first[0] && !(l.all || [l.node]).some(o.bright));
      for (const n of o.ruins) { const p = cam.toScreen(n.at.x, n.at.y); if (p.behind) continue; const t = `${n.name}, deleted`, w = measure(t, "edge") + 18; plate(p.x - w / 2, p.y - 11, w, 22, "#6b7280", null, 11); write(t, p.x, p.y + 0.5, "edge", "#fff", "center"); }
      for (const p of o.pulses) ring(cam, p.node, p.k, p.color);
      for (const c of o.couriers) rider(cam, c);
      for (const l of labels) if (l.open) list(l.open);
      return labels;
    },
  };
  function ring(cam, n, k, color) {
    const m = n.at || n.mid; if (!m) return;
    const p = cam.see(m.x * PLOT, n.at ? topOf(n) : liftOf(n.up || 0), m.y * PLOT); if (p.behind) return;
    const r = Math.max(14, Math.min(120, 44 * cam.scaleAt(p.depth))) * (0.5 + k), flat = Math.max(0.35, Math.sin(cam.pitch));
    g.globalAlpha = 1 - k * k; g.beginPath(); g.ellipse(p.x, p.y, r, r * flat, 0, 0, 7); g.strokeStyle = C.paper; g.lineWidth = 6; g.stroke(); g.strokeStyle = color; g.lineWidth = 3; g.stroke(); g.globalAlpha = 1;
  }
  // The call itself, beside the dot that stands for it.
  function rider(cam, c) {
    const p = cam.toScreen(c.x, c.y, 40); if (p.behind || c.label === false) return;
    const col = c.failed ? RED : c.delivery ? "#2f7d5b" : c.read ? "#1f5c99" : "#4338ca", text = c.text + (c.times > 1 ? ` ×${c.times}` : ""), w = measure(text, "edge") + 18;
    shade(p.x - w / 2, p.y - 36, w, 22, 11); plate(p.x - w / 2, p.y - 36, w, 22, col, "#fff", 11, 1.4); write(text, p.x, p.y - 24.5, "edge", "#fff", "center");
  }
}

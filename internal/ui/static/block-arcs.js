// The connections of the Blocks view, as ribbons over the blocks. Which there
// are, what they say and which field each was read from is map-links.js, the
// same for every view. Here is only where each one flies. Pure.

import { hash32 } from "./map-geo.js";
import { arcOf } from "./map-arcs.js";
import { edgeStyle } from "./map-kinds.js";
import { PLOT } from "./map-land.js";
import { liftOf, topOf } from "./block-forms.js";

const OVER = 7;
export function footing(n) {
  if (n.at) return { x: n.at.x * PLOT, y: topOf(n) + 1.5, z: n.at.y * PLOT };
  return { x: n.mid.x * PLOT, y: liftOf(n.up || 0) + OVER, z: (n.y + n.h - 0.25) * PLOT };
}
const holds = (n, x) => { for (let p = x.parent; p; p = p.parent) if (p === n) return true; return false; };

// arcsOf are the ribbons, those worth a word first. What only says that a thing
// is a part of another has none: it stands on the other's plate.
export function arcsOf(model, links, floor) {
  const out = [], pairs = new Map(), most = links.edges.length > 1500 ? 16 : 32;
  for (const e of links.edges) {
    if (e.containment) continue;
    const a = model.nodes.get(e.from), b = model.nodes.get(e.to);
    if (!a || !b || a === b || a.absent || b.absent) continue;
    const pair = e.from < e.to ? e.from + "\n" + e.to : e.to + "\n" + e.from, nth = pairs.get(pair) || 0; pairs.set(pair, nth + 1);
    // Bent a little to one side, so that one is seen from straight above as well
    // and two between the same blocks are two.
    const lean = 0.07 + (hash32(pair) % 5) * 0.014 + Math.floor(nth / 2) * 0.06, side = (nth % 2 ? -1 : 1) * (e.from < e.to ? 1 : -1) * lean;
    const pts = arcOf(footing(a), footing(b), floor, side, most), last = pts[pts.length - 1];
    out.push({ e, pts, long: Math.hypot(last.x - pts[0].x, last.z - pts[0].z), style: edgeStyle(e.kind), built: Boolean(e.road), inside: holds(a, b) || holds(b, a), first: e.road ? 2 : a.cloud !== b.cloud ? 1 : 0, text: e.kind + (e.state ? `: ${e.state}` : "") });
  }
  return out.sort((a, b) => b.first - a.first || b.long - a.long || (a.e.from + a.e.to + a.text < b.e.from + b.e.to + b.text ? -1 : 1));
}

// subgroupOf is what a connection is put together by from far off: the network
// or the group that a block stands in.
export function subgroupOf(n) {
  for (let p = n; p; p = p.parent) if (p.kind === "network" || p.kind === "ward" || p.kind === "city") return p;
  return n;
}

// The legend and the small map of the Blocks view.

import { KINDS, edgeStyle } from "./map-kinds.js";
import { everyBuilding } from "./map-model.js";
import { project } from "./map-geo.js";
import { FORMS, formOf, cloudOf, css } from "./block-forms.js";
import { cornersOf } from "./block-layout.js";
import { drawCell } from "./block-symbols.js";

const make = (tag, text, parent, cls) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text !== undefined) e.textContent = text; if (parent) parent.appendChild(e); return e; };

export function drawBlockLegend(box, model, links) {
  const p = (text) => make("p", text, box), h = (text) => make("h4", text, box), all = everyBuilding(model).filter((n) => n.r);
  box.innerHTML = "";
  make("h3", "Reading the blocks", box);
  p("Every block is one resource, under its real name. It stands on the plate of what it belongs to: a provider, then a subscription, an account or a project, then a resource group, a network and a subnet. A thing that holds others, such as a storage account with its containers, stands on a tray with them. Two networks are two plates.");
  p("Where a block stands comes from its ID, and says nothing. Neither does its height, except for a machine whose size is in a field: a larger one is taller. The inspector names that field.");
  h("Whose it is");
  const who = make("ul", undefined, box, "legend-edges");
  for (const p of model.providers) { const li = make("li", undefined, who); make("i", undefined, li, "legend-ring").style.cssText = `background:${css(cloudOf(p.cloud).color)};border-color:${css(cloudOf(p.cloud).deep)}`; make("span", `${cloudOf(p.cloud).name}: this colour, and its name on every block and label`, li); }
  h("What the shape says");
  const shapes = make("ul", undefined, box, "legend-words"), here = new Set(all.map((n) => formOf(n.kind)));
  for (const [k, f] of Object.entries(FORMS)) if (here.has(k)) make("li", f.word, shapes);
  h("Its state");
  p("Red with a red label is failed. Amber stripes are being built, dark grey is stopped, and a block one can see through is only planned. A paler block is kept on record with nothing running behind it. What has failed is always named, or counted under one red sign with others beside it.");
  h("The names");
  p("The number on a plate is how many resources are on it, itself included. +3 means that three names there had no room. Point at a plate to read who stands on it, or tap it on a touch screen; click it to choose it. Nearer, every block has its own name.");
  h("Symbols here");
  const list = make("ul", undefined, box, "legend-kinds"), cloudFor = new Map(all.map((n) => [n.kind, n.cloud]).reverse()), dpr = Math.min(2, window.devicePixelRatio || 1);
  for (const [k, v] of Object.entries(KINDS)) {
    if (!cloudFor.has(k)) continue;
    const li = make("li", undefined, list), c = make("canvas", undefined, li); c.width = c.height = 52 * dpr; c.setAttribute("aria-hidden", "true"); drawCell(c.getContext("2d"), 0, 0, 52 * dpr, k, cloudFor.get(k));
    make("span", v.english, li);
  }
  p("The symbols are Nimbus's own drawings and not the providers' icons.");
  h("Connections here");
  const kinds = [...new Set(links.edges.filter((e) => !e.containment).map((e) => e.kind))].sort(), lines = make("ul", undefined, box, "legend-edges");
  for (const k of kinds) { const li = make("li", undefined, lines), s = edgeStyle(k); make("i", undefined, li, "map-stroke").style.borderTop = `3px ${s.dash.length ? (s.dash[0] < 5 ? "dotted" : "dashed") : "solid"} ${s.color}`; make("span", k, li); }
  if (!kinds.length) make("li", "none", lines, "muted");
  p("A connection is drawn only where a field of one resource names another, and its arrow points to what is named. Choose a block to see all of its connections and the field of each. From far off those between two groups are one ribbon with their number; what has failed is never put in one. How high a ribbon flies, and its bend, say nothing.");
  p("A moving dot is an API call that Nimbus answered, or a delivery it made. A small ring runs over a function when Nimbus records that it ran. Nimbus does not watch what containers send each other, so there is no network traffic to show.");
  h("Moving about");
  p("With a mouse, drag to move, drag with the right button (or with Shift) to turn and tilt, and roll the wheel to zoom. On a trackpad, pinch or slide two fingers up and down to zoom, and slide them sideways to move. On a touch screen, drag to move, pinch to zoom, twist to turn, and slide both fingers up or down to tilt.");
  p("Arrows move, + and - zoom, Q and E turn, R and F tilt, X looks from the top, 0 shows everything, / searches, N and P step through what stands here, Escape lets go. O, V, A, I, L, M and T open and close the panels, and H puts them all away.");
}

// drawMini is the small map: the plates, and a dot for what has failed.
export function drawMini(g, w, h, m, model, night) {
  const at = (x, y) => { const q = project(x, y); return [q.x * m.k + m.x, q.y * m.k + m.y]; };
  const shape = (p, fill, stroke, wide = 1) => { g.beginPath(); for (const q of cornersOf(p)) g.lineTo(...at(q.x, q.y)); g.closePath(); g.fillStyle = fill; g.fill(); if (stroke) { g.strokeStyle = stroke; g.lineWidth = wide; g.stroke(); } };
  g.fillStyle = night ? "#0c1322" : "#e9edf4"; g.fillRect(0, 0, w, h);
  for (const p of model.providers) {
    const c = cloudOf(p.cloud); shape(p, css(c.color), css(c.deep), 1.4);
    for (const n of p.cities) if (!n.absent) (function inside(q) { for (const k of q.children) if (k.poly && !k.absent && !k.at) { shape(k, k.kind === "network" ? css(c.deep) : k.kind === "district" ? css(c.color) : css(c.pale)); inside(k); } })(n);
  }
  g.fillStyle = "#dc2626"; for (const n of model.nodes.values()) if (n.at && !n.absent && n.status.state === "failed") { const [x, y] = at(n.at.x, n.at.y); g.beginPath(); g.arc(x, y, 2.4, 0, 7); g.fill(); }
}

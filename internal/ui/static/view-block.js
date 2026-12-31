// The Blocks view, as the rest of the page knows it. Everything of its own is in
// the files that begin with block-.

import * as atlas from "./map-view.js";
import { boundsOf, centreOf, fallen, within } from "./map-layout.js";
import { PLOT } from "./map-land.js";
import { project } from "./map-geo.js";
import { strengthOf, shows } from "./map-arcs.js";
import { bundled } from "./map-bundles.js";
import { layoutBlocks } from "./block-layout.js";
import { createBlockScene } from "./block-scene.js";
import { createBlockOverlay } from "./block-overlay.js";
import { blockCamera, clearTilt, fitTo, FACING, PITCH, TOP, PLOTS } from "./block-camera.js";
import { arcsOf, subgroupOf } from "./block-arcs.js";
import { highOf, plainWord } from "./block-forms.js";
import { drawBlockLegend, drawMini } from "./block-legend.js";

// The camera is asked about by the parts of the kit that depend on it.
let cam = null;
const looksDown = () => cam && cam.tilt > TOP - 0.05;
let whole = 0;                          // the scale at which everything was last seen
// A plot narrower than this on the screen, and the connections of a group are one.
const TOGETHER = 40;

function style() {
  if (document.querySelector('link[href="block.css"]')) return;
  document.head.appendChild(Object.assign(document.createElement("link"), { rel: "stylesheet", href: "block.css" }));
}
function camera(view, world, town) {
  cam = blockCamera(view, world, town.heights);
  return cam;
}
// Every corner of every provider, and as high as a block is.
function fitView(model, c, room, tilt = looksDown() ? TOP : 0) {
  const pts = model.providers.flatMap((p) => [[p.x, p.y], [p.x + p.w, p.y], [p.x + p.w, p.y + p.h], [p.x, p.y + p.h]].flatMap(([x, y]) => [0, 24].map((up) => ({ x: x * PLOT, y: up, z: y * PLOT }))));
  if (!pts.length) return null;
  // From the first side, but in a tall window from one where much more fits.
  let f = null; for (const side of c.view.width < c.view.height ? [0, 0.6, -0.6, 1.1, -1.1] : [0]) { const g = fitTo(pts, c.view, room, { yaw: side, tilt }); if (!f || g.scale > f.scale * 1.12) f = { ...g, side }; }
  f.scale = Math.min(f.scale, 1.5); whole = f.scale; return f;
}

// clearView is how a block is flown to: from the side the viewer is on, tilted as
// far as it takes to see it, and in the middle of what the header leaves free.
function clearView(land, x, z, top, dist, yaw) {
  const base = land.ground(x / PLOT, z / PLOT), tilt = clearTilt(land, x, z, base, base + top, dist, yaw, looksDown() ? TOP : Math.max(0, cam.tilt));
  const pitch = Math.min(Math.PI / 2, PITCH + tilt), far = dist / (cam.view.height / 2 / Math.tan(cam.fov / 2)), head = document.querySelector(".top");
  const on = ((head ? head.offsetHeight / 2 : 0) * far + (base + top / 2) * Math.cos(pitch)) / Math.sin(pitch), a = yaw + FACING;
  return { yaw, tilt, ...project((x - Math.sin(a) * on) / PLOT, (z - Math.cos(a) * on) / PLOT) };
}

export const BLOCKS = {
  id: "blocks", label: "Blocks", asked: "blocks", atlas,
  picture: {
    make: (host) => { style(); return createBlockScene(host); }, write: createBlockOverlay,
    full: true, links: "arcs", camera,
    tools: [
      { label: "Top view", title: "Look straight down, or back from the side", key: "x", pressed: looksDown, run: (c, { move, fit }) => {
        const tilt = looksDown() ? 0 : TOP;
        // Who saw everything goes on seeing everything; anybody else stays where they are.
        if (c.scale < whole * 1.05) { c.tilt = tilt; fit(); } else move({ x: c.x, y: c.y, scale: c.scale, yaw: c.yaw, tilt });
      } },
      { label: "Reset view", title: "Everything, from the first side (0)", run: (c, { fit }) => { c.tilt = 0; fit(); } },
    ],
    kit: {
      layout: layoutBlocks, boundsOf, centreOf, fallen, within, PLOT, arcsOf, strengthOf, shows, fitView,
      // A call goes straight there: there are no streets.
      ways: (model) => ({ wayFor: (a, b) => { const [p, q] = [a, b].map((k) => model.nodes.get(k)); if (!p || !q) return null; const [s, t] = [p, q].map((n) => n.at || (n.kind === "city" ? n.gate : n.mid)); return [{ x: s.x, y: s.y }, { x: t.x, y: t.y }]; } }),
      bundled: (arcs, model, floor) => bundled(arcs, model, floor, subgroupOf),
      farOff: (_, was) => PLOTS * cam.nowScale < TOGETHER * (was ? 1.12 : 0.94),
      topOf: highOf, whole: true, placeTilt: () => (looksDown() ? TOP : 0),
      clearView,
      words: plainWord, legend: drawBlockLegend, mini: drawMini,
      BEFORE: [], FLY_TILTS: [], frontOf: () => 0, firstView: () => null, flightOver: () => null, sharpener: () => (_, __, full) => ({ ratio: full, until: 0 }),
    },
  },
};

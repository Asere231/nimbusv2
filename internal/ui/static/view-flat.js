// The 2D map, as the rest of the page knows it. Everything of its own is in
// the files that begin with flat-.

import * as atlas from "./map-view.js";
import * as layout from "./map-layout.js";
import * as ways from "./map-ways.js";
import { createScene } from "./flat-scene.js";
import { createWorldOverlay } from "./map-overlay.js";
import { createNames } from "./flat-tags.js";
import { flatCamera, fitOver } from "./flat-camera.js";
import { PLOT } from "./map-land.js";
import { arcsOf, strengthOf, shows } from "./map-arcs.js";
import { bundled, farOff } from "./map-bundles.js";

const names = createNames();

export const FLAT = {
  id: "map", label: "Map", asked: "map", atlas,
  picture: {
    make: (host) => createScene(host, names), write: (canvas) => createWorldOverlay(canvas, names),
    // The panels lie over it, and `links` is the choice that shows its connections.
    full: true, turns: false, links: "arcs",
    camera: (view, world, town) => flatCamera(view, world, town.heights),
    kit: {
      layout: layout.layoutWorld, boundsOf: layout.boundsOf, centreOf: layout.centreOf, fallen: layout.fallen, within: layout.within,
      ways: ways.buildWays, lane: ways.lane, PLOT, arcsOf, strengthOf, shows, farOff,
      bundled: (arcs, model, floor) => bundled(arcs, model, floor, names.whose), grouped: names.grouped,
      // It looks down from one corner for good: there is no way round to find,
      // and no flight.
      clearView: () => ({}), frontOf: () => 0, firstView: () => null, flightOver: () => null, fitView: fitOver, sharpener: () => () => ({ ratio: 1, until: 0 }),
    },
  },
};

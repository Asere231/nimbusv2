// The camera of the Blocks view: where it stands, what it shows, and that the
// ground under a hand stays there.
import { test } from "node:test";
import assert from "node:assert/strict";
import { blockCamera, fitTo, clearTilt, TOP, PITCH } from "../../internal/ui/static/block-camera.js";
import { heightsOf, boxAt, PLOT } from "../../internal/ui/static/map-land.js";
import { unproject, project } from "../../internal/ui/static/map-geo.js";
import { frameAt } from "../../internal/ui/static/map-layout.js";

const flat = { floor: () => 0, ground: () => 0, sees: () => true }, world = { x: -3000, y: -3000, w: 6000, h: 6000 };
const at = (o = {}) => { const c = blockCamera({ width: 1440, height: 820 }, world, flat); Object.assign(c, o); c.settle(); return c; };
const near = (a, b, e = 0.5) => assert.ok(Math.abs(a - b) < e, `${a} is not ${b}`);

test("what is on the screen and what is in the world are the same place, from every side", () => {
  for (const yaw of [0, 1, 2.5, -2]) for (const tilt of [-0.4, 0, 0.5, TOP]) {
    const c = at({ x: 120, y: 80, scale: 0.7, yaw, tilt });
    for (const [x, y] of [[300, 500], [720, 410], [1200, 700]]) { const w = c.toWorld(x, y), s = c.toScreen(w.x, w.y); near(s.x, x); near(s.y, y); }
  }
});

test("from the top it looks straight down, and a block's top is over its foot", () => {
  const c = at({ tilt: TOP, scale: 1 }), a = c.see(0, 0, 0), b = c.see(0, 23, 0);
  near(c.pitch, Math.PI / 2, 1e-9); near(a.x, b.x); near(a.y, b.y); near(a.x, 720); near(a.y, 410);
  c.turn(0, 9999); c.settle(); near(c.pitch, Math.PI / 2, 1e-9);
  c.turn(0, -9999); c.settle(); assert.ok(c.pitch > 0.1 && c.eye.y > 0, "never under the ground");
});

test("dragging moves the ground with the hand, whichever way the viewer faces", () => {
  for (const yaw of [0, 1.7]) for (const tilt of [0, TOP]) {
    const c = at({ scale: 1, yaw, tilt }), w = c.toWorld(720, 410); c.pan(100, 60); c.settle();
    const s = c.toScreen(w.x, w.y); near(s.x, 820, 6); near(s.y, 470, 6);
  }
});

test("zooming goes to what is under the pointer", () => {
  const c = at({ scale: 0.5 }), w = c.toWorld(1000, 300); c.zoomAt(1000, 300, 1.8); c.settle();
  const s = c.toScreen(w.x, w.y); near(s.x, 1000, 1); near(s.y, 300, 1); near(c.scale, 0.9, 0.001);
});

test("everything fits, and fills the window one way", () => {
  const pts = [[0, 0], [900, 0], [900, 260], [0, 260]].flatMap(([x, z]) => [0, 24].map((y) => ({ x, y, z })));
  for (const [width, height] of [[1440, 820], [390, 700]]) for (const tilt of [0, TOP]) for (const room of [{}, { left: 264, top: 44 }]) {
    if (width < 500 && room.left) continue;
    const view = { width, height }, c = blockCamera(view, { x: -9000, y: -9000, w: 18000, h: 18000 }, flat); c.min = 0.001; Object.assign(c, fitTo(pts, view, room, { tilt })); c.settle(); c.shift = (room.left || 0) / 2;
    const s = pts.map((p) => c.see(p.x, p.y, p.z)), l = Math.min(...s.map((p) => p.x)), r = Math.max(...s.map((p) => p.x)), t = Math.min(...s.map((p) => p.y)), b = Math.max(...s.map((p) => p.y));
    assert.ok(l >= (room.left || 0) - 1 && r <= width + 1 && t >= (room.top || 0) - 1 && b <= height + 1, [l, r, t, b].join());
    assert.ok(r - l > (width - (room.left || 0)) * 0.9 || b - t > (height - (room.top || 0)) * 0.85, `${r - l} by ${b - t}`);
  }
});

test("a block behind a taller one is looked at from higher up, and no higher than it takes", () => {
  const f = frameAt(0, 0, 0), dir = { x: Math.sin(0.6), z: Math.cos(0.6) }, me = boxAt(f, -0.32, -0.32, 0.64, 0.64, 8), tall = boxAt(f, dir.x * 1.1 - 0.32, dir.z * 1.1 - 0.32, 0.64, 0.64, 40);
  const alone = heightsOf([me], { at: () => 0 }), behind = heightsOf([me, tall], { at: () => 0 });
  assert.equal(clearTilt(alone, 0, 0, 0, 8, 500, 0, 0), 0);
  assert.ok(clearTilt(behind, 0, 0, 0, 8, 500, 0, 0) > 0.1);
  assert.equal(clearTilt(behind, 0, 0, 0, 8, 500, 0, TOP), TOP, "who looks from the top goes on doing so");
  assert.ok(PITCH > 0.5 && project(1, 0).x === 64 && unproject(64, 32).x === 1 && PLOT === 24);
});

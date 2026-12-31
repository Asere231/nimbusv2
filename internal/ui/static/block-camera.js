// The camera of the Blocks view. Pure.
//
// It goes round a point of the ground, from a long way off through a long lens,
// which is what makes blocks look like a drawing in three dimensions and keeps
// far ones about as large as near ones. It looks down at one angle until the
// viewer tilts it, as far as straight down.
//
// It answers what the page asks every camera. Places on the ground are given in
// the 2D map's pixels, which are only another way to write them.

import { project, unproject } from "./map-geo.js";
import { PLOT, clamp } from "./map-land.js";

const FOV = (26 * Math.PI) / 180;
const PX = 128 / (PLOT * Math.SQRT2);   // map pixels to a metre
export const PITCH = 0.72, FACING = 0.52; // how steeply it looks down, and from which side
const LOW = 0.16, DOWN = Math.PI / 2, CLOSEST = 90;
export const TOP = DOWN - PITCH;        // the tilt from which it looks straight down
export const PLOTS = 128 / Math.SQRT2;  // pixels of a plot's side at scale 1

const basisOf = (yaw, pitch) => {
  const a = yaw + FACING, c = Math.cos(pitch), s = Math.sin(pitch), sa = Math.sin(a), ca = Math.cos(a);
  return { F: { x: -sa * c, y: -s, z: -ca * c }, R: { x: ca, y: 0, z: -sa }, U: { x: -sa * s, y: c, z: -ca * s } };
};

export function blockCamera(view, world, land) {
  const goal = { x: 0, z: 0, dist: 900, yaw: 0, tilt: 0 }, now = { ...goal };
  let F, R, U;
  const focal = () => view.height / 2 / Math.tan(FOV / 2);
  const cam = {
    view, world, land, fov: FOV, min: 0.02, max: 4, shift: 0, lift: 0, eye: { x: 0, y: 0, z: 0 }, look: { x: 0, y: 0, z: 0 }, pitch: PITCH,
    get x() { return project(goal.x / PLOT, goal.z / PLOT).x; }, set x(v) { const p = unproject(v, cam.y); goal.x = p.x * PLOT; goal.z = p.y * PLOT; },
    get y() { return project(goal.x / PLOT, goal.z / PLOT).y; }, set y(v) { const p = unproject(cam.x, v); goal.x = p.x * PLOT; goal.z = p.y * PLOT; },
    get scale() { return focal() / (PX * goal.dist); }, set scale(v) { goal.dist = focal() / (PX * v); },
    get yaw() { return goal.yaw; }, set yaw(v) { goal.yaw = v; },
    get tilt() { return goal.tilt; }, set tilt(v) { goal.tilt = v; },
    get dist() { return now.dist; }, get turned() { return now.yaw + FACING; },
    distAt: (scale) => focal() / (PX * scale), get nowScale() { return focal() / (PX * now.dist); },
    get basis() { return { F, R, U }; },
    clamp() {
      cam.max = focal() / (PX * CLOSEST);
      goal.dist = clamp(goal.dist, CLOSEST, focal() / (PX * cam.min));
      const w = cam.world, x = clamp(cam.x, w.x, w.x + w.w), y = clamp(cam.y, w.y, w.y + w.h);
      if (x !== cam.x) cam.x = x;
      if (y !== cam.y) cam.y = y;
      goal.tilt = clamp(goal.tilt, LOW - PITCH, TOP);
    },
    setWorld(next) { cam.world = next; cam.min = Math.min(0.3, 0.45 * Math.min(view.width / next.w, view.height / next.h)); cam.clamp(); },
    settle() { cam.clamp(); Object.assign(now, goal); place(); },
    step(dt) {
      cam.clamp();
      const k = 1 - Math.exp(-Math.min(0.25, dt) * 11);
      for (const v of ["x", "z", "yaw", "tilt"]) now[v] += (goal[v] - now[v]) * k;
      now.dist *= (goal.dist / now.dist) ** k;
      const moving = Math.hypot(goal.x - now.x, goal.z - now.z) / now.dist + Math.abs(Math.log(goal.dist / now.dist)) + Math.abs(goal.yaw - now.yaw) + Math.abs(goal.tilt - now.tilt) > 0.0006;
      if (!moving) Object.assign(now, goal);
      place();
      return moving;
    },
    toScreen(px, py, up = 0) { const p = unproject(px, py); return cam.see(p.x * PLOT, up || Math.max(0, cam.land.ground(p.x, p.y)), p.y * PLOT); },
    see(x, y, z) {
      const e = cam.eye, dx = x - e.x, dy = y - e.y, dz = z - e.z, depth = dx * F.x + dy * F.y + dz * F.z;
      if (depth < 0.5) return { x: -1e5, y: -1e5, depth, behind: true };
      const f = focal() / depth;
      return { x: view.width / 2 + cam.shift + (dx * R.x + dz * R.z) * f, y: view.height / 2 + cam.lift - (dx * U.x + dy * U.y + dz * U.z) * f, depth };
    },
    far: (x, y, z) => Math.hypot(x - cam.eye.x, y - cam.eye.y, z - cam.eye.z),
    scaleAt: (depth) => focal() / (PX * Math.max(1, depth)),
    ray(sx, sy) {
      const f = focal(), a = (sx - view.width / 2 - cam.shift) / f, b = (view.height / 2 + cam.lift - sy) / f;
      const d = { x: F.x + R.x * a + U.x * b, y: F.y + U.y * b, z: F.z + R.z * a + U.z * b }, n = Math.hypot(d.x, d.y, d.z);
      return { x: d.x / n, y: d.y / n, z: d.z / n };
    },
    toWorld(sx, sy) {
      const d = cam.ray(sx, sy), far = now.dist * 6, t = d.y < -1e-4 ? Math.min(far, -cam.eye.y / d.y) : far;
      return project((cam.eye.x + d.x * t) / PLOT, (cam.eye.z + d.z * t) / PLOT);
    },
    // The ground under the hand stays under it.
    pan(dx, dy) {
      const m = goal.dist / focal(), a = goal.yaw + FACING, c = Math.cos(a), s = Math.sin(a), side = -dx * m, on = (dy * m) / Math.max(0.3, Math.sin(cam.pitch));
      goal.x += c * side - s * on; goal.z += -s * side - c * on; cam.clamp();
    },
    turn(dx, dy) { goal.yaw -= dx * 0.005; goal.tilt += dy * 0.005; cam.clamp(); },
    zoomAt(sx, sy, factor) {
      const before = goal.dist, w = cam.toWorld(sx, sy), g = unproject(w.x, w.y);
      cam.scale = clamp(cam.scale * factor, cam.min, cam.max);
      const k = 1 - goal.dist / before; goal.x += (g.x * PLOT - goal.x) * k; goal.z += (g.y * PLOT - goal.z) * k; cam.clamp();
    },
    footprint: () => [[0, 0], [1, 0], [1, 1], [0, 1]].map(([a, b]) => cam.toWorld(a * view.width, b * view.height)),
  };
  function place() {
    const p = cam.pitch = clamp(PITCH + now.tilt, LOW, DOWN), d = now.dist;
    ({ F, R, U } = basisOf(now.yaw, p));
    Object.assign(cam.look, { x: now.x, y: 0, z: now.z });
    Object.assign(cam.eye, { x: now.x - F.x * d, y: -F.y * d, z: now.z - F.z * d });
  }
  cam.setWorld(world);
  cam.settle();
  return cam;
}

// fitTo is the look from which all of a list of points, in metres, is seen as
// large as it can be. `room` is what is covered on each side, in pixels. A point
// is in the picture when it is between four planes through the eye, and along
// the line of sight each pair of planes says how far back the eye has to be.
export function fitTo(points, view, room = {}, { yaw = 0, tilt = 0, edge = 14 } = {}) {
  const { left = 0, right = 0, top = 0, bottom = 0 } = room, f = view.height / 2 / Math.tan(FOV / 2), { F, R, U } = basisOf(yaw, PITCH + tilt);
  const side = Math.max(60, (view.width - left - right) / 2 - edge) / f, up = Math.max(60, (view.height - bottom) / 2 - top - edge) / f, down = Math.max(60, (view.height - bottom) / 2 - edge) / f;
  const dot = (v, p) => v.x * p.x + v.y * p.y + v.z * p.z; let r = -Infinity, l = -Infinity, u = -Infinity, d = -Infinity;
  for (const p of points) { const x = dot(R, p), y = dot(U, p), z = dot(F, p); r = Math.max(r, x - side * z); l = Math.max(l, -x - side * z); u = Math.max(u, y - up * z); d = Math.max(d, -y - down * z); }
  const z = Math.min(-(r + l) / (2 * side), -(u + d) / (up + down)), x = (r - l) / 2, y = (u + up * z - d - down * z) / 2;
  const eye = { x: R.x * x + U.x * y + F.x * z, y: U.y * y + F.y * z, z: R.z * x + U.z * y + F.z * z }, dist = -eye.y / F.y;
  return { ...project((eye.x + F.x * dist) / PLOT, (eye.z + F.z * dist) / PLOT), scale: f / (PX * dist), yaw, tilt };
}

// clearTilt is how far to tilt so that no other block stands before one: as the
// viewer looks already if that will do, and otherwise no steeper than needed.
export function clearTilt(land, x, z, base, top, dist, yaw, tilt) {
  for (const t of [tilt, ...[0, 0.12, 0.24, 0.36, 0.5, 0.65].filter((v) => v > tilt)]) {
    const { F, R } = basisOf(yaw, PITCH + t), eye = { x: x - F.x * dist, y: -F.y * dist, z: z - F.z * dist };
    if ([-5, 0, 5].every((s) => [0.45, 1].every((k) => land.sees(eye, { x: x + R.x * s, y: base + (top - base) * k, z: z + R.z * s }, { short: 0.05, step: 3, slack: 0 })))) return t;
  }
  return Math.max(tilt, 0.65);
}

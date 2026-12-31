// The gardens and squares of the 2D map. Seen from above, plain houses wall to
// wall are one brown field, in which nothing leads the eye. So here and there a
// few houses that stand together give way to an orchard, a lawn with cypresses,
// beds of vegetables, or a square with a fountain and stalls. Like the houses
// they are scenery: they stand for nothing and are counted nowhere.
//
// Where they are comes from the ground alone, so that a resource more or less
// moves none of them. Pure: the town it is given stays as it is.

import { hash32 } from "./map-geo.js";

const CELL = 6.6, CHANCE = 42;             // how wide a piece of ground is in houses, and how many of a hundred have a garden
const LAWN = 0xa3ad6c, GRASS = 0x93a35f, SOIL = 0xb4946a, BED = 0x7f9a52, STONE = 0xe3d4b2;
const GROW = 1.09;                         // a lot reaches over the alley to the next one
export const KINDS = ["orchard", "lawn", "beds", "square"];

// gardenAt says what grows at a place, for houses of a size: null, or a kind
// and how far the place is from the middle of it.
export function gardenAt(x, y, size = 1) {
  const cell = CELL * size, i = Math.floor(x / cell), j = Math.floor(y / cell), h = hash32(`garden|${i}|${j}`, Math.round(size));
  if (h % 100 >= CHANCE) return null;
  const r = (1.15 + ((h >>> 9) % 100) / 75) * size, room = cell / 2 - r, mx = (i + 0.5) * cell + (((h >>> 16) % 100) / 50 - 1) * room, my = (j + 0.5) * cell + (((h >>> 23) % 100) / 50 - 1) * room, far = Math.hypot(x - mx, y - my);
  return far <= r ? { kind: KINDS[[0, 0, 0, 1, 1, 1, 2, 2, 3, 3][(h >>> 7) % 10]], far: far / size, key: i + "," + j } : null;
}

const PLANTS = {
  orchard: (k) => [["olive", -0.26, -0.26], ["olive", 0.26, -0.26], ["olive", -0.26, 0.26], ["olive", 0.26, 0.26]].slice(0, 3 + (k % 2)),
  lawn: (k) => [["tree", -0.3, 0.28], ["tree", 0.32, -0.24], ["pine", 0.05, 0.1]].slice(0, 1 + (k % 3)),
  beds: (k) => (k % 3 ? [] : [["olive", 0.34, -0.34]]),
  square: (k) => [["stall", 0.28, 0.3], ["stall", -0.3, -0.28]].slice(0, k % 3),
};

export function withGardens(town) {
  const items = [], ground = town.ground.slice(), gone = [], wells = new Map();
  for (const it of town.items) {
    // Only a plain house of one lot that stands on the earth gives way.
    const size = it.scale > 1.1 ? Math.max(1, Math.round(it.scale)) : 1, g = !it.node && it.kind === "tenement" ? gardenAt(it.x, it.y, size) : null;
    if (!g) { items.push(it); continue; }
    gone.push(it);
    const at = (u, v) => ({ x: it.x + (u * it.c + v * it.s) * it.scale, y: it.y + (v * it.c - u * it.s) * it.scale }), k = hash32(g.key, Math.round(it.x * 8) * 4099 + Math.round(it.y * 8));
    const lay = (u, v, w, h, color, up) => ground.push({ p: [at(u, v), at(u, v + h), at(u + w, v + h), at(u + w, v)], color, up, drape: true });
    const half = GROW / 2; lay(-half, -half, GROW, GROW, g.kind === "square" ? STONE : g.kind === "beds" ? SOIL : g.kind === "lawn" ? LAWN : GRASS, 0.2);
    if (g.kind === "beds") for (let i = 0; i < 4; i++) lay(-0.42, -0.42 + i * 0.23, 0.84, 0.13, BED, 0.25);
    const put = (kind, u, v, more = {}) => items.push({ ...it, kind, ...at(u, v), scale: Math.min(1.9, 1.3 * Math.sqrt(it.scale)), tall: 1, v: (k >>> 5) % 6, turn: k % 4, lit: 0, ...more });
    for (const [kind, u, v] of PLANTS[g.kind](k)) put(kind, u, v);
    // A square has its fountain on the lot nearest to the middle.
    if (g.kind === "square") { const w = wells.get(g.key); if (!w || g.far < w.far) wells.set(g.key, { far: g.far, put }); }
  }
  for (const w of wells.values()) w.put("fountain", 0, 0, { scale: 1.25 });
  const near = new Set(gone.map((it) => Math.round(it.x) + "," + Math.round(it.y))), stays = (s) => !near.has(Math.round(s.x + 0.2) + "," + Math.round(s.y + 0.1));
  return { ...town, items, ground, gone, smokes: town.smokes.filter((f) => f.node || stays(f)) };
}

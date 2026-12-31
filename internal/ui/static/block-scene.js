// The Blocks view, drawn by Three.js. It uses the same copy of the library as
// the 3D world, and nothing else of it.
//
// Every shape is one small model, drawn as many times as there are blocks of it
// in one call to the graphics card, near ones with their edges cut and their
// symbol and far ones as plain blocks. Nothing here moves by itself, so nothing
// is drawn while nobody does anything.

import { unproject } from "./map-geo.js";
import { PLOT, boxAt, heightsOf, hitBox } from "./map-land.js";
import { frameAt } from "./map-layout.js";
import { thin } from "./map-arcs.js";
import { thick } from "./map-bundles.js";
import { cornersOf } from "./block-layout.js";
import { FORMS, WIDE, STEP, formOf, highOf, liftOf, topOf, cloudOf, css, lookOf } from "./block-forms.js";
import { drawCell, CELL, SHEET } from "./block-symbols.js";
import { PLOTS } from "./block-camera.js";

const NEAR_PX = 26;                     // a plot this wide on the screen has blocks with cut edges and a symbol
const DAY = { sky: 0xe9edf4, ink: 0x111827 }, NIGHT = { sky: 0x0c1322, ink: 0xffffff };
const linear = (hex) => [hex >> 16, (hex >> 8) & 255, hex & 255].map((v) => { const c = v / 255; return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4; });
const mix = (a, b, k) => a.map((v, i) => v + (b[i] - v) * k);

// ---- the shapes ------------------------------------------------------------
// A shape is an outline with its corners cut, pulled up through rings. Each ring
// says how far in it is, how high as a part of the block's own height, and how
// many metres to add, so that a cut edge is as large on a tower as on a slab.
const square = (cut) => { const c = cut, o = []; for (const [x, z] of [[1, 1], [-1, 1], [-1, -1], [1, -1]]) { const a = [x, z * (1 - c)], b = [x * (1 - c), z]; o.push(...(x * z > 0 ? [a, b] : [b, a])); } return o; };
const round = (n, turn = 0) => Array.from({ length: n }, (_, i) => { const a = (i / n) * 2 * Math.PI + turn; return [Math.cos(a), Math.sin(a)]; });
const E = 0.9, FOOT = [[0, 0, 0], [0, 0, 2]];
const SHAPES = {
  tower: { edge: square(0.16), cap: 0.86, rings: [...FOOT, [0.03, 0, 2], [0.03, 1, -E], [0.1, 1, 0]] },
  box: { edge: square(0.1), cap: 0.88, rings: [...FOOT, [0.02, 0, 2], [0.02, 1, -E], [0.08, 1, 0]] },
  cube: { edge: square(0.26), cap: 0.82, grow: 0.86, rings: [...FOOT, [0.02, 0, 2], [0.02, 1, -E], [0.09, 1, 0]] },
  hex: { edge: round(6, Math.PI / 6), cap: 0.74, grow: 1.1, rings: [...FOOT, [0.02, 0, 2], [0.02, 1, -E], [0.08, 1, 0]] },
  drum: { edge: round(28), cap: 0.78, grow: 1.04, rings: [...FOOT, [0.02, 0, 2], [0.02, 1, -E], [0.08, 1, 0]] },
  stack: { edge: round(28), cap: 0.78, grow: 1.02, rings: [...FOOT, [0.02, 0, 2], [0.02, 0.36, 0], [0.09, 0.36, 0.2], [0.09, 0.36, 1], [0.02, 0.36, 1.2], [0.02, 0.69, 0], [0.09, 0.69, 0.2], [0.09, 0.69, 1], [0.02, 0.69, 1.2], [0.02, 1, -E], [0.08, 1, 0]] },
  slab: { edge: square(0.12), cap: 0.9, grow: 1.08, rings: [...FOOT, [0.02, 0, 2], [0.02, 1, -0.6], [0.06, 1, 0]] },
  gate: { edge: square(0.1), cap: 0.78, grow: 1.08, rings: [...FOOT, [0.02, 0, 2], [0.02, 0.52, 0], [0.18, 0.52, 0.01], [0.18, 1, -E], [0.24, 1, 0]] },
  prism: { edge: round(8, Math.PI / 8), cap: 0.72, grow: 1.08, rings: [...FOOT, [0.0, 0, 2], [0.2, 1, -E], [0.27, 1, 0]] },
};
// modelOf gives the triangles of one: place, normal, and what each part is: 0 the
// foot, 1 the body, 2 the top.
function modelOf(form, fine) {
  const s = SHAPES[form], k = (WIDE / 2) * (s.grow || 1), edge = fine ? s.edge : form === "hex" ? s.edge : s.edge.length === 28 ? round(10) : s.edge.length === 8 && form === "prism" ? s.edge : square(0), last = s.rings[s.rings.length - 1];
  const rings = fine ? s.rings : form === "gate" ? [s.rings[0], s.rings[3], s.rings[4], [0.18, 1, 0]] : [[0, 0, 0], [form === "prism" ? 0.24 : 0.02, 1, 0]], pos = [], nor = [], part = [];
  const at = ([x, z], [inset, rise, up]) => [x * k * (1 - inset), rise, z * k * (1 - inset), up];
  const put = (p, n, what) => { pos.push(p[0], p[1], p[2]); nor.push(...n); part.push(p[3], what); };
  const flat = form === "tower" || form === "box" || form === "cube" || form === "slab" || form === "gate" || form === "hex" || form === "prism" || !fine;
  for (let r = 1; r < rings.length; r++) for (let i = 0; i < edge.length; i++) {
    const p = edge[i], q = edge[(i + 1) % edge.length], a = at(p, rings[r - 1]), b = at(q, rings[r - 1]), c = at(q, rings[r]), d = at(p, rings[r]);
    // Height is not known here, so a slope is told from the ring alone.
    const lean = rings[r][0] > rings[r - 1][0] ? (rings[r][1] - rings[r - 1][1] > 0.3 ? 0.18 : 0.75) : rings[r][0] < rings[r - 1][0] ? -0.5 : 0, up = Math.sqrt(1 - Math.min(0.96, lean * lean)), mid = [p[0] + q[0], p[1] + q[1]], m = Math.hypot(...mid) || 1;
    const N = (v) => { const [x, z] = flat ? [mid[0] / m, mid[1] / m] : v; return [x * up, lean, z * up]; }, what = fine && r === 1 ? 0 : 1;
    put(a, N(p), what); put(c, N(q), what); put(b, N(q), what); put(a, N(p), what); put(d, N(p), what); put(c, N(q), what);
  }
  const top = rings[rings.length - 1], mid = [0, 1, 0, last[2]];
  for (let i = 0; i < edge.length; i++) { put(mid, [0, 1, 0], 2); put(at(edge[(i + 1) % edge.length], top), [0, 1, 0], 2); put(at(edge[i], top), [0, 1, 0], 2); }
  return { pos, nor, part, cap: k * s.cap * (1 - top[0]) };
}

const LIGHT = `
uniform float uNight;
float litBy(vec3 n) { return uNight > .5 ? .50 + .30 * max(n.y, 0.) + .32 * max(dot(n, normalize(vec3(-.55, .55, .62))), 0.) : .60 + .24 * max(n.y, 0.) + .30 * max(dot(n, normalize(vec3(-.35, .75, .56))), 0.); }
`;

export async function createBlockScene(host) {
  // Imported here rather than at the top: a page that never opens this view does not load it.
  const T = await import("./vendor/three.min.js");
  const small = window.innerWidth < 900, canvas = document.createElement("canvas");
  canvas.setAttribute("aria-hidden", "true");
  const renderer = new T.WebGLRenderer({ canvas, antialias: true, powerPreference: "high-performance" });
  renderer.info.autoReset = false;
  host.prepend(canvas);
  let lost = false;
  canvas.addEventListener("webglcontextlost", (ev) => { ev.preventDefault(); lost = true; });
  canvas.addEventListener("webglcontextrestored", () => { lost = false; fresh = true; if (api.onRestored) api.onRestored(); });
  const scene = new T.Scene(), camera = new T.PerspectiveCamera(26, 1, 10, 100000);
  const uNight = { value: 0 }, uTurn = { value: 0 }, uPx = { value: 1 }, uRes = { value: new T.Vector3(1, 1, 0) }, uSky = { value: new T.Color(DAY.sky) };
  scene.background = uSky.value;

  // ---- the picture of the symbols: a cell for each kind of each provider ----
  const sheet = Object.assign(document.createElement("canvas"), { width: SHEET * CELL, height: SHEET * CELL }), ink = sheet.getContext("2d");
  const symbols = new T.CanvasTexture(sheet); symbols.anisotropy = Math.min(8, renderer.capabilities.getMaxAnisotropy()); symbols.flipY = false; symbols.premultiplyAlpha = true;
  const cells = new Map();
  function cellOf(n) {
    const key = n.cloud + "|" + n.kind; let i = cells.get(key);
    if (i === undefined) { i = cells.size % (SHEET * SHEET); cells.set(key, i); drawCell(ink, (i % SHEET) * CELL, Math.floor(i / SHEET) * CELL, CELL, n.kind, n.cloud); symbols.needsUpdate = true; }
    return i;
  }

  // ---- the blocks ----
  const solid = new T.ShaderMaterial({
    uniforms: { uNight, uTurn, uSky, uSheet: { value: symbols } },
    vertexShader: `attribute vec2 part; attribute vec4 body; attribute vec4 how; attribute float cap; uniform float uTurn;
varying vec3 vN; varying vec4 vBody; varying vec4 vHow; varying vec3 vAt; varying vec2 vPart; varying vec2 vCell;
void main() {
  float high = instanceMatrix[1].y; vec3 p = vec3(position.x, position.y * high + part.x, position.z);
  vN = normal; vBody = body; vHow = how; vAt = p; vPart = vec2(part.y, high);
  // The symbol is turned to the viewer, whichever way they look.
  float c = cos(uTurn), s = sin(uTurn); vCell = vec2(p.x * c - p.z * s, p.x * s + p.z * c) / cap;
  gl_Position = projectionMatrix * viewMatrix * vec4(p + instanceMatrix[3].xyz, 1.);
}`,
    fragmentShader: `uniform sampler2D uSheet; uniform vec3 uSky; varying vec3 vN; varying vec4 vBody; varying vec4 vHow; varying vec3 vAt; varying vec2 vPart; varying vec2 vCell;${LIGHT}
void main() {
  // body: colour, and its cell. how: state, whether it runs, how faint, chosen.
  float state = vHow.x; vec3 c = vBody.rgb;
  if (state > 3.5 && state < 4.5 && mod(floor(gl_FragCoord.x) + floor(gl_FragCoord.y), 2.) < .5) discard;
  // What is only on record, with nothing running behind it, is paler.
  c = mix(c, vec3(.80, .83, .88), vHow.y > .5 ? 0. : .34);
  if (state > .5 && state < 1.5) c = mix(c, vec3(.93, .55, .06), step(.5, fract((vAt.x + vAt.y + vAt.z) / 5.)) * .85);
  if (state > 1.5 && state < 2.5) c = vec3(.72, .035, .03);
  if (state > 2.5 && state < 3.5) c = vec3(.17, .19, .23);
  if (state > 4.5) c = mix(c, vec3(.35, .12, .05), .7);
  if (vPart.x < .5) c *= .42;
  if (vPart.x > 1.5) {
    vec3 lid = uNight > .5 ? vec3(.80, .84, .91) : vec3(.965, .975, .99);
    if (state > 1.5 && state < 2.5) lid = vec3(1., .80, .77); if (state > 2.5 && state < 3.5) lid = vec3(.70, .73, .78);
    c = mix(lid, c, .06);
    vec2 q = vCell * .5 + .5;
    if (vBody.a >= 0. && q.x > 0. && q.x < 1. && q.y > 0. && q.y < 1.) {
      vec2 cell = vec2(mod(vBody.a, ${SHEET}.), floor(vBody.a / ${SHEET}.));
      vec4 t = textureGrad(uSheet, (cell + q) / ${SHEET}., dFdx(vCell) * .5 / ${SHEET}., dFdy(vCell) * .5 / ${SHEET}.);
      c = mix(c, pow(t.rgb / max(t.a, .01), vec3(2.2)), t.a);
    }
  }
  c *= litBy(normalize(vN)) * (vPart.x > 1.5 ? 1. : mix(.80, 1.06, clamp(vAt.y / max(vPart.y, 1.), 0., 1.)));
  if (vHow.w > .5) c *= 1.12;
  gl_FragColor = vec4(mix(c, uSky, vHow.z), 1.);
  #include <colorspace_fragment>
}`,
  });
  const models = {}, meshes = new Map();
  for (const form of Object.keys(FORMS)) models[form] = [modelOf(form, true), modelOf(form, false)];
  function many(form, fine, count) {
    const m = models[form][fine ? 0 : 1], g = new T.BufferGeometry();
    g.setAttribute("position", new T.BufferAttribute(new Float32Array(m.pos), 3)); g.setAttribute("normal", new T.BufferAttribute(new Float32Array(m.nor), 3)); g.setAttribute("part", new T.BufferAttribute(new Float32Array(m.part), 2));
    const body = new T.InstancedBufferAttribute(new Float32Array(count * 4), 4), how = new T.InstancedBufferAttribute(new Float32Array(count * 4), 4), cap = new T.InstancedBufferAttribute(new Float32Array(count).fill(models[form][0].cap), 1);
    for (const a of [body, how]) a.setUsage(T.DynamicDrawUsage); g.setAttribute("body", body); g.setAttribute("how", how); g.setAttribute("cap", cap);
    const o = new T.InstancedMesh(g, solid, count); o.instanceMatrix.setUsage(T.DynamicDrawUsage); o.frustumCulled = false; o.count = 0; o.body = body; o.how = how; scene.add(o); return o;
  }

  // ---- the plates, and the shadows of the blocks ----
  const ground = new T.ShaderMaterial({
    uniforms: { uNight, uSky }, polygonOffset: true, polygonOffsetFactor: 1, polygonOffsetUnits: 1,
    vertexShader: `attribute vec4 body; attribute vec4 rim; attribute float faint; varying vec3 vN; varying vec4 vBody; varying vec4 vRim; varying float vFaint;
void main() { vN = normal; vBody = body; vRim = rim; vFaint = faint; gl_Position = projectionMatrix * viewMatrix * vec4(position, 1.); }`,
    fragmentShader: `uniform vec3 uSky; varying vec3 vN; varying vec4 vBody; varying vec4 vRim; varying float vFaint;${LIGHT}
void main() {
  // rim: from the middle, and half the plate; body.a is how its edge is drawn.
  vec2 e = vRim.zw - abs(vRim.xy); float d = min(e.x, e.y), px = max(length(vec2(dFdx(d), dFdy(d))), 1e-4), line = vBody.a;
  vec3 c = uNight > .5 ? mix(vec3(.020, .034, .066), vBody.rgb * vBody.rgb * vBody.rgb, .055) + vec3(.008, .011, .018) * line : vBody.rgb;
  if (vN.y > .5 && line > .5) {
    vec3 hue = normalize(vBody.rgb + 1e-4) * .5; float w = line > 1.5 ? 2.2 : 1.3, on = 1. - smoothstep(w * px, (w + 1.2) * px, d); if (line > 2.5) { float along = e.x < e.y ? vRim.y : vRim.x; on *= step(.42, fract(along / 9.)); }
    vec3 deep = uNight > .5 ? vBody.rgb * vBody.rgb * .5 : c * c * c * .42;
    c = mix(c, deep, on * .9);
  }
  c *= vN.y > .5 ? 1. : (uNight > .5 ? .72 : .80);
  gl_FragColor = vec4(mix(c, uSky, vFaint), 1.);
  #include <colorspace_fragment>
}` });
  // A block's shadow is worked out from its outline and its height, and needs no
  // second picture of the world: it is soft where it is far from the block.
  const shadow = new T.ShaderMaterial({
    transparent: true, depthWrite: false, uniforms: { uNight }, polygonOffset: true, polygonOffsetFactor: -1, polygonOffsetUnits: -1,
    vertexShader: `attribute vec4 at; varying vec2 vP; varying vec4 vAt; void main() { vP = (position.xz * (at.x + at.y * .5 + 5.)) + vec2(.30, -.36) * at.y * .5 * vec2(1., 1.); vAt = at; gl_Position = projectionMatrix * viewMatrix * vec4(instanceMatrix[3].xyz + vec3(vP.x, 0., vP.y), 1.); }`,
    fragmentShader: `uniform float uNight; varying vec2 vP; varying vec4 vAt;
float off(vec2 p, float r, float w) { vec2 q = abs(p) - (w - r); return length(max(q, 0.)) + min(max(q.x, q.y), 0.) - r; }
void main() {
  float a = 0.; for (int i = 0; i < 6; i++) { float k = float(i) / 5.; a = max(a, (1. - smoothstep(-1. - 2. * k, 1.5 + 4. * k, off(vP - vec2(.30, -.36) * vAt.y * k, vAt.x * vAt.z, vAt.x))) * (1. - .45 * k)); }
  a *= (uNight > .5 ? .55 : .30) * (1. - vAt.w); if (a < .01) discard; gl_FragColor = vec4(uNight > .5 ? vec3(0.) : vec3(.035, .06, .13), a);
  #include <colorspace_fragment>
}` });
  const quad = () => { const g = new T.BufferGeometry(); g.setAttribute("position", new T.BufferAttribute(new Float32Array([-1, 0, -1, -1, 0, 1, 1, 0, 1, -1, 0, -1, 1, 0, 1, 1, 0, -1]), 3)); return g; };

  // ---- the ribbons ----
  const ribbon = (veil) => new T.ShaderMaterial({
    transparent: true, depthWrite: false, depthTest: !veil, side: T.DoubleSide, uniforms: { uRes, uPx, uNight, uVeil: { value: veil ? 0.35 : 1 } },
    vertexShader: `attribute vec3 dir; attribute vec4 info; attribute vec4 paint; attribute vec2 dash; uniform vec3 uRes; uniform float uPx; varying vec4 vPaint; varying vec4 vInfo; varying float vDash;
void main() {
  vec4 a = projectionMatrix * viewMatrix * vec4(position, 1.), b = projectionMatrix * viewMatrix * vec4(position + dir, 1.);
  vec2 d = (b.xy * a.w - a.xy * b.w) * uRes.xy; float l = length(d); d = l > 0. ? d / l : vec2(1., 0.);
  // info: side, width, how far on, both in pixels, and metres along the way.
  float small = clamp(dash.y / (uPx * 130.), dash.x < 0. ? .35 : .5, 1.);
  a.xy += (vec2(-d.y, d.x) * info.x * info.y * .5 + d * info.z) * small * 2. / uRes.xy * a.w;
  vPaint = paint; vInfo = info; vInfo.y *= small; vDash = dash.x; gl_Position = a;
}`,
    fragmentShader: `uniform float uPx; uniform float uVeil; uniform float uNight; varying vec4 vPaint; varying vec4 vInfo; varying float vDash;
void main() {
  vec3 hue = uNight > .5 ? mix(vPaint.rgb, vec3(1.), .28) * 1.1 : vPaint.rgb, c = hue, pale = uNight > .5 ? vec3(.02, .03, .06) : vec3(1.);
  if (vDash >= 0.) { float px = abs(vInfo.x) * vInfo.y * .5, edge = vInfo.y * .5 - max(1., vInfo.y * .22) * smoothstep(2., 4.5, vInfo.y), on = vDash < 1. ? step(fract(vInfo.w / (uPx * 22.)), vDash) : 1.; c = mix(pale, hue, on * (1. - smoothstep(edge - .6, edge + .4, px))); }
  else if (vDash < -1.5) c = pale;
  gl_FragColor = vec4(c, vPaint.a * uVeil);
  #include <colorspace_fragment>
}` });
  const over = ribbon(false), through = ribbon(true);
  const flat = (list) => { const g = new T.BufferGeometry(); for (const [k, size, data] of list) g.setAttribute(k, new T.BufferAttribute(data instanceof Float32Array ? data : new Float32Array(data), size)); return g; };
  const clear = (list) => { for (const m of list) { scene.remove(m); m.geometry.dispose(); if (m.dispose) m.dispose(); } list.length = 0; };
  let ribbons = [];
  function setArcs(list) {
    clear(ribbons);
    const slim = thin(list.length);
    for (const [chosen, material, orders] of [[false, over, [6]], [true, over, [8]]]) {
      const mine = list.filter((a) => Boolean(a.chosen) === chosen); if (!mine.length) continue;
      const n = mine.reduce((s, a) => s + (a.pts.length - 1) * 6 + 12, 0), pos = new Float32Array(n * 3), dir = new Float32Array(n * 3), info = new Float32Array(n * 4), paint = new Float32Array(n * 4), dash = new Float32Array(n * 2); let i = 0;
      const put = (p, d, side, wide, on, far, hue, dashed, long) => { pos.set([p.x, p.y, p.z], i * 3); dir.set(d, i * 3); info.set([side, wide, on, far], i * 4); paint.set(hue, i * 4); dash.set([dashed, long], i * 2); i++; };
      for (const a of mine) {
        const p = a.pts, wide = (a.built ? 8 : 6) * (small ? 0.8 : 1) * (chosen ? 1.3 : slim) * thick(a), hue = [...linear(parseInt(a.style.color.slice(1), 16)), a.strength], on = a.style.dash.length ? Math.max(0.35, a.style.dash[0] / (a.style.dash[0] + a.style.dash[1])) : 1;
        const way = p.map((_, k) => { const u = p[Math.max(0, k - 1)], v = p[Math.min(p.length - 1, k + 1)], d = Math.hypot(v.x - u.x, v.y - u.y, v.z - u.z) || 1; return [(v.x - u.x) / d, (v.y - u.y) / d, (v.z - u.z) / d]; });
        let far = 0;
        for (let k = 1; k < p.length; k++) { const u = p[k - 1], v = p[k], next = far + Math.hypot(v.x - u.x, v.y - u.y, v.z - u.z), A = (s) => put(u, way[k - 1], s, wide, 0, far, hue, on, a.long), B = (s) => put(v, way[k], s, wide, 0, next, hue, on, a.long); A(-1); A(1); B(1); A(-1); B(1); B(-1); far = next; }
        // An arrow's head where it ends, and at both ends of a bundle that runs both ways.
        const head = (e, d) => { const h = Math.min(wide, 7.5); for (const [w, back, tip, t] of [[h * 3 + 3, -h * 2, h * 1.5, -2], [h * 2.4, -h * 1.7, h * 0.8, -1]]) { put(e, d, -1, w, back, 0, hue, t, a.long); put(e, d, 1, w, back, 0, hue, t, a.long); put(e, d, 0, w, tip, 0, hue, t, a.long); } };
        head(p[p.length - 1], way[p.length - 1]); if (a.both) head(p[0], way[0].map((v) => -v));
      }
      const g = flat([["position", 3, pos.subarray(0, i * 3)], ["dir", 3, dir.subarray(0, i * 3)], ["info", 4, info.subarray(0, i * 4)], ["paint", 4, paint.subarray(0, i * 4)], ["dash", 2, dash.subarray(0, i * 2)]]);
      const add = (m, order) => { const o = new T.Mesh(g, m); o.renderOrder = order; o.frustumCulled = false; scene.add(o); ribbons.push(o); };
      if (chosen) add(through, 5); add(material, orders[0]);
    }
  }

  // ---- the model ----
  let town = null, items = [], plates = null, names = [], shades = null, fresh = true, dim = null, chosen = null, marks = [];
  const byForm = new Map();
  function setModel(model) {
    clear(names); if (plates) { scene.remove(plates); plates.geometry.dispose(); plates = null; }
    items = []; const boxes = [], f = frameAt(0, 0, 0), land = [];
    for (const p of model.providers) land.push({ node: null, p, poly: cornersOf(p), low: 0, top: liftOf(0), tint: linear(cloudOf(p.cloud).pale), hue: 0.42, line: 2 });
    for (const n of model.nodes.values()) {
      if (n.absent || n.kind === "empire") continue;
      if (n.poly) {
        const c = cloudOf(n.cloud), pale = linear(c.pale), white = [1, 1, 1], full = linear(c.color);
        // From the account in, a plate is whiter; a network is in its cloud's
        // colour again, so that networks are told from groups.
        const look = n.kind === "city" ? [mix(pale, white, 0.3), 1] : n.kind === "ward" ? [mix(pale, white, 0.72), 1] : n.kind === "network" ? [mix(pale, full, 0.16), 2] : n.kind === "district" ? [mix(pale, white, 0.5), 3] : [mix(pale, full, 0.09), 1];
        land.push({ node: n, p: n, poly: n.poly, low: liftOf(n.up - 1), top: liftOf(n.up), tint: look[0], line: look[1] });
      }
      if (n.at) {
        const form = formOf(n.kind), high = highOf(n), c = linear(cloudOf(n.cloud).color), look = lookOf(n), base = liftOf(n.up);
        items.push({ node: n, form, X: n.at.x * PLOT, Y: base, Z: n.at.y * PLOT, high, color: c, look, cell: cellOf(n) });
        const w = (WIDE / PLOT) * (SHAPES[form].grow || 1); boxes.push(boxAt(f, n.at.x - w / 2, n.at.y - w / 2, w, w, base + high, n));
      }
    }
    setPlates(land); setProviders(model);
    byForm.clear(); for (const it of items) { if (!byForm.has(it.form)) byForm.set(it.form, []); byForm.get(it.form).push(it); }
    for (const [form, list] of byForm) for (const fine of [true, false]) {
      const key = form + fine, had = meshes.get(key);
      if (!had || had.instanceMatrix.count < list.length || had.instanceMatrix.count > list.length * 4 + 64) { if (had) { scene.remove(had); had.geometry.dispose(); had.dispose(); } meshes.set(key, many(form, fine, Math.ceil(list.length * 1.25) + 8)); }
    }
    setShades();
    // How high the ground is somewhere: the top of the innermost plate.
    const spots = land.filter((l) => l.node).sort((a, b) => a.top - b.top), grid = new Map();
    for (const l of spots) for (let x = Math.floor(l.p.x); x <= l.p.x + l.p.w; x++) for (let y = Math.floor(l.p.y); y <= l.p.y + l.p.h; y++) grid.set(x * 65536 + y, l.top);
    town = { boxes, heights: heightsOf(boxes, { at: (x, y) => grid.get(Math.floor(x) * 65536 + Math.floor(y)) || 0 }) };
    fresh = true;
    return town;
  }
  function setPlates(land) {
    const pos = [], nor = [], body = [], rim = [], faint = [], R = 3.2;
    for (const l of land) {
      const { x, y, w, h } = l.p, X = x * PLOT, Z = y * PLOT, W = w * PLOT, H = h * PLOT, r = Math.min(l.node && l.node.at ? 2.4 : R, W / 4, H / 4), pts = [], start = pos.length / 3;
      for (const [cx, cz, from] of [[X + W - r, Z + H - r, 0], [X + r, Z + H - r, 1], [X + r, Z + r, 2], [X + W - r, Z + r, 3]]) for (let i = 0; i <= 3; i++) { const a = ((from + i / 3) * Math.PI) / 2; pts.push([cx + Math.cos(a) * r, cz + Math.sin(a) * r]); }
      const mx = X + W / 2, mz = Z + H / 2, put = (px, py, pz, n) => { pos.push(px, py, pz); nor.push(...n); body.push(...l.tint, l.line); rim.push(px - mx, pz - mz, W / 2, H / 2); faint.push(0); };
      for (let i = 0; i < pts.length; i++) {
        const p = pts[i], q = pts[(i + 1) % pts.length], up = [0, 1, 0], out = [(p[0] + q[0]) / 2 - mx, 0, (p[1] + q[1]) / 2 - mz];
        put(mx, l.top, mz, up); put(q[0], l.top, q[1], up); put(p[0], l.top, p[1], up);
        put(p[0], l.low, p[1], out); put(p[0], l.top, p[1], out); put(q[0], l.top, q[1], out); put(p[0], l.low, p[1], out); put(q[0], l.top, q[1], out); put(q[0], l.low, q[1], out);
      }
      l.from = start; l.to = pos.length / 3;
    }
    if (!pos.length) return;
    plates = new T.Mesh(flat([["position", 3, pos], ["normal", 3, nor], ["body", 4, body], ["rim", 4, rim], ["faint", 1, faint]]), ground); plates.frustumCulled = false; plates.land = land; scene.add(plates);
  }
  // A provider's name is written on the front of its own plate.
  const labels = new Map();
  function setProviders(model) {
    for (const p of model.providers) {
      const c = cloudOf(p.cloud);
      if (!labels.has(p.cloud)) {
        const k = Object.assign(document.createElement("canvas"), { width: 1024, height: 128 }), g = k.getContext("2d"); g.font = '800 92px ui-sans-serif, -apple-system, "Segoe UI", Roboto, Arial, sans-serif'; g.textBaseline = "middle"; g.fillStyle = "#fff"; g.fillText(c.name, 4, 68);
        const t = new T.CanvasTexture(k); t.anisotropy = 8; t.wide = Math.min(1, (g.measureText(c.name).width + 12) / 1024);
        labels.set(p.cloud, { t, m: new T.ShaderMaterial({ transparent: true, depthWrite: false, polygonOffset: true, polygonOffsetFactor: -2, polygonOffsetUnits: -2, uniforms: { uNight, uText: { value: t }, uInk: { value: new T.Color(c.deep) }, uPale: { value: new T.Color(c.pale) } }, vertexShader: "attribute vec2 at; varying vec2 vAt; void main() { vAt = at; gl_Position = projectionMatrix * viewMatrix * vec4(position, 1.); }", fragmentShader: "uniform sampler2D uText; uniform vec3 uInk; uniform vec3 uPale; uniform float uNight; varying vec2 vAt; void main() { float a = texture2D(uText, vAt).a; if (a < .02) discard; gl_FragColor = vec4(uNight > .5 ? uPale : uInk, a);\n#include <colorspace_fragment>\n}" }) });
      }
      const { t, m } = labels.get(p.cloud), h = 0.62, w = Math.min(p.w - 0.5, h * 8 * t.wide), x = p.x + 0.24, y = p.y + p.h - 0.7, up = liftOf(0) + 0.05, pos = [], at = [];
      for (const [u, v] of [[0, 0], [0, 1], [1, 1], [0, 0], [1, 1], [1, 0]]) { pos.push((x + u * w) * PLOT, up, (y + v * h) * PLOT); at.push(u * t.wide, 1 - v); }
      const o = new T.Mesh(flat([["position", 3, pos], ["at", 2, at]]), m); o.frustumCulled = false; o.renderOrder = 1; scene.add(o); names.push(o);
    }
  }
  function setShades() {
    if (shades) { scene.remove(shades); shades.geometry.dispose(); shades.dispose(); shades = null; }
    if (!items.length) return;
    const g = quad(), at = new Float32Array(items.length * 4); shades = new T.InstancedMesh(g, shadow, items.length);
    items.forEach((it, i) => { const s = SHAPES[it.form], roundish = s.edge.length > 8 ? 1 : s.edge.length === 6 ? 0.8 : 0.2; at.set([(WIDE / 2) * (s.grow || 1), it.high, roundish, 0], i * 4); put(shades, i, it, 1, it.Y + 0.12); });
    shades.at = new T.InstancedBufferAttribute(at, 4); g.setAttribute("at", shades.at); shades.frustumCulled = false; shades.renderOrder = 2; scene.add(shades);
  }
  const put = (m, i, it, high, y = it.Y) => { const a = m.instanceMatrix.array, o = i * 16; a[o] = 1; a[o + 5] = high; a[o + 10] = 1; a[o + 12] = it.X; a[o + 13] = y; a[o + 14] = it.Z; a[o + 15] = 1; };

  // look says who is asked about. The others go pale, and nobody goes away.
  function look(bright, sel) {
    dim = bright; chosen = sel || null; fresh = true;
    if (plates) { const a = plates.geometry.attributes.faint; for (const l of plates.land) a.array.fill(bright && l.node && !bright(l.node) ? 0.55 : bright && !l.node ? 0.25 : 0, l.from, l.to); a.needsUpdate = true; }
    if (shades) { items.forEach((it, i) => { shades.at.array[i * 4 + 3] = bright && !bright(it.node) ? 0.7 : it.look.state === 4 ? 0.6 : 0; }); shades.at.needsUpdate = true; }
  }

  // ---- the ring round what is chosen ----
  const ringed = new T.MeshBasicMaterial({ vertexColors: true, side: T.DoubleSide, transparent: true, depthWrite: false, polygonOffset: true, polygonOffsetFactor: -3, polygonOffsetUnits: -3 });
  function setMark(n, scale) {
    clear(marks); if (!n || n.absent || !(n.at || n.poly)) return;
    const px = PLOT / (PLOTS * scale), b = n.at ? { x: n.at.x - 0.42, y: n.at.y - 0.42, w: 0.84, h: 0.84 } : n, y = liftOf(n.up || 0) + 0.3, pos = [], col = [];
    for (const [out, wide, hex] of [[Math.max(1.4, 4.5 * px), Math.max(2.2, 6.5 * px), 0x111827], [Math.max(1, 3.5 * px), Math.max(1.4, 4 * px), 0xfacc15]]) {
      const X = b.x * PLOT - out, Z = b.y * PLOT - out, W = b.w * PLOT + 2 * out, H = b.h * PLOT + 2 * out, c = linear(hex);
      for (const [x, z, w, h] of [[X, Z, W, wide], [X, Z + H - wide, W, wide], [X, Z, wide, H], [X + W - wide, Z, wide, H]]) for (const [u, v] of [[0, 0], [0, 1], [1, 1], [0, 0], [1, 1], [1, 0]]) { pos.push(x + u * w, y + 0.15, z + v * h); col.push(...c); }
    }
    const o = new T.Mesh(flat([["position", 3, pos], ["color", 3, col]]), ringed); o.renderOrder = 3; o.frustumCulled = false; scene.add(o); marks.push(o);
  }

  // ---- what moves: calls, and a function that runs ----
  const ball = new T.SphereGeometry(1, 16, 12), dots = new T.InstancedMesh(ball, new T.MeshBasicMaterial({ color: 0xffffff }), 160); dots.frustumCulled = false; dots.count = 0; dots.renderOrder = 9; scene.add(dots);
  const paint = new T.InstancedBufferAttribute(new Float32Array(160 * 3), 3); dots.instanceColor = paint;
  let riders = [], races = [];
  function alive(_, cam) {
    let n = 0; const px = cam ? cam.dist / 900 : 1;
    const dot = (x, y, z, r, hex) => { if (n >= 160) return; const a = dots.instanceMatrix.array, o = n * 16; a.fill(0, o, o + 16); a[o] = a[o + 5] = a[o + 10] = r; a[o + 12] = x; a[o + 13] = y; a[o + 14] = z; a[o + 15] = 1; paint.array.set(linear(hex), n * 3); n++; };
    for (const r of riders) { const g = unproject(r.x, r.y); dot(g.x * PLOT, 40, g.y * PLOT, Math.max(2.5, 4.5 * px), r.failed ? 0xb3261e : r.delivery ? 0x2f7d5b : r.read ? 0x1f5c99 : 0x4338ca); }
    if (races.length && town) for (const r of races) { const it = items.find((x) => x.node.key === r.key); if (!it) continue; const a = Math.atan2(r.z, r.x); for (let i = 0; i < 5; i++) dot(it.X + Math.cos(a - i * 0.3) * 12, it.Y + it.high + 5, it.Z + Math.sin(a - i * 0.3) * 12, 1.9 - i * 0.3, 0xf59e0b); }
    dots.count = n; dots.instanceMatrix.needsUpdate = paint.needsUpdate = n > 0;
  }

  // ---- the picture ----
  // sort settles which blocks are drawn, and which of them finely. From far off
  // all are drawn plainly, and then nothing is sent to the card again.
  let seen = "";
  function sort(cam) {
    const pitch = PLOTS * cam.nowScale, plain = pitch < NEAR_PX * 0.8, v = cam.view, id = plain ? "plain" : [cam.eye.x, cam.eye.y, cam.eye.z, cam.look.x, cam.look.z, cam.shift, cam.lift, v.width, v.height, cam.turned].join();
    if (id === seen && !fresh) return;
    seen = id; fresh = false;
    for (const m of meshes.values()) m.count = 0;
    for (const [form, list] of byForm) {
      const near = meshes.get(form + true), far = meshes.get(form + false); let a = 0, b = 0;
      for (const it of list) {
        let fine = false;
        if (!plain) {
          const p = cam.see(it.X, it.Y + it.high / 2, it.Z), r = 40 * cam.scaleAt(p.depth) + it.high * 3;
          if (p.behind || p.x < -r - 40 || p.x > v.width + r + 40 || p.y < -r - 40 || p.y > v.height + r + 40) continue;
          fine = PLOTS * cam.scaleAt(p.depth) >= NEAR_PX;
        }
        const m = fine ? near : far, i = fine ? a++ : b++, off = dim && !dim(it.node) ? 0.72 : 0;
        put(m, i, it, it.high);
        const c = m.body.array, h = m.how.array, k = i * 4; c[k] = it.color[0]; c[k + 1] = it.color[1]; c[k + 2] = it.color[2]; c[k + 3] = it.cell;
        h[k] = it.look.state; h[k + 1] = it.look.real; h[k + 2] = off; h[k + 3] = chosen === it.node ? 1 : 0;
      }
      for (const [m, n] of [[near, a], [far, b]]) { m.count = n; m.visible = n > 0; if (n) { m.instanceMatrix.needsUpdate = m.body.needsUpdate = m.how.needsUpdate = true; } }
    }
  }
  function draw(cam) {
    if (lost || !town) return;
    const { eye: e, view, dist } = cam, { F, R, U } = cam.basis;
    camera.fov = (cam.fov * 180) / Math.PI; camera.aspect = view.width / view.height; camera.near = Math.max(8, dist * 0.12); camera.far = dist * 8 + 4000;
    camera.position.set(e.x, e.y, e.z);
    // From its own three axes: looking straight down there is no "up" to ask for.
    camera.matrixAutoUpdate = false; camera.matrix.set(R.x, U.x, -F.x, e.x, 0, U.y, -F.y, e.y, R.z, U.z, -F.z, e.z, 0, 0, 0, 1);
    camera.updateProjectionMatrix();
    camera.projectionMatrix.elements[8] = (-2 * cam.shift) / view.width; camera.projectionMatrix.elements[9] = (2 * cam.lift) / view.height; camera.projectionMatrixInverse.copy(camera.projectionMatrix).invert();
    camera.matrixWorldNeedsUpdate = true; camera.updateMatrixWorld(true);
    uTurn.value = cam.turned; uRes.value.set(view.width, view.height, 0); uPx.value = PLOT / (PLOTS * cam.nowScale);
    sort(cam);
    renderer.info.reset(); renderer.render(scene, camera);
  }

  const api = {
    canvas, setModel, setArcs, setMark, look, alive, draw, onRestored: null,
    // Nothing here moves but what the page itself moves.
    quiet: true,
    riders: (list) => { riders = list; }, races: (list) => { races = list; }, queues: () => {},
    night(on) { const v = Number(Boolean(on)); if (uNight.value === v) return; uNight.value = v; uSky.value.set(on ? NIGHT.sky : DAY.sky); },
    town: () => town,
    pick(cam, sx, sy) {
      if (!town) return null;
      const d = cam.ray(sx, sy); let best = null, near = Infinity;
      for (const b of town.boxes) { const far = hitBox(cam.eye, d, b); if (far < near) { near = far; best = b.node; } }
      return best;
    },
    renderer: () => "webgl (three.js)",
    cost: () => ({ calls: renderer.info.render.calls, triangles: renderer.info.render.triangles }),
    finish: () => { const g = renderer.getContext(); g.readPixels(0, 0, 1, 1, g.RGBA, g.UNSIGNED_BYTE, new Uint8Array(4)); },
    full: () => Math.min(small ? 1.75 : 2, window.devicePixelRatio || 1),
    sharp(ratio) { if (renderer.getPixelRatio() !== ratio) renderer.setPixelRatio(ratio); },
    resize(w, h) { renderer.setPixelRatio(api.full()); renderer.setSize(Math.max(1, w), Math.max(1, h)); fresh = true; },
  };
  return api;
}

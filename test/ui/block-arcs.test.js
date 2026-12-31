// Where the connections of the Blocks view fly. Which there are is the same for
// every view (map-links.js), and here none is lost, made up or hidden.

import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { buildModel } from "../../internal/ui/static/map-model.js";
import { buildLinks } from "../../internal/ui/static/map-links.js";
import { layoutBlocks } from "../../internal/ui/static/block-layout.js";
import { arcsOf, footing, subgroupOf } from "../../internal/ui/static/block-arcs.js";

const list = JSON.parse(readFileSync(new URL("../../internal/ui/static/fixture.json", import.meta.url))).resources, by = new Map(list.map((r) => [r.id.toLowerCase(), r]));
const model = layoutBlocks(buildModel(by)), links = buildLinks(model), arcs = arcsOf(model, links, () => 0);

test("there is a ribbon for every connection the server's words give, and no other", () => {
  const want = links.edges.filter((e) => !e.containment && e.from !== e.to && [e.from, e.to].every((k) => model.nodes.get(k) && !model.nodes.get(k).absent));
  assert.ok(want.length > 20, "only " + want.length);
  assert.equal(arcs.length, want.length); assert.deepEqual(new Set(arcs.map((a) => a.e)), new Set(want));
  for (const a of arcs) assert.ok(a.e.from && a.e.to && a.text.startsWith(a.e.kind));
});

test("a ribbon leaves the one, comes down on the other, and is above both between", () => {
  for (const a of arcs) {
    const [s, t] = [a.e.from, a.e.to].map((k) => footing(model.nodes.get(k))), p = a.pts[0], q = a.pts[a.pts.length - 1], mid = a.pts[a.pts.length >> 1];
    for (const [x, y] of [[p, s], [q, t]]) assert.ok(Math.hypot(x.x - y.x, x.y - y.y, x.z - y.z) < 1, a.text);
    assert.ok(mid.y > Math.min(p.y, q.y), a.text);
  }
});

test("from straight above a ribbon is bent, and two between the same two are apart", () => {
  for (const a of arcs) { const p = a.pts[0], q = a.pts[a.pts.length - 1], m = a.pts[a.pts.length >> 1], d = Math.hypot(q.x - p.x, q.z - p.z); if (d > 1) assert.ok(Math.abs((q.x - p.x) * (m.z - p.z) - (q.z - p.z) * (m.x - p.x)) / d > d * 0.02, a.text + " is straight"); }
  const [a] = arcs, twice = arcsOf(model, { edges: [a.e, { ...a.e, kind: "again" }, { ...a.e, from: a.e.to, to: a.e.from }] }, () => 0), mids = twice.map((x) => x.pts[x.pts.length >> 1]);
  for (let i = 0; i < 3; i++) for (let j = i + 1; j < 3; j++) assert.ok(Math.hypot(mids[i].x - mids[j].x, mids[i].z - mids[j].z) > 1, `${i} and ${j} are one`);
});

test("from far off they are put together by network or by group", () => {
  for (const n of model.nodes.values()) if (n.at) assert.ok(["network", "ward", "city"].includes(subgroupOf(n).kind), n.name);
});

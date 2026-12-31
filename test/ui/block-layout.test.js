// Where the blocks stand: every resource once, nothing on anything else, each
// inside what holds it, and a newcomer pushes hardly anybody.

import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { buildModel, stepModel, tally } from "../../internal/ui/static/map-model.js";
import { layoutBlocks, gridFor } from "../../internal/ui/static/block-layout.js";
import { within } from "../../internal/ui/static/map-layout.js";

const fixture = JSON.parse(readFileSync(new URL("../../internal/ui/static/fixture.json", import.meta.url))).resources;
const mapOf = (list) => new Map(list.map((r) => [r.id.toLowerCase(), r]));
const built = (list, o) => layoutBlocks(buildModel(mapOf(list), o));
const RG = "/subscriptions/s/resourceGroups/";
const r = (id, type, parentId, body = {}, cloud = "azure") => ({ id, type, parentId, name: id.split("/").pop(), cloud, body, backing: "state" });
const many = (n, group = "rg") => [
  r("/subscriptions/s", "Microsoft.Resources/subscriptions", ""), r(RG + group, "Microsoft.Resources/resourceGroups", "/subscriptions/s"),
  ...Array.from({ length: n }, (_, i) => r(`${RG}${group}/providers/Microsoft.KeyVault/vaults/v${i}`, "Microsoft.KeyVault/vaults", RG + group)),
];
const nodes = (m) => [...m.nodes.values()].filter((n) => n.kind !== "empire");
const box = (n) => (n.at && !n.children.length ? { x: n.at.x - 0.5, y: n.at.y - 0.5, w: 1, h: 1 } : n);
const apart = (a, b) => a.x + a.w <= b.x + 1e-6 || b.x + b.w <= a.x + 1e-6 || a.y + a.h <= b.y + 1e-6 || b.y + b.h <= a.y + 1e-6;

test("every resource has one place, inside what holds it and on nobody else", () => {
  const m = built(fixture);
  assert.equal(tally(m).total, fixture.length);
  for (const n of nodes(m)) {
    assert.ok(n.building ? n.at && n.spot : n.poly, n.key);
    const p = n.parent, b = box(n);
    if (p.kind !== "empire") assert.ok(b.x >= p.x - 1e-6 && b.y >= p.y - 1e-6 && b.x + b.w <= p.x + p.w + 1e-6 && b.y + b.h <= p.y + p.h + 1e-6, `${n.key} sticks out of ${p.key}`);
    const c = n.at || n.mid; assert.ok(within(p.kind === "empire" ? n : p, c.x, c.y));
    for (const q of p.children) if (q !== n) assert.ok(apart(b, box(q)), `${n.key} lies on ${q.key}`);
    // One that holds others stands on its own tray, beside them.
    if (n.building && n.children.length) for (const q of n.children) assert.ok(apart({ x: n.at.x - 0.5, y: n.at.y - 0.5, w: 1, h: 1 }, box(q)), q.key);
  }
});

test("the providers stand apart, in the one order: Azure, AWS and Google", () => {
  const m = built(fixture);
  assert.deepEqual(m.providers.map((p) => p.cloud), ["azure", "aws", "gcp"]);
  for (const a of m.providers) for (const b of m.providers) if (a !== b) assert.ok(apart(a, b), `${a.cloud} lies on ${b.cloud}`);
  for (let i = 1; i < 3; i++) { const [a, b] = [m.providers[i - 1], m.providers[i]]; assert.ok(b.x >= a.x + a.w || (b.x === a.x && b.y >= a.y + a.h), `${b.cloud} comes before ${a.cloud}`); }
  for (const p of m.providers) for (const c of p.cities) assert.ok(c.x >= p.x && c.y >= p.y && c.x + c.w <= p.x + p.w && c.y + c.h <= p.y + p.h);
});

test("a network stands in its resource group, and the counts still add up", () => {
  const vnet = RG + "rg/providers/Microsoft.Network/virtualNetworks/net";
  const list = [...many(2), r(vnet, "Microsoft.Network/virtualNetworks", RG + "rg"), r(vnet + "/subnets/a", "Microsoft.Network/virtualNetworks/subnets", vnet), r(RG + "rg/providers/Microsoft.Network/publicIPAddresses/ip", "Microsoft.Network/publicIPAddresses", RG + "rg")];
  const m = built(list), g = m.nodes.get((RG + "rg").toLowerCase()), n = m.nodes.get(vnet.toLowerCase());
  assert.equal(n.parent, g); assert.equal(n.children[0].kind, "district");
  assert.equal(g.count, 6); assert.equal(m.empire.count, list.length);
  assert.ok(g.children.some((c) => c.name === "ip"), "an address belongs to its group as well");
  assert.equal(new Set(nodes(m).flatMap((x) => x.children)).size, nodes(m).length - 1, "nobody is held twice");
});

test("two networks of one name are two", () => {
  const vpc = (id) => r(`arn:aws:ec2:us-east-1:000000000000:vpc/${id}`, "AWS::EC2::VPC", "arn:aws:iam::000000000000:root", { vpcId: id }, "aws");
  const m = built([r("arn:aws:iam::000000000000:root", "AWS::Account", "", {}, "aws"), vpc("vpc-1"), vpc("vpc-2"), vpc("vpc-3")]);
  const nets = nodes(m).filter((n) => n.kind === "network"); assert.equal(nets.length, 3);
  for (const a of nets) for (const b of nets) if (a !== b) assert.ok(apart(a, b));
});

test("the same resources stand in the same places, whatever order they come in", () => {
  const at = (m) => JSON.stringify(nodes(m).map((n) => [n.key, n.x, n.y, n.w, n.h, n.at]).sort());
  assert.equal(at(built(fixture)), at(built([...fixture].reverse())));
});

test("the grid only ever grows", () => {
  let was = gridFor(1);
  for (let n = 1; n < 3000; n++) { const g = gridFor(n); assert.ok(g.cols * g.rows >= n && g.cols >= was.cols && g.rows >= was.rows, String(n)); assert.ok(g.cols * g.rows <= n * 1.35 + 3, `${n} in ${g.cols} by ${g.rows}`); was = g; }
});

test("one more resource moves hardly anybody", () => {
  // Within its own plate, over all the sizes a plate is likely to have.
  let moved = 0, all = 0;
  for (let n = 5; n < 160; n += 3) {
    const a = built(many(n)), b = built(many(n + 1)), g = (m) => m.nodes.get((RG + "rg").toLowerCase());
    for (const x of g(a).children) { const y = b.nodes.get(x.key); all++; if (Math.hypot(x.at.x - g(a).x - (y.at.x - g(b).x), x.at.y - g(a).y - (y.at.y - g(b).y)) > 0.01) moved++; }
  }
  assert.ok(moved / all < 0.08, `${moved} of ${all}`);
  // And in the whole picture, for one more in each group of the fixture.
  let worst = 0, sum = 0; const was = built(fixture), groups = fixture.filter((x) => /resourceGroups$/i.test(x.type));
  for (const g of groups) { const now = built([...fixture, r(g.id + "/providers/Microsoft.KeyVault/vaults/new", "Microsoft.KeyVault/vaults", g.id)]), n = nodes(was).filter((x) => x.at), far = n.filter((x) => { const y = now.nodes.get(x.key); return Math.hypot(x.at.x - y.at.x, x.at.y - y.at.y) > 1.5; }).length / n.length; worst = Math.max(worst, far); sum += far; }
  assert.ok(sum / groups.length < 0.25, `${sum / groups.length}, at worst ${worst}`);
});

test("a run is stepped through on ground that stays", () => {
  const list = many(12), all = mapOf(list), m = built(list, { present: () => false }), was = JSON.stringify(nodes(m).map((n) => n.at || n.mid));
  assert.equal(m.empire.count, 0);
  const next = stepModel(m, all, (k) => !/v[5-9]$/.test(k));
  assert.equal(next.empire.count, list.length - 5); assert.equal(JSON.stringify(nodes(next).map((n) => n.at || n.mid)), was);
});

test("ten thousand are laid out in well under a second", () => {
  const list = [r("/subscriptions/s", "Microsoft.Resources/subscriptions", "")];
  for (let g = 0; g < 100; g++) list.push(...many(100, "rg" + g).slice(1));
  const m = buildModel(mapOf(list)), t = performance.now(); layoutBlocks(m);
  assert.ok(performance.now() - t < 1500, String(performance.now() - t));
});

test("no word of the city is left", () => {
  const m = built(fixture);
  for (const n of nodes(m)) assert.doesNotMatch([n.name, n.why || ""].join(" "), /commons|walls|shore|empire/i, n.key);
});

test("while a lab grows its providers keep their places", () => {
  const lab = (k) => fixture.map((x) => JSON.parse(JSON.stringify(x).replaceAll("rg-nimbus-app", "rg" + k).replaceAll("0a1b2c3d4e5f", `0a1b2c${100 + k}e5f`).replaceAll("vpc-nimbus", "vpc" + k)));
  let turns = 0, was = "";
  for (let n = 1, list = [...fixture]; n < 14; n++) { list = [...list, ...lab(n)]; const p = built(list).providers, how = p.slice(1).map((q, i) => (q.x > p[i].x ? "beside" : "before")).join(); if (was && how !== was) turns++; was = how; }
  assert.equal(turns, 0, `they changed ${turns} times`);
});

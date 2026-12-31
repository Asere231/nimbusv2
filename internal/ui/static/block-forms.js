// What a block looks like: its shape and height by kind, its colours, and the
// symbol on its top. Pure; block-scene.js draws the shapes and block-symbols.js
// has the symbols.
//
// A shape says what sort of thing it is, and is the same in every cloud. A
// height says nothing but that, except where a field names the size of a machine.

import { KINDS, groupOf } from "./map-kinds.js";
import { scaleOf } from "./map-scale.js";
import { tierOf } from "./types.js";

// How wide a block is, in metres of a plot's 24.
export const WIDE = 15.5;

// The shapes, and how high each is in metres.
//   tower  what runs           box    a service with a front      cube   small parts
//   drum   data that is kept   stack  databases and shares        hex    messaging
//   slab   network             gate   ways in and out             prism  identity
export const FORMS = {
  tower: { high: 23, word: "a tower: a machine, or what runs containers" },
  box: { high: 14, word: "a box: a service or an app" },
  cube: { high: 9, word: "a low cube: a part or a setting of something" },
  hex: { high: 12, word: "a six-sided block: messages and events" },
  drum: { high: 13, word: "a cylinder: storage" },
  stack: { high: 18, word: "a cylinder in rings: a database, a cache or a disk" },
  slab: { high: 5, word: "a flat slab: network parts and rules" },
  gate: { high: 11, word: "a stepped block: a way in or out, such as a gateway or a load balancer" },
  prism: { high: 12, word: "a tapered block: identity, keys and permissions" },
};
const OF = {
  tower: "house insula monastery dormitory shipyard racecourse",
  box: "workshop embolos automaton basin dromon refectory choir petitions kiln library hospital treasury lodge",
  cube: "gates victor factions stable annex firewatch voyage hull cell metochion diakonia clerk notary annona building inn",
  hex: "logothesion dromos station steps aqueduct outlet signalfire latins watchtower vigla",
  drum: "granary bay iconshop horologion",
  stack: "register genikon chartophylakion nymphaeum cistern pithos",
  slab: "guard milion milestone notitia porch passage bridge skala causeway ally",
  gate: "fortress chalke gatehouse customs market tetrapylon lighthouse harbour forum porter",
  prism: "boulloterion seal mint vestiarion kletorologion barbaroi chrysobull eparch chain palace",
};
const FORM_OF = new Map(Object.entries(OF).flatMap(([form, kinds]) => kinds.split(" ").map((k) => [k, form])));
export const formOf = (kind) => FORM_OF.get(kind) || "cube";

// A machine whose size is in a field is lower or higher than a usual one.
const SIZED = [0.75, 1, 1.25, 1.5];
export const highOf = (n) => { const s = n.r && formOf(n.kind) === "tower" ? scaleOf(n.r).size : null; return FORMS[formOf(n.kind)].high * (s === null || s === undefined ? 1 : SIZED[s]); };

// Plates are stairs: each lies this much over the one it is on, in metres.
export const STEP = 1.5;
export const liftOf = (up) => (up + 1) * STEP;
// topOf is the top of a block over the ground.
export const topOf = (n) => (n.at ? liftOf(n.up) + highOf(n) : liftOf(n.up || 0));

// ---- colours ---------------------------------------------------------------
export const CLOUDS = {
  azure: { name: "Azure", tag: "AZURE", color: 0x1b74d8, deep: 0x0d3f7d, pale: 0xdbe9fb },
  aws: { name: "AWS", tag: "AWS", color: 0xee8a1d, deep: 0x7a3f04, pale: 0xfdecd6 },
  gcp: { name: "Google Cloud", tag: "GCP", color: 0x1f9d57, deep: 0x0d5530, pale: 0xdaf1e3 },
};
export const cloudOf = (cloud) => CLOUDS[cloud] || { name: cloud || "Other", tag: String(cloud || "").toUpperCase().slice(0, 5), color: 0x6b7280, deep: 0x374151, pale: 0xe8eaee };
export const css = (hex) => "#" + hex.toString(16).padStart(6, "0");

// The symbol is in the colour of what the thing is for.
export const INKS = { compute: "#4338ca", data: "#0f766e", network: "#0369a1", messaging: "#a21caf", identity: "#b45309", watch: "#475569", other: "#475569" };
export const inkOf = (kind) => INKS[groupOf(kind)] || INKS.other;

// lookOf is how the state of a resource shows on its block.
export const LOOK = { ok: 0, creating: 1, failed: 2, stopped: 3, planned: 4, deleting: 5 };
export const lookOf = (n) => ({ state: n.r && n.r.ghost ? LOOK.planned : LOOK[n.status && n.status.state] || 0, real: n.r && !n.r.ghost && tierOf(n.r) === "real" ? 1 : 0 });

export const everyKind = () => Object.keys(KINDS);

// ---- words -----------------------------------------------------------------
const ROOTS = { azure: "subscription", aws: "account", gcp: "project" };
// plainWord is what a thing is, without the city's names.
export function plainWord(n) {
  if (n.building) return (KINDS[n.kind] || KINDS.building).english;
  if (n.kind === "city") return ROOTS[n.cloud] || "account";
  if (n.kind === "ward") return n.r ? "resource group" : "group";
  return { network: "network", district: "subnet", empire: "all clouds" }[n.kind] || n.kind;
}

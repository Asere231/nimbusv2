// The 2D map places everything by the layout it shares with 3D, and so what
// test/ui/map-order.test.js holds is true of it too: one more Service Bus
// namespace moves less than 30% of its quarter. With a layout of its own it
// was 73% until 2026-12-26.
import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync, readdirSync } from "node:fs";

const page = new URL("../../internal/ui/static/", import.meta.url);
test("the 2D map has no layout of its own", () => {
  const view = readFileSync(new URL("view-flat.js", page), "utf8");
  assert.match(view, /import \* as layout from "\.\/map-layout\.js";/); assert.match(view, /layout: layout\.layoutWorld,/);
  assert.deepEqual(readdirSync(page).filter((f) => /^flat-.*layout/.test(f)), []);
});

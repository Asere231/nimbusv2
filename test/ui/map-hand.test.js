// A mouse wheel and a trackpad on the map.
import { test } from "node:test";
import assert from "node:assert/strict";
import { wheelMove, pinches, maskOf, strayKey } from "../../internal/ui/static/map-hand.js";

const near = (a, b, by = 1e-9) => assert.ok(Math.abs(a - b) < by, `${a} is not ${b}`);

test("a mouse wheel zooms as it always did", () => {
  near(wheelMove({ deltaY: -100 }).zoom, Math.exp(0.16));
  near(wheelMove({ deltaY: 3, deltaMode: 1 }).zoom, Math.exp(-0.15));
  near(wheelMove({ deltaY: -120, ctrlKey: true }).zoom, Math.exp(0.192), 1e-9);
  assert.equal(wheelMove({ deltaY: -100 }).pan, undefined);
});

test("a pinch zooms the map as far as the fingers spread", () => {
  // A pinch to twice the size, in twenty steps, the way Chrome reports it.
  let zoom = 1;
  for (let i = 0; i < 20; i++) zoom *= wheelMove({ deltaY: (-100 * Math.log(2)) / 20, ctrlKey: true }).zoom;
  near(zoom, 2);
});

test("two fingers sideways move the map, and a little drift while zooming does not", () => {
  assert.deepEqual(wheelMove({ deltaX: 30, deltaY: 4 }), { pan: -30 });
  assert.deepEqual(wheelMove({ deltaX: -2, deltaMode: 1 }), { pan: 32 });
  assert.equal(wheelMove({ deltaX: 4, deltaY: 30 }).pan, undefined);
});

const gesture = (type, scale) => Object.assign(new Event(type, { cancelable: true }), { scale });
test("Safari's pinch zooms by what each event adds, and never the page", () => {
  const el = new EventTarget();
  let zoom = 1, touching = false;
  pinches(el, () => touching, (_, by) => { zoom *= by; });
  const send = (...all) => all.map(([type, scale]) => { const ev = gesture(type, scale); el.dispatchEvent(ev); return ev.defaultPrevented; });
  assert.deepEqual(send(["gesturestart", 1], ["gesturechange", 1.5], ["gesturechange", 2], ["gestureend", 2]), [true, true, true, true]);
  near(zoom, 2);
  send(["gesturestart", 1], ["gesturechange", 0.5], ["gestureend", 0.5]);
  near(zoom, 1);
  // An iPhone reports the same fingers as touches, which the map follows.
  touching = true;
  assert.deepEqual(send(["gesturestart", 1], ["gesturechange", 3]), [true, true]);
  near(zoom, 1);
});

test("a click belongs to what is painted under it, and not to the empty part of a picture", () => {
  const w = 10, h = 9, data = new Uint8ClampedArray(w * h * 4); data[(5 * w + 6) * 4 + 3] = 255; data[(0 * w + 0) * 4 + 3] = 40; // a shadow is nothing
  const over = maskOf(data, w, h);
  assert.ok(over(6, 5) && over(4, 4) && over(7, 7), "within four pixels"); assert.ok(!over(3, 5) && !over(6, 3) && !over(8, 5) && !over(0, 0));
  assert.ok(!over(-1, 5) && !over(10, 5) && !over(6, 9) && !over(6, -1), "outside the picture");
});

// On Windows, 2026-12-31: X did nothing on a page just opened, and 0 nothing
// after a click on a button beside the map, though "Reset view (0)" is one.
test("a key of the camera counts with nothing in focus, or a button of the bars", () => {
  const body = { tagName: "BODY", closest: () => null }, inside = (tagName, bar) => ({ tagName, closest: (s) => (s.split(", ").includes(bar) ? {} : null) });
  for (const key of ["x", "X", "0", "+", "-", "q", "n"]) {
    assert.ok(strayKey({ key, target: body }), key);
    assert.ok(strayKey({ key, target: inside("BUTTON", ".map-tools") }), key);
    assert.ok(strayKey({ key, target: inside("BUTTON", ".top") }), key);
    // The buttons of the views and of the panels: Blocks is clicked, and then X.
    assert.ok(strayKey({ key, target: inside("BUTTON", ".canvas-toolbar") }), key);
  }
  // A button is pressed with these, a panel is scrolled, the focus goes on.
  for (const key of [" ", "Enter", "Tab", "Escape", "ArrowDown", "PageUp"]) for (const target of [body, inside("BUTTON", ".map-tools")]) assert.ok(!strayKey({ key, target }), key);
  // Chrome sends a keydown with no key when a suggestion is chosen in a field.
  for (const target of [body, inside("INPUT", ".top")]) assert.ok(!strayKey({ target }));
  // Whoever writes is writing, and a panel's own buttons are the panel's. The map has its own keys.
  for (const target of [inside("INPUT", ".top"), inside("SELECT", ".top"), inside("BUTTON", ".side"), { tagName: "CANVAS", closest: () => null }]) assert.ok(!strayKey({ key: "x", target }), target.tagName);
});

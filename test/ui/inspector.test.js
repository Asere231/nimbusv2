import { test } from "node:test";
import assert from "node:assert/strict";
import { runsAs } from "../../internal/ui/static/types.js";

test("the inspector says what an instance runs as, where it was asked to be a machine", () => {
  assert.equal(runsAs({ body: {} }), "");
  assert.equal(runsAs({}), "");
  assert.equal(runsAs({ body: { nimbusMachine: { kind: "virtual machine", system: "ubuntu-24.04" } } }), "a virtual machine, ubuntu-24.04");
  assert.equal(runsAs({ body: { nimbusMachine: { kind: "container", note: "not the virtual machine that was asked for: no KVM" } } }),
    "a container, not the virtual machine that was asked for: no KVM");
});

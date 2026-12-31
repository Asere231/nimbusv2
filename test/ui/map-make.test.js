// test/map-live/make.mjs makes hundreds of resources. What matters most of it
// is where it does NOT: in a lab that holds something, or on another machine.
// That it makes one of every type is tried in CI, against a real server.
import { test } from "node:test";
import assert from "node:assert/strict";
import { createServer } from "node:http";
import { execFile } from "node:child_process";
import { fileURLToPath } from "node:url";
import { inflateRawSync, crc32 } from "node:zlib";
import { absent, isEmpty, onThisMachine, zip } from "../map-live/make/lib.mjs";

const make = (...args) => new Promise((ok) => execFile(process.execPath, [fileURLToPath(new URL("../map-live/make.mjs", import.meta.url)), ...args], { timeout: 20000 }, (err, out, said) => ok({ code: err ? err.code : 0, said: out + said })));
// served stands in for a Nimbus, and writes down whatever would change it.
async function served(resources, fn, clouds = null) {
  let url = ""; const writes = [], s = createServer((q, r) => { if (q.method !== "GET") writes.push(`${q.method} ${q.url}`); r.end(JSON.stringify(q.url === "/api/info" ? { clouds: clouds || { azure: url, aws: url, gcp: url } } : resources)); });
  await new Promise((r) => s.listen(0, "127.0.0.1", r)); url = `http://127.0.0.1:${s.address().port}`;
  try { return await fn(url, writes); } finally { s.closeAllConnections(); s.close(); }
}

test("a Nimbus that holds something is left alone", async () => {
  await served([{ type: "AWS::Account" }, { type: "AWS::S3::Bucket", name: "mine" }], async (url, writes) => {
    const r = await make("--url=" + url);
    assert.equal(r.code, 1); assert.match(r.said, /2 resources in it already/); assert.deepEqual(writes, []);
  });
});

test("a Nimbus without all three clouds is left alone, and told which", async () => {
  await served([], async (url, writes) => {
    const r = await make("--url=" + url);
    assert.equal(r.code, 1); assert.match(r.said, /no aws and no gcp/); assert.deepEqual(writes, []);
  }, { azure: "https://localhost:1" });
});

test("another machine is refused before anything is sent", async () => {
  for (const url of ["http://nimbus.example.com:4700", "http://192.168.1.9:4700", "http://localhost.example.com", "nonsense"]) assert.equal(onThisMachine(url), false, url);
  for (const url of ["http://localhost:4700", "http://127.0.0.1:1", "http://[::1]:4700"]) assert.equal(onThisMachine(url), true, url);
  const r = await make("--url=http://nimbus.example.com:4700"); assert.equal(r.code, 1); assert.match(r.said, /not on this machine/);
});

test("the account, the project and the subscription are there from the start", () => {
  const roots = ["AWS::Account", "Microsoft.Resources/subscriptions", "cloudresourcemanager.googleapis.com/Project"].map((type) => ({ type }));
  assert.ok(isEmpty(roots)); assert.ok(isEmpty([]));
  assert.ok(!isEmpty([...roots, { type: "Microsoft.Resources/resourceGroups" }]));
});

test("a type of the mapping that nothing was made of is named", () => {
  assert.deepEqual(absent(new Map([["aws::s3::bucket", "a"], ["aws::sqs::queue", "b"]]), [{ type: "AWS::S3::Bucket" }]), ["aws::sqs::queue"]);
});

test("a zip has every file, whole, at the place its index says", () => {
  const files = { "app.py": "print('ran')\n".repeat(50), "python/common.py": "x = 1\n" }, z = zip(files), end = z.length - 22;
  assert.equal(z.readUInt32LE(end), 0x06054b50); assert.equal(z.readUInt16LE(end + 10), 2);
  const read = {}; let at = z.readUInt32LE(end + 16);
  while (at < end) {
    assert.equal(z.readUInt32LE(at), 0x02014b50); const n = z.readUInt16LE(at + 28), name = z.toString("utf8", at + 46, at + 46 + n), here = z.readUInt32LE(at + 42), size = z.readUInt32LE(at + 20);
    assert.equal(z.readUInt32LE(here), 0x04034b50); const from = here + 30 + z.readUInt16LE(here + 26), raw = inflateRawSync(z.subarray(from, from + size));
    assert.equal(crc32(raw), z.readUInt32LE(at + 16)); read[name] = raw.toString(); at += 46 + n;
  }
  assert.deepEqual(read, files);
});

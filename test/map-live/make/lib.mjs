// How make.mjs speaks to the three clouds. No packages. Nimbus checks no
// signature of AWS and no token of Google's here, so none is worked out.

import { deflateRawSync, crc32 } from "node:zlib";
import { connect as tls } from "node:tls";

export const sub = "/subscriptions/00000000-0000-0000-0000-000000000000";
export const fails = [], all = (...a) => Promise.all(a), sleep = (ms) => new Promise((r) => setTimeout(r, ms));
export const onThisMachine = (url) => { try { return ["localhost", "127.0.0.1", "[::1]"].includes(new URL(url).hostname); } catch { return false; } };

export const at = { page: "", azure: "", aws: "", gcp: "" };
// connect asks the server where its clouds are, and says which it has not.
export async function connect(url) {
  at.page = url.replace(/\/+$/, "");
  const { clouds } = await (await fetch(at.page + "/api/info")).json();
  Object.assign(at, clouds);
  // Azure answers with a certificate of Nimbus's own authority, which node does
  // not know. Everything here goes to this machine, and nowhere else.
  process.env.NODE_TLS_REJECT_UNAUTHORIZED = "0";
  const warn = process.emitWarning; process.emitWarning = (w, ...a) => { if (!String(w).includes("NODE_TLS_REJECT_UNAUTHORIZED")) warn.call(process, w, ...a); };
  return ["azure", "aws", "gcp"].filter((c) => !clouds[c]);
}
export const resources = async () => (await (await fetch(at.page + "/api/resources")).json()).filter((r) => !r.system);
// An account, a project and a subscription are always there.
export const isEmpty = (list) => list.every((r) => /^(aws::account|microsoft\.resources\/subscriptions|cloudresourcemanager\.googleapis\.com\/project)$/i.test(r.type));
export const absent = (approved, list) => { const here = new Set(list.map((r) => r.type.toLowerCase())); return [...approved.keys()].filter((t) => !here.has(t)); };

async function http(what, url, opt) {
  const r = await fetch(url, opt), t = await r.text(); let j = null; try { j = JSON.parse(t); } catch { /* XML, or nothing */ }
  if (r.status >= 400) { fails.push(`${what}: ${r.status} ${t.replace(/\s+/g, " ").slice(0, 330)}`); return null; }
  return j ?? t;
}
const json = { "Content-Type": "application/json" };

// until asks again until ok() says so. ok() may also answer with an Error, for
// what will never come right.
export async function until(what, ask, ok, seconds = 300) {
  for (const end = Date.now() + seconds * 1000; Date.now() < end; await sleep(500)) { const r = await ask(), v = r && ok(r); if (v instanceof Error) { fails.push(`${what}: ${v.message}`); return null; } if (v) return r; }
  fails.push(`${what}: not so after ${seconds} s`); return null;
}

// ---- Azure ----
export async function arm(path, body = {}, method = "PUT") {
  const url = `${at.azure}${path}?api-version=2024-01-01`, name = path.replace(sub, ""), r = await http(name, url, { method, headers: json, body: JSON.stringify(body) });
  if (r && method === "PUT" && r.properties?.provisioningState) await until(name, () => http(name, url), (x) => { const s = x.properties?.provisioningState || ""; return /fail|cancel/i.test(s) ? new Error(`${s} ${JSON.stringify(x.properties).slice(0, 400)}`) : !/creating|running|accepted|updating|inprogress|provisioning/i.test(s); }, 600);
  return r;
}
// authority is Nimbus's own certificate, as the server shows it.
export const authority = () => new Promise((ok, no) => { const u = new URL(at.azure), s = tls({ host: u.hostname, port: u.port, servername: "localhost", rejectUnauthorized: false }, () => { let c = s.getPeerCertificate(true); while (c.issuerCertificate && c.issuerCertificate !== c) c = c.issuerCertificate; s.end(); ok(`-----BEGIN CERTIFICATE-----\n${c.raw.toString("base64").match(/.{1,64}/g).join("\n")}\n-----END CERTIFICATE-----\n`); }); s.on("error", no); });

// ---- AWS: the service is in the signature, and nowhere else ----
const signed = (service) => ({ Authorization: `AWS4-HMAC-SHA256 Credential=nimbus/20261230/us-east-1/${service}/aws4_request, SignedHeaders=host, Signature=0` });
const VERSION = { ec2: "2016-11-15", iam: "2010-05-08" };
export const query = (service, Action, params = {}) => http(Action, at.aws + "/", { method: "POST", headers: { ...signed(service), "Content-Type": "application/x-www-form-urlencoded" }, body: new URLSearchParams({ Action, Version: VERSION[service], ...params }) });
export const target = (service, name, body) => http(name, at.aws + "/", { method: "POST", headers: { ...signed(service), "X-Amz-Target": name, "Content-Type": "application/x-amz-json-1.0" }, body: JSON.stringify(body) });
export const rest = (service, method, path, body) => http(`${method} ${path}`, at.aws + path, { method, headers: { ...signed(service), ...json }, body: body && JSON.stringify(body) });
export const tagOf = (xml, name) => (String(xml).match(new RegExp(`<${name}>([^<]+)</${name}>`)) || [])[1];

// ---- Google ----
export const google = (method, path, body) => http(`${method} ${path}`, at.gcp + path, { method, headers: json, body: body && JSON.stringify(body) });
export const upload = (path, bytes) => http("upload " + path, at.gcp + path, { method: "POST", body: bytes });

// zip packs { name: text }, for the code of a function.
export function zip(files) {
  const here = [], list = []; let at = 0;
  for (const [n, t] of Object.entries(files)) {
    const name = Buffer.from(n), raw = Buffer.from(t), data = deflateRawSync(raw), h = Buffer.alloc(26), end = Buffer.alloc(14);
    h.writeUInt16LE(20, 0); h.writeUInt16LE(8, 4); h.writeUInt32LE(crc32(raw), 10); h.writeUInt32LE(data.length, 14); h.writeUInt32LE(raw.length, 18); h.writeUInt16LE(name.length, 22);
    end.writeUInt32LE((0o100644 << 16) >>> 0, 6); end.writeUInt32LE(at, 10);
    here.push(Buffer.from([80, 75, 3, 4]), h, name, data); list.push(Buffer.from([80, 75, 1, 2, 20, 3]), h, end, name); at += 30 + name.length + data.length;
  }
  const index = Buffer.concat(list), tail = Buffer.alloc(18), n = Object.keys(files).length;
  tail.writeUInt16LE(n, 4); tail.writeUInt16LE(n, 6); tail.writeUInt32LE(index.length, 8); tail.writeUInt32LE(at, 12);
  return Buffer.concat([...here, index, Buffer.from([80, 75, 5, 6]), tail]);
}

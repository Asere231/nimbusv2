// One of every type that stands on the map, made in an EMPTY Nimbus with plain
// API calls, so that check.mjs has all of them to look at.
//
//   nimbus start --clouds azure,aws,gcp
//   node test/map-live/make.mjs                 one of every type, in half a minute
//   node test/map-live/check.mjs                look at each of them
//
// --url=http://localhost:4700 is the server. Docker must be running: about 15
// containers start, three of them clusters, and images that are not there yet
// are downloaded, the largest of 3 GB. "Delete all" in the page takes it away.
//
// It ends with 1 if a call was refused, or if a type of the mapping is not
// there: a new type needs a line in make/ as well. It works only on this
// machine and only on a server with nothing in it, for it is a test and must
// never be let loose on somebody's lab.

import { readFileSync } from "node:fs";
import { approvedFrom } from "./judge.mjs";
import { absent, connect, fails, isEmpty, onThisMachine, resources } from "./make/lib.mjs";
import { azure } from "./make/azure.mjs";
import { aws } from "./make/aws.mjs";
import { gcp } from "./make/gcp.mjs";
import { kubernetes } from "./make/kubernetes.mjs";

const opt = Object.fromEntries(process.argv.slice(2).map((a) => a.replace(/^--/, "").split(/=(.*)/s)).map(([k, v]) => [k, v ?? true]));
const url = String(opt.url || "http://localhost:4700"), from = Date.now(), stop = (why) => { console.error(why); process.exit(1); };
if (!onThisMachine(url)) stop(`${url} is not on this machine, and this makes hundreds of things. It works on localhost only.`);

const missing = await connect(url).catch(() => stop(`no Nimbus answers at ${url}`));
if (missing.length) stop(`this Nimbus has no ${missing.join(" and no ")}: start it with --clouds azure,aws,gcp`);
const before = await resources();
if (!isEmpty(before)) stop(`there are ${before.length} resources in it already. This is for an empty Nimbus: use another, or "Delete all" first.`);

// The three clouds at once. A cloud that breaks off does not hide what the
// others have to say.
const say = (what) => console.log(`${((Date.now() - from) / 1000).toFixed().padStart(4)} s  ${what}`);
const part = (name, fn) => fn().then(() => say(`${name} is made`), (err) => fails.push(`${name} broke off: ${err.stack || err}`));
await Promise.all([part("Azure", azure).then(() => part("a deployment in the AKS cluster", kubernetes)), part("AWS", aws), part("Google Cloud", gcp)]);

const approved = approvedFrom(readFileSync(new URL("../../docs/CONSTANTINOPLE-MAPPING.md", import.meta.url), "utf8")), list = await resources(), none = absent(approved, list);
say(`${list.length} resources, ${approved.size - none.length} of the ${approved.size} types`);
for (const f of fails) console.log("  REFUSED  " + f);
for (const t of none) console.log("  NOT THERE  " + t);
process.exit(fails.length || none.length ? 1 : 0);

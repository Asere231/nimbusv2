// Takes one view or more out of a COPY of the repository, and says what it took:
//
//   node test/views/remove.mjs <new folder> world|flat|block|all      (or world,flat)
//
// It is docs/VIEWS.md carried out, so that the list there is known to be whole.
// The copy can then be tested, built and started like any other checkout.
// `all` takes out what they shared as well, and leaves Classic.

import { execFileSync } from "node:child_process";
import { cpSync, existsSync, mkdirSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";

const VIEWS = ["world", "flat", "block"];
const [to, what = ""] = process.argv.slice(2), out = what === "all" ? VIEWS : [...new Set(what.split(","))];
if (!to || !out.every((v) => VIEWS.includes(v))) { console.error("usage: node test/views/remove.mjs <new folder> world|flat|block|all"); process.exit(2); }
const left = VIEWS.filter((v) => !out.includes(v));
if (existsSync(to)) { console.error(to + " is there already"); process.exit(2); }

for (const f of execFileSync("git", ["ls-files", "-co", "--exclude-standard"], { encoding: "utf8" }).split("\n").filter((x) => x && existsSync(x))) {
  mkdirSync(dirname(join(to, f)), { recursive: true });
  cpSync(f, join(to, f));
}

const page = join(to, "internal/ui/static"), tests = join(to, "test/ui"), gone = [];
const drop = (dir, is) => { for (const f of readdirSync(dir)) if (is(f)) { rmSync(join(dir, f)); gone.push(join(dir, f).slice(to.length + 1).replace(/\\/g, "/")); } };
const change = (f, by) => { const p = join(page, f), was = readFileSync(p, "utf8"), now = by(was); if (was === now) throw new Error(f + ": nothing to change"); writeFileSync(p, now); };
// A library goes with the last view that draws with it.
const LIBRARY = [[/^three\./, ["world", "block"]], [/^pixi\./, ["flat"]]];

for (const v of out) {
  const own = new RegExp(`^(view-)?${v}[-.]`);
  drop(page, (f) => own.test(f));
  drop(tests, (f) => own.test(f));
  change("views.js", (s) => s.replace(new RegExp(`^import .*"\\./view-${v}\\.js".*\\r?\\n`, "m"), ""));
}
for (const [name, users] of LIBRARY) if (!users.some((v) => left.includes(v))) drop(join(page, "vendor"), (f) => name.test(f));
// What only the views that went have used goes too, and the tests that open it.
if (left.length) for (;;) {
  const used = new Set(readdirSync(page).filter((f) => f.endsWith(".js")).flatMap((f) => [...readFileSync(join(page, f), "utf8").matchAll(/"\.\/([\w-]+\.js)"/g)].map((m) => m[1])));
  const before = gone.length; drop(page, (f) => /^(map|art)-.*\.js$/.test(f) && !used.has(f));
  if (gone.length === before) break;
}
drop(tests, (f) => /^(map|art)-/.test(f) && [...readFileSync(join(tests, f), "utf8").matchAll(/internal\/ui\/static\/([\w-]+\.js)"/g)].some((m) => !existsSync(join(page, m[1]))));
if (!left.length) {
  drop(page, (f) => /^(map|art)-/.test(f) || f === "map.css");
  drop(tests, (f) => /^(map|art)-/.test(f));
  for (const d of ["test/map-live", "internal/ui/static/vendor"]) { rmSync(join(to, d), { recursive: true }); gone.push(d + "/"); }
  // The marks on the page that only the views use, whole elements each.
  change("index.html", (s) => {
    s = s.replace(/^.*href="map\.css".*\r?\n/m, "");
    for (;;) {
      const m = /[ \t]*<(\w+)\b[^>]*class="[^"]*\b(?:map|full)-only\b[^"]*"[^>]*>/.exec(s);
      if (!m) return s;
      const tag = new RegExp(`<(/?)${m[1]}\\b[^>]*>`, "g"); tag.lastIndex = m.index;
      let deep = 0, t; do { t = tag.exec(s); deep += t[1] ? -1 : 1; } while (deep);
      s = s.slice(0, m.index) + s.slice(tag.lastIndex).replace(/^[ \t]*\r?\n/, "");
    }
  });
}
console.log(gone.join("\n"));

# The views, and how to take one out

The page can show the same resources in four ways: **3D**, **Map** (2D), **Blocks** and
**Classic**. The first three are plugged in. Any of them can be deleted, or all, and nothing
else changes: not Classic, not the server or its API, and not what Terraform or a CLI sees.

## Whose a file is

The first word of its name says. All of these are in `internal/ui/static`, and a test has the
same first word in `test/ui`.

| Name | Belongs to | May use |
|---|---|---|
| `view-world.js`, `world-*.js` | the 3D view | shared, core, `vendor/three.*` |
| `view-flat.js`, `flat-*.js` | the 2D map | shared, core, `vendor/pixi.*` |
| `view-block.js`, `block-*.js`, `block.css` | the Blocks view | shared, core, `vendor/three.*` |
| `map-*.js`, `map.css` | shared by all three: the controller (`map-view.js`), the model, the city plan (`map-layout.js`, `map-town.js`, `map-coast.js`), connections, names, panels, search, traffic | shared, core |
| `art-*.js` | shared: every building, modelled once. 3D shows the model and 2D casts its picture from it. Blocks uses none | shared, core |
| `views.js` | the list of views, one line each | the `view-*.js` files |
| everything else | the page and Classic | core, and `app.js` reads the list |

`test/ui/views.test.js` fails when a view uses another view, when shared code uses a view, when
Classic uses shared code, or when a test of one thing opens a file of another.

A view is a descriptor (`view-world.js` is one): its name, button and address, how to make its
scene, overlay and camera, and a `kit` of its own pure functions. `map-view.js` gets the list
and names no view. A view may bring buttons of its own (`tools`), its own words for things
(`kit.words`) and its own legend and small map; without them it has the city's.

A library goes with the last view that draws with it: three.js with 3D **and** Blocks,
PixiJS with the 2D map.

## Taking one out

`node test/views/remove.mjs <new folder> world|flat|block|all` does it in a **copy** of the
repository (`world,flat` takes out two) and prints every file it deleted. To do it for real, delete the same files.

**3D only** (`world`): these files and one line.

- `internal/ui/static/view-world.js`, `internal/ui/static/world-*.js`
- `internal/ui/static/vendor/three.min.js`, `three.LICENSE`, only if Blocks is gone as well
- `test/ui/world-*.test.js`
- the line in `views.js` that names `view-world.js`

**2D only** (`flat`): these files and one line.

- `internal/ui/static/view-flat.js`, `internal/ui/static/flat-*.js`
- `internal/ui/static/vendor/pixi.min.js`, `pixi.LICENSE`
- `test/ui/flat-*.test.js`
- the line in `views.js` that names `view-flat.js`

**Blocks only** (`block`): these files and one line.

- `internal/ui/static/view-block.js`, and `block-arcs.js`, `block-camera.js`, `block-forms.js`,
  `block-layout.js`, `block-legend.js`, `block-names.js`, `block-overlay.js`, `block-scene.js`,
  `block-symbols.js` and `block.css` beside it
- `internal/ui/static/vendor/three.min.js`, `three.LICENSE`, only if 3D is gone as well
- `test/ui/block-*.test.js` (`arcs`, `camera`, `forms`, `layout`, `names`)
- the line in `views.js` that names `view-block.js`

**3D and the 2D map** (`world,flat`): both lists, and four shared files that only those two
use: `map-life.js`, `map-overlay.js`, `map-town.js` and `map-ways.js`, with the `map-*` tests that
open one of them. The script finds them by itself and prints them.

**All** (`all`): everything above, and what they shared.

- `internal/ui/static/map-*.js`, `internal/ui/static/art-*.js`, `internal/ui/static/map.css`
- `test/ui/map-*.test.js`, `test/ui/art-*.test.js`, and the folder `test/map-live`
- in `index.html`, the `map.css` link and every element whose class has `map-only` or `full-only`
- `views.js` stays, with an empty list. The page then has no style buttons and opens in Classic.

What stays behind does no harm. With a view gone, `map-view.js` keeps a few branches that
only the other took, and the page keeps buttons that only a full-window view shows. The
server's `/api/queues` stays too; only the views ask for it. `docs/CONSTANTINOPLE-*.md` are
about the views and are read by the `map-*` tests, so they may go when all go.

Rebuild afterwards (`go build`), because the page is embedded in the binary.

## Proved on 2026-12-26, on Windows

Each case was made with the script, built, and opened in Chrome beside a build from before the
views were separated.

| Build | Page tests | Classic | What is left |
|---|---|---|---|
| both views | all pass | 12 drawings and texts, byte for byte as before | both as before |
| without 3D | all pass | the same 12 | 2D: same ground, camera, names and counts |
| without 2D | all pass | the same 12 | 3D: same ground, camera, names and counts |
| without either | all pass | the same 12 | the whole Go suite, and a Terraform apply, clean plan and destroy |

No console error and no request to another host in any of them.

Again on 2026-12-26 on the Mac, with the new 2D map: in all three cases the page tests pass and it
builds, Classic is the same in nine views (three clouds, three tabs), and the view that is left
is the same picture, pixel for pixel, but for the button that is gone.

## Proved for Blocks on 2026-12-31, on the Mac

| Build | Page tests | What is left |
|---|---|---|
| without Blocks | 453, all pass: the 452 of 0.30.0 and one more of the live test's judge | 3D, Map and Classic are the same as 0.30.0, pixel for pixel, in eight pictures: with nothing chosen, with a machine chosen, and on a phone |
| each of the other six: one view gone, two, or all three | all pass | `go vet` and the page's Go tests pass in each |

With Blocks there, those eight differ from 0.30.0 only in the bar with the buttons, which has
one more.

# Handoff: the 2D map, the same city as 3D

Built on the branch `constantinople-2d-improve`, checked on Windows and on Bryan's Mac on
2026-12-26, and merged into `main` that day as Bryan asked when the Mac check passed. The mock
pictures and the prototype were deleted before the merge; they are in the branch's history.
What is left for a person: a real trackpad and a real phone. Everything here was simulated input.

## What is built

- The city plan of 3D is shared (`map-layout.js`, `map-coast.js`, `map-town.js`, `map-ways.js`,
  `map-land.js`), so a resource stands in the same place in both. The old square layout is gone.
- `flat-worker.js` paints the city off the page in squares of 512 pixels, like a street map on
  the web. `flat-scene.js` only moves the squares, and draws what is alive or chosen.
- Buildings are pictures of the 3D models (`flat-cast.js`), at every angle a street has.
- The whole window, rings, columns, curved connections, night, ships, people, riders, replay.
- The faults of the mock are gone: the lamps are small, the coast is smooth, and Hagia Sophia
  is seen from three quarters.

## Names

- `flat-names.js` settles every name and sign of the whole map once for a step of the zoom
  (three steps to a doubling). It is pure. A name hangs on a point of the map, and is clear of
  the others from the first scale of its step to the last, so nothing jumps in a drag.
- What has no room is counted: quarters as one plate with +n, buildings of a kind as ×n.
  The first to have a place are signs, then cities, quarters, parts of networks, buildings.
- `flat-tags.js` puts them before the window: the chosen one and what it is joined to, the
  city's chip and the quarter's plate at the top edge, lists that open, and soft changes.
- `map-overlay.js` takes them as an option. Without it, 3D's names are chosen as before.
- The connections between two plates go together (`bundled` in `map-bundles.js`).
- Buildings are named from a plot 40 pixels wide. Nearer than that they made the map too full.
- `flat-gardens.js` puts gardens and squares where some plain houses were. 3D has none of them.

Where the ideas are from: [Mapbox](https://docs.mapbox.com/help/dive-deeper/optimize-map-label-placement/)
and [Google Maps](https://developers.google.com/maps/documentation/javascript/examples/marker-collision-management)
for order and collisions, [Supercluster](https://blog.mapbox.com/clustering-millions-of-points-on-a-map-with-supercluster-272046ec5c97)
for counts, and [Been, Daiches and Yap](https://cs.nyu.edu/visual/home/pub/infovis06.pdf) for names that never jump.

## Measured

AMD Radeon, 1920 by 950, screen limit 144 a second.

| Resources | Empire / city / street, on `main` | Now | Opens in, before the five | Now |
|---|---|---|---|---|
| 1,033 | 144 / 119 / 139 | 145 / 144 / 144 | 2.4 s | 2.0 s |
| 5,153 | 66 / 58 / 40 | 144 / 144 / 144 | 4.1 s | 3.0 s |
| 10,303 | 35 / 35 / 25 | 144 / 145 / 144 | 6.7 s | 4.3 s |

Opening is from the start of the page to the first painted squares, three times each. The
larger worlds are the first one repeated. 3D moves as fast as on `main` (34 / 32 / 45 with
5,153, 27 / 25 / 30 with 10,303, where `main` has 27 / 25 / 31). Not measured: a trackpad, a
real phone.

## Checked

- Every resource of the fixture clicked in a real Chrome, in both views: nothing wrong.
- Live: 27 messages in an SQS queue stood on its steps as 27 people and left when they were read,
  and one call of a Lambda function ran one race.
- In Chrome: 39 names in a drag moved with the map to the pixel; pointing at a plate opened its
  list; a click went there; the chosen one kept its name from far off.
- 19 faults were put into copies and the tests found 18. The last is a branch that only runs
  where no plate at all can grow, and no test world reaches it.
- Terraform `aws-serverless`: apply, an empty plan and destroy while the map was open.
- Switching between 3D, Map and Classic, replay, and the clouds' buttons: no browser errors.
- 3D against `main`, three pictures: the same, pixel for pixel.
- 3D, 2D and both deleted in a copy (`test/views/remove.mjs`): tests pass and it builds.

## The check on the Mac (2026-12-26)

Real Chrome, and the engine of Safari in a window of its own. Live servers with 21, 1,023 and
5,111 resources, 1440 by 820 at two pixels to a point, on a screen of 60 pictures a second.

| Resources | Empire / city / street, by day | Longest single picture | Opens in |
|---|---|---|---|
| 1,023 | 60 / 60 / 60, and by night | 20 ms | 1.5 to 2.0 s, the very first time 3.4 s |
| 5,111 | 60 / 60 / 60 | 20 ms | 2.2 to 2.5 s |

- With the screen's limit lifted, 170 to 364 on average; single pictures of up to 0.5 s then,
  because the queue of the graphics card is never empty. That is the test and not the map.
- Every resource of the fixture and of a live server clicked, in 2D: nothing wrong.
- Live: 27 messages were 27 people and left when they were read; one call of a Lambda function
  was one race; a function and a container app that failed were named from far off; a deallocated
  VM stood in shade; a drag moved the names with the map to the pixel.
- The counts add up to the server's, and so do the counts on the joined connections.
- 3D against `main`: four pictures the same, pixel for pixel, and the same speed.
- Safari's engine: 60 a second, no slow picture, no error.
- In a phone's size (emulated), a name at the edge of the window can be cut until the map is moved.

## What could come next

Kept back by Bryan: no freeze at 10,000 resources in 3D, and rain, bells and a crowd. The baths
of Zeuxippus need a scan of the report of the dig (see CONSTANTINOPLE-MAPPING.md).

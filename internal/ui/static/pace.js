// How often a drawing is made again. Many changes in one frame are one drawing,
// and a costly drawing leaves four times its own cost free before the next, up
// to a second, so that the page stays usable while a cluster changes under it.
// What a person does is drawn at the next frame, whatever it costs. Pure: the
// clock, the frames and the timer are handed in.

const CHEAP = 24, REST = 4, LONGEST = 1000; // in milliseconds, times, milliseconds

export function pacer(draw, { now, frame, later }) {
  let wanted = false, hurry = false, asked = 0, free = 0; // asked counts, so that an older frame or timer finds itself overtaken
  const run = () => {
    if (!wanted) return;
    wanted = hurry = false; asked++;
    const from = now(); draw();
    const spent = now() - from; free = spent > CHEAP ? now() + Math.min(LONGEST, spent * REST) : 0;
    // What the browser does with it afterwards is most of the cost.
    frame(() => { const all = now() - from; if (all > 2 * CHEAP) free = Math.max(free, now() + Math.min(LONGEST, all * REST)); });
  };
  return {
    ask(soon = false) {
      if (wanted && (!soon || hurry)) return;
      wanted = true; hurry = soon; const mine = ++asked, go = () => { if (mine === asked) run(); }, wait = soon ? 0 : free - now();
      if (wait > 0) later(() => { if (mine === asked) frame(go); }, wait); else frame(go);
    },
    run, waiting: () => wanted,
  };
}

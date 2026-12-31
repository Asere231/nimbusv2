// The symbols on the blocks: drawn here, line by line, in a square of 24. They
// are Nimbus's own. The providers' icon sets do not clearly allow being shipped
// inside another program, so none of them is here, nor anything made from them.
//
// Each is an SVG path, drawn with a round pen. One that begins with ! is filled.

import { inkOf, cloudOf, css } from "./block-forms.js";

const box = (x, y, w, h) => `M${x} ${y}h${w}v${h}h${-w}z`, ring = (x, y, r) => `M${x + r} ${y}a${r} ${r} 0 1 0 ${-2 * r} 0a${r} ${r} 0 1 0 ${2 * r} 0z`;
const CAN = "M5 6.5a7 3 0 0 1 14 0v11a7 3 0 0 1-14 0zM5 6.5a7 3 0 0 0 14 0", CLOUD = "M7 17.5h10a4 4 0 0 0 .6-7.9A6 6 0 0 0 6.1 8.8 4.4 4.4 0 0 0 7 17.5z", SHIELD = "M12 3l7.5 2.6v5.6c0 4.6-3 8-7.5 9.8-4.500-1.800-7.500-5.200-7.500-9.800V5.600z", GEAR = `${ring(12, 12, 3)}M12 3.500v3M12 17.500v3M3.500 12h3M17.500 12h3M6 6l2.100 2.100M15.900 15.900L18 18M18 6l-2.100 2.100M8.100 15.900L6 18`;

export const SYMBOLS = {
  // compute
  racecourse: "M13.500 2.500L5 13.500h6l-1 8 9-11.500h-6.200z",
  gates: "M4 7h9M4 12h7M4 17h9M14.500 8l4.500 4-4.500 4",
  victor: `${ring(12, 12, 8)}M8.500 12.200l2.500 2.500 4.700-5.200`,
  factions: "M4 5h8l8 7-8 7H4zM8 12h.1",
  stable: "M12 4l8.500 4.200L12 12.400 3.500 8.200zM3.500 12.200L12 16.400l8.500-4.200M3.500 16L12 20.200 20.500 16",
  house: `${box(3.5, 4.5, 17, 11.5)}M9 20h6M12 16v4`,
  insula: `${box(3.5, 9, 7.5, 7.5)}${box(13, 9, 7.5, 7.5)}M7 5.500h10M7 20h10`,
  annex: `${box(3.5, 6, 11, 11)}M18.500 9v6M15.500 12h6`,
  firewatch: `${box(4, 4, 6, 6)}${box(14, 4, 6, 6)}${box(4, 14, 6, 6)}${box(14, 14, 6, 6)}`,
  workshop: `${ring(12, 12, 8.5)}M3.500 12h17M12 3.500c5.500 5 5.500 12 0 17M12 3.500c-5.500 5-5.500 12 0 17`,
  embolos: `${box(3.5, 5, 17, 5)}${box(3.5, 14, 17, 5)}M7 7.500h.1M7 16.500h.1`,
  automaton: `${box(9, 3.5, 6, 5)}${box(3.5, 15.5, 6, 5)}${box(14.5, 15.5, 6, 5)}M12 8.500v3.500M6.500 15.500V12h11v3.500`,
  basin: `${box(3.5, 3.5, 17, 17)}${box(7, 7, 4, 4)}${box(13, 7, 4, 4)}${box(7, 13, 4, 4)}${box(13, 13, 4, 4)}`,
  shipyard: "M12 3l8 4.500v9L12 21l-8-4.500v-9zM4 7.500l8 4.500 8-4.500M12 12v9",
  dromon: "M12 3l8 4.500v5M12 21l-8-4.500v-9L12 3M4 7.500l8 4.500M12 12v9M15.500 15l5.500 3-5.500 3z",
  voyage: `${ring(12, 12, 8.5)}M10 8.500l5.500 3.500-5.500 3.500z`,
  hull: "M8 4v12M8 4a2 2 0 1 0 .1 0M8 20a2 2 0 1 0-.1-4M16.500 6a2 2 0 1 0 .1 0M16.500 10c0 4-3 4.500-8.500 4.500",
  lodge: "M6 3.500h8l4.500 4.500v12.500H6zM14 3.500V8h4.500M9 13h6M9 16.500h6",
  monastery: `${ring(12, 12, 3)}M12 2.800l7.200 3.500 1.800 7.800-5 6.300H8l-5-6.300 1.800-7.800zM12 2.800V9M19.200 6.300l-4.800 3.800M21 14.100l-6.100-1.400M16 20.400l-2.700-5.700M8 20.400l2.700-5.700M3 14.100l6.100-1.400M4.800 6.300l4.800 3.800`,
  dormitory: `${box(4, 3.5, 16, 7)}${box(4, 13.5, 16, 7)}M7.500 7h.1M7.500 17h.1M11 7h5.500M11 17h5.500`,
  refectory: "M12 3.500l7 4v0l-7 4-7-4zM5 12l7 4 7-4M5 16.500l7 4 7-4",
  choir: `${box(3.5, 7.5, 13, 13)}M7.500 7.500v-4h13v13h-4`,
  cell: "M12 3.500l7.500 4.200v8.600L12 20.500l-7.500-4.200V7.700z",
  metochion: `${CLOUD}M12 9.500v5M9.500 12h5`,
  diakonia: "M9 3.500v5M15 3.500v5M6 8.500h12v3.500a6 6 0 0 1-12 0zM12 18v3",
  // data
  granary: "M4 6.500a8 2.700 0 0 1 16 0L17.800 19a6 2 0 0 1-11.600 0zM4 6.500a8 2.700 0 0 0 16 0",
  bay: "M3.500 7V18.500h17V7M2.500 4h19v3h-19zM10 11h4",
  clerk: GEAR,
  register: `${box(3.5, 4.5, 17, 15)}M3.500 9.500h17M3.500 14.500h17M9.500 9.500v10`,
  genikon: `${CAN}M5 12a7 3 0 0 0 14 0`,
  chartophylakion: "M9 4c-3 0-1.500 6-5 8 3.500 2 2 8 5 8M15 4c3 0 1.500 6 5 8-3.500 2-2 8-5 8M12 9.500h.1M12 14.500h.1",
  nymphaeum: `${ring(12, 13, 7.5)}M12 13V8.500M9.500 2.800h5M12 2.800v2.700`,
  cistern: "M3.500 6h6l2 2.500h9v10.500h-17z",
  pithos: `${ring(12, 12, 8.5)}${ring(12, 12, 2.5)}M17 7l-3 3`,
  iconshop: `${box(3.5, 5, 17, 14)}M3.500 16l5-5 4 4 3-3 5 5M15.500 9h.1`,
  horologion: `${ring(12, 12, 8.5)}M12 7v5l3.500 2`,
  kiln: "M4 8l8-4.500L20 8v8l-8 4.500L4 16zM8 5.800l8 4.500v3.200",
  // watching
  library: "M5 4h14M5 9h9M5 14h14M5 19h7",
  notary: "M4 6h16l-6.200 7v6l-3.600-2v-4z",
  watchtower: "M5 17c1.800-1.500 1.800-3 1.800-6a5.200 5.200 0 0 1 10.400 0c0 3 0 4.500 1.800 6zM10 20h4M12 3.500v2",
  vigla: "M4 10v4h3.500l7 4.500v-13L7.500 10zM18 9c1.500 1.700 1.500 4.300 0 6",
  annona: "M4 20V13M10 20V9M16 20V5M13 8l3-3.500L19 8",
  hospital: "M4.500 12a7.500 7.500 0 1 1 2.300 5.400M4 20.500v-4h4M12 8v4.500l3 1.700",
  // identity
  treasury: `${box(3.5, 3.5, 17, 16)}${ring(12, 11.5, 4)}M12 7.500v2M12 13.500v2M8 11.500h2M14 11.500h2M6.500 19.500V21M17.500 19.500V21`,
  boulloterion: `${ring(8, 12, 4)}M12 12h9M18 12v3.500M15 12v2.500`,
  seal: `${ring(12, 9, 5.5)}M8.500 13.500L7 21l5-2.700L17 21l-1.500-7.500`,
  mint: `${ring(12, 8, 4)}M4.500 20c.6-4.500 3.500-6.500 7.500-6.500s6.900 2 7.500 6.500`,
  vestiarion: `${box(3.5, 5, 17, 14)}${ring(9, 11, 2)}M6 16c.5-1.500 5.500-1.500 6 0M14.500 10h3M14.500 13.500h3`,
  kletorologion: `${ring(9, 8.5, 3.5)}M3 19.500c.4-4 2.700-5.500 6-5.500s5.600 1.500 6 5.500M15 5.300a3.500 3.500 0 0 1 0 6.400M17.500 14.500c2 .8 3.200 2.300 3.500 5`,
  barbaroi: `${ring(10, 12, 6.5)}M3.500 12h13M10 5.500c3.500 4 3.500 9 0 13M17 4h4v4M21 4l-5 5`,
  chrysobull: `${SHIELD}M8.700 12l2.400 2.400 4.300-4.700`,
  eparch: "M6 3.500h12v17H6zM9 8h6M9 12h6M9 16h3",
  chain: `${box(5, 10.5, 14, 10)}M8 10.500V7.500a4 4 0 0 1 8 0v3M12 14.500v2.500`,
  palace: `${box(9, 3.5, 6, 4.5)}M12 8v3.500M5.500 15v-3.500h13V15${box(3, 15, 5, 4.5)}${box(9.5, 15, 5, 4.5)}${box(16, 15, 5, 4.5)}M12 11.500V15`,
  // messaging
  logothesion: `${box(3.5, 5.5, 17, 13)}M3.500 6l8.500 7 8.500-7`,
  dromos: `${ring(6, 12, 2.5)}${ring(18, 5.5, 2.2)}${ring(18, 18.5, 2.2)}M8.200 10.800l7.800-4.300M8.200 13.200l7.800 4.300M8.500 12h11`,
  station: "M4 13h4.500l1.500 3h4l1.500-3H20M4 13v6h16v-6L17 5H7zM12 6v5M9.800 9l2.200 2.200L14.200 9",
  steps: `${box(3, 8, 4.5, 8)}${box(9.75, 8, 4.5, 8)}${box(16.5, 8, 4.5, 8)}M5 20.500h14M16.500 18l2.500 2.500-2.500 2.500`,
  aqueduct: "M3 7.500c3-3 6-3 9 0s6 3 9 0M3 12.500c3-3 6-3 9 0s6 3 9 0M3 17.500c3-3 6-3 9 0s6 3 9 0",
  outlet: `${ring(8, 8, 3)}${ring(16, 8, 3)}M3.500 18c.5-4 2.500-5 4.500-5s3.300.7 4 2c.7-1.300 2-2 4-2s4 1 4.500 5`,
  signalfire: `${ring(12, 12, 2)}M7.500 16.500a6.400 6.400 0 0 1 0-9M16.500 7.500a6.400 6.400 0 0 1 0 9M4.700 19.300a10.300 10.300 0 0 1 0-14.600M19.300 4.700a10.300 10.300 0 0 1 0 14.600`,
  latins: "M3 9l4-3 5 2.500L17 6l4 3-3 7-3 3-3-1.500L9 19l-3-3zM12 8.500L8.500 12l2 1.500 3-2 4 4",
  // network
  porter: `${ring(12, 12, 8.5)}M8 12h8M12.500 8.500L16 12l-3.500 3.500`,
  guard: SHIELD,
  fortress: "M3.500 5h17v14h-17zM3.500 9.700h17M3.500 14.300h17M9 5v4.700M15 5v4.700M6.500 9.700v4.600M12 9.700v4.600M17.500 9.700v4.600M9 14.300V19M15 14.300V19",
  chalke: `${SHIELD}M9 9.500l2.500 2.500L9 14.500M13 14.500h3`,
  gatehouse: `${box(4, 10.5, 16, 9.5)}M8 10.500V7a4 4 0 0 1 8 0v3.500M7.500 15.200h9M14 13l2.500 2.200L14 17.500`,
  passage: `${ring(6, 12, 2.5)}${ring(18, 12, 2.5)}M8.500 12h7M12 5v3M12 16v3`,
  customs: "M4 8h13M13.500 4.500L17 8l-3.500 3.500M20 16H7M10.500 12.500L7 16l3.500 3.500",
  market: `${ring(12, 5.5, 2.5)}${ring(5, 18.5, 2.3)}${ring(12, 18.5, 2.3)}${ring(19, 18.5, 2.3)}M12 8v8.200M12 11.500H5v4.700M12 11.500h7v4.700`,
  tetrapylon: `${box(4, 4, 16, 16)}M8 12h8M12.800 8.800L16 12l-3.200 3.200M4 8h3M4 16h3`,
  petitions: "M8 5c-3 0-1.500 5-4.500 7C6.500 14 5 19 8 19M16 5c3 0 1.500 5 4.500 7-3 2-1.500 7-4.500 7M9.500 12h5",
  milion: "M12 21V4M12 6h6.500l2 2-2 2H12M12 12H5.500l-2 2 2 2H12",
  milestone: "M5 19V9a4 4 0 0 1 4-4h9.500M15 1.800L18.500 5 15 8.200",
  notitia: `${box(3.5, 5, 17, 14)}M7 15.500v-7l4 7v-7M14 9.500h3.500M14 14.500h3.500`,
  lighthouse: `${ring(12, 12, 8.5)}M12 12l5-5M12 12v5.500M12 12L6.500 9.500M17 10V7h-3`,
  porch: `${box(4, 5, 16, 11)}M8 16v3.500M12 16v3.500M16 16v3.500M8 9h8`,
  bridge: `${box(2.5, 8.5, 6, 7)}${box(15.5, 8.5, 6, 7)}M8.500 10.500h7M8.500 13.500h7`,
  skala: "M12 21c4.500-5 7-8.300 7-11.300a7 7 0 1 0-14 0c0 3 2.500 6.300 7 11.300zM12 12a2.300 2.300 0 1 0-.1 0",
  harbour: `${CLOUD}M12 21v-8M9.300 15.500L12 12.800l2.700 2.700`,
  causeway: "M3 9h18M3 15h18M7 9v6M12 9v6M17 9v6",
  forum: `${ring(12, 12, 3)}${ring(4.5, 5, 1.8)}${ring(19.5, 5, 1.8)}${ring(4.5, 19, 1.8)}${ring(19.500, 19, 1.8)}M6 6.300l3.800 3.600M18 6.300l-3.800 3.600M6 17.700l3.800-3.600M18 17.700l-3.800-3.600`,
  ally: "M4 20.500V9l6-3.500v15M10 10h10v10.500M3 20.500h18M13.500 13.500h.1M16.800 13.500h.1M13.500 17h.1M16.800 17h.1M7 11.500h.1M7 15h.1",
  inn: `${box(3.5, 8.5, 12, 12)}M12 3.500h8.500V12M20.500 3.500L11 13`,
  building: `${box(4.5, 4.5, 15, 15)}M9 12h6`,
};

// ---- the cells -------------------------------------------------------------
// The top of a block is a cell of one picture: the symbol, and under it the
// provider's name on its colour.
export const SHEET = 16;                // cells on a side of the picture of them all: every kind, for each provider
export const CELL = 160;
export function drawCell(g, x, y, size, kind, cloud, mark = "") {
  const k = size / 160, c = cloudOf(cloud);
  g.save(); g.translate(x, y); g.scale(k, k);
  g.save(); g.translate(80, 60); g.scale(4.7, 4.7); g.translate(-12, -12);
  g.strokeStyle = inkOf(kind); g.lineWidth = 1.95; g.lineCap = g.lineJoin = "round"; g.stroke(new Path2D(SYMBOLS[kind] || SYMBOLS.building)); g.restore();
  g.font = '800 22px ui-sans-serif, -apple-system, "Segoe UI", Roboto, Arial, sans-serif'; g.textAlign = "center"; g.textBaseline = "middle";
  const text = mark || c.tag, w = Math.max(52, g.measureText(text).width + 20);
  g.fillStyle = css(c.deep); g.beginPath(); g.roundRect(80 - w / 2, 123, w, 28, 8); g.fill();
  g.fillStyle = "#fff"; g.fillText(text, 80, 138);
  g.restore();
}

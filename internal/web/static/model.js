// What the page knows: the last status rows, the groups and the user's role.

import { plural } from "./format.js";

export const model = {
  rows: [],
  loaded: false, // true once the first rows arrived
  groups: new Map(), // by ID
  role: "",
  skew: 0, // the daemon's clock minus this one, in milliseconds
};

// now is the daemon's time, so an age is right when this clock is wrong.
export const now = () => Date.now() + model.skew;

export const canWrite = () => model.role === "operator" || model.role === "admin";

// changed tells the app that a write went through, so it reads the data again.
export const changed = () => document.dispatchEvent(new Event("netwatch:changed"));

// The states in order of urgency. Pause and maintenance come before the
// measured state: nobody expects an answer from such a monitor.
export const STATES = {
  down: "Down",
  degraded: "Degraded",
  stale: "Stale",
  unknown: "Unknown",
  healthy: "Healthy",
  maintenance: "Maintenance",
  paused: "Paused",
};
const RANK = Object.keys(STATES);

export function stateOf(row) {
  if (row.paused) return "paused";
  if (row.maintenance) return "maintenance";
  return row.state in STATES ? row.state : "unknown";
}

const hasRun = (row) => Boolean(row.last_outcome);

// isProblem: somebody should look. A new monitor that waits for its first
// check is no problem.
export function isProblem(row) {
  const state = stateOf(row);
  return state === "down" || state === "degraded" || state === "stale" || (state === "unknown" && hasRun(row));
}

// failed looks at the newest result, which the message is about. last_outcome
// leaves out a check that netwatch itself could not run.
const failed = (row) => (row.recent.at(-1) || row.last_outcome) !== "ok";

// reason says in words why a monitor is not well, or "".
export function reason(row) {
  if (!hasRun(row)) return row.paused ? "" : "Waits for its first check";
  const state = stateOf(row);
  // One good check may not be enough to end a problem.
  const isBad = state === "down" || state === "degraded";
  const why = failed(row) ? row.message || "The last check failed" : isBad ? "The last check was OK" : "";
  return row.state === "stale" && !row.paused ? ("No new result. " + why).trim() : why;
}

const byName = (a, b) => a.localeCompare(b, undefined, { numeric: true, sensitivity: "base" });

export const byUrgency = (a, b) => RANK.indexOf(stateOf(a)) - RANK.indexOf(stateOf(b)) || byName(a.name, b.name);
export const byRowName = (a, b) => byName(a.name, b.name);

// groupPath names a group with its parents: "Sites / East". The name of the root
// group says nothing about what is in it, so it shows only on its own.
export function groupPath(id) {
  return [...above(id)].filter((g, i) => !i || !isRoot(g)).map((g) => g.name).reverse().join(" / ");
}

// above gives a group and then its parents. The limit ends a loop of parents.
export function* above(id) {
  for (let g = model.groups.get(id), n = 0; g && n < 20; g = model.groups.get(g.parent_id), n++) yield g;
}

// groupsByPath lists the groups as [group, path], in the order of a tree.
export function groupsByPath() {
  return [...model.groups.values()]
    .map((g) => [g, groupPath(g.id)])
    .sort(([a, pa], [b, pb]) => isRoot(b) - isRoot(a) || byName(pa, pb));
}

// The daemon makes one group named "root" at the top. It cannot be deleted.
export const isRoot = (group) => !group.parent_id && group.name === "root";

// The bars of the last checks: a taller bar is a worse result, so the strip
// reads without color. A check that netwatch could not run is no result.
const HEIGHT = { not_run: 3, ok: 6, degraded: 11 };
export const STRIP = { checks: 30, step: 5, height: 16 };

// stripPaths returns the SVG path of each kind of bar, the newest at the right.
export function stripPaths(recent) {
  const paths = { none: "", not_run: "", ok: "", degraded: "", bad: "" };
  const missing = STRIP.checks - recent.length;
  for (let i = 0; i < STRIP.checks; i++) {
    const outcome = recent[i - missing];
    const kind = !outcome ? "none" : outcome in HEIGHT ? outcome : "bad";
    const height = kind === "none" ? 1 : HEIGHT[outcome] || STRIP.height;
    paths[kind] += `M${i * STRIP.step} ${STRIP.height}v-${height}h4v${height}z`;
  }
  return paths;
}

// stripText says the same in words.
export function stripText(recent) {
  if (!recent.length) return "No checks yet";
  const count = (name) => recent.filter((o) => o === name).length;
  const [ok, degraded, notRun] = ["ok", "degraded", "not_run"].map(count);
  const failed = recent.length - ok - degraded - notRun;
  const parts = [ok + " OK"];
  if (degraded) parts.push(degraded + " degraded");
  if (failed) parts.push(failed + " failed");
  if (notRun) parts.push(notRun + " could not run");
  return `Last ${plural(recent.length, "check")}: ${parts.join(", ")}`;
}

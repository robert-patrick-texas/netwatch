// The start of the page: sign-in, the live data, the banners and the routes.

import { ApiError, call, session, token } from "./api.js";
import { field } from "./dialog.js";
import { announce, arrange, h, icon, setText } from "./dom.js";
import { clockTime, duration, plural } from "./format.js";
import { groupsPage } from "./groups.js";
import { follow } from "./live.js";
import { STATES, isProblem, model, now, stateOf } from "./model.js";
import { monitorPage } from "./monitor.js";
import { overview } from "./overview.js";

const SLOW_EVERY = 15_000; // for the health and the groups, which are not in the stream
const OLD_AFTER = 10_000; // the daemon sends every 2 s

const main = document.getElementById("main");
const nav = document.getElementById("nav");
const signOut = document.getElementById("signout");

// ---- Routes: #/, #/monitor/<ID> and #/groups

const pages = { overview: overview(), monitor: monitorPage(), groups: groupsPage() };
let page;
let pageKey = "";

function route() {
  const [, name, id] = location.hash.split("/");
  const key = name === "monitor" && id ? "monitor/" + id : name === "groups" ? name : "overview";
  if (key === pageKey) return;
  const first = !pageKey;
  pageKey = key;
  page?.hide();
  page = pages[key.split("/")[0]];
  page.show(id);
  for (const link of nav.children) {
    if (link.hash === (key === "groups" ? "#/groups" : "#/")) link.setAttribute("aria-current", "page");
    else link.removeAttribute("aria-current");
  }
  showTitle();
  if (!first) page.el.querySelector("h1").focus({ preventScroll: true });
}

function showTitle() {
  const down = model.rows.filter((r) => stateOf(r) === "down").length;
  const title = [down && down + " down", page?.title(), "netwatch"].filter(Boolean).join(" · ");
  if (document.title !== title) document.title = title;
}

// ---- Live data

let stream;
let lastData = 0; // when the last rows arrived, by this clock
let retryAt = 0; // when the next try starts, or 0 while connected
let trouble = ""; // what the daemon says keeps it from reading rows
let stalled = false; // the daemon runs, but its checks do not
let health = {};
let timers = [];

function onData({ at, rows, stale }) {
  if (at) model.skew = Date.parse(at) - Date.now();
  sayChanges(rows);
  model.rows = rows;
  model.loaded = true;
  const isBack = retryAt > 0 || trouble !== "";
  lastData = Date.now();
  retryAt = 0;
  trouble = "";
  stalled = Boolean(stale);
  if (isBack && page.reload) page.reload(); // its reads may have failed while the daemon was away
  else page.update();
  showTitle();
  showState();
}

// sayChanges tells a screen reader which monitors changed.
function sayChanges(rows) {
  if (!model.loaded) return;
  const before = new Map(model.rows.map((r) => [r.monitor_id, r]));
  const news = rows.filter((r) => {
    const old = before.get(r.monitor_id);
    return old && stateOf(old) !== stateOf(r) && (isProblem(old) || isProblem(r));
  });
  if (news.length > 5) announce(news.length + " monitors changed state");
  else if (news.length) announce(news.map((r) => r.name + ": " + STATES[stateOf(r)]).join(", "));
}

async function readGroups() {
  const list = await call("GET groups").catch(() => null); // the next turn asks again
  if (!list || !stream) return;
  model.groups = new Map(list.map((g) => [g.id, g]));
  page.update();
}

async function readHealth() {
  try {
    health = await call("GET health");
  } catch {
    // The banner for the lost connection says it.
  }
  showState();
}

// ---- What is wrong with the data on the page

// The count of refused results stays, so a user can hide it. The warning comes
// back when the count changes: it starts at 0 again with a new spool.
const REJECTED_KEY = "netwatch_rejected_seen";
const rejectedSeen = () => Number(localStorage.getItem(REJECTED_KEY));
const rejectedText = (n) => plural(n, "result") + " set aside: the database refused them. They are in rejected.jsonl in the spool directory.";
function hideRejected() {
  localStorage.setItem(REJECTED_KEY, health.spool_rejected);
  showState();
}

function healthProblems() {
  const list = [];
  if (health.spool_full) list.push("The spool is full. A new result is lost if the database does not take it at once.");
  else if (health.spool_degraded) list.push("The spool cannot write to its disk. New results may be lost.");
  if (health.spool_rejected && health.spool_rejected !== rejectedSeen()) list.push(rejectedText(health.spool_rejected));
  if (health.group_problems) list.push(plural(health.group_problems, "group") + " with a missing parent or a loop of parents. Some intervals may be wrong. The daemon's log has the names.");
  return list;
}

function lostText() {
  const old = lastData ? `The data on this page is ${duration(Date.now() - lastData)} old.` : "No data yet.";
  if (trouble) return `netwatch cannot read its data: ${trouble}. ${old}`;
  const wait = retryAt - Date.now();
  return `No connection to netwatch. ${old} ` + (wait > 0 ? `Next try in ${duration(wait + 999)}.` : "It tries now.");
}

const banners = document.getElementById("banners");
const live = document.getElementById("live");
// A phone has no room for the time.
function sayLive(text, time = "") {
  setText(live.children[0], text);
  setText(live.children[1], time);
}
const lostBanner = h("div", { class: "banner lost" }, icon("stale"), h("span"),
  h("button", { type: "button", onclick: () => stream?.retry() }, "Try now"));
const banner = (text) => h("div", { class: "banner" }, icon("degraded"), h("span", {}, text),
  text === rejectedText(health.spool_rejected) && h("button", { type: "button", onclick: hideRejected }, "Hide"));
const known = new Map(); // text -> banner

function showState() {
  const isOld = retryAt > 0 || Date.now() - lastData > OLD_AFTER;
  const list = stream ? healthProblems() : [];
  if (stream && stalled && !isOld) list.unshift("The checks have stopped. No monitor has a new result.");
  for (const text of list) if (!known.has(text)) known.set(text, banner(text));
  const wasOld = lostBanner.isConnected;
  const showLost = Boolean(stream) && isOld && (retryAt > 0 || trouble !== "" || lastData > 0);
  arrange(banners, [showLost && lostBanner, ...list.map((text) => known.get(text))].filter(Boolean));
  if (showLost) setText(lostBanner.children[1], lostText());
  if (stream && showLost !== wasOld) announce(showLost ? "Connection lost. The data on this page is old." : "The data is live again.");
  live.className = "live" + (showLost ? " lost" : "");
  if (stream && !showLost && lastData) sayLive("Live", " · " + clockTime(now()));
  else sayLive(!stream ? "" : showLost ? "Not live" : "Connecting…");
  setText(document.getElementById("about"), stream && health.version
    ? ["netwatch " + health.version, health.probe_starts !== undefined && plural(health.probe_starts, "check") + " started", health.missed_work !== undefined && health.missed_work + " missed"].filter(Boolean).join(" · ")
    : "");
}

function tick() {
  page.tick();
  showState();
}

// ---- Sign-in

function start() {
  signin?.remove();
  signin = undefined;
  signOut.hidden = !token.get();
  nav.hidden = false;
  main.append(...Object.values(pages).map((p) => p.el));
  route();
  stream = follow({
    onData,
    onProblem(text) { trouble = text; showState(); },
    onLost(next, text) { retryAt = next; trouble = text; showState(); },
  });
  const readSlow = () => { readGroups(); readHealth(); };
  readSlow();
  timers = [setInterval(tick, 1000), setInterval(readSlow, SLOW_EVERY)];
}

// stop leaves nothing of the data on the page.
function stop() {
  stream?.stop();
  stream = undefined;
  timers.forEach(clearInterval);
  Object.assign(model, { rows: [], loaded: false, groups: new Map(), role: "" });
  lastData = retryAt = 0;
  trouble = "";
  page?.update();
  page?.hide();
  page = undefined;
  pageKey = "";
  for (const p of Object.values(pages)) p.el.remove();
  document.querySelector("dialog")?.close();
  document.getElementById("menu").hidePopover();
  nav.hidden = signOut.hidden = true;
  showTitle();
  showState();
}

let signin;
function showSignIn(message) {
  if (signin) return;
  stop();
  const input = h("input", { type: "password", name: "token", autocomplete: "current-password", required: true });
  const error = h("p", { class: "error", role: "alert" }, message);
  signin = h("form", { class: "signin", onsubmit: async (event) => {
    event.preventDefault();
    const value = input.value.trim();
    try {
      // Other characters cannot go into a header.
      if (!/^[!-~]+$/.test(value)) throw new ApiError(401);
      const { role } = await call("GET me", { bearer: value });
      if (!input.isConnected) return; // a second press of the button: the first one signed in
      model.role = role;
      token.set(value);
      start();
    } catch (err) {
      error.textContent = err.status === 401 ? "This token is not valid." : err.message;
      input.select();
    }
  } },
    h("h1", {}, "Sign in"),
    field("Token", input),
    error,
    h("button", { type: "submit", class: "primary" }, "Sign in"),
    h("p", { class: "facts" }, "An administrator makes a token with ", h("code", {}, "netwatch token create"), "."));
  main.append(signin);
  input.focus();
}

session.expired = () => showSignIn(token.get() ? "Your token is not valid any more." : "");
signOut.addEventListener("click", () => {
  token.clear();
  showSignIn("");
});

// begin asks for the role first. It tells whether the page needs a token.
async function begin(delay = 1000) {
  try {
    model.role = (await call("GET me")).role;
    start();
  } catch (err) {
    if (err.status === 401) return;
    sayLive("Connecting… " + err.message);
    setTimeout(() => begin(Math.min(delay * 2, 30_000)), delay);
  }
}

addEventListener("hashchange", () => { if (stream) route(); });
document.addEventListener("netwatch:changed", async () => {
  await readGroups();
  const rows = await call("GET status").catch(() => null);
  if (rows && stream) {
    onData({ rows });
    stream.retry(); // the daemon answers, so a lost stream need not wait
  }
  page?.reload?.();
});
// A laptop that wakes up should not wait for the next try.
addEventListener("online", () => stream?.retry());
document.addEventListener("visibilitychange", () => { if (!document.hidden) stream?.retry(); });
document.getElementById("skip").addEventListener("click", (event) => {
  event.preventDefault(); // the hash holds the route
  main.focus();
});
begin();

// The page of one monitor. Its URL is #/monitor/<ID>.

import { actionsFor } from "./actions.js";
import { call } from "./api.js";
import { latencyChart, slots } from "./chart.js";
import { h, icon, setText } from "./dom.js";
import { dateTime, duration, isTime, latency, outcome, percent, recentTime } from "./format.js";
import { FAMILIES, TYPES } from "./forms.js";
import { STATES, canWrite, groupPath, model, now, reason } from "./model.js";
import { stateCell, strip } from "./overview.js";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;
const SLOW_REFRESH = MINUTE; // for the figures that change little from check to check
const LITTLE_DATA = 0.5; // below this part of the time, a figure says little

const WINDOWS = [["24h", "24 hours"], ["168h", "7 days"], ["720h", "30 days"]];

// RANGES of the chart: its length, and the step of its points.
const RANGES = {
  "2 h": { span: 2 * HOUR, step: MINUTE },
  "24 h": { span: DAY, step: 15 * MINUTE },
  "7 d": { span: 7 * DAY, step: HOUR },
  "30 d": { span: 30 * DAY, step: 4 * HOUR },
};

const iso = (t) => new Date(t).toISOString();

// chartData reads the buckets of a range. The daemon builds the 15-minute
// buckets once an hour while it runs, so the time after the last one comes from
// the 1-minute buckets.
async function chartData(id, { span, step }, signal) {
  const to = now();
  const from = Math.floor((to - span) / step) * step;
  const read = (kind, since) => call("GET monitors/{id}/buckets", { id, signal, query: { kind, from: iso(since), to: iso(to) } });
  const built = step < 15 * MINUTE ? [] : await read("15m", from);
  const buckets = [...built, ...await read("1m", built.length ? Date.parse(built.at(-1).end) : from)];
  const interval = (model.rows.find((r) => r.monitor_id === id)?.interval || 0) / 1e6;
  return { points: slots(buckets, step), from, to: Math.ceil(to / step) * step, step, gap: 2 * Math.max(step, interval) };
}

function availabilityTile(label, report) {
  // Paused and maintenance time is known, but it says nothing about the target.
  const covered = (report.up_ns + report.down_ns) / 1e6 / (Date.parse(report.window_end) - Date.parse(report.window_start));
  const ms = (ns) => duration(ns / 1e6);
  if (report.availability === null) {
    return h("div", { class: "tile" }, h("h2", {}, "Availability, " + label), h("p", { class: "value" }, "No data"),
      h("p", {}, report.excluded_ns ? "Paused or in maintenance for " + ms(report.excluded_ns) : "No result in this time"));
  }
  const little = covered < LITTLE_DATA;
  return h("div", { class: "tile" + (little ? " little" : "") }, h("h2", {}, "Availability, " + label),
    h("p", { class: "value" }, percent(report.availability)),
    h("p", {}, little ? h("strong", {}, "Little data: measured ") : "Measured ", (covered < 0.001 ? "less than 0.1%" : percent(covered, 1)) + " of the time"),
    h("p", {}, (report.down_ns ? "Down for " + ms(report.down_ns) : "No downtime measured") + (report.excluded_ns ? ", " + ms(report.excluded_ns) + " excluded" : "")));
}

// mark shows the outcome of one check, or the state of an incident.
const mark = (state, label) => h("span", { class: "state " + state }, icon(state), h("span", {}, label));

const timeCell = (t) => h("time", { datetime: t, title: dateTime(t) }, recentTime(t));

function checkRow(obs) {
  const { label, state } = outcome(obs.outcome);
  const lost = obs.sent > 1 && obs.ok < obs.sent ? `${obs.ok} of ${obs.sent} replies. ` : "";
  return h("tr", {},
    h("td", {}, timeCell(obs.finished_at)),
    h("td", {}, mark(state, label)),
    h("td", { class: "num" }, latency(obs.rtts_ns?.[0])),
    h("td", { class: "wide" }, lost + (obs.message || "")),
    h("td", { class: "mono" }, obs.resolved_ip || ""));
}

function incidentRow(inc) {
  const start = Date.parse(inc.opened_at);
  return h("tr", {},
    h("td", {}, timeCell(inc.opened_at)),
    h("td", {}, inc.resolved_at ? duration(Date.parse(inc.resolved_at) - start) : h("strong", {}, "Open, " + duration(now() - start))),
    h("td", {}, mark(inc.state in STATES ? inc.state : "unknown", STATES[inc.state] || inc.state)),
    h("td", { class: "wide" }, inc.message || ""));
}

function intervalText(config, row) {
  const own = row?.interval ? duration(row.interval / 1e6) : "";
  if (config.interval) return duration(config.interval / 1e6);
  const source = row?.interval_source?.startsWith("group:") ? groupPath(row.interval_source.slice(6)) : "";
  return own + (source ? " (from the group " + source + ")" : " (the default)");
}

function settingsList(config, row) {
  const names = Object.fromEntries(TYPES[config.type]?.params.map(([key, label]) => [key, label]) || []);
  const pairs = [
    config.maintenance_until && ["Maintenance until", dateTime(config.maintenance_until)],
    ["Target", config.target],
    ["IP version", (FAMILIES.find(([key]) => key === config.ip_family) || FAMILIES[0])[1]],
    ["Group", groupPath(config.group_id)],
    ["Interval", intervalText(config, row)],
    ["Timeout", config.timeout ? config.timeout / 1e9 + " s" : "The default"],
    ["Probes per interval", String(config.spread_n || 1)],
    ["Down after", config.fail_threshold + " failures in a row"],
    ["Healthy after", config.recover_threshold + " successes in a row"],
    ...Object.entries(config.params || {}).map(([key, value]) => [names[key] || key, value]),
    ["Tags", (config.tags || []).join(", ") || "None"],
  ];
  return pairs.filter(Boolean).map(([key, value]) => [h("dt", {}, key), h("dd", {}, value)]);
}

const plainTable = (label, columns, body) => h("div", { class: "scroll", tabindex: "0", role: "region", "aria-label": label },
  h("table", { class: "plain" }, h("thead", {}, h("tr", {}, columns.map((c) => h("th", { scope: "col", class: c === "Latency" ? "num" : "" }, c)))), body));

const panel = (title, ...content) => h("section", { class: "panel" }, h("h2", {}, title), ...content);

export function monitorPage() {
  let id = "";
  let row; // the live status row
  let seen = ""; // the time of the last check on the page
  let limit = 20;
  let range = "24 h";
  let slowAt = 0;
  let abort = new AbortController();

  const title = h("h1", { tabindex: "-1" });
  const state = stateCell();
  const facts = h("p", { class: "facts" });
  const why = h("p", { class: "reason" });
  const age = h("span");
  const last = strip();
  const buttons = h("div", { class: "buttons" });
  const tiles = h("div", { class: "tiles" });
  const chart = latencyChart();
  const ranges = h("div", { class: "ranges", role: "group", "aria-label": "Time shown" }, Object.keys(RANGES).map((name) =>
    h("button", { type: "button", "aria-pressed": String(name === range), onclick: (event) => {
      range = name;
      for (const b of ranges.children) b.setAttribute("aria-pressed", String(b === event.currentTarget));
      loadChart();
    } }, name)));
  const checks = h("tbody");
  const more = h("button", { type: "button", onclick: () => { limit = Math.min(limit * 5, 1000); loadChecks(); } }, "Show more");
  const incidents = h("tbody");
  const noIncident = h("p", { class: "empty" }, "No incidents.");
  const settings = h("dl", { class: "settings" });
  const problem = h("p", { class: "error", role: "alert" });
  const page = h("div", {},
    h("div", { class: "heading" }, h("div", {}, h("div", { class: "titles" }, title, state.el), facts), buttons),
    why,
    h("p", { class: "lastcheck" }, last.el, age),
    tiles,
    h("section", { class: "panel" }, h("div", { class: "panelhead" }, h("h2", {}, "Latency"), ranges), chart.el),
    h("div", { class: "columns" },
      panel("Recent checks", plainTable("Recent checks", ["Time", "Result", "Latency", "Message", "Address"], checks), more),
      h("div", {}, panel("Incidents", plainTable("Incidents", ["Start", "Length", "State", "Message"], incidents), noIncident), panel("Settings", settings))));
  const el = h("section", { class: "monitor-page", hidden: true }, h("p", { class: "back" }, h("a", { href: "#/" }, "All monitors")), problem, page);

  // load runs one read. A failure shows its message and keeps the old figures.
  // An answer that comes after a newer read of the same thing began is dropped.
  const errors = new Map();
  const newest = new Map();
  async function load(what, read) {
    const { signal } = abort;
    const turn = {};
    newest.set(what, turn);
    const isLate = () => signal.aborted || newest.get(what) !== turn;
    try {
      const show = await read(signal);
      if (isLate()) return;
      show();
      errors.delete(what);
    } catch (err) {
      if (isLate()) return;
      errors.set(what, what + ": " + err.message);
    }
    setText(problem, [...errors.values()].join(" "));
  }
  const loadChecks = () => load("Recent checks", async (signal) => {
    const list = await call("GET monitors/{id}", { id, signal, query: { limit } });
    return () => {
      checks.replaceChildren(...list.map(checkRow));
      more.hidden = list.length < limit || limit >= 1000;
    };
  });
  const loadChart = () => load("Latency", async (signal) => {
    const data = await chartData(id, RANGES[range], signal);
    return () => chart.update(data);
  });
  const loadTiles = () => load("Availability", async (signal) => {
    const reports = await Promise.all(WINDOWS.map(([window]) => call("GET monitors/{id}/availability", { id, signal, query: { window } })));
    return () => tiles.replaceChildren(...reports.map((r, i) => availabilityTile(WINDOWS[i][1], r)));
  });
  const loadIncidents = () => load("Incidents", async (signal) => {
    const list = (await call("GET monitors/{id}/incidents", { id, signal })) || [];
    return () => {
      incidents.replaceChildren(...list.map(incidentRow));
      incidents.closest(".scroll").hidden = !list.length;
      noIncident.hidden = list.length > 0;
    };
  });
  const loadSettings = () => load("Settings", async (signal) => {
    const config = await call("GET monitors/{id}/config", { id, signal });
    return () => settings.replaceChildren(...settingsList(config, row).flat());
  });

  function loadSlow() {
    slowAt = Date.now();
    loadChart();
    loadTiles();
    loadIncidents();
    loadSettings();
  }

  function update() {
    if (el.hidden) return;
    const before = row;
    row = model.rows.find((r) => r.monitor_id === id);
    page.hidden = !row;
    if (!row) {
      setText(problem, model.loaded ? "This monitor does not exist. It may have been deleted." : "");
      return;
    }
    setText(title, row.name);
    state.update(row);
    setText(facts, [row.type.toUpperCase(), row.target, groupPath(row.group_id) || row.group].filter(Boolean).join(" · "));
    setText(why, reason(row));
    last.update(row.recent);
    buttons.hidden = !canWrite();
    actionsFor(row).forEach(({ label, danger }, i) => {
      // The row may be newer at the click, so the action is looked up then.
      if (!buttons.children[i]) buttons.append(h("button", { type: "button", class: danger ? "danger" : "", onclick: () => actionsFor(row)[i].run() }));
      setText(buttons.children[i], label);
    });
    if (row.last_at !== seen) {
      seen = row.last_at;
      loadChecks();
    }
    if (Date.now() - slowAt > SLOW_REFRESH || (before && before.state !== row.state)) loadSlow();
    tick();
  }

  function tick() {
    if (!row) return;
    setText(age, isTime(row.last_at) ? `Last check ${duration(now() - Date.parse(row.last_at))} ago` + (row.last_rtt_ns ? ", " + latency(row.last_rtt_ns) : "") : "No check yet");
  }

  return {
    el,
    title: () => row?.name || "",
    show(next) {
      id = next;
      row = undefined;
      seen = "";
      limit = 20;
      slowAt = 0;
      abort = new AbortController();
      errors.clear();
      setText(problem, "");
      el.hidden = false;
      scrollTo(0, 0);
      update();
    },
    hide() {
      abort.abort();
      el.hidden = true;
    },
    update,
    tick,
    // reload follows a change that a user made.
    reload() {
      slowAt = 0;
      seen = "";
      update();
    },
  };
}

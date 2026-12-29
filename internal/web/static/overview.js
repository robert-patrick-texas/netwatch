// The overview: counts by state, the problems first, then every group.

import { arrange, h, icon, keepFocus, s, setAttr, setText } from "./dom.js";
import { dateTime, duration, isTime, latency, plural } from "./format.js";
import {
  STATES, STRIP, byRowName, byUrgency, canWrite, groupPath, groupsByPath, isProblem, model, now, reason, stateOf,
  stripPaths, stripText,
} from "./model.js";
import { actionsFor, addMonitor, menuButton } from "./actions.js";

const COLUMNS = ["State", "Name", "Type", "Target", "Last 30 checks", "Latency", "Checked", ""];
const CLOSED_KEY = "netwatch_closed_groups";

// strip draws the results of the last checks.
export function strip() {
  const paths = Object.fromEntries(Object.keys(stripPaths([])).map((kind) => [kind, s("path", { class: kind })]));
  const el = s("svg", { class: "strip", role: "img", viewBox: `0 0 ${STRIP.checks * STRIP.step - 1} ${STRIP.height}` }, Object.values(paths));
  let shown;
  return {
    el,
    update(recent = []) {
      const key = recent.join();
      if (key === shown) return;
      shown = key;
      for (const [kind, d] of Object.entries(stripPaths(recent))) setAttr(paths[kind], "d", d);
      setAttr(el, "aria-label", stripText(recent));
    },
  };
}

// stateCell shows the state as a shape and a word.
export function stateCell() {
  const el = h("span", { class: "state" });
  let shown;
  return {
    el,
    update(row) {
      const state = stateOf(row);
      // Checks go on in a maintenance window, so the measured state still counts.
      const under = state === "maintenance" && row.state !== "healthy" ? (STATES[row.state] || "").toLowerCase() : "";
      if (shown === state + under) return;
      shown = state + under;
      el.className = "state " + state;
      el.replaceChildren(icon(state), h("span", {}, STATES[state]), under && h("small", {}, under));
    },
  };
}

// monitorRow is one line of the table. It stays the same element for as long
// as the monitor exists.
function monitorRow(id) {
  let row;
  const state = stateCell();
  const checks = strip();
  const link = h("a", { href: "#/monitor/" + id });
  const group = h("span", { class: "where" });
  const why = h("span", { class: "why" });
  const sub = h("div", { class: "sub" }, why, group);
  const type = h("td", { class: "type", role: "cell" });
  const target = h("td", { class: "target", role: "cell" });
  const rtt = h("td", { class: "num rtt", role: "cell" });
  const age = h("time");
  const menu = menuButton(() => actionsFor(row));
  const el = h("tr", { role: "row", class: "monitor" },
    h("td", { role: "cell", class: "statecell" }, state.el),
    h("th", { role: "rowheader", scope: "row", class: "name" }, link, sub),
    type, target,
    h("td", { role: "cell", class: "checks" }, checks.el),
    rtt,
    h("td", { role: "cell", class: "num age" }, age),
    h("td", { role: "cell", class: "act" }, menu));

  function tick() {
    setText(age, isTime(row.last_at) ? duration(now() - Date.parse(row.last_at)) + " ago" : "never");
  }
  return {
    el,
    tick,
    update(next, isProblemRow) {
      row = next;
      state.update(row);
      checks.update(row.recent);
      setText(link, row.name);
      setText(group, isProblemRow ? groupPath(row.group_id) || row.group || "" : "");
      const text = reason(row);
      setText(why, text);
      setAttr(why, "title", text);
      sub.hidden = !group.textContent && !text;
      setText(type, row.type.toUpperCase());
      setText(target, row.target);
      setAttr(target, "title", row.target);
      setText(rtt, latency(row.last_rtt_ns));
      setAttr(age, "datetime", isTime(row.last_at) ? row.last_at : "");
      setAttr(age, "title", isTime(row.last_at) ? dateTime(row.last_at) : "");
      setAttr(menu, "aria-label", "Actions for " + row.name);
      menu.hidden = !canWrite();
      tick();
    },
  };
}

// section is the problems or one group: a heading row and its monitors.
function section(isClosed, toggle) {
  const title = h("span");
  const count = h("span", { class: "count" });
  const button = h("button", { type: "button", onclick: toggle }, h("span", { class: "chevron", "aria-hidden": "true" }), title);
  const head = h("tr", { role: "row", class: "head" },
    h("th", { role: "rowheader", scope: "rowgroup", colspan: COLUMNS.length }, button, count));
  const el = h("tbody", { role: "rowgroup" });
  return {
    el,
    update(name, text, rows) {
      setText(title, name);
      setText(count, text);
      const closed = isClosed();
      setAttr(button, "aria-expanded", String(!closed));
      arrange(el, closed ? [head] : [head, ...rows]);
    },
  };
}

function readClosed() {
  try {
    return new Set(JSON.parse(localStorage.getItem(CLOSED_KEY)) || []);
  } catch {
    return new Set();
  }
}

export function overview() {
  const rows = new Map(); // monitor ID -> monitorRow
  const sections = new Map(); // group ID, or "problems" -> section
  const closed = readClosed();
  // While a filter is on, every section starts open: else a match could be out
  // of sight. What the user closes then is for this filter only.
  const closedHere = new Set();
  let filtered = false;
  let wanted = ""; // the state to show, or "" for all
  let scroll = 0;

  const chips = new Map();
  const chipBar = h("div", { class: "chips", role: "group", "aria-label": "Show by state" },
    ["", ...Object.keys(STATES)].map((state) => {
      const count = h("b");
      const chip = h("button", { type: "button", class: "chip " + state, onclick: () => { wanted = wanted === state ? "" : state; filter(); } },
        state && icon(state), count, h("span", {}, state ? STATES[state] : "All"));
      chips.set(state, { chip, count });
      return chip;
    }));
  const search = h("input", { type: "search", "aria-label": "Filter", placeholder: "Name, target, type, group, tag", oninput: filter });
  const add = h("button", { type: "button", class: "primary", onclick: addMonitor }, "Add monitor");
  const result = h("p", { class: "result", role: "status" });
  const table = h("table", { class: "monitors", role: "table", "aria-label": "Monitors" },
    h("thead", { role: "rowgroup" }, h("tr", { role: "row" },
      COLUMNS.map((c, i) => h("th", { role: "columnheader", scope: "col", class: i === 5 || i === 6 ? "num" : "" }, c || h("span", { class: "sr" }, "Actions"))))));
  const thead = table.firstElementChild;
  const empty = h("div", { class: "empty" });
  const el = h("section", { hidden: true },
    h("h1", { class: "sr", tabindex: "-1" }, "Monitors"),
    chipBar,
    h("div", { class: "toolbar" }, search, result, add),
    table, empty);

  const closedNow = () => (filtered ? closedHere : closed);
  function sectionFor(key) {
    if (!sections.has(key)) {
      sections.set(key, section(() => closedNow().has(key), () => {
        if (!closedNow().delete(key)) closedNow().add(key);
        if (!filtered) localStorage.setItem(CLOSED_KEY, JSON.stringify([...closed]));
        update();
      }));
    }
    return sections.get(key);
  }

  function filter() {
    closedHere.clear();
    update();
  }

  function matches(row, words) {
    if (wanted && stateOf(row) !== wanted) return false;
    const text = [row.name, row.target, row.type, groupPath(row.group_id) || row.group, row.message, ...row.tags].join(" ").toLowerCase();
    return words.every((w) => text.includes(w));
  }

  // elementsOf updates the line of each monitor and returns the elements.
  const elementsOf = (list, isProblemRow) => list.map((row) => {
    if (!rows.has(row.monitor_id)) rows.set(row.monitor_id, monitorRow(row.monitor_id));
    const line = rows.get(row.monitor_id);
    line.update(row, isProblemRow);
    return line.el;
  });

  function update() {
    if (el.hidden) return;
    const all = model.rows;
    for (const [state, { chip, count }] of chips) {
      const n = state ? all.filter((r) => stateOf(r) === state).length : all.length;
      setText(count, String(n));
      chip.classList.toggle("zero", n === 0);
      setAttr(chip, "aria-pressed", String(wanted === state));
    }
    const words = search.value.toLowerCase().split(/\s+/).filter(Boolean);
    const shown = all.filter((r) => matches(r, words));
    filtered = words.length > 0 || wanted !== "";
    setText(result, filtered ? `${shown.length} of ${all.length} shown` : "");
    add.hidden = !canWrite();

    const problems = shown.filter(isProblem).sort(byUrgency);
    const groups = new Map(groupsByPath().map(([g, path]) => [g.id, { path, rows: [] }]));
    for (const row of shown) {
      if (!groups.has(row.group_id)) groups.set(row.group_id, { path: row.group || "No group", rows: [] });
      groups.get(row.group_id).rows.push(row);
    }
    keepFocus(() => {
      const bodies = [];
      if (problems.length || (all.length && !filtered)) {
        const top = sectionFor("problems");
        top.update("Problems", problems.length ? String(problems.length) : "none", elementsOf(problems, true));
        top.el.className = problems.length ? "problems" : "problems none";
        bodies.push(top.el);
      }
      for (const [id, group] of groups) {
        if (!group.rows.length) continue;
        const calm = group.rows.filter((r) => !isProblem(r)).sort(byRowName);
        const above = group.rows.length - calm.length;
        const part = sectionFor(id);
        part.update(group.path, plural(group.rows.length, "monitor") + (above ? `, ${above} in problems` : ""), elementsOf(calm, false));
        bodies.push(part.el);
      }
      arrange(table, [thead, ...bodies]);
    });
    const known = new Set(all.map((r) => r.monitor_id));
    for (const id of rows.keys()) if (!known.has(id)) rows.delete(id);

    table.hidden = !shown.length;
    empty.hidden = shown.length > 0;
    setText(empty, all.length ? "No monitor matches the filter." : "No monitors yet.");
  }

  return {
    el,
    title: () => "",
    show() {
      el.hidden = false;
      update();
      scrollTo(0, scroll);
    },
    hide() {
      scroll = scrollY;
      el.hidden = true;
    },
    update,
    tick() {
      for (const line of rows.values()) line.tick();
    },
  };
}

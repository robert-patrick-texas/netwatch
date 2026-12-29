// What a user can do with a monitor or a group. The row menu and the monitor
// page show the same list.

import { call } from "./api.js";
import { ask, field, select } from "./dialog.js";
import { h, note } from "./dom.js";
import { duration, meanLatency, outcome } from "./format.js";
import { groupForm, monitorForm } from "./forms.js";
import { changed, isRoot } from "./model.js";

export const addMonitor = () => monitorForm();

// run does one action, says how it went and reads the data again.
async function run(name, action) {
  try {
    const text = await action();
    note(name + ": " + text);
  } catch (err) {
    note(name + ": " + err.message, "error");
  }
  changed();
}

function maintenance(id, name) {
  ask({
    title: "Maintenance for " + name,
    submit: "Start",
    content: [
      h("p", {}, "Checks go on. Notifications stop, and the time does not count in the availability."),
      field("For", select("duration", [["30m", "30 minutes"], ["1h", "1 hour"], ["2h", "2 hours"], ["4h", "4 hours"], ["8h", "8 hours"], ["24h", "1 day"], ["168h", "7 days"]], "1h")),
    ],
    async onSubmit(form) {
      await call("POST monitors/{id}/maintenance", { id, query: { duration: form.get("duration") } });
      note(name + ": in maintenance.");
      changed();
    },
  });
}

function remove(id, name) {
  ask({
    title: "Delete " + name + "?",
    submit: "Delete",
    danger: true,
    content: [h("p", {}, "This deletes the monitor and its history: every check, incident and availability figure. You cannot undo it.")],
    async onSubmit() {
      await call("DELETE monitors/{id}", { id });
      note("Deleted " + name + ".");
      if (location.hash === "#/monitor/" + id) location.hash = "#/";
      changed();
    },
  });
}

function removeGroup(group) {
  ask({
    title: "Delete the group " + group.name + "?",
    submit: "Delete",
    danger: true,
    content: [h("p", {}, "The group must be empty. Move or delete its monitors and groups first.")],
    async onSubmit() {
      await call("DELETE groups/{id}", { id: group.id });
      note("Deleted " + group.name + ".");
      changed();
    },
  });
}

export const groupActions = (group) => [
  { label: "Edit…", run: () => groupForm(group) },
  !isRoot(group) && { label: "Delete…", danger: true, run: () => removeGroup(group) },
].filter(Boolean);

// actionsFor lists what applies to a status row now.
export function actionsFor(row) {
  const { monitor_id: id, name } = row;
  return [
    { label: "Check now", run: () => run(name, async () => {
      const long = row.spread_n > 1 ? ` Its ${row.spread_n} probes take up to ${duration(row.interval / 1e6)}.` : "";
      note(name + ": check runs…" + long, "busy");
      const result = await call("POST monitors/{id}/check", { id });
      const rtt = result.rtts_ns ? ", " + meanLatency(result.rtts_ns) : "";
      return outcome(result).label + rtt + (result.outcome === "ok" || !result.message ? "" : ". " + result.message);
    }) },
    row.paused
      ? { label: "Resume", run: () => run(name, async () => { await call("POST monitors/{id}/resume", { id }); return "resumed."; }) }
      : { label: "Pause", run: () => run(name, async () => { await call("POST monitors/{id}/pause", { id }); return "paused."; }) },
    row.maintenance
      ? { label: "End maintenance", run: () => run(name, async () => { await call("POST monitors/{id}/maintenance", { id, query: { clear: 1 } }); return "maintenance ended."; }) }
      : { label: "Maintenance…", run: () => maintenance(id, name) },
    { label: "Edit…", run: async () => {
      try {
        monitorForm(await call("GET monitors/{id}/config", { id }));
      } catch (err) {
        note(name + ": " + err.message, "error");
      }
    } },
    { label: "Delete…", danger: true, run: () => remove(id, name) },
  ];
}

// menuButton opens the actions of one row. The page has one menu and it is
// outside the table, so an update of the rows leaves it open.
export function menuButton(actions) {
  const button = h("button", { type: "button", class: "more", "aria-haspopup": "menu", onclick: () => openMenu(button, actions()) }, "⋯");
  return button;
}

const menu = document.getElementById("menu");
let opener; // the button that opened the menu last
let openedAt; // the place of that button

function openMenu(button, actions) {
  const name = button.getAttribute("aria-label");
  menu.replaceChildren(h("p", { "aria-hidden": "true" }, name), ...actions.map(({ label, danger, run: act }) =>
    h("button", { type: "button", role: "menuitem", class: danger ? "danger" : "", onclick: () => { menu.hidePopover(); act(); } }, label)));
  menu.setAttribute("aria-label", name);
  menu.showPopover();
  const at = button.getBoundingClientRect();
  const below = at.bottom + menu.offsetHeight + 8 < innerHeight;
  menu.style.left = Math.max(8, at.right - menu.offsetWidth) + "px";
  menu.style.top = (below ? at.bottom + 4 : Math.max(8, at.top - menu.offsetHeight - 4)) + "px";
  opener = button;
  openedAt = at;
  menu.querySelector("button").focus();
}

// The menu stays where it opened. When the page moves its button away, it would
// stand beside another row, so it closes.
function closeWhenAway() {
  const at = opener?.getBoundingClientRect();
  if (at && (Math.abs(at.top - openedAt.top) > 1 || Math.abs(at.right - openedAt.right) > 1)) menu.hidePopover();
}
addEventListener("scroll", closeWhenAway, { capture: true, passive: true });
addEventListener("resize", closeWhenAway);

menu.addEventListener("keydown", (event) => {
  const items = [...menu.querySelectorAll("button")];
  const at = items.indexOf(document.activeElement);
  const to = { ArrowDown: (at + 1) % items.length, ArrowUp: (at - 1 + items.length) % items.length, Home: 0, End: items.length - 1 }[event.key];
  if (to !== undefined) {
    event.preventDefault();
    items[to].focus();
  } else if (event.key === "Tab") menu.hidePopover();
});

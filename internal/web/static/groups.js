// The groups page: the tree, with each group's interval and size.

import { groupActions, menuButton } from "./actions.js";
import { arrange, h, keepFocus, setAttr, setText } from "./dom.js";
import { duration, plural } from "./format.js";
import { groupForm } from "./forms.js";
import { canWrite, groupsByPath, model } from "./model.js";

function groupRow() {
  let group;
  const name = h("th", { scope: "row" });
  const interval = h("td");
  const monitors = h("td", { class: "num" });
  const tags = h("td", { class: "wide" });
  const menu = menuButton(() => groupActions(group));
  return {
    el: h("tr", {}, name, interval, monitors, tags, h("td", { class: "act" }, menu)),
    update(next, path, count) {
      group = next;
      setText(name, path);
      setText(interval, group.interval_ns ? duration(group.interval_ns / 1e6) : group.parent_id ? "From the parent" : "1 min, the default");
      setText(monitors, String(count));
      setText(tags, (group.tags || []).join(", "));
      setAttr(menu, "aria-label", "Actions for " + group.name);
      menu.hidden = !canWrite();
    },
  };
}

export function groupsPage() {
  const rows = new Map(); // group ID -> groupRow
  const add = h("button", { type: "button", class: "primary", onclick: () => groupForm() }, "Add group");
  const count = h("p", { class: "result" });
  const body = h("tbody");
  const el = h("section", { class: "groups-page", hidden: true },
    h("h1", { tabindex: "-1" }, "Groups"),
    h("p", { class: "facts" }, "A monitor without an interval of its own takes it from its group, or from the nearest group above."),
    h("div", { class: "toolbar" }, count, add),
    h("div", { class: "scroll", tabindex: "0", role: "region", "aria-label": "Groups" }, h("table", { class: "plain" },
      h("thead", {}, h("tr", {}, ["Group", "Interval", "Monitors", "Tags"].map((t) => h("th", { scope: "col", class: t === "Monitors" ? "num" : "" }, t)),
        h("th", { scope: "col" }, h("span", { class: "sr" }, "Actions")))),
      body)));

  function update() {
    if (el.hidden) return;
    add.hidden = !canWrite();
    setText(count, plural(model.groups.size, "group"));
    keepFocus(() => arrange(body, groupsByPath().map(([group, path]) => {
      if (!rows.has(group.id)) rows.set(group.id, groupRow());
      const line = rows.get(group.id);
      line.update(group, path, model.rows.filter((r) => r.group_id === group.id).length);
      return line.el;
    })));
  }
  return {
    el,
    title: () => "Groups",
    show() {
      el.hidden = false;
      scrollTo(0, 0);
      update();
    },
    hide() { el.hidden = true; },
    update,
    tick() {},
  };
}

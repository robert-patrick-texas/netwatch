// Helpers for the page. Text from the API only ever becomes a text node or an
// attribute value, never markup, so nothing needs escaping.

const SVG = "http://www.w3.org/2000/svg";

function fill(el, props, children) {
  for (const [key, value] of Object.entries(props || {})) {
    if (value === false || value === undefined || value === null) continue;
    if (key.startsWith("on")) el.addEventListener(key.slice(2), value);
    else if (key === "value" || key === "checked") el[key] = value;
    else el.setAttribute(key, value === true ? "" : value);
  }
  el.append(...children.flat(Infinity).filter((c) => c !== null && c !== undefined && c !== false));
  return el;
}

// h makes an HTML element: h("a", {href: "#/", onclick: f}, "text", child).
export const h = (tag, props, ...children) => fill(document.createElement(tag), props, children);

// s makes an SVG element.
export const s = (tag, props, ...children) => fill(document.createElementNS(SVG, tag), props, children);

// setText and setAttr write only a change, so an update costs little and
// leaves a text selection alone.
export function setText(el, text) {
  if (el.textContent !== text) el.textContent = text;
}
export function setAttr(el, name, value) {
  if (el.getAttribute(name) !== value) el.setAttribute(name, value);
}

// arrange makes nodes the children of parent, in order. It moves only what is
// out of place.
export function arrange(parent, nodes) {
  let at = parent.firstElementChild;
  for (const node of nodes) {
    if (node === at) at = at.nextElementSibling;
    else parent.insertBefore(node, at);
  }
  while (at) {
    const next = at.nextElementSibling;
    at.remove();
    at = next;
  }
}

// keepRows returns a function that shows a list as the rows of body. An item
// that did not change keeps its row, and so a text selection in it. The rows are
// new on a new day, because a time of today has no date.
export function keepRows(body, make) {
  let rows = new Map();
  return (list) => {
    const day = new Date().toDateString();
    rows = new Map(list.map((item) => {
      const key = day + JSON.stringify(item);
      return [key, rows.get(key) || make(item)];
    }));
    arrange(body, [...rows.values()]);
  };
}

// plainTable is a table that scrolls sideways when it has no room. numeric holds
// the places of the columns with numbers.
export const plainTable = (label, columns, numeric, body) => h("div", { class: "scroll", tabindex: "0", role: "region", "aria-label": label },
  h("table", { class: "plain" }, h("thead", {}, h("tr", {}, columns.map((c, i) => h("th", { scope: "col", class: numeric.includes(i) ? "num" : "" }, c)))), body));

// keepFocus runs change and puts the focus back when a move took it. When the
// element is gone, such as the row of a deleted monitor, the content gets it.
export function keepFocus(change) {
  const had = document.activeElement;
  change();
  if (had !== document.activeElement) (had.isConnected ? had : document.getElementById("main")).focus({ preventScroll: true });
}

// announce tells a screen reader, and shows nothing.
export function announce(text) {
  document.getElementById("announce").textContent = text;
}

// note shows the result of an action for a while. An "error", and a "busy" note
// about work that still runs, stay until the next note or a click.
let noteTimer;
export function note(text, kind) {
  const el = document.getElementById("note");
  clearTimeout(noteTimer);
  el.classList.toggle("error", kind === "error");
  el.replaceChildren(
    h("span", {}, text),
    h("button", { type: "button", "aria-label": "Close", onclick: () => el.replaceChildren() }, "×"),
  );
  if (!kind) noteTimer = setTimeout(() => el.replaceChildren(), 6000);
}

// Each state has its own shape, so it never depends on color alone.
const line = { fill: "none", stroke: "currentColor", "stroke-width": 2 };
const SHAPES = {
  healthy: () => s("circle", { cx: 8, cy: 8, r: 4.5, fill: "currentColor" }),
  degraded: () => s("path", { d: "M8 1 15.500 14.500H.5ZM7 6v4h2V6Zm0 5v2h2v-2Z", fill: "currentColor", "fill-rule": "evenodd" }),
  down: () => s("path", { d: "M1 1h14v14H1ZM4.200 5.600 6.600 8l-2.400 2.400 1.400 1.400L8 9.400l2.400 2.400 1.400-1.400L9.400 8l2.400-2.400-1.400-1.400L8 6.600 5.600 4.200Z", fill: "currentColor", "fill-rule": "evenodd" }),
  unknown: () => s("circle", { cx: 8, cy: 8, r: 5, ...line }),
  stale: () => s("path", { d: "M8 2a6 6 0 1 0 .01 0ZM8 4.500V8l2.500 2", ...line, "stroke-width": 1.8 }),
  paused: () => s("path", { d: "M3.500 2.500h3v11h-3Zm6 0h3v11h-3Z", fill: "currentColor" }),
  maintenance: () => s("path", { d: "M8 2 14 8 8 14 2 8Z", ...line }),
};
export function icon(name) {
  return s("svg", { class: "icon " + name, viewBox: "0 0 16 16", "aria-hidden": "true" }, SHAPES[name]());
}

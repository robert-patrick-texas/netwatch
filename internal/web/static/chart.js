// The latency chart: the mean as a line, the lowest to the highest reply as a
// band, and a row of marks for the times when checks failed.

import { h, plainTable, s } from "./dom.js";
import { DAY, HOUR, MINUTE, dateTime, day, latency, shortTime } from "./format.js";

const HEIGHT = 220;
const PAD = { top: 10, right: 12, bottom: 42, left: 58 };
const LOST_ROW = 14; // the height of the row of marks under the plot

// slots adds the API's buckets up to steps of the same length. A time with no
// checks has no slot: it is never drawn as zero.
export function slots(buckets, step) {
  const out = new Map();
  for (const b of buckets) {
    const start = Math.floor(Date.parse(b.start) / step) * step;
    const slot = out.get(start) || { start, sent: 0, ok: 0, lost: 0, sum: 0, min: Infinity, max: 0 };
    out.set(start, slot);
    slot.sent += b.sent;
    slot.ok += b.ok;
    slot.lost += b.lost;
    slot.sum += b.sum_rtt_ns;
    if (b.ok) {
      slot.min = Math.min(slot.min, b.min_rtt_ns);
      slot.max = Math.max(slot.max, b.max_rtt_ns);
    }
  }
  return [...out.values()].sort((a, b) => a.start - b.start).map((slot) => ({ ...slot, mean: slot.ok ? slot.sum / slot.ok : null }));
}

// ticksTo returns round values from 0 to the first one at or above max.
function ticksTo(max) {
  const raw = max / 4;
  const power = 10 ** Math.floor(Math.log10(raw));
  const step = [1, 2, 2.5, 5, 10].map((n) => n * power).find((n) => n >= raw);
  const ticks = [];
  for (let v = 0; v < max + step; v += step) ticks.push(v);
  return ticks;
}

const STEPS = [10 * MINUTE, 20 * MINUTE, 30 * MINUTE, HOUR, 2 * HOUR, 3 * HOUR, 4 * HOUR, 6 * HOUR, 12 * HOUR, DAY, 2 * DAY, 5 * DAY, 7 * DAY];

// timeTicks returns round local times.
function timeTicks(from, to, count) {
  const step = STEPS.find((n) => (to - from) / n <= count) || STEPS.at(-1);
  const zone = new Date(from).getTimezoneOffset() * MINUTE;
  const ticks = [];
  for (let t = Math.ceil((from - zone) / step) * step + zone; t <= to; t += step) ticks.push(t);
  return { ticks, step };
}

const hour = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit" });

// scaleTop keeps one very slow reply from flattening the rest. The axis holds
// every mean and 98 of 100 highest replies, and all of them when they are close.
function scaleTop(points) {
  const highs = points.map((p) => p.max).sort((a, b) => a - b);
  const most = Math.max(...points.map((p) => p.mean), highs[Math.floor((highs.length - 1) * 0.98)]);
  return Math.max(1, highs.at(-1) < 2 * most ? highs.at(-1) : most);
}

// lostText rounds up: one failure in many never reads as 0%.
const lostText = ({ lost, sent }) => `${lost} of ${sent} failed (${Math.ceil((lost / sent) * 1000 - 1e-6) / 10}%)`;

export function latencyChart() {
  const figure = h("div", { class: "chart", tabindex: "0", role: "group", "aria-roledescription": "chart" });
  const tip = h("div", { class: "tip", hidden: true });
  const readout = h("div", { class: "sr", role: "status" });
  const caption = h("p", { class: "caption" });
  const legend = h("ul", { class: "legend" },
    h("li", {}, h("i", { class: "key mean" }), "Mean"),
    h("li", {}, h("i", { class: "key band" }), "Lowest to highest"),
    h("li", {}, h("i", { class: "key lost" }), "Failed checks"));
  const body = h("tbody");
  const table = h("details", { ontoggle: () => fillTable() }, h("summary", {}, "Show as a table"),
    plainTable("Latency table", ["From", "Mean", "Lowest", "Highest", "Failed"], [1, 2, 3, 4], body));
  const el = h("div", {}, legend, figure, caption, table, readout);
  let data; // {points, from, to, step, gap}
  let plot; // what the pointer needs: {x, cursor, dot, y}
  let at = -1;

  function fillTable() {
    if (!table.open || !data) return;
    body.replaceChildren(...data.points.toReversed().map((p) => h("tr", {},
      h("th", { scope: "row" }, dateTime(p.start)),
      h("td", { class: "num" }, latency(p.mean)),
      h("td", { class: "num" }, p.ok ? latency(p.min) : "-"),
      h("td", { class: "num" }, p.ok ? latency(p.max) : "-"),
      h("td", { class: "num" }, p.lost ? lostText(p) : "0"))));
  }

  function draw() {
    const width = figure.clientWidth;
    if (!data || !width) return;
    const { points, from, to, step, gap } = data;
    const measured = points.filter((p) => p.ok);
    plot = null;
    if (!points.length) {
      figure.replaceChildren(h("p", { class: "empty" }, "No result in this time."));
      figure.setAttribute("aria-label", "Latency: no result in this time");
      caption.textContent = "";
      return;
    }
    const bottom = HEIGHT - PAD.bottom;
    const ticks = ticksTo(measured.length ? scaleTop(measured) : 1e6);
    const top = ticks.at(-1);
    const x = (t) => PAD.left + ((t + step / 2 - from) / (to - from)) * (width - PAD.left - PAD.right);
    const y = (v) => bottom - (Math.min(v, top) / top) * (bottom - PAD.top);
    const unit = top >= 1e9 ? [1e9, " s"] : top >= 1e6 ? [1e6, " ms"] : [1e3, " µs"];

    // A run is a stretch with no missing check. The line breaks between runs.
    const runs = [];
    for (const p of points) {
      const last = runs.at(-1)?.at(-1);
      if (p.ok && last && p.start - last.start <= gap) runs.at(-1).push(p);
      else if (p.ok) runs.push([p]);
      else runs.push([]);
    }
    const path = (list, f) => list.map((p) => `${x(p.start).toFixed(1)} ${f(p).toFixed(1)}`).join("L");
    const lines = runs.filter((r) => r.length);
    const long = lines.filter((r) => r.length > 1);
    const mean = long.map((r) => "M" + path(r, (p) => y(p.mean))).join("");
    // A point with no neighbor makes no line, so it gets a dot.
    const alone = lines.filter((r) => r.length === 1).map((r) => "M" + path(r, (p) => y(p.mean)) + "h0").join("");
    const band = long.map((r) => "M" + path(r, (p) => y(p.max)) + "L" + path(r.toReversed(), (p) => y(p.min)) + "Z").join("");
    const mark = Math.max(2, (x(step) - x(0)) - 1);
    const lost = points.filter((p) => p.lost).map((p) => `M${(x(p.start) - mark / 2).toFixed(1)} ${bottom + 5}h${mark.toFixed(1)}v8h-${mark.toFixed(1)}z`).join("");
    const time = timeTicks(from, to, Math.max(2, Math.floor((width - PAD.left) / 90)));

    const cursor = s("path", { class: "cursor", visibility: "hidden" });
    const dot = s("circle", { class: "dot", r: 4, visibility: "hidden" });
    figure.replaceChildren(s("svg", { width, height: HEIGHT, "aria-hidden": "true" },
      ticks.map((v) => [
        s("path", { class: v ? "grid" : "axis", d: `M${PAD.left} ${Math.round(y(v)) + 0.5}H${width - PAD.right}` }),
        s("text", { x: PAD.left - 8, y: y(v) + 4, "text-anchor": "end" }, Number((v / unit[0]).toPrecision(3)) + unit[1]),
      ]),
      time.ticks.map((t) => [t, x(t - step / 2)]).filter(([, px]) => px < width - 28).map(([t, px]) =>
        s("text", { x: px, y: HEIGHT - 6, "text-anchor": "middle" },
          (time.step >= DAY || new Date(t).getHours() + new Date(t).getMinutes() === 0 ? day : hour).format(t))),
      s("path", { class: "band", d: band }),
      s("path", { class: "mean", d: mean }),
      s("path", { class: "mean alone", d: alone }),
      s("path", { class: "lost", d: lost }),
      cursor, dot), tip);
    plot = { x, y, cursor, dot, width };

    const highest = measured.reduce((a, p) => (p.max > (a?.max || 0) ? p : a), null);
    const sent = points.reduce((n, p) => n + p.sent, 0);
    const failed = points.reduce((n, p) => n + p.lost, 0);
    const replies = measured.reduce((n, p) => n + p.ok, 0);
    const text = [
      replies && "Mean " + latency(measured.reduce((n, p) => n + p.sum, 0) / replies),
      highest && "highest " + latency(highest.max) + " at " + shortTime(highest.start) + (highest.max > top ? " (above the chart)" : ""),
      failed ? lostText({ lost: failed, sent }) : "no check failed",
    ].filter(Boolean).join(" · ");
    caption.textContent = text;
    figure.setAttribute("aria-label", "Latency. " + text + ". Use the arrow keys to read each point.");
    if (at >= 0) point(Math.min(at, points.length - 1));
  }

  // point shows the values of one slot, for the pointer and for the keys.
  function point(index, speak) {
    at = index;
    if (!plot || at < 0) {
      tip.hidden = true;
      plot?.cursor.setAttribute("visibility", "hidden");
      plot?.dot.setAttribute("visibility", "hidden");
      return;
    }
    const p = data.points[at];
    const px = plot.x(p.start);
    plot.cursor.setAttribute("d", `M${px} ${PAD.top}V${HEIGHT - PAD.bottom + LOST_ROW}`);
    plot.cursor.setAttribute("visibility", "visible");
    plot.dot.setAttribute("visibility", p.ok ? "visible" : "hidden");
    if (p.ok) {
      plot.dot.setAttribute("cx", px);
      plot.dot.setAttribute("cy", plot.y(p.mean));
    }
    const lines = [
      p.ok && [latency(p.mean), "mean"],
      p.ok && [latency(p.min) + " to " + latency(p.max), "range"],
      [p.lost ? lostText(p) : `${p.sent} OK`, ""],
    ].filter(Boolean);
    tip.replaceChildren(h("div", { class: "when" }, dateTime(p.start)), ...lines.map(([value, name]) => h("div", {}, h("b", {}, value), " " + name)));
    tip.hidden = false;
    const left = px + 12 + tip.offsetWidth > plot.width ? px - 12 - tip.offsetWidth : px + 12;
    tip.style.left = Math.max(0, left) + "px";
    if (speak) readout.textContent = tip.innerText;
  }

  figure.addEventListener("pointermove", (event) => {
    if (!plot) return;
    const px = event.clientX - figure.getBoundingClientRect().left;
    let best = 0;
    data.points.forEach((p, i) => {
      if (Math.abs(plot.x(p.start) - px) < Math.abs(plot.x(data.points[best].start) - px)) best = i;
    });
    point(best);
  });
  figure.addEventListener("pointerleave", () => point(-1));
  figure.addEventListener("blur", () => point(-1));
  figure.addEventListener("keydown", (event) => {
    if (!plot) return;
    const last = data.points.length - 1;
    const to = { ArrowLeft: at < 0 ? last : Math.max(0, at - 1), ArrowRight: at < 0 ? last : Math.min(last, at + 1), Home: 0, End: last }[event.key];
    if (to === undefined) return;
    event.preventDefault();
    point(to, true);
  });
  new ResizeObserver(draw).observe(figure);

  return {
    el,
    update(next) {
      data = next;
      draw();
      fillTable();
    },
    // clear takes the figures of one monitor away before another one shows.
    clear() {
      data = plot = undefined;
      at = -1;
      figure.replaceChildren();
      figure.setAttribute("aria-label", "Latency");
      caption.textContent = readout.textContent = "";
      body.replaceChildren();
    },
  };
}

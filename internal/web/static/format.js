// How values read on the page.

const SECOND = 1000;
const MINUTE = 60 * SECOND;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

// latency takes nanoseconds. No reply has no latency: it is never zero.
export function latency(ns) {
  if (!ns) return "-";
  if (ns < 1e6) return (ns / 1e3).toFixed(0) + " µs";
  if (ns < 1e8) return (ns / 1e6).toFixed(1) + " ms";
  if (ns < 1e9) return (ns / 1e6).toFixed(0) + " ms";
  return (ns / 1e9).toFixed(2) + " s";
}

// duration takes milliseconds and keeps the two largest units.
export function duration(ms) {
  const units = [[DAY, "d"], [HOUR, "h"], [MINUTE, "min"], [SECOND, "s"]];
  let rest = Math.max(0, Math.floor(ms / SECOND) * SECOND);
  const parts = [];
  for (const [size, name] of units) {
    const n = Math.floor(rest / size);
    rest -= n * size;
    if (n) parts.push(n + " " + name);
    else if (parts.length) break;
    if (parts.length === 2) break;
  }
  return parts.join(" ") || "0 s";
}

// percent rounds down, so a result never reads better than it is.
export function percent(ratio, digits = 3) {
  const scale = 10 ** (digits + 2);
  return Number(Math.floor(ratio * scale + 1e-6) / 10 ** digits).toString() + "%";
}

const full = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "medium" });
const day = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" });
const short = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });
const clock = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit", second: "2-digit" });

export const dateTime = (t) => full.format(new Date(t));
export const shortTime = (t) => short.format(new Date(t));
export const clockTime = (t) => clock.format(new Date(t));

// recentTime leaves out the date of today.
export function recentTime(t) {
  const isToday = new Date(t).toDateString() === new Date().toDateString();
  return (isToday ? "" : day.format(new Date(t)) + ", ") + clockTime(t);
}

// isTime is false for the zero time, which the API sends for "never".
export const isTime = (t) => Boolean(t) && !t.startsWith("0001-");

export const plural = (n, one, many = one + "s") => n + " " + (n === 1 ? one : many);

const OUTCOMES = {
  ok: { label: "OK", state: "healthy" },
  degraded: { label: "Degraded", state: "degraded" },
  fail: { label: "Failed", state: "down" },
  timeout: { label: "Timed out", state: "down" },
  error: { label: "Could not run", state: "down" },
};
export const outcome = (name) => OUTCOMES[name] || { label: name || "None", state: "unknown" };

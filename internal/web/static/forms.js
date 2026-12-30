// The settings of a monitor and of a group, as forms.

import { call } from "./api.js";
import { ask, field, select } from "./dialog.js";
import { h, note } from "./dom.js";
import { above, changed, groupsByPath, isRoot } from "./model.js";

const NS = 1e9; // nanoseconds in a second

export const INTERVALS = [[10, "10 s"], [30, "30 s"], [60, "1 min"], [300, "5 min"], [600, "10 min"], [900, "15 min"]];

export const FAMILIES = [["any", "Any"], ["ipv4", "IPv4"], ["ipv6", "IPv6"]];

// TYPES holds what each check needs: an example target, and its parameters as
// [key, label, hint, choices]. open shows the parameters at once: one is
// required. docs/MEASUREMENT.md explains them.
export const TYPES = {
  http: {
    example: "https://example.com/",
    params: [
      ["expect_status", "Expected status", "200 when empty"],
      ["expect_keyword", "Expected text"],
      ["expect_json_path", "Expected JSON path", "Such as status.state"],
      ["expect_json_value", "Expected JSON value"],
      ["method", "Method", "GET when empty"],
      ["header", "Header", "Name: Value"],
      ["authorization", "Authorization"],
      ["content_type", "Content type"],
      ["body", "Body"],
    ],
  },
  icmp: { example: "192.0.2.10", params: [] },
  tcp: { example: "192.0.2.10:443", params: [] },
  tls: {
    example: "example.com:443",
    params: [
      ["warn_days", "Days of warning before expiry", "14 when empty"],
      ["insecure", "Certificate", "", [["", "Must be valid"], ["1", "Accept any"]]],
    ],
  },
  dns: {
    example: "www.example.com",
    params: [
      ["qtype", "Record", "", [["", "A, the default"], ["A", "A"], ["AAAA", "AAAA"], ["ANY", "A and AAAA"], ["CNAME", "CNAME"], ["TXT", "TXT"]]],
      ["server", "DNS server", "The system's when empty"],
      ["expect", "Expected answer"],
    ],
  },
  ssh: { example: "192.0.2.10:22", params: [["expect_banner", "Expected banner text"]] },
  snmp: {
    example: "192.0.2.10",
    open: true,
    params: [
      ["version", "Version", "", [["", "2c, the default"], ["1", "1"], ["2c", "2c"], ["3", "3"]]],
      ["community", "Community", "Versions 1 and 2c"],
      ["username", "User name", "Version 3"],
      ["context", "Context", "Version 3"],
      ["auth_protocol", "Authentication", "Version 3", [["", "None"], ...["MD5", "SHA", "SHA-224", "SHA-256", "SHA-384", "SHA-512"].map((p) => [p, p])]],
      ["auth_password", "Authentication password"],
      ["priv_protocol", "Encryption", "Version 3", [["", "None"], ["DES", "DES"], ["AES", "AES"], ["AES-192", "AES-192"], ["AES-256", "AES-256"], ["AES-192-C", "AES-192, Cisco"], ["AES-256-C", "AES-256, Cisco"]]],
      ["priv_password", "Encryption password"],
      ["oid", "OID", "The uptime when empty"],
      ["expect", "Expected value"],
    ],
  },
};

const splitTags = (text) => text.split(",").map((t) => t.trim()).filter(Boolean);
const number = (name, value, props) => h("input", { type: "number", name, value: String(value), ...props });
const COUNT = { min: 1, max: 1000, required: true }; // the limits of the API
const text = (name, value, props) => h("input", { type: "text", name, value: value || "", autocomplete: "off", spellcheck: "false", ...props });

const groupPairs = () => groupsByPath().map(([g, path]) => [g.id, path]);

// parentSelect leaves out the group itself and what is in it.
function parentSelect(value, group) {
  const isInside = ([id]) => [...above(id)].some((g) => g.id === group?.id);
  return select("parent_id", [...groupPairs().filter((pair) => !isInside(pair)), ["", "None"]], value);
}

const NEW_MONITOR = {
  name: "", type: "http", target: "", ip_family: "any", group_id: "", interval: 0, timeout: 0,
  spread_n: 1, fail_threshold: 3, recover_threshold: 2, params: {}, tags: [],
};

// monitorForm adds a monitor, or edits the one that config describes.
export function monitorForm(config) {
  const old = { ...NEW_MONITOR, ...config };
  old.ip_family ||= "any";
  old.spread_n ||= 1;

  const type = config
    ? h("input", { type: "text", name: "type", value: old.type.toUpperCase(), readonly: true })
    : select("type", Object.keys(TYPES).map((t) => [t, t.toUpperCase()]), old.type);
  const target = text("target", old.target, { required: true });
  const params = h("div", { class: "fields" });
  const extra = h("details", {}, h("summary", {}, "Check settings"), params);
  const chosen = () => (config ? old.type : type.value);
  let controls; // one for each parameter, with the value that it shows first
  const showType = () => {
    const check = TYPES[chosen()];
    target.placeholder = check.example;
    controls = check.params.map(([key, , , choices]) => {
      const value = old.params[key] || "";
      const el = choices ? select("param." + key, choices, value) : text("param." + key, value);
      return { key, el, first: el.value };
    });
    params.replaceChildren(...check.params.map(([, label, hint], i) => field(label, controls[i].el, hint)));
    extra.hidden = !check.params.length;
    extra.open = Boolean(check.open);
  };
  type.addEventListener("change", showType);
  showType();

  ask({
    title: config ? "Edit " + old.name : "Add monitor",
    submit: config ? "Save" : "Add",
    content: [
      field("Name", text("name", old.name, { required: true })),
      field("Type", type, config && "To change the type, add a new monitor."),
      field("Target", target),
      field("Group", select("group_id", groupPairs(), old.group_id || undefined)),
      field("Interval", select("interval", [[0, "From the group"], ...INTERVALS], old.interval / NS)),
      field("Tags", text("tags", old.tags.join(", ")), "Separate with commas"),
      extra,
      h("details", {}, h("summary", {}, "Limits"), h("div", { class: "fields" },
        field("Timeout in seconds", number("timeout", old.timeout ? old.timeout / NS : "", { min: 0, step: "any" }), "The default when empty"),
        field("Probes per interval", number("spread_n", old.spread_n, COUNT)),
        field("Failures before down", number("fail_threshold", old.fail_threshold, COUNT)),
        field("Successes before healthy", number("recover_threshold", old.recover_threshold, COUNT)),
        field("IP version", select("ip_family", FAMILIES, old.ip_family)))),
    ],
    async onSubmit(form) {
      // A field that the user left alone keeps its stored value, which it may
      // not show in full: this input drops line breaks.
      const values = { ...old.params };
      for (const { key, el, first } of controls) {
        if (el.value === first) continue;
        if (el.value) values[key] = el.value;
        else delete values[key];
      }
      const next = {
        name: form.get("name").trim(),
        target: form.get("target").trim(),
        group_id: form.get("group_id"),
        ip_family: form.get("ip_family"),
        interval: form.get("interval") * NS,
        timeout: Math.round(form.get("timeout") * NS),
        spread_n: Number(form.get("spread_n")),
        fail_threshold: Number(form.get("fail_threshold")),
        recover_threshold: Number(form.get("recover_threshold")),
        tags: splitTags(form.get("tags")),
        params: values,
      };
      if (config) {
        const body = Object.fromEntries(Object.entries(next).filter(([k, v]) => JSON.stringify(v) !== JSON.stringify(old[k])));
        if (Object.keys(body).length) await call("PATCH monitors/{id}", { id: config.id, body });
        note("Saved " + next.name + ".");
      } else {
        const added = await call("POST monitors", { body: { ...next, type: type.value } });
        note("Added " + next.name + ". Its first check runs now.");
        call("POST monitors/{id}/check", { id: added.id }).then(changed, (err) => note(next.name + ": " + err.message, "error"));
      }
      changed();
    },
  });
}

// groupForm adds a group, or edits the one given.
export function groupForm(group) {
  const top = group && isRoot(group);
  const seconds = (group?.interval_ns || 0) / NS;
  const oldTags = (group?.tags || []).join(", ");
  const oldParent = group && (group.parent_id || "");
  ask({
    title: group ? "Edit " + group.name : "Add group",
    submit: group ? "Save" : "Add",
    content: [
      !top && field("Name", text("name", group?.name, { required: true })),
      !top && field("Parent", parentSelect(oldParent, group)),
      field("Interval", select("interval", [[0, top ? "1 min, the default" : "From the parent, or 1 min"], ...INTERVALS], seconds), "For each monitor in it without its own"),
      group && field("Tags", text("tags", oldTags), "Separate with commas"),
    ],
    async onSubmit(form) {
      const interval = Number(form.get("interval"));
      const body = {};
      if (!group || interval !== seconds) body.interval = interval ? interval + "s" : "";
      if (group && form.get("tags") !== oldTags) body.tags = splitTags(form.get("tags"));
      if (!top) {
        const name = form.get("name").trim();
        if (name !== group?.name) body.name = name;
        if (form.get("parent_id") !== oldParent) body.parent_id = form.get("parent_id");
      }
      if (!group) await call("POST groups", { body });
      else if (Object.keys(body).length) await call("PATCH groups/{id}", { id: group.id, body });
      note((group ? "Saved " : "Added ") + (body.name || group.name) + ".");
      changed();
    },
  });
}

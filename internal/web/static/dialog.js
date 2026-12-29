// The dialog that every question and form uses.

import { h } from "./dom.js";

// field puts a label on an input, with an optional hint under it. The page
// has one dialog at a time, so the input's name makes a good ID.
export function field(label, input, hint) {
  input.id = "field-" + input.name;
  if (hint) input.setAttribute("aria-describedby", "hint-" + input.name);
  return h("div", { class: "field" }, h("label", { for: input.id }, label), input, hint && h("small", { id: "hint-" + input.name }, hint));
}

// select makes a list from [value, label] pairs. A value that is not in the
// list, such as one from the CLI, joins it: a save must not change it unseen.
export function select(name, pairs, value) {
  const isChosen = ([v]) => String(v) === String(value);
  const all = value === undefined || pairs.some(isChosen) ? pairs : [...pairs, [value, value]];
  return h("select", { name }, all.map((pair) => h("option", { value: pair[0], selected: isChosen(pair) }, pair[1])));
}

// ask opens a dialog. onSubmit gets the form's FormData; when it throws, the
// dialog stays open and shows the message.
export function ask({ title, submit, danger, content, onSubmit }) {
  const error = h("p", { class: "error", role: "alert" });
  const send = h("button", { type: "submit", class: danger ? "danger" : "primary" }, submit);
  const form = h("form", {},
    h("h2", { id: "dialog-title" }, title),
    h("div", { class: "fields" }, content),
    error,
    h("div", { class: "buttons" }, h("button", { type: "button", onclick: () => dialog.close() }, "Cancel"), send));
  const dialog = h("dialog", { "aria-labelledby": "dialog-title" }, form);
  // A browser cannot point at a wrong field in a closed part of the form.
  form.addEventListener("invalid", (event) => event.target.closest("details")?.setAttribute("open", ""), true);
  let busy = false;
  form.addEventListener("submit", async (event) => {
    event.preventDefault();
    if (busy) return;
    busy = true;
    send.classList.add("busy");
    error.textContent = "";
    try {
      await onSubmit(new FormData(form));
      dialog.close();
    } catch (err) {
      error.textContent = err.message;
    } finally {
      busy = false;
      send.classList.remove("busy");
    }
  });
  dialog.addEventListener("close", () => dialog.remove());
  document.body.append(dialog);
  dialog.showModal();
}

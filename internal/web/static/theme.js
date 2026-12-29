// The theme. This is a plain script in the head, so the first paint is right.
// index.html names the light theme for a browser that refuses this script.
(() => {
  const KEY = "netwatch_theme";
  const dark = matchMedia("(prefers-color-scheme: dark)");
  const saved = () => localStorage.getItem(KEY) || "system";
  const apply = () => {
    const name = saved();
    document.documentElement.dataset.theme = name === "system" ? (dark.matches ? "dark" : "light") : name;
  };
  apply();
  dark.addEventListener("change", apply);
  addEventListener("DOMContentLoaded", () => {
    const select = document.getElementById("theme");
    select.value = saved();
    select.addEventListener("change", () => {
      localStorage.setItem(KEY, select.value);
      apply();
    });
  });
})();

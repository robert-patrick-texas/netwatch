const rowsEl = document.getElementById("rows");
const metaEl = document.getElementById("meta");
const filterEl = document.getElementById("filter");
const formMsg = document.getElementById("form-msg");

const SYM = { healthy: "●", degraded: "◐", down: "■", unknown: "○", stale: "◌" };

function fmtRTT(ns) {
  if (!ns) return "—";
  if (ns < 1e6) return (ns / 1e3).toFixed(0) + "µs";
  if (ns < 1e9) return (ns / 1e6).toFixed(1) + "ms";
  return (ns / 1e9).toFixed(2) + "s";
}

function render(rows) {
  const q = (filterEl.value || "").toLowerCase();
  const filtered = rows.filter((r) => {
    const hay = (r.name + " " + r.target + " " + r.type).toLowerCase();
    return !q || hay.includes(q);
  });
  if (!filtered.length) {
    rowsEl.innerHTML = '<p class="empty">No monitors yet. Add one below or via CLI.</p>';
    return;
  }
  rowsEl.innerHTML = filtered.map((r) => {
    const st = r.state || "unknown";
    const badges = [];
    if (r.paused) badges.push('<span class="badge warn">paused</span>');
    if (r.maintenance) badges.push('<span class="badge warn">maint</span>');
    if (r.collector_degraded) badges.push('<span class="badge danger">collector</span>');
    badges.push(`<span class="badge">${r.interval_source || "?"}</span>`);
    badges.push(`<span class="badge">${fmtRTT(r.last_rtt_ns)}</span>`);
    return `<article class="row" tabindex="0">
      <div class="sym ${st}" title="${st}">${SYM[st] || "?"}</div>
      <div>
        <div class="name">${escapeHtml(r.name)} <span class="target">${escapeHtml(r.type)}</span></div>
        <div class="target">${escapeHtml(r.target)}</div>
        <div class="src">${st} · last ${r.last_at ? new Date(r.last_at).toISOString() : "never"} · ${escapeHtml(r.message || "")}</div>
      </div>
      <div class="badges">${badges.join("")}</div>
    </article>`;
  }).join("");
}

function escapeHtml(s) {
  return String(s || "").replace(/[&<>"']/g, (c) => ({ "&":"&amp;","<":"&lt;",">":"&gt;","\"":"&quot;","'":"&#39;" }[c]));
}

async function refresh() {
  try {
    const [health, status] = await Promise.all([
      fetch("/api/v1/health").then((r) => r.json()),
      fetch("/api/v1/status").then((r) => r.json()),
    ]);
    const deg = health.spool_degraded ? " · spool degraded" : "";
    metaEl.textContent = `probes ${health.probe_starts || 0} · workers ${health.active_workers || 0} · missed ${health.missed_work || 0}${deg} · ${new Date().toISOString()}`;
    render(status || []);
  } catch (e) {
    metaEl.textContent = "disconnected · " + e.message;
  }
}

document.getElementById("refresh").addEventListener("click", refresh);
filterEl.addEventListener("input", () => refresh());

document.getElementById("add").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const fd = new FormData(ev.target);
  const body = {
    name: fd.get("name"),
    type: fd.get("type"),
    target: fd.get("target"),
  };
  formMsg.hidden = false;
  try {
    const res = await fetch("/api/v1/monitors", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
    const data = await res.json();
    if (!res.ok) throw new Error(data.error || res.statusText);
    formMsg.className = "msg";
    formMsg.textContent = "Added " + data.id + " — running check…";
    ev.target.reset();
    await fetch("/api/v1/monitors/" + data.id + "/check", { method: "POST" });
    await refresh();
  } catch (e) {
    formMsg.className = "msg err";
    formMsg.textContent = e.message;
  }
});

refresh();

// Prefer SSE with snapshot recovery; fall back to polling.
(function connectSSE() {
  try {
    const es = new EventSource("/api/v1/events");
    let stale = false;
    es.addEventListener("snapshot", (ev) => {
      stale = false;
      const data = JSON.parse(ev.data);
      metaEl.textContent = `live · snapshot ${data.at || ""}`;
      render(data.rows || []);
    });
    es.addEventListener("update", (ev) => {
      stale = false;
      const data = JSON.parse(ev.data);
      metaEl.textContent = `live · ${data.at || new Date().toISOString()}${stale ? " · recovering" : ""}`;
      render(data.rows || []);
    });
    es.addEventListener("stale", () => {
      stale = true;
      metaEl.textContent = "stream stale — reconnecting…";
    });
    es.onerror = () => {
      es.close();
      metaEl.textContent = "SSE disconnected — polling";
      setInterval(refresh, 5000);
    };
  } catch (_) {
    setInterval(refresh, 5000);
  }
})();

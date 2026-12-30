// The web UI against a real daemon, through nginx at https://example.com/netwatch/.
// scripts/test-web.sh runs this in a container.
import assert from "node:assert/strict";
import { execFile, spawn } from "node:child_process";
import http from "node:http";
import { after, before, test } from "node:test";
import { promisify } from "node:util";
import { chromium } from "playwright";

const HOME = "https://example.com/netwatch/";
const DATA = "/tmp/data";
const DAEMON = ["daemon", "--data-dir", DATA, "--http", "127.0.0.1:19850", "--require-auth", "--trusted-proxies", "127.0.0.1/32"];
// A name that would run a script if the page put it into markup.
const NASTY = `<img src=x onerror="document.title='broken'">`;

let daemon;
let fixture;
let browser;
let page;
let status = 200; // what the fixture answers
const secrets = {};
const urls = []; // every address the browser asked for
const problems = []; // every script error and refused resource

// cli runs a netwatch command. It must not block: this process also answers the checks.
const run = promisify(execFile);
const cli = async (...args) => (await run("netwatch", args, { env: { ...process.env, NETWATCH_SOCK: DATA + "/netwatch.sock" } })).stdout;

async function until(what, check) {
  for (const end = Date.now() + 15_000; Date.now() < end; await new Promise((r) => setTimeout(r, 100))) {
    try {
      if (await check()) return;
    } catch {
      // Not yet.
    }
  }
  throw new Error("timed out: " + what);
}

async function startDaemon() {
  daemon = spawn("netwatch", DAEMON, { stdio: ["ignore", "ignore", "inherit"] });
  await until("the daemon answers", () => cli("health"));
}
async function stopDaemon() {
  const gone = new Promise((resolve) => daemon.once("exit", resolve));
  daemon.kill();
  await gone;
}

const row = (name) => page.getByRole("row").filter({ has: page.getByRole("link", { name, exact: true }) });
const field = (name) => page.getByLabel(name, { exact: true });
const button = (name) => page.getByRole("button", { name, exact: true });
const shot = (name) => page.screenshot({ path: `/shots/${name}.png`, fullPage: true });

// The steps share one page, so the first failure skips the rest.
let failed = false;
const step = (name, body) => test(name, async (t) => {
  if (failed) return t.skip("an earlier step failed");
  failed = true;
  await body();
  failed = false;
});

async function signIn(role) {
  await field("Token").fill(secrets[role]);
  await button("Sign in").click();
}
async function act(name, action) {
  await button("Actions for " + name).click();
  await page.getByRole("menuitem", { name: action }).click();
}
// strip says in words what the bars of the last checks show.
const strip = (name) => row(name).getByRole("img").getAttribute("aria-label");
async function addMonitor(fields) {
  await button("Add monitor").click();
  // A long interval, so that hardly a check runs that the test did not ask for.
  await field("Interval").selectOption("15 min");
  for (const [label, value] of Object.entries(fields)) await field(label).fill(value);
  await button("Add").click();
  await row(fields.Name).waitFor();
}

before(async () => {
  fixture = http.createServer((req, res) => res.writeHead(status).end("fixture"));
  await new Promise((resolve) => fixture.listen(8090, "127.0.0.1", resolve));
  await startDaemon();
  for (const role of ["viewer", "operator", "admin"]) secrets[role] = JSON.parse(await cli("token", "create", "--name", role, "--role", role)).secret;
  browser = await chromium.launch({ args: ["--host-resolver-rules=MAP example.com 127.0.0.1"] });
  const context = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 1440, height: 900 }, reducedMotion: "reduce" });
  page = await context.newPage();
  page.setDefaultTimeout(8_000);
  page.on("request", (r) => urls.push(r.url()));
  page.on("pageerror", (e) => problems.push(e.stack));
  page.on("console", (m) => /Content Security Policy|MIME type/.test(m.text()) && problems.push(m.text()));
  page.on("response", (r) => r.status() === 404 && problems.push("404 " + r.url()));
});

after(async () => {
  await browser?.close();
  fixture?.close();
  fixture?.closeAllConnections();
  if (daemon?.exitCode === null) await stopDaemon();
});

step("the address without the last slash leads to the page", async () => {
  await page.goto("https://example.com/netwatch");
  assert.equal(page.url(), HOME);
  await page.getByRole("heading", { name: "Sign in" }).waitFor();
});

step("a wrong token is refused, and a viewer sees no controls that write", async () => {
  await field("Token").fill("nw_wrong");
  await button("Sign in").click();
  await page.getByText("This token is not valid.").waitFor();
  await signIn("viewer");
  await page.getByText("No monitors yet.").waitFor();
  assert.equal(await button("Add monitor").count(), 0);
  await page.getByRole("link", { name: "Groups" }).click();
  await page.getByRole("rowheader", { name: "root" }).waitFor();
  assert.equal(await button("Add group").count(), 0);
  assert.equal(await button("Actions for root").count(), 0);
  await button("Sign out").click();
  assert.equal(await page.evaluate(() => localStorage.getItem("netwatch_token")), null);
  assert.equal(await page.getByRole("rowheader").count(), 0, "data stays on the page after the sign-out");
});

step("an operator adds monitors, and the page shows their real checks", async () => {
  const streams = () => urls.filter((u) => u.endsWith("/events")).length;
  const before = streams();
  await field("Token").fill(secrets.operator);
  await page.evaluate(() => { // a user who presses Enter twice
    const form = document.querySelector(".signin");
    form.requestSubmit();
    form.requestSubmit();
  });
  await page.getByRole("link", { name: "Monitors" }).click();
  await addMonitor({ Name: "web", Target: "http://127.0.0.1:8090/", Tags: "lab, web" });
  await addMonitor({ Name: NASTY, Target: "http://127.0.0.1:8090/" });
  await row("web").getByText("Healthy").waitFor();
  assert.match(await strip("web"), /^Last \d checks?: \d OK$/);
  await page.getByText("none", { exact: true }).waitFor(); // no problems
  assert.doesNotMatch(await page.title(), /broken/);
  assert.equal(streams() - before, 1, "one page has one live stream");
});

step("a monitor that fails moves to the problems, with its reason", async () => {
  status = 503;
  for (let n = 1; n <= 3; n++) {
    await act("web", "Check now");
    await until("check " + n + " shows", async () => Number((await strip("web")).match(/(\d+) failed/)?.[1]) >= n);
  }
  const problem = page.locator(".problems").getByRole("row").filter({ hasText: "web" });
  await problem.getByText("Down").waitFor();
  await problem.getByText(/503/).waitFor();
  assert.equal(await page.evaluate(() => document.activeElement.getAttribute("aria-label")), "Actions for web", "the row kept the focus when it moved");
  await until("the title counts it", async () => (await page.title()).startsWith("1 down"));
  await shot("overview");
});

step("an update leaves an open menu and the focus alone", async () => {
  await button("Actions for web").click();
  const before = urls.length;
  const shown = await strip("web");
  const { monitor_id: id } = JSON.parse(await cli("status", "--json")).find((r) => r.name === "web");
  await cli("check", id);
  await until("the new check shows", async () => (await strip("web")) !== shown);
  assert.equal(await page.evaluate(() => document.activeElement.textContent), "Check now");
  await page.keyboard.press("ArrowDown");
  assert.equal(await page.evaluate(() => document.activeElement.textContent), "Pause");
  await page.keyboard.press("Escape");
  assert.equal(await page.evaluate(() => document.activeElement.getAttribute("aria-label")), "Actions for web");
  assert.equal(urls.length, before, "the update came over the stream, not from a new request");
});

step("the menu names its monitor, and closes when its row moves away", async () => {
  await page.setViewportSize({ width: 1440, height: 260 });
  await button("Actions for web").click();
  const menu = page.locator("#menu");
  await menu.getByText("Actions for web").waitFor();
  await page.mouse.move(10, 200);
  await page.mouse.wheel(0, 60);
  await menu.waitFor({ state: "hidden" });
  await page.setViewportSize({ width: 1440, height: 900 });
});

step("a filter shows what it finds in a closed section too", async () => {
  const section = page.getByRole("button", { name: "root", exact: true });
  await section.click();
  await row(NASTY).waitFor({ state: "detached" });
  await field("Filter").fill("img");
  await row(NASTY).waitFor();
  await section.click(); // for this filter only
  await row(NASTY).waitFor({ state: "detached" });
  await field("Filter").fill("img src");
  await row(NASTY).waitFor();
  await field("Filter").fill("");
  await row(NASTY).waitFor({ state: "detached" });
  await page.reload();
  await row("web").waitFor();
  assert.equal(await row(NASTY).count(), 0, "the section stays closed for the next visit");
  await section.click();
  await row(NASTY).waitFor();
});

step("the filters take text and a state", async () => {
  await field("Filter").fill("lab");
  await page.getByText("1 of 2 shown").waitFor();
  await field("Filter").fill("");
  await page.getByRole("button", { name: /Healthy$/ }).click();
  await page.getByText("1 of 2 shown").waitFor();
  assert.equal(await row("web").count(), 0);
  await page.getByRole("button", { name: /All$/ }).click();
});

step("the page of a monitor has its own address, figures, checks and settings", async () => {
  await page.getByRole("link", { name: "web", exact: true }).click();
  await page.getByRole("heading", { name: "web" }).waitFor();
  assert.match(page.url(), /#\/monitor\/\w+$/);
  await page.reload();
  await page.locator(".tile").nth(1).getByText("Little data:").waitFor();
  await page.locator(".chart svg").waitFor();
  await page.getByText(/\d of \d failed \(\d+/).waitFor();
  const open = page.getByRole("region", { name: "Incidents" }).getByText(/^Open/);
  const length = await open.textContent();
  await until("the length of the open incident grows", async () => (await open.textContent()) !== length);
  assert.ok(await page.getByRole("region", { name: "Recent checks" }).getByRole("row").count() >= 6);
  await page.locator(".settings").getByText("http://127.0.0.1:8090/").waitFor();
  await page.locator(".chart").focus();
  await page.keyboard.press("ArrowLeft");
  await page.locator(".tip").getByText(/failed/).waitFor();
  await shot("monitor");
});

step("a new check leaves a text selection alone", async () => {
  const checks = page.getByRole("region", { name: "Recent checks" }).locator("tbody tr");
  const before = await checks.count();
  await checks.first().locator("td").last().selectText();
  await cli("check", page.url().split("/").at(-1));
  await until("the new check shows", async () => (await checks.count()) === before + 1);
  assert.equal(await page.evaluate(() => String(getSelection())), "127.0.0.1");
});

step("the page of a monitor shows nothing of the one before it", async () => {
  // From a healthy monitor with no incident to one that is down.
  const address = page.url();
  const { monitor_id: id } = JSON.parse(await cli("status", "--json")).find((r) => r.name === NASTY);
  await page.goto(HOME + "#/monitor/" + id);
  await page.getByText("No incidents.").waitFor();
  await page.locator(".tile").first().waitFor();
  await page.locator(".chart svg").waitFor();
  // First the reads do not answer, and then they fail.
  let release;
  const held = new Promise((resolve) => { release = resolve; });
  await page.route(/\/api\/v1\/monitors\//, async (r) => {
    await held;
    return r.fulfill({ status: 500, json: { error: "disk fault" } });
  });
  await page.goto(address);
  await page.getByRole("heading", { name: "web" }).waitFor();
  const wantNothing = async () => {
    for (const part of [".tile", ".chart svg", ".settings dt", ".columns tbody tr"]) assert.equal(await page.locator(part).count(), 0, part);
    assert.equal(await page.locator(".caption").textContent(), "");
    assert.equal(await page.getByText("No incidents.").isVisible(), false, "nobody has read the incidents");
  };
  await wantNothing();
  release();
  await page.getByText(/^(\w+( \w+)?, ){4}\w+( \w+)?: disk fault$/).waitFor(); // the five parts, and the message once
  await wantNothing();
  await page.unrouteAll();
  await page.reload();
});

step("edit, pause, resume and maintenance", async () => {
  status = 200;
  await button("Edit…").click();
  await field("Name").fill("web-1");
  await page.getByText("Limits").click();
  for (const name of ["Probes per interval", "Failures before down", "Successes before healthy"]) {
    const old = await field(name).inputValue();
    await field(name).fill("5000");
    await button("Save").click();
    assert.ok(await field(name).evaluate((el) => el === document.activeElement && el.validity.rangeOverflow), "the browser points at " + name);
    await field(name).fill(old);
  }
  await field("Timeout in seconds").fill("2.5");
  await field("Successes before healthy").fill("1");
  await button("Save").click();
  await page.getByRole("heading", { name: "web-1" }).waitFor();
  await page.locator(".settings").getByText("2.5 s").waitFor();
  await button("Check now").click();
  await page.locator(".titles").getByText("Healthy").waitFor();
  await button("Pause").click();
  await page.locator(".titles").getByText("Paused").waitFor();
  await button("Resume").click();
  await button("Maintenance…").click();
  await field("For").selectOption("30 minutes");
  await button("Start").click();
  await page.locator(".titles").getByText("Maintenance").waitFor();
  await button("End maintenance").click();
  await page.locator(".titles").getByText("Healthy").waitFor();
});

step("a save leaves what the user did not touch as the command line set it", async () => {
  await page.getByRole("link", { name: "Monitors", exact: true }).click();
  const stored = [["dns", "qtype", "txt"], ["http", "expect_keyword", "a\nb"]]; // each type names its monitor
  for (const [name, key, value] of stored) {
    await cli("add", "--name", name, "--type", name, "--target", "127.0.0.1", "--interval", "15m", "--param", key + "=" + value);
  }
  for (const [name, key, value] of stored) {
    await act(name, "Edit…");
    await field("Tags").fill("edited");
    await button("Save").click();
    await page.locator("dialog").waitFor({ state: "detached" });
    const { monitor_id: id } = JSON.parse(await cli("status", "--json")).find((r) => r.name === name);
    const config = JSON.parse(await cli("show", id, "--json"));
    assert.deepEqual(config.tags, ["edited"]);
    assert.deepEqual(config.params, { [key]: value });
    await cli("delete", id, "--yes");
  }
  for (const [name] of stored) await row(name).waitFor({ state: "detached" });

  // A group from the command line or an import has no parent, unless it names one.
  await cli("group", "add", "--name", "Sites");
  await cli("group", "add", "--name", "East", "--parent", "Sites");
  await page.reload(); // the groups come every 15 s
  await page.getByRole("link", { name: "Groups" }).click();
  await page.getByRole("rowheader", { name: "Sites / East" }).waitFor();
  await act("Sites", "Edit…");
  await field("Tags").fill("edited");
  await button("Save").click();
  await page.locator("dialog").waitFor({ state: "detached" });
  const sites = JSON.parse(await cli("group", "list", "--json")).find((g) => g.name === "Sites");
  assert.deepEqual([sites.tags, sites.parent_id], [["edited"], undefined]);
  for (const name of ["East", "Sites"]) await cli("group", "delete", name);
});

step("an SNMP monitor asks for its community, and does not show it again", async () => {
  await page.getByRole("link", { name: "Monitors", exact: true }).click();
  await button("Add monitor").click();
  await field("Name").fill("agent");
  await field("Type").selectOption("SNMP");
  await field("Target").fill("127.0.0.1:1"); // nothing listens there
  await button("Add").click();
  await page.locator("dialog").getByText("the parameter community is required").waitFor();
  await field("Community").fill("s3cret-one"); // in sight, with nothing to unfold
  await shot("snmp-form");
  await button("Add").click();
  await page.locator("dialog").waitFor({ state: "detached" });
  await row("agent").waitFor();
  await act("agent", "Edit…");
  assert.equal(await field("Community").inputValue(), "***");
  await button("Cancel").click();
  const { monitor_id: id } = JSON.parse(await cli("status", "--json")).find((r) => r.name === "agent");
  await cli("delete", id, "--yes");
});

step("a monitor that moves to another server asks for its secrets again", async () => {
  await page.getByRole("link", { name: "Monitors", exact: true }).click();
  await cli("add", "--name", "signed", "--type", "http", "--target", "http://127.0.0.1:8090/", "--interval", "15m", "--param", "authorization=Bearer old");
  await act("signed", "Edit…");
  await field("Target").fill("http://127.0.0.1:8090/a"); // the same server
  await button("Save").click();
  await page.locator("dialog").waitFor({ state: "detached" });
  await act("signed", "Edit…");
  await field("Target").fill("http://localhost:8090/");
  await button("Save").click();
  await page.locator("dialog").getByText("another server: enter these parameters again, or remove them: authorization").waitFor();
  await page.locator("dialog").getByText("Check settings").click();
  await field("Authorization").fill("Bearer new");
  await button("Save").click();
  await page.locator("dialog").waitFor({ state: "detached" });
  const { monitor_id: id } = JSON.parse(await cli("status", "--json")).find((r) => r.name === "signed");
  const config = JSON.parse(await cli("show", id, "--json"));
  assert.deepEqual([config.target, config.params], ["http://localhost:8090/", { authorization: "***" }]);
  await cli("delete", id, "--yes");
  await row("signed").waitFor({ state: "detached" });
});

step("groups: add, use, refuse to delete while in use, delete", async () => {
  await page.getByRole("link", { name: "Groups" }).click();
  await button("Add group").click();
  await field("Name").fill("Lab");
  await field("Interval").selectOption("30 s");
  await button("Add").click();
  await page.getByRole("row", { name: /Lab.*30 s/ }).waitFor();
  await page.getByRole("link", { name: "Monitors" }).click();
  await act("web-1", "Edit…");
  await field("Group").selectOption("Lab");
  await button("Save").click();
  await page.locator("tbody", { has: page.getByRole("button", { name: "Lab" }) }).getByRole("link", { name: "web-1" }).waitFor();
  await page.getByRole("link", { name: "Groups" }).click();
  await act("Lab", "Delete…");
  await button("Delete").click();
  await page.getByRole("dialog").getByText("the group still holds monitors or groups", { exact: true }).waitFor();
  await button("Cancel").click();
  await act("Lab", "Edit…");
  await field("Name").fill("Lab 2");
  await button("Save").click();
  await page.getByRole("row", { name: /Lab 2/ }).waitFor();
});

step("delete asks first, and then takes the monitor away", async () => {
  await page.getByRole("link", { name: "Monitors" }).click();
  await act("web-1", "Delete…");
  await page.getByText(/deletes the monitor and its history/).waitFor();
  await button("Cancel").click();
  assert.equal(await row("web-1").count(), 1);
  await act("web-1", "Delete…");
  await button("Delete").click();
  await row("web-1").waitFor({ state: "detached" });
  await page.getByRole("link", { name: "Groups" }).click();
  await act("Lab 2", "Delete…");
  await button("Delete").click();
  await page.getByRole("rowheader", { name: "Lab 2" }).waitFor({ state: "detached" });
  await page.getByRole("link", { name: "Monitors" }).click();
});

step("the page says when its data is old, and comes back by itself", async () => {
  await stopDaemon();
  await page.getByText(/No connection to netwatch. The data on this page is .* old/).waitFor();
  assert.equal(await row(NASTY).count(), 1, "the last data stays on the page");
  // nginx answers 502 now. What failed comes at once when the daemon is back.
  await row(NASTY).getByRole("link").click();
  await page.getByText(/^(\w+( \w+)?, ){4}\w+( \w+)?: No answer from netwatch\.$/).waitFor();
  await startDaemon();
  await page.getByText(/^Live/).waitFor();
  await page.locator(".tile").first().waitFor();
  await page.locator(".settings").getByText("http://127.0.0.1:8090/").waitFor();
  assert.equal(await page.locator(".monitor-page .error").textContent(), "");
  await page.getByRole("link", { name: "Monitors", exact: true }).click();
});

step("the page says what the daemon could not do", async () => {
  const ping = {
    monitor_id: "a1", name: "ping", type: "icmp", target: "192.0.2.10", state: "stale", last_outcome: "ok", last_at: "2026-01-02T03:04:05Z",
    interval: 60e9, group: "root", tags: [], recent: ["ok", "fail", "not_run"], message: "netwatch may not send pings", collector_degraded: true,
  };
  const back = { ...ping, monitor_id: "a2", name: "back", state: "down", recent: ["fail", "ok"], message: "" };
  const gone = { ...back, monitor_id: "a3", name: "gone", group: "Boston Core", recent: ["fail"], message: "dial tcp 192.0.2.10:8091: connect: connection refused" };
  const rows = `event: snapshot\ndata: ${JSON.stringify({ at: new Date(), rows: [ping, back, gone] })}\n\n`;
  let health = { spool_full: true, spool_rejected: 2, group_problems: 1 };
  await page.route("**/api/v1/health", (r) => r.fulfill({ json: health }));
  await page.route("**/api/v1/events", (r) => r.fulfill({ contentType: "text/event-stream", body: rows }));
  await page.reload();
  await row("ping").getByText("No new result. netwatch may not send pings").waitFor();
  await row("back").getByText("The last check was OK").waitFor();
  assert.equal(await strip("ping"), "Last 3 checks: 1 OK, 1 failed, 1 could not run");
  for (const width of [390, 768, 1081, 1440]) {
    await page.setViewportSize({ width, height: 900 });
    const [has, needs] = await row("gone").locator(".why").evaluate((el) => [el.clientHeight, el.scrollHeight]);
    assert.ok(has > 0 && needs <= has, `the reason is cut off in a window of ${width}px`);
  }
  await shot("problems");
  await page.getByText(/^The spool is full. A new result is lost if/).waitFor();
  await page.getByText(/^1 group with a missing parent/).waitFor();
  await page.getByText(/^2 results set aside/).waitFor();
  await button("Hide").click();
  await page.getByText(/^2 results set aside/).waitFor({ state: "detached" });
  health = { spool_rejected: 1 }; // a new spool counts from 0
  await page.reload();
  await page.getByText(/^1 result set aside/).waitFor();

  await page.route("**/api/v1/events", (r) => r.fulfill({ status: 500, json: { error: "the daemon cannot read its tokens" } }));
  await button("Try now").click();
  await page.getByText(/^netwatch cannot read its data: the daemon cannot read its tokens/).waitFor();
  await page.route("**/api/v1/events", (r) => r.abort());
  await button("Try now").click();
  await page.getByText(/^No connection to netwatch/).waitFor();
  await page.unrouteAll();
  await page.reload();
  await page.getByText(/^Live/).waitFor();
});

step("a monitor's page has no hole and no late answer, and a broken address says so", async () => {
  // The daemon was away, so the 15-minute buckets end 5 hours ago. The 1-minute ones do not.
  const MINUTE = 60_000;
  const end = Math.floor(Date.now() / (15 * MINUTE)) * 15 * MINUTE;
  await page.route("**/buckets?*", (r) => {
    const query = new URL(r.request().url()).searchParams;
    const [step, until] = query.get("kind") === "1m" ? [MINUTE, end] : [15 * MINUTE, end - 300 * MINUTE];
    const list = [];
    for (let t = Math.max(Date.parse(query.get("from")), end - 600 * MINUTE); t < until; t += step) {
      list.push({ start: new Date(t), end: new Date(t + step), sent: 1, ok: 1, lost: 0, sum_rtt_ns: 5e6, min_rtt_ns: 5e6, max_rtt_ns: 5e6 });
    }
    return r.fulfill({ json: list });
  });
  // The first answer, with 20 checks, comes after the one with 100.
  let release;
  const held = new Promise((resolve) => { release = resolve; });
  await page.route("**/monitors/*?limit=*", async (r) => {
    const limit = Number(new URL(r.request().url()).searchParams.get("limit"));
    if (limit === 20) await held;
    const list = Array.from({ length: limit }, (_, i) => ({ id: "c" + i, finished_at: new Date(end), outcome: "ok", sent: 1, ok: 1 }));
    Object.assign(list[0], { outcome: "error", collector_self: true });
    Object.assign(list[1], { outcome: "error" });
    Object.assign(list[2], { sent: 3, ok: 3, rtts_ns: [1e6, 2e6, 6e6] });
    return r.fulfill({ json: list });
  });
  await row(NASTY).getByRole("link").click();
  await page.locator(".chart svg").waitFor();
  assert.equal((await page.locator(".chart .mean").first().getAttribute("d")).match(/M/g).length, 1, "the line has a hole");
  await button("Show more").click();
  const checks = page.getByRole("region", { name: "Recent checks" }).locator("tbody tr");
  await checks.nth(99).waitFor();
  const late = page.waitForResponse(/limit=20$/);
  release();
  await (await late).finished();
  await page.evaluate(() => new Promise(requestAnimationFrame));
  assert.equal(await checks.count(), 100);
  await checks.nth(0).locator(".state.unknown").getByText("Could not run").waitFor(); // not the target's fault
  await checks.nth(1).locator(".state.down").getByText("Error").waitFor();
  await checks.nth(2).getByText("3.0 ms").waitFor(); // the mean, as in the chart
  await page.unrouteAll();

  await page.goto(HOME + "#/monitor/%E0%A4%A");
  await page.reload();
  await page.getByText("This monitor does not exist.").waitFor();
  await page.goto(HOME);
});

step("the target has room at every width", async () => {
  for (const width of [768, 1080, 1081, 1280]) {
    await page.setViewportSize({ width, height: 900 });
    const room = await page.locator(".monitor .target").first().evaluate((el) => el.clientWidth);
    assert.ok(room >= 180, `${room}px in a window of ${width}px`);
  }
});

step("a phone shows all of it with no sideways scroll", async () => {
  await page.setViewportSize({ width: 390, height: 844 });
  let parent = "root";
  for (const name of ["Sites", "Boston", "Boston Core"]) {
    await cli("group", "add", "--name", name, "--parent", parent);
    parent = name;
  }
  for (const hash of ["#/", "#/groups"]) {
    await page.goto(HOME + hash);
    await page.reload(); // the groups come every 15 s
    await page.getByRole("rowheader").first().waitFor();
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), hash + " is wider than the phone");
    assert.ok((await page.locator(".top").boundingBox()).height < 60, "the header has a second line");
    await shot(hash === "#/" ? "phone" : "phone-groups");
  }
  await page.getByRole("rowheader", { name: "Sites / Boston / Boston Core" }).waitFor();
  const [has, needs] = await page.getByRole("region", { name: "Groups" }).evaluate((el) => [el.clientWidth, el.scrollWidth]);
  assert.ok(needs <= has, "the buttons of the groups are cut off");
});

step("a change from elsewhere shows by itself, and a revoked token leads back to the sign-in", async () => {
  await page.clock.install(); // the page asks for the groups every 15 s
  await page.reload();
  await page.getByRole("rowheader", { name: "root" }).waitFor();
  await cli("group", "add", "--name", "Elsewhere");
  await page.clock.fastForward(15_000);
  await page.getByRole("rowheader", { name: "Elsewhere" }).waitFor();

  // A note about work that still runs stays until the result comes.
  const { monitor_id: slow } = JSON.parse(await cli("status", "--json"))[0];
  await cli("edit", slow, "--spread-n", "3");
  let release;
  const held = new Promise((resolve) => { release = resolve; });
  await page.route("**/monitors/*/check", async (r) => {
    await held;
    return r.fulfill({ json: { outcome: "ok", rtts_ns: [1e6, 2e6, 6e6] } });
  });
  await page.getByRole("link", { name: "Monitors", exact: true }).click();
  await until("the edit shows", async () => {
    await act(NASTY, "Check now");
    return /check runs… Its 3 probes take up to 15 min\.$/.test(await page.locator("#note span").textContent());
  });
  await page.clock.fastForward(8_000);
  await page.locator("#note").getByText(/check runs…/).waitFor();
  release();
  await page.locator("#note").getByText(/: OK, 3\.0 ms$/).waitFor();

  const api = async (path, method = "GET") =>
    (await fetch("http://127.0.0.1:19850/api/v1/" + path, { method, headers: { Authorization: "Bearer " + secrets.admin } })).json();
  const { id } = (await api("tokens")).find((t) => t.name === "operator");
  await api("tokens/" + id + "/revoke", "POST");
  await page.clock.fastForward(15_000);
  await page.getByText("Your token is not valid any more.").waitFor();
  assert.equal(await page.getByRole("rowheader").count(), 0);
});

step("every request stayed under the prefix, with no token in an address, and nothing broke", () => {
  assert.deepEqual(urls.filter((u) => u !== "https://example.com/netwatch" && !u.startsWith(HOME)), []);
  assert.deepEqual(urls.filter((u) => /token|nw_/.test(u)), []);
  assert.deepEqual(problems, []);
});

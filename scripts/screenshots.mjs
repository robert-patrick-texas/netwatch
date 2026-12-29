// The pictures in docs/images. scripts/screenshots.sh runs this in a container.
// Nothing is written until every page has passed, so this also checks the web UI.
import { mkdir, writeFile } from "node:fs/promises";
import { BlockList, isIPv4, isIPv6 } from "node:net";
import { homedir } from "node:os";
import { chromium } from "playwright";

const { NETWATCH_URL, NETWATCH_TOKEN, PRIVATE_WORDS } = process.env;
const HOME = NETWATCH_URL.replace(/\/*$/, "/");
const MONITOR = "Google Search"; // its page and its edit form are in the pictures
const MAX_BYTES = 400 * 1024;

const problems = [];
const pictures = new Map(); // file name -> PNG

// ---- What no picture may show

const privateNets = new BlockList();
for (const [net, bits] of [["10.0.0.0", 8], ["100.64.0.0", 10], ["127.0.0.0", 8], ["169.254.0.0", 16], ["172.16.0.0", 12], ["192.168.0.0", 16]]) {
  privateNets.addSubnet(net, bits, "ipv4");
}
for (const [net, bits] of [["::1", 128], ["fc00::", 7], ["fe80::", 10]]) privateNets.addSubnet(net, bits, "ipv6");
const privateWords = ["localhost", ...PRIVATE_WORDS.split(/\s+/).filter(Boolean)];

function privateParts(text) {
  const v4 = (text.match(/\d+(\.\d+){3}/g) || []).filter((a) => isIPv4(a) && privateNets.check(a, "ipv4"));
  // An address can stand right after a label's colon, or before the colon or the full stop of a sentence.
  const v6 = text.split(/[^\da-f:.]+/i).map((a) => a.replace(/^:(?!:)|(?<!:):$|\.$/g, "")).filter((a) => isIPv6(a) && privateNets.check(a, "ipv6"));
  const words = privateWords.filter((w) => new RegExp(`(?<!\\w)${RegExp.escape(w)}(?!\\w)`, "i").test(text));
  return [...v4, ...v6, ...words];
}
// A check that stops working would let an address out unseen, so it is tested at each run.
for (const text of ["10.1.2.3.", "gw:fd00::7", "gw fd00::7: core", "gw fd00::7.", "[::1]:53", "fe80::/10", "::ffff:192.168.0.1", "http://localhost/"]) {
  if (!privateParts(text).length) throw new Error("the search for private addresses misses " + text);
}
if (privateParts("Checked 07:27:45, 8.8.8.8, 2001:db8::1, v1.2.3").length) throw new Error("the search for private addresses finds public ones");

// textOf returns all the text of a page, with the text in its fields.
const textOf = (page) => page.evaluate(() =>
  [document.body.innerText, ...[...document.querySelectorAll("input")].flatMap((e) => [e.value, e.placeholder])].join("\n"));

// wholeRows is the window of the page down to its last table row that fits.
async function wholeRows(page) {
  const { width, height } = page.viewportSize();
  const bottoms = await page.getByRole("row").evaluateAll((rows) => rows.map((r) => r.getBoundingClientRect().bottom));
  return { x: 0, y: 0, width, height: Math.max(...bottoms.filter((b) => b <= height)) };
}

// take keeps a picture of the page, or of one part of it.
async function take(name, page, options = {}, part = page) {
  const before = await textOf(page);
  pictures.set(name, await part.screenshot({ animations: "disabled", ...options }));
  // The page is live, so its text can change while the picture is taken.
  const found = new Set(privateParts(before + "\n" + await textOf(page)));
  if (found.size) problems.push(`${name}: the page shows ${[...found].join(", ")}`);
  for (const text of await page.locator(".banner, .error").allInnerTexts()) if (text) problems.push(`${name}: the page says "${text}"`);
}

// ---- The pages

async function api(path) {
  const res = await fetch(HOME + "api/v1/" + path, { headers: NETWATCH_TOKEN ? { Authorization: "Bearer " + NETWATCH_TOKEN } : {} });
  if (!res.ok) throw new Error(`${path}: ${res.status} ${await res.text()}`);
  return res.json();
}

async function open(browser, address, options) {
  const context = await browser.newContext({ viewport: { width: 1280, height: 800 }, deviceScaleFactor: 2, reducedMotion: "reduce", ...options });
  await context.addInitScript((token) => token && localStorage.setItem("netwatch_token", token), NETWATCH_TOKEN);
  const page = await context.newPage();
  page.setDefaultTimeout(15_000);
  page.on("pageerror", (e) => problems.push(`${address}: ${e.stack}`));
  page.on("console", (m) => m.type() === "error" && problems.push(`${address}: ${m.text()} ${m.location().url}`));
  // The page itself cancels the requests that it does not need any more.
  page.on("requestfailed", (r) => r.failure().errorText !== "net::ERR_ABORTED" && problems.push(`${address}: ${r.failure().errorText} ${r.url()}`));
  await page.goto(HOME + address);
  return page;
}

async function overview(browser, name, options) {
  const page = await open(browser, "#/", options);
  await page.getByRole("link", { name: MONITOR, exact: true }).waitFor();
  await page.getByText(/^Live/).waitFor();
  await take(name, page, { clip: await wholeRows(page) });
}

async function monitor(browser, id) {
  const page = await open(browser, "#/monitor/" + id, { viewport: { width: 1280, height: 970 } });
  await page.locator(".chart svg").waitFor();
  await page.locator(".tile").nth(2).waitFor();
  await page.getByRole("region", { name: "Recent checks" }).getByRole("row").nth(1).waitFor();
  await page.locator(".settings dt").first().waitFor();
  await take("monitor", page, { clip: await wholeRows(page) });
  await page.getByRole("button", { name: "Edit…" }).click();
  await take("edit", page, {}, page.getByRole("dialog"));
}

async function statusPage(browser, slug) {
  const page = await open(browser, "status/" + slug, { viewport: { width: 800, height: 600 } });
  await take("status-page", page, { fullPage: true });
}

// Without this, the image shows the page in a Chinese font that has no bold type.
const FONTS = `<fontconfig>${[["sans-serif", "Liberation Sans"], ["monospace", "Liberation Mono"]]
  .map(([from, to]) => `<match><test name="family"><string>${from}</string></test><edit name="family" mode="assign" binding="same"><string>${to}</string></edit></match>`).join("")}</fontconfig>`;

async function main() {
  const { role } = await api("me");
  if (role === "viewer") throw new Error("the token is for a viewer. The edit form needs an operator.");
  const id = (await api("monitors")).find((m) => m.name === MONITOR)?.monitor_id;
  if (!id) throw new Error(`no monitor "${MONITOR}". Import examples/public-services.yaml first.`);
  const slug = (await api("status-pages")).find((p) => p.public)?.slug;
  if (!slug) throw new Error("no public status page. Make one with: netwatch status-page create --public");

  await mkdir(homedir() + "/.config/fontconfig", { recursive: true });
  await writeFile(homedir() + "/.config/fontconfig/fonts.conf", FONTS);
  const browser = await chromium.launch();
  await Promise.all([
    overview(browser, "overview-light", { colorScheme: "light" }),
    overview(browser, "overview-dark", { colorScheme: "dark" }),
    overview(browser, "phone", { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true }),
    monitor(browser, id),
    statusPage(browser, slug),
  ]);
  await browser.close();
  for (const [name, png] of pictures) if (png.length > MAX_BYTES) problems.push(`${name}: ${png.length >> 10} KB is too large`);
}

// A page that waits in vain has often said why before, so every problem is shown.
await main().catch((err) => problems.push(err.message));
if (problems.length) {
  console.error("No pictures:\n" + problems.join("\n"));
  process.exit(1);
}
for (const [name, png] of pictures) {
  await writeFile(`/out/${name}.png`, png);
  console.log(`${name}.png  ${png.length >> 10} KB`);
}

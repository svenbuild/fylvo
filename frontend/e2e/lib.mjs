// What the browser tests share: a fresh server on an empty data folder, a browser, and the file view.
import { spawn } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { crc32, deflateSync } from "node:zlib";
import puppeteer from "puppeteer-core";

export const BROWSER = process.env.E2E_BROWSER || "chrome";
const PORT = process.env.E2E_PORT || "5402";
const BINARY = path.resolve(process.env.E2E_SERVER || "../release/fylvo-linux-amd64");
export const APP = `http://127.0.0.1:${PORT}`;
const TIMEOUT = 20000;

export const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
export const uri = (p = "") => "cloudreve://my" + (p && "/" + p.split("/").map(encodeURIComponent).join("/"));

// A program on the PATH, unless the environment variable names it.
function program(variable, names) {
  if (process.env[variable]) return process.env[variable];
  for (const dir of process.env.PATH.split(":")) {
    for (const name of names) if (fs.existsSync(path.join(dir, name))) return path.join(dir, name);
  }
  throw new Error(`${names.join(" or ")} is not on the PATH, set ${variable}`);
}

export async function startServer({ binary = BINARY, port = PORT, dir } = {}) {
  dir ??= fs.mkdtempSync(path.join(os.tmpdir(), "fylvo-e2e-"));
  const url = `http://127.0.0.1:${port}`;
  const answers = () =>
    fetch(url + "/api/v4/site/ping").then(
      () => true,
      () => false,
    );
  if (await answers()) throw new Error(`Something else listens on port ${port}`);
  fs.mkdirSync(path.join(dir, "data"), { recursive: true });
  fs.writeFileSync(path.join(dir, "data", "conf.ini"), `[System]\nMode = master\nListen = 127.0.0.1:${port}\n`);
  const logFile = path.join(dir, "server.log");
  const log = fs.openSync(logFile, "a");
  // The server keeps its data next to its program.
  const copy = path.join(dir, "fylvo");
  fs.copyFileSync(binary, copy, fs.constants.COPYFILE_FICLONE);
  const child = spawn(copy, { cwd: dir, stdio: ["ignore", log, log] });
  let ended = false;
  const exit = new Promise((resolve) => child.once("exit", resolve)).then(() => (ended = true));
  const start = performance.now();
  while (!(await answers())) {
    if (ended || performance.now() - start > 60000) {
      child.kill();
      throw new Error("The server did not start:\n" + fs.readFileSync(logFile, "utf8").slice(-2000));
    }
    await sleep(10);
  }
  return { dir, url, startMs: performance.now() - start, stop: () => (child.kill(), exit) };
}

export const launch = () =>
  puppeteer.launch({
    browser: BROWSER,
    executablePath:
      BROWSER == "firefox"
        ? program("FIREFOX", ["firefox"])
        : program("CHROME", ["google-chrome", "chromium", "chromium-browser"]),
    headless: true,
    protocolTimeout: 120000,
    args: BROWSER == "firefox" ? [] : ["--no-first-run", "--lang=en-US", "--disable-background-networking"],
    extraPrefsFirefox: { "intl.accept_languages": "en-US" },
  });

// An account that talks to the server directly, to prepare and to check what the browser did.
export class Account {
  constructor(email, password, url = APP) {
    Object.assign(this, { email, password, url });
  }
  async call(method, p, body) {
    const raw = Buffer.isBuffer(body);
    const res = await fetch(this.url + "/api/v4" + p, {
      method,
      headers: {
        ...(this.login && { Authorization: "Bearer " + this.login.token.access_token }),
        "Content-Type": raw ? "application/octet-stream" : "application/json",
      },
      body: raw || body === undefined ? body : JSON.stringify(body),
    });
    return res.json();
  }
  async api(method, p, body) {
    const res = await this.call(method, p, body);
    if (res.code !== 0) throw new Error(`${method} ${p}: ${JSON.stringify(res)}`);
    return res.data;
  }
  register() {
    return this.api("POST", "/user", { email: this.email, password: this.password, language: "en-US" });
  }
  async signIn() {
    this.login = undefined;
    this.login = await this.api("POST", "/session/token", { email: this.email, password: this.password });
    return this;
  }
  folder(p) {
    return this.api("POST", "/file/create", { uri: uri(p), type: "folder" });
  }
  put(p, content) {
    return this.api("PUT", `/file/content?uri=${encodeURIComponent(uri(p))}`, Buffer.from(content));
  }
  list(address) {
    const full = address.includes("://") ? address : uri(address);
    return this.api("GET", `/file?uri=${encodeURIComponent(full)}&page_size=200`);
  }
  async names(address) {
    return (await this.list(address)).files.map((f) => f.name).sort();
  }
  async content(p) {
    const { urls } = await this.api("POST", "/file/url", { uris: [uri(p)], download: true });
    return Buffer.from(await (await fetch(new URL(urls[0].url, this.url))).arrayBuffer());
  }
  // What the web app keeps of a sign-in. Text and pictures open without the question which viewer.
  get session() {
    const id = this.login.user.id;
    const settings = { open_with_txt: "monaco", open_with_png: "image" };
    return JSON.stringify({ current: id, sessions: { [id]: { ...this.login, settings } }, anonymousSettings: {} });
  }
}

// Where a visible text is: in the file view (not in the side bar), or in the given elements. "free": nothing covers it.
const findText = (text, scope) => {
  // While a new page loads there is no body yet.
  for (const root of scope ? document.querySelectorAll(scope) : [document.body].filter(Boolean)) {
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let t; (t = walker.nextNode()); ) {
      const parent = t.parentElement;
      if (t.nodeValue != text || parent.closest("script,style,.MuiTooltip-popper")) continue;
      const range = document.createRange();
      range.selectNodeContents(t);
      const r = range.getBoundingClientRect();
      // Without a scope: not the side bar.
      if (!r.width || !r.height || (!scope && r.x < 240)) continue;
      const x = r.x + Math.min(r.width / 2, 12);
      const y = r.y + r.height / 2;
      const hit = document.elementFromPoint(x, y);
      return { x, y, left: r.x, free: !!hit && (hit.contains(parent) || parent.contains(hit)) };
    }
  }
  return null;
};

// One page of one account (null: not signed in), and what a person does in it.
export class Tab {
  static async open(browser, account, start = "") {
    const tab = new Tab();
    tab.context = await browser.createBrowserContext();
    tab.page = await tab.context.newPage();
    tab.page.setDefaultTimeout(TIMEOUT);
    tab.errors = [];
    tab.page.on("pageerror", (e) => tab.errors.push(String(e.stack ?? e)));
    await tab.page.setViewport({ width: 1440, height: 900 });
    await tab.page.evaluateOnNewDocument(
      (session) => {
        if (!location.protocol.startsWith("http")) return;
        if (session && !localStorage.getItem("cloudreve_session")) localStorage.setItem("cloudreve_session", session);
        localStorage.setItem("i18nextLng", "en-US");
      },
      account ? account.session : null,
    );
    await tab.go(start);
    return tab;
  }
  // A folder of "My files", or an address of the server.
  go(p) {
    const address = /^(\/|http)/.test(p) ? p : "/home?path=" + encodeURIComponent(uri(p));
    return this.page.goto(new URL(address, APP).href, { waitUntil: "domcontentloaded" });
  }
  close() {
    return this.context.close();
  }
  wait(fn, ...args) {
    return this.page.waitForFunction(fn, { polling: 50 }, ...args);
  }
  // Where the text is, as soon as it stands still and nothing covers it.
  async at(text, scope = null) {
    const end = Date.now() + TIMEOUT;
    for (let last = null; Date.now() < end; await sleep(60)) {
      // While another page loads (after a sign-in), nothing is there.
      const now = await this.page.evaluate(findText, text, scope).catch((e) => {
        if (/context|discarded|no such frame/i.test(e.message)) return null;
        throw e;
      });
      if (now?.free && last && now.x == last.x && now.y == last.y) return now;
      last = now;
    }
    throw new Error(`"${text}"${scope ? " in " + scope : ""} did not appear`);
  }
  has(text, scope = null) {
    return this.page.evaluate(findText, text, scope).then(Boolean);
  }
  gone(text, scope = null) {
    return this.wait(`!(${findText})(${JSON.stringify(text)}, ${JSON.stringify(scope)})`);
  }
  async click(text, scope, options) {
    const p = await this.at(text, scope);
    await this.page.mouse.click(p.x, p.y, options);
  }
  menu(text) {
    return this.click(text, "[role=menuitem]");
  }
  button(text) {
    return this.click(text, ".MuiDialog-root button");
  }
  async keys(modifier, key) {
    await this.page.keyboard.down(modifier);
    await this.page.keyboard.press(key);
    await this.page.keyboard.up(modifier);
  }
  // Replaces the text of the focused field.
  async fill(text) {
    await this.keys("Control", "a");
    await this.page.keyboard.type(text);
  }
  // An entry of the menu of the empty part of the file view, and of the menu of a file.
  async background(item) {
    // The menu before closes first, and until the folder is there, a click opens nothing.
    const open = () =>
      [...document.querySelectorAll("[role=menuitem]")].some((e) => e.checkVisibility({ visibilityProperty: true }));
    await this.wait(`!(${open})()`);
    for (let i = 0; i < 40 && !(await this.page.evaluate(open)); i++) {
      await this.page.mouse.click(1000, 780, { button: "right" });
      await sleep(250);
    }
    await this.menu(item);
  }
  async select(name, item) {
    await this.click(name, null, { button: "right" });
    await this.menu(item);
  }
  // The box (or icon) left of a name.
  async box(name) {
    const p = await this.at(name);
    return { x: p.left - 20, y: p.y };
  }
}

// A PNG picture, the color of each pixel from a function.
export const png = (width, height, color) => {
  const part = (type, data) => {
    const body = Buffer.concat([Buffer.from(type), data]);
    const out = Buffer.alloc(body.length + 8);
    out.writeUInt32BE(data.length, 0);
    body.copy(out, 4);
    out.writeUInt32BE(crc32(body), body.length + 4);
    return out;
  };
  const header = Buffer.alloc(13);
  header.writeUInt32BE(width, 0);
  header.writeUInt32BE(height, 4);
  header.set([8, 2], 8);
  const rows = Buffer.alloc((width * 3 + 1) * height);
  for (let y = 0; y < height; y++)
    for (let x = 0; x < width; x++) rows.set(color(x, y), y * (width * 3 + 1) + 1 + x * 3);
  const signature = Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]);
  return Buffer.concat([
    signature,
    part("IHDR", header),
    part("IDAT", deflateSync(rows)),
    part("IEND", Buffer.alloc(0)),
  ]);
};

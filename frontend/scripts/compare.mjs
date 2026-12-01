// Measures two server programs against each other, the way a person sees it: a step ends with the first frame in
// which what was waited for is really visible (not covered, not see-through), not with a request or an event.
// Each round starts old and new one after the other, in turn the one or the other first, on copies of the same data
// and with a new browser. Shows the median of each step, and how often the new one was slower. Needs an idle computer.
//
// Usage: cd frontend && node scripts/compare.mjs <old program> <new program> [--rounds 10] [--files 1000] [--out file]
// Settings: CHROME (default on the PATH), E2E_PORT.
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { Account, APP, launch, png, sleep, startServer, uri } from "../e2e/lib.mjs";

const args = process.argv.slice(2);
const opt = (name, fallback) => (args.includes("--" + name) ? args[args.indexOf("--" + name) + 1] : fallback);
const [oldProgram, newProgram] = args.map((a) => path.resolve(a));
const rounds = +opt("rounds", 10);
const files = +opt("files", 1000);
const photos = 12;
const work = fs.mkdtempSync(path.join(os.tmpdir(), "fylvo-compare-"));
const user = new Account("perf@example.com", "password-of-perf");

// Runs in the page. Is there this text, right of the side bar, for a person to see?
const textShown = (text) => {
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  for (let t; (t = walker.nextNode()); ) {
    if (t.nodeValue != text) continue;
    const range = document.createRange();
    range.selectNodeContents(t);
    const r = range.getBoundingClientRect();
    if (!r.width || r.x < 240 || r.top < 90 || r.bottom > innerHeight) continue;
    const hit = document.elementFromPoint(r.x + Math.min(r.width / 2, 12), r.y + r.height / 2);
    if (!hit || !(hit.contains(t.parentElement) || t.parentElement.contains(hit))) continue;
    let opacity = 1;
    for (let e = t.parentElement; e; e = e.parentElement) opacity *= +getComputedStyle(e).opacity;
    if (opacity > 0.5) return true;
  }
  return false;
};
// All thumbnails on the screen.
const thumbnailsShown = (n) => {
  const images = [...document.querySelectorAll("#root img")].filter((i) => {
    const r = i.getBoundingClientRect();
    return r.width > 60 && r.top < innerHeight;
  });
  return images.length >= n && images.every((i) => i.complete && i.naturalWidth && +getComputedStyle(i).opacity > 0.5);
};
// The picture itself (not its thumbnail), in the middle of the screen. Photo n is 1600 + n pixels wide.
const photoShown = (n) =>
  [...document.querySelectorAll(".PhotoView-Portal img")].some((i) => {
    const r = i.getBoundingClientRect();
    return i.naturalWidth == 1600 + n && r.width > 0 && Math.abs(r.x + r.width / 2 - innerWidth / 2) < 2;
  });
const fieldShown = (selector) => {
  const r = document.querySelector(selector)?.getBoundingClientRect();
  return !!r && document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2) == document.querySelector(selector);
};

// Notes the time of the frame after the one in which the condition held.
const watch = (condition, arg) => `(() => {
  window.__shown = undefined;
  const id = (window.__watch = {});
  const look = () => {
    if (window.__watch != id) return;
    if (document.body && (${condition})(${JSON.stringify(
      arg,
    )})) requestAnimationFrame(() => (window.__shown = Date.now()));
    else requestAnimationFrame(look);
  };
  requestAnimationFrame(look);
})()`;

async function measure(program, dir) {
  const result = {};
  const server = await startServer({ binary: program, dir });
  result["server start"] = server.startMs;
  const browser = await launch();
  try {
    await user.signIn();
    const open = async (signedIn) => {
      const page = await (await browser.createBrowserContext()).newPage();
      await page.setViewport({ width: 1440, height: 900 });
      await page.evaluateOnNewDocument((session) => {
        if (session && !localStorage.getItem("cloudreve_session")) localStorage.setItem("cloudreve_session", session);
        localStorage.setItem("i18nextLng", "en-US");
      }, signedIn && user.session);
      return page;
    };
    const shown = async (page) =>
      (await page.waitForFunction(() => window.__shown, { polling: 20, timeout: 60000 })).jsonValue();
    // A page load, and a step within the page.
    const load = async (name, page, address, condition, arg) => {
      const { identifier } = await page.evaluateOnNewDocument(watch(condition, arg));
      const start = Date.now();
      await page.goto(APP + address, { waitUntil: "domcontentloaded" });
      result[name] = (await shown(page)) - start;
      await page.removeScriptToEvaluateOnNewDocument(identifier);
      await sleep(1500);
    };
    const step = async (name, page, act, condition, arg, pause = 1200) => {
      await page.evaluate(watch(condition, arg));
      const start = Date.now();
      await act();
      result[name] = (await shown(page)) - start;
      await sleep(pause);
    };
    const click = async (page, text, count = 1) => {
      // Away from names, so that no tooltip covers them.
      await page.mouse.move(1430, 890);
      await page.waitForFunction(`(${textShown})(${JSON.stringify(text)})`, { polling: 50 });
      const at = await page.evaluate((wanted) => {
        const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
        for (let t; (t = walker.nextNode()); ) {
          const r = t.parentElement.getBoundingClientRect();
          if (t.nodeValue == wanted && r.x >= 240 && r.top >= 90)
            return [r.x + Math.min(r.width / 2, 12), r.y + r.height / 2];
        }
      }, text);
      return () => page.mouse.click(...at, { count });
    };
    const folder = (p) => "/home?path=" + encodeURIComponent(uri(p));

    const visitor = await open(false);
    await load("sign-in page, nothing cached", visitor, "/session", fieldShown, "#email");
    await visitor.close();

    let page = await open(true);
    await load("file list, nothing cached", page, folder(""), textShown, "photos");
    // The service worker stores the app for the next load.
    await sleep(6000);
    await load("file list, reload", page, folder(""), textShown, "photos");
    await step(`open a folder of ${files} files`, page, await click(page, "many"), textShown, "file-0001.txt");
    await step("back", page, () => page.evaluate(() => history.back()), textShown, "photos");
    await step("photos: names", page, await click(page, "photos"), textShown, "photo-1.png", 0);
    await step("photos: thumbnails, after the names", page, async () => {}, thumbnailsShown, photos);
    await step("open a photo", page, await click(page, "photo-1.png", 2), photoShown, 1);
    await step("next photo", page, () => page.keyboard.press("ArrowRight"), photoShown, 2);
    await page.close();

    page = await open(true);
    await page.goto(APP + folder("uploads"), { waitUntil: "domcontentloaded" });
    await page.waitForFunction(`(${textShown})("here.txt")`, { polling: 50 });
    await sleep(1500);
    const name = `upload-${Date.now()}.txt`;
    const file = path.join(work, name);
    fs.writeFileSync(file, "x");
    await page.mouse.click(1000, 780, { button: "right" });
    await page.waitForFunction(`(${textShown})("Upload files")`, { polling: 50 });
    // The menu grows into its place.
    await sleep(500);
    const item = await click(page, "Upload files");
    const [chooser] = await Promise.all([page.waitForFileChooser(), item()]);
    // The file shows up before it is there. It counts when the list that was loaded after the upload is shown.
    let uploaded = false;
    const listed = (r) => {
      if (/\/file\/upload\/[^/?]+\/\d/.test(r.url())) uploaded = true;
      else return uploaded && /\/api\/v4\/file\?/.test(r.url());
    };
    const start = Date.now();
    await Promise.all([page.waitForResponse(listed, { timeout: 60000 }), chooser.accept([file])]);
    await page.evaluate(watch(textShown, name));
    result["upload a small file, until listed"] = (await shown(page)) - start;
  } finally {
    await browser.close();
    await server.stop();
  }
  return result;
}

async function populate(program, dir) {
  const server = await startServer({ binary: program, dir });
  try {
    await user.register();
    await user.signIn();
    await user.api("PATCH", "/admin/settings", { settings: { siteURL: APP } });
    for (const name of ["many", "photos", "uploads"]) await user.folder(name);
    await user.put("uploads/here.txt", "x");
    for (let i = 1; i <= files; i++) {
      const address = uri(`many/file-${String(i).padStart(4, "0")}.txt`);
      await user.api("POST", "/file/create", { uri: address, type: "file" });
    }
    for (let n = 1; n <= photos; n++) {
      await user.put(
        `photos/photo-${n}.png`,
        png(1600 + n, 1200, (x, y) => [(x * n) >> 4, y >> 3, (x ^ y) >> 4]),
      );
      await user.api("GET", "/file/thumb?uri=" + encodeURIComponent(uri(`photos/photo-${n}.png`)));
    }
    const view = { page_size: 100, order: "name", order_direction: "asc", thumbnail: true, gallery_width: 220 };
    for (const name of ["", "many", "uploads", "photos"]) {
      await user.api("PATCH", "/file/view", {
        uri: uri(name),
        view: { ...view, view: name == "photos" ? "grid" : "list" },
      });
    }
  } finally {
    await server.stop();
  }
}

if (!oldProgram || !newProgram) throw new Error("Usage: compare.mjs <old program> <new program> [--rounds 10]");
const median = (values) => [...values].sort((a, b) => a - b)[values.length >> 1];
const all = { old: {}, new: {} };
try {
  const seed = path.join(work, "seed");
  fs.mkdirSync(seed);
  await populate(oldProgram, seed);
  const programs = { old: oldProgram, new: newProgram };
  for (const which of ["old", "new"]) fs.cpSync(seed, path.join(work, which), { recursive: true });
  for (let i = 0; i < rounds; i++) {
    for (const which of i % 2 ? ["new", "old"] : ["old", "new"]) {
      const result = await measure(programs[which], path.join(work, which));
      for (const [name, ms] of Object.entries(result)) (all[which][name] ??= []).push(Math.round(ms));
    }
    process.stderr.write(`round ${i + 1}/${rounds} done\n`);
  }
} finally {
  fs.rmSync(work, { recursive: true });
}
console.log("ms (median)".padEnd(40), "   old", "   new", "  diff", " new slower");
for (const [name, before] of Object.entries(all.old)) {
  const after = all.new[name];
  const [a, b] = [median(before), median(after)];
  const slower = after.filter((ms, i) => ms > before[i]).length;
  const percent = (a ? Math.round((b / a - 1) * 100) : 0) + "%";
  console.log(
    name.padEnd(40),
    String(a).padStart(6),
    String(b).padStart(6),
    percent.padStart(6),
    `${slower}/${rounds}`.padStart(11),
  );
}
if (opt("out")) fs.writeFileSync(opt("out"), JSON.stringify(all));

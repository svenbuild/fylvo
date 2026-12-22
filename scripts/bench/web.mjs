// Measures the web app of server programs in headless Chromium, in a folder with 10 000 photos: the whole time
// of a step, how long the page was held up in it (the part of each task above 50 ms) and its longest task.
// Data, rounds and arguments as in server.mjs.
//
// Usage: node scripts/bench/web.mjs --old <program> --new <program> --seed <program> --chrome <chrome-headless-shell>
//        [--shots <folder>]: keeps a picture of the page when a step fails
import { createRequire } from "node:module";
import { pathToFileURL } from "node:url";
import { api, compare, opt, uri, url, user } from "./lib.mjs";

const require = createRequire(new URL("../../frontend/package.json", import.meta.url));
const { default: puppeteer } = await import(pathToFileURL(require.resolve("puppeteer-core")).href);

const photos = +opt("files", 100000) / 10;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function open(s) {
  const login = await api("POST", "/session/token", user);
  const id = login.user.id;
  const session = {
    current: id,
    sessions: { [id]: { ...login, settings: { used_tags: { bench: "#2ec4b6" } } } },
    anonymousSettings: {},
  };
  s.page = await s.browser.newPage();
  await s.page.setViewport({ width: 1440, height: 900 });
  await s.page.evaluateOnNewDocument((value) => {
    localStorage.setItem("cloudreve_session", value);
    localStorage.setItem("i18nextLng", "en-US");
    window.tasks = [];
    new PerformanceObserver((l) => l.getEntries().forEach((e) => window.tasks.push(e.duration))).observe({
      type: "longtask",
      buffered: true,
    });
  }, JSON.stringify(session));
  await s.page.evaluateOnNewDocument(`window.scrolled = ${scrolled}; window.shown = ${shown};`);
  await s.page.goto(`${url}/home?path=${encodeURIComponent(uri("Camera"))}`);
  await s.page.waitForSelector("[data-rect-id]", { timeout: 60000 });
  await s.page.waitForNetworkIdle({ idleTime: 500, timeout: 60000 });
}

const selected = (n) => document.body.innerText.includes(`${n} selected`);
const press = async (page, ...keys) => {
  for (const key of keys) await page.keyboard.down(key);
  for (const key of keys.reverse()) await page.keyboard.up(key);
};

// How far down the photos are scrolled.
const scrolled = () => {
  for (let e = document.querySelector("[data-rect-id]"); e; e = e.parentElement)
    if (/auto|scroll/.test(getComputedStyle(e).overflowY)) return e.scrollTop;
};
// The photos in view, how many of them are loaded, and how many photos the page has.
const shown = () => {
  const inView = [...document.querySelectorAll("[data-rect-id]")].filter((e) => {
    const r = e.getBoundingClientRect();
    return r.top < innerHeight && r.bottom > 0 && r.width > 60;
  });
  const loaded = inView.filter((e) => [...e.querySelectorAll("img")].some((i) => i.complete && i.naturalWidth));
  return {
    photos: inView.length,
    loaded: loaded.length,
    drawn: document.querySelectorAll("[data-rect-id]").length,
  };
};
const card = (i) => `[data-rect-id="${i}"]`;
const middle = async (page, selector) => {
  const { x, y, width, height } = await (await page.waitForSelector(selector, { visible: true })).boundingBox();
  return [x + width / 2, y + height / 2];
};

// Runs a step and keeps what the page did meanwhile for the rows below it.
const watched = (key, action) => async (i, s) => {
  await s.page.evaluate(() => (window.tasks.length = 0));
  const start = performance.now();
  try {
    await action(s);
  } catch (e) {
    e.message += " " + JSON.stringify(await s.page.evaluate(() => ({ at: scrolled(), ...shown() })));
    if (opt("shots")) await s.page.screenshot({ path: `${opt("shots")}/${key}.png` });
    throw e;
  }
  const ms = performance.now() - start;
  await sleep(200);
  const tasks = await s.page.evaluate(() => window.tasks);
  s[key] = { held: tasks.reduce((sum, t) => sum + t - 50, 0), longest: Math.max(0, ...tasks) };
  return ms;
};
const rows = (name, key, action, before) => [
  [name, 1, watched(key, action), before && ((i, s) => before(s))],
  [`${name}: page held up`, 1, (i, s) => s[key].held],
  [`${name}: longest task`, 1, (i, s) => s[key].longest],
];

await compare(
  [
    ...rows(`load and select all ${photos} photos`, "all", async ({ page }) => {
      await press(page, "Control", "a");
      await page.waitForFunction(selected, { timeout: 170000, polling: 50 }, photos);
    }),
    ...rows(
      `tag 100 of ${photos} loaded photos`,
      "tag",
      async ({ page }) => {
        await page.mouse.click(...(await middle(page, card(99))), { button: "right" });
        const menu = await page.waitForSelector(".MuiMenu-root ::-p-text(Tags)", { visible: true });
        await menu.hover();
        await (
          await page.waitForSelector(".MuiMenu-root ::-p-text(bench)", {
            visible: true,
          })
        ).click();
        // Shown on the photo.
        await page.waitForFunction(
          (c) => document.querySelector(c)?.innerText.includes("bench"),
          { timeout: 60000, polling: 50 },
          card(98),
        );
      },
      async ({ page }) => {
        await press(page, "Escape");
        await page.mouse.click(...(await middle(page, card(0))));
        await page.evaluate((c) => {
          const scroller = document.querySelector(c).closest("[style*=overflow], .MuiBox-root[class]");
          for (let e = scroller; e; e = e.parentElement)
            if (/auto|scroll/.test(getComputedStyle(e).overflowY)) return (e.scrollTop = 900);
        }, card(0));
        while (!(await page.$(card(99)))) {
          await page.mouse.wheel({ deltaY: 300 });
          await sleep(100);
        }
        await page.$eval(card(99), (e) => e.scrollIntoView({ block: "center" }));
        await sleep(500);
        await page.keyboard.down("Shift");
        await page.mouse.click(...(await middle(page, card(99))));
        await page.keyboard.up("Shift");
        await page.waitForFunction(selected, { timeout: 30000, polling: 50 }, 100);
      },
    ),
    // One turn of the mouse wheel every 50 ms.
    ...rows(
      `scroll past 1 000 photos with ${photos} loaded`,
      "scroll",
      async ({ page }) => {
        await page.mouse.move(900, 500);
        const before = await page.evaluate(() => scrolled());
        for (let i = 0; i < 100; i++) {
          await page.mouse.wheel({ deltaY: 300 });
          await sleep(50);
        }
        // Both versions must end at the same place and show the same photos.
        await page.waitForFunction((to) => scrolled() >= to, { timeout: 60000, polling: 50 }, before + 30000 - 1);
        await page.waitForFunction(
          () => {
            const { photos, loaded } = shown();
            return photos > 10 && loaded == photos;
          },
          { timeout: 60000, polling: 50 },
        );
        console.log(
          JSON.stringify({
            from: before,
            to: await page.evaluate(() => scrolled()),
            ...(await page.evaluate(() => shown())),
          }),
        );
      },
      async ({ page }) => {
        // A menu that is still open takes the turns of the wheel.
        const covered = () => !document.elementFromPoint(900, 500).closest("[data-virtuoso-scroller], [data-rect-id]");
        for (let i = 0; i < 50 && (await page.evaluate(covered)); i++) {
          await page.keyboard.press("Escape");
          await sleep(100);
        }
        await page.waitForNetworkIdle({ idleTime: 500, timeout: 60000 });
      },
    ),
  ],
  {
    setup: async (s) => {
      s.browser = await puppeteer.launch({
        executablePath: opt("chrome"),
        headless: "shell",
        args: ["--no-first-run", "--disable-background-networking"],
      });
      // The addresses of the thumbnails begin with it.
      await api("PATCH", "/admin/settings", { settings: { siteURL: url } });
      await open(s);
    },
    end: (s) => s.browser?.close(),
  },
);

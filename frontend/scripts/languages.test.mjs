// A browser or an account that still has a language Fylvo no longer has gets English.
// Run by scripts/test.sh, needs the packages of the web app.
import assert from "node:assert/strict";
import { readFileSync, readdirSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const removed = ["ar-AR", "ja-JP", "ko-KR", "ko", "zh-CN", "zh-TW", "ru-RU"];
const index = readFileSync(new URL("../index.html", import.meta.url), "utf8");
const early = index
  .split("<script>")
  .find((part) => part.includes("i18nextLng"))
  .split("</script>")[0];

// What i18n.ts needs of a browser.
const stored = {};
const localStorage = {
  getItem: (key) => stored[key] ?? null,
  setItem: (key, value) => (stored[key] = value),
  removeItem: (key) => delete stored[key],
};
const location = { pathname: "/session", search: "", hash: "", hostname: "localhost" };
const document = { cookie: "", documentElement: { setAttribute() {}, getAttribute: () => null } };
Object.assign(globalThis, { window: { localStorage, location, document }, document, __FYLVO_BUILD__: "test" });
Object.defineProperty(globalThis, "localStorage", { value: localStorage, configurable: true });
globalThis.fetch = async () => new Response("{}");
const { default: i18n, knownLanguage, languages } = await import("../src/i18n.ts");

// The language the web app starts with.
const detected = (language) => {
  stored.i18nextLng = language;
  return [i18n.services.languageDetector.detect()].flat()[0];
};

// The language whose texts index.html asks for before the app runs.
const preloaded = (language) => {
  const asked = new Set();
  vm.runInNewContext(early, {
    localStorage: { getItem: (key) => (key === "i18nextLng" ? language : null) },
    location,
    URLSearchParams,
    document: {
      createElement: () => ({}),
      head: { appendChild: ({ href }) => asked.add(href.split("/")[2]) },
    },
  });
  return [...asked];
};

test("a removed language becomes English", () => {
  for (const language of removed) {
    assert.equal(knownLanguage(language), "en-US");
    assert.equal(detected(language), "en-US");
    assert.deepEqual(preloaded(language), ["en-US"]);
  }
});

test("the other languages stay", () => {
  const folders = readdirSync(new URL("../public/locales", import.meta.url));
  assert.deepEqual(languages.map((l) => l.code).sort(), folders.sort());
  for (const language of folders) {
    assert.equal(knownLanguage(language), language);
    assert.equal(detected(language), language);
    assert.deepEqual(preloaded(language), [...new Set([language, "en-US"])]);
  }
});

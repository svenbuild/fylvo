// A browser or an account that still has a language Fylvo no longer has gets English.
// Run by scripts/test.sh, needs the packages of the web app.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const removed = ["es-ES", "fr-FR", "it-IT", "pl-PL", "pt-BR", "fr", "zh-CN", "ru-RU"];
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
const { default: i18n, knownLanguage } = await import("../src/i18n.ts");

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

test("German stays German, also of another country", () => {
  for (const language of ["de-DE", "de", "de-CH"]) {
    assert.equal(detected(language), "de-DE");
    assert.deepEqual(preloaded(language), ["de-DE", "en-US"]);
  }
});

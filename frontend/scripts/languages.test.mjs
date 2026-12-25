// A browser or an account that still has a language Fylvo no longer has gets English.
// Run by scripts/test.sh, needs the packages of the web app.
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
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

test("every text the code asks for is there, in both languages", () => {
  const folder = new URL("../", import.meta.url).pathname;
  // Asked for by code that never runs, so nobody sees them.
  const unseen = ["setting.relocatedEntities", "file.selectUser", "task.allTaskTypes", "task.allTaskStatuses"];
  // Built from parts, or asked for by a package.
  const wanted = new Map([
    ["dashboard:task.connected_copy", "TaskTypeSelector.tsx"],
    ["application:setting.finance", "PhaseConsent.tsx"],
    ["markdown_editor:codeblock.delete", "@mdxeditor/editor"],
    ["markdown_editor:codeBlock.inlineLanguage", "@mdxeditor/editor"],
  ]);
  for (const file of readdirSync(folder + "src", { recursive: true }).filter((f) => /\.tsx?$/.test(f))) {
    const code = readFileSync(folder + "src/" + file, "utf8");
    const prefix = code.match(/keyPrefix: "(\w+)"/)?.[1];
    for (const [, key] of code.matchAll(/(?:\bt\(\s*|i18nKey=\{?)["'`]((?:\w+:)?\w[\w.-]*\w)["'`]/g)) {
      wanted.set(prefix && !key.includes(":") ? `${prefix}.${key}` : key, file);
    }
  }
  const missing = [];
  for (const language of ["en-US", "de-DE"]) {
    const texts = {};
    for (const file of readdirSync(`${folder}public/locales/${language}`)) {
      texts[file.replace(".json", "")] = JSON.parse(
        readFileSync(`${folder}public/locales/${language}/${file}`, "utf8"),
      );
    }
    const has = (name, key) =>
      ["", "_other"].some((form) => (key + form).split(".").reduce((o, part) => o?.[part], texts[name]) !== undefined);
    for (const [full, file] of wanted) {
      const [key, name] = full.split(":").reverse();
      if (!unseen.includes(key) && !(name ? [name] : Object.keys(texts)).some((n) => has(n, key))) {
        missing.push(`${language} ${full} (${file})`);
      }
    }
  }
  assert.deepEqual(missing, []);
});

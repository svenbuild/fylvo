// Browser tests of the web app, each against one fresh server on an empty data folder.
// Usage, after scripts/build.sh: cd frontend && yarn test:e2e
// Settings: E2E_BROWSER (chrome or firefox), CHROME or FIREFOX (the program), E2E_PORT, E2E_SERVER (the server
// program), E2E_OUT (folder for the picture of a failed test), E2E_SHARD (2/3: the second of three parts of the tests).
import assert from "node:assert/strict";
import { randomBytes } from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import path from "node:path";
import { after, before, test } from "node:test";
import { Account, APP, BROWSER, launch, png, sleep, startServer, Tab, uri } from "./lib.mjs";

const OUT = process.env.E2E_OUT || "e2e-out";
const MB = 1 << 20;
const [shard, shards] = (process.env.E2E_SHARD || "1/1").split("/").map(Number);
assert.ok(shard >= 1 && shard <= shards, "E2E_SHARD is not like 1/3");
let server, browser;
let checks = 0;
const admin = new Account("admin@example.com", "password-of-admin");
const other = new Account("other@example.com", "password-of-other");

before(async () => {
  server = await startServer();
  browser = await launch();
  // The first account is the admin. Chunks of 1 MB, so that small files have several; addresses of this server.
  await admin.register();
  await admin.signIn();
  const { data: policy } = await admin.call("GET", "/admin/policy/1");
  policy.settings.chunk_size = MB;
  await admin.api("PUT", "/admin/policy/1", { policy });
  await admin.api("PATCH", "/admin/settings", { settings: { register_enabled: "1", siteURL: APP } });
  await other.register();
  await other.signIn();
});

after(async () => {
  await browser?.close();
  await server?.stop();
  if (server) fs.rmSync(server.dir, { recursive: true });
});

// A test in a folder of its own. Its tabs are closed at the end; if it fails, there is a picture of each.
function check(name, run) {
  if (checks++ % shards != shard - 1) return;
  test(name, { timeout: 120000 }, async () => {
    const dir = name.replace(/[^a-z]+/gi, "-");
    const tabs = [];
    const open = async (account, start = dir) => {
      const tab = await Tab.open(browser, account, start);
      tabs.push(tab);
      return tab;
    };
    try {
      await admin.folder(dir);
      await run({ open, dir });
      for (const tab of tabs) assert.deepEqual(tab.errors, [], "errors on the page");
    } catch (e) {
      fs.mkdirSync(OUT, { recursive: true });
      for (const [i, tab] of tabs.entries()) {
        const file = path.join(OUT, `${dir}-${i}`);
        await tab.page.screenshot({ path: file + ".png" }).catch(() => {});
        const text = await tab.page.evaluate(() => document.body.textContent).catch(String);
        fs.writeFileSync(file + ".txt", [tab.page.url(), ...tab.errors, text].join("\n\n"));
      }
      throw e;
    } finally {
      for (const tab of tabs) await tab.close().catch(() => {});
    }
  });
}

// Waits until the server has what it should have.
async function until(what, condition) {
  for (let i = 0; i < 100; i++, await sleep(100)) if (await condition()) return;
  assert.fail(`${what} did not happen`);
}

function localFile(name, content) {
  const file = path.join(server.dir, name);
  fs.writeFileSync(file, content);
  return file;
}

async function upload(tab, ...files) {
  const [chooser] = await Promise.all([tab.page.waitForFileChooser(), tab.background("Upload files")]);
  await chooser.accept(files);
}

// Handles the requests of a page that match; the others go on.
async function intercept(tab, method, pattern, handle) {
  await tab.page.setRequestInterception(true);
  const listener = (r) => (r.method() == method && pattern.test(r.url()) ? handle(r) : r.continue());
  tab.page.on("request", listener);
}
const chunk = /\/api\/v4\/file\/upload\/[^/]+\/\d+/;

check("sign up and sign in", async ({ open }) => {
  const tab = await open(null, "/session/signup");
  await tab.page.waitForSelector("#email", { visible: true });
  await tab.page.type("#email", "new@example.com");
  await tab.page.type("#password", "password-of-new");
  await tab.page.type("#repeatPassword", "password-of-new");
  await tab.click("Sign up", "button");
  await tab.at("Drag and drop the file here");

  const again = await open(null, "/session");
  await again.page.waitForSelector("#email", { visible: true });
  await again.page.type("#email", "new@example.com");
  await again.page.keyboard.press("Enter");
  await again.page.waitForSelector("#password", { visible: true });
  await again.page.type("#password", "wrong-password");
  await again.page.keyboard.press("Enter");
  await again.at("Incorrect email or password.", "body");
  await again.fill("password-of-new");
  await again.page.keyboard.press("Enter");
  await again.at("Drag and drop the file here");
});

check("upload a small file", async ({ open, dir }) => {
  const tab = await open(admin);
  await upload(tab, localFile("small.txt", "small content"));
  await tab.at("Uploaded", ".MuiDialog-root");
  // The open upload list dims the files and names the file as well. A click beside it folds it up.
  await tab.page.mouse.click(700, 300);
  await tab.at("small.txt");
  assert.equal(String(await admin.content(dir + "/small.txt")), "small content");
});

check("upload a file in chunks", async ({ open, dir }) => {
  const tab = await open(admin);
  const content = randomBytes(3.5 * MB);
  let chunks = 0;
  tab.page.on("request", (r) => r.method() == "POST" && chunk.test(r.url()) && chunks++);
  await upload(tab, localFile("large.bin", content));
  await tab.at("Uploaded", ".MuiDialog-root");
  assert.equal(chunks, 4);
  assert.ok(content.equals(await admin.content(dir + "/large.bin")), "the content is the same");
});

check("an upload without a connection goes on by itself", async ({ open, dir }) => {
  const tab = await open(admin);
  const content = randomBytes(2.5 * MB);
  let broken = true;
  await intercept(tab, "POST", chunk, (r) => (broken && r.url().match(/\/1(\?|$)/) ? r.abort() : r.continue()));
  await upload(tab, localFile("broken.bin", content));
  await tab.at("No connection. Continues by itself...", ".MuiDialog-root");
  broken = false;
  await tab.at("Uploaded", ".MuiDialog-root");
  assert.ok(content.equals(await admin.content(dir + "/broken.bin")), "the content is the same");
});

check("a cancelled upload leaves nothing behind", async ({ open, dir }) => {
  const tab = await open(admin);
  const held = [];
  await intercept(tab, "POST", chunk, (r) => (r.url().match(/\/1(\?|$)/) ? held.push(r) : r.continue()));
  await upload(tab, localFile("cancelled.bin", randomBytes(2.5 * MB)));
  await until("the second chunk", () => held.length > 0);
  const row = await tab.at("cancelled.bin", ".MuiDialog-root");
  await tab.page.mouse.move(row.x, row.y);
  await (await tab.page.waitForSelector("[aria-label='Cancel and delete']", { visible: true })).click();
  await tab.gone("cancelled.bin", ".MuiDialog-root");
  await until("the clean-up", async () => (await admin.names(dir)).length == 0);
  for (const r of held) await r.abort().catch(() => {});
});

check("rename", async ({ open, dir }) => {
  await admin.put(dir + "/before.txt", "x");
  const tab = await open(admin);
  await tab.click("before.txt");
  await tab.page.keyboard.press("F2");
  await tab.page.waitForFunction(() => document.activeElement?.value == "before.txt");
  await tab.fill("after.txt");
  await tab.page.keyboard.press("Enter");
  await tab.at("after.txt");
  await tab.gone("before.txt");
  assert.deepEqual(await admin.names(dir), ["after.txt"]);
});

check("delete and undo", async ({ open, dir }) => {
  await admin.put(dir + "/keep.txt", "x");
  const tab = await open(admin);
  await tab.select("keep.txt", "Delete");
  await tab.gone("keep.txt");
  assert.deepEqual(await admin.names(dir), []);
  await tab.click("Undo", "button");
  await tab.at("keep.txt");
  assert.equal(String(await admin.content(dir + "/keep.txt")), "x");
});

check("restore from the trash", async ({ open, dir }) => {
  await admin.put(dir + "/thrown away.txt", "x");
  await admin.api("DELETE", "/file", { uris: [uri(dir + "/thrown away.txt")] });
  const tab = await open(admin, "/home?path=" + encodeURIComponent("cloudreve://trash"));
  await tab.select("thrown away.txt", "Restore");
  await tab.gone("thrown away.txt");
  assert.deepEqual(await admin.names(dir), ["thrown away.txt"]);
});

check("move into another folder", async ({ open, dir }) => {
  await admin.put(dir + "/moving.txt", "x");
  await admin.folder(dir + "/target");
  const tab = await open(admin);
  await tab.click("moving.txt");
  await (await tab.page.waitForSelector("button[aria-label=Move]", { visible: true })).click();
  // In the file list of the dialog, not in the tree left of it.
  const list = ".MuiDialogContent-root .MuiGrid2-root > .MuiGrid2-root:last-child";
  await tab.at("moving.txt", list);
  await tab.click("target", list);
  await tab.at("target", ".MuiDialogActions-root");
  await tab.button("OK");
  await tab.gone("moving.txt");
  assert.deepEqual(await admin.names(dir), ["target"]);
  assert.deepEqual(await admin.names(dir + "/target"), ["moving.txt"]);
});

check("while a folder opens, nothing happens to the files before it", async ({ open, dir }) => {
  await admin.folder(dir + "/outer");
  await admin.folder(dir + "/outer/inner");
  await admin.put(dir + "/keep.txt", "x");
  await admin.api("PATCH", "/file/view", {
    uri: uri(dir),
    view: { page_size: 100, order: "name", order_direction: "asc", view: "list", thumbnail: true, gallery_width: 220 },
  });
  const tab = await open(admin);
  const old = await tab.at("keep.txt");
  const held = [];
  await intercept(tab, "GET", /\/api\/v4\/file\?/, (r) => held.push(r));
  await tab.click("outer");
  await until("the request", () => held.length > 0);
  await tab.page.mouse.click(old.x, old.y);
  await tab.page.keyboard.press("Delete");
  await tab.keys("Control", "a");
  await tab.page.keyboard.press("Delete");
  for (const r of held) await r.continue();
  await tab.at("inner");
  await tab.page.keyboard.press("Delete");
  await sleep(500);
  assert.deepEqual(await admin.names(dir), ["keep.txt", "outer"]);
  assert.deepEqual(await admin.names(dir + "/outer"), ["inner"]);
});

check("back and forward go one folder each", async ({ open, dir }) => {
  await admin.folder(dir + "/inner");
  await admin.put(dir + "/outside.txt", "x");
  await admin.put(dir + "/inner/inside.txt", "x");
  const tab = await open(admin);
  await tab.click("inner", null, { count: 2 });
  await tab.at("inside.txt");
  await tab.page.goBack();
  await tab.at("outside.txt");
  await tab.page.goForward();
  await tab.at("inside.txt");
});

check("a double click opens one folder, not also the one inside at the same place", async ({ open, dir }) => {
  await admin.folder(dir + "/outer");
  await admin.folder(dir + "/outer/inner");
  await admin.folder(dir + "/outer/inner/deep");
  const tab = await open(admin);
  const { x, y } = await tab.at("outer");
  await tab.page.mouse.click(x, y);
  await sleep(150);
  await tab.page.mouse.down({ clickCount: 2 });
  await tab.page.mouse.up({ clickCount: 2 });
  await sleep(500);
  assert.ok(!(await tab.has("deep")), "the inner folder stays closed");
  // A click of its own opens it.
  await tab.page.mouse.click(x, y);
  await tab.at("deep");
});

check("share link with a password", async ({ open, dir }) => {
  await admin.folder(dir + "/shared");
  await admin.put(dir + "/shared/for visitors.txt", "x");
  const tab = await open(admin);
  await tab.select("shared", "Share");
  await tab.page.locator("#share-password-control").fill("secret42");
  await tab.button("OK");
  const link = await tab.wait(() =>
    [...document.querySelectorAll(".MuiDialog-root input")].map((i) => i.value).find((v) => v.includes("/s/")),
  );
  const address = new URL(await link.jsonValue());
  assert.ok(address.pathname.endsWith("/secret42"));

  // For the first visit: who a visitor is comes after the page is drawn.
  const visitor = await open(null, "/api/v4/site/ping");
  const config = visitor.page.waitForResponse((r) => r.url().includes("/api/v4/site/config/basic"));
  await intercept(visitor, "GET", /\/site\/config\/basic/, (r) => setTimeout(() => r.continue(), 2000));
  await visitor.go(address.pathname.replace("/secret42", ""));
  const password = await visitor.page.waitForSelector("input[type=password]", { visible: true });
  await config;
  assert.ok(!(await visitor.has("for visitors.txt")));
  await password.type("wrong");
  const answer = visitor.page.waitForResponse((r) => r.url().includes("/api/v4/file?") && r.ok());
  await visitor.page.keyboard.press("Enter");
  await answer;
  await visitor.at("Password incorrect.");
  // With the answer the field fades into a new one, if it was not faster than the fading out.
  await sleep(1000);
  assert.ok(!(await visitor.has("for visitors.txt")));
  await (await visitor.page.waitForSelector("input[type=password]", { visible: true })).click();
  await visitor.fill("secret42");
  await visitor.page.keyboard.press("Enter");
  await visitor.at("for visitors.txt");
});

check("edit and save a text", async ({ open, dir }) => {
  await admin.put(dir + "/text.txt", "unchanged");
  const tab = await open(admin);
  await tab.click("text.txt", null, { count: 2 });
  await tab.click("unchanged", ".monaco-editor");
  await tab.fill("changed");
  await tab.keys("Control", "s");
  await until("saving", async () => String(await admin.content(dir + "/text.txt")) == "changed");
});

check("the shown photo loads before the ones next to it", async ({ open, dir }) => {
  for (let i = 1; i <= 7; i++) {
    const photo = png(40, 30, () => [i * 30, 90, 90]);
    await admin.put(`${dir}/photo${i}.png`, photo);
  }
  const tab = await open(admin);
  // With their thumbnails, which would count below.
  await tab.wait(
    () => [...document.querySelectorAll("[data-rect-id] img")].filter((i) => i.complete && i.naturalWidth).length == 7,
  );
  // The photos the browser asks for, each waits here for its answer.
  const asked = [];
  const held = new Map();
  await intercept(tab, "GET", /\/file\/content\/.*photo\d\.png/, (r) => {
    const n = +r.url().match(/photo(\d)\.png/)[1];
    asked.push(n);
    held.set(n, r);
  });
  const stopped = [];
  tab.page.on("requestfailed", (r) => stopped.push(r));
  const expect = async (...photos) => {
    await until(`asking for ${photos}`, () => asked.length >= photos.length);
    await sleep(500);
    assert.deepEqual(asked.splice(0), photos);
  };
  await tab.click("photo3.png", null, { count: 2 });
  await expect(3);
  await held.get(3).continue();
  await expect(4);
  // Its connection breaks: the one before does not wait for it.
  await held.get(4).abort();
  await expect(2);
  // Two on, before that one is there: it stops and the new one starts, nothing after it.
  // On the way, the broken one may be asked for once more, before or after the new one.
  await tab.page.keyboard.press("ArrowRight");
  await tab.page.keyboard.press("ArrowRight");
  await until("asking for 5", () => asked.includes(5));
  await sleep(500);
  assert.ok(["5", "4,5", "5,4"].includes(String(asked)), String(asked));
  asked.length = 0;
  // Firefox loads it to the end.
  if (BROWSER == "chrome") assert.ok(stopped.includes(held.get(2)));
  await held.get(5).continue();
  await expect(6);
});

check("two accounts see only what is shared with them", async ({ open, dir }) => {
  await admin.folder(dir + "/together");
  await admin.put(dir + "/together/hello.txt", "x");
  await admin.put(dir + "/private.txt", "x");
  const tab = await open(other, "");
  await tab.at("Drag and drop the file here");
  const stolen = await other.call(
    "GET",
    `/file?uri=${encodeURIComponent(`cloudreve://${admin.login.user.id}@my/${dir}`)}`,
  );
  assert.equal(stolen.code, 403);

  await admin.api("PUT", "/share", {
    uri: uri(dir + "/together"),
    member_only: true,
    members: [{ user_id: other.login.user.id, can_edit: false }],
  });
  await tab.go("/home?path=" + encodeURIComponent("cloudreve://shared_with_me"));
  await tab.click("together", null, { count: 2, delay: 30 });
  await tab.at("hello.txt");
  assert.ok(!(await tab.has("private.txt")));
});

// How a folder is shown, before a test opens it.
const view = (dir, layout, size = 100, thumbnail = true) =>
  admin.api("PATCH", "/file/view", {
    uri: uri(dir),
    view: { page_size: size, order: "name", order_direction: "asc", view: layout, thumbnail, gallery_width: 220 },
  });
// The previews on the page, without the large one that shows while pointing at a small one.
const previews = () =>
  [...document.images]
    .filter((i) => /\/api\/v4\/file\//.test(i.src) && !i.closest(".MuiPopover-root"))
    .map((i) => i.src);

// Scrolls to a text that is further down on the page.
const reveal = (tab, text) =>
  tab.wait((t) => {
    const found = [...document.querySelectorAll("form *")].find((e) => !e.children.length && e.textContent == t);
    found?.scrollIntoView({ block: "center" });
    return !!found;
  }, text);

check("the large preview shows a new version, too", async ({ open, dir }) => {
  await admin.put(
    dir + "/picture.png",
    png(60, 40, () => [200, 0, 0]),
  );
  await view(dir, "list");
  const tab = await open(admin);
  const large = () => document.querySelector(".MuiPopover-root img[src*='/api/v4/file/']")?.src;
  await tab.wait(`(${previews})().length == 1`);
  const { x, y } = await tab.box("picture.png");
  await tab.page.mouse.move(x, y);
  await tab.wait(large);
  const [before] = await tab.page.evaluate(previews);
  assert.equal(await tab.page.evaluate(large), before);
  await tab.page.mouse.move(1000, 780);
  await tab.wait(`!(${large})()`);

  await admin.put(
    dir + "/picture.png",
    png(60, 40, () => [0, 0, 200]),
  );
  await tab.background("Refresh");
  await tab.wait(`(${previews})().length == 1 && (${previews})()[0] != ${JSON.stringify(before)}`);
  await tab.page.mouse.move(x, y);
  await tab.wait(large);
  await sleep(500);
  assert.equal(await tab.page.evaluate(large), (await tab.page.evaluate(previews))[0]);
});

check("previews that are switched on again show the new version", async ({ open, dir }) => {
  const put = (blue) =>
    admin.put(
      dir + "/picture.png",
      png(60, 40, () => [200, 0, blue]),
    );
  await put(0);
  await view(dir, "grid");
  const tab = await open(admin);
  await tab.wait(`(${previews})().length == 1`);
  const [before] = await tab.page.evaluate(previews);
  await view(dir, "grid", 100, false);
  await tab.background("Refresh");
  await tab.wait(`!(${previews})().length`);
  await put(200);
  await tab.background("Refresh");
  await sleep(500);
  await view(dir, "grid");
  await tab.background("Refresh");
  await tab.wait(`(${previews})().length == 1`);
  await tab.wait(`(${previews})()[0] != ${JSON.stringify(before)}`);
});

check("a preview that is switched on again comes back", async ({ open, dir }) => {
  for (const layout of ["grid", "gallery", "list"]) {
    const folder = `${dir}/${layout}`;
    await admin.folder(folder);
    await view(folder, layout);
    for (const name of ["on.png", "off.png"])
      await admin.put(
        `${folder}/${name}`,
        png(60, 40, () => [200, 0, 0]),
      );
    const disable = (name, off) =>
      admin.api("PATCH", "/file/metadata", {
        uris: [uri(`${folder}/${name}`)],
        patches: [{ key: "thumb:disabled", value: "", remove: !off }],
      });
    await disable("off.png", true);
    const tab = await open(admin, folder);
    const shown = (n) =>
      tab.wait(`(${previews})().length == ${n}`).catch(() => assert.fail(`${layout}: ${n} previews did not appear`));
    await shown(1);
    await disable("on.png", true);
    await tab.background("Refresh");
    await shown(0);
    await disable("on.png", false);
    await disable("off.png", false);
    await tab.background("Refresh");
    await shown(2);
  }
});

check("a change of the view does not end the loading of a folder", async ({ open, dir }) => {
  await admin.folder(dir + "/outer");
  await admin.put(dir + "/keep.txt", "x");
  await view(dir, "list");
  const tab = await open(admin);
  await tab.at("keep.txt");
  const saves = [];
  const lists = [];
  await tab.page.setRequestInterception(true);
  tab.page.on("request", (r) => {
    if (r.method() == "PATCH" && r.url().includes("/file/view")) saves.push(r);
    else if (r.method() == "GET" && r.url().includes("/api/v4/file?")) lists.push(r);
    else r.continue();
  });
  for (const change of ["Off", "Grid"]) {
    await tab.click("View", "button");
    await tab.click(change, ".MuiPopover-root button");
    await until("saving the view", () => saves.length > 0);
    await tab.page.keyboard.press("Escape");
    await tab.gone(change, ".MuiPopover-root button");
    if (change == "Off") {
      // In the tree, as the list is not shown while the view is saved.
      await tab.click("outer", "[role=treeitem]");
      await until("the request", () => lists.length > 0);
      await tab.page.evaluate(() => document.activeElement?.blur());
    }
    const saved = tab.page.waitForResponse((r) => r.url().includes("/file/view"));
    await saves.pop().continue();
    await saved;
    await sleep(300);
    await tab.keys("Control", "a");
    await tab.page.keyboard.press("Delete");
    await sleep(500);
    assert.deepEqual(await admin.names(dir), ["keep.txt", "outer"], change);
  }
  for (const r of lists) await r.continue();
  await tab.at("Drag and drop the file here");
});

check("a long folder loads on after a refresh", async ({ open, dir }) => {
  const names = Array.from({ length: 60 }, (_, i) => `${i + 10}.txt`);
  await Promise.all(names.map((name) => admin.put(`${dir}/${name}`, "x")));
  for (const layout of ["list", "grid", "gallery"]) {
    await view(dir, layout, 50);
    const tab = await open(admin);
    const asked = [];
    let starts = 0;
    // The first answer is held back. The refresh gets its answer at once, as from a fast server.
    const first = JSON.stringify(await admin.call("GET", `/file?uri=${encodeURIComponent(uri(dir))}`));
    await intercept(tab, "GET", /\/api\/v4\/file\?/, (r) => {
      if (!r.url().includes("next_page_token=")) {
        starts++;
        r.respond({ contentType: "application/json", body: first });
      } else if (asked.push(r) > 1) r.continue();
    });
    await tab.wait(() => document.querySelector("[aria-label=Refresh]"));
    // Only what a person can scroll; the inside of the rows would confuse the list about their height.
    const toEnd = () =>
      tab.page.evaluate(() =>
        [...document.querySelectorAll("body *")]
          .filter((e) => /auto|scroll/.test(getComputedStyle(e).overflowY))
          .forEach((e) => (e.scrollTop = e.scrollHeight)),
      );
    await until(`${layout}: asking for the next page`, () => toEnd().then(() => asked.length > 0));
    assert.equal(asked.length, 1, layout);
    starts = 0;
    await tab.page.click("[aria-label=Refresh]");
    await until(`${layout}: asking again`, () => asked.length > 1);
    await asked[0].continue().catch(() => {});
    // The gallery shows no names.
    if (layout == "gallery") continue;
    await until(`${layout}: the last file`, () => toEnd().then(() => tab.has("69.txt")));
    await sleep(500);
    assert.equal(starts, 1, `${layout}: after the last page the first one does not come again`);
  }
});

check("only the editor itself can ask for the share dialog", async ({ open, dir }) => {
  const { file_viewers: viewers } = await admin.api("POST", "/admin/settings", { keys: ["file_viewers"] });
  const groups = JSON.parse(viewers);
  const ask = `postMessage(JSON.stringify({ MessageId: "UI_Share" }), "*")`;
  const editor = http.createServer((_, res) => {
    res.setHeader("Content-Type", "text/html");
    res.end(`<button onclick='parent.${ask}'>Share</button>`);
  });
  await new Promise((done) => editor.listen(0, "127.0.0.1", done));
  const address = `http://127.0.0.1:${editor.address().port}/`;
  const actions = { view: address + "view?", edit: address + "edit?" };
  groups[0].viewers.push({
    id: "test",
    type: "wopi",
    display_name: "Test",
    exts: ["office"],
    wopi_actions: { office: actions },
  });
  await admin.api("PATCH", "/admin/settings", { settings: { file_viewers: JSON.stringify(groups) } });
  try {
    await admin.put(dir + "/text.office", "x");
    const tab = await open(admin);
    await tab.click("text.office", null, { count: 2 });
    const frame = await tab.page.waitForFrame((f) => f.url().startsWith(address));
    const button = await frame.waitForSelector("button");
    await tab.page.evaluate(ask);
    await sleep(1000);
    assert.equal(await tab.page.$("#share-password-control"), null, "a message of another window does nothing");
    await button.evaluate((b) => b.click());
    await tab.page.waitForSelector("#share-password-control", { visible: true });
  } finally {
    editor.close();
    editor.closeAllConnections();
    await admin.api("PATCH", "/admin/settings", { settings: { file_viewers: viewers } });
  }
});

// Saves and returns what the page sent.
async function saved(tab) {
  await tab.page.evaluate(() => {
    const { send } = XMLHttpRequest.prototype;
    window.sent = undefined;
    XMLHttpRequest.prototype.send = function (body) {
      XMLHttpRequest.prototype.send = send;
      window.sent = body;
      return send.call(this, body);
    };
  });
  const button = await tab.wait(() => [...document.querySelectorAll("button")].find((b) => b.textContent == "Save"));
  await button.evaluate((b) => b.click());
  return JSON.parse(await (await tab.wait(() => window.sent)).jsonValue());
}

check("two redirect addresses of an app", async ({ open }) => {
  const tab = await open(admin, "/admin/oauth/new");
  const field = await tab.page.waitForSelector('textarea[placeholder^="https://example.com/callback"]', {
    visible: true,
  });
  await field.type("https://a.example/back\nhttps://b.example/back\n");
  assert.equal(await field.evaluate((e) => e.value), "https://a.example/back\nhttps://b.example/back\n");
  for (const input of await tab.page.$$("form input[required]")) {
    if (await input.evaluate((e) => !e.value && e.type != "checkbox")) await input.type("mdi:web");
  }
  assert.deepEqual((await saved(tab)).client.redirect_uris, ["https://a.example/back", "https://b.example/back"]);
});

check("the name of an emoji category", async ({ open }) => {
  const { emojis } = await admin.api("POST", "/admin/settings", { keys: ["emojis"] });
  const before = { a: ["😀"], b: ["🐶"], x: ["🍏"] };
  await admin.api("PATCH", "/admin/settings", { settings: { emojis: JSON.stringify(before) } });
  try {
    const tab = await open(admin, "/admin/filesystem?tab=icon");
    await tab.click("Show settings", "button");
    const field = async (name) => {
      const input = await tab.wait(
        (n) => [...document.querySelectorAll("tbody input")].find((i) => i.value == n),
        name,
      );
      await input.asElement().click();
    };
    // "a" is taken for a moment.
    await field("x");
    await tab.fill("az");
    await field("a");
    await tab.fill("first");
    const saved = tab.page.waitForResponse(
      (r) => r.request().method() == "PATCH" && r.url().includes("/admin/settings"),
    );
    await tab.click("Save", "button");
    await saved;
    const after = await admin.api("POST", "/admin/settings", { keys: ["emojis"] });
    assert.equal(after.emojis, JSON.stringify({ first: ["😀"], b: ["🐶"], az: ["🍏"] }));
  } finally {
    await admin.api("PATCH", "/admin/settings", { settings: { emojis } });
  }
});

check("an empty number field is saved as a number", async ({ open }) => {
  const number = 'input[type="number"]';
  const settings = await open(other, "/settings?tab=preference");
  await settings.page.waitForSelector(number, { visible: true });
  await settings.page.focus(number);
  await settings.fill("7");
  await settings.page.keyboard.press("Backspace");
  assert.equal((await saved(settings)).version_retention_max, 0);

  const policy = await open(admin, "/admin/policy/1");
  await reveal(policy, "Pre-allocate disk space");
  const { data } = await admin.call("GET", "/admin/policy/1");
  if (!data.policy?.settings?.pre_allocate) await policy.click("Pre-allocate disk space", "label");
  const field = await policy.wait(
    (title) =>
      [...document.querySelectorAll('input[type="number"]')].find((i) =>
        i.closest(".MuiGrid2-root, .MuiGrid-root")?.parentElement.textContent.includes(title),
      ),
    "Concurrent chunk uploads",
  );
  await field.asElement().focus();
  await policy.fill("3");
  await policy.page.keyboard.press("Backspace");
  assert.notEqual((await saved(policy)).policy.settings.chunk_concurrency, null);
});

check("a new theme has a whole color", async ({ open }) => {
  const tab = await open(admin, "/admin/settings?tab=appearance");
  await tab.at("Add theme option", "button");
  await tab.page.evaluate(() => (Math.random = () => 0.00001));
  await tab.click("Add theme option", "button");
  await tab.at("OK", ".MuiDialog-root button");
  await tab.wait(() => /#[0-9a-f]+/.test(document.querySelector(".MuiDialog-root .view-lines")?.textContent));
  const text = await tab.page.$eval(".MuiDialog-root .view-lines", (e) => e.textContent);
  assert.deepEqual(
    text.match(/#[0-9a-f]+/g).filter((c) => c.length != 7),
    [],
  );
});

check("a language of a mail that is taken back", async ({ open }) => {
  const key = "mail_activation_template";
  const { [key]: mails } = await admin.api("POST", "/admin/settings", { keys: [key] });
  const english = JSON.stringify([{ language: "en-US", title: "Title", body: "Text" }]);
  await admin.api("PATCH", "/admin/settings", { settings: { [key]: english } });
  try {
    const tab = await open(admin, "/admin/settings?tab=email");
    await reveal(tab, "Account activation template");
    await tab.click("Account activation template", ".MuiAccordion-root");
    await tab.click("Add language", ".MuiAccordion-root button");
    await (await tab.page.waitForSelector(".MuiDialog-root [role=combobox]", { visible: true })).click();
    const german = await tab.wait(() =>
      [...document.querySelectorAll("[role=option]")].find((o) => o.textContent == "Deutsch"),
    );
    await german.evaluate((o) => o.click());
    await tab.at("Deutsch", ".MuiDialog-root [role=combobox]");
    await tab.button("OK");
    await tab.at("Deutsch", ".MuiAccordion-root [role=tab]");
    await tab.click("Revert changes", "button");
    await tab.gone("Deutsch", ".MuiAccordion-root [role=tab]");
    await tab.page.waitForSelector(".MuiAccordion-root [role=tab][aria-selected=true]");
  } finally {
    await admin.api("PATCH", "/admin/settings", { settings: { [key]: mails } });
  }
});

check("a column is there once", async ({ open, dir }) => {
  await admin.put(dir + "/a.txt", "x");
  await view(dir, "list");
  const tab = await open(admin);
  await tab.at("a.txt");
  await tab.click("View", "button");
  await tab.click("Column setting", ".MuiPopover-root button");
  for (const name of ["Description", "Rating", "Rating"]) {
    await tab.click("Add columns", ".MuiDialog-root button");
    const { x, y } = await tab.at("Custom properties", "[role=menuitem]");
    await tab.page.mouse.move(x, y);
    await tab.menu(name);
    await tab.wait(() => !document.querySelector("[role=menuitem]"));
  }
  await tab.at("Column already exists.", "body");
  const rows = await tab.page.$$eval(".MuiDialog-root tbody th", (cells) => cells.map((c) => c.textContent));
  assert.deepEqual(rows.slice(-2), ["Description", "Rating"]);
});

check("the song before, in random order", async ({ open, dir }) => {
  // Half a minute of silence.
  const wav = Buffer.alloc(44 + 240000, 128);
  wav.write("RIFF\0\0\0\0WAVEfmt ", "latin1");
  wav.writeUInt32LE(wav.length - 8, 4);
  [
    [16, 4],
    [1, 2],
    [1, 2],
    [8000, 4],
    [8000, 4],
    [1, 2],
    [8, 2],
  ].reduce((at, [v, n]) => wav.writeUIntLE(v, at, n), 16);
  wav.write("data", 36);
  wav.writeUInt32LE(240000, 40);
  for (const name of ["1.wav", "2.wav", "3.wav"]) await admin.put(`${dir}/${name}`, wav);
  const tab = await open(admin);
  const plays = (name) =>
    tab.wait(
      (n) =>
        document.querySelector("audio")?.paused == false &&
        document.querySelector(".MuiPopover-root b")?.textContent == n,
      name,
    );
  await tab.click("1.wav", null, { count: 2 });
  await plays("1.wav");
  await tab.page.click("[aria-label='loop mode']");
  await tab.click("Shuffle", ".MuiPopover-root");
  await tab.page.keyboard.press("Escape");
  const press = async (button, name) => {
    await sleep(500);
    await tab.page.$eval(`[aria-label='${button}']`, (b) => b.click());
    await plays(name);
  };
  await tab.page.evaluate(() => (Math.random = () => 0.5));
  await press("next song", "2.wav");
  await tab.page.evaluate(() => (Math.random = () => 0.9));
  await press("next song", "3.wav");
  await press("previous song", "2.wav");
  await press("previous song", "1.wav");
});

check("the menu of a drawing closes with Save as", async ({ open, dir }) => {
  await admin.put(
    dir + "/a.excalidraw",
    JSON.stringify({ type: "excalidraw", version: 2, elements: [], appState: {}, files: {} }),
  );
  const tab = await open(admin);
  await tab.click("a.excalidraw", null, { count: 2 });
  await tab.page.waitForSelector(".excalidraw canvas.interactive", { visible: true });
  await sleep(500);
  await tab.page.keyboard.press("r");
  await tab.page.mouse.move(600, 400);
  await tab.page.mouse.down();
  await tab.page.mouse.move(700, 500, { steps: 5 });
  await tab.page.mouse.up();
  await tab.page.waitForSelector(".MuiDialog-root .MuiButtonGroup-root button:last-child:not([disabled])");
  await tab.page.click(".MuiDialog-root .MuiButtonGroup-root button:last-child");
  await tab.menu("Save as");
  await tab.at("OK", ".MuiDialog-root button");
  await tab.wait(
    () =>
      ![...document.querySelectorAll("[role=menuitem]")].some((e) => e.checkVisibility({ visibilityProperty: true })),
  );
});

check("choosing a folder starts at the one chosen before", async ({ open, dir }) => {
  await other.folder(dir);
  await other.folder(dir + "/target");
  const tab = await open(other, "/connect");
  await tab.click("Create new account", "button");
  const choose = async () => {
    const field = await tab.page.waitForSelector(".MuiDialog-root input[readonly]", { visible: true });
    await field.click();
  };
  const list = ".MuiDialogContent-root .MuiGrid2-root > .MuiGrid2-root:last-child";
  await choose();
  await tab.click(dir, list);
  await tab.at("target", list);
  await tab.page.evaluate(() =>
    [...document.querySelectorAll(".MuiDialog-root button")]
      .filter((b) => b.textContent == "OK")
      .at(-1)
      .click(),
  );
  await tab.gone("target", list);
  await choose();
  await tab.at("target", list);
});

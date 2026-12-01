// Browser tests of the web app, each against one fresh server on an empty data folder.
// Usage, after scripts/build.sh: cd frontend && yarn test:e2e
// Settings: E2E_BROWSER (chrome or firefox), CHROME or FIREFOX (the program), E2E_PORT, E2E_SERVER (the server
// program), E2E_OUT (folder for the picture of a failed test).
import assert from "node:assert/strict";
import { randomBytes } from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { after, before, test } from "node:test";
import { Account, APP, launch, png, sleep, startServer, Tab, uri } from "./lib.mjs";

const OUT = process.env.E2E_OUT || "e2e-out";
const MB = 1 << 20;
let server, browser;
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

// Handles the requests of a page that match; the others go on. Returns a function that ends it.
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

check("create a folder and a file", async ({ open, dir }) => {
  const tab = await open(admin);
  await tab.background("New folder");
  await tab.at("New folder", ".MuiDialog-root");
  await tab.fill("a folder");
  await tab.page.keyboard.press("Enter");
  await tab.at("a folder");
  await tab.gone("New folder", ".MuiDialog-root");
  await tab.background("New file");
  await tab.at("New file", ".MuiDialog-root");
  await tab.fill("notes.md");
  await tab.page.keyboard.press("Enter");
  await tab.at("notes.md");
  assert.deepEqual(await admin.names(dir), ["a folder", "notes.md"]);
});

check("upload a small file", async ({ open, dir }) => {
  const tab = await open(admin);
  await upload(tab, localFile("small.txt", "small content"));
  await tab.at("Uploaded", ".MuiDialog-root");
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

check("a failed upload can be retried", async ({ open, dir }) => {
  const tab = await open(admin);
  let broken = true;
  await intercept(tab, "PUT", /\/api\/v4\/file\/upload$/, (r) =>
    broken ? r.respond({ contentType: "application/json", body: '{"code":50099,"msg":"out of order"}' }) : r.continue(),
  );
  await upload(tab, localFile("failed.txt", "in the end"));
  const row = await tab.at("failed.txt", ".MuiDialog-root");
  await tab.page.mouse.move(row.x, row.y);
  const retry = await tab.page.waitForSelector("[aria-label=Retry]", { visible: true });
  assert.deepEqual(await admin.names(dir), []);
  broken = false;
  await retry.click();
  await tab.at("Uploaded", ".MuiDialog-root");
  assert.equal(String(await admin.content(dir + "/failed.txt")), "in the end");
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

check("search", async ({ open, dir }) => {
  await admin.folder(dir + "/deep");
  await admin.put(dir + "/deep/needle in the haystack.txt", "x");
  await admin.put(dir + "/hay.txt", "x");
  const tab = await open(admin);
  await tab.at("hay.txt");
  await tab.page.keyboard.press("/");
  await tab.page.waitForFunction(() => document.activeElement?.tagName == "INPUT");
  await tab.page.keyboard.type("needle");
  await tab.page.keyboard.press("Enter");
  // The found part is marked, so the name is in two parts.
  await tab.at(" in the haystack.txt");
  assert.ok(!(await tab.has("hay.txt")));
});

check("image preview with next and back", async ({ open, dir }) => {
  await admin.put(
    dir + "/1.png",
    png(40, 30, () => [200, 0, 0]),
  );
  await admin.put(
    dir + "/2.png",
    png(60, 30, () => [0, 200, 0]),
  );
  const tab = await open(admin);
  // The picture in the middle of the screen, told apart by its size.
  const shown = (width) =>
    tab.wait(
      (w) =>
        [...document.querySelectorAll(".PhotoView-Portal img")].some((i) => {
          const r = i.getBoundingClientRect();
          return i.naturalWidth == w && r.width > 0 && Math.abs(r.x + r.width / 2 - innerWidth / 2) < 60;
        }),
      width,
    );
  await tab.click("1.png", null, { count: 2 });
  await shown(40);
  await tab.page.keyboard.press("ArrowRight");
  await shown(60);
  await tab.page.keyboard.press("ArrowLeft");
  await shown(40);
  await tab.page.keyboard.press("Escape");
  await tab.wait(() => !document.querySelector(".PhotoView-Portal"));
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

check("tick and quickly untick a file", async ({ open, dir }) => {
  await admin.put(dir + "/one.txt", "x");
  await admin.put(dir + "/two.txt", "x");
  const tab = await open(admin);
  for (const name of ["one.txt", "two.txt"]) {
    const box = await tab.box(name);
    await tab.page.mouse.click(box.x, box.y);
  }
  await tab.at("2 selected");
  const box = await tab.box("two.txt");
  await tab.page.mouse.click(box.x, box.y);
  await tab.at("1 selected");
  // Every number shown meanwhile, so that clicks that do nothing are noticed.
  await tab.page.evaluate(() => {
    window.seen = [];
    const look = () => {
      const now = document.body.innerText.match(/\d+ selected/)?.[0];
      if (now && now != window.seen.at(-1)) window.seen.push(now);
    };
    look();
    new MutationObserver(look).observe(document.body, { subtree: true, childList: true, characterData: true });
  });
  await tab.page.mouse.click(box.x, box.y, { count: 2 });
  await sleep(500);
  assert.deepEqual(await tab.page.evaluate(() => window.seen), ["1 selected", "2 selected", "1 selected"]);
  assert.ok(!(await tab.page.$(".monaco-editor")), "nothing was opened");
});

check("a double click on a folder opens only this folder", async ({ open, dir }) => {
  await admin.folder(dir + "/first");
  await admin.folder(dir + "/first/inner");
  await admin.put(dir + "/first/text.txt", "x");
  const tab = await open(admin);
  await tab.click("first", null, { count: 2, delay: 30 });
  await tab.at("inner");
  await sleep(500);
  assert.ok(decodeURIComponent(tab.page.url()).endsWith("/first"), tab.page.url());
  await tab.click("inner");
  await tab.at("Drag and drop the file here");
  assert.ok(decodeURIComponent(tab.page.url()).endsWith("/inner"), tab.page.url());
  await tab.page.goBack();
  await tab.at("inner");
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
  assert.notEqual(stolen.code, 0);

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

// Updates a server and goes back to the older one, on the same data: old, new, old, new. Each of them must see
// what the one before it left, and can list, search, create, rename, tag, move, copy, delete and restore.
//
// Usage: node scripts/bench/update.mjs --old <program> --new <program> --seed <program> [--files 20000]
import assert from "node:assert/strict";
import { DatabaseSync } from "node:sqlite";
import { api, inTurn, query, uri, url } from "./lib.mjs";

const list = async (address, more = {}) => {
  const files = [];
  for (let next; ; ) {
    const res = await api(
      "GET",
      "/file?" + query({ uri: address, page_size: 1500, ...more, ...(next && { next_page_token: next }) }),
    );
    files.push(...res.files);
    if (!(next = res.pagination?.next_token)) return files;
  }
};
const names = async (folder) => (await list(uri(folder))).map((f) => f.name);

// What there is, without what is new in every answer.
async function seen() {
  const all = {};
  for (const [name, address, more] of [
    ["by name", uri("Large"), { order_by: "name", order_direction: "asc" }],
    ["by size", uri("Large"), { order_by: "size", order_direction: "desc" }],
    ["root", uri()],
    ["photos", uri("Camera"), { order_by: "created_at", order_direction: "asc" }],
    ["trash", "cloudreve://trash", { order_by: "name", order_direction: "asc" }],
    ["shared", "cloudreve://shared_with_me"],
    ["search", uri() + "?name=Invoice"],
    ["search in other case", uri() + "?name=invoice&case_folding"],
    ["search a tag", uri() + "?meta_tag:holiday="],
  ]) {
    all[name] = (await list(address, more)).map((f) => [f.id, f.path, f.size, f.metadata, f.updated_at]);
    assert.ok(name == "shared" || all[name].length, `Nothing in: ${name}`);
  }
  all.tags = await api("GET", "/fylvo/tags");
  all.space = (await api("GET", "/user/capacity")).used;
  return all;
}

let before;
let turn = 0;
await inTurn(
  async (which) => {
    const now = await seen();
    if (before) assert.deepEqual(now, before);
    // Known for a while afterwards, so only right after a start.
    const { folder_summary } = await api("GET", "/file/info?" + query({ uri: uri("Camera"), folder_summary: true }));
    assert.equal(folder_summary.files, now.photos.length);

    const own = `Large/${++turn} ${which}`;
    await api("POST", "/file/create", { uri: uri(own), type: "folder" });
    const twin = await api(
      "POST",
      "/file/create",
      { uri: uri(own.toUpperCase().replace("LARGE", "Large")), type: "folder" },
      true,
    );
    assert.notEqual(twin.code, 0, "Another spelling of a name was taken");
    await api("PUT", "/file/content?" + query({ uri: uri(own + "/a.txt") }), "content of " + own);
    await api("POST", "/file/rename", { uri: uri(own + "/a.txt"), new_name: "b.txt" });
    const { urls } = await api("POST", "/file/url", { uris: [uri(own + "/b.txt")] });
    const { pathname, search } = new URL(urls[0].url);
    assert.equal(await (await fetch(url + pathname + search)).text(), "content of " + own);

    const photos = (await list(uri("Camera"), { order_by: "name", order_direction: "asc" })).map((f) => f.path);
    await api("PATCH", "/file/metadata", {
      uris: photos.slice(0, 20),
      patches: [{ key: "tag:" + turn, value: "#fff" }],
    });
    assert.equal((await list(uri() + `?meta_tag:${turn}=`)).length, 20);
    await api("POST", "/file/move", { uris: photos.slice(0, 10), dst: uri(own) });
    await api("POST", "/file/move", { uris: photos.slice(10, 20), dst: uri(own), copy: true });
    assert.equal((await names(own)).length, 21);

    await api("DELETE", "/file", { uris: photos.slice(20, 40) });
    const gone = (await list("cloudreve://trash")).filter((f) => f.metadata["sys:restore_uri"].includes("/Camera/"));
    assert.equal(gone.length, 20);
    await api("POST", "/file/restore", { uris: gone.map((f) => f.path) });
    await api("DELETE", "/file", { uris: photos.slice(40, 50), skip_soft_delete: true });
    assert.equal((await names("Camera")).length, photos.length - 20);
    // Moved by the version before this one, and in the trash for the next one.
    if (turn > 1)
      await api("DELETE", "/file", {
        uris: (await list(uri("Large"))).filter((f) => f.name.startsWith(turn - 1 + " ")).map((f) => f.path),
      });

    before = await seen();
    console.log(`${turn}. ${which}: ok`);
  },
  (file) => {
    const db = new DatabaseSync(file, { readOnly: true });
    assert.deepEqual(
      db
        .prepare("PRAGMA integrity_check")
        .all()
        .map((r) => r.integrity_check),
      ["ok"],
    );
    console.log(
      "indexes:",
      db.prepare("SELECT count(*) n FROM sqlite_master WHERE type = 'index' AND name LIKE 'fylvo%'").get().n,
    );
    db.close();
  },
);

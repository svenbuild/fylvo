// Sends two server programs the same requests, on copies of the same data, and compares every answer: lists in
// each order page by page, searches, sizes, tags, the log, then changes to many files and what is there after
// them. Ends with an error when an answer differs.
//
// Usage: node scripts/bench/same.mjs --old <program> --new <program> --seed <program> [--files 20000]
import { answersOf, api, later, me, query, signIn, uri } from "./lib.mjs";

// What is different in every run: hints, times of now, links with a signature, names in the trash.
const volatile = new Set(["context_hint", "correlation_id", "calculated_at", "generated_at", "expires", "urls"]);
const day = new Date(Date.now() - 86400000).toISOString();
const trashNames = new Map();
const plain = (v, key) => {
  if (volatile.has(key)) return undefined;
  if (Array.isArray(v)) return v.map((x) => plain(x));
  if (v && typeof v == "object") {
    return Object.fromEntries(
      Object.entries(v)
        .map(([k, x]) => [plain(k), k == "sys:expected_collect_time" ? "later" : plain(x, k)])
        .filter(([, x]) => x !== undefined)
        .sort(([a], [b]) => (a < b ? -1 : 1)),
    );
  }
  if (typeof v == "string") {
    if (/^20\d\d-\d\d-\d\dT/.test(v) && v > day) return "now";
    return (
      trashNames.get(v) ??
      v.replace(/(cloudreve:\/\/trash\/)([0-9a-f-]{36})/g, (all, start, name) => start + (trashNames.get(name) ?? name))
    );
  }
  return v;
};

async function collect() {
  const log = [];
  trashNames.clear();
  const ask = async (method, p, body) => {
    const answer = await api(method, p, body, true);
    log.push([method, p, body, answer]);
    return answer.data;
  };
  // All pages of a list.
  const pages = async (address, more = {}, most = 100) => {
    const files = [];
    for (let next; most-- > 0; ) {
      const res = await ask(
        "GET",
        "/file?" + query({ uri: address, page_size: 700, ...more, ...(next && { next_page_token: next }) }),
      );
      files.push(...(res?.files ?? []));
      next = res?.pagination?.next_token;
      if (!next) break;
    }
    return files;
  };
  const trash = async () => {
    const files = await pages("cloudreve://trash", { page_size: 1500 });
    files.forEach((f) => trashNames.set(f.path.split("/").pop(), `trashed ${f.id}`));
    return files;
  };

  for (const order_by of ["name", "size", "created_at", "updated_at"]) {
    for (const order_direction of ["asc", "desc"]) {
      await pages(uri("Large"), { order_by, order_direction });
      await pages(uri("Photos/2021-05"), { order_by, order_direction, page_size: 50 });
    }
  }
  const search = (q) => pages(uri() + "?" + q, { page_size: 90 }, 6);
  for (const q of [
    "name=Invoice",
    "name=000077",
    "name=invoice&case_folding",
    "name=*.pdf&name=Report*",
    "name=Invoice&name=Budget&use_or",
  ])
    await search(q);
  for (const q of [
    "name=IMG_*5.jpg",
    "type=folder&name=Part",
    "type=file&name=a",
    "meta_tag:holiday=",
    "exact_meta_tag:holiday=%232ec4b6",
  ])
    await search(q);
  for (const q of [
    "meta_exif:iso=1600",
    "size_gte=4000000&size_lte=4100000",
    "name=Letter&meta_tag:none=",
    "category=image",
    "name=%25",
    "name=_",
  ])
    await search(q);
  await pages(uri("Documents/Project 03") + "?name=Notes", { page_size: 40 });
  await pages("cloudreve://shared_with_me");
  await pages("cloudreve://trash?name=o", { page_size: 60 });
  await trash();
  for (const folder of ["", "Photos", "Documents", "Large", "Camera", "Documents/Project 01/Part 02"]) {
    await ask(
      "GET",
      "/file/info?" + query({ uri: uri(folder || "Large/folder-01"), extended: true, folder_summary: true }),
    );
  }
  await ask("GET", "/fylvo/tags");
  // The log is written a little later than what it tells.
  await new Promise((r) => setTimeout(r, 8000));
  await ask("GET", "/user/setting/activity");
  for (const more of [
    {},
    { group: "account" },
    { group: "files" },
    { account: me() },
    { account: me(), group: "account" },
  ]) {
    for (let next = 0, i = 0; i < 3; i++) {
      const res = await ask("GET", "/admin/activity?" + query({ ...more, ...(next && { next }) }));
      if (!(next = res?.next)) break;
    }
  }
  for (const order_by of ["name", "size", "id", "created_at"]) {
    await ask("POST", "/admin/file", { page: 1, page_size: 50, order_by, order_direction: "desc" });
    await ask("POST", "/admin/file", {
      page: 3,
      page_size: 50,
      order_by,
      order_direction: "asc",
      conditions: { file_name: "a" },
    });
  }

  // Changes, each with something that is refused.
  const paths = (files, from, to) => files.slice(from, to).map((f) => f.path);
  const camera = await pages(uri("Camera"), { order_by: "name", order_direction: "asc" });
  const none = uri("Camera/none.jpg");
  await ask("PATCH", "/file/metadata", {
    uris: [...paths(camera, 0, 300), none],
    patches: [
      { key: "tag:new", value: "#fff" },
      { key: "exif:x", remove: true },
    ],
  });
  await ask("POST", "/file/move", { uris: [...paths(camera, 300, 700), none], dst: uri("Large") });
  await ask("POST", "/file/move", { uris: paths(camera, 700, 900), dst: uri("Large"), copy: true });
  await ask("POST", "/file/move", {
    uris: [uri("Photos/2021-05"), uri("Documents/Project 02")],
    dst: uri("Large"),
    copy: true,
  });
  await ask("POST", "/file/move", { uris: paths(camera, 700, 720), dst: uri("Large"), copy: true });
  await ask("POST", "/file/create", { uri: uri("Large/FOLDER-01"), type: "folder" });
  await ask("POST", "/file/create", { uri: uri("Large/földer ſ ı"), type: "folder" });
  await ask("POST", "/file/create", { uri: uri("Large/FÖLDER S I"), type: "folder" });
  await ask("POST", "/file/rename", { uri: camera[1000].path, new_name: camera[1001].name.toUpperCase() });
  await ask("POST", "/file/rename", { uri: camera[1000].path, new_name: "renamed.jpg" });
  await ask("DELETE", "/file", {
    uris: [...paths(camera, 1001, 1500), none, uri("Documents/Project 05"), uri("Photos/2021-06")],
  });
  const gone = (await trash()).filter((f) => f.metadata["sys:restore_uri"].match(/Camera|Project|2021/));
  await ask("POST", "/file/create", { uri: uri(`Camera/${camera[1001].name}`), type: "file" });
  await ask("POST", "/file/restore", { uris: [...gone.map((f) => f.path), "cloudreve://trash/none"] });
  await trash();
  await ask("DELETE", "/file", {
    uris: paths(await pages(uri("Photos/2021-07"), {}, 1), 0, 100),
    skip_soft_delete: true,
  });
  await ask("DELETE", "/file/trash");
  await trash();
  for (const folder of [
    "Camera",
    "Large",
    "Photos/2021-05",
    "Large/2021-05",
    "Photos/2021-06",
    "Photos/2021-07",
    "Large/Project 02/Part 03",
  ]) {
    await pages(uri(folder), { order_by: "name", order_direction: "asc" });
    await ask("GET", "/file/info?" + query({ uri: uri(folder), extended: true, folder_summary: true }));
  }
  await ask("GET", "/fylvo/tags");
  await ask("GET", "/user/capacity");
  await ask("GET", "/fylvo/space?refresh=true");
  await signIn(later);
  await pages(uri());
  await pages("cloudreve://trash");
  await ask("GET", "/file?" + query({ uri: `cloudreve://${me()}x@my/Large`, page_size: 10 }));
  // The names in the trash are known only now.
  return log.map(([method, p, body, answer]) => [
    `${method} ${p} ${JSON.stringify(plain(body) ?? "")}`,
    JSON.stringify(plain(answer)),
  ]);
}

const { old: before, new: after } = await answersOf(collect);
let different = 0;
before.forEach(([request, answer], i) => {
  const [otherRequest, other] = after[i] ?? [];
  if (request === otherRequest && answer === other) return;
  if (++different > 15) return;
  let at = 0;
  while (answer[at] === other?.[at] && at < answer.length) at++;
  console.log(
    `${i}: ${request.slice(0, 300)}\n  old: ...${answer.slice(
      Math.max(0, at - 120),
      at + 160,
    )}\n  new: ...${other?.slice(Math.max(0, at - 120), at + 160)}`,
  );
});
const errors = before.filter(([, answer]) => !answer.startsWith('{"code":0')).length;
console.log(
  `${before.length} answers (${errors} of them errors), ${
    different + Math.abs(after.length - before.length)
  } different`,
);
process.exitCode = different || after.length != before.length ? 1 : 0;

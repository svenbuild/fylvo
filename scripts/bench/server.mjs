// Measures server programs against each other over HTTP, on an account with many files (see seed/main.go).
// Each round starts every program once, in turn one or the other first, on a fresh copy of the same data.
// Shows median and 95th percentile per step in milliseconds, as the server answers (nothing is drawn). The content
// of most files is not on the disk, so deleting does not include removing it. Needs an idle computer.
//
// Usage: node scripts/bench/server.mjs --old <program> --new <program> --seed <program> (more in lib.mjs)
import { api, compare, later, me, opt, query, signIn, trash, uri } from "./lib.mjs";

const list = (address, more = {}) => api("GET", "/file?" + query({ uri: address, page_size: 100, ...more }));

// How many files one request names.
const batch = +opt("batch", 1000);
// How many versions and thumbnails the database still has: what is deleted is cleaned up after the answer.
const stored = async () =>
  (
    await api("POST", "/admin/entity", {
      page: 1,
      page_size: 10,
      order_by: "id",
      order_direction: "desc",
    })
  ).pagination.total_items;
// Deletes something with so many versions and thumbnails, waits until they are gone, returns the time of all.
const timed = async (s, versions, remove) => {
  const expected = (await stored()) - versions;
  const start = performance.now();
  await remove();
  s.answer = performance.now() - start;
  while ((await stored()) > expected) await new Promise((r) => setTimeout(r, 20));
  return performance.now() - start;
};
const firstOf = async (folder, n) => (await list(uri(folder), { page_size: n })).files.map((f) => f.path);

// [name, how often per round, action(i, state), before(i, state)]: only the action is timed.
const steps = [
  ["list 20 000 entries by name", 5, () => list(uri("Large"), { order_by: "name", order_direction: "asc" })],
  ["list 20 000 entries by date", 5, () => list(uri("Large"), { order_by: "updated_at", order_direction: "desc" })],
  ["list 20 000 entries by size", 5, () => list(uri("Large"), { order_by: "size", order_direction: "desc" })],
  [
    "last page of 20 000 entries by name",
    5,
    (i, s) =>
      list(uri("Large"), {
        order_by: "name",
        order_direction: "asc",
        next_page_token: s.last,
      }),
    async (i, s) => {
      for (let next = ""; !s.last; ) {
        const res = await list(uri("Large"), {
          order_by: "name",
          order_direction: "asc",
          page_size: 1900,
          ...(next && { next_page_token: next }),
        });
        if (!res.pagination.next_token) s.last = next;
        next = res.pagination.next_token;
      }
    },
  ],
  [
    "last page of 20 000 entries by date",
    5,
    (i, s) =>
      list(uri("Large"), {
        order_by: "created_at",
        order_direction: "asc",
        next_page_token: s.lastDate,
      }),
    async (i, s) => {
      for (let next = ""; !s.lastDate; ) {
        const res = await list(uri("Large"), {
          order_by: "created_at",
          order_direction: "asc",
          page_size: 1900,
          ...(next && { next_page_token: next }),
        });
        if (!res.pagination.next_token) s.lastDate = next;
        next = res.pagination.next_token;
      }
    },
  ],
  ["list a folder of photos", 5, () => list(uri("Photos/2021-05"), { order_by: "name", order_direction: "asc" })],
  ["list the trash", 5, () => list("cloudreve://trash")],
  ["search a name, 100 results", 3, () => list(uri() + "?name=" + encodeURIComponent("Invoice"))],
  ["search a rare name", 3, () => list(uri() + "?name=" + encodeURIComponent("000777"))],
  ["search a tag", 3, () => list(uri() + "?meta_tag:holiday=")],
  [
    "details of a file",
    5,
    () =>
      api(
        "GET",
        "/file/info?" +
          query({
            uri: uri("Photos/2021-05/IMG_202105_00001.jpg"),
            extended: true,
          }),
      ),
  ],
  [
    "size of a folder with 30 000 photos",
    1,
    () => api("GET", "/file/info?" + query({ uri: uri("Photos"), folder_summary: true })),
  ],
  [
    "size of a folder with 40 000 documents",
    1,
    () => api("GET", "/file/info?" + query({ uri: uri("Documents"), folder_summary: true })),
  ],
  ["history of a folder", 3, () => api("GET", "/file/activity?" + query({ uri: uri("Large") }))],
  ["shared with me", 3, () => list("cloudreve://shared_with_me")],
  ["own sign-ins", 3, () => api("GET", "/user/setting/activity")],
  ["admin: log of one account", 3, () => api("GET", "/admin/activity?" + query({ account: me() }))],
  [
    "admin: files of all accounts by size",
    1,
    () => api("POST", "/admin/file", { page: 1, page_size: 50, order_by: "size", order_direction: "desc" }),
  ],
  ["tags of the side bar", 5, () => api("GET", "/fylvo/tags")],
  ["preferences", 5, () => api("GET", "/fylvo/prefs")],
  ["inbox", 5, () => api("GET", "/fylvo/inbox")],
  ["used space", 5, () => api("GET", "/user/capacity")],
  ["my shares", 5, () => api("GET", "/share?page_size=50")],
  ["home folder of an account registered later", 5, () => list(uri()), (i) => i || signIn(later)],
  ["overview: what needs space", 1, () => api("GET", "/fylvo/space"), () => signIn()],
  [
    "admin: list files",
    3,
    () =>
      api("POST", "/admin/file", {
        page: 1,
        page_size: 50,
        order_by: "id",
        order_direction: "desc",
      }),
  ],
  ["admin: summary", 1, () => api("GET", "/admin/summary?generate=true")],
  [
    "create a folder among 20 000 entries",
    10,
    (i) =>
      api("POST", "/file/create", {
        uri: uri(`Large/new ${i}`),
        type: "folder",
      }),
  ],
  [
    "upload a small file among 20 000 entries",
    10,
    (i) => api("PUT", "/file/content?" + query({ uri: uri(`Large/upload ${i}.txt`) }), "content"),
  ],
  [
    "rename among 20 000 entries",
    10,
    (i) =>
      api("POST", "/file/rename", {
        uri: uri(`Large/upload ${i}.txt`),
        new_name: `renamed ${i}.txt`,
      }),
  ],
  [
    `tag ${batch} files`,
    1,
    (i, s) => api("PATCH", "/file/metadata", { uris: s.files, patches: [{ key: "tag:new", value: "#2ec4b6" }] }),
    async (i, s) => (s.files = await firstOf("Camera", batch)),
  ],
  [
    `put ${batch} files into the trash`,
    1,
    (i, s) => api("DELETE", "/file", { uris: s.files }),
    async (i, s) => (s.files = await firstOf("Camera", batch)),
  ],
  [
    `restore ${batch} files from the trash`,
    1,
    (i, s) => api("POST", "/file/restore", { uris: s.files }),
    async (i, s) => {
      const { files } = await list("cloudreve://trash", { page_size: 2000 });
      s.files = files.filter((f) => f.metadata["sys:restore_uri"].includes("/Camera/")).map((f) => f.path);
      if (s.files.length != batch) throw new Error(`${s.files.length} files in the trash`);
    },
  ],
  [
    `move ${batch} files among 20 000 entries`,
    1,
    (i, s) => api("POST", "/file/move", { uris: s.files, dst: uri("Large") }),
    async (i, s) => (s.files = await firstOf("Camera", batch)),
  ],
  [
    "copy the folder with the other photos of the camera",
    1,
    () => api("POST", "/file/move", { uris: [uri("Camera")], dst: uri("Large"), copy: true }),
  ],
  // Photos with a thumbnail each. All: from the request until the last version is cleaned up.
  [
    "delete 50 photos for good, all",
    1,
    (i, s) => timed(s, 100, () => api("DELETE", "/file", { uris: s.files, skip_soft_delete: true })),
    async (i, s) => (s.files = await firstOf("Photos/2022-05", 50)),
  ],
  ["delete 50 photos for good, answer", 1, (i, s) => s.answer],
  [`empty the trash of ${trash} files, all`, 1, (i, s) => timed(s, trash, () => api("DELETE", "/file/trash"))],
  [`empty the trash of ${trash} files, answer`, 1, (i, s) => s.answer],
];

await compare(steps);

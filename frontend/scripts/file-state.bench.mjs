// Measures how long the state of the file view holds up the page in a folder with many files, for the web
// app of an old and a new checkout in turn.
//
// Usage: node scripts/file-state.bench.mjs --old <frontend folder> [--files 10000] [--rounds 10]
import fs from "node:fs";
import { file, fileState } from "./fileState.mjs";

const args = process.argv.slice(2);
const opt = (name, fallback) => (args.includes("--" + name) ? args[args.indexOf("--" + name) + 1] : fallback);
const count = +opt("files", 10000);
const rounds = +opt("rounds", 10);
const states = { old: opt("old") && (await fileState(opt("old"))), new: await fileState() };
const folder = "cloudreve://my/Large";
const results = {};

function measure(which, m) {
  const time = (step, f) => {
    const start = performance.now();
    f();
    ((results[step] ??= {})[which] ??= []).push(performance.now() - start);
  };
  const send = (action) => (state = m.default(state, action));
  let state = m.default(undefined, { type: "" });
  const pages = Array.from({ length: count / 100 }, (_, p) => ({
    files: Array.from({ length: 100 }, (_, i) => file(p * 100 + i)),
    pagination: { next_token: "t" + p, page_size: 100 },
  }));
  time(`load ${count} files, page by page`, () =>
    pages.forEach((page, p) => {
      send(m.appendTreeCache({ index: 0, value: [page.files, folder] }));
      send((p ? m.appendListResponse : m.applyListResponse)({ index: 0, value: page }));
    }),
  );
  time("100 thumbnails arrive", () => {
    for (let i = count - 100; i < count; i++) {
      const thumb = { url: "https://example.com/" + i, expires: "2030-01-01T00:00:00Z" };
      if (m.setThumbCache) {
        send(m.setThumbCache({ index: 0, value: [file(i).path, thumb, "e" + i] }));
      } else {
        // Not in the state any more, see src/redux/thumbCache.ts.
        m.rememberThumb(0, file(i).path, { src: thumb.url, expires: thumb.expires, entity: "e" + i });
      }
    }
  });
  // Spread over the list: the further down a file is, the longer the old state looked for it.
  const tagged = (n) => Array.from({ length: n }, (_, i) => file((i * count) / n, { metadata: { "tag:a": "" } }));
  for (const n of [100, 1000]) {
    send(m.setSelected({ index: 0, value: tagged(n) }));
    time(`${n} selected files get a tag`, () =>
      send(
        m.fileUpdated({ index: 0, value: tagged(n).map((f) => ({ oldPath: f.path, file: f, includeMetadata: true })) }),
      ),
    );
  }
  send(m.setSelected({ index: 0, value: pages.flatMap((page) => page.files) }));
  time("10 files are taken out of a selection of all, one by one", () => {
    for (let i = 0; i < 10; i++) send(m.removeSelected({ index: 0, value: file(i).path }));
  });
}

for (let round = 0; round <= rounds; round++) {
  const both = Object.entries(states).filter(([, m]) => m);
  for (const [which, m] of round % 2 ? both.reverse() : both) measure(which, m);
  // The first round only warms up.
  if (!round) Object.keys(results).forEach((step) => delete results[step]);
}
const quantile = (v, q) => +[...v].sort((a, b) => a - b)[Math.ceil(q * v.length) - 1].toFixed(1);
const table = Object.entries(results).map(([step, by]) => ({
  step,
  ...Object.fromEntries(
    Object.entries(by).flatMap(([w, v]) => [
      [w + " ms", quantile(v, 0.5)],
      [w + " p95", quantile(v, 0.95)],
    ]),
  ),
  ...(by.old && { "less %": +(100 - (100 * quantile(by.new, 0.5)) / quantile(by.old, 0.5)).toFixed(1) }),
}));
console.table(table);
if (opt("out"))
  fs.writeFileSync(opt("out"), JSON.stringify({ files: count, rounds, table, samples: results }, null, 1));

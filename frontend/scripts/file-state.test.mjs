// The state of the file view: pages that are added, files that change, all of it frozen as before.
// Run by scripts/test.sh, needs the packages of the web app.
import assert from "node:assert/strict";
import { test } from "node:test";
import { file, fileState } from "./fileState.mjs";

const m = await fileState();
const folder = "cloudreve://my/Large";
const page = (from, more) => ({
  files: [0, 1, 2].map((i) => file(from + i)),
  pagination: { next_token: "t" + from },
  ...more,
});
const frozen = (o) => typeof o != "object" || !o || (Object.isFrozen(o) && Object.values(o).every(frozen));
const run = (...actions) => actions.reduce(m.default, m.default(undefined, { type: "" }))[0];
const list = (...value) =>
  value.map((v, i) => (i ? m.appendListResponse : m.applyListResponse)({ index: 0, value: v }));

test("a page is added behind the others, with its own details", () => {
  const fm = run(...list(page(0, { mixed_type: true }), page(3), page(6)));
  assert.deepEqual(
    fm.list.files.map((f) => f.id),
    ["f0", "f1", "f2", "f3", "f4", "f5", "f6", "f7", "f8"],
  );
  assert.equal(fm.list.pagination.next_token, "t6");
  assert.equal(fm.list.mixed_type, undefined);
  assert.ok(frozen(fm));
  // Without a list before it.
  assert.equal(run(m.appendListResponse({ index: 0, value: page(0) })).list.files.length, 3);
});

test("the last page of a search whose folders are gone ends the list", () => {
  // The server answers with null then.
  const last = { files: [], pagination: null };
  m.completeAnswer(last, 100, 50);
  const fm = run(...list(page(0), last));
  assert.equal(fm.list.files.length, 3);
  assert.equal(fm.list.pagination.next_token, undefined);
  // A larger page leaves the page size of the list and of its view as they are.
  const large = { files: [], pagination: { page: 0, page_size: 2000, next_token: "t" }, view: { page_size: 2000 } };
  m.completeAnswer(large, 100, 50);
  assert.deepEqual(large, {
    files: [],
    pagination: { page: 0, page_size: 50, next_token: "t" },
    view: { page_size: 100 },
  });
  // Any other answer stays as it is.
  const normal = { files: [], pagination: { page: 0, page_size: 70 }, view: { page_size: 70 } };
  m.completeAnswer(normal, 100);
  assert.deepEqual(normal, { files: [], pagination: { page: 0, page_size: 70 }, view: { page_size: 70 } });
});

test("the tree keeps what it knows of a folder and names each folder in it once", () => {
  const [a, b, closed] = [file(0), file(50), file(100, { closed: true })];
  const fm = run(
    m.appendTreeCache({ index: 0, value: [[a, file(1), closed], folder] }),
    m.appendTreeCache({ index: 0, value: [[file(2)], a.path] }),
    m.appendTreeCache({ index: 0, value: [[{ ...a, size: 7 }, b], folder] }),
    m.appendTreeCache({ index: 0, value: [[{ ...b, size: 8 }], undefined] }),
  );
  assert.deepEqual(fm.tree[folder], { children: [a.path, b.path] });
  assert.deepEqual(fm.tree[a.path], { file: { ...a, size: 7 }, children: [] });
  assert.equal(fm.tree[b.path].file.size, 8);
  assert.equal(Object.keys(fm.tree).length, 6);
  assert.ok(frozen(fm));
});

test("changed files are changed in the list, the selection and the tree", () => {
  const renamed = { ...file(1), name: "a.jpg", path: folder + "/a.jpg", owned: false };
  const fm = run(
    ...list(page(0)),
    m.appendTreeCache({ index: 0, value: [page(0).files, folder] }),
    m.setSelected({ index: 0, value: [file(1), file(2)] }),
    m.fileUpdated({
      index: 0,
      value: [
        { oldPath: file(1).path, file: renamed },
        // The second change is made to the file as the first one left it.
        { oldPath: renamed.path, file: { ...renamed, size: 9, metadata: { "tag:a": "" } }, includeMetadata: true },
        { oldPath: folder + "/none.jpg", file: file(77) },
      ],
    }),
  );
  const now = { ...file(1), name: "a.jpg", path: renamed.path, size: 9, metadata: { "tag:a": "" } };
  assert.deepEqual(
    fm.list.files.map((f) => f.path),
    [file(0).path, renamed.path, file(2).path],
  );
  assert.deepEqual({ ...fm.list.files[1] }, { ...now, shared: undefined }); // owned is not among what changes
  assert.deepEqual(Object.keys(fm.selected).sort(), [file(2).path, renamed.path].sort());
  assert.equal(fm.tree[file(1).path], undefined);
  assert.equal(fm.tree[renamed.path].file.size, 9);
  assert.ok(frozen(fm));

  // A file that is not in the list leaves it as it is, so nothing is drawn again.
  const other = { index: 0, value: [{ oldPath: file(77).path, file: file(77) }] };
  assert.equal(m.default([fm, fm], m.fileUpdated(other))[0].list, fm.list);
});

test("a thumbnail is known until its file changes or goes", () => {
  const src = (index, i) => m.knownThumb(index, file(i))?.src;
  const pass = m.thumbMiddleware()((action) => action);
  const remember = () =>
    [0, 1].forEach((index) => [1, 2].forEach((i) => m.rememberThumb(index, file(i).path, { src: `${index}-${i}` })));
  remember();
  assert.deepEqual([src(0, 1), src(1, 1), src(0, 2), src(0, 3)], ["0-1", "1-1", "0-2", undefined]);
  pass(m.setSelected({ index: 0, value: [file(1)] }));
  assert.equal(src(0, 1), "0-1");
  // A changed file in both file managers, a removed one where it was removed.
  pass(m.fileUpdated({ index: 0, value: [{ oldPath: file(1).path, file: file(9) }] }));
  assert.deepEqual([src(0, 1), src(1, 1), src(0, 2)], [undefined, undefined, "0-2"]);
  pass(m.removeTreeCache({ index: 0, value: [file(2).path] }));
  assert.deepEqual([src(0, 2), src(1, 2)], [undefined, "1-2"]);
  m.forgetThumbs(1, [file(2).path]);
  assert.equal(src(1, 2), undefined);

  // Only so many are kept: the oldest go, one that came again is not old.
  remember();
  for (let i = 100; i < 50098; i++) {
    m.rememberThumb(0, file(i).path, { src: "x" });
    if (i == 200) m.rememberThumb(0, file(1).path, { src: "again" });
  }
  assert.deepEqual([src(0, 1), src(0, 2), src(1, 1), src(1, 2)], ["again", undefined, undefined, "1-2"]);
});

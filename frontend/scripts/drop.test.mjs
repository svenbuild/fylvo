// Files dropped on the page, one of which cannot be read.
// Run by scripts/test.sh, needs the packages of the web app.
import assert from "node:assert/strict";
import { test } from "node:test";
import { load } from "./bundle.mjs";

const { getAllFileEntries } = await load("component/Uploader/core/utils/helper.ts", [
  [
    /^\.\.\//,
    "export default class {}; export class UploaderError {}; export const UploaderErrorName = {}, inConnectedStorage = 0;",
  ],
]);
const readable = (name) => ({ isFile: true, fullPath: "/" + name, file: (ok) => ok({ name }) });
const broken = { isFile: true, fullPath: "/broken", file: (_, fail) => fail?.(new Error("NotReadableError")) };
const folder = (...parts) => ({
  isDirectory: true,
  createReader: () => ({
    readEntries: (ok, fail) => (parts[0] == "broken" ? fail(new Error("gone")) : ok(parts.splice(0, 1).flat())),
  }),
});
const drop = async (...entries) =>
  (await getAllFileEntries(entries.map((e) => ({ webkitGetAsEntry: () => e })))).map((f) => f?.name);

test("the other files are taken", { timeout: 5000 }, async () => {
  assert.deepEqual(await drop(readable("a"), broken, folder([readable("b"), broken], [readable("c")])), [
    "a",
    "b",
    "c",
  ]);
});

test("a folder that cannot be read does not stop the rest", { timeout: 5000 }, async () => {
  assert.deepEqual(await drop(folder("broken"), readable("a")), ["a"]);
});

// What draw.io asks the web app for. Run by scripts/test.sh, needs the packages of the web app.
import assert from "node:assert/strict";
import { test } from "node:test";
import { load } from "./bundle.mjs";

const { handleRemoteInvoke } = await load("component/Viewers/DrawIO/drawio.ts", [
  [/session$/, "export default { currentUser: () => globalThis.user };"],
  [/^\.\.\//, "export const fileExtension = 0, saveDrawIO = 0, getFileInfo = 0;"],
]);

test("the question who is signed in gets an answer, without the name and the ID", async () => {
  const log = console.log;
  console.log = () => {};
  for (const user of [undefined, { id: "u1", nickname: "Alex" }]) {
    globalThis.user = user;
    const sent = [];
    const editor = { postMessage: (m) => sent.push(JSON.parse(m)) };
    await handleRemoteInvoke(editor, { funtionName: "getCurrentUser", msgMarkers: { id: 7 } });
    assert.deepEqual(sent, [{ action: "remoteInvokeResponse", msgMarkers: { id: 7 }, resp: [null] }]);
  }
  console.log = log;
});

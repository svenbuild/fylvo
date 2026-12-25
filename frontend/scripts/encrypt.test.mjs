// The encryption of an upload gives the same bytes as AES-256-CTR of Node over the whole file, wherever a
// slice starts. Run by scripts/test.sh, needs the packages of the web app.
import assert from "node:assert/strict";
import { createCipheriv, randomBytes } from "node:crypto";
import { test } from "node:test";
import { load } from "./bundle.mjs";

const { EncryptedBlob } = await load("component/Uploader/core/uploader/encrypt/blob.ts");
const key = randomBytes(32);
const metadata = (iv) => ({
  algorithm: "aes-256-ctr",
  key_plain_text: key.toString("base64"),
  iv: iv.toString("base64"),
});

// The data as it stands at a block of the file, the counter calculated as one 128-bit number.
function expected(iv, block, data) {
  const counter = (BigInt("0x" + iv.toString("hex")) + BigInt(block)) % 2n ** 128n;
  const start = Buffer.from(counter.toString(16).padStart(32, "0"), "hex");
  return createCipheriv("aes-256-ctr", key, start).update(data);
}

const GB = 2 ** 30;
const ivs = [
  randomBytes(16),
  Buffer.alloc(16),
  Buffer.alloc(16, 0xff),
  Buffer.from("00".repeat(8) + "ff".repeat(8), "hex"),
];

test("a slice at any place of a large file", async () => {
  const data = randomBytes(100);
  for (const iv of ivs) {
    for (const offset of [0, 16, 5 * 2 ** 20, 63 * GB, 64 * GB - 32, 64 * GB, 65 * GB, 5000 * GB]) {
      const got = Buffer.from(await new EncryptedBlob(new Blob([data]), metadata(iv), offset).arrayBuffer());
      assert.ok(got.equals(expected(iv, offset / 16, data)), `offset ${offset}`);
    }
  }
});

test("a slice that starts within a block, read in several parts", async () => {
  const data = randomBytes(300000);
  for (const iv of ivs) {
    const whole = expected(iv, 0, data);
    const blob = new EncryptedBlob(new Blob([data]), metadata(iv));
    for (const [start, end] of [
      [0, 300000],
      [5, 300000],
      [16, 200001],
      [70001, 299999],
      [3, 9],
    ]) {
      const got = Buffer.from(await blob.slice(start, end).arrayBuffer());
      assert.ok(got.equals(whole.subarray(start, end)), `${start} to ${end}`);
    }
    const again = Buffer.from(await blob.slice(7, 250000).slice(9, 200000).arrayBuffer());
    assert.ok(again.equals(whole.subarray(16, 200007)), "a slice of a slice");
  }
});

test("parts of any length", async () => {
  const data = randomBytes(1000);
  const stream = () =>
    new ReadableStream({
      start(controller) {
        for (let at = 0, n = 1; at < data.length; at += n, n += 3)
          controller.enqueue(new Uint8Array(data.subarray(at, at + n)));
        controller.close();
      },
    });
  for (const offset of [0, 5]) {
    const got = Buffer.from(await new EncryptedBlob({ stream }, metadata(ivs[0]), offset).arrayBuffer());
    const whole = expected(ivs[0], 0, Buffer.concat([Buffer.alloc(offset), data]));
    assert.ok(got.equals(whole.subarray(offset)), `offset ${offset}`);
  }
});

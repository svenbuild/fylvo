// Run by scripts/test.sh, needs no packages.
import assert from "node:assert/strict";
import { test } from "node:test";
import { formatBytes } from "../src/pages/popup/utils.ts";

test("sizes up to petabytes have a unit", () => {
  assert.equal(formatBytes(0), "0 B");
  assert.equal(formatBytes(1536), "1.5 KB");
  assert.equal(formatBytes(3 * 1024 ** 3), "3 GB");
  assert.equal(formatBytes(1.5 * 1024 ** 4), "1.5 TB");
  assert.equal(formatBytes(2 * 1024 ** 5), "2 PB");
});

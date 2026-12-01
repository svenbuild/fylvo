import assert from "node:assert/strict";
import { test } from "node:test";
import { parseGo, parseGradle, parseIgnored, parseRust, parseWeb, report } from "./scan.mjs";

const json = (o) => JSON.stringify(o, null, 2) + "\n";

test("go: only what is called, once", () => {
  const finding = (osv, trace) => json({ finding: { osv, trace: [{ module: "m", version: "v1", ...trace }] } });
  const osv = json({ osv: { id: "GO-1", aliases: ["CVE-1"], summary: "bad" } });
  const text =
    json({ config: {} }) +
    osv +
    finding("GO-1", { function: "F" }) +
    finding("GO-1", { function: "G" }) +
    finding("GO-2", {});
  assert.deepEqual(parseGo(text), [{ ids: ["GO-1", "CVE-1"], name: "m v1", title: "bad" }]);
  assert.throws(() => parseGo(""));
});

test("web: from high, and a broken answer is an error", () => {
  const line = (severity) =>
    JSON.stringify({
      type: "auditAdvisory",
      data: {
        advisory: {
          severity,
          github_advisory_id: "GHSA-" + severity,
          cves: [],
          module_name: "m",
          findings: [{ version: "1" }],
          title: "t",
        },
      },
    });
  const text = ["warning", line("moderate"), line("high"), line("critical"), '{"type":"auditSummary"}'].join("\n");
  assert.deepEqual(
    parseWeb(text).map((p) => p.ids[0]),
    ["GHSA-high", "GHSA-critical"],
  );
  assert.throws(() => parseWeb('{"type":"error"}'));
});

test("rust", () => {
  const v = { advisory: { id: "RUSTSEC-1", aliases: ["CVE-2"], title: "t" }, package: { name: "p", version: "1" } };
  assert.deepEqual(parseRust(JSON.stringify({ vulnerabilities: { list: [v] } })), [
    { ids: ["RUSTSEC-1", "CVE-2"], name: "p 1", title: "t" },
  ]);
  assert.throws(() => parseRust(""));
});

test("gradle: the version that is used", () => {
  const text = [
    "releaseRuntimeClasspath - Runtime classpath",
    "+--- androidx.core:core-ktx:1.15.0",
    "|    +--- org.jetbrains.kotlin:kotlin-stdlib:1.8.22 -> 2.0.21 (*)",
    "|    \\--- androidx.core:core:1.15.0 (c)",
    "+--- androidx.compose.ui:ui -> 1.7.6",
    "+--- org.old:lib:1.0 -> org.new:lib:2.0",
    "\\--- org.strict:lib:{strictly 1.2.3} -> 1.2.3 (c)",
  ].join("\n");
  assert.deepEqual(parseGradle(text), [
    "androidx.core:core-ktx 1.15.0",
    "org.jetbrains.kotlin:kotlin-stdlib 2.0.21",
    "androidx.core:core 1.15.0",
    "androidx.compose.ui:ui 1.7.6",
    "org.new:lib 2.0",
    "org.strict:lib 1.2.3",
  ]);
  assert.throws(() => parseGradle("FAILURE: Build failed"));
  assert.throws(() => parseGradle(text + "\n+--- org.missing:lib:1.0 FAILED"));
});

test("the ignore list ends a problem until its day, under any of its names", () => {
  const ignored = parseIgnored("# comment\n\nCVE-1 2026-12-31 not used here\nCVE-2 2026-01-01 over\n", "2026-12-01");
  const problems = [
    { ids: ["GO-1", "CVE-1"], name: "a 1", title: "x | y" },
    { ids: ["GO-2", "CVE-2"], name: "b 1", title: "" },
    { ids: ["GO-2", "CVE-2"], name: "b 1", title: "" },
  ];
  const { open, text } = report("go", problems, ignored);
  assert.deepEqual(
    open.map((p) => p.ids[0]),
    ["GO-2"],
  );
  assert.match(text, /go: 1 open, 1 ignored/);
  assert.match(text, /\| GO-1 \| a 1 \| x {3}y \| not used here \|/);
  assert.throws(() => parseIgnored("CVE-1 no day", "2026-12-01"));
});

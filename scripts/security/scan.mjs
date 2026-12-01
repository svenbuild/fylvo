// Known security problems in what Fylvo is built from. Prints a table (on GitHub only into the summary of the run)
// and fails if there is one that is not in ignore.txt. Nothing is sent but the names and versions of packages.
//
// Usage: node scripts/security/scan.mjs go       needs govulncheck: only code that is really reachable counts
//        node scripts/security/scan.mjs web      yarn audit of web app and desktop UI: what is shipped, from "high"
//        node scripts/security/scan.mjs rust     needs cargo-audit
//        node scripts/security/scan.mjs android  needs the JDK and SDK of the app; asks osv.dev
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const root = path.join(here, "../..");

// The output of a program. The audits of yarn and cargo end with an error code if they find something.
function output(dir, program, ...args) {
  const options = {
    cwd: path.join(root, dir),
    encoding: "utf8",
    maxBuffer: 1 << 30,
    stdio: ["ignore", "pipe", "inherit"],
  };
  try {
    return execFileSync(program, args, options);
  } catch (e) {
    if (!args.includes("audit") || typeof e.stdout != "string") throw e;
    return e.stdout;
  }
}

// Each parser returns { ids, name, title } of every problem and throws if the tool did not finish its work.

// govulncheck prints JSON objects one after the other, each starting and ending with a line of a single bracket.
export function parseGo(text) {
  const messages = text
    .split(/^\}\n/m)
    .filter((m) => m.trim())
    .map((m) => JSON.parse(m + "}"));
  if (!messages.some((m) => m.config))
    throw new Error("govulncheck did not run");
  const osv = new Map(
    messages.filter((m) => m.osv).map((m) => [m.osv.id, m.osv]),
  );
  // A finding with a function is one whose vulnerable function is called.
  const called = messages
    .filter((m) => m.finding?.trace[0].function)
    .map((m) => m.finding);
  return [...new Map(called.map((f) => [f.osv, f])).values()].map((f) => ({
    ids: [f.osv, ...(osv.get(f.osv)?.aliases ?? [])],
    name: `${f.trace[0].module} ${f.trace[0].version}`,
    title: osv.get(f.osv)?.summary ?? "",
  }));
}

export function parseWeb(text) {
  const lines = text
    .split("\n")
    .filter((l) => l.startsWith("{"))
    .map((l) => JSON.parse(l));
  if (!lines.some((l) => l.type == "auditSummary"))
    throw new Error("yarn audit did not finish");
  return lines
    .filter((l) => l.type == "auditAdvisory")
    .map((l) => l.data.advisory)
    .filter((a) => ["high", "critical"].includes(a.severity))
    .map((a) => ({
      ids: [a.github_advisory_id, ...(a.cves ?? [])].filter(Boolean),
      name: `${a.module_name} ${a.findings.map((f) => f.version).join(", ")}`,
      title: `${a.title} (${a.severity})`,
    }));
}

export function parseRust(text) {
  return JSON.parse(text).vulnerabilities.list.map((v) => ({
    ids: [v.advisory.id, ...v.advisory.aliases],
    name: `${v.package.name} ${v.package.version}`,
    title: v.advisory.title,
  }));
}

// "+--- group:name:1.0 -> 1.1 (*)" of "gradlew dependencies": the version after the arrow is the one used.
export function parseGradle(text) {
  const found = new Set();
  for (const line of text.split("\n")) {
    const [, entry] =
      line.match(/--- ([\w.-]+:[\w.-]+.*?)(?: \([*cn]\))?$/) ?? [];
    if (!entry) continue;
    if (entry.endsWith(" FAILED"))
      throw new Error("Gradle did not resolve " + entry);
    const [asked, used] = entry.split(" -> ");
    const [group, name, version] = (used?.includes(":") ? used : asked).split(
      ":",
    );
    found.add(`${group}:${name} ${used?.split(":").at(-1) ?? version}`);
  }
  if (!found.size) throw new Error("Gradle listed no dependencies");
  return [...found];
}

export async function askOsv(packages) {
  const get = async (address, body) => {
    const res = await fetch(
      "https://api.osv.dev/v1/" + address,
      body && { method: "POST", body: JSON.stringify(body) },
    );
    if (!res.ok) throw new Error(`osv.dev answers ${res.status}`);
    return res.json();
  };
  const queries = packages.map((p) => ({
    package: { ecosystem: "Maven", name: p.split(" ")[0] },
    version: p.split(" ")[1],
  }));
  const problems = [];
  for (let i = 0; i < queries.length; i += 500) {
    const { results } = await get("querybatch", {
      queries: queries.slice(i, i + 500),
    });
    for (const [k, result] of results.entries()) {
      for (const { id } of result.vulns ?? []) {
        const v = await get("vulns/" + id);
        problems.push({
          ids: [id, ...(v.aliases ?? [])],
          name: packages[i + k],
          title: v.summary ?? "",
        });
      }
    }
  }
  return problems;
}

// Lines "<ID> <until, YYYY-MM-DD> <reason>". After that day the problem counts again.
export function parseIgnored(text, today) {
  const ignored = new Map();
  for (const line of text.split("\n")) {
    if (!line.trim() || line.startsWith("#")) continue;
    const m = line.match(/^(\S+) (\d{4}-\d\d-\d\d) (\S.*)$/);
    if (!m) throw new Error("ignore.txt, not understood: " + line);
    if (m[2] >= today) ignored.set(m[1], m[3]);
  }
  return ignored;
}

export function report(kind, problems, ignored) {
  const unique = [
    ...new Map(problems.map((p) => [p.ids[0] + p.name, p])).values(),
  ];
  const reason = (p) => p.ids.map((id) => ignored.get(id)).find(Boolean);
  const open = unique.filter((p) => !reason(p));
  const row = (p) =>
    `| ${[p.ids[0], p.name, p.title, reason(p) ?? ""]
      .map((c) => c.replace(/[|\n]/g, " "))
      .join(" | ")} |`;
  const table = unique.length
    ? [
        "| Problem | Package | | Ignored because |",
        "| --- | --- | --- | --- |",
        ...unique.map(row),
      ]
    : [];
  return {
    open,
    text: [
      `### ${kind}: ${open.length} open, ${
        unique.length - open.length
      } ignored`,
      "",
      ...table,
      "",
    ].join("\n"),
  };
}

const scans = {
  go: () => parseGo(output(".", "govulncheck", "-format", "json", "./...")),
  web: () =>
    ["frontend", "desktop/ui"].flatMap((dir) =>
      parseWeb(
        output(
          dir,
          "corepack",
          "yarn",
          "audit",
          "--groups",
          "dependencies",
          "--level",
          "high",
          "--json",
        ),
      ),
    ),
  rust: () => parseRust(output("desktop", "cargo", "audit", "--json")),
  android: () => {
    const args = [
      "--no-daemon",
      "-q",
      ":app:dependencies",
      "--configuration",
      "releaseRuntimeClasspath",
    ];
    return askOsv(parseGradle(output("android", "./gradlew", ...args)));
  },
};

if (process.argv[1] == fileURLToPath(import.meta.url)) {
  const kind = process.argv[2];
  if (!scans[kind])
    throw new Error("Usage: scan.mjs " + Object.keys(scans).join("|"));
  const list = fs.readFileSync(path.join(here, "ignore.txt"), "utf8");
  const ignored = parseIgnored(list, new Date().toISOString().slice(0, 10));
  const { open, text } = report(kind, await scans[kind](), ignored);
  if (process.env.GITHUB_STEP_SUMMARY)
    fs.appendFileSync(process.env.GITHUB_STEP_SUMMARY, text + "\n");
  else console.log(text);
  if (open.length) process.exitCode = 1;
}

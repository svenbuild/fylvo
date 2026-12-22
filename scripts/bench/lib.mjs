// What the measurements of this folder share: the account with many files, the server programs in turn on
// fresh copies of its data, the table of the results. Nothing here opens a window or listens beyond 127.0.0.1.
//
// Arguments of all of them: --old <program> [--new <program>] --seed <program of seed/main.go>
//   [--files 100000] [--trash 200] [--rounds 10] [--samples <most of a step in a round>] [--again: start twice]
//   [--minutes <no new round after>] [--only <regular expression>] [--port 5391] [--out <file>]
import { spawn, spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

const args = process.argv.slice(2);
export const opt = (name, fallback) => (args.includes("--" + name) ? args[args.indexOf("--" + name) + 1] : fallback);
const programs = [
  ["old", opt("old")],
  ["new", opt("new")],
].filter(([, program]) => program);
const files = +opt("files", 100000);
export const trash = +opt("trash", 200);
const rounds = +opt("rounds", 10);
const samples = +opt("samples", Infinity);
const minutes = +opt("minutes", Infinity);
const only = new RegExp(opt("only", "."), "i");
const port = +opt("port", 5391);
export const url = `http://127.0.0.1:${port}`;
export const user = {
  email: "bench@example.com",
  password: "password-of-bench",
};
// A second account, registered when the files of the first were there already.
export const later = {
  email: "later@example.com",
  password: "password-of-bench",
};
const hashOf = (file) => createHash("sha256").update(fs.readFileSync(file)).digest("hex").slice(0, 12);
// Made anew when the seed program or the server that makes it changes.
const template = path.join(
  os.tmpdir(),
  `fylvo-bench-${files}-${trash}-${hashOf(opt("seed"))}-${hashOf(programs[0][1])}`,
);
export const uri = (p = "") => "cloudreve://my" + (p && "/" + p.split("/").map(encodeURIComponent).join("/"));
export const query = (o) => new URLSearchParams(o).toString();

let token;
let id;
// The account that is signed in.
export const me = () => id;
// whole: the answer with its code, also when it is an error.
export async function api(method, p, body, whole) {
  const res = await fetch(url + "/api/v4" + p, {
    method,
    headers: {
      ...(token && { Authorization: "Bearer " + token }),
      ...(typeof body == "object" && { "Content-Type": "application/json" }),
    },
    body: typeof body == "object" ? JSON.stringify(body) : body,
  });
  const text = await res.text();
  const answer = JSON.parse(text);
  if (answer.code !== 0 && !whole) throw new Error(`${method} ${p}: ${text.slice(0, 500)}`);
  return whole ? answer : answer.data;
}
const ping = () =>
  fetch(url + "/api/v4/site/ping").then(
    () => true,
    () => false,
  );

async function startServer(program, dir) {
  if (await ping()) throw new Error(`Something else listens on port ${port}`);
  const copy = path.join(dir, path.basename(program));
  if (!fs.existsSync(copy)) fs.copyFileSync(program, copy);
  // The copied data can be from a run with another port.
  const config = path.join(dir, "data", "conf.ini");
  fs.writeFileSync(config, fs.readFileSync(config, "utf8").replace(/^Listen *=.*$/m, `Listen = 127.0.0.1:${port}`));
  const log = fs.openSync(path.join(dir, "server.log"), "a");
  const start = performance.now();
  const child = spawn(copy, {
    cwd: dir,
    stdio: ["ignore", log, log],
    windowsHide: true,
  });
  let ended = false;
  const exit = new Promise((resolve) => child.once("exit", resolve)).then(() => (ended = true));
  while (!(await ping())) {
    if (ended || performance.now() - start > 60000) {
      child.kill();
      throw new Error(
        "The server did not start:\n" + fs.readFileSync(path.join(dir, "server.log"), "utf8").slice(-2000),
      );
    }
    await new Promise((r) => setTimeout(r, 5));
  }
  return {
    startMs: performance.now() - start,
    stop: () => (child.kill(), exit),
    child,
  };
}

export const signIn = async (account = user) => {
  token = undefined;
  const login = await api("POST", "/session/token", account);
  token = login.token.access_token;
  id = login.user.id;
};

// The data folder every run starts from.
async function prepare() {
  if (fs.existsSync(path.join(template, "ready"))) return;
  fs.rmSync(template, { recursive: true, force: true });
  fs.mkdirSync(path.join(template, "data"), { recursive: true });
  fs.writeFileSync(path.join(template, "data", "conf.ini"), `[System]\nMode = master\nListen = 127.0.0.1:${port}\n`);
  const server = await startServer(programs[0][1], template);
  await api("POST", "/user", { ...user, language: "en-US" });
  await signIn();
  await api("GET", "/file?" + query({ uri: uri(), page_size: 10 }));
  // Closed after the first account.
  await api("PATCH", "/admin/settings", { settings: { register_enabled: "1" } });
  await server.stop();
  fs.rmSync(path.join(template, path.basename(programs[0][1])));
  const seeded = spawnSync(
    opt("seed"),
    [
      "-db",
      path.join(template, "data", "fylvo.db"),
      "-files",
      files,
      "-trash",
      trash,
      "-data",
      path.join(template, "data"),
    ],
    { stdio: "inherit", windowsHide: true },
  );
  if (seeded.status !== 0) throw new Error("Seeding failed");
  const again = await startServer(programs[0][1], template);
  await api("POST", "/user", { ...later, language: "en-US" });
  await signIn(later);
  await api("GET", "/file?" + query({ uri: uri(), page_size: 10 }));
  await again.stop();
  fs.rmSync(path.join(template, path.basename(programs[0][1])));
  fs.writeFileSync(path.join(template, "ready"), "");
}

const quantile = (v, q) => [...v].sort((a, b) => a - b)[Math.min(v.length - 1, Math.ceil(q * v.length) - 1)];

// steps: [name, how often per round, action(i, state), before(i, state)]: only the action is timed. It can
// return a time of its own in milliseconds. setup and end surround the steps on each server.
export async function compare(steps, { setup, end } = {}) {
  const results = {};
  const note = (step, which, ms) => ((results[step] ??= {})[which] ??= []).push(ms);
  const failures = [];
  await prepare();
  const begin = performance.now();
  let round = 0;
  for (; round < rounds && performance.now() - begin < minutes * 60000; round++) {
    for (const [which, program] of round % 2 ? [...programs].reverse() : programs) {
      const dir = fs.mkdtempSync(path.join(os.tmpdir(), "fylvo-bench-run-"));
      fs.cpSync(path.join(template, "data"), path.join(dir, "data"), {
        recursive: true,
      });
      let server = await startServer(program, dir);
      const state = {};
      try {
        // The first one after an update can have more to do, such as making indexes.
        note("first start of the server", which, server.startMs);
        if (args.includes("--again")) {
          await server.stop();
          server = await startServer(program, dir);
          note("next start of the server", which, server.startMs);
        }
        await signIn();
        await setup?.(state);
        for (const [name, times, action, before] of steps) {
          if (!only.test(name)) continue;
          try {
            // The step before can have used the other account.
            await signIn();
            for (let i = 0; i < Math.min(times, samples); i++) {
              await before?.(i, state);
              const start = performance.now();
              const own = await action(i, state);
              note(name, which, typeof own == "number" ? own : performance.now() - start);
            }
          } catch (e) {
            failures.push(`Round ${round}, ${which}, ${name}: ${e.message}`);
          }
        }
      } finally {
        await end?.(state);
        await server.stop();
        fs.rmSync(dir, { recursive: true, force: true, maxRetries: 10 });
      }
    }
  }

  const table = Object.entries(results).map(([step, by]) => {
    const row = { step };
    for (const [which, v] of Object.entries(by)) {
      row[which] = +quantile(v, 0.5).toFixed(1);
      row[which + " p95"] = +quantile(v, 0.95).toFixed(1);
      row[which + " n"] = v.length;
    }
    if (row.old && row.new) row["less %"] = +(100 - (100 * row.new) / row.old).toFixed(1);
    return row;
  });
  console.table(table);
  console.log(`${round} rounds, ${failures.length} failures`);
  failures.forEach((failure) => console.log(failure));
  if (opt("out"))
    fs.writeFileSync(
      opt("out"),
      JSON.stringify(
        {
          files,
          trash,
          rounds: round,
          programs: programs.map(([which, program]) => [which, path.basename(program), hashOf(program)]),
          failures,
          table,
          samples: results,
        },
        null,
        1,
      ),
    );
}

// Runs collect on each program, one after the other, on a fresh copy of the data. Returns what it returned.
export async function answersOf(collect) {
  await prepare();
  const all = {};
  for (const [which, program] of programs) {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), "fylvo-bench-run-"));
    fs.cpSync(path.join(template, "data"), path.join(dir, "data"), { recursive: true });
    const server = await startServer(program, dir);
    try {
      await signIn();
      all[which] = await collect();
    } finally {
      await server.stop();
      fs.rmSync(dir, { recursive: true, force: true, maxRetries: 10 });
    }
  }
  return all;
}

// Starts each program twice, in turn, all on one copy of the data: old, new, old, new. Runs visit on each and
// check on the database when all have stopped.
export async function inTurn(visit, check) {
  await prepare();
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "fylvo-bench-run-"));
  fs.cpSync(path.join(template, "data"), path.join(dir, "data"), { recursive: true });
  try {
    for (const [which, program] of [...programs, ...programs]) {
      const server = await startServer(program, dir);
      try {
        await signIn();
        await visit(which);
      } finally {
        await server.stop();
      }
    }
    check(path.join(dir, "data", "fylvo.db"));
  } finally {
    fs.rmSync(dir, { recursive: true, force: true, maxRetries: 10 });
  }
}

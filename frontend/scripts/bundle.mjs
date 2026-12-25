// Bundles one module of the web app for the Node tests. "stubs" replaces what it imports: a pattern of the
// import, and the code instead of it.
import { build } from "esbuild";
import path from "node:path";
import { fileURLToPath } from "node:url";

const src = path.join(path.dirname(fileURLToPath(import.meta.url)), "../src");

export async function load(entry, stubs = []) {
  const setup = (b) =>
    stubs.forEach(([filter, contents], i) => {
      b.onResolve({ filter }, (a) => ({ path: a.path, namespace: "stub" + i }));
      b.onLoad({ filter: /.*/, namespace: "stub" + i }, () => ({ contents, loader: "js" }));
    });
  const { outputFiles } = await build({
    entryPoints: [path.join(src, entry)],
    bundle: true,
    write: false,
    format: "esm",
    mainFields: ["module", "main"],
    logLevel: "error",
    define: { "process.env.NODE_ENV": '"production"' },
    plugins: [{ name: "stubs", setup }],
  });
  return import("data:text/javascript;base64," + Buffer.from(outputFiles[0].contents).toString("base64"));
}

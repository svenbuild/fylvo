// Bundles the state of the file view (src/redux/fileManagerSlice.ts of the given web app, with largeState.ts
// and thumbCache.ts) for Node, with what it imports of the rest of the app replaced, for the test and the
// measurement next to it.
import { build } from "esbuild";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const others = `export const FileType = { file: 0, folder: 1 }; export class AppError extends Error {}
  export const UserSettings = {}; export const folderEnterable = (f) => !f.closed; export default { getWithFallback() {} };`;

export async function fileState(web = path.join(here, "..")) {
  const stub = (b) => {
    b.onResolve({ filter: /^\.\.\// }, (a) => ({ path: a.path, namespace: "app" }));
    b.onLoad({ filter: /.*/, namespace: "app" }, () => ({ contents: others, loader: "js" }));
  };
  const { outputFiles } = await build({
    stdin: {
      contents: ["fileManagerSlice.ts", "largeState.ts", "thumbCache.ts"]
        .filter((name) => fs.existsSync(path.join(web, "src/redux", name)))
        .map((name) => `export * from "./${name}";`)
        .concat('export { default } from "./fileManagerSlice.ts";')
        .join("\n"),
      resolveDir: path.join(web, "src/redux"),
    },
    nodePaths: [path.join(here, "../node_modules")],
    bundle: true,
    write: false,
    format: "esm",
    mainFields: ["module", "main"],
    logLevel: "error",
    define: { "process.env.NODE_ENV": '"production"' },
    plugins: [{ name: "app", setup: stub }],
  });
  globalThis.window ??= globalThis;
  globalThis.matchMedia ??= () => ({ matches: false });
  return import("data:text/javascript;base64," + Buffer.from(outputFiles[0].contents).toString("base64"));
}

export const file = (i, more) => ({
  type: i % 50 ? 0 : 1,
  id: "f" + i,
  name: `File ${i}.jpg`,
  path: `cloudreve://my/Large/File%20${i}.jpg`,
  size: i,
  created_at: "2024-01-01T00:00:00Z",
  updated_at: "2024-01-01T00:00:00Z",
  metadata: { "exif:x": "4000", "exif:y": "3000" },
  primary_entity: "e" + i,
  capability: "fz8L",
  owned: true,
  ...more,
});

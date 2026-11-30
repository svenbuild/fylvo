import react from "@vitejs/plugin-react-swc";
import { promises as fs } from "fs";
import { resolve } from "path";
import { promisify } from "util";
import { brotliCompress, constants } from "zlib";
import { defineConfig } from "vite";
// import mkcert from "vite-plugin-mkcert";
import { VitePWA } from "vite-plugin-pwa";
import { viteStaticCopy } from "vite-plugin-static-copy";

const backend = "http://localhost:5212";
const backendProxyOption = { target: backend, headers: { host: new URL(backend).host } };

// https://vitejs.dev/config/
export default defineConfig({
  plugins: [
    react(),
    VitePWA({
      registerType: "prompt",
      injectRegister: "auto",
      manifest: false,
      workbox: {
        // Fylvo: only the core of the app is fetched ahead (a few MB instead of about 29). Editors,
        // viewers, diagrams and their workers come when first used; the server lets browsers keep
        // them for a year (they have versioned names). See src/fylvoChunkReload.ts for updates.
        globIgnores: [
          "**/*leaflet*",
          "**/*mapbox*",
          "**/*Leaflet*",
          "**/*Mapbox*",
          "**/*monaco*",
          "**/*mermaid*",
          "**/*excalidraw*",
          "**/*codemirror*",
          "**/d3-*",
          "**/*.worker-*",
          "**/Editor-*",
          "**/heic-to-*",
          "**/livephotoskit-*",
          "**/hls-*",
          "**/mpegts-*",
          "**/Artplayer-*",
          "**/AdminBundle-*",
          "**/ImageEditor-*",
          "**/Epub-*",
          "**/pdfjs/**",
          "pdfviewer.html",
          "static/craft-blank/**",
          "static/streamsaver/**",
        ],
        maximumFileSizeToCacheInBytes: 10000000,
        // Fylvo: the Craft editors are pages of the server, never the web app.
        navigateFallbackDenylist: [
          /^\/pdfviewer.html/,
          /^\/api\/(.+)/,
          /^\/f\/(.+)/,
          /^\/s\/(.+)/,
          /^\/craft\//,
          /^\/static\/streamsaver\//,
        ],
      },
      devOptions: {
        enabled: true,
      },
    }),
    viteStaticCopy({
      targets: [
        {
          src: "node_modules/pdfjs-dist/build/*.min.mjs",
          dest: "assets/pdfjs",
          rename: (name) => name.replace(/\.min$/, ".mjs"),
        },
        // Fylvo: see redux/thunks/download.ts
        {
          src: ["node_modules/streamsaver/mitm.html", "node_modules/streamsaver/sw.js"],
          dest: "static/streamsaver",
          // Under this address getRegistration() finds the service worker of the web app.
          transform: (content, path) => {
            const patched = content.replace("return swReg || navigator", "return navigator");
            if (path.endsWith("mitm.html") && patched == content) {
              throw new Error("streamsaver/mitm.html has changed, see above");
            }
            return patched;
          },
        },
      ],
    }),
    {
      name: "load-stylesheet-async",
      transformIndexHtml(html) {
        return html.replace(
          /<link rel="stylesheet" crossorigin href="(.+?)">/g,
          `<link rel="stylesheet" crossorigin href="$1" media="print" onload="this.media='all'">`,
        );
      },
    },
    {
      // The code of the file view for the early loading in index.html.
      name: "frame-chunks",
      transformIndexHtml: {
        order: "post",
        handler(html, { bundle }) {
          const files = new Set<string>();
          const add = (fileName: string) => {
            const chunk = bundle?.[fileName];
            if (chunk?.type == "chunk" && !chunk.isEntry && !files.has("/" + fileName)) {
              files.add("/" + fileName);
              chunk.imports.forEach(add);
            }
          };
          Object.values(bundle ?? {}).forEach((chunk) => {
            if (chunk.type == "chunk" && chunk.name == "FrameManagerBundle") add(chunk.fileName);
          });
          return html.replace("__FRAME_CHUNKS__", [...files].join(" "));
        },
      },
    },
    {
      name: "generate-version",
      async writeBundle(outputOptions) {
        const version = {
          name: process.env.npm_package_name,
          version: process.env.npm_package_version,
        };
        const path = resolve(__dirname, outputOptions.dir, "version.json");
        await fs.writeFile(path, JSON.stringify(version));
      },
    },
    {
      // Brotli next to the code and styles (a quarter smaller than gzip), sent by the server as it
      // is. Not for the workers and what few people open, it would only make the server bigger.
      name: "brotli-assets",
      async writeBundle(outputOptions, bundle) {
        await Promise.all(
          Object.values(bundle).map(async (file) => {
            const content = Buffer.from(file.type == "chunk" ? file.code : file.source);
            const wanted = /^assets\/.*\.(js|css)$/.test(file.fileName) && !/\.worker-|\/(mapbox|codemirror|AdminBundle|ImageEditor)-/.test(file.fileName);
            if (wanted && content.length > 1024 && content.length < 1700000) {
              const params = { [constants.BROTLI_PARAM_SIZE_HINT]: content.length };
              const packed = await promisify(brotliCompress)(content, { params });
              await fs.writeFile(resolve(__dirname, outputOptions.dir, file.fileName + ".br"), packed);
            }
          }),
        );
      },
    },
    // mkcert({
    //   hosts: ["devv5.cloudreve.org"],
    // }),
  ],
  resolve: {
    // Fylvo: timeago-react brings its own older timeago.js. With two copies, the languages that
    // src/util/datetime.ts registers never reach timeago-react and relative times stay English.
    dedupe: ["timeago.js"],
  },
  define: {
    __ASSETS_VERSION__: JSON.stringify(process.env.npm_package_version),
    // Fylvo: changes with every build, so browsers drop translations cached from an older build.
    __FYLVO_BUILD__: JSON.stringify(String(Date.now())),
  },
  build: {
    outDir: "build", // keep same as v3 with minimal changes
    rollupOptions: {
      output: {
        manualChunks: (id) => {
          const chunkMap = {
            common: [
              "vite/preload-helper",
              "vite/modulepreload-polyfill",
              "vite/dynamic-import-helper",
              "commonjsHelpers",
              "commonjs-dynamic-modules",
              "__vite-browser-external",
              // Small helpers many chunks share; elsewhere they tie the image editor to Excalidraw.
              "node_modules/tslib",
              "node_modules/@babel/runtime",
            ],
            // Used by the charts of the admin panel and by Mermaid.
            d3: ["node_modules/d3", "node_modules/internmap", "node_modules/delaunator", "node_modules/robust-predicates"],
            monaco: ["monaco-editor"],
            codemirror: ["@codemirror"],
            excalidraw: [
              "node_modules/@excalidraw",
              "node_modules/browser-fs-access",
              "node_modules/image-blob-reduce",
              "node_modules/pica/",
            ],
            mermaid: ["node_modules/mermaid", "node_modules/katex"],
            leaflet: ["node_modules/leaflet", "node_modules/react-leaflet"],
            // Only React itself: a looser pattern would also pull every react-* package (image
            // editor, e-book reader...) and their dependencies into the first load.
            react: ["node_modules/react/", "node_modules/react-dom/", "node_modules/scheduler/"],
            mapbox: ["node_modules/mapbox-gl"],
          };

          // https://github.com/vitejs/vite/issues/5189#issuecomment-2175410148
          for (const [chunkName, patterns] of Object.entries(chunkMap)) {
            if (patterns.some((pattern) => id.includes(pattern))) {
              return chunkName;
            }
          }
        },
      },
    },
  },
  server: {
    host: "0.0.0.0",
    cors: false,
    proxy: {
      "/api": backendProxyOption,
      "/s/": backendProxyOption,
      "/f/": backendProxyOption,
      "/manifest.json": backendProxyOption,
      "/craft/": backendProxyOption,
    },
  },
});

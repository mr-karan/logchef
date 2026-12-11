import { fileURLToPath, URL } from "node:url";
import vue from "@vitejs/plugin-vue";
import tailwindcss from "@tailwindcss/vite";
import { defineConfig, loadEnv, type Plugin, type UserConfig } from "vite";
import { resolve } from "path";

// https://vite.dev/config/
export default defineConfig(async ({ mode }): Promise<UserConfig> => {
  // Load env file based on `mode` in the current working directory.
  // Set the third parameter to '' to load all env regardless of the `VITE_` prefix.
  const env = loadEnv(mode, process.cwd(), "");

  const apiUrl = env.VITE_API_URL || "http://localhost:8125";
  const isAnalyze = mode === "analyze";

  // Conditionally load visualizer only when analyzing
  // eslint-disable-next-line @typescript-eslint/no-explicit-any
  const plugins: Plugin[] = [
    tailwindcss() as any,
    vue() as any,
  ];

  if (isAnalyze) {
    // Dynamic import for visualizer - only loaded when needed
    const { visualizer } = await import("rollup-plugin-visualizer");
    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    plugins.push(visualizer({
        template: "treemap",
        open: true,
        gzipSize: true,
        brotliSize: true,
        filename: "stats.html",
      }) as any
    );
  }

  return {
    // Relative asset URLs resolve against <base href> in index.html, which the
    // server sets at runtime, so one build serves any subpath.
    base: "./",
    define: {
      __VUE_I18N_FULL_INSTALL__: true,
      __VUE_I18N_LEGACY_API__: false,
      __INTLIFY_PROD_DEVTOOLS__: false,
    },
    css: {
      devSourcemap: false,
    },
    plugins,
    resolve: {
      alias: {
        "@": fileURLToPath(new URL("./src", import.meta.url)),
      },
    },
    server: {
      proxy: {
        "/api": {
          target: apiUrl,
          // Keep the browser's Host so session-only routes, which compare
          // Origin with Host when no public_url is set, accept the dev server.
          changeOrigin: false,
          secure: false,
        },
        // OAuth server endpoints and metadata. /oauth/consent stays on Vite
        // because it is an SPA route. For OAuth in dev, set server.browser_url
        // to this dev server's URL: with OAuth on, consent and every
        // session-only change check Origin against it.
        ...Object.fromEntries(
          ["/oauth/authorize", "/oauth/token", "/oauth/revoke", "/.well-known/oauth-"].map((path) => [
            path,
            { target: apiUrl, changeOrigin: true, secure: false },
          ]),
        ),
      },
    },
    build: {
      outDir: resolve(__dirname, "../cmd/server/ui"),
      emptyOutDir: true,
      sourcemap: false,
      chunkSizeWarningLimit: 1000,
      // Use esbuild for minification (10-20x faster than terser)
      minify: "esbuild",
      // esbuild minification options
      target: "es2020",
      cssMinify: "esbuild",
      rollupOptions: {
        output: {
          entryFileNames: "assets/[name]-[hash].js",
          chunkFileNames: "assets/[name]-[hash].js",
          assetFileNames: "assets/[name]-[hash][extname]",
        },
      },
      // Enable build caching for faster rebuilds
      reportCompressedSize: false, // Skip gzip size calculation (faster builds)
    },
    // Optimize dependency pre-bundling
    optimizeDeps: {
      include: [
        "monaco-editor",
        "vue",
        "vue-router",
        "pinia",
        "@vueuse/core",
      ],
      exclude: ["@guolao/vue-monaco-editor"], // Let it use the pre-bundled monaco
    },
    // Enable caching
    cacheDir: "node_modules/.vite",
    esbuild: {
      // Drop console.log in production (equivalent to terser's drop_console)
      drop: mode === "production" ? ["console", "debugger"] : [],
      // Faster parsing
      legalComments: "none",
    },
  };
});

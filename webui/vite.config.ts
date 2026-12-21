import fs from "node:fs";
import path from "node:path";
import babel from "@rolldown/plugin-babel";
import tailwindcss from "@tailwindcss/vite";
import react, { reactCompilerPreset } from "@vitejs/plugin-react";
import { defineConfig, type Plugin } from "vite";

const outDir = path.resolve(import.meta.dirname, "../internal/server/webui/dist");

function preserveGitkeep(): Plugin {
  return {
    name: "preserve-gitkeep",
    closeBundle() {
      fs.mkdirSync(outDir, { recursive: true });
      fs.writeFileSync(path.join(outDir, ".gitkeep"), "");
    },
  };
}

export default defineConfig({
  root: import.meta.dirname,
  plugins: [
    react(),
    babel({
      include: [/\.[jt]sx$/, /\/use-[^/]+\.ts$/],
      presets: [reactCompilerPreset()],
    }),
    tailwindcss(),
    preserveGitkeep(),
  ],
  resolve: {
    alias: {
      "@": path.resolve(import.meta.dirname, "./src"),
    },
  },
  server: {
    port: 5173,
    proxy: {
      "/api": "http://127.0.0.1:8080",
      "/lan": "http://127.0.0.1:8080",
      "/win": "http://127.0.0.1:8080",
    },
  },
  build: {
    outDir,
    emptyOutDir: true,
    sourcemap: false,
    chunkSizeWarningLimit: 600,
    target: ["es2022", "chrome105", "safari15"],
    rolldownOptions: {
      output: {
        codeSplitting: {
          groups: [
            {
              name: "vendor-react",
              priority: 40,
              test: /[\\/]node_modules[\\/](react|react-dom|scheduler)[\\/]/,
            },
            {
              name: "vendor-state",
              priority: 22,
              test: /[\\/]node_modules[\\/](sonner|class-variance-authority|clsx|tailwind-merge)[\\/]/,
            },
            {
              name: "vendor-base-ui",
              priority: 18,
              test: /[\\/]node_modules[\\/](@base-ui|@floating-ui)[\\/]/,
            },
          ],
        },
      },
    },
  },
});

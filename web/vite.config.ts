import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import { fileURLToPath } from "node:url";

// The Go brain serves this build and the API on one origin (127.0.0.1:7730).
// In dev, /v1 is proxied there so the app keeps same-origin requests.
export default defineConfig({
  base: "./",
  plugins: [react(), tailwindcss()],
  resolve: { alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) } },
  server: {
    host: "127.0.0.1",
    proxy: { "/v1": { target: "http://127.0.0.1:7730", changeOrigin: false } },
  },
  build: { outDir: "dist", sourcemap: false, target: "es2023" },
  test: { environment: "node", include: ["src/**/*.test.{ts,tsx}"] },
});

import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// The build goes into the Go embed folder. `bun run dev` proxies the API to a local server on :8080.
export default defineConfig({
  plugins: [react()],
  build: { outDir: "../../internal/app/ui/dist", emptyOutDir: true, sourcemap: false },
  server: {
    port: 5174,
    proxy: { "/v1": "http://localhost:8080", "/auth": "http://localhost:8080" },
  },
});

// The workspace packages (@parley/*) live outside this folder, so Turbopack resolves from the repository root.
import { join } from "node:path";
import type { NextConfig } from "next";

const config: NextConfig = {
  turbopack: { root: join(import.meta.dirname, "../..") },
};

export default config;

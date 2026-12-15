// Copies docs/problems.md into the site as /reference/problems/ before each build, so the two never differ.
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";

const root = join(import.meta.dir, "..", "..");
const source = readFileSync(join(root, "docs", "problems.md"), "utf8").replace(/^# .*\n/, "");
const target = join(import.meta.dir, "..", "src", "content", "docs", "reference", "problems.md");
mkdirSync(dirname(target), { recursive: true });
writeFileSync(
  target,
  `---\ntitle: Problem types\ndescription: Every error code of the Parley API, with its status and the next action.\n---\n\n` +
    `<!-- Generated from docs/problems.md by site/scripts/sync.ts. Change docs/problems.md. -->\n` +
    source,
);

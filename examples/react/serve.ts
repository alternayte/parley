// The React example: a React app with @parley/react hooks around the widget's custom elements. See ../shared/server.ts.
import { serveExample } from "../shared/server.ts";

await serveExample({ dir: import.meta.dir, entry: "src/main.tsx" });
